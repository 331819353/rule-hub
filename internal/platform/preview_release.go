package platform

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"

	"rulehub/internal/design"
	"rulehub/internal/engine"
)

// 发布分析单元以效果预览为准：最近一次编排正常产出算子链路与结论即可发布。发布时冻结预览实际执行的加工步骤，
// 之后每次调用都在最新授权数据上逐步重放，由 Go 确定性计算，不再调用模型编制，也不要求另行核对与试算。

const previewChainFormat = "preview-chain/v1"

// previewChain 是从效果预览冻结的算子链路。Inputs 把步骤中的 d1… 对应到单元的数据集，Calls 按执行顺序保存加工调用。
type previewChain struct {
	Format string            `json:"format"`
	Inputs map[string]string `json:"inputs"`
	Calls  []previewCall     `json:"calls"`
	// Keys 是编排前锁定的唯一键。
	Keys map[string]datasetKey `json:"keys,omitempty"`
	// Operators 封存步骤调用的脚本算子，之后停用或发布新版本都不影响已发布的链路。
	Operators []engine.CustomOperator `json:"operators,omitempty"`
	// Design 是这条链路对应的加工设计：输出、用途与图形安排。早于加工设计发布的链路没有。
	Design *design.Design `json:"design,omitempty"`
	At     time.Time      `json:"at"`
}

// previewCall 是一次加工调用：结果集编号（p1…）与提交时的原始参数，参数占位符在重放时按当次请求取值。
type previewCall struct {
	ID   string          `json:"id"`
	Args json.RawMessage `json:"args"`
}

// previewRelease 是发布窗口展示的预览状态；Ready 为假时 Reason 说明需要做什么。
type previewRelease struct {
	Ready       bool       `json:"ready"`
	Reason      string     `json:"reason,omitempty"`
	GeneratedAt *time.Time `json:"generatedAt,omitempty"`
	Title       string     `json:"title,omitempty"`
	Outputs     []body     `json:"outputs,omitempty"`
	// Notes 是不影响发布的提示，例如结论未通过全部核验。
	Notes []string `json:"notes,omitempty"`
}

// chainDigest 是影响算子链路的配置摘要：数据范围、参数、规则与润色结果。名称、说明、标签、设计思路原文、
// 修改建议与冲突确认不影响已生成的链路，修改它们后仍可按上次预览发布。
func chainDigest(raw json.RawMessage) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return ""
	}
	for _, key := range []string{"name", "description", "tags", "analysisMarkdown", "analysisNotes"} {
		delete(fields, key)
	}
	var polish map[string]json.RawMessage
	if json.Unmarshal(fields["ruleOptimization"], &polish) == nil && polish != nil {
		for _, key := range []string{"suggestion", "conflicts"} {
			delete(polish, key)
		}
		fields["ruleOptimization"], _ = json.Marshal(polish)
	}
	// 图形安排随加工设计一起编排，设计思路中对图形类型的要求改动后须重新编排；没有这类要求时摘要不变。
	if requests := cardRequests(analysisText(raw)); len(requests) > 0 {
		texts := make([]string, len(requests))
		for i, r := range requests {
			texts[i] = r.text
		}
		fields["chartRequests"], _ = json.Marshal(texts)
	}
	return jsonFingerprint(fields)
}

// analysisText 从单元配置读取设计思路，无法解析时为空。
func analysisText(raw json.RawMessage) string {
	cfg, err := engine.DecodeConfig(raw)
	if err != nil {
		return ""
	}
	return rulePreviewAnalysis(cfg, raw)
}

// freezePreviewChain 从预览报告取出在用结果集及其上游的加工调用；没有记录调用（旧预览或没有加工）时返回 nil。
func freezePreviewChain(report topicConclusionReport, at time.Time) *previewChain {
	byID := map[string]processedDatasetSummary{}
	for _, p := range report.ProcessedDatasets {
		byID[p.ID] = p
	}
	needed := map[string]bool{}
	var need func(id string) bool
	need = func(id string) bool {
		p, ok := byID[id]
		if !ok || needed[id] {
			return true
		}
		if len(p.Call) == 0 {
			return false
		}
		needed[id] = true
		for _, upstream := range p.upstream() {
			if !need(upstream) {
				return false
			}
		}
		return true
	}
	intermediate := intermediateIDs(report.ProcessedDatasets)
	for _, p := range report.ProcessedDatasets {
		if p.SupersededBy == "" && !intermediate[p.ID] && !need(p.ID) {
			return nil
		}
	}
	if len(needed) == 0 || len(report.ChainInputs) == 0 {
		return nil
	}
	chain := &previewChain{Format: previewChainFormat, Inputs: report.ChainInputs, Keys: report.ChainKeys, Operators: report.ChainOperators, Design: report.Design, At: at}
	for _, p := range report.ProcessedDatasets {
		if needed[p.ID] {
			chain.Calls = append(chain.Calls, previewCall{ID: p.ID, Args: p.Call})
		}
	}
	return chain
}

// upstream 列出一个结果集直接使用的数据集编号：输入与各关联步骤的对象。
func (p processedDatasetSummary) upstream() []string {
	ids := []string{p.Input}
	for _, step := range p.Steps {
		if id, ok := step.Detail["with"].(string); ok && step.Op == "join" {
			ids = append(ids, id)
		}
	}
	return ids
}

// previewReleaseState 读取待发布配置最近一次的效果预览（可由有相同数据授权的协作者生成），判断能否据此发布。o.Config 是待发布的草稿。
func (s *Server) previewReleaseState(rq *request, o *object) (previewRelease, *previewChain, error) {
	record, found, err := s.loadEffectPreviewHistory(rq.r.Context(), rq, "scenes", o.Code, o.Config)
	if err != nil {
		return previewRelease{}, nil, err
	}
	if !found {
		return previewRelease{Reason: "还没有可用的效果预览，请先在效果预览中点击「开始编排」，生成后即可发布。"}, nil, nil
	}
	state, chain := releaseFromPreview(record, o.Config)
	if chain != nil {
		cfg, err := engine.DecodeConfig(o.Config)
		raw, _ := json.Marshal(record.Result["unitConclusion"])
		var report topicConclusionReport
		if err == nil && json.Unmarshal(raw, &report) == nil {
			if reason := savedUnitIssue(&report, s.checkedUnitFields(rq, cfg, rulePreviewAnalysis(cfg, o.Config))); reason != "" {
				return previewRelease{Reason: reason}, nil, nil
			}
		}
	}
	return state, chain, nil
}

// releaseFromPreview 是 previewReleaseState 的判断部分：预览须有结论与算子链路，且之后没有改过影响链路的配置。
func releaseFromPreview(record previewHistoryRecord, config json.RawMessage) (previewRelease, *previewChain) {
	raw, _ := json.Marshal(record.Result["unitConclusion"])
	var report *topicConclusionReport
	if json.Unmarshal(raw, &report) != nil || report == nil {
		return previewRelease{Reason: "最近一次编排没有生成结论，请重新编排后再发布。"}, nil
	}
	at := record.GeneratedAt
	state := previewRelease{GeneratedAt: &at, Title: stripConclusionInlineHTML(report.Title), Notes: report.Unverified}
	if record.Meta.ChainDigest != "" && record.Meta.ChainDigest != chainDigest(config) {
		state.Reason = "规则、指标或数据范围在上次编排后有修改，请重新编排后再发布。"
		return state, nil
	}
	// 旧预览可能只核对了行数，重新验证指标和可重放的分母后才能冻结版本。
	if reason := previewCalculationIssue(config, report); reason != "" {
		state.Reason = reason
		return state, nil
	}
	if reason := chainKeyIssue(report); reason != "" {
		state.Reason = reason
		return state, nil
	}
	chain := freezePreviewChain(*report, at)
	if chain == nil || record.Meta.ChainDigest == "" {
		state.Reason = "最近一次预览没有可发布的算子链路，请重新编排一次后再发布。"
		return state, nil
	}
	intermediate := intermediateIDs(report.ProcessedDatasets)
	for _, p := range report.ProcessedDatasets {
		if p.SupersededBy == "" && !intermediate[p.ID] {
			state.Outputs = append(state.Outputs, body{"name": p.Name, "rows": p.RowCount, "steps": len(p.Steps)})
		}
	}
	state.Ready = true
	return state, chain
}

// replayPreviewChain 在 job 的输入上按顺序重放加工调用，返回全部结果集（含中间结果）。
func replayPreviewChain(job *unitAnalysisJob, chain *previewChain) ([]*processedDataset, error) {
	h := newRuleConfigMCPHandler(job)
	for i, call := range chain.Calls {
		var args mcpProcessDatasetArgs
		if err := json.Unmarshal(call.Args, &args); err != nil {
			return nil, fmt.Errorf("无法读取已发布的第 %d 个加工步骤，请重新编排并发布", i+1)
		}
		input, ok := h.resolveDataset(args.Dataset)
		if !ok {
			return nil, replayFailure(i, args, "", fmt.Errorf("加工步骤引用的数据集 %s 不可用，可能已从分析单元移除，请重新编排并发布", args.Dataset))
		}
		if err := substituteParamSteps(args.Steps, job.params); err != nil {
			return nil, replayFailure(i, args, input.Name, err)
		}
		if err := job.scripts.bind(args.Steps); err != nil {
			return nil, replayFailure(i, args, input.Name, err)
		}
		args.ctx = job.ctx
		result, err := executeProcessPlan(call.ID, input, args, h.resolveDataset, &h.reuse)
		if err != nil {
			return nil, replayFailure(i, args, input.Name, err)
		}
		result.overall = overallValues(input, args, result)
		h.processed = append(h.processed, result)
	}
	assignRoles(h.processed, chain.Design)
	return h.processed, nil
}

// replayedOutputs 把重放结果整理为明细输出，并区分最终输出：中间结果不单独成节。
func replayedOutputs(processed []*processedDataset) (all []detailOutput, finals []int) {
	summaries := make([]processedDatasetSummary, len(processed))
	for i, p := range processed {
		summaries[i] = p.summary(0)
	}
	intermediate := intermediateIDs(summaries)
	for i, p := range processed {
		table := engine.DetailTable{Metric: i, Total: len(p.Rows)}
		units := map[string]string{}
		for _, c := range p.Columns {
			table.Columns = append(table.Columns, engine.RelColumn{ID: c.Field, Name: cmp.Or(c.Label, c.Field), Type: c.Type})
			if c.Unit != "" {
				units[c.Field] = c.Unit
			}
		}
		for _, row := range p.Rows[:min(len(p.Rows), engine.DetailRowLimit)] {
			cells := make([]any, len(p.Columns))
			for j, c := range p.Columns {
				cells[j] = transportScalar(row[c.Field])
			}
			table.Rows = append(table.Rows, cells)
		}
		all = append(all, detailOutput{Label: cmp.Or(p.Name, "加工结果"), Table: table, Dataset: p.Dataset, units: units, scope: p.scope, selection: p.selection})
		if !intermediate[p.ID] {
			finals = append(finals, i)
		}
	}
	return all, finals
}

// replayFactRows 是逐格登记为可核验事实的最多行数；更大的明细只登记行数。
const replayFactRows = 50

// replayFacts 把一个最终输出登记为可核验事实：总行数，以及行数不多时各行的数值，供主题综合引用。
func replayFacts(section, id string, d detailOutput) []engine.VerifiedFact {
	fact := func(key, object, definition, value, unit string) engine.VerifiedFact {
		return engine.VerifiedFact{ID: id + "/" + key, Section: section, Block: id, Object: object, Metric: key, Definition: definition,
			DecisionValue: value, DisplayValue: value + unit, Unit: unit, Evidence: []string{d.Dataset + "/" + id + "/" + key}, Complete: true}
	}
	facts := []engine.VerifiedFact{fact("rows", d.Label, d.Label+" · 行数", fmt.Sprint(d.Table.Total), " 条")}
	if d.Table.Total > replayFactRows {
		return facts
	}
	for i, row := range d.Table.Rows {
		name := d.Label
		for j, c := range d.Table.Columns {
			if text := detailCell(row[j]); j == 0 && len(d.Table.Columns) > 1 && text != "" {
				name = c.Name + " " + text
				continue
			}
			text := detailCell(row[j])
			if _, numeric := new(big.Rat).SetString(text); numeric {
				facts = append(facts, fact(fmt.Sprintf("%d/%d", i, j), name, name+" · "+c.Name, text, d.units[c.ID]))
			}
		}
	}
	return facts
}

// replayUnit 执行一个按效果预览发布的单元：完整读取授权数据，重放算子链路，最终输出各成一节明细表并套用样式渲染规则；
// 填写了设计思路且主题发布时已确认的，另由智能体依据这些结果撰写结论。
func (s *Server) replayUnit(rq *request, v *version, in compiledRequest, unit topicUnitConclusion) (topicUnitConclusion, []effectSample, error) {
	chain := in.p.Chain
	if chain.Format != previewChainFormat || len(chain.Calls) == 0 {
		return unit, nil, blockedPlan("无法读取已发布的算子链路，请重新发布该分析单元")
	}
	unit.run.Steps = len(chain.Calls)
	job := &unitAnalysisJob{ctx: rq.r.Context(), title: in.unit.Title, params: resolveUnitParameters(in.cfg, rq.tenant.ParameterAssets, in.params, in.explicit), scripts: s.sealedScripts(rq.r.Context(), chain.Operators)}
	byScope := map[string]string{}
	for id, scope := range chain.Inputs {
		byScope[scope] = id
	}
	// 规则写明的实际单位优先于登记单位，与效果预览一致。
	statements := configUnitStatements(in.cfg, rulePreviewAnalysis(in.cfg, v.Config))
	var markers []effectSample
	for i, ds := range sceneDatasets(in.cfg) {
		scope := rulePreviewScope(in.cfg, ds.DatasetID)
		id, used := byScope[scope]
		if !used {
			continue
		}
		sample, ok, err := s.compiledDataset(rq, in, ds)
		if err != nil {
			return unit, nil, err
		}
		if !ok {
			return unit, nil, denied()
		}
		unit.run.SourceRows += len(sample.Rows)
		job.add(in.unit.Code, in.unit.Title, scope, effectDatasetName(ds, sample.table.Name, i), sample.withStatedUnits(rq.tenant, ds.DatasetID, statements))
		job.inputs[len(job.inputs)-1].ID = id
		job.ids[scope] = id
		markers = append(markers, effectSample{table: sample.table, access: sample.access, scope: effectCardScope(sample.table, sample.access), sourceScope: sample.sourceScope})
	}
	processed, err := replayPreviewChain(job, chain)
	if err != nil {
		return unit, nil, blockedPlan("算子链路执行失败：" + err.Error())
	}
	outputs, finals := replayedOutputs(processed)
	effective := publishedEffectRules(in.cfg)
	// 逻辑规则中的条件标签（超过 43 件注明「重点区域」）同样是交付要求。综合未完成而直接展示单元结果时，表格也须带标签。
	effective.StyleCards = slices.Concat(effective.StyleCards, statementBadgeCards(effective))
	unit.design = rulePreviewAnalysis(in.cfg, v.Config)
	style := publishedAmountStyle(unit.design, effective)
	report := &topicConclusionReport{Title: in.unit.Title, Method: "compiled"}
	for _, i := range finals {
		d := outputs[i]
		unit.run.OutputRows += d.Table.Total
		report.Sections = append(report.Sections, detailSection(d, renderSetsFor(effective, d.Dataset), style))
		for _, f := range replayFacts(unit.SectionCode, unit.SectionCode+"/"+processed[i].ID, d) {
			unit.facts = append(unit.facts, f)
			report.Evidence = append(report.Evidence, topicConclusionEvidence{ID: f.ID, SectionCode: f.Section, Values: map[string]string{"指标": f.Definition, "结果": f.DisplayValue}})
		}
	}
	unit.Report = report
	unit.material = replayedMaterial(in.unit.Title, unit.design, effective, processed, job.params)
	markOutputs(unit.material.inputs, chain.Design)
	if slices.Contains(in.topic.Compiled.Written, in.unit.Code) {
		// 撰写和直接展示共用正式输出索引，避免取前几名之前的全量表重新进入结论。
		selected := make([]detailOutput, 0, len(finals))
		for _, i := range finals {
			selected = append(selected, outputs[i])
		}
		unit.analysis = compiledWritingJob(in.unit.Title, unit.design, effective, topicConclusionBlock{}, selected, job.params)
	}
	return unit, markers, nil
}

// compiledDataset 完整读取单元的一个数据集：对外调用按服务公开字段与调用方授权，后台预览按当前操作人授权。
// 第二个返回值为假表示本次调用没有选用该数据集；数据不完整时报错，不用部分数据计算。
func (s *Server) compiledDataset(rq *request, in compiledRequest, ds engine.Dataset) (effectSample, bool, error) {
	var sample effectSample
	var partial *partialRead
	var err error
	if in.actor != nil {
		index := slices.IndexFunc(in.selected, func(d plannedConclusionDataset) bool { return d.dataset.DatasetID == ds.DatasetID })
		if index < 0 {
			return sample, false, nil
		}
		d := in.selected[index]
		if d.public == nil || d.unavailable != nil {
			return sample, false, denied()
		}
		var proof resultDatasetProof
		sample, proof, partial, err = s.publishedRawDataset(rq, in.actor, d.datasetConfig, d.binding, *d.public, d.applied)
		sample.table = d.binding.Table
		sample.access = in.actor.Data[sample.table.ID]
		sample.sourceScope = proof.scope
	} else {
		sample, partial, err = s.topicRawDataset(rq, in.topic, in.unit, in.cfg, ds, in.params, in.explicit)
	}
	if err != nil {
		// 对外调用路径没有带上数据集名称，在此补充；后台预览已补充过，不重复。
		if in.actor != nil {
			err = datasetProblem(err, in.cfg, ds.DatasetID)
		}
		return sample, false, err
	}
	if partial != nil {
		return sample, false, blockedPlan("「" + strings.TrimSpace(cmp.Or(ds.Name, sample.table.Name)) + fmt.Sprintf("」读取不完整：第 %d 页读取失败，%s", partial.PagesRead+1, partial.Message))
	}
	if sample.Truncated || sample.ScanLimited || len(sample.Rows) > 50000 {
		return sample, false, blockedPlan("「" + strings.TrimSpace(cmp.Or(ds.Name, sample.table.Name)) + fmt.Sprintf("」超过读取限额（已读取 %d 行，上限 50000 行），请缩小数据范围", len(sample.Rows)))
	}
	return sample, true, nil
}
