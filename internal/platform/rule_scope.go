package platform

import (
	"fmt"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// 一个单元的规则共同约束同一份结果，取数范围是各条筛选规则的交集。逐条核对断言时若只看本条规则，
// 「每个月份都要汇总」会与「只取三月报表」互相矛盾：正确的链路永远通不过，智能体只能反复重做，
// 或另造一份没有筛选的结果来满足核对。本文件让断言在已落实的筛选范围内核对，并要求最终输出落实筛选。

// ruleRowScope 是一条规则在某个数据集上划定的源行范围，allowed 的下标为源行号减一。
type ruleRowScope struct {
	card    logicCardRef
	allowed []bool
}

// ruleRowScopes 从各规则的 rows_match、rows_exclude 断言求出源行范围。这些断言经独立复核，且不依赖智能体的加工步骤。
// 只有 covers、total 的规则没有说明哪些行应排除，不划定范围；条件无法在数据集上求值的规则同样跳过。
func ruleRowScopes(cards []logicCardRef, in conclusionDatasetInput) map[string]ruleRowScope {
	scopes := map[string]ruleRowScope{}
	for _, card := range cards {
		if !slices.Contains(card.Datasets, in.ID) {
			continue
		}
		// 未写数据集的断言适用于规则的全部数据集，与 verifyProcessing 的取法一致。
		rows := slices.DeleteFunc(slices.Clone(card.Assertions), func(a engine.RuleAssertion) bool {
			return a.DatasetID != "" && a.DatasetID != in.ID || a.Kind != engine.AssertionRowsMatch && a.Kind != engine.AssertionRowsExclude
		})
		clauses, _ := readingClauses(rows)
		if len(clauses) == 0 {
			continue
		}
		keep, err := clauseSelector(in, clauses)
		if err != nil {
			continue
		}
		scope := ruleRowScope{card: card, allowed: make([]bool, len(in.Rows))}
		for i, row := range in.Rows {
			scope.allowed[i] = keep(row)
		}
		scopes[card.ID] = scope
	}
	return scopes
}

// outside 统计参与结果的源行中不在本规则范围内的行。
func (s ruleRowScope) outside(p *processedDataset) (total int, rows []int) {
	seen := map[int]bool{}
	for _, lineage := range p.Lineage {
		for _, r := range lineage {
			if r < 1 || r > len(s.allowed) || seen[r] {
				continue
			}
			seen[r] = true
			if !s.allowed[r-1] {
				rows = append(rows, r)
			}
		}
	}
	slices.Sort(rows)
	return len(seen), rows
}

// citesRule 判断结果集自身的步骤是否标注了某条规则。
func (p *processedDataset) citesRule(ref string) bool {
	return slices.ContainsFunc(p.Steps, func(s processedStepLog) bool { return slices.Contains(ruleRefs(s.RuleRef), ref) })
}

// assertionScope 返回核对 card 的断言时应计入的源行：同一结果集已落实、且数据上确实满足的其他规则所排除的行不计入。
// 排除范围来自对方规则自己的断言，不采信智能体写的筛选条件，因此多筛掉的行仍会被发现。没有可用范围时返回 nil。
func assertionScope(card string, p *processedDataset, scopes map[string]ruleRowScope) func(row int) bool {
	var applied []ruleRowScope
	for id, s := range scopes {
		if id == card || !p.citesRule(id) {
			continue
		}
		if _, violated := s.outside(p); len(violated) == 0 {
			applied = append(applied, s)
		}
	}
	if len(applied) == 0 {
		return nil
	}
	return func(row int) bool {
		return !slices.ContainsFunc(applied, func(s ruleRowScope) bool {
			return row >= 1 && row <= len(s.allowed) && !s.allowed[row-1]
		})
	}
}

// uncheckableFilter 找出同一结果集中由其他筛选规则执行、但该规则没有逐行条件可核对的筛选步骤，例如按汇总后的
// 达成率筛选。缺少的行可能正是它排除的，此时完整性与合计无法判定，不能算作加工错误。
func uncheckableFilter(card string, p *processedDataset, cards []logicCardRef, scopes map[string]ruleRowScope) string {
	for _, other := range cards {
		if other.ID == card || other.Card.Category != engine.CardFilter {
			continue
		}
		if _, checkable := scopes[other.ID]; checkable {
			continue
		}
		if slices.ContainsFunc(expandSteps(p.Steps), func(s processedStepLog) bool {
			return s.Op == "filter" && slices.Contains(ruleRefs(s.RuleRef), other.ID)
		}) {
			return other.ID
		}
	}
	return ""
}

// checkOutputScopes 要求每份最终输出都落实适用的筛选规则。只要求「某一份结果落实过」时，漏掉筛选的另一份会照常交付。
// 中间结果、被替换的结果，以及只为指标需求或撰写另取的数字不检查。筛选只针对个别指标时，智能体可以说明理由，
// 理由作为提示保留给作者，不静默放行。
func checkOutputScopes(cards []logicCardRef, inputs map[string]conclusionDatasetInput, active []*processedDataset, waivers map[string]processingWaiver, report *verificationReport) {
	summaries := make([]processedDatasetSummary, len(active))
	for i, p := range active {
		summaries[i] = p.summary(0)
	}
	skip := intermediateIDs(summaries)
	scopes := map[string]map[string]ruleRowScope{}
	for i, p := range active {
		if skip[p.ID] || p.sqlDowngraded() || !summaries[i].implementsRule(func(string) bool { return true }) {
			continue
		}
		in, ok := inputs[p.Source]
		if !ok {
			continue
		}
		if scopes[p.Source] == nil {
			scopes[p.Source] = ruleRowScopes(cards, in)
		}
		for _, card := range cards {
			scope, ok := scopes[p.Source][card.ID]
			// 已标注本规则的结果由该规则自己的断言核对，不重复报告。
			if !ok || card.Card.Category != engine.CardFilter || p.citesRule(card.ID) {
				continue
			}
			total, rows := scope.outside(p)
			if len(rows) == 0 {
				continue
			}
			waiver, waived := waivers[waiverKey(card.ID, p.Source)]
			if !waived {
				waiver, waived = waivers[waiverKey(card.ID, "")]
			}
			if waived {
				report.warn("FILTER_WAIVED", card.ID, p.ID, "", fmt.Sprintf("%s 没有应用筛选规则 %s，说明的理由：%s", p.ID, card.ID, waiver.Reason))
				continue
			}
			var fixed []string
			for _, other := range active {
				if other.ID != p.ID && other.Source == p.Source && other.citesRule(card.ID) {
					fixed = append(fixed, other.ID)
				}
			}
			hint := "请在同一条链路中先按该规则筛选再计算，并用 replaces 替换 " + p.ID
			if len(fixed) > 0 {
				hint += "；若 " + strings.Join(fixed, "、") + " 已是正确结果，以相同步骤重新提交并设置 replaces=" + p.ID + "，平台会直接沿用，不再重复计算"
			}
			report.fail("FILTER_NOT_APPLIED", card.ID, p.ID, "", fmt.Sprintf("%s 是最终输出，但没有落实筛选规则 %s「%s」：参与计算的 %d 行源数据中有 %d 行应被排除（源行 %s）。%s。仅当该筛选确实只针对其他指标时，才在 verify_processing 的 waivers 中说明理由。",
				p.ID, card.ID, card.Card.Title, total, len(rows), sampleRowList(rows), hint))
		}
	}
}
