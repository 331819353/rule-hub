package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

const analysisContract = "agent-analysis-v1"
const analysisInputLimit = 8 << 20
const analysisOutputLimit = (4 << 20) + 1024

// isAnalysis identifies plans whose business logic lives in a versioned JavaScript function.
func (p *datasetExecutionPlan) isAnalysis() bool { return p != nil && p.Contract == analysisContract }

// needsAnalysis distinguishes skipped clauses from informational notices about a
// sort key that did execute. An existing cross-dataset aggregation keeps its joint input.
func (p *datasetExecutionPlan) needsAnalysis() bool {
	return p != nil && p.acrossRule() == "" && slices.ContainsFunc(p.Gaps, func(g capabilityGap) bool {
		return g.Kind != gapKindField || !slices.ContainsFunc(p.Sort, func(s sortStep) bool { return s.RuleID == g.RuleID })
	})
}

// analysisPlan freezes the permitted input projection and structural rules. The
// script implements the full set of applicable text rules once, preserving their order.
func analysisPlan(dataset string, native *nativePlan, columns []engine.Column, table engine.Table) *datasetExecutionPlan {
	p := &datasetExecutionPlan{DatasetID: dataset, Contract: analysisContract, Native: native, Fields: allVisibleFields(columns)}
	used := append(native.referencedFields(), p.fieldIDs()...)
	for _, f := range table.Fields {
		if slices.Contains(used, f.ID) {
			p.PhysicalInputs = append(p.PhysicalInputs, f.ID)
		}
	}
	slices.Sort(p.PhysicalInputs)
	return p
}

// analysisSpecification describes the goal, applicable clauses and the authorized
// schema. Actual source values go only to the sandbox used for trial execution.
func analysisSpecification(cfg engine.Config, design string, sample effectSample, plan *datasetExecutionPlan) body {
	scope := rulePreviewScope(cfg, plan.DatasetID)
	rules := publishedEffectRules(cfg)
	logicCards, styleCards := rules.CardsForDataset(scope)
	scoped := func(group []engine.AgentRule, cards []engine.RuleCard) []body {
		out := []body{}
		for _, r := range group {
			if r.Enabled && r.AppliesToDataset(scope) && slices.ContainsFunc(cards, func(c engine.RuleCard) bool { return slices.Contains(c.SourceRuleIDs, r.RuleID) }) {
				out = append(out, body{"name": r.Name, "instruction": r.Instruction, "weight": r.Weight, "before": r.Before, "after": r.After, "testCases": r.TestCases})
			}
		}
		return out
	}
	columns := []engine.Column{}
	for _, c := range sample.Columns {
		if slices.ContainsFunc(plan.Fields, func(f planField) bool { return f.ID == c.FieldID }) {
			columns = append(columns, c)
		}
	}
	var bindings []engine.RuleFieldBinding
	for _, card := range logicCards {
		for _, b := range card.FieldBindings {
			if b.DatasetID == scope && slices.ContainsFunc(columns, func(c engine.Column) bool { return c.FieldID == b.FieldID }) {
				bindings = append(bindings, b)
			}
		}
	}
	return body{"unit": cfg.Name, "design": design, "dataset": sample.name, "columns": columns, "bindings": bindings,
		"logic": scoped(cfg.AgentLogicRules, logicCards), "style": scoped(cfg.AgentStyleRules, styleCards), "polished": effectRule(rules, scope)}
}

type analysisFinding struct {
	Summary    string `json:"summary"`
	SourceRows []int  `json:"sourceRows"`
	Tone       string `json:"tone,omitempty"`
}

type analysisResult struct {
	SHA256      string            `json:"scriptSha256"`
	Records     []body            `json:"records"`
	Conclusions []analysisFinding `json:"conclusions"`
}

// analysisRows projects only contract inputs. Transport numbers as decimal text
// before JavaScript parses JSON, so integer identifiers and amounts keep their precision.
func analysisRows(fields []planField, rows []engine.Row) []body {
	out := make([]body, 0, len(rows))
	for _, row := range rows {
		item := body{}
		for _, field := range fields {
			v := row.Data[field.Alias]
			if v != nil && (field.Type == "decimal" || field.Type == "integer") {
				v = fmt.Sprint(v)
			}
			item[field.Alias] = v
		}
		out = append(out, item)
	}
	return out
}

// runAnalysis rechecks the script identity, result shape and every one-based
// evidence reference before either the preview or public API can use the result.
func (s *Server) runAnalysis(ctx context.Context, spec publishedRuleScript, rows []body) (analysisResult, error) {
	var result analysisResult
	if s.piAgent == nil {
		return result, issue(503, "PI_NOT_CONFIGURED", "执行分析脚本需要配置 Pi 服务", "")
	}
	if spec.Source == "" || spec.SHA256 != scriptDigest(spec.Source) {
		return result, issue(409, "RULE_PACKAGE_SCHEMA_CHANGED", "当前分析脚本与发布版本不一致", "")
	}
	err := s.piAgent.run(ctx, "execute-analysis", body{"source": spec.Source, "rows": rows}, &result, func() error {
		if result.SHA256 != spec.SHA256 || result.Records == nil || result.Conclusions == nil ||
			len(rows) == 0 && len(result.Records)+len(result.Conclusions) != 0 {
			return invalidPiOutput()
		}
		for _, record := range result.Records {
			if record == nil {
				return invalidPiOutput()
			}
			for key, value := range record {
				if strings.TrimSpace(key) == "" {
					return invalidPiOutput()
				}
				switch v := value.(type) {
				case nil, string, bool, json.Number:
				case []any:
					for _, item := range v {
						if _, ok := item.(string); !ok {
							return invalidPiOutput()
						}
					}
				default:
					return invalidPiOutput()
				}
			}
		}
		for _, item := range result.Conclusions {
			if strings.TrimSpace(item.Summary) == "" || len(item.Summary) > 16000 || !slices.Contains([]string{"", "info", "warning", "critical", "emphasis"}, item.Tone) ||
				len(item.SourceRows) == 0 || len(item.SourceRows) > 12 {
				return invalidPiOutput()
			}
			for i, n := range item.SourceRows {
				if n < 1 || n > len(rows) || slices.Contains(item.SourceRows[:i], n) {
					return invalidPiOutput()
				}
			}
		}
		return nil
	})
	return result, err
}

// prepareAnalysis reuses only code from the same tenant, authorization and
// specification. A saved candidate must run on the current sample before publication.
func (s *Server) prepareAnalysis(ctx context.Context, spec publishedRuleScript, specification body, scope string, rows []body) (publishedRuleScript, analysisResult, error) {
	if s.piAgent == nil {
		return spec, analysisResult{}, issue(503, "PI_NOT_CONFIGURED", "此规则需要 Agent 编写分析脚本，请配置 Pi 模型服务", "")
	}
	key := fingerprint([]any{analysisContract, scope, spec.PlanSHA256, specification})
	cache := &s.piAgent.analysisScripts
	if cached := cache.get(key); cached != nil {
		spec.Source, spec.SHA256 = cached.source, scriptDigest(cached.source)
		result, err := s.runAnalysis(ctx, spec, rows)
		if err == nil || ctx.Err() != nil {
			return spec, result, err
		}
		cache.discard(key, cached)
	}
	var candidate struct {
		Source string `json:"source"`
	}
	err := s.piAgent.run(ctx, "generate-analysis", body{"specification": specification, "rows": rows}, &candidate, func() error {
		if strings.TrimSpace(candidate.Source) == "" || len(candidate.Source) > 12<<10 {
			return invalidPiOutput()
		}
		return nil
	})
	if err != nil {
		return spec, analysisResult{}, err
	}
	spec.Source, spec.SHA256 = candidate.Source, scriptDigest(candidate.Source)
	result, err := s.runAnalysis(ctx, spec, rows)
	if err == nil {
		cache.save(key, spec.Source)
	}
	return spec, result, err
}

// presentAnalysis uses the same findings as the service and escapes all text.
// Its sample count describes input rows even when a script filters or aggregates them.
func (sample *effectSample) presentAnalysis(result analysisResult) {
	sample.analysisCount = new(len(sample.Rows))
	var lines strings.Builder
	references := []int{}
	for _, finding := range result.Conclusions {
		class := "line"
		if finding.Tone != "" {
			class += " " + finding.Tone
		}
		fmt.Fprintf(&lines, `<span class="%s">%s</span>`, class, html.EscapeString(finding.Summary))
		for _, n := range finding.SourceRows {
			if !slices.Contains(references, n) {
				references = append(references, n)
			}
		}
	}
	if len(result.Conclusions) == 0 {
		lines.WriteString(`<span class="line">本次样本未产生符合规则的结论。</span>`)
	}
	sample.plannedPreview = &ruleAgentPreview{Title: sample.name, HTML: lines.String(), SampleRows: references, Notes: []string{}}
	keys := map[string]bool{}
	sample.Rows = make([]engine.Row, 0, len(result.Records))
	for _, record := range result.Records {
		for k := range record {
			keys[k] = true
		}
		sample.Rows = append(sample.Rows, engine.Row{Data: record})
	}
	columns := []engine.Column{}
	for _, c := range sample.Columns {
		if keys[c.Field] {
			columns = append(columns, c)
			delete(keys, c.Field)
		}
	}
	var extra []string
	for k := range keys {
		extra = append(extra, k)
	}
	slices.Sort(extra)
	for _, k := range extra {
		columns = append(columns, engine.Column{Field: k, Label: k, Type: "string"})
	}
	sample.Columns = columns
}

// completeAnalysis evaluates the complete authorized dataset once, so global
// ranking, totals and ratios span database and HTTP pages. Never truncate a query.
func (s *Server) completeAnalysis(ctx context.Context, scan datasetScan, spec publishedRuleScript, name string, output serviceOutput) (body, int, error) {
	input := []body{}
	sourceRows, size := 0, len(spec.Source)
	err := scan(func(page engine.Result) error {
		sourceRows += page.Examined
		batch := analysisRows(spec.Plan.Fields, page.Rows)
		encoded, err := json.Marshal(batch)
		if err != nil {
			return err
		}
		size += len(encoded)
		if size > analysisInputLimit {
			return issue(422, "PI_INPUT_TOO_LARGE", "完整数据集超过分析脚本单次输入上限，请缩小查询范围", "")
		}
		input = append(input, batch...)
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	result, err := s.runAnalysis(ctx, spec, input)
	if err != nil {
		return nil, 0, err
	}
	status := "script_executed"
	if len(input) == 0 {
		status = "no_data"
	}
	dataset := body{"datasetId": spec.DatasetID, "contract": analysisContract, "grain": spec.Grain, "name": name,
		"verification": status, "sourceRowCount": sourceRows, "resultRowCount": len(result.Records), "scriptSha256": spec.SHA256, "planSha256": spec.PlanSHA256}
	if output != outputConclusions {
		records := make([]body, 0, len(result.Records))
		for _, data := range result.Records {
			records = append(records, body{"data": data})
		}
		dataset["records"] = records
	}
	if output != outputData {
		conclusions := make([]body, 0, len(result.Conclusions))
		for _, finding := range result.Conclusions {
			evidence := make([]body, 0, len(finding.SourceRows))
			for _, n := range finding.SourceRows {
				evidence = append(evidence, input[n-1])
			}
			item := body{"summary": finding.Summary, "sourceRows": finding.SourceRows, "evidence": evidence}
			if finding.Tone != "" {
				item["tone"] = finding.Tone
			}
			conclusions = append(conclusions, item)
		}
		dataset["conclusions"] = conclusions
	}
	return dataset, sourceRows, nil
}
