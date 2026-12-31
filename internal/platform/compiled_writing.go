package platform

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"rulehub/internal/engine"
)

const (
	// compiledWritingReserve 是撰写结束后留给主题综合、授权复核与交付的时间。
	compiledWritingReserve = 45 * time.Second
	// compiledContextRowLimit 是撰写时直接随上下文给出的结果行数；更多的行由智能体查询。
	compiledContextRowLimit = 50
	// compiledMetricDataset 是指标表在撰写任务中的数据集名称。
	compiledMetricDataset = "指标结果"
)

// compiledWritingTools 是按设计思路撰写时开放的工具。数据已由核对过的算子链算好，
// 因此不提供加工、断言与核验工具，智能体不能改变口径，只能读取、查询结果与换算。
var compiledWritingTools = []string{"get_unit_context", "get_unit_context_part", "query_dataset", "compute", "submit_unit_conclusion"}

// compiledWritingJob 把算子链的计算结果整理为一次撰写任务：指标表与各明细表各为一个数据集，
// 设计思路决定结论的排版、思路与内容，规则只带样式渲染规则（加工规则已在算子链中执行）。
func compiledWritingJob(title, design string, opt engine.RuleOptimization, metrics topicConclusionBlock, tables []detailOutput, params []unitParameter) *unitAnalysisJob {
	job := &unitAnalysisJob{title: title, design: design, compiled: true, params: params, ids: map[string]string{}, optimization: &engine.RuleOptimization{}}
	for _, group := range [][]engine.RuleCard{opt.LogicCards, opt.StyleCards} {
		for _, card := range group {
			if card.Rendered() {
				job.optimization.StyleCards = append(job.optimization.StyleCards, card)
			}
			job.requirements = append(job.requirements, card.Instruction)
		}
	}
	// 逻辑卡中的条件标签同样是交付要求。只传给写作及主题核对，不重新执行数据加工。
	job.optimization.StyleCards = append(job.optimization.StyleCards, statementBadgeCards(opt)...)
	add := func(in conclusionDatasetInput) {
		in.ID, in.Unit = fmt.Sprintf("d%d", len(job.inputs)+1), title
		job.inputs = append(job.inputs, in)
	}
	if len(metrics.Rows) > 0 {
		in := conclusionDatasetInput{Name: compiledMetricDataset}
		for _, name := range metrics.Columns {
			in.Columns = append(in.Columns, engine.Column{Field: name, Label: name, Type: "string"})
		}
		for _, cells := range metrics.Rows {
			row := body{}
			for i, name := range metrics.Columns {
				row[name] = cells[i]
			}
			in.Rows = append(in.Rows, row)
		}
		add(in)
	}
	for _, d := range tables {
		in := conclusionDatasetInput{Name: d.Label, Dataset: d.Dataset, Partial: d.Table.Truncated(), total: d.Table.Total, scope: d.scope, selection: d.selection}
		for _, c := range d.Table.Columns {
			in.Columns = append(in.Columns, engine.Column{Field: c.ID, Label: cmp.Or(c.Name, c.ID), Type: c.Type, Unit: d.units[c.ID]})
		}
		for _, cells := range d.Table.Rows {
			row := body{}
			for i, c := range d.Table.Columns {
				if i < len(cells) {
					row[c.ID] = cells[i]
				}
			}
			in.Rows = append(in.Rows, row)
		}
		add(in)
		// 同一数据集有多张明细时，渲染规则的数据集范围对应第一张即可：范围只用于说明适用对象。
		if _, ok := job.ids[d.Dataset]; !ok {
			job.ids[d.Dataset] = job.inputs[len(job.inputs)-1].ID
		}
		if in.Partial {
			job.missing = append(job.missing, fmt.Sprintf("「%s」共 %d 条，只提供前 %d 条；总数可引用 %d，其余数字不得外推到全部", d.Label, d.Table.Total, len(d.Table.Rows), d.Table.Total))
		}
	}
	return job
}

// compiledNotice 说明撰写任务的数据来源与边界，随上下文交给智能体。
const compiledNotice = "本单元的数据已按发布时核对过的算子链加工完成，datasets 就是最终结果，没有也不需要加工工具：请直接读取（行数较多时用 query_dataset；各数据集的字段不同，规则新增的列只在对应的结果表中，查询时以该数据集列出的 columns 为准），按设计思路撰写结论，用 submit_unit_conclusion 提交。" +
	"结论中的每个数字都须取自 datasets、对它们的查询或 compute 结果；已经是比率或合计的指标不要再求和、平均。" +
	"金额列没有写明单位时，先按作者说明的单位与量级判断它以元还是万元存放，再用 compute 换算后写成万或亿（以万元存放的 43012.3 写成 4.3 亿元时计算 43012.3 / 10000），不要心算。" +
	"「业务提示」列是规则对该指标的判定，写到相关对象时须沿用其判断，不得改变等级或自行归因。" +
	"结论写给业务读者：不要提及设计思路、规则配置，也不要说明哪些要求没有采纳。"

// compiledLedgerText 把算子链结果中以文本给出的数字（如「1.60 亿」「95.2%」）登记进数字台账。
func compiledLedgerText(l *numberLedger, inputs []conclusionDatasetInput) {
	for _, in := range inputs {
		marks := columnMarks(in.Rows, in.Columns)
		for i, row := range in.Rows {
			for field, v := range row {
				if text, ok := v.(string); ok {
					l.addText(text, ledgerContext, fmt.Sprintf("%s「%s」第 %d 行「%s」", in.ID, in.Name, i+1, field))
				} else {
					before := len(l.entries)
					l.addValue(v, ledgerContext, fmt.Sprintf("%s「%s」第 %d 行「%s」", in.ID, in.Name, i+1, field))
					l.mark(before, marks[field])
				}
			}
		}
	}
}

// writeCompiledUnits 为填写了设计思路的单元并行撰写结论，成功时替换指标表。任何一项核对未通过、
// 超时或智能体不可用时保留原指标表，数字不会因撰写失败而缺失或出错；中间稿不转发给调用方。
// reserve 是撰写结束后须留给后续步骤的时间。
func (s *Server) writeCompiledUnits(ctx context.Context, units []topicUnitConclusion, reserve time.Duration) {
	s.writeCompiled(ctx, units, reserve, func(ctx context.Context, job *unitAnalysisJob) (*topicConclusionReport, error) {
		return s.runUnitAnalysisStages(ctx, job)
	})
}

// settleUnit 在退回次数用完后处理仍没有依据的数字：只删去所在的句子、单元格、标题或表格，其余已核对的文字照常交付。
//
// 整份丢弃会因为一两个数字失去全部按设计思路写好的内容。核对标准不变：删减后重新核对，仍有未核实的数字、或正文删去过半时
// 返回原结论，由 writeCompiled 按未通过核对处理，改用结果表。其他核对未通过时也不处理。
func (h *ruleConfigMCPHandler) settleUnit(ctx context.Context, report *topicConclusionReport) *topicConclusionReport {
	if report == nil || report.NumberCheck == nil || report.NumberCheck.Status != numberCheckUnverified && report.NumberCheck.Status != numberCheckUnmatched {
		return report
	}
	next := report.clone()
	trim := &reportTrimmer{report: next, title: escapeInlineHTMLText(h.job.title), titles: designRuleOf(h.job.design).Titles, touched: map[string]bool{}}
	clean := trim.numbers(h)
	trim.compact()
	next.Trimmed = trim.count
	before, after := reportLength(report), reportLength(next)
	kept := clean && after*2 >= before && len(unverifiedReasons(next)) == 0
	slog.WarnContext(ctx, "unit conclusion trimmed", "unit", h.job.title, "removed", trim.count, "sections", len(next.Sections), "before", before, "after", after, "clean", clean, "kept", kept, "reasons", strings.Join(trim.reasons, " "))
	if !kept {
		return report
	}
	return next
}

// reportLength 是各板块正文的字数，不含标题与表头，用于判断删减后还剩多少内容。
func reportLength(report *topicConclusionReport) int {
	n := 0
	for _, pt := range conclusionTexts(report) {
		if strings.Contains(pt[0], "/items/") || strings.Contains(pt[0], "/rows/") {
			n += len([]rune(strings.TrimSpace(pt[1])))
		}
	}
	return n
}

// noMatches 判断单元读到了数据，但没有对象符合规则条件。这是正常的业务结果，不必撰写，也不算撰写失败；
// 数据源没有返回任何数据，或有数据集未能读取时可能是上游问题，不在此列。
func (unit topicUnitConclusion) noMatches() bool {
	return unit.analysis != nil && !unit.analysis.hasRows() && unit.run.SourceRows > 0 && len(unit.Failures) == 0
}

// writeCompiled 是 writeCompiledUnits 的实现，write 为撰写一个单元的函数。
func (s *Server) writeCompiled(ctx context.Context, units []topicUnitConclusion, reserve time.Duration, write func(context.Context, *unitAnalysisJob) (*topicConclusionReport, error)) {
	var pending []*topicUnitConclusion
	for i := range units {
		if units[i].analysis != nil && units[i].Report != nil {
			units[i].table = units[i].Report
			// 没有命中的单元保留空的结果表并注明，不记为备用结论，数据不变时后台核对因此可以沿用成品。
			if units[i].noMatches() {
				slog.InfoContext(ctx, "compiled unit has no matching rows", "section", units[i].SectionCode, "sourceRows", units[i].run.SourceRows)
				units[i].Notes = append(units[i].Notes, "该单元在本次数据中没有符合规则的发现。")
				continue
			}
			pending = append(pending, &units[i])
		}
	}
	if len(pending) == 0 {
		return
	}
	if sink := conclusionStatusSinkFromContext(ctx); sink != nil {
		_ = sink.SendStatus(conclusionStatus{Stage: "analyzing_units", Message: fmt.Sprintf("正在按设计思路撰写 %d 个业务模块的结论…", len(pending)), Total: len(pending)})
	}
	ctx = withoutConclusionRelay(ctx)
	// 各单元的撰写是主题综合的准备工作，日志统一归到读取步骤，主题进度不会提前显示为撰写或提交。
	ctx = context.WithValue(ctx, piActivityStepKey{}, "read")
	if deadline, ok := ctx.Deadline(); ok {
		limited, cancel := context.WithDeadline(ctx, deadline.Add(-reserve))
		defer cancel()
		ctx = limited
	}
	var wg sync.WaitGroup
	for _, unit := range pending {
		wg.Go(func() {
			report, err := write(context.WithValue(ctx, piDatasetLabelKey{}, unit.Unit), unit.analysis)
			var reasons []string
			if report != nil {
				reasons = unverifiedReasons(report)
			} else if err == nil && !unit.analysis.hasRows() {
				reasons = []string{"没有可用于撰写的数据"}
			}
			if err != nil || report == nil || len(reasons) > 0 {
				slog.WarnContext(ctx, "compiled unit writing fell back to the metric table", "section", unit.SectionCode, "unverified", strings.Join(reasons, "；"), "error", err)
				noteDegraded(ctx, "「"+unit.Unit+"」未能按设计思路撰写，已改用指标表。", reasons, err)
				unit.Notes = append(unit.Notes, "本次未能按设计思路撰写，已按核对后的指标表展示。")
				_ = rulePreviewStep(ctx, "reviewing", "read", "「"+unit.Unit+"」未能按设计思路撰写，改用核对后的指标表。")
				return
			}
			for i := range report.Sections {
				report.Sections[i].markup = markupAll
			}
			unit.Report = report
			if report.Trimmed > 0 {
				noteDegraded(ctx, "「"+unit.Unit+"」的结论删去了部分内容。", []string{fmt.Sprintf("%d 处内容的数字未能对应到加工或查询结果", report.Trimmed)}, nil)
				unit.Notes = append(unit.Notes, fmt.Sprintf("结论中有 %d 处内容找不到数据依据，已删去，其余内容均已通过核对。", report.Trimmed))
			}
			_ = rulePreviewStep(ctx, "reviewing", "read", "「"+unit.Unit+"」的单元结论已完成。")
		})
	}
	wg.Wait()
}

// compiledTool 表示工具在撰写任务中是否开放。
func compiledTool(name string) bool { return slices.Contains(compiledWritingTools, name) }
