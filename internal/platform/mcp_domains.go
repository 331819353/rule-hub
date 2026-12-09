package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"rulehub/internal/engine"
)

const mcpContextSampleRowLimit = 5

// ruleConfigMCPHandler serves the rule-configuration MCP domain tools for a
// single scoped unit analysis execution.
type ruleConfigMCPHandler struct {
	job *unitAnalysisJob

	mu       sync.Mutex
	accepted *topicConclusionReport
	// processed holds the datasets built by process_dataset in this execution,
	// addressable as p1, p2, ... by later queries, processing and citations.
	processed []*processedDataset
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
			Name:        "process_dataset",
			Description: "按润色后的逻辑规则，对指定数据集（d1… 或已有加工结果集 p1…）按顺序执行声明式加工步骤，由服务端确定性计算并保存为新的加工结果集（p1、p2…）。每一行都保留与原始数据集行号的映射（_src），每一步记录输入/输出行数，便于核对加工是否正确。步骤类型：filter（conditions + match all/any）、derive（field + expr 算术表达式，或 field + cases/default 分类）、aggregate（groupBy + metrics）、sort（orderBy）、select（fields）、limit（count）。每一步用 ruleRef 标注所实现的逻辑规则编号（如 L1）。表达式中用 {字段} 引用字段，支持 + - * / ( )、round(x,n)、abs(x)、days_between({开始},{结束})、hours_between({开始},{结束})；任一操作数为空或除以 0 时结果为空。",
			InputSchema: body{
				"type": "object",
				"properties": body{
					"dataset": body{"type": "string", "description": "输入数据集标识：授权数据集 d1…，或已有加工结果集 p1…"},
					"name":    body{"type": "string", "description": "加工结果集的业务名称，例如「本月已结案工单」"},
					"steps": body{
						"type":        "array",
						"minItems":    1,
						"maxItems":    mcpProcessMaxSteps,
						"description": "按顺序执行的加工步骤",
						"items": body{
							"type": "object",
							"properties": body{
								"op":      body{"type": "string", "enum": []string{"filter", "derive", "aggregate", "sort", "select", "limit"}},
								"ruleRef": body{"type": "string", "description": "本步骤实现的润色后逻辑规则编号（如 L1）；不对应具体规则的辅助步骤可留空"},
								"note":    body{"type": "string", "description": "可选：本步骤的业务说明"},
								"match":   body{"type": "string", "enum": []string{"all", "any"}, "description": "filter：条件同时满足（all，默认）或满足任一（any）"},
								"conditions": body{
									"type":        "array",
									"description": "filter：筛选条件",
									"items":       mcpConditionSchema(),
								},
								"field": body{"type": "string", "description": "derive：新字段名称（不可与已有字段重名）"},
								"expr":  body{"type": "string", "description": "derive：算术表达式，例如 round({实际金额} / {目标金额} * 100, 2)"},
								"cases": body{
									"type":        "array",
									"description": "derive：分类规则，按顺序取第一个命中的分支",
									"items": body{
										"type": "object",
										"properties": body{
											"when":  body{"type": "array", "items": mcpConditionSchema()},
											"match": body{"type": "string", "enum": []string{"all", "any"}},
											"value": body{"description": "命中时的取值；写成 \"{字段}\" 时取该字段的值"},
										},
										"required": []string{"when", "value"},
									},
								},
								"default": body{"description": "derive：所有分支都未命中时的取值"},
								"groupBy": body{"type": "array", "items": body{"type": "string"}, "description": "aggregate：分组字段"},
								"metrics": body{
									"type":        "array",
									"description": "aggregate：聚合指标",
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
								"fields": body{"type": "array", "items": body{"type": "string"}, "description": "select：保留的字段及顺序"},
								"count":  body{"type": "integer", "minimum": 1, "description": "limit：保留前 N 行"},
							},
							"required": []string{"op"},
						},
					},
					"limit": body{"type": "integer", "minimum": 1, "maximum": mcpQueryMaxLimit, "description": "返回预览的行数（默认 50）；完整结果已保存，可用 query_dataset 分页读取"},
				},
				"required": []string{"dataset", "steps"},
			},
		},
		{
			Name:        "query_dataset",
			Description: "对指定数据集在服务端执行确定性筛选、分组聚合（count/sum/avg/min/max/count_distinct）、排序、分页或抽样查询，返回精确数值与 1-based _row 行号用于证据引用。",
			InputSchema: body{
				"type": "object",
				"properties": body{
					"dataset": body{"type": "string", "description": "数据集标识，例如 d1、datasetId、数据集名称，或加工结果集 p1"},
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
			Description: "提交结构化分析单元结论，平台仅做结构规范化后直接交付。designMarkdown 是分析指引，结论须用查数结果自行撰写，不能原样复述设计思路；板块数量与标题由你按分析结果组织，仅当 expectedSections 存在（作者明确声明展示标题）时需包含这些板块并保持顺序；样式规则负责视觉样式与重点强调。正文、标题与表格单元格均支持安全白名单行内 HTML（如 <span class=\"badge critical\">高危</span>、<span style=\"color:#d93025;font-weight:bold\">77.77%</span>、<strong>重点</strong>、<em>斜体</em>），统一使用简体中文输出。",
			InputSchema: body{
				"type": "object",
				"properties": body{
					"title": body{"type": "string", "description": "简体中文结论标题（可含安全行内 HTML 样式）"},
					"sections": body{
						"type":        "array",
						"description": "按分析结果组织的板块列表（存在 expectedSections 时包含其声明的展示标题并保持顺序）；items、columns 与 rows 单元格支持安全白名单行内 HTML",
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
	case "process_dataset":
		return h.processDataset(rawArgs)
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
	isDefault := strings.TrimSpace(job.design) == ""
	structureReq, expectedSections, sectionSpecs := designStructureRequirement(job.design)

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

	payload := body{
		"title":           job.title,
		"designMarkdown":  effectiveDesign,
		"defaultDesign":   isDefault,
		"missingDatasets": job.missing,
		"polishedRules":   polished,
		"datasets":        datasets,
	}
	if len(job.missing) > 0 {
		payload["missingDatasetNotice"] = "本次未纳入的数据集：" + strings.Join(job.missing, "、") + "。结论只依据已纳入的数据集，不要推测缺失数据；涉及这些数据时在相关正文中简短说明缺口即可。"
	}
	if structureReq != "" {
		payload["structureRequirement"] = structureReq
	}
	if len(expectedSections) > 0 {
		payload["expectedSections"] = expectedSections
		payload["sectionRequirements"] = sectionSpecs
	}
	return mcpToolOK(payload)
}

func (h *ruleConfigMCPHandler) effectivePolishedRules() body {
	job := h.job
	var opt engine.RuleOptimization
	if job.optimization != nil && len(job.optimization.LogicCards)+len(job.optimization.StyleCards) > 0 {
		opt = *job.optimization
	} else {
		opt = draftRuleOptimization(ruleDrafts{Logic: job.logic, Style: job.style})
	}
	// Each card gets a stable id (L1, L2… for logic, S1, S2… for style) that
	// process_dataset steps cite as ruleRef.
	mapCards := func(prefix string, cards []engine.RuleCard) []body {
		out := make([]body, 0, len(cards))
		for i, card := range cards {
			entry := body{"id": prefix + strconv.Itoa(i+1), "title": card.Title, "instruction": card.Instruction}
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
		"logicCards": mapCards("L", opt.LogicCards),
		"styleCards": mapCards("S", opt.StyleCards),
		"fieldNotes": notes,
	}
}

func (h *ruleConfigMCPHandler) resolveDataset(selector string) (conclusionDatasetInput, bool) {
	selector = strings.TrimSpace(selector)
	h.mu.Lock()
	for _, p := range h.processed {
		if strings.EqualFold(p.ID, selector) {
			h.mu.Unlock()
			return p.asInput(), true
		}
	}
	h.mu.Unlock()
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

// processDataset runs process_dataset: it executes the declared steps on an
// authorized or processed dataset and stores the result as the next p-id.
func (h *ruleConfigMCPHandler) processDataset(rawArgs json.RawMessage) mcpToolResult {
	var args mcpProcessDatasetArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return mcpToolError(body{"error": "invalid process_dataset arguments: " + err.Error()})
	}
	limit := mcpProcessDefaultLimit
	if args.Limit != nil {
		if *args.Limit < 1 || *args.Limit > mcpQueryMaxLimit {
			return mcpToolError(body{"error": fmt.Sprintf("limit must be between 1 and %d", mcpQueryMaxLimit)})
		}
		limit = *args.Limit
	}
	input, ok := h.resolveDataset(args.Dataset)
	if !ok {
		return mcpToolError(body{"error": fmt.Sprintf("unknown dataset %q; available: %s", args.Dataset, strings.Join(h.datasetChoices(), ", "))})
	}
	h.mu.Lock()
	count := len(h.processed)
	h.mu.Unlock()
	if count >= mcpProcessMaxDatasets {
		return mcpToolError(body{"error": fmt.Sprintf("at most %d processed datasets per analysis; reuse an existing one", mcpProcessMaxDatasets)})
	}
	result, err := executeMCPProcess(nextProcessedID(count), input, args)
	if err != nil {
		return mcpToolError(body{"error": err.Error()})
	}
	h.mu.Lock()
	result.ID = nextProcessedID(len(h.processed))
	h.processed = append(h.processed, result)
	h.mu.Unlock()
	return mcpToolOK(processedDatasetResponse(result, limit))
}

// datasetChoices lists the dataset ids the agent may address, for errors.
func (h *ruleConfigMCPHandler) datasetChoices() []string {
	out := make([]string, 0, len(h.job.inputs))
	for _, item := range h.job.inputs {
		out = append(out, fmt.Sprintf("%s (%s)", item.ID, item.Name))
	}
	h.mu.Lock()
	for _, p := range h.processed {
		out = append(out, fmt.Sprintf("%s (%s)", p.ID, p.Name))
	}
	h.mu.Unlock()
	return out
}

// processedSummaries returns the bounded views of every processed dataset.
func (h *ruleConfigMCPHandler) processedSummaries() []processedDatasetSummary {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.processed) == 0 {
		return nil
	}
	out := make([]processedDatasetSummary, 0, len(h.processed))
	for _, p := range h.processed {
		out = append(out, p.summary())
	}
	return out
}

// groundingInputs returns the authorized datasets followed by the processed
// ones, so citations may point at either.
func (h *ruleConfigMCPHandler) groundingInputs() []conclusionDatasetInput {
	out := slices.Clone(h.job.inputs)
	h.mu.Lock()
	for _, p := range h.processed {
		out = append(out, p.asInput())
	}
	h.mu.Unlock()
	return out
}

func (h *ruleConfigMCPHandler) queryDataset(rawArgs json.RawMessage) mcpToolResult {
	var args mcpQueryDatasetArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return mcpToolError(body{"error": "invalid query_dataset arguments: " + err.Error()})
	}
	ds, ok := h.resolveDataset(args.Dataset)
	if !ok {
		return mcpToolError(body{"error": fmt.Sprintf("unknown dataset %q; available: %s", args.Dataset, strings.Join(h.datasetChoices(), ", "))})
	}
	res, err := executeMCPDatasetQuery(ds, args)
	if err != nil {
		return mcpToolError(body{"error": err.Error()})
	}
	return mcpToolOK(res)
}

// submitUnitConclusion accepts the agent's unit conclusion as submitted. The
// platform no longer applies business checks (design alignment, evidence
// row bounds, verbatim design copies or internal field names): it only parses
// the JSON, keeps the references that point at real dataset rows so evidence
// can still be attached, and normalizes the structure into a canonical report.
// A submission is refused only when it carries no renderable section at all,
// because there would be nothing to deliver.
func (h *ruleConfigMCPHandler) submitUnitConclusion(rawArgs json.RawMessage) mcpToolResult {
	var candidate processedReportCandidate
	if err := json.Unmarshal(rawArgs, &candidate); err != nil {
		return mcpToolError(body{
			"accepted": false,
			"errors":   []string{"JSON 参数格式错误：" + err.Error()},
			"feedback": "请按 { title, sections, references?, tones? } 格式提交有效 JSON。",
		})
	}
	// Resolve dataset selectors to canonical d1/d2 IDs; unresolvable references
	// are dropped silently instead of rejecting the submission.
	validRefs := make([]processedCitation, 0, len(candidate.References))
	for _, ref := range candidate.References {
		if ds, ok := h.resolveDataset(ref.Dataset); ok && ref.Row >= 1 && ref.Row <= len(ds.Rows) {
			validRefs = append(validRefs, processedCitation{Dataset: ds.ID, Row: ref.Row})
		}
	}
	candidate.References = validRefs
	report, err := candidate.finish(h.groundingInputs())
	if err != nil || report == nil {
		msg := "结论没有可输出的内容：请提供非空 title，并至少包含 1 个有效板块（table 须有非空 columns 和 rows；paragraphs/bullets 须有非空 items）"
		return mcpToolError(body{
			"accepted": false,
			"errors":   []string{msg},
			"feedback": msg,
		})
	}
	report.Method = "unit-analysis"
	// The accepted report keeps the processed datasets for preview; the copy
	// returned to the agent omits them so the tool result stays small.
	returned := *report
	report.ProcessedDatasets = h.processedSummaries()
	h.mu.Lock()
	h.accepted = report
	h.mu.Unlock()
	return mcpToolOK(body{
		"accepted":   true,
		"conclusion": &returned,
	})
}

// mcpConditionSchema is the JSON schema of one filter condition, shared by
// process_dataset filter steps and derive cases.
func mcpConditionSchema() body {
	return body{
		"type": "object",
		"properties": body{
			"field": body{"type": "string"},
			"op":    body{"type": "string", "enum": []string{"eq", "ne", "gt", "gte", "lt", "lte", "in", "not_in", "contains", "not_contains", "starts_with", "ends_with", "is_null", "is_not_null"}},
			"value": body{},
		},
		"required": []string{"field", "op"},
	}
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
			Description: "提交主题级最终综合结论，平台仅做结构规范化后直接交付。topicDesign 是综合分析的指引，结论须依据单元结论与证据自行撰写，不能原样复述设计思路；板块数量与标题由你按分析结果组织，仅当 expectedSections 存在（作者明确声明展示标题）时需包含这些板块并保持顺序。正文与单元格支持安全白名单行内 HTML（如 <span class=\"badge critical\">高危</span>、<span style=\"color:#d93025;font-weight:bold\">77.77%</span>、<strong>重点</strong>），请延续上游样式规则并严格使用简体中文输出。提交后返回规范结论；仅当没有任何可输出板块时返回错误。",
			InputSchema: body{
				"type": "object",
				"properties": body{
					"title": body{"type": "string", "description": "简体中文主题结论标题（可含安全行内 HTML 样式）"},
					"sections": body{
						"type":        "array",
						"description": "按综合分析结果组织的板块列表（存在 expectedSections 时包含其声明的展示标题并保持顺序）；items 与表格单元格支持安全白名单行内 HTML 样式",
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
	structureReq, expectedSections, sectionSpecs := designStructureRequirement(h.topicDesign)
	payload := body{
		"title":         h.title,
		"topicDesign":   topicDesignOrDefault(h.topicDesign),
		"defaultDesign": isDefault,
		"units":         units,
	}
	if structureReq != "" {
		payload["structureRequirement"] = structureReq
	}
	if len(expectedSections) > 0 {
		payload["expectedSections"] = expectedSections
		payload["sectionRequirements"] = sectionSpecs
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
	structureReq, expectedSections, sectionSpecs := designStructureRequirement(h.topicDesign)
	payload := body{
		"units":         items,
		"topicDesign":   topicDesignOrDefault(h.topicDesign),
		"defaultDesign": isDefault,
	}
	if structureReq != "" {
		payload["structureRequirement"] = structureReq
	}
	if len(expectedSections) > 0 {
		payload["expectedSections"] = expectedSections
		payload["sectionRequirements"] = sectionSpecs
	}
	return mcpToolOK(payload)
}

// submitTopicConclusion accepts the agent's topic conclusion as submitted.
// Business checks (calling get_unit_conclusions first, design alignment,
// verbatim design copies, internal field names and reference validity) are
// not applied: references that match known unit or evidence IDs are expanded
// into evidence, unknown ones are ignored, and the structure is normalized.
// Only a submission with no renderable section is refused.
func (h *analysisTopicMCPHandler) submitTopicConclusion(rawArgs json.RawMessage) mcpToolResult {
	h.mu.Lock()
	evMap := h.evidenceMap
	unitEv := h.unitEv
	unitCount := len(h.units)
	h.mu.Unlock()

	var candidate topicSynthesisCandidate
	if err := json.Unmarshal(rawArgs, &candidate); err != nil {
		return mcpToolError(body{
			"accepted": false,
			"errors":   []string{"JSON 参数格式错误：" + err.Error()},
			"feedback": "请按 { title, sections, references?, tones? } 格式提交有效 JSON。",
		})
	}
	expandedRefs := make([]string, 0, len(candidate.References))
	for _, ref := range candidate.References {
		ref = strings.TrimSpace(ref)
		if _, ok := evMap[ref]; ok {
			expandedRefs = append(expandedRefs, ref)
			continue
		}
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
	}
	candidate.References = expandedRefs
	report, err := candidate.finish(evMap, unitCount)
	if err != nil || report == nil {
		msg := "主题结论没有可输出的内容：请提供非空 title，并至少包含 1 个有效板块（table 须有非空 columns 和 rows；paragraphs/bullets 须有非空 items）"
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
