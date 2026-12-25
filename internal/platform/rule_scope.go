package platform

import (
	"fmt"
	"maps"
	"regexp"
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

// contributed 返回参与结果的源行：主数据集取自 Lineage，合并进来的数据集取自 JoinedLineage。
// 只看主数据集会漏掉「经销筛了有效记录、合并进来的其他渠道没有筛」这类混用口径的结果。
func (p *processedDataset) contributed(source string) map[int]bool {
	rows := map[int]bool{}
	if source == p.Source {
		for _, lineage := range p.Lineage {
			for _, r := range lineage {
				rows[r] = true
			}
		}
	}
	for _, joined := range p.JoinedLineage {
		for _, r := range joined[source] {
			rows[r] = true
		}
	}
	return rows
}

// outside 从参与结果的源行中挑出不在本规则范围内的行，按行号排列。
func (s ruleRowScope) outside(contributed map[int]bool) []int {
	var rows []int
	for _, r := range slices.Sorted(maps.Keys(contributed)) {
		if r >= 1 && r <= len(s.allowed) && !s.allowed[r-1] {
			rows = append(rows, r)
		}
	}
	return rows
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
		if len(s.outside(p.contributed(p.Source))) == 0 {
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

// filteredOut 判断源行是否被其他筛选规则排除；规则原文写明用全部数据时不受其他筛选约束。范围只取自对方规则的断言，不采信加工步骤。
func filteredOut(card logicCardRef, scopes map[string]ruleRowScope, row int) bool {
	for id, s := range scopes {
		if id != card.ID && s.card.Card.Category == engine.CardFilter && fullDataClause(card, s.card) == "" && row >= 1 && row <= len(s.allowed) && !s.allowed[row-1] {
			return true
		}
	}
	return false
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

// 规则写明不受筛选约束的说法。「全部有效记录」「全部数据集」「不按区域筛选」都不表示用全部数据，不能匹配。
var (
	fullDataUse   = regexp.MustCompile(`(?:使用|采用|基于|按照|用|按|以|取)(?:其)?(?:全部|所有)的?(?:原始)?(?:数据|资料|記錄|記录|记录|明细|資料|數據)`)
	noFilterUse   = regexp.MustCompile(`不(?:做|作|进行|应用|执行|需要?|用)?(?:任何)?(?:数据)?(?:筛选|过滤)(?:[，。；、,;\s）)]|$)`)
	exemptFrom    = regexp.MustCompile(`不受|不适用|不按|不应用|不执行|不套用|除外|例外`)
	negatedBefore = regexp.MustCompile(`(?:不|不得|不能|不要|不可|而非|并非|勿|避免|禁止)(?:直接|再)?$`)
	clauseSplit   = regexp.MustCompile(`[。；;\n]`)
)

// statesFullData 判断一句规则是否写明使用全部数据。前面带否定、后面接「集」（全部数据集）的不算。
func statesFullData(sentence string) bool {
	for _, at := range fullDataUse.FindAllStringIndex(sentence, -1) {
		if !negatedBefore.MatchString(sentence[:at[0]]) && !strings.HasPrefix(sentence[at[1]:], "集") {
			return true
		}
	}
	return noFilterUse.MatchString(sentence)
}

// fullDataClause 返回 card 不受筛选规则 filter 约束的原文依据，没有时返回空。依据只能来自作者确认过的规则：
// card 自己写明用全部数据，或写明不受这条筛选约束；也可以由筛选规则点名 card 用全部数据或除外。
func fullDataClause(card, filter logicCardRef) string {
	for _, sentence := range clauseSplit.Split(card.Card.Instruction, -1) {
		names := filter.Card.Title != "" && strings.Contains(sentence, filter.Card.Title)
		if statesFullData(sentence) || names && exemptFrom.MatchString(sentence) {
			return strings.TrimSpace(sentence)
		}
	}
	for _, sentence := range clauseSplit.Split(filter.Card.Instruction, -1) {
		if card.Card.Title != "" && strings.Contains(sentence, card.Card.Title) && (statesFullData(sentence) || exemptFrom.MatchString(sentence)) {
			return strings.TrimSpace(sentence)
		}
	}
	return ""
}

// citedCards 返回结果及其上游标注的全部规则编号。结果本身可能只是对上游排序、取字段，口径由上游的规则决定。
func citedCards(p *processedDataset, byID map[string]*processedDataset) map[string]bool {
	cited, seen := map[string]bool{}, map[string]bool{}
	var visit func(p *processedDataset)
	visit = func(p *processedDataset) {
		if p == nil || seen[p.ID] {
			return
		}
		seen[p.ID] = true
		for _, step := range p.Steps {
			for _, ref := range ruleRefs(step.RuleRef) {
				cited[ref] = true
			}
		}
		for _, id := range p.summary(0).upstream() {
			visit(byID[id])
		}
	}
	visit(p)
	return cited
}

// exemptClause 返回结果在 source 上不受 filter 约束的规则原文。结果涉及的每条计算规则都写明时才成立：
// 一份结果同时承载「用全部数据」与普通口径时无法区分各行属于哪一项，须拆成两份。指标需求（M）来自设计思路，
// 不是规则，它的说明不能作为依据。
func exemptClause(cards []logicCardRef, cited map[string]bool, filter logicCardRef, source string) string {
	found := ""
	for _, card := range cards {
		metric := strings.HasPrefix(card.ID, "M")
		if !cited[card.ID] || !metric && card.Card.Category != engine.CardCalculation || !slices.Contains(card.Datasets, source) {
			continue
		}
		clause := fullDataClause(card, filter)
		if metric || clause == "" {
			return ""
		}
		found = fmt.Sprintf("规则 %s：%s", card.ID, clause)
	}
	return found
}

// checkOutputScopes 要求每份最终输出都落实适用的筛选规则，合并进来的数据集同样核对。只要求「某一份结果落实过」时，
// 漏掉筛选的另一份会照常交付。中间结果不单独检查：它参与的行会随血缘带到输出中。不受约束的唯一依据是规则原文，
// 智能体在 waivers 中写的理由不能放行；依据作为提示保留给作者。
func checkOutputScopes(cards []logicCardRef, inputs map[string]conclusionDatasetInput, active []*processedDataset, report *verificationReport) {
	summaries := make([]processedDatasetSummary, len(active))
	byID := map[string]*processedDataset{}
	for i, p := range active {
		summaries[i] = p.summary(0)
		byID[p.ID] = p
	}
	skip := intermediateIDs(summaries)
	scopes := map[string]map[string]ruleRowScope{}
	for _, p := range active {
		if skip[p.ID] || p.sqlDowngraded() {
			continue
		}
		sources := map[string]bool{p.Source: true}
		for _, joined := range p.JoinedLineage {
			for id := range joined {
				sources[id] = true
			}
		}
		var cited map[string]bool
		// 同一条筛选在一份结果的多个数据集上漏掉时合成一条说明，逐个列出，避免改完一个才知道还有下一个。
		missed := map[string][]string{}
		for _, source := range slices.Sorted(maps.Keys(sources)) {
			in, ok := inputs[source]
			if !ok {
				continue
			}
			if scopes[source] == nil {
				scopes[source] = ruleRowScopes(cards, in)
			}
			contributed := p.contributed(source)
			for _, card := range cards {
				scope, ok := scopes[source][card.ID]
				if !ok || card.Card.Category != engine.CardFilter {
					continue
				}
				rows := scope.outside(contributed)
				// 主数据集上已标注本规则的结果由该规则自己的断言核对 Lineage，这里只看断言看不到的、经其他数据集绕回来的行。
				if source == p.Source && p.citesRule(card.ID) {
					rows = slices.DeleteFunc(rows, func(r int) bool {
						return slices.ContainsFunc(p.Lineage, func(lineage []int) bool { return slices.Contains(lineage, r) })
					})
				}
				if len(rows) == 0 {
					continue
				}
				// 条件在源数据中一行也对不上，是润色写错了条件，重做加工改不好：如实标为未核对，不退回。
				if !slices.Contains(scope.allowed, true) {
					report.warn("FILTER_UNCHECKED", card.ID, p.ID, "", fmt.Sprintf("数据集 %s「%s」中没有任何一行满足筛选规则 %s「%s」的条件，无法核对 %s 是否落实了筛选；请检查规则中的字段与取值。", source, in.Name, card.ID, card.Card.Title, p.ID))
					if !slices.Contains(report.Unchecked, card.Card.Title) {
						report.Unchecked = append(report.Unchecked, card.Card.Title)
					}
					continue
				}
				if cited == nil {
					cited = citedCards(p, byID)
				}
				if clause := exemptClause(cards, cited, card, source); clause != "" {
					report.warn("FILTER_EXEMPT", card.ID, p.ID, "", fmt.Sprintf("%s 没有应用筛选规则 %s，依据是%s", p.ID, card.ID, clause))
					continue
				}
				where := ""
				if source != p.Source {
					where = "合并进来的"
				}
				missed[card.ID] = append(missed[card.ID], fmt.Sprintf("%s数据集 %s「%s」参与计算的 %d 行源数据中有 %d 行应被排除（源行 %s）", where, source, in.Name, len(contributed), len(rows), sampleRowList(rows)))
			}
		}
		for _, card := range cards {
			if places := missed[card.ID]; len(places) > 0 {
				report.fail("FILTER_NOT_APPLIED", card.ID, p.ID, "", fmt.Sprintf("%s「%s」是最终输出，但没有落实筛选规则 %s「%s」：%s。请让上述数据集先按这条规则筛选再计算或合并，可直接以已筛选的步骤作为 input。只有规则原文写明用全部数据时才可以不筛选，在 waivers 中说明理由不能代替。",
					p.ID, p.Name, card.ID, card.Card.Title, strings.Join(places, "；")))
			}
		}
	}
}
