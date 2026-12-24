package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
)

// 分批撰写：结果表较多时，一个会话既要记住全部结果，又要一次写完整份结论，较早的结果会被省略，任何一处不符都使整份退回。
// 这里把撰写拆开，加工与核验不变：
//
//	加工    原会话完成加工并通过核验后结束，不撰写结论（见 handOff）；已发布的算子链结果没有这一步
//	逐批    每批至多 batchTables 张结果表，由新的会话撰写并核对数字，通过后保存；下一批能看到前面各批的摘要
//	成稿    只读各批已保存的内容，按设计思路写出完整结论，执行全部核对；跨批的排名与合计用原结果表重新计算
//
// 某一批失败时只重做这一批，仍失败则由成稿阶段直接读取这些表；成稿失败时交付各批内容并标为未完全验证；
// 已发布的单元则沿用核对过的指标表。
// 各批沿用分组发现的保存与读取方式（unitGroupFinding），批次编号即分组编号。

const (
	// batchMoreThan 是启用分批撰写的门槛：结果表超过这个数量才分批。
	// 实测 6 张与 12 张时由一个会话撰写同样能通过核对，分批反而使总用时增加到约 3 至 4 倍。
	batchMoreThan = 12
	// batchTables 是一批的结果表数量。
	batchTables = 5
	// batchWideRows 是一张表的行数界限，超过时按两张计，避免一批的内容过多。
	batchWideRows = 200
	// batchFindingsBudget 是成稿时直接附带各批内容的体积上限，超过时用 get_group_findings 分批读取。
	batchFindingsBudget = 32 << 10
	// batchDigestRunes 是一批内容交给后续批次的摘要字数上限。
	batchDigestRunes = 500

	// batchAttemptBudget 与 batchRetryBudget 是一批首次与重试的时限。
	batchAttemptBudget = 4 * time.Minute
	batchRetryBudget   = 3 * time.Minute
	// batchMinimum 是一批通常需要的时间，batchFinalReserve 是留给成稿的时间。剩余时间不足时不启用分批，已启用时停止后续批次。
	batchMinimum      = 50 * time.Second
	batchFinalReserve = 150 * time.Second
	// batchJoinReserve 是成稿失败后，平台整理各批内容所需的时间。
	batchJoinReserve = 15 * time.Second

	// batchJoinedNotice 说明结论由各批内容直接组成。
	batchJoinedNotice = "汇总撰写未能完成，以下为各批结果表的分析，未按设计思路统一编排"
)

// drafting 表示本阶段只提交中间稿，不交付单元结论。
func (h *ruleConfigMCPHandler) drafting() bool {
	return h.stage == unitStageGroup || h.stage == unitStageBatch
}

// writing 表示本阶段只撰写、不加工：数据已由算子链算好，或处于分批撰写的逐批与成稿阶段。
func (h *ruleConfigMCPHandler) writing() bool {
	return h.job.compiled || h.stage == unitStageBatch || h.batched
}

// batchView 返回一批的处理器，与原处理器共用执行状态。
func (h *ruleConfigMCPHandler) batchView(plan unitGroupPlan) *ruleConfigMCPHandler {
	view := h.mergeView()
	view.stage, view.group = unitStageBatch, plan.Group
	return view
}

// batchFinalView 返回成稿阶段的处理器。
func (h *ruleConfigMCPHandler) batchFinalView() *ruleConfigMCPHandler {
	view := h.mergeView()
	view.batched = true
	return view
}

// batchTable 是一张待撰写的结果表。sources 是它用到的原始数据集。
type batchTable struct {
	id      string
	rows    int
	sources []string
}

// resultTables 列出撰写结论要用的结果表：在用的最终加工结果，以及没有被任何加工用到的原始数据集。
// 被替换的结果与中间结果不计入；没有数据行的表也列出，结论须说明其为空。
func (h *ruleConfigMCPHandler) resultTables() []batchTable {
	h.mu.Lock()
	processed := slices.Clone(h.processed)
	summaries := make([]processedDatasetSummary, len(processed))
	for i, p := range processed {
		summaries[i] = p.summary(0)
	}
	h.mu.Unlock()
	skip := intermediateIDs(summaries)
	used := map[string]bool{}
	var out []batchTable
	for i, p := range processed {
		if summaries[i].SupersededBy != "" {
			continue
		}
		table := batchTable{id: p.ID, rows: len(p.Rows), sources: []string{p.Source}}
		for id := range p.JoinedNames {
			table.sources = append(table.sources, id)
		}
		for _, id := range table.sources {
			used[id] = true
		}
		if !skip[p.ID] {
			out = append(out, table)
		}
	}
	for _, in := range h.job.inputs {
		if !used[in.ID] && !in.intermediate {
			out = append(out, batchTable{id: in.ID, rows: len(in.Rows), sources: []string{in.ID}})
		}
	}
	return out
}

// planBatches 把结果表分批，不超过 batchMoreThan 张时返回 nil。规则要求关联或比较的表尽量放在同一批；
// 这样的表多于一批时只能拆开，跨批比较由成稿阶段用原结果表计算。
func (h *ruleConfigMCPHandler) planBatches() []unitGroupPlan {
	tables := h.resultTables()
	if len(tables) <= batchMoreThan {
		return nil
	}
	names := map[string]string{}
	for _, in := range h.job.inputs {
		names[in.ID] = in.Name
	}
	union := datasetUnion{}
	for _, t := range tables {
		union.join(t.sources)
	}
	for _, ref := range h.chainCardRefs() {
		// 一条规则涉及的数据集多于一批时无法放在一起，不据此归并。
		if bound := h.boundDatasets(ref, names); len(bound) > 1 && len(bound) <= batchTables {
			union.join(bound)
		}
	}
	var roots []string
	members := map[string][]batchTable{}
	for _, t := range tables {
		root := union.find(t.sources[0])
		if members[root] == nil {
			roots = append(roots, root)
		}
		members[root] = append(members[root], t)
	}
	weigh := func(tables ...batchTable) int {
		total := 0
		for _, t := range tables {
			total++
			if t.rows > batchWideRows {
				total++
			}
		}
		return total
	}
	var plans []unitGroupPlan
	var current []string
	load := 0
	flush := func() {
		if len(current) > 0 {
			plans = append(plans, unitGroupPlan{Group: len(plans) + 1, Tables: current})
		}
		current, load = nil, 0
	}
	for _, root := range roots {
		if whole := weigh(members[root]...); whole <= batchTables && load+whole > batchTables {
			flush()
		}
		for _, t := range members[root] {
			if load+weigh(t) > batchTables {
				flush()
			}
			current, load = append(current, t.id), load+weigh(t)
		}
	}
	flush()
	if len(plans) < 2 {
		return nil
	}
	return plans
}

// batchTimeAllows 判断剩余时间是否够 batches 批与成稿。没有截止时间时总是够。
func batchTimeAllows(deadline time.Time, batches int) bool {
	return deadline.IsZero() || time.Until(deadline) >= time.Duration(batches)*batchMinimum+batchFinalReserve
}

// batchOffer 返回加工会话完成后应采用的分批方案；不需要分批、时间不足或正在补做计算时返回 nil。
func (h *ruleConfigMCPHandler) batchOffer() []unitGroupPlan {
	if h.stage != unitStageSingle || !h.job.orchestrating || h.job.compiled {
		return nil
	}
	h.mu.Lock()
	blocked := len(h.repairing) > 0 || h.accepted != nil
	h.mu.Unlock()
	if blocked {
		return nil
	}
	plans := h.planBatches()
	if plans == nil || !batchTimeAllows(h.unitDeadline, len(plans)) {
		return nil
	}
	return plans
}

// batchOfferNotice 随核验结果告诉加工会话到此结束，不必撰写结论。
func (h *ruleConfigMCPHandler) batchOfferNotice(plans []unitGroupPlan) body {
	return body{
		"batches": len(plans),
		"submit":  body{"title": h.job.title, "sections": []any{}, "references": []any{}},
		"notice":  "结果表较多，结论由平台安排后续会话分批撰写。加工已完成，请直接按 submit 调用 submit_unit_conclusion 结束本次会话，不要撰写板块，也不要再查询。",
	}
}

// handOff 在加工会话提交时转入分批撰写。handled 为 false 表示不适用，按普通提交处理。
// 加工未通过核验时与普通提交一样退回修正；退回次数用尽后照常转入，未通过的项目由最终结论标明。
func (h *ruleConfigMCPHandler) handOff(ctx context.Context, rawArgs json.RawMessage) (result mcpToolResult, handled bool) {
	var flags struct {
		Final   bool           `json:"platformFinalSubmission"`
		Context map[string]any `json:"context"`
	}
	_ = json.Unmarshal(rawArgs, &flags)
	if flags.Final {
		return mcpToolResult{}, false
	}
	plans := h.batchOffer()
	if plans == nil {
		return mcpToolResult{}, false
	}
	h.recordContext(flags.Context)
	reject := func(feedback string) (mcpToolResult, bool) {
		return mcpToolError(body{"accepted": false, "errors": []string{feedback}, "feedback": feedback}), true
	}
	if feedback := h.calculationGate(ctx, false); feedback != "" {
		return reject(feedback)
	}
	report := h.runVerification()
	if len(h.stageGaps(&report)) > 0 {
		return mcpToolResult{}, false // 仍缺计算，交给原有的补做流程
	}
	h.mu.Lock()
	if report.Status == verificationFailed && allowGateRejection(h.gateRejections, h.gateLastFailures, len(report.Failures)) {
		h.gateRejections++
		h.gateLastFailures = len(report.Failures)
		h.mu.Unlock()
		h.logGate(ctx, "rejected", report.Failures)
		return reject(report.gateFeedback())
	}
	if report.Status != verificationFailed {
		h.gateRejections, h.gateLastFailures = 0, 0 // 加工已通过，成稿的退回次数重新计算
	}
	h.groupPlans, h.handedOff = plans, true
	h.mu.Unlock()
	return mcpToolOK(body{"accepted": true, "conclusion": body{"title": h.job.title, "sections": []any{}},
		"notice": "加工已完成，结论由后续会话分批撰写。"}), true
}

// handedOver 返回加工会话转交的分批方案，没有转交时为 nil。
func (h *ruleConfigMCPHandler) handedOver() []unitGroupPlan {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.handedOff {
		return nil
	}
	return h.groupPlans
}

// batchTablesOf 返回一批的结果表编号。
func (h *ruleConfigMCPHandler) batchTablesOf(group int) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, plan := range h.groupPlans {
		if plan.Group == group {
			return plan.Tables
		}
	}
	return nil
}

// batchSectionLimit 是每批的板块上限，使各批直接合并时不超过单元结论的板块数。
func (h *ruleConfigMCPHandler) batchSectionLimit() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return min(3, max(1, unitMaxSections/max(1, len(h.groupPlans))))
}

// batchContext 是一批的上下文：只含本批的结果表与前面各批的摘要。章节要求属于最终结论，不下发给逐批撰写。
func (h *ruleConfigMCPHandler) batchContext(payload body) {
	own := map[string]bool{}
	for _, id := range h.batchTablesOf(h.group) {
		own[id] = true
	}
	h.keepDatasets(payload, func(id string) bool { return own[id] })
	for _, key := range []string{"structureRequirement", "expectedSections", "sectionRequirements", "deliveryNotice"} {
		delete(payload, key)
	}
	previews := h.resultPreviews(func(p *processedDataset) bool { return own[p.ID] })
	if results := previews["results"].([]body); len(results) > 0 {
		payload["processedDatasets"] = h.withColumns(results)
		payload["processedNotice"] = "processedDatasets 是本批的加工结果，已附数据行，以 p 编号与 _row 引用；returnedRows 小于 rowCount 时用 query_dataset 读取其余行。"
	}
	var earlier []body
	for _, f := range h.sortedFindings() {
		if f.Group < h.group {
			earlier = append(earlier, body{"batch": f.Group, "tables": h.batchTablesOf(f.Group), "digest": findingDigest(f.Report)})
		}
	}
	stage := body{
		"kind":  unitStageBatch,
		"batch": h.group,
		"notice": fmt.Sprintf("本单元结果表较多，按批撰写。本次为第 %d 批，只写本批的结果表（%s），最多 %d 个板块。"+
			"写出设计思路关心的关键数值、对比、异常与规则标签，每张表都要写到，没有数据的表注明为空。加工已完成，不需要也不能再加工。"+
			"用 submit_unit_conclusion 提交，内容会保存，由最后的成稿阶段统一编排，因此不必写总体结论，也不必遵守最终的板块结构与 designBasis。",
			h.group, strings.Join(h.batchTablesOf(h.group), "、"), h.batchSectionLimit()),
	}
	if len(earlier) > 0 {
		stage["earlierBatches"] = earlier
		stage["earlierNotice"] = "earlierBatches 是前面各批的摘要，用来保持说法一致、避免重复；不要改写，也不要据此推算新的数字。"
	}
	payload["stage"] = stage
}

// batchFinalContext 是成稿阶段的上下文：各批已保存的内容与结果表清单，不附数据行。
func (h *ruleConfigMCPHandler) batchFinalContext(payload body) {
	h.keepDatasets(payload, func(id string) bool {
		return slices.ContainsFunc(h.resultTables(), func(t batchTable) bool { return t.id == id })
	})
	if datasets, ok := payload["datasets"].([]body); ok {
		for _, ds := range datasets {
			delete(ds, "sampleRows")
		}
	}
	payload["groupFindings"] = h.groupFindingIndex()
	if tables := h.withColumns(h.compactProcessed()); len(tables) > 0 {
		payload["processedDatasets"] = tables
	}
	payload["stage"] = body{
		"kind":    unitStageMerge,
		"batched": true,
		"notice": "各批结果表已分别撰写并核对数字，内容见 groupFindings（group 即批次，tables 为该批的结果表）。请按设计思路整合成一份完整、不重复的单元结论，落实样式规则后用 submit_unit_conclusion 提交。" +
			"各批的数字已登记，可直接沿用，computed 可直接以 {c…} 引用，不要重新查询。" +
			"涉及不同批次的排名、合计、差额与占比，必须用 query_dataset 与 compute 从原结果表计算，不能根据各批文字推算。设计思路要求逐行列出而批次内容没有列全时，用 query_dataset 读取对应的表。加工已完成，不需要也不能再加工。",
	}
	if missing := h.missingGroups(); len(missing) > 0 {
		payload["missingGroups"] = missing
		payload["missingGroupNotice"] = "上述批次没有保存内容：请先用 query_dataset 读取其中 tables 列出的结果表，再写入结论。"
	}
	h.inlineFindings(payload)
}

// keepDatasets 只保留符合条件的数据集，并去掉加工阶段才需要的说明。
func (h *ruleConfigMCPHandler) keepDatasets(payload body, keep func(id string) bool) {
	if datasets, ok := payload["datasets"].([]body); ok {
		payload["datasets"] = slices.DeleteFunc(datasets, func(ds body) bool {
			id, _ := ds["id"].(string)
			return !keep(id)
		})
	}
	for _, key := range []string{"datasetRules", "datasetRulesNotice", "uniqueKeyNotice", "customOperators", "customOperatorNotice", "customOperatorPaging"} {
		delete(payload, key)
	}
}

// withColumns 为加工结果补上字段名称、类型与单位，撰写阶段据此识别单位与查询字段。
func (h *ruleConfigMCPHandler) withColumns(results []body) []body {
	for _, result := range results {
		id, _ := result["id"].(string)
		if in, ok := h.resolveDataset(id); ok {
			columns := make([]body, 0, len(in.Columns))
			for _, c := range in.Columns {
				columns = append(columns, columnContext(c))
			}
			result["columns"] = columns
		}
	}
	return results
}

// findingDigest 把一批内容压缩成短摘要：标题与各板块开头的要点，表格只写标题与表头。
func findingDigest(report *topicConclusionReport) string {
	parts := []string{stripConclusionInlineHTML(report.Title)}
	for _, s := range report.Sections {
		text := strings.Join(s.Items, "；")
		if s.Layout == "table" {
			text = "表格（" + strings.Join(s.Columns, "、") + "）"
		}
		parts = append(parts, strings.TrimSpace(stripConclusionInlineHTML(s.Heading+" "+text)))
	}
	return truncateRunes(strings.Join(parts, "\n"), batchDigestRunes)
}

// acceptBatch 核对并保存一批内容。数字没有出处时退回，次数用尽后仍保存并注明，由成稿阶段的完整核对把关。
func (h *ruleConfigMCPHandler) acceptBatch(report *topicConclusionReport, final bool) mcpToolResult {
	var problems []string
	if limit := h.batchSectionLimit(); len(report.Sections) > limit {
		problems = append(problems, fmt.Sprintf("本批有 %d 个板块，最多 %d 个，请合并后重新提交", len(report.Sections), limit))
	}
	if h.numberMode == numberCheckEnforce {
		report.NumberCheck = h.checkNumbersAndOwners(report, h.numberMode)
		if report.NumberCheck.Status == numberCheckUnmatched || len(report.NumberCheck.Unclear) > 0 {
			problems = append(problems, report.NumberCheck.gateFeedback())
		}
	}
	if wording := moneyUnitFeedback(report, h.job.unitTexts()); wording != "" {
		problems = append(problems, wording)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.groupRejections == nil {
		h.groupRejections = map[int]int{}
	}
	if len(problems) > 0 && !final && h.groupRejections[h.group] < numberGateMaxRejects {
		h.groupRejections[h.group]++
		feedback := strings.Join(problems, "\n")
		return mcpToolError(body{"accepted": false, "errors": []string{feedback}, "feedback": feedback})
	}
	verification := verificationReport{Status: verificationPassed, GateRejections: h.groupRejections[h.group]}
	if len(problems) > 0 {
		verification.Status = verificationUnverified
	}
	if h.groupFindings == nil {
		h.groupFindings = map[int]*unitGroupFinding{}
	}
	h.groupFindings[h.group] = &unitGroupFinding{Group: h.group, Report: report, Verification: verification}
	return mcpToolOK(body{"accepted": true, "conclusion": report, "notice": "本批内容已保存，最终单元结论由成稿阶段撰写。"})
}

// joinBatches 在成稿失败时把各批内容合并交付，并核对数字、标明未统一编排。没有任何一批内容时返回 nil。
func (h *ruleConfigMCPHandler) joinBatches() *topicConclusionReport {
	report := h.mergeFindingsFallback()
	if report == nil {
		return nil
	}
	report.Unverified = append(report.Unverified, batchJoinedNotice)
	total := 0
	for _, f := range h.sortedFindings() {
		total += len(f.Report.Sections)
	}
	if total > len(report.Sections) {
		report.Unverified = append(report.Unverified, lengthNotice)
	}
	if missing := h.missingGroups(); len(missing) > 0 {
		var tables []string
		for _, m := range missing {
			for _, id := range m["tables"].([]string) {
				if in, ok := h.resolveDataset(id); ok {
					tables = append(tables, "「"+cmp.Or(in.Name, id)+"」")
				}
			}
		}
		report.Unverified = append(report.Unverified, "以下结果表没有写入结论："+strings.Join(tables, "、"))
	}
	if h.numberMode == numberCheckAudit || h.numberMode == numberCheckEnforce {
		report.NumberCheck = h.checkNumbersAndOwners(report, h.numberMode)
		if report.NumberCheck.Status == numberCheckUnmatched {
			report.NumberCheck.Status = numberCheckUnverified
		}
	}
	return report
}

// runBatchedWriting 依次执行各批，再执行成稿。各批只写共用状态，不进入调用方的结论流。
func (s *Server) runBatchedWriting(ctx context.Context, job *unitAnalysisJob, handler *ruleConfigMCPHandler, plans []unitGroupPlan, run unitStageRunner) (*topicConclusionReport, error) {
	handler.mu.Lock()
	handler.groupPlans = plans
	handler.mu.Unlock()
	slog.InfoContext(ctx, "unit batched writing", "request_id", job.requestID, "title", job.title, "batches", len(plans))
	deadline, limited := ctx.Deadline()

	written := job.timings.track("batches")
	for i, plan := range plans {
		if limited && time.Until(deadline) < batchFinalReserve+batchMinimum {
			slog.WarnContext(ctx, "unit batches stopped for lack of time", "request_id", job.requestID, "done", i, "batches", len(plans))
			break
		}
		if err := rulePreviewStep(ctx, "executing", "write", fmt.Sprintf("正在撰写第 %d/%d 批，共 %d 张结果表。", plan.Group, len(plans), len(plan.Tables))); err != nil {
			written()
			return nil, err
		}
		batchCtx, cancel := withoutConclusionRelay(ctx), context.CancelFunc(func() {})
		if limited {
			batchCtx, cancel = context.WithDeadline(batchCtx, deadline.Add(-batchFinalReserve))
		}
		label := fmt.Sprintf("第 %d/%d 批（%d 张结果表）", plan.Group, len(plans), len(plan.Tables))
		notes := append(slices.Clone(job.missing), fmt.Sprintf("分批撰写：只写第 %d 批的结果表 %s，核对数字后提交本批内容即可。", plan.Group, strings.Join(plan.Tables, "、")))
		_, err := run(batchCtx, handler.batchView(plan), label, notes)
		cancel()
		if ctx.Err() != nil {
			written()
			return nil, ctx.Err()
		}
		if handler.groupFinding(plan.Group) == nil {
			slog.WarnContext(ctx, "unit batch failed", "request_id", job.requestID, "batch", plan.Group, "tables", strings.Join(plan.Tables, ","), "error", err)
		}
	}
	written()

	if err := rulePreviewStep(ctx, "executing", "write", "各批内容已保存，正在按设计思路撰写完整结论。"); err != nil {
		return nil, err
	}
	finalCtx, cancel := ctx, context.CancelFunc(func() {})
	if limited {
		finalCtx, cancel = context.WithDeadline(ctx, deadline.Add(-batchJoinReserve))
	}
	defer cancel()
	merged := job.timings.track("merge")
	report, err := run(finalCtx, handler.batchFinalView(), "成稿", append(slices.Clone(job.missing), "成稿阶段：读取各批已保存的内容，整合成完整的单元结论后提交。"))
	merged()
	if err == nil && report != nil {
		return report, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// 已发布的单元另有核对过的指标表可用（见 writeCompiled），不以未统一编排的内容代替。
	if job.compiled {
		return nil, cmp.Or(err, error(invalidPiOutput()))
	}
	if joined := handler.joinBatches(); joined != nil {
		slog.WarnContext(ctx, "unit final writing failed; delivering saved batches", "request_id", job.requestID, "batches", len(plans), "error", err)
		job.joined = true
		return joined, nil
	}
	return nil, cmp.Or(err, error(invalidPiOutput()))
}
