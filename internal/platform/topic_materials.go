package platform

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"rulehub/internal/engine"
)

// 分析主题统一采用深度分析：智能体按主题设计思路编排结论，材料只有两类——各分析单元的结论，
// 以及各单元经规则加工后的数据集合。智能体可对数据集合查询与换算，结论中的数字逐个与材料核对；
// 未通过核对、超时或中断时逐级恢复，始终交付结论，见 topic_recovery.go。

const (
	// topicPlanDeep 是深度分析计划的格式；v1 为旧版四种方式，仅供已发布的旧版本沿用。
	topicPlanDeep = "topic-plan/v2"
	// topicModeDeep 是新发布主题唯一的结论生成方式。
	topicModeDeep = "deep"
	// topicAnalysisMethod 标识由智能体综合的主题结论，正文是平台净化过的行内 HTML。
	topicAnalysisMethod = "topic-analysis"
	// topicWritingReserve 是撰写各单元结论后，留给主题综合的时间。
	topicWritingReserve = 220 * time.Second
	// topicDeliveryReserve 是综合结束后，留给回退、授权复核与交付的时间。
	topicDeliveryReserve = 15 * time.Second
)

// topicDataNotice 说明数据集合的来源与边界，随主题上下文交给智能体。
const topicDataNotice = "datasets 是各单元经规则加工后的数据集合（unit 为所属单元），可用 query_dataset 按编号查询、compute 换算；口径已由单元规则确定，不要改变口径。" +
	"结论中的每个数字都须取自单元结论、datasets、对它们的查询或 compute 结果，提交时逐个核对；已经是比率的指标不要求和或平均。不同单元口径不同的指标不要直接相加。" +
	"数据、scope 与规则都没有写明期间时，不要写「本月」「今年」等期间用语，标题中的「月报」不能作为依据。"

// replayedMaterial 把重放得到的结果集整理为主题综合的材料，保留全部行；血缘只用于核验，不随材料提供。
func replayedMaterial(title, design string, effective engine.RuleOptimization, processed []*processedDataset, params []unitParameter) *unitAnalysisJob {
	job := compiledWritingJob(title, design, effective, topicConclusionBlock{}, nil, params)
	job.replayed = processed
	_, finals := replayedOutputs(processed)
	for i, p := range processed {
		in := conclusionDatasetInput{Unit: title, Name: cmp.Or(p.Name, "加工结果"), Dataset: p.Dataset, Columns: p.Columns, Partial: p.Partial, Rows: p.Rows, intermediate: !slices.Contains(finals, i),
			selection: p.selection, scope: p.scope}
		job.inputs = append(job.inputs, in)
	}
	return job
}

// newTopicMaterials 汇总各单元的数据集合，供主题综合查询与核对数字；没有任何材料时返回 nil（旧版主题）。
// 数据集统一编号 d1…，owners 记录其所属单元（u1…）。单元结论中的数字与随上下文给出的行预先登记为合法出处。
func newTopicMaterials(title, design string, units []topicUnitConclusion) (*ruleConfigMCPHandler, map[string]string) {
	job := &unitAnalysisJob{title: title, design: design, ids: map[string]string{}, optimization: &engine.RuleOptimization{}}
	owners := map[string]string{}
	ledger := &numberLedger{}
	seen := map[string]bool{}
	for i, unit := range units {
		if unit.material == nil {
			continue
		}
		job.amountRules = append(job.amountRules, unit.material.amountTexts()...)
		// 规则中的阈值在主题仍是有效依据，但截取、过滤前的中间表只供页面追踪，不能被重新列入结论。
		for _, text := range unit.material.requirements {
			ledger.addText(text, ledgerRule, "单元「"+unit.Unit+"」的规则")
		}
		for _, in := range unit.material.inputs {
			if in.intermediate {
				continue
			}
			in.ID = fmt.Sprintf("d%d", len(job.inputs)+1)
			owners[in.ID] = fmt.Sprintf("u%d", i+1)
			// 行数不多的集合会被整体读取；指标表的数值是带单位的文字，查询登记不到，须在这里登记。
			if len(in.Rows) <= compiledContextRowLimit || in.Name == compiledMetricDataset {
				compiledLedgerText(ledger, []conclusionDatasetInput{in})
			}
			// 不同单元可能引用同一数据集或使用相同名称，只按编号查询，避免取错单元。
			in.Dataset, in.Name = "", unit.Unit+" · "+in.Name
			job.inputs = append(job.inputs, in)
		}
		for _, note := range unit.material.missing {
			job.missing = append(job.missing, unit.Unit+"："+note)
		}
		for _, param := range unit.material.params {
			if !seen[param.Code] {
				seen[param.Code] = true
				job.params = append(job.params, param)
			}
		}
		if unit.Report != nil {
			for _, text := range conclusionTexts(unit.Report) {
				before := len(ledger.entries)
				ledger.addText(text[1], ledgerContext, "单元「"+unit.Unit+"」的结论")
				for k := before; k < len(ledger.entries); k++ {
					ledger.entries[k].quoted = true
				}
			}
		}
	}
	if len(job.inputs) == 0 {
		return nil, nil
	}
	data := newRuleConfigMCPHandler(job)
	data.recorded = ledger.entries
	return data, owners
}

// materialEntries 是主题上下文中的数据集合清单：所属单元、行数、字段与少量样例；其余行由智能体查询。
func (h *analysisTopicMCPHandler) materialEntries() []body {
	entries := make([]body, 0, len(h.data.job.inputs))
	for _, in := range h.data.job.inputs {
		columns := make([]body, 0, len(in.Columns))
		for _, c := range in.Columns {
			columns = append(columns, columnContext(c))
		}
		samples := make([]body, 0, mcpContextSampleRowLimit)
		for i, row := range in.Rows[:min(len(in.Rows), mcpContextSampleRowLimit)] {
			shown := body{"_row": i + 1}
			for _, c := range in.Columns {
				shown[c.Field] = transportScalar(row[c.Field])
			}
			samples = append(samples, shown)
		}
		entries = append(entries, body{"id": in.ID, "unit": h.owners[in.ID], "name": in.Name, "rowCount": len(in.Rows),
			"partial": in.Partial, "columns": columns, "sampleRows": samples})
		if overall := overallContext(in); overall != nil {
			entries[len(entries)-1]["overall"] = overall
		}
		if in.scope != "" {
			entries[len(entries)-1]["scope"] = in.scope
		}
		if in.selection != "" {
			entries[len(entries)-1]["selection"] = selectionNotice(in.selection, in.Columns)
		}
	}
	return entries
}

// fitMaterials 在上下文过大时省去样例行，仍可按编号查询。
func fitMaterials(payload body, entries []body) {
	if encodedSize(payload) <= topicContextInlineBudget {
		return
	}
	for _, entry := range entries {
		delete(entry, "sampleRows")
	}
}

// materialTools 是主题综合可用的数据工具：只读查询、精确换算与逐板块保存，不提供加工，口径由单元规则决定。
func (h *analysisTopicMCPHandler) materialTools() []mcpToolDefinition {
	var tools []mcpToolDefinition
	for _, tool := range h.data.baseTools() {
		if tool.Name == "query_dataset" || tool.Name == "compute" {
			tools = append(tools, tool)
		}
	}
	return append(tools, saveSectionTool())
}

// amountTexts 汇总主题设计思路与各单元规则的文字：单元对金额单位的要求同样约束主题结论。
func (h *analysisTopicMCPHandler) amountTexts() []string {
	texts := []string{h.topicDesign}
	for _, unit := range h.units {
		// 没有设计思路的单元不另行撰写，只有加工材料，其规则要求同样适用。
		if job := cmp.Or(unit.analysis, unit.material); job != nil {
			texts = append(texts, job.unitTexts()...)
		}
	}
	return texts
}

// topicBadgeIssue 单一来源的综合表沿用该单元的条件标签。多单元可能有同名列但阈值不同，不能串用规则。
func (h *analysisTopicMCPHandler) topicBadgeIssue(report *topicConclusionReport) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.units) != 1 {
		return ""
	}
	if job := cmp.Or(h.units[0].material, h.units[0].analysis); job != nil {
		return conditionalBadgeIssue(report, job.optimization, (&ruleConfigMCPHandler{job: job}).renderAliases())
	}
	return ""
}

// checkNumbers 核对主题结论中的数字。有数字找不到出处时退回修改，次数用完或已是最后一次提交时标记为未通过；
// 返回的 feedback 非空表示退回。
func (h *analysisTopicMCPHandler) checkNumbers(report *topicConclusionReport, final bool) (feedback string) {
	h.formatMoney(report)
	check := h.data.checkNumbersAndOwners(report, numberCheckEnforce)
	wording := moneyUnitFeedback(report, h.amountTexts())
	// 问题能逐处定位时先接受草稿，与比较用语一起交给修正智能体，只改有问题的文字；问题较多时仍由原智能体重写。
	if issues, complete := numberIssues(check, moneyUnitFindings(report, h.amountTexts())); h.reviewing && complete && len(issues) > 0 {
		if check.Status == numberCheckUnmatched {
			check.Status = numberCheckUnverified
		}
		report.NumberCheck = check
		h.mu.Lock()
		h.pending = issues
		h.mu.Unlock()
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pending = nil
	retry := !final && h.numberRejections < numberGateMaxRejects
	if check.Status == numberCheckUnmatched || len(check.Unclear) > 0 {
		if retry {
			h.numberRejections++
			return strings.TrimSpace(check.gateFeedback() + "\n" + wording)
		}
		if check.Status == numberCheckUnmatched {
			check.Status = numberCheckUnverified
		}
	}
	if wording != "" && retry {
		h.numberRejections++
		return wording
	}
	check.Rejections = h.numberRejections
	report.NumberCheck = check
	return ""
}

// review 在交付前复核主题结论，材料与数字台账沿用综合时的。
func (h *analysisTopicMCPHandler) review(ctx context.Context, meta mcpSessionMeta, report *topicConclusionReport) *topicConclusionReport {
	var notes []string
	if requiresYuan(h.amountTexts()...) {
		notes = append(notes, yuanNotice)
	}
	h.mu.Lock()
	pending := h.pending
	h.mu.Unlock()
	reviewer := &conclusionReviewer{s: h.server, meta: meta, title: h.title, data: h.data, owners: h.owners, notes: notes, stated: h.amountTexts(), recheck: func(next *topicConclusionReport) string {
		if problem := h.topicBadgeIssue(next); problem != "" {
			return problem
		}
		h.formatMoney(next)
		next.NumberCheck = h.data.checkNumbersAndOwners(next, numberCheckEnforce)
		feedback := ""
		if next.NumberCheck.Status == numberCheckUnmatched || len(next.NumberCheck.Unclear) > 0 {
			feedback = next.NumberCheck.gateFeedback()
		}
		return strings.TrimSpace(feedback + "\n" + moneyUnitFeedback(next, h.amountTexts()))
	}}
	return reviewer.review(ctx, report, pending)
}

// topicSynthesizer 按设计思路综合一个主题的结论，测试中可替换。
type topicSynthesizer func(ctx context.Context, units []topicUnitConclusion) (*topicConclusionReport, error)

// composeDeep 先撰写各单元结论，再由 synthesize 综合；没有可交付的综合内容时由单元结论组成。
// 章节须与发布时确认的一致且完整，缺少任何一节都不交付。
func (s *Server) composeDeep(ctx context.Context, topic topicConfig, units []topicUnitConclusion, synthesize topicSynthesizer) (*topicConclusionReport, error) {
	plan := topic.Compiled
	if len(units) != len(plan.Sections) {
		return nil, blockedPlan("缺少必要章节")
	}
	for i, u := range units {
		if plan.Sections[i] != u.SectionCode || u.Report == nil || u.Status != unitStatusComplete {
			return nil, blockedPlan("章节不完整或顺序发生变化")
		}
	}
	if sink := conclusionStatusSinkFromContext(ctx); sink != nil {
		_ = sink.SendStatus(conclusionStatus{Stage: "synthesizing", Message: "各模块结论已完成，正在按设计思路综合分析…"})
	}
	_ = rulePreviewStep(ctx, "executing", "analyze", "各单元结论与加工后的数据已就绪，开始按主题设计思路综合分析。")
	// 综合稿可能被退回或改用单元结论，不把中间稿转发给调用方。
	workCtx := withoutConclusionRelay(ctx)
	if deadline, ok := ctx.Deadline(); ok {
		limited, cancel := context.WithDeadline(workCtx, deadline.Add(-topicDeliveryReserve))
		defer cancel()
		workCtx = limited
	}
	report, err := synthesize(workCtx, units)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var reasons []string
	if report != nil {
		reasons = unverifiedReasons(report)
	}
	// 各单元结论拼在一起同样违背设计思路时，如实报错，不用它代替。
	if designUnmet(err) {
		slog.WarnContext(ctx, "topic conclusion withheld", "topic", topic.Name, "error", err)
		return nil, err
	}
	if err != nil || report == nil || len(reasons) > 0 {
		slog.WarnContext(ctx, "topic analysis assembled from unit conclusions", "topic", topic.Name, "unverified", strings.Join(reasons, "；"), "error", err)
		noteDegraded(ctx, "主题综合分析未完成，已由各单元结论组成主题结论。", reasons, err)
		return assembledTopic(topic.Name, units), nil
	}
	report.Method = topicAnalysisMethod
	for i := range report.Sections {
		report.Sections[i].markup = markupAll
	}
	return report, nil
}

// appendUnitReports 把各单元的章节、样式与证据依次并入 report。
func appendUnitReports(report *topicConclusionReport, units []topicUnitConclusion) {
	for _, u := range units {
		index := len(report.Sections)
		for path, parts := range u.Report.StyledText {
			if moved, ok := shiftSectionPath(path, index); ok {
				report.setStyledText(moved, parts)
			}
		}
		report.Sections = append(report.Sections, u.Report.Sections...)
		report.Evidence = append(report.Evidence, cmp.Or(u.table, u.Report).Evidence...)
	}
}
