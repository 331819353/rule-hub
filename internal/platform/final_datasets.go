package platform

import "slices"

// implementsRule 判断结果集是否落实了作者的规则（L、S 编号）。只标注指标需求（M）或没有标注的结果集，
// 是为撰写结论另取的数字，例如从各月汇总中取出收入最高的月份。
func (p processedDatasetSummary) implementsRule(accept func(op string) bool) bool {
	return slices.ContainsFunc(p.Steps, func(step processedStepLog) bool {
		return accept(step.Op) && slices.ContainsFunc(ruleRefs(step.RuleRef), func(ref string) bool { return ref[0] == 'L' || ref[0] == 'S' })
	})
}

// computes 判断结果集是否在输入之上产出了新内容，而不只是重新排列、筛选或取字段。
func (p processedDatasetSummary) computes() bool {
	return slices.ContainsFunc(p.Steps, func(step processedStepLog) bool {
		return !slices.Contains([]string{"sort", "select", "filter", "limit"}, step.Op)
	})
}

// intermediateIDs 返回中间结果的编号，预览、发布、图表与对外数据共用。
//
// 被另一个落实规则的结果集使用的是中间结果。规则要求的结果即使又被取去计算辅助数字，仍是最终输出：
// 否则下游拿到的图表与数据会缺少规则真正要求的内容。自身不落实规则的结果集，只要仍被使用就是中间结果。
// 按规则排好顺序的结果集供人阅读，即使又被另一条规则引用（如再拆解未达标的对象）也是最终输出；
// 使用它的结果集只是重新排列或取字段时除外，那是同一份结果的整理。
func intermediateIDs(items []processedDatasetSummary) map[string]bool {
	// rules 落实了规则；outputs 还按规则产出了内容（汇总、计算、排序、取字段）。只按规则筛选的明细是后续统计的
	// 取数范围，被使用后仍按中间结果处理。
	known, rules, outputs, ranked := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, p := range items {
		known[p.ID] = true
		rules[p.ID] = p.implementsRule(func(string) bool { return true })
		outputs[p.ID] = p.implementsRule(func(op string) bool { return op != "filter" })
		ranked[p.ID] = p.implementsRule(func(op string) bool { return op == "sort" })
	}
	out := map[string]bool{}
	for _, p := range items {
		if p.SupersededBy != "" {
			continue
		}
		for _, id := range p.upstream() {
			if known[id] && id != p.ID && (rules[p.ID] && !(ranked[id] && p.computes()) || !outputs[id]) {
				out[id] = true
			}
		}
	}
	return out
}
