package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// 增量编排：只改了部分规则或数据集时，沿用上次预览中未受影响的加工步骤，智能体只处理有变化的数据集。
//
//   - 沿用的是步骤而不是结果：平台在本次读取的数据上重新执行，数据更新后结果同样更新；
//   - 判断依据是每个数据集适用的规则、数据集配置、字段与参数，任何一项不同就重新编排该数据集；
//   - 沿用后按当前全部规则核验，有任何不通过就全部放弃，按原流程完整编排；
//   - 没有任何变化时不沿用：作者再次点击编排，是希望重新得到一份结果。

// resultPreviewBudget 是上下文中直接附带加工结果的体积上限，超过时减少每个结果的预览行数。
const resultPreviewBudget = 24 << 10

// ruleState 是一次编排所依据的规则摘要，随预览历史保存，供下一次编排判断哪些数据集没有变化。
type ruleState struct {
	// Cards 是规则编号（L1、S1、M1）到内容摘要的对应。规则增删后编号会改变，靠摘要找到新的编号。
	Cards map[string]string `json:"cards,omitempty"`
	// Datasets 是数据集范围标识到摘要的对应，摘要涵盖配置、字段、参数与适用的规则。
	Datasets map[string]string `json:"datasets,omitempty"`
}

// incrementalBase 是可供沿用的上次编排：当时的规则摘要与结论中保存的加工步骤。
type incrementalBase struct {
	state  *ruleState
	report *topicConclusionReport
}

// newRuleState 计算当前编排的规则摘要。datasets 是单元的数据集配置，按范围标识索引。
func newRuleState(job *unitAnalysisJob, datasets map[string]engine.Dataset) *ruleState {
	state := &ruleState{Cards: map[string]string{}, Datasets: map[string]string{}}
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

// unchangedDatasets 返回与上次相比没有变化的数据集范围。全部没有变化（含没有移除数据集）时返回 nil，表示应完整编排。
func (now *ruleState) unchangedDatasets(before *ruleState) map[string]bool {
	if now == nil || before == nil {
		return nil
	}
	if maps.Equal(now.Datasets, before.Datasets) {
		return nil
	}
	out := map[string]bool{}
	for scope, digest := range now.Datasets {
		if before.Datasets[scope] == digest {
			out[scope] = true
		}
	}
	return out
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

// seedUnchanged 在编排开始前重新执行未受影响的加工步骤，返回沿用的数据集数量；不能沿用时返回 0，状态保持为空。
func (h *ruleConfigMCPHandler) seedUnchanged(ctx context.Context) int {
	job := h.job
	if !job.orchestrating || job.compiled || !job.previous.reusable() {
		return 0
	}
	before := job.previous
	unchanged := job.ruleState.unchangedDatasets(before.state)
	if len(unchanged) == 0 {
		return 0
	}
	seeded, err := h.replayUnchanged(before, unchanged)
	if err == nil && len(seeded) > 0 {
		err = h.seedProblem(seeded)
	}
	if err != nil || len(seeded) == 0 {
		h.mu.Lock()
		h.processed, h.owners, h.waivers = nil, nil, nil
		h.mu.Unlock()
		if err != nil {
			slog.InfoContext(ctx, "unit incremental discarded", "request_id", job.requestID, "title", job.title, "reason", err)
		}
		return 0
	}
	h.seeded = seeded
	slog.InfoContext(ctx, "unit incremental", "request_id", job.requestID, "title", job.title, "datasets", len(job.inputs), "reused", len(seeded), "results", len(h.processed))
	return len(seeded)
}

// replayUnchanged 按原顺序重新执行只依赖未变数据集的加工，返回可整体沿用的数据集编号。
// 某个数据集有一份结果不能沿用，就不沿用该数据集的任何结果，避免新旧步骤混在一起。
func (h *ruleConfigMCPHandler) replayUnchanged(before *incrementalBase, unchanged map[string]bool) (map[string]bool, error) {
	report, refs := before.report, h.job.ruleState.renumbered(before.state)
	byID := map[string]processedDatasetSummary{}
	for _, p := range report.ProcessedDatasets {
		byID[p.ID] = p
	}
	// current 把上次的数据集编号对应到本次，只含没有变化的。
	current := map[string]string{}
	for id, scope := range report.ChainInputs {
		if now := h.job.ids[scope]; now != "" && unchanged[scope] {
			current[id] = now
		}
	}
	// blocked 是不能沿用的起始数据集；needed 是要执行的结果，含在用结果的全部上游。
	blocked, needed := map[string]bool{}, map[string]string{}
	var collect func(id, source string, depth int) bool
	collect = func(id, source string, depth int) bool {
		p, processed := byID[id]
		if !processed {
			return current[id] != ""
		}
		if depth > len(byID) || !reusableCall(p, refs) {
			return false
		}
		for _, upstream := range p.upstream() {
			if !collect(upstream, source, depth+1) {
				return false
			}
		}
		needed[id] = source
		return true
	}
	implemented := map[string]bool{}
	for _, p := range report.ProcessedDatasets {
		if p.SupersededBy != "" {
			continue
		}
		implemented[p.Source] = true
		if !collect(p.ID, p.Source, 0) {
			blocked[p.Source] = true
		}
	}
	seeded := map[string]bool{}
	for id := range implemented {
		if now := current[id]; now != "" && !blocked[id] {
			seeded[now] = true
		}
	}

	ids := maps.Clone(current)
	for _, p := range report.ProcessedDatasets {
		if source, ok := needed[p.ID]; !ok || blocked[source] || blocked[p.Source] {
			continue
		}
		call, err := renumberCall(p.Call, ids, refs)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p.ID, err)
		}
		result := h.processDataset(call)
		structured, _ := result.StructuredContent.(body)
		if result.IsError {
			return nil, fmt.Errorf("%s: %v", p.ID, structured["error"])
		}
		ids[p.ID] = fmt.Sprint(structured["dataset"])
	}
	// 上次对这些数据集说明过的豁免理由一并沿用，否则智能体须重新说明。
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, rule := range report.Verification.Rules {
		for _, w := range rule.Waivers {
			ref, ds := refs[w.RuleRef], current[w.DatasetID]
			if ref == "" || !seeded[ds] {
				continue
			}
			if h.waivers == nil {
				h.waivers = map[string]processingWaiver{}
			}
			h.waivers[waiverKey(ref, ds)] = processingWaiver{RuleRef: ref, DatasetID: ds, Reason: w.Reason}
		}
	}
	return seeded, nil
}

// reusableCall 判断一次加工的步骤能否沿用：保存了调用，没有使用自订算子（算子可能已更新），标注的规则都还在。
func reusableCall(p processedDatasetSummary, refs map[string]string) bool {
	var args mcpProcessDatasetArgs
	if len(p.Call) == 0 || json.Unmarshal(p.Call, &args) != nil || usesScript(args.Steps) {
		return false
	}
	for _, step := range args.Steps {
		for _, ref := range ruleRefs(step.RuleRef) {
			if refs[ref] == "" {
				return false
			}
		}
	}
	return true
}

// renumberCall 把保存的加工调用换成本次的数据集编号与规则编号，其余内容保持原样。
func renumberCall(raw json.RawMessage, ids, refs map[string]string) (json.RawMessage, error) {
	var call map[string]any
	if err := decodeNumbers(raw, &call); err != nil {
		return nil, err
	}
	resolve := func(value any) (string, error) {
		id := strings.TrimSpace(fmt.Sprint(value))
		if now := ids[id]; now != "" {
			return now, nil
		}
		return "", fmt.Errorf("数据集 %s 没有对应的编号", id)
	}
	var err error
	if call["dataset"], err = resolve(call["dataset"]); err != nil {
		return nil, err
	}
	delete(call, "replaces")
	delete(call, "limit")
	steps, _ := call["steps"].([]any)
	for _, item := range steps {
		step, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if with, _ := step["with"].(string); strings.TrimSpace(with) != "" {
			if step["with"], err = resolve(with); err != nil {
				return nil, err
			}
		}
		if ref, _ := step["ruleRef"].(string); ref != "" {
			renamed := ruleRefs(ref)
			for i := range renamed {
				renamed[i] = refs[renamed[i]]
			}
			step["ruleRef"] = strings.Join(renamed, "、")
		}
	}
	return json.Marshal(call)
}

// seedProblem 按当前规则核验沿用的结果，只看沿用的数据集；有不通过项时返回原因。
func (h *ruleConfigMCPHandler) seedProblem(seeded map[string]bool) error {
	own := maps.Clone(seeded)
	h.mu.Lock()
	for _, p := range h.processed {
		own[p.ID] = true
	}
	h.mu.Unlock()
	for _, issue := range h.runVerification().Failures {
		// 同一问题可能涉及多个数据集（以逗号分隔）；还含有待编排的数据集时，由智能体继续完成。
		datasets := strings.Split(issue.Dataset, ",")
		if !slices.ContainsFunc(datasets, func(id string) bool { return !own[id] }) {
			return fmt.Errorf("%s %s %s", issue.Code, issue.RuleRef, issue.Dataset)
		}
	}
	return nil
}

// pendingNotice 说明还有哪些数据集需要加工；只移除了数据集时没有待加工的内容。
func pendingNotice(pending []string) string {
	if len(pending) == 0 {
		return "没有需要加工的内容"
	}
	return "只需加工 " + strings.Join(pending, "、")
}

// seedNotice 是进度中的说明：reused 个数据集沿用上次步骤，pending 个需要编排。
func seedNotice(reused, pending int) string {
	text := fmt.Sprintf("%d 个数据集的规则没有变化，已沿用上次的加工步骤并重新计算", reused)
	if pending == 0 {
		return text + "，正在撰写结论。"
	}
	return text + fmt.Sprintf("，只编排其余 %d 个。", pending)
}

// resultPreviews 列出符合条件的在用加工结果及其数据行，供汇总与增量编排直接引用。只给清单时，智能体会逐个查询，
// 每个数据集多一次往返。行内只保留 _row 与字段值，步骤和来源行需要时可另行查询。
func (h *ruleConfigMCPHandler) resultPreviews(include func(*processedDataset) bool) body {
	results := []body{}
	h.mu.Lock()
	for _, p := range h.processed {
		if p.SupersededBy != "" || !include(p) {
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
		entry := body{"id": p.ID, "builtBy": stageName(h.owners[p.ID]), "name": p.Name, "source": p.Source, "rules": p.citedRules(), "rowCount": len(p.Rows), "returnedRows": len(rows), "rows": rows}
		if p.selection != "" {
			entry["selection"] = selectionNotice(p.selection)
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

// dropSamples 去掉已有加工结果的数据集的样例行，把上下文留给结果。
func dropSamples(payload body, processed map[string]bool) {
	datasets, _ := payload["datasets"].([]body)
	for _, ds := range datasets {
		if id, _ := ds["id"].(string); processed[id] {
			delete(ds, "sampleRows")
		}
	}
}

// incrementalContext 在单元上下文中列出沿用的结果与预览行，说明只需处理其余数据集。
func (h *ruleConfigMCPHandler) incrementalContext(payload body) body {
	if len(h.seeded) == 0 || h.stage != unitStageSingle {
		return payload
	}
	var pending []string
	for _, in := range h.job.inputs {
		if !h.seeded[in.ID] {
			pending = append(pending, in.ID)
		}
	}
	reused := h.resultPreviews(func(p *processedDataset) bool { return h.seeded[p.Source] })
	reused["notice"] = "这些数据集适用的规则与配置和上次编排相同，平台已用上次的步骤在本次数据上重新加工并核验通过，不要重复加工。results 已附数据行，直接用于撰写结论并以 p 编号与 _row 引用，returnedRows 小于 rowCount 时才需要查询其余行。" +
		"其余数据集" + pendingNotice(pending) + "，再对全部规则调用 verify_processing 并提交完整的单元结论。"
	payload["reusedResults"] = reused
	dropSamples(payload, h.seeded)
	return payload
}
