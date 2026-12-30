package platform

import (
	"maps"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// 增量编排：改了部分规则或数据集时，沿用上次的加工设计，智能体只处理有变化的步骤（见 inheritedDesign）。
//
//   - 沿用的是设计而不是结果：平台在本次读取的数据上重新执行，数据更新后结果同样更新；
//   - 引用了已改动规则或已移除数据集的步骤连同下游一并去掉，由智能体重新设计；
//   - 沿用的步骤与新步骤一起按当前全部规则与输出核验；
//   - 没有任何变化时不沿用：作者再次点击编排，是希望重新得到一份结果。

// resultPreviewBudget 是上下文中直接附带加工结果的体积上限，超过时减少每个结果的预览行数。
const resultPreviewBudget = 24 << 10

// ruleState 是一次编排所依据的规则摘要，随预览历史保存，供下一次编排判断哪些数据集没有变化。
type ruleState struct {
	// Cards 是规则编号（L1、S1、M1）到内容摘要的对应。规则增删后编号会改变，靠摘要找到新的编号。
	Cards map[string]string `json:"cards,omitempty"`
	// Datasets 是数据集范围标识到摘要的对应，摘要涵盖配置、字段、参数与适用的规则。
	Datasets map[string]string `json:"datasets,omitempty"`
	// Design 是设计思路的摘要。
	Design string `json:"design,omitempty"`
}

// incrementalBase 是可供沿用的上次编排：当时的规则摘要与结论中保存的加工步骤。
type incrementalBase struct {
	state  *ruleState
	report *topicConclusionReport
}

// newRuleState 计算当前编排的规则摘要。datasets 是单元的数据集配置，按范围标识索引。
func newRuleState(job *unitAnalysisJob, datasets map[string]engine.Dataset) *ruleState {
	state := &ruleState{Cards: map[string]string{}, Datasets: map[string]string{}, Design: jsonFingerprint(job.design)}
	applied := map[string][]string{}
	for _, ref := range newRuleConfigMCPHandler(job).chainCardRefs() {
		// 适用范围不计入规则摘要，而由各数据集的规则清单体现：给单元增加数据集时，其余数据集不受影响。
		digest := jsonFingerprint([]string{ref.ID[:1], ref.Card.Category, strings.TrimSpace(ref.Card.Instruction)})
		state.Cards[ref.ID] = digest
		for _, id := range ref.Datasets {
			applied[id] = append(applied[id], digest)
		}
	}
	params := make([][2]any, 0, len(job.params))
	for _, p := range job.params {
		params = append(params, [2]any{p.Code, p.Value})
	}
	for _, in := range job.inputs {
		columns := make([][2]string, 0, len(in.Columns))
		for _, c := range in.Columns {
			columns = append(columns, [2]string{c.Field, c.Type})
		}
		rules := applied[in.ID]
		slices.Sort(rules)
		state.Datasets[in.Dataset] = jsonFingerprint([]any{datasets[in.Dataset], columns, params, rules})
	}
	return state
}

// renumbered 把上次的规则编号对应到当前编号。内容相同的规则按先后配对，数量不同时无法确定对应关系，不列入。
func (now *ruleState) renumbered(before *ruleState) map[string]string {
	byDigest := func(cards map[string]string) map[string][]string {
		out := map[string][]string{}
		for _, id := range slices.SortedFunc(maps.Keys(cards), func(a, b string) int { return refOrdinal(a) - refOrdinal(b) }) {
			out[cards[id]] = append(out[cards[id]], id)
		}
		return out
	}
	current, out := byDigest(now.Cards), map[string]string{}
	for digest, ids := range byDigest(before.Cards) {
		if len(current[digest]) != len(ids) {
			continue
		}
		for i, id := range ids {
			out[id] = current[digest][i]
		}
	}
	return out
}

// refOrdinal 是规则编号中的序号（M12 为 12）。
func refOrdinal(id string) int { return cardOrdinal(strings.TrimPrefix(id, "M")) }

// reusable 判断一次编排能否作为沿用的依据：加工核验、数字出处与表述都已通过。
// 独立重算的差异不影响沿用：重算每次都会重新进行，差异仍会提示作者确认。
func (base *incrementalBase) reusable() bool {
	if base == nil || base.state == nil || base.report == nil || base.report.Verification == nil || len(unverifiedReasons(base.report)) > 0 {
		return false
	}
	return slices.Contains([]string{verificationPassed, verificationWarnings}, base.report.Verification.Status)
}

// resultPreviews 列出符合条件的最终加工结果及其数据行与用途，供撰写时直接引用。只给清单时，智能体会逐个查询，
// 每个数据集多一次往返。行内只保留 _row 与字段值，步骤和来源行需要时可另行查询。
func (h *ruleConfigMCPHandler) resultPreviews(include func(*processedDataset) bool) body {
	results := []body{}
	tables := map[string]bool{}
	for _, t := range h.resultTables() {
		tables[t.id] = true
	}
	h.mu.Lock()
	for _, p := range h.processed {
		if !tables[p.ID] || !include(p) {
			continue
		}
		rows := make([]body, 0, min(len(p.Rows), mcpProcessDefaultLimit))
		for i, source := range p.Rows[:cap(rows)] {
			row := body{"_row": i + 1}
			for k, v := range source {
				row[k] = transportScalar(v)
			}
			rows = append(rows, row)
		}
		entry := body{"id": p.ID, "name": p.Name, "source": p.Source, "rules": p.citedRules(), "rowCount": len(p.Rows), "returnedRows": len(rows), "rows": rows}
		if output := h.design.Output(recipeOf(p.Name)); output != nil {
			entry["grain"], entry["usedBy"] = output.Grain, output.UsedBy
		}
		if p.selection != "" {
			entry["selection"] = selectionNotice(p.selection, p.Columns)
		}
		results = append(results, entry)
	}
	h.mu.Unlock()
	out := body{"results": results}
	fitResultRows(out, results, resultPreviewBudget)
	return out
}

// citedRules 按出现顺序列出加工步骤标注的规则编号。
func (p *processedDataset) citedRules() []string {
	var rules []string
	for _, step := range p.Steps {
		for _, ref := range ruleRefs(step.RuleRef) {
			if !slices.Contains(rules, ref) {
				rules = append(rules, ref)
			}
		}
	}
	return rules
}
