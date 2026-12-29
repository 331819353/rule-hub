package platform

import (
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// 有的规则要求先把几个数据集的数值合计，再与别的数据集比较，例如「把四个渠道的销售金额合计，除以收入预算」。
// 逐个数据集核对会把加工引向错误的做法：每个数据集都被要求单独实现规则，合计也只与自己的源数据相比，
// 于是各渠道分别除以预算能通过，正确的合计反而不通过。本文件识别这类规则，要求至少一份结果纳入全部数据集，
// 并以各数据集断言中的字段与条件独立求和，核对合并后的合计。

var (
	// combineCue 匹配把多个对象相加的说法；是否跨数据集由同一分句中点名的数据集数量判断。
	combineCue = regexp.MustCompile(`相加|加总|之和|合并(计算|求和|汇总)|合计(为|成|作为|后|除以|占)|[把将].*(合计|求和|汇总)`)
	// separateCue 匹配各数据集分别计算的说法，这类规则仍逐个数据集核对。
	separateCue = regexp.MustCompile(`分别|各自|逐个|逐一`)
	// ownTotal 匹配写明结果名称的合计，例如「合计为退货总数」。同一分句出现两次时，是几个各自的合计，不是相加成一个。
	ownTotal = regexp.MustCompile(`(?:合计|汇总|求和|加总|相加|累加)(?:为|成|作为|得到|得出|得)`)
	// subtractBetween 匹配写在被减数与减数之间的说法，两侧的数据集不相加。
	subtractBetween = regexp.MustCompile(`减去|减掉|扣除|扣减|剔除`)
	// subtractEach 匹配几个合计彼此相减的说法，例如「合并后再相减」「两者之差」；「再与预算相减」不算。
	subtractEach = regexp.MustCompile(`(?:^|再|然后|后|并|两者|二者|互相|彼此)相减|(?:两|二)者(?:之间)?的?(?:之差|差额|差值|差异)`)
	// sentenceBreak 把规则文字分成整句，用来判断合计之后是否彼此相减。
	sentenceBreak = regexp.MustCompile(`[。；;\n]`)
	// combineBreak 把规则文字分成句。数据集之间用顿号并列，不在此处断开。
	combineBreak = regexp.MustCompile(`[，,。；;\n]`)
)

// 合计的核对项编号与结果说明中使用的问题代码。
const (
	combinedTotalID      = "combined"
	combinedTotalMissing = "COMBINED_TOTAL_MISSING"
	combinedTotalPartial = "COMBINED_TOTAL_PARTIAL"
)

// combinedDatasets 返回规则要求先合计的数据集：计算规则的同一分句点名了至少两个适用数据集，且说明要相加。
// names 为各数据集的名称与别名。没有这类要求时返回 nil。
func combinedDatasets(card engine.RuleCard, datasets []string, names map[string][]string) []string {
	if card.Category != "" && card.Category != engine.CardCalculation {
		return nil
	}
	for _, sentence := range sentenceBreak.Split(card.Instruction, -1) {
		if subtractEach.MatchString(sentence) {
			continue
		}
		for _, clause := range combineBreak.Split(sentence, -1) {
			if separateCue.MatchString(clause) {
				continue
			}
			for _, part := range totalParts(clause) {
				if !combineCue.MatchString(part) {
					continue
				}
				if named := namedDatasets(part, datasets, names); len(named) > 1 {
					return named
				}
			}
		}
	}
	return nil
}

// totalParts 把分句拆成各自成立的合计：相减的两侧分开看；写了几个各有名称的合计时，再按顿号逐个看。
// 「把退货单的数量合计为退货总数、调拨单的数量合计为调拨总数」是两个合计，把两张单据相加会得到没有意义的数。
func totalParts(clause string) []string {
	var out []string
	for _, side := range subtractBetween.Split(clause, -1) {
		if len(ownTotal.FindAllString(side, 2)) > 1 {
			out = append(out, strings.Split(side, "、")...)
		} else {
			out = append(out, side)
		}
	}
	return out
}

// namedDatasets 按顺序列出文字中点名的数据集。先匹配较长的名称并抹去，避免「订单」误认「经销订单」。
func namedDatasets(text string, datasets []string, names map[string][]string) []string {
	type entry struct{ id, name string }
	var entries []entry
	for _, id := range datasets {
		for _, name := range names[id] {
			if name = strings.TrimSpace(name); name != "" {
				entries = append(entries, entry{id, name})
			}
		}
	}
	slices.SortStableFunc(entries, func(a, b entry) int { return len(b.name) - len(a.name) })
	found := map[string]bool{}
	for _, e := range entries {
		if strings.Contains(text, e.name) {
			found[e.id] = true
			text = strings.ReplaceAll(text, e.name, "\x00")
		}
	}
	return slices.DeleteFunc(slices.Clone(datasets), func(id string) bool { return !found[id] })
}

// datasetNames 汇总各数据集的名称与被并入的别名，供识别规则文字中的数据集。
func (h *ruleConfigMCPHandler) datasetNames() map[string][]string {
	out := map[string][]string{}
	for _, in := range h.job.inputs {
		out[in.ID] = append([]string{in.Name}, h.job.aliasesOf(in.ID)...)
	}
	return out
}

// combinedNotice 告诉设计者这条规则须先合计哪些数据集。
func combinedNotice(datasets []string) string {
	return fmt.Sprintf("本规则须先把 %s 的数值合计再计算，不能各数据集分别计算。先分别汇总到规则的粒度，再从适用范围内的一个数据集出发，用 join 的 with「步骤名称@d编号」逐个并入，"+
		"用 derive 相加后再算比率。只要有一份结果纳入全部数据集即为落实，不必为每个数据集各做一份，也无须豁免。"+
		"合并的步骤只把其中一个数据集写入适用范围：套用到每个数据集时，会把自己重复相加并漏掉其他数据集。", strings.Join(datasets, "、"))
}

// mergedNotice 告诉设计者整理的步骤要求合并哪些数据集。合并后可能相加，也可能相减或相除，运算以规则原文为准。
func mergedNotice(datasets []string) string {
	return fmt.Sprintf("本规则须把 %s 合并到同一份结果再计算，运算（相加、相减或相除）以规则原文为准。先把各数据集整理到规则的粒度，再从其中一个数据集出发，用 join 的 with「步骤名称@d编号」和 prefix 并入其余数据集，"+
		"用带前缀的字段计算。两边都只有一行而编码、名称不同时，各先用 derive 写一个相同的常量字段（如 expr 为 1）再按它关联。"+
		"合并的步骤只把其中一个数据集写入适用范围：套用到每个数据集时，同名字段取的是同一份数据，相减恒为 0。", strings.Join(datasets, "、"))
}

// withJoinSources 为没有剩余行的结果补上它关联过的数据集。这项记录随各行保存，全部行被筛去或关联没有匹配时会丢失，
// 核对时便误报「漏了合并」，把设计者引向重写关联，而真正的原因是规则没有命中，或关联键、筛选写错。
// 返回新的列表，被补充的结果是副本，不改动加工结果本身。
func withJoinSources(active []*processedDataset) []*processedDataset {
	byID := map[string]*processedDataset{}
	for _, p := range active {
		byID[p.ID] = p
	}
	var collect func(p *processedDataset, into map[string]string, depth int)
	collect = func(p *processedDataset, into map[string]string, depth int) {
		if p == nil || depth > len(active) {
			return
		}
		for id, name := range p.JoinedNames {
			into[id] = name
		}
		collect(byID[p.Input], into, depth+1)
		for _, step := range expandSteps(p.Steps) {
			if step.Op != "join" {
				continue
			}
			source, _ := step.Detail["source"].(string)
			with, _ := step.Detail["with"].(string)
			if source != "" {
				into[source] = source
			}
			collect(byID[with], into, depth+1)
		}
	}
	out := slices.Clone(active)
	for i, p := range out {
		if len(p.Rows) > 0 || len(p.JoinedNames) > 0 {
			continue
		}
		names := map[string]string{}
		collect(p, names, 0)
		// 与自己关联不算并入其他数据集。
		if delete(names, p.Source); len(names) > 0 {
			filled := *p
			filled.JoinedNames = names
			out[i] = &filled
		}
	}
	return out
}

// reaches 判断结果是否用到某个数据集：起始数据集，或经 join 并入的数据集。
func (p *processedDataset) reaches(dataset string) bool {
	_, joined := p.JoinedNames[dataset]
	return joined || p.Source == dataset
}

// combinedResults 返回标注了规则、且纳入 group 中全部数据集的结果。
func combinedResults(active []*processedDataset, card logicCardRef, group []string) []*processedDataset {
	return slices.DeleteFunc(slices.Clone(active), func(p *processedDataset) bool {
		return !p.citesRule(card.ID) || !slices.Contains(card.Datasets, p.Source) ||
			slices.ContainsFunc(group, func(id string) bool { return !p.reaches(id) })
	})
}

// coveredByCombined 判断规则在 dataset 上是否已由跨数据集的结果落实。同一条草稿拆出的排序等展示规则
// 作用于合并后的结果，同样不要求在各数据集上单独实现。
func coveredByCombined(active []*processedDataset, cards []logicCardRef, card logicCardRef, dataset string) bool {
	for _, owner := range cards {
		if len(owner.together()) == 0 || owner.ID != card.ID && !(card.Card.Category == engine.CardDisplay &&
			slices.ContainsFunc(card.Card.SourceRuleIDs, func(id string) bool { return slices.Contains(owner.Card.SourceRuleIDs, id) })) {
			continue
		}
		for _, group := range owner.together() {
			if slices.ContainsFunc(combinedResults(active, owner, group), func(p *processedDataset) bool {
				return p.citesRule(card.ID) && p.reaches(dataset)
			}) {
				return true
			}
		}
	}
	return false
}

// together 返回须合并的各组数据集，每组必须出现在同一份结果中：规则文字要求先合计的，或整理的步骤要求合并的。
func (c logicCardRef) together() [][]string {
	if len(c.Combined) > 0 {
		return [][]string{c.Combined}
	}
	return c.Merge
}

// markMerged 按润色时整理的合并步骤补全规则须合并的数据集。指标与部分规则的文字没有逐一点名数据集，
// 例如「各渠道销售金额占四渠道合计的比重」，只看文字会要求每个数据集各做一份，算出各自占自己 100% 的结果。
// 同一规则在几种用途中合并的数据集不同时（两个地区各自用一对数据集相减），每组都是一项要求，逐组核对。
// 独立重算没有整理的步骤，不受影响。
func (h *ruleConfigMCPHandler) markMerged(refs []logicCardRef) {
	merges := map[string][][]string{}
	for _, f := range h.ruleOptimization().Flows {
		ids := h.flowDatasets(f)
		// 部分数据集不在本次任务中时，合并不完整，不作要求。
		if !f.Merged() || len(ids) < len(f.Datasets) {
			continue
		}
		for _, s := range f.Steps {
			if s.Category != engine.FlowMerge {
				continue
			}
			for _, ref := range s.Rules {
				merges[ref] = append(merges[ref], ids)
			}
		}
	}
	for i := range refs {
		r := &refs[i]
		if len(r.Combined) > 0 || r.Card.Category != "" && r.Card.Category != engine.CardCalculation {
			continue
		}
		for _, ids := range merges[r.ID] {
			// 含有规则适用范围以外的数据集时，规则无法在合并结果上核对，不作要求。
			outside := slices.ContainsFunc(ids, func(id string) bool { return !slices.Contains(r.Datasets, id) })
			if !outside && !slices.ContainsFunc(r.Merge, func(g []string) bool { return slices.Equal(g, ids) }) {
				r.Merge = append(r.Merge, ids)
			}
		}
	}
}

// mergedByMetric 判断要求合并的数据集是否已按指标分别合并齐全：「全球收入」「全球收入-国内」「全球收入-海外」合成收入句，
// 「全球利润-…」合成利润句，两种指标本来就不相加，不必放进同一份结果。每个指标须有至少两个数据集，并有一份结果纳入其全部；
// 同一指标的数据集分散在几份结果中，仍是漏了合并。
func mergedByMetric(card logicCardRef, active []*processedDataset, group []string, names map[string]string) bool {
	metrics := map[string][]string{}
	for _, id := range group {
		metric := nameSeparators.Split(strings.TrimSpace(names[id]), 2)[0]
		if metric == "" {
			return false
		}
		metrics[metric] = append(metrics[metric], id)
	}
	if len(metrics) < 2 {
		return false
	}
	for _, ids := range metrics {
		if len(ids) < 2 || len(combinedResults(active, card, ids)) == 0 {
			return false
		}
	}
	return true
}

// checkMerged 核对整理的步骤要求合并的规则：至少一份结果纳入全部数据集，且没有只合并了一部分的输出。
// 单个数据集的小计可以另外交付。数值仍由各数据集自己的断言核对。
// names 是各数据集的名称，用来区分指标。
func checkMerged(card logicCardRef, active []*processedDataset, skip map[string]bool, names map[string]string, report *verificationReport, rv *ruleVerification) {
	// 关联清单不含结果自己的数据集，把自己重复并入要从关联步骤判断。
	sources := map[string]string{}
	for _, p := range active {
		sources[p.ID] = p.Source
	}
	for _, p := range active {
		if skip[p.ID] || !p.citesRule(card.ID) {
			continue
		}
		// 已完整合并其中一组的结果，不因与另一组有相同的数据集而判为漏合并。
		if slices.ContainsFunc(card.Merge, func(group []string) bool {
			return !slices.ContainsFunc(group, func(id string) bool { return !p.reaches(id) })
		}) {
			continue
		}
		for _, group := range card.Merge {
			// 没有并入任何成员的是小计；并入了成员却不齐全，包括只并入自己，才是漏了合并。
			joined := slices.ContainsFunc(group, func(id string) bool { _, ok := p.JoinedNames[id]; return ok }) ||
				slices.ContainsFunc(p.Steps, func(s processedStepLog) bool {
					with, _ := s.Detail["with"].(string)
					return s.Op == "join" && (slices.Contains(group, with) || slices.Contains(group, sources[with]))
				})
			if joined && mergedByMetric(card, active, group, names) {
				report.warn(combinedTotalPartial, card.ID, p.ID, "", fmt.Sprintf("规则 %s「%s」按指标分成几份结果，每份各自合并了该指标的全部数据集，没有放进同一份结果。请确认规则不需要在不同指标之间计算。", card.ID, card.Card.Title))
				break
			}
			if joined {
				lacks := slices.DeleteFunc(slices.Clone(group), p.reaches)
				report.fail(combinedTotalPartial, card.ID, p.ID, "", fmt.Sprintf("%s 合并数据集计算规则 %s「%s」时漏了 %s，合计与占比都不正确。%s请删去这份结果或补齐。",
					p.ID, card.ID, card.Card.Title, strings.Join(lacks, "、"), mergedNotice(group)))
				break
			}
		}
	}
	if len(rv.Implementations) == 0 {
		return
	}
	for _, group := range card.Merge {
		if len(combinedResults(active, card, group)) == 0 && !mergedByMetric(card, active, group, names) {
			report.fail(combinedTotalMissing, card.ID, "", "", fmt.Sprintf("规则 %s「%s」没有纳入全部数据集的结果。%s", card.ID, card.Card.Title, mergedNotice(group)))
		}
	}
}

// combinedFields 列出可以核对的合计：每个待合计的数据集都有同名结果字段的 total 断言。
// 返回字段到各数据集断言的对应，断言提供源字段与取数条件。
func combinedFields(card logicCardRef) (fields []string, parts map[string]map[string]engine.RuleAssertion) {
	parts = map[string]map[string]engine.RuleAssertion{}
	for _, a := range card.Assertions {
		if a.Kind != engine.AssertionTotal || a.Disabled {
			continue
		}
		for _, id := range card.Combined {
			if a.DatasetID != "" && a.DatasetID != id {
				continue
			}
			if parts[a.ResultField] == nil {
				parts[a.ResultField] = map[string]engine.RuleAssertion{}
				fields = append(fields, a.ResultField)
			}
			if _, ok := parts[a.ResultField][id]; !ok {
				parts[a.ResultField][id] = a
			}
		}
	}
	return slices.DeleteFunc(fields, func(f string) bool { return len(parts[f]) < len(card.Combined) }), parts
}

// preferredReading 按数据集选用核对项：复核者写了的用复核结果，否则用润色结果，与最终采纳的顺序一致。
func preferredReading(datasets []string, mine, theirs []engine.RuleAssertion) []engine.RuleAssertion {
	var out []engine.RuleAssertion
	for _, ds := range datasets {
		if own := onDataset(mine, ds); len(own) > 0 {
			out = append(out, own...)
		} else {
			out = append(out, onDataset(theirs, ds)...)
		}
	}
	return out
}

// totalMeasure 标识一条合计统计的内容：统计方式、源字段的业务名称、单位换算与条件。名称相同的字段在不同数据集中
// 编码可能不同，因此按业务名称比较；条件不同的（全部工单与其中超时的工单）不是同一项合计。
func totalMeasure(ds optimizationDataset, a engine.RuleAssertion) string {
	label := func(field string) string {
		for _, f := range ds.Fields {
			if f.Field == field && strings.TrimSpace(f.Label) != "" {
				return strings.TrimSpace(f.Label)
			}
		}
		return field
	}
	var conds []string
	for _, c := range a.Conditions {
		c.Field = label(c.Field)
		conds = append(conds, conditionKey(c))
	}
	slices.Sort(conds)
	metric, source := "count", ""
	if a.Metric != "count" {
		metric, source = "sum", label(a.SourceField)
	}
	match := "all"
	if len(conds) > 1 && strings.EqualFold(strings.TrimSpace(a.Match), "any") {
		match = "any"
	}
	return strings.Join([]string{metric, source, fmt.Sprint(a.DivideBy), match, strings.Join(conds, "\x01")}, "\x02")
}

// completeCombinedTotals 让规则要求先合计的每个数据集都有同名的合计核对项，否则无法独立求和，结论只能标为未验证。
// 同一项合计在个别数据集上换了叫法（「销售金额」与「销售金额合计」）时统一为多数使用的名称；缺少的从 spare
// （润色与复核各自写过的核对项）中补回。统计内容须完全相同，不凭名称相近推断。返回仍然缺少的数据集名称。
func completeCombinedTotals(card *engine.RuleCard, datasets []string, fields map[string]optimizationDataset, spare []engine.RuleAssertion) []string {
	names := map[string][]string{}
	for _, id := range datasets {
		names[id] = []string{fields[id].Name}
	}
	combined := combinedDatasets(*card, datasets, names)
	if len(combined) == 0 {
		return nil
	}
	if done, _ := combinedFields(logicCardRef{Assertions: card.Assertions, Combined: combined}); len(done) > 0 {
		return nil
	}
	// 多数数据集使用的合计名称作为统一名称，并记下它统计的内容。
	uses, order := map[string]map[string]bool{}, []string{}
	for _, a := range card.Assertions {
		if a.Kind != engine.AssertionTotal || a.Disabled || !slices.Contains(combined, a.DatasetID) {
			continue
		}
		if uses[a.ResultField] == nil {
			uses[a.ResultField] = map[string]bool{}
			order = append(order, a.ResultField)
		}
		uses[a.ResultField][a.DatasetID] = true
	}
	name := ""
	for _, field := range order {
		if name == "" || len(uses[field]) > len(uses[name]) {
			name = field
		}
	}
	measures := map[string]bool{}
	for _, a := range card.Assertions {
		if a.Kind == engine.AssertionTotal && a.ResultField == name && slices.Contains(combined, a.DatasetID) {
			measures[totalMeasure(fields[a.DatasetID], a)] = true
		}
	}
	same := func(id string) func(engine.RuleAssertion) bool {
		return func(a engine.RuleAssertion) bool {
			return a.Kind == engine.AssertionTotal && !a.Disabled && a.DatasetID == id && measures[totalMeasure(fields[id], a)]
		}
	}
	card.Assertions = slices.Clone(card.Assertions)
	var missing []string
	for _, id := range combined {
		if uses[name][id] {
			continue
		}
		if i := slices.IndexFunc(card.Assertions, same(id)); i >= 0 {
			card.Assertions[i].ResultField = name
			continue
		}
		if i := slices.IndexFunc(spare, same(id)); i >= 0 {
			a := spare[i]
			a.ResultField = name
			own := append(onDataset(card.Assertions, id), a)
			if q, _ := qualifyReading(fields[id], id, own, nil); len(own) <= engine.MaxCardAssertions && q.Status != engine.QualificationInvalid {
				card.Assertions = append(card.Assertions, a)
				continue
			}
		}
		missing = append(missing, fields[id].Name)
	}
	return missing
}

// combinedTotalsFeedback 请复核者为缺少合计核对项的数据集补写。
func combinedTotalsFeedback(missing []string) string {
	return fmt.Sprintf("规则要求先把多个数据集的数值合计再计算，但「%s」没有与其他数据集同名的 total，平台无法独立求和。请为每个待合计的数据集各写一条 total，resultField 使用同一个名称，conditions 写明该数据集的筛选口径。",
		strings.Join(missing, "」「"))
}

// partOfCombined 判断断言是否只是合计的一个组成部分。合并后的结果不等于单个数据集的合计，不能再逐个比较。
func partOfCombined(card logicCardRef, a engine.RuleAssertion, dataset string) bool {
	return a.Kind == engine.AssertionTotal && slices.Contains(card.Combined, dataset)
}

// checkCombined 核对一条须先合计的规则：有没有纳入全部数据集的结果，有没有只用一部分数据集就计算的输出，
// 以及合计是否等于各数据集源数据之和。excluded 返回其他筛选规则在该数据集上排除的源行。
func checkCombined(card logicCardRef, byID map[string]conclusionDatasetInput, active []*processedDataset,
	excluded func(dataset string, row int) bool, report *verificationReport, rv *ruleVerification) {
	if len(card.together()) == 0 {
		return
	}
	summaries := make([]processedDatasetSummary, len(active))
	for i, p := range active {
		summaries[i] = p.summary(0)
	}
	skip := intermediateIDs(summaries)
	if len(card.Combined) == 0 {
		names := make(map[string]string, len(byID))
		for id, in := range byID {
			names[id] = in.Name
		}
		checkMerged(card, active, skip, names, report, rv)
		return
	}
	for _, p := range active {
		if skip[p.ID] || !p.citesRule(card.ID) {
			continue
		}
		used := slices.DeleteFunc(slices.Clone(card.Combined), func(id string) bool { return !p.reaches(id) })
		// 单个数据集的小计可以另外交付；与规则中的其他数据集（如预算）一起计算时，才是漏了合计。
		other := slices.ContainsFunc(card.Datasets, func(id string) bool { return !slices.Contains(card.Combined, id) && p.reaches(id) })
		if other && len(used) > 0 && len(used) < len(card.Combined) {
			report.fail(combinedTotalPartial, card.ID, p.ID, "", fmt.Sprintf("%s 只用了 %s 就计算规则 %s「%s」，漏了其余数据集。%s不需要的分数据集结果请删去。",
				p.ID, strings.Join(used, "、"), card.ID, card.Card.Title, combinedNotice(card.Combined)))
		}
	}
	results := combinedResults(active, card, card.Combined)
	if len(results) == 0 {
		// 没有任何实现时已由 RULE_NOT_IMPLEMENTED 报告，不重复。
		if len(rv.Implementations) > 0 {
			report.fail(combinedTotalMissing, card.ID, "", "", fmt.Sprintf("规则 %s「%s」没有纳入全部数据集的结果。%s", card.ID, card.Card.Title, combinedNotice(card.Combined)))
		}
		return
	}
	fields, parts := combinedFields(card)
	if len(fields) == 0 {
		// 指出缺少哪些数据集的合计，作者与排查者不必自行比对。
		var lacking []string
		for _, id := range card.Combined {
			if !slices.ContainsFunc(card.Assertions, func(a engine.RuleAssertion) bool {
				return a.Kind == engine.AssertionTotal && !a.Disabled && (a.DatasetID == "" || a.DatasetID == id)
			}) {
				lacking = append(lacking, byID[id].Name)
			}
		}
		reason := "各数据集的合计核对项名称不一致"
		if len(lacking) > 0 {
			reason = "规则缺少「" + strings.Join(lacking, "」「") + "」的合计核对项"
		}
		rv.Assertions = append(rv.Assertions, assertionResult{ID: combinedTotalID, Kind: engine.AssertionTotal, Description: "跨数据集合计与源数据一致",
			Source: card.AssertionSource, Dataset: results[0].Source, Processed: results[0].ID, Status: assertionNotApplicable, Detail: reason + "，无法独立求和；重新润色规则后可补全"})
	}
	for _, field := range fields {
		var checked []assertionResult
		for _, p := range results {
			res := evaluateCombined(card, field, parts[field], byID, p, excluded)
			res.Source = card.AssertionSource
			checked = append(checked, res)
		}
		// 一份结果已能核对时，其余缺少该字段的结果不必列出。
		if slices.ContainsFunc(checked, func(r assertionResult) bool { return r.Status != assertionNotApplicable }) {
			checked = slices.DeleteFunc(checked, func(r assertionResult) bool { return r.Status == assertionNotApplicable })
		}
		for _, res := range checked {
			rv.Assertions = append(rv.Assertions, res)
			switch res.Status {
			case assertionFailed:
				report.fail("ASSERTION_FAILED", card.ID, res.Processed, res.ID, fmt.Sprintf("规则 %s 的跨数据集合计在 %s 上未通过：%s", card.ID, res.Processed, res.Detail))
			case assertionNotApplicable:
				report.warn("ASSERTION_NOT_APPLICABLE", card.ID, res.Processed, res.ID, fmt.Sprintf("规则 %s 的跨数据集合计无法在 %s 上检查：%s", card.ID, res.Processed, res.Detail))
			}
		}
	}
}

// evaluateCombined 比较一份结果的合计与各数据集源数据之和。结果没有同名字段时，在数值列中查找合计相符的一列；
// 仍找不到则无法判断是命名不同还是算错，记为无法检查。
func evaluateCombined(card logicCardRef, field string, parts map[string]engine.RuleAssertion, byID map[string]conclusionDatasetInput,
	p *processedDataset, excluded func(dataset string, row int) bool) assertionResult {
	res := assertionResult{ID: combinedTotalID + ":" + field, Kind: engine.AssertionTotal, Dataset: p.Source, Processed: p.ID,
		Description: fmt.Sprintf("%s 的「%s」合计与源数据之和一致", strings.Join(card.Combined, "、"), field), Status: assertionNotApplicable}
	if truncatedSteps(p.Steps) || p.BeforeGroupFilter != nil {
		res.Detail = "结果只保留了部分对象，合计无法与全量重算对比"
		res.truncatedSkip = true
		return res
	}
	column, named := resolveDatasetColumn(p.Columns, firstRow(p.Rows), field)
	unit := ""
	if named {
		unit = fieldUnit(p.Columns, column)
	}
	expected := new(big.Rat)
	for _, id := range card.Combined {
		sum, err := sourceTotal(parts[id], byID[id], unit, func(row int) bool { return excluded(id, row) })
		if err != nil {
			res.Detail = id + "：" + err.Error()
			return res
		}
		expected.Add(expected, sum)
	}
	if !named {
		for _, c := range p.Columns {
			actual, ok := columnTotal(p, c.Field)
			if ok && expected.Sign() != 0 && (ratClose(actual, expected) || ratClose(new(big.Rat).Mul(actual, big.NewRat(10_000, 1)), expected)) {
				res.Status, res.Detail = assertionPassed, fmt.Sprintf("「%s」合计 %s 与各数据集源数据之和一致", c.Field, formatRatValue(actual))
				return res
			}
		}
		res.missingField = true
		res.Detail = fmt.Sprintf("加工结果中没有字段「%s」，也没有合计相符的数值列；请以该名称保留各数据集相加后的数值", field)
		return res
	}
	actual, _ := columnTotal(p, column)
	matched := ratClose(actual, expected)
	if first := parts[card.Combined[0]]; !matched && unit == "" && first.DivideBy == 0 && first.Metric != "count" {
		if _, d := impliedResultUnit(engine.RuleAssertion{ResultField: column}); d != nil {
			matched = ratClose(actual, new(big.Rat).Quo(expected, d))
		}
	}
	if matched {
		res.Status, res.Detail = assertionPassed, fmt.Sprintf("结果合计 %s 与各数据集源数据之和一致", formatRatValue(actual))
		return res
	}
	res.Status = assertionFailed
	res.Detail = fmt.Sprintf("结果中「%s」合计为 %s，%s 的源数据之和应为 %s。请确认每个数据集都已相加，并且关联没有丢失或留空部分对象",
		column, formatRatValue(actual), strings.Join(card.Combined, "、"), formatRatValue(expected))
	return res
}

// renamedTotal 核对合计列换了叫法的结果，例如规则写「销售金额合计」、结果列名为「渠道销售金额」。与跨数据集合计的
// 处理一致：某个加工得出的数值列合计与源数据独立重算的结果相符即算核对过，返回说明；没有相符的列时返回空，仍记为无法检查。
// 源数据原有的列不算：明细结果中该列的合计必然等于源数据之和，相符不能说明汇总正确。
func renamedTotal(card logicCardRef, a engine.RuleAssertion, dataset string, p *processedDataset, byID map[string]conclusionDatasetInput,
	excluded func(dataset string, row int) bool) string {
	card.Combined = []string{dataset}
	computed := *p
	computed.Columns = slices.DeleteFunc(slices.Clone(p.Columns), func(c engine.Column) bool {
		return slices.ContainsFunc(byID[dataset].Columns, func(s engine.Column) bool { return s.Field == c.Field })
	})
	res := evaluateCombined(card, a.ResultField, map[string]engine.RuleAssertion{dataset: a}, byID, &computed, excluded)
	if res.Status != assertionPassed {
		return ""
	}
	return fmt.Sprintf("结果没有名为「%s」的字段，按数值核对：%s", a.ResultField, res.Detail)
}

// mergedTotal 核对把几个数据集相加、合计列仍用原名的结果，例如「全渠道区域汇总」从门店出发并入其他渠道，列名同样是
// 「销售金额合计」。规则没有要求先合计时，这类结果会被拿去与起始的单个数据集比较，正确的合计反而不通过。
// 参与求和的是结果确实并入、且规则为其写了同名合计的全部数据集；与它们的源数据之和一致时返回说明，否则返回空，仍按不符处理。
func mergedTotal(card logicCardRef, a engine.RuleAssertion, dataset string, p *processedDataset, byID map[string]conclusionDatasetInput,
	excluded func(dataset string, row int) bool) string {
	parts := map[string]engine.RuleAssertion{dataset: a}
	merged := []string{dataset}
	for _, id := range card.Datasets {
		if _, joined := p.JoinedNames[id]; !joined || id == dataset {
			continue
		}
		at := slices.IndexFunc(card.Assertions, func(o engine.RuleAssertion) bool {
			return o.Kind == engine.AssertionTotal && !o.Disabled && o.ResultField == a.ResultField && o.Metric == a.Metric && (o.DatasetID == "" || o.DatasetID == id)
		})
		if at >= 0 {
			parts[id] = card.Assertions[at]
			merged = append(merged, id)
		}
	}
	if len(merged) < 2 {
		return ""
	}
	card.Combined = merged
	if res := evaluateCombined(card, a.ResultField, parts, byID, p, excluded); res.Status == assertionPassed {
		return fmt.Sprintf("结果合并了 %s，%s", strings.Join(merged, "、"), res.Detail)
	}
	return ""
}

// columnTotal 是结果中一列的合计；没有任何数值时第二个返回值为 false。
func columnTotal(p *processedDataset, field string) (*big.Rat, bool) {
	total, numeric := new(big.Rat), false
	for _, row := range p.Rows {
		if v, ok := parseMCPRat(row[field]); ok {
			total.Add(total, v)
			numeric = true
		}
	}
	return total, numeric
}

// sourceTotal 按断言的条件与字段在源数据上求和或计数，并换算为结果列的单位 to。
func sourceTotal(a engine.RuleAssertion, src conclusionDatasetInput, to string, excluded func(row int) bool) (*big.Rat, error) {
	conds, err := compileAssertionConditions(src, a.Conditions)
	if err != nil {
		return nil, err
	}
	count := a.Metric == "count"
	field := ""
	if !count {
		var ok bool
		if field, ok = resolveDatasetColumn(src.Columns, firstRow(src.Rows), a.SourceField); !ok {
			return nil, fmt.Errorf("源数据集中没有字段「%s」", a.SourceField)
		}
	}
	anyMatch := strings.EqualFold(strings.TrimSpace(a.Match), "any")
	total := new(big.Rat)
	for i, row := range src.Rows {
		if excluded(i+1) || len(conds) > 0 && !matchConditions(row, conds, anyMatch) {
			continue
		}
		if count {
			total.Add(total, big.NewRat(1, 1))
		} else if v, ok := parseMCPRat(row[field]); ok {
			total.Add(total, v)
		}
	}
	if d := unitAssertionDivisor(a, fieldUnit(src.Columns, field), to); d != nil {
		total.Quo(total, d)
	}
	return total, nil
}

// uncheckedAssertions 统计规则中一次也没能核对的断言。同一断言在一份结果上核对过即不计；因规则自身的汇总后筛选
// 而不可比、或因 SQL 步骤缺少血缘（另有说明）的也不计。没有实现的规则由其他检查报告。
func uncheckedAssertions(results []assertionResult, expected func(assertionResult) bool) int {
	type key struct{ id, dataset string }
	open := map[key]bool{}
	for _, r := range results {
		k := key{r.ID, r.Dataset}
		switch {
		case r.Status == assertionPassed || r.Status == assertionFailed || expected(r):
			open[k] = false
		case r.Status == assertionNotApplicable:
			if _, seen := open[k]; !seen {
				open[k] = true
			}
		}
	}
	n := 0
	for _, unresolved := range open {
		if unresolved {
			n++
		}
	}
	return n
}
