package platform

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"rulehub/internal/engine"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// Unit status values passed to the topic writer. Anything other than complete
// is reported as a limitation in the topic conclusion instead of blocking it.
const (
	unitStatusComplete = "complete"
	unitStatusPartial  = "partial"
	unitStatusMissing  = "missing"
	unitStatusFailed   = "failed"
)

// The topic writer sees a bounded digest of each unit's evidence, never raw rows.
const maxSynthesisEvidencePerUnit = 40

// topicUnitConclusion is one analysis unit's outcome as seen by the topic layer:
// the unit's own conclusion (if any) plus how complete the data behind it was.
type topicUnitConclusion struct {
	facts       []engine.VerifiedFact
	SectionCode string                 `json:"sectionCode"`
	Unit        string                 `json:"unit"`
	Status      string                 `json:"status"`
	Notes       []string               `json:"notes,omitempty"`
	Report      *topicConclusionReport `json:"conclusion,omitempty"`
	// Failures lists datasets left out of this unit, with the reason.
	Failures []datasetFailure `json:"failedDatasets,omitempty"`
	design   string
	// designed 表示该单元有加工设计，图形要求已在编排时逐项落实。
	designed bool
	inputs   []conclusionDatasetInput
	analysis *unitAnalysisJob
	// material 是经规则加工后的数据集合，供主题综合查询；不随结论返回。
	material *unitAnalysisJob
	// table 是算子链的指标表报告；结论改由智能体撰写后，规则提示与证据仍以它为准。
	table *topicConclusionReport
	// run 是链路执行的规模，中途失败时保留已读取的部分，仅供执行记录使用。
	run chainRunStats
}

type topicSynthesisStyleRule struct {
	Title       string `json:"title,omitempty"`
	Instruction string `json:"instruction"`
}

// topicSynthesisUnit is the wire form exposed by analysis-topic MCP get_unit_conclusions.
type topicSynthesisUnit struct {
	ID         string                    `json:"id"`
	Unit       string                    `json:"unit"`
	Status     string                    `json:"status"`
	Notes      []string                  `json:"notes,omitempty"`
	Design     string                    `json:"design,omitempty"`
	StyleRules []topicSynthesisStyleRule `json:"styleRules,omitempty"`
	Conclusion *topicSynthesisConclusion `json:"conclusion,omitempty"`
}

type topicSynthesisConclusion struct {
	Title      string                      `json:"title"`
	Sections   []topicConclusionBlock      `json:"sections"`
	StyledText map[string][]conclusionPart `json:"styledText,omitempty"`
	Evidence   []topicSynthesisEvidence    `json:"evidence,omitempty"`
}

type topicSynthesisEvidence struct {
	ID      string `json:"id"`
	Dataset string `json:"dataset,omitempty"`
	Data    any    `json:"data,omitempty"`
}

// topicSynthesisCandidate is the topic writer's submission to submit_topic_conclusion.
// References point at unit ids ("u1") or unit evidence ids ("u1.e2").
type topicSynthesisCandidate struct {
	Title      string                 `json:"title"`
	Sections   []topicConclusionBlock `json:"sections"`
	References []string               `json:"references"`
	Tones      map[string]string      `json:"tones,omitempty"`
}

// writeUnitConclusions produces every unit's conclusion concurrently by
// checking each unit's daily cache or invoking the DeerFlow agent via
// rule-configuration Skill+MCP. A unit without rows is marked missing; a unit
// whose run fails is marked failed. Neither stops the others.
func (s *Server) writeUnitConclusions(ctx context.Context, units []topicUnitConclusion) error {
	statusSink := conclusionStatusSinkFromContext(ctx)
	var pending []*topicUnitConclusion
	for i := range units {
		unit := &units[i]
		if unit.Report != nil {
			continue
		}
		hasRows := slices.ContainsFunc(unit.inputs, func(d conclusionDatasetInput) bool { return len(d.Rows) > 0 })
		if unit.analysis != nil {
			hasRows = unit.analysis.hasRows()
		}
		if !hasRows {
			if unit.Status != unitStatusFailed {
				unit.Status = unitStatusMissing
			}
			continue
		}
		pending = append(pending, unit)
	}
	total := len(pending)
	if statusSink != nil && total > 0 {
		_ = statusSink.SendStatus(conclusionStatus{
			Stage:     "analyzing_units",
			Message:   fmt.Sprintf("正在并发分析 %d 个业务模块…", total),
			Completed: 0,
			Total:     total,
		})
	}
	var completed atomic.Int32
	var wg sync.WaitGroup
	for _, unit := range pending {
		wg.Add(1)
		go func(unit *topicUnitConclusion) {
			defer wg.Done()
			var report *topicConclusionReport
			var err error
			if unit.analysis != nil {
				unitCtx := context.WithValue(ctx, piDatasetLabelKey{}, unit.Unit)
				report, err = s.runUnitAnalysis(unitCtx, unit.analysis)
			}
			switch {
			case err != nil:
				unit.Status = unitStatusFailed
				unit.Notes = append(unit.Notes, "该单元结论本次未能生成。")
			case report == nil:
				unit.Notes = append(unit.Notes, "该单元在本次数据中没有符合规则的发现。")
			default:
				unit.Report = report
				if len(report.Unverified) > 0 {
					unit.Notes = append(unit.Notes, "该单元结论未通过全部核验，已标注为未验证："+strings.Join(report.Unverified, "；"))
				}
			}
			if statusSink != nil && total > 0 {
				done := int(completed.Add(1))
				_ = statusSink.SendStatus(conclusionStatus{
					Stage:     "analyzing_units",
					Message:   fmt.Sprintf("已完成 %d/%d 个业务模块分析", done, total),
					Completed: done,
					Total:     total,
				})
			}
		}(unit)
	}
	wg.Wait()
	return ctx.Err()
}

// recoverableConclusionFailure reports a model failure after which already
// written unit conclusions are still returned.
func recoverableConclusionFailure(err error) bool {
	var p *problem
	return recoverablePiFailure(err) || errors.As(err, &p) && p.Code == "PI_INPUT_TOO_LARGE"
}

// unitStatusFor derives the status that the topic layer reports for a unit from
// the completeness of its datasets.
func unitStatusFor(inputs []conclusionDatasetInput, complete bool) string {
	if !complete {
		return unitStatusPartial
	}
	if slices.ContainsFunc(inputs, func(d conclusionDatasetInput) bool { return d.Partial }) {
		return unitStatusPartial
	}
	return unitStatusComplete
}

// synthesizeTopicFromUnits invokes the DeerFlow agent with the
// "analysis-topic" skill and a scoped MCP execution token bound to
// /internal/v1/mcp/analysis-topic. The agent calls get_topic_context,
// get_unit_conclusions (which concurrently resolves unit conclusions via cache
// or rule-configuration Skill+MCP), and submit_topic_conclusion.
func (s *Server) synthesizeTopicFromUnits(ctx context.Context, meta mcpSessionMeta, title, topicDesign string, units []topicUnitConclusion) (*topicConclusionReport, error) {
	hasAnyInput := false
	for i := range units {
		if units[i].Report != nil ||
			(units[i].analysis != nil && units[i].analysis.hasRows()) ||
			slices.ContainsFunc(units[i].inputs, func(d conclusionDatasetInput) bool { return len(d.Rows) > 0 }) {
			hasAnyInput = true
			break
		}
	}
	if !hasAnyInput {
		for i := range units {
			if units[i].Status != unitStatusFailed {
				units[i].Status = unitStatusMissing
			}
		}
		return nil, nil
	}
	agent := s.skillAgent()
	if agent == nil {
		return nil, issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用主题结论服务", "")
	}

	statusSink := conclusionStatusSinkFromContext(ctx)
	var synthNotified sync.Once
	handler := newAnalysisTopicMCPHandler(s, title, topicDesign, units, func(unitCtx context.Context, target []topicUnitConclusion) error {
		runCtx := withoutConclusionRelay(unitCtx)
		if statusSink != nil {
			runCtx = withConclusionStatusSink(runCtx, statusSink)
		}
		err := s.writeUnitConclusions(runCtx, target)
		if err == nil && statusSink != nil {
			synthNotified.Do(func() {
				_ = statusSink.SendStatus(conclusionStatus{
					Stage:   "synthesizing",
					Message: "各模块分析已完成，正在综合汇总最终结论…",
				})
			})
		}
		return err
	})
	handler.plan, _ = ctx.Value(outputPlanKeyCtx{}).(*outputPlan)
	// 计划按全部单元编排；分支由文字判断时不能要求写出每个计划板块。
	if undeclaredBranch(topicDesign) {
		handler.plan = nil
	}
	handler.data, handler.owners = newTopicMaterials(title, topicDesign, units)
	handler.reviewing = handler.data != nil
	// 已有全部正式结果时按行绑定默认分析；涉及自定设计或不完整来源，继续由综合智能体撰写及复核。
	if report := handler.boundTopicBrief(ctx); report != nil {
		return report, nil
	}
	token, cleanup := s.mcp.register(mcpAnalysisDomain, meta, handler, mcpDefaultTokenTTL)
	defer cleanup()

	reqBody := unifiedAgentRequest{
		accepted:       func() bool { return handler.acceptedReport() != nil },
		Skill:          mcpAnalysisDomain,
		MCPURL:         s.mcpEndpointURL(mcpAnalysisDomain),
		ExecutionToken: token,
		Task: &unifiedAgentTask{
			Title: title,
			Mode:  cmp.Or(meta.Mode, "preview"),
		},
	}

	var returned topicConclusionReport
	var report *topicConclusionReport
	runCtx := ctx
	if handler.reviewing {
		runCtx = topicAttempts(ctx)
	}
	err := agent.runSkill(runCtx, reqBody, &returned, func() error {
		if accepted := handler.acceptedReport(); accepted != nil {
			report = accepted
			return nil
		}
		if !handler.reviewing && strings.TrimSpace(returned.Title) != "" && len(returned.Sections) > 0 {
			r := returned
			if r.Method == "" {
				r.Method = "unit-conclusions"
			}
			report = &r
			return nil
		}
		return invalidPiOutput()
	})
	if err != nil && handler.reviewing && !errors.Is(ctx.Err(), context.Canceled) {
		// 运行中断不等于没有内容：已保存或被退回的板块经核对后仍可交付。
		if report = handler.recoverDraft(ctx); report != nil {
			slog.WarnContext(ctx, "topic conclusion recovered from saved sections", "topic", title, "sections", len(report.Sections), "error", err)
			err = nil
		}
	}
	if err != nil {
		return nil, handler.deliveryError(err)
	}
	if handler.reviewing {
		recovered := report != nil && report.Recovered
		if report = handler.settle(ctx, handler.review(ctx, meta, report)); report != nil {
			report.Recovered = recovered
		}
	}
	// 复核可能删去句子，因此在最后核对单元是否都已写到。
	// 复核后仍有未通过的核对项时，原本会改用各单元结论；分支只写在文字里时不能这样代替。
	if handler.reviewing && undeclaredBranch(topicDesign) && (report == nil || len(unverifiedReasons(report)) > 0) {
		return nil, handler.deliveryError(invalidPiOutput())
	}
	if report != nil {
		report.restoreListings(ctx, handler.plan, topicDesign, units)
		report.restoreOmittedUnits(ctx, topicDesign, units)
	}
	return report, nil
}

func unitStyleRules(unit topicUnitConclusion) []topicSynthesisStyleRule {
	if unit.analysis == nil {
		unit.analysis = unit.material
	}
	if unit.analysis == nil {
		return nil
	}
	if unit.analysis.optimization != nil && len(unit.analysis.optimization.StyleCards) > 0 {
		out := make([]topicSynthesisStyleRule, 0, len(unit.analysis.optimization.StyleCards))
		for _, card := range unit.analysis.optimization.StyleCards {
			if strings.TrimSpace(card.Instruction) == "" {
				continue
			}
			out = append(out, topicSynthesisStyleRule{
				Title:       strings.TrimSpace(card.Title),
				Instruction: strings.TrimSpace(card.Instruction),
			})
		}
		if len(out) > 0 {
			return out
		}
	}
	if len(unit.analysis.style) == 0 {
		return nil
	}
	out := make([]topicSynthesisStyleRule, 0, len(unit.analysis.style))
	for _, rule := range unit.analysis.style {
		if !rule.Enabled || strings.TrimSpace(rule.Instruction) == "" {
			continue
		}
		out = append(out, topicSynthesisStyleRule{
			Title:       strings.TrimSpace(rule.Name),
			Instruction: strings.TrimSpace(rule.Instruction),
		})
	}
	return out
}

// topicSynthesisRequest assigns stable ids to units ("u1") and their evidence
// ("u1.e1") and returns the evidence index used to resolve the writer's citations.
func topicSynthesisRequest(units []topicUnitConclusion) ([]topicSynthesisUnit, map[string]topicConclusionEvidence) {
	wire := make([]topicSynthesisUnit, 0, len(units))
	evidence := map[string]topicConclusionEvidence{}
	for i, unit := range units {
		id := fmt.Sprintf("u%d", i+1)
		item := topicSynthesisUnit{
			ID:         id,
			Unit:       unit.Unit,
			Status:     unit.Status,
			Notes:      unit.Notes,
			Design:     truncateRunes(unit.design, 2000),
			StyleRules: unitStyleRules(unit),
		}
		if unit.Report != nil {
			conclusion := &topicSynthesisConclusion{
				Title:      unit.Report.Title,
				Sections:   unit.Report.Sections,
				StyledText: unit.Report.StyledText,
			}
			for j, e := range unit.Report.Evidence {
				if j >= maxSynthesisEvidencePerUnit {
					break
				}
				ref := fmt.Sprintf("%s.e%d", id, j+1)
				var data any = e.Data
				if len(e.Data) == 0 {
					data = e.Values
				}
				conclusion.Evidence = append(conclusion.Evidence, topicSynthesisEvidence{ID: ref, Dataset: e.Values["dataset"], Data: data})
				evidence[ref] = e
			}
			item.Conclusion = conclusion
		}
		wire = append(wire, item)
	}
	return wire, evidence
}

func truncateRunes(text string, limit int) string {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit]) + "…"
}

func (c topicSynthesisCandidate) finish(evidence map[string]topicConclusionEvidence, units int) (*topicConclusionReport, error) {
	title := sanitizeAndClipConclusionText(c.Title, 400)
	if strings.TrimSpace(stripConclusionInlineHTML(title)) == "" {
		return nil, invalidPiOutput()
	}
	report := &topicConclusionReport{Method: "unit-conclusions", Title: title}
	texts := map[string]string{"/title": title}
	for _, block := range c.Sections {
		if sectionsFull(report.Sections, block, topicMaxSections) {
			break
		}
		block.Heading = sanitizeAndClipConclusionText(block.Heading, 8000)
		// 标题可以留空：只要求逐行输出的设计思路不需要板块标题，正文照常保留。
		if strings.TrimSpace(stripConclusionInlineHTML(block.Heading)) == "" {
			block.Heading = ""
		}
		path := fmt.Sprintf("/sections/%d", len(report.Sections))
		switch block.Layout {
		case "table":
			columns := nonBlankStyled(block.Columns, 12)
			if len(columns) == 0 || len(block.Rows) == 0 {
				continue
			}
			var rows [][]string
			for _, row := range block.Rows {
				if len(rows) >= topicMaxRows {
					break
				}
				fitted := make([]string, len(columns))
				filled := false
				for k := range fitted {
					fitted[k] = "—"
					if k < len(row) {
						cell := sanitizeAndClipConclusionText(row[k], 8000)
						if strings.TrimSpace(stripConclusionInlineHTML(cell)) != "" {
							fitted[k], filled = cell, true
						}
					}
				}
				if filled {
					rows = append(rows, fitted)
				}
			}
			if len(rows) == 0 {
				continue
			}
			block.Columns, block.Rows, block.Items = columns, rows, nil
			for j, label := range columns {
				texts[fmt.Sprintf("%s/columns/%d", path, j)] = label
			}
			for j, row := range rows {
				for k, cell := range row {
					texts[fmt.Sprintf("%s/rows/%d/%d", path, j, k)] = cell
				}
			}
		case "paragraphs", "bullets":
			items := nonBlankStyled(block.Items, topicMaxItems)
			if len(items) == 0 {
				continue
			}
			block.Items, block.Columns, block.Rows = items, nil, nil
			for j, item := range items {
				texts[fmt.Sprintf("%s/items/%d", path, j)] = item
			}
		default:
			continue
		}
		if block.Heading != "" {
			texts[path+"/heading"] = block.Heading
		}
		report.Sections = append(report.Sections, block)
	}
	if len(report.Sections) == 0 {
		return nil, invalidPiOutput()
	}
	for _, ref := range c.References {
		if e, ok := evidence[ref]; ok {
			if !slices.ContainsFunc(report.Evidence, func(x topicConclusionEvidence) bool { return x.ID == e.ID && x.SectionCode == e.SectionCode }) {
				report.Evidence = append(report.Evidence, e)
			}
		}
	}
	for path, tone := range c.Tones {
		if texts[path] != "" && slices.Contains([]string{"emphasis", "info", "warning", "critical", "met", "below"}, tone) {
			report.setStyledText(path, []conclusionPart{{Text: texts[path], Tone: tone}})
		}
	}
	return report, nil
}
