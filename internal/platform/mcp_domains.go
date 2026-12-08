package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"rulehub/internal/engine"
)

const topicDesignStructureRequirement = "严格按照 topicDesign 规定的分块结构、标题、顺序与版式输出 sections，禁止擅自新增「关键推论与风险提示」「口径与数据局限」「行动建议」等设计思路未要求的板块；如存在非 complete 单元，请将简短限制融入涉及该单元的对应板块正文内。"

type topicBoilerplateRule struct {
	headingPattern *regexp.Regexp
	designKeywords []string
}

var unrequestedTopicSectionRules = []topicBoilerplateRule{
	{
		headingPattern: regexp.MustCompile(`(?i)(?:口[径徑][与與].*局限|[数數][据據]局限|口[径徑][说說]明|口[径徑]提示|局限性?[说說]明|局限性?[与與]口[径徑]|局限性?[与與][边邊]界|完整度[说說]明|[数數][据據]完整度|[数數][据據][范範][围圍][与與]局限|[数數][据據]缺失[说說]明|口[径徑][与與][边邊]界|[边邊]界[与與]局限|[说說]明[与與]局限)`),
		designKeywords: []string{"口径", "口徑", "局限", "完整度", "数据缺失", "數據缺失", "边界说明", "邊界說明", "数据说明", "數據說明"},
	},
	{
		headingPattern: regexp.MustCompile(`(?i)(?:[关關][键鍵]推[论論]|核心推[论論]|推[论論][与與][风風][险險]|[风風][险險]提示|[风風][险險][预預]警|[风風][险險][与與]提示|[风風][险險][与與]建[议議]|[风風][险險][与與][关關]注|[潜潛]在[风風][险險]|主要[风風][险險])`),
		designKeywords: []string{"推论", "推論", "风险", "風險", "预警", "預警", "隐患", "隱患", "警示"},
	},
	{
		headingPattern: regexp.MustCompile(`(?i)(?:管理洞察[与與]行[动動]建[议議]|行[动動]建[议議]|[业業][务務]建[议議]|[后後][续續]建[议議]|管理建[议議]|改[进進]建[议議]|[优優]化建[议議]|[结結][论論][与與]建[议議])`),
		designKeywords: []string{"建议", "建議", "举措", "舉措", "措施", "行动", "行動", "对策", "對策", "改进", "改進", "优化", "優化", "方案"},
	},
}

func isUnrequestedTopicSection(heading, topicDesign string) bool {
	if strings.TrimSpace(topicDesign) == "" {
		return false
	}
	heading = strings.TrimSpace(heading)
	if heading == "" {
		return false
	}
	for _, rule := range unrequestedTopicSectionRules {
		if !rule.headingPattern.MatchString(heading) {
			continue
		}
		authorized := false
		for _, kw := range rule.designKeywords {
			if strings.Contains(topicDesign, kw) {
				authorized = true
				break
			}
		}
		if !authorized {
			return true
		}
	}
	return false
}

const mcpContextSampleRowLimit = 5

// ruleConfigMCPHandler serves the rule-configuration MCP domain tools for a
// single scoped unit analysis execution.
type ruleConfigMCPHandler struct {
	job *unitAnalysisJob

	mu       sync.Mutex
	accepted *topicConclusionReport
}

func newRuleConfigMCPHandler(job *unitAnalysisJob) *ruleConfigMCPHandler {
	return &ruleConfigMCPHandler{job: job}
}

func (h *ruleConfigMCPHandler) acceptedReport() *topicConclusionReport {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.accepted
}

func (h *ruleConfigMCPHandler) tools() []mcpToolDefinition {
	return []mcpToolDefinition{
		{
			Name:        "get_unit_context",
			Description: "读取当前分析单元的设计思路、润色后的逻辑/样式规则、字段提示，以及授权数据集的元信息（行数、列定义和少量预览样例行）。",
			InputSchema: body{
				"type":                 "object",
				"properties":           body{},
				"additionalProperties": false,
			},
		},
		{
			Name:        "query_dataset",
			Description: "对指定数据集在服务端执行确定性筛选、分组聚合（count/sum/avg/min/max/count_distinct）、排序、分页或抽样查询，返回精确数值与 1-based _row 行号用于证据引用。",
			InputSchema: body{
				"type": "object",
				"properties": body{
					"dataset": body{"type": "string", "description": "数据集标识，例如 d1、datasetId 或数据集名称"},
					"filters": body{
						"type": "array",
						"items": body{
							"type": "object",
							"properties": body{
								"field": body{"type": "string"},
								"op":    body{"type": "string", "enum": []string{"eq", "ne", "gt", "gte", "lt", "lte", "in", "not_in", "contains", "not_contains", "starts_with", "ends_with", "is_null", "is_not_null"}},
								"value": body{},
							},
							"required": []string{"field", "op"},
						},
					},
					"groupBy": body{"type": "array", "items": body{"type": "string"}},
					"metrics": body{
						"type": "array",
						"items": body{
							"type": "object",
							"properties": body{
								"alias": body{"type": "string"},
								"op":    body{"type": "string", "enum": []string{"count", "sum", "avg", "min", "max", "count_distinct"}},
								"field": body{"type": "string"},
							},
							"required": []string{"op"},
						},
					},
					"orderBy": body{
						"type": "array",
						"items": body{
							"type": "object",
							"properties": body{
								"field":     body{"type": "string"},
								"direction": body{"type": "string", "enum": []string{"asc", "desc"}},
							},
							"required": []string{"field"},
						},
					},
					"select": body{"type": "array", "items": body{"type": "string"}},
					"limit":  body{"type": "integer", "minimum": 1, "maximum": mcpQueryMaxLimit},
					"offset": body{"type": "integer", "minimum": 0},
					"sample": body{"type": "integer", "minimum": 1, "maximum": mcpQueryMaxLimit},
				},
				"required": []string{"dataset"},
			},
		},
		{
			Name:        "submit_unit_conclusion",
			Description: "提交结构化分析单元结论并进行行号范围与结构校验。正文、标题与表格单元格均支持安全白名单行内 HTML（如 <span class=\"badge critical\">高危</span>、<span style=\"color:#d93025;font-weight:bold\">77.77%</span>、<strong>重点</strong>、<em>斜体</em>），请严格按 styleCards 落实样式规则并统一使用简体中文输出。校验通过后返回规范结论；未通过时返回具体错误以便修正后重新提交。",
			InputSchema: body{
				"type": "object",
				"properties": body{
					"title": body{"type": "string", "description": "简体中文结论标题（可含安全行内 HTML 样式）"},
					"sections": body{
						"type":        "array",
						"description": "结构化板块列表；items、columns 与 rows 单元格支持安全白名单行内 HTML（span/strong/em/u/s/mark 及 color/background-color/font-weight/font-style/font-size/font-family/text-decoration/class）",
						"items": body{
							"type": "object",
							"properties": body{
								"heading": body{"type": "string"},
								"layout":  body{"type": "string", "enum": []string{"paragraphs", "bullets", "table"}},
								"items":   body{"type": "array", "items": body{"type": "string"}},
								"columns": body{"type": "array", "items": body{"type": "string"}},
								"rows":    body{"type": "array", "items": body{"type": "array", "items": body{"type": "string"}}},
							},
							"required": []string{"heading", "layout"},
						},
					},
					"references": body{
						"type": "array",
						"items": body{
							"type": "object",
							"properties": body{
								"dataset": body{"type": "string", "description": "数据集标识（如 d1）"},
								"row":     body{"type": "integer", "minimum": 1, "description": "1-based 行号"},
							},
							"required": []string{"dataset", "row"},
						},
					},
					"tones": body{
						"type":                 "object",
						"additionalProperties": body{"type": "string", "enum": []string{"emphasis", "info", "warning", "critical", "met", "below"}},
					},
				},
				"required": []string{"title", "sections", "references"},
			},
		},
	}
}

func (h *ruleConfigMCPHandler) call(ctx context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	switch name {
	case "get_unit_context":
		return h.getUnitContext()
	case "query_dataset":
		return h.queryDataset(rawArgs)
	case "submit_unit_conclusion":
		return h.submitUnitConclusion(rawArgs)
	default:
		return mcpToolError(body{"error": "unknown tool: " + name})
	}
}

func (h *ruleConfigMCPHandler) getUnitContext() mcpToolResult {
	job := h.job
	effectiveDesign := unitDesignOrDefault(job.design)
	if len(job.missing) > 0 {
		effectiveDesign = strings.TrimSpace(effectiveDesign + "\n\n本次未纳入的数据集：" + strings.Join(job.missing, "、") + "。结论只依据已纳入的数据集，请在开头说明缺少这些数据集，不推测其数据。")
	}

	polished := h.effectivePolishedRules()
	datasets := make([]body, 0, len(job.inputs))
	for _, ds := range job.inputs {
		cols := make([]body, 0, len(ds.Columns))
		for _, c := range ds.Columns {
			cols = append(cols, body{"field": c.Field, "label": c.Label, "type": c.Type})
		}
		sampleCount := min(len(ds.Rows), mcpContextSampleRowLimit)
		samples := make([]body, 0, sampleCount)
		for i := 0; i < sampleCount; i++ {
			row := body{"_row": i + 1}
			for k, v := range ds.Rows[i] {
				row[k] = transportScalar(v)
			}
			samples = append(samples, row)
		}
		datasets = append(datasets, body{
			"id":         ds.ID,
			"datasetId":  ds.Dataset,
			"name":       ds.Name,
			"rowCount":   len(ds.Rows),
			"partial":    ds.Partial,
			"columns":    cols,
			"sampleRows": samples,
		})
	}

	return mcpToolOK(body{
		"title":           job.title,
		"designMarkdown":  effectiveDesign,
		"defaultDesign":   strings.TrimSpace(job.design) == "",
		"missingDatasets": job.missing,
		"polishedRules":   polished,
		"datasets":        datasets,
	})
}

func (h *ruleConfigMCPHandler) effectivePolishedRules() body {
	job := h.job
	var opt engine.RuleOptimization
	if job.optimization != nil && len(job.optimization.LogicCards)+len(job.optimization.StyleCards) > 0 {
		opt = *job.optimization
	} else {
		opt = draftRuleOptimization(ruleDrafts{Logic: job.logic, Style: job.style})
	}
	mapCards := func(cards []engine.RuleCard) []body {
		out := make([]body, 0, len(cards))
		for _, card := range cards {
			entry := body{"title": card.Title, "instruction": card.Instruction}
			var dsIDs []string
			for scope, id := range job.ids {
				if card.AppliesToDataset(scope) {
					dsIDs = append(dsIDs, id)
				}
			}
			slices.SortFunc(dsIDs, func(a, b string) int { return datasetOrdinal(a) - datasetOrdinal(b) })
			if len(dsIDs) > 0 && len(dsIDs) < len(job.inputs) {
				entry["datasets"] = dsIDs
			}
			out = append(out, entry)
		}
		return out
	}
	notes := make([]body, 0, len(opt.FieldNotes))
	for _, n := range opt.FieldNotes {
		notes = append(notes, body{"datasetIds": n.DatasetIDs, "message": n.Message})
	}
	return body{
		"summary":    opt.Summary,
		"logicCards": mapCards(opt.LogicCards),
		"styleCards": mapCards(opt.StyleCards),
		"fieldNotes": notes,
	}
}

func (h *ruleConfigMCPHandler) resolveDataset(selector string) (conclusionDatasetInput, bool) {
	selector = strings.TrimSpace(selector)
	for _, ds := range h.job.inputs {
		if ds.ID == selector || ds.Dataset == selector || ds.Name == selector {
			return ds, true
		}
	}
	for _, ds := range h.job.inputs {
		if strings.EqualFold(ds.ID, selector) || strings.EqualFold(ds.Dataset, selector) || strings.EqualFold(ds.Name, selector) {
			return ds, true
		}
	}
	return conclusionDatasetInput{}, false
}

func (h *ruleConfigMCPHandler) queryDataset(rawArgs json.RawMessage) mcpToolResult {
	var args mcpQueryDatasetArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return mcpToolError(body{"error": "invalid query_dataset arguments: " + err.Error()})
	}
	ds, ok := h.resolveDataset(args.Dataset)
	if !ok {
		available := make([]string, 0, len(h.job.inputs))
		for _, item := range h.job.inputs {
			available = append(available, fmt.Sprintf("%s (%s)", item.ID, item.Name))
		}
		return mcpToolError(body{"error": fmt.Sprintf("unknown dataset %q; available: %s", args.Dataset, strings.Join(available, ", "))})
	}
	res, err := executeMCPDatasetQuery(ds, args)
	if err != nil {
		return mcpToolError(body{"error": err.Error()})
	}
	return mcpToolOK(res)
}

func (h *ruleConfigMCPHandler) submitUnitConclusion(rawArgs json.RawMessage) mcpToolResult {
	var candidate processedReportCandidate
	if err := json.Unmarshal(rawArgs, &candidate); err != nil {
		return mcpToolError(body{
			"accepted": false,
			"errors":   []string{"JSON 参数格式错误：" + err.Error()},
			"feedback": "请按 { title, sections, references: [{dataset, row}], tones? } 格式提交有效 JSON。",
		})
	}
	var errs []string
	if strings.TrimSpace(candidate.Title) == "" {
		errs = append(errs, "title 不能为空")
	}
	if len(candidate.Sections) == 0 {
		errs = append(errs, "sections 不能为空，至少需要 1 个有效内容板块")
	}
	// Normalize dataset selectors in references to canonical d1/d2 IDs and validate row bounds.
	hasRows := h.job.hasRows()
	validRefs := make([]processedCitation, 0, len(candidate.References))
	for _, ref := range candidate.References {
		ds, ok := h.resolveDataset(ref.Dataset)
		if !ok {
			errs = append(errs, fmt.Sprintf("引用了不存在的数据集 %q", ref.Dataset))
			continue
		}
		if ref.Row < 1 || ref.Row > len(ds.Rows) {
			errs = append(errs, fmt.Sprintf("数据集 %s 的引用行号 %d 超出有效范围 [1, %d]", ds.ID, ref.Row, len(ds.Rows)))
			continue
		}
		validRefs = append(validRefs, processedCitation{Dataset: ds.ID, Row: ref.Row})
	}
	if hasRows && len(validRefs) == 0 {
		errs = append(errs, "references 至少须包含 1 条指向真实数据行（1-based _row）的有效证据引用")
	}
	// Check for internal identifier leakage in title/headings/items.
	if previewImplementationNote.MatchString(stripConclusionInlineHTML(candidate.Title)) {
		errs = append(errs, "title 包含内部技术字段名，请使用自然简体中文业务表达")
	}
	for i, sec := range candidate.Sections {
		if previewImplementationNote.MatchString(stripConclusionInlineHTML(sec.Heading)) {
			errs = append(errs, fmt.Sprintf("sections[%d].heading 包含内部技术字段名", i))
		}
		for _, item := range sec.Items {
			if previewImplementationNote.MatchString(stripConclusionInlineHTML(item)) {
				errs = append(errs, fmt.Sprintf("sections[%d].items 包含内部技术字段名", i))
				break
			}
		}
	}
	if len(errs) > 0 {
		return mcpToolError(body{
			"accepted": false,
			"errors":   errs,
			"feedback": "提交未通过校验：" + strings.Join(errs, "；") + "。请修正后重新调用 submit_unit_conclusion。",
		})
	}
	candidate.References = validRefs
	report, err := candidate.finish(h.job.inputs)
	if err != nil || report == nil {
		msg := "结论结构不完整：请确保至少包含 1 个有效板块（table 须有非空 columns 和 rows；paragraphs/bullets 须有非空 items）"
		return mcpToolError(body{
			"accepted": false,
			"errors":   []string{msg},
			"feedback": msg,
		})
	}
	report.Method = "unit-analysis"
	h.mu.Lock()
	h.accepted = report
	h.mu.Unlock()
	return mcpToolOK(body{
		"accepted":   true,
		"conclusion": report,
	})
}

// analysisTopicMCPHandler serves the analysis-topic MCP domain tools for a
// single scoped topic synthesis execution.
type analysisTopicMCPHandler struct {
	server      *Server
	title       string
	topicDesign string
	units       []topicUnitConclusion
	unitRunner  func(ctx context.Context, units []topicUnitConclusion) error

	resolveOnce sync.Once
	resolveErr  error
	resolved    bool
	wireUnits   []topicSynthesisUnit
	evidenceMap map[string]topicConclusionEvidence
	unitEv      map[string][]topicConclusionEvidence

	mu       sync.Mutex
	accepted *topicConclusionReport
}

func newAnalysisTopicMCPHandler(s *Server, title, topicDesign string, units []topicUnitConclusion, runner func(context.Context, []topicUnitConclusion) error) *analysisTopicMCPHandler {
	return &analysisTopicMCPHandler{
		server:      s,
		title:       title,
		topicDesign: topicDesign,
		units:       units,
		unitRunner:  runner,
	}
}

func (h *analysisTopicMCPHandler) acceptedReport() *topicConclusionReport {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.accepted
}

func (h *analysisTopicMCPHandler) resolvedUnits() []topicUnitConclusion {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.units
}

func (h *analysisTopicMCPHandler) tools() []mcpToolDefinition {
	return []mcpToolDefinition{
		{
			Name:        "get_topic_context",
			Description: "读取当前分析主题的标题、主题设计思路，以及按章节排序的各分析单元设计思路。",
			InputSchema: body{
				"type":                 "object",
				"properties":           body{},
				"additionalProperties": false,
			},
		},
		{
			Name:        "get_unit_conclusions",
			Description: "并发获取各分析单元的最终结构化结论、数据完整度状态（complete/partial/missing/failed）、限制说明与核心证据（不包含底层原始明细行）。",
			InputSchema: body{
				"type":                 "object",
				"properties":           body{},
				"additionalProperties": false,
			},
		},
		{
			Name:        "submit_topic_conclusion",
			Description: "提交主题级最终综合结论，并校验是否严格遵循主题设计思路（topicDesign）的分块结构、引用的单元/证据标识与样式路径。当 defaultDesign=false 时，sections 必须严格按 topicDesign 的分块与顺序组织，严禁擅自新增未要求的附加板块（如关键推论与风险提示、口径与数据局限等）。正文与单元格支持安全白名单行内 HTML（如 <span class=\"badge critical\">高危</span>、<span style=\"color:#d93025;font-weight:bold\">77.77%</span>、<strong>重点</strong>），请延续上游样式规则并严格使用简体中文输出。校验通过后返回规范结论；未通过时返回具体错误以便修正。",
			InputSchema: body{
				"type": "object",
				"properties": body{
					"title": body{"type": "string", "description": "简体中文主题结论标题（可含安全行内 HTML 样式）"},
					"sections": body{
						"type":        "array",
						"description": "严格按 topicDesign 规定的分块结构与顺序组织的板块列表；defaultDesign=false 时禁止擅自新增设计思路未要求的附加板块；items 与表格单元格支持安全白名单行内 HTML 样式",
						"items": body{
							"type": "object",
							"properties": body{
								"heading": body{"type": "string"},
								"layout":  body{"type": "string", "enum": []string{"paragraphs", "bullets", "table"}},
								"items":   body{"type": "array", "items": body{"type": "string"}},
								"columns": body{"type": "array", "items": body{"type": "string"}},
								"rows":    body{"type": "array", "items": body{"type": "array", "items": body{"type": "string"}}},
							},
							"required": []string{"heading", "layout"},
						},
					},
					"references": body{
						"type":        "array",
						"items":       body{"type": "string"},
						"description": "引用的单元标识（如 u1）或单元证据标识（如 u1.e1）",
					},
					"tones": body{
						"type":                 "object",
						"additionalProperties": body{"type": "string", "enum": []string{"emphasis", "info", "warning", "critical", "met", "below"}},
					},
				},
				"required": []string{"title", "sections", "references"},
			},
		},
	}
}

func (h *analysisTopicMCPHandler) call(ctx context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	switch name {
	case "get_topic_context":
		return h.getTopicContext()
	case "get_unit_conclusions":
		return h.getUnitConclusions(ctx)
	case "submit_topic_conclusion":
		return h.submitTopicConclusion(rawArgs)
	default:
		return mcpToolError(body{"error": "unknown tool: " + name})
	}
}

func (h *analysisTopicMCPHandler) getTopicContext() mcpToolResult {
	units := make([]body, 0, len(h.units))
	for i, u := range h.units {
		entry := body{
			"id":          fmt.Sprintf("u%d", i+1),
			"sectionCode": u.SectionCode,
			"title":       u.Unit,
		}
		if design := truncateRunes(u.design, 2000); design != "" {
			entry["design"] = design
		}
		if styleRules := unitStyleRules(u); len(styleRules) > 0 {
			entry["styleRules"] = styleRules
		}
		units = append(units, entry)
	}
	isDefault := strings.TrimSpace(h.topicDesign) == ""
	payload := body{
		"title":         h.title,
		"topicDesign":   topicDesignOrDefault(h.topicDesign),
		"defaultDesign": isDefault,
		"units":         units,
	}
	if !isDefault {
		payload["structureRequirement"] = topicDesignStructureRequirement
	}
	return mcpToolOK(payload)
}

func (h *analysisTopicMCPHandler) getUnitConclusions(ctx context.Context) mcpToolResult {
	h.resolveOnce.Do(func() {
		if h.unitRunner != nil {
			h.resolveErr = h.unitRunner(ctx, h.units)
		}
		wire, evMap := topicSynthesisRequest(h.units)
		// Attach sectionCode onto each wire unit and index per-unit evidence.
		unitEv := map[string][]topicConclusionEvidence{}
		for i, u := range h.units {
			id := fmt.Sprintf("u%d", i+1)
			if u.Report != nil {
				unitEv[id] = u.Report.Evidence
			}
		}
		h.mu.Lock()
		h.wireUnits = wire
		h.evidenceMap = evMap
		h.unitEv = unitEv
		h.resolved = true
		h.mu.Unlock()
	})
	if h.resolveErr != nil && ctx.Err() != nil {
		return mcpToolError(body{"error": "unit conclusion execution cancelled"})
	}
	h.mu.Lock()
	wire := h.wireUnits
	h.mu.Unlock()
	items := make([]body, 0, len(wire))
	for i, w := range wire {
		item := body{
			"id":          w.ID,
			"sectionCode": h.units[i].SectionCode,
			"unit":        w.Unit,
			"status":      w.Status,
			"notes":       w.Notes,
		}
		if w.Design != "" {
			item["design"] = w.Design
		}
		if len(w.StyleRules) > 0 {
			item["styleRules"] = w.StyleRules
		}
		if w.Conclusion != nil {
			item["conclusion"] = w.Conclusion
		}
		items = append(items, item)
	}
	isDefault := strings.TrimSpace(h.topicDesign) == ""
	payload := body{
		"units":         items,
		"topicDesign":   topicDesignOrDefault(h.topicDesign),
		"defaultDesign": isDefault,
	}
	if !isDefault {
		payload["structureRequirement"] = topicDesignStructureRequirement
	}
	return mcpToolOK(payload)
}

func (h *analysisTopicMCPHandler) submitTopicConclusion(rawArgs json.RawMessage) mcpToolResult {
	h.mu.Lock()
	resolved := h.resolved
	evMap := h.evidenceMap
	unitEv := h.unitEv
	unitCount := len(h.units)
	h.mu.Unlock()

	if !resolved {
		return mcpToolError(body{
			"accepted": false,
			"errors":   []string{"尚未获取各分析单元结论"},
			"feedback": "请先调用 get_unit_conclusions 获取各分析单元结论后，再调用 submit_topic_conclusion。",
		})
	}

	var candidate topicSynthesisCandidate
	if err := json.Unmarshal(rawArgs, &candidate); err != nil {
		return mcpToolError(body{
			"accepted": false,
			"errors":   []string{"JSON 参数格式错误：" + err.Error()},
			"feedback": "请按 { title, sections, references: [\"u1.e1\", ...], tones? } 格式提交有效 JSON。",
		})
	}
	var errs []string
	if strings.TrimSpace(candidate.Title) == "" {
		errs = append(errs, "title 不能为空")
	}
	if len(candidate.Sections) == 0 {
		errs = append(errs, "sections 不能为空，至少需要 1 个有效内容板块")
	}
	if previewImplementationNote.MatchString(stripConclusionInlineHTML(candidate.Title)) {
		errs = append(errs, "title 包含内部技术字段名，请使用自然简体中文业务表达")
	}
	for i, sec := range candidate.Sections {
		plainHeading := stripConclusionInlineHTML(sec.Heading)
		if isUnrequestedTopicSection(plainHeading, h.topicDesign) {
			errs = append(errs, fmt.Sprintf("sections[%d]「%s」属于设计思路未要求的附加板块，请删除该板块并严格按 topicDesign 规定的板块结构与顺序输出（非完整单元的限制请简短融入对应板块正文内，不要另起板块）", i, strings.TrimSpace(plainHeading)))
		}
		if previewImplementationNote.MatchString(plainHeading) {
			errs = append(errs, fmt.Sprintf("sections[%d].heading 包含内部技术字段名", i))
		}
		for _, item := range sec.Items {
			if previewImplementationNote.MatchString(stripConclusionInlineHTML(item)) {
				errs = append(errs, fmt.Sprintf("sections[%d].items 包含内部技术字段名", i))
				break
			}
		}
	}
	validUnitIDs := map[string]bool{}
	for i := 0; i < unitCount; i++ {
		validUnitIDs["u"+strconv.Itoa(i+1)] = true
	}
	expandedRefs := make([]string, 0, len(candidate.References))
	for _, ref := range candidate.References {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue
		}
		if _, ok := evMap[ref]; ok {
			expandedRefs = append(expandedRefs, ref)
			continue
		}
		if validUnitIDs[ref] {
			// A unit-level citation ("u1") maps to that unit's evidence entries (up to 3).
			count := 0
			for j := range unitEv[ref] {
				if count >= 3 {
					break
				}
				evID := fmt.Sprintf("%s.e%d", ref, j+1)
				if _, ok := evMap[evID]; ok {
					expandedRefs = append(expandedRefs, evID)
					count++
				}
			}
			continue
		}
		errs = append(errs, fmt.Sprintf("引用标识 %q 无效（有效单元为 u1..u%d，证据标识形如 u1.e1）", ref, unitCount))
	}
	if len(evMap) > 0 && len(candidate.References) == 0 {
		errs = append(errs, "references 不能为空，请至少引用一个已存在的单元或证据标识（如 u1 或 u1.e1）")
	}
	if len(errs) > 0 {
		return mcpToolError(body{
			"accepted": false,
			"errors":   errs,
			"feedback": "提交未通过校验：" + strings.Join(errs, "；") + "。请修正后重新调用 submit_topic_conclusion。",
		})
	}
	candidate.References = expandedRefs
	report, err := candidate.finish(evMap, unitCount)
	if err != nil || report == nil {
		msg := "主题结论结构不完整：请确保至少包含 1 个有效板块（table 须有非空 columns 和 rows；paragraphs/bullets 须有非空 items）"
		return mcpToolError(body{
			"accepted": false,
			"errors":   []string{msg},
			"feedback": msg,
		})
	}
	h.mu.Lock()
	h.accepted = report
	h.mu.Unlock()
	return mcpToolOK(body{
		"accepted":   true,
		"conclusion": report,
	})
}
