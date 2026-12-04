package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"regexp"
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

// authoredDatasetPlan binds every new dataset to a Pi script, including a plain
// projection. Recognized operations describe the business contract for the author.
// Oracle's explicitly configured budget contract additionally requires database verification.
func authoredDatasetPlan(id string, compiled *datasetExecutionPlan, visible []engine.Column, table engine.Table) (*datasetExecutionPlan, error) {
	if compiled != nil && compiled.Contract == budgetPackageContract && !compiled.needsAnalysis() && compiled.Budget != nil &&
		(len(compiled.Steps) > 0 || len(compiled.Budget.Views) > 0 || compiled.Budget.GapColors) {
		return compiled, nil
	}
	var native *nativePlan
	if compiled != nil {
		native = compiled.Native
	}
	p := analysisPlan(id, native, visible, table)
	if len(p.Fields) == 0 {
		return nil, denied()
	}
	if compiled != nil {
		p.Steps, p.Sort, p.Limit = compiled.Steps, compiled.Sort, compiled.Limit
		p.Calculations, p.Group, p.GroupCalculations = compiled.Calculations, compiled.Group, compiled.GroupCalculations
		p.resolvedBindings = compiled.resolvedBindings
	}
	return p, nil
}

// configureDatasetAuthor builds one script request using only this source's
// readable and usable columns. Drafts and unversioned topic previews share it.
func (s *Server) configureDatasetAuthor(ctx context.Context, cfg engine.Config, id, design string, sample *effectSample) (*datasetExecutionPlan, error) {
	selected, ok := cfg.ForDataset(id)
	if !ok {
		return nil, invalid("数据集不可用", "/datasetId")
	}
	fields := ruleInputFields(sample.access)
	visible, err := engine.ProjectColumns(selected, sample.table, engine.Options{ReadableFieldIDs: fields})
	if err != nil {
		return nil, err
	}
	compiled, err := s.datasetRuleCompiler(ctx, cfg, id, design, visible, sample.table, sample.budget)
	if err != nil {
		return nil, err
	}
	plan, err := authoredDatasetPlan(id, compiled, visible, sample.table)
	if err != nil {
		return nil, err
	}
	if !plan.checkFields(sample.Columns) || !packageFieldsUsable(fields, plan.PhysicalInputs) {
		return nil, denied()
	}
	sample.analysis = &publishedRuleScript{packageSource: packageSource{DatasetID: id}, DataOnly: plan.isAnalysis(),
		Plan: plan, PlanSHA256: jsonFingerprint(plan), Grain: "dataset", FieldIDs: plan.fieldIDs()}
	sample.analysisSpec = analysisSpecification(cfg, design, *sample, plan)
	return plan, nil
}

// scopedAuthorConfig preserves original rule positions for diagnostics while
// keeping operations narrowed away by the accepted polish out of this script.
func scopedAuthorConfig(cfg engine.Config, dataset string) engine.Config {
	if cfg.RuleOptimization == nil {
		return cfg
	}
	scope := rulePreviewScope(cfg, dataset)
	optimization := publishedEffectRules(cfg)
	logic, style := optimization.CardsForDataset(scope)
	enabled := func(rules []engine.AgentRule, cards []engine.RuleCard) []engine.AgentRule {
		out := slices.Clone(rules)
		for i, r := range rules {
			out[i].Enabled = r.Enabled && r.AppliesToDataset(scope) && slices.ContainsFunc(cards, func(c engine.RuleCard) bool {
				return slices.Contains(c.SourceRuleIDs, r.RuleID)
			})
		}
		return out
	}
	cfg.AgentLogicRules, cfg.AgentStyleRules = enabled(cfg.AgentLogicRules, logic), enabled(cfg.AgentStyleRules, style)
	return cfg
}

// oneRowPerInput recognizes an explicit cardinality promise in the original
// scoped instructions. The writer's request for a summary cannot override it.
var oneRowPerInput = regexp.MustCompile(`(?i)(每[一笔筆条條行个個份张張][^，。；;、\n]{0,18}(保留|輸出|输出|產生|产生|生成|返回)[一1][筆笔行條条]|one (output )?(row|record) (per|for each) (input|source))`)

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
	bindings := slices.Clone(plan.resolvedBindings)
	for _, card := range logicCards {
		for _, b := range card.FieldBindings {
			visible := b.Aggregation == "rows" || slices.ContainsFunc(columns, func(c engine.Column) bool { return c.FieldID == b.FieldID })
			if b.DatasetID == scope && visible && !slices.Contains(bindings, b) {
				bindings = append(bindings, b)
			}
		}
	}
	logic := scoped(cfg.AgentLogicRules, logicCards)
	spec := body{"unit": cfg.Name, "design": design, "datasetId": scope, "dataset": sample.name, "sourceId": sample.table.SourceID,
		"tableId": sample.table.ID, "columns": columns, "bindings": bindings,
		"logic": logic, "style": scoped(cfg.AgentStyleRules, styleCards), "polished": effectRule(rules, scope)}
	if plan.Native != nil {
		spec["appliedInputRules"] = plan.Native
	}
	spec["operations"] = body{"filtersAndLabels": plan.Steps, "sort": plan.Sort, "limit": plan.Limit, "calculations": plan.Calculations,
		"group": plan.Group, "groupCalculations": plan.GroupCalculations}
	if plan.Group != nil {
		if plan.acrossRule() != "" {
			spec["outputMode"] = "joint-operands"
			fields := []string{}
			for _, key := range plan.Group.Keys {
				fields = append(fields, key.Alias)
			}
			for _, metric := range plan.Group.Metrics {
				fields = append(fields, metric.Alias)
				if metric.Weight != "" {
					fields = append(fields, metric.Weight)
				}
			}
			slices.Sort(fields)
			spec["operandFields"] = slices.Compact(fields)
		} else {
			spec["groupColumns"] = plan.groupColumns(columns)
		}
	}
	for _, rule := range logic {
		if oneRowPerInput.MatchString(rule["instruction"].(string)) {
			spec["cardinality"] = "one-per-input"
			break
		}
	}
	return spec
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

// validateAnalysisRecords checks every returned field before any intermediate
// or legacy projection enters a public response. Numeric values retain precision.
func validateAnalysisRecords(records []body) error {
	for _, record := range records {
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
	return nil
}

// runAnalysis rechecks the script identity, result shape and every one-based
// evidence reference before either the preview or public API can use the result.
func (s *Server) runAnalysis(ctx context.Context, spec publishedRuleScript, rows []body, accepted ...*string) (analysisResult, error) {
	var result analysisResult
	if s.piAgent == nil {
		return result, issue(503, "PI_NOT_CONFIGURED", "执行分析脚本需要配置 Pi 服务", "")
	}
	if spec.Source == "" || spec.SHA256 != scriptDigest(spec.Source) {
		return result, issue(409, "RULE_PACKAGE_SCHEMA_CHANGED", "当前分析脚本与发布版本不一致", "")
	}
	if spec.DataOnly && strings.HasPrefix(spec.Source, reducerPrefix) {
		page := engine.Result{Examined: len(rows), Rows: make([]engine.Row, len(rows))}
		for i, row := range rows {
			page.Rows[i].Data = row
		}
		data, _, err := s.completeReducedAnalysis(ctx, func(use func(engine.Result) error) error { return use(page) }, spec, "", outputData, accepted...)
		if err != nil {
			return result, err
		}
		snapshot, err := snapshotDataset(data, len(rows))
		if err != nil {
			return result, err
		}
		input := conclusionDatasetInput{Rows: []body{}}
		if err = snapshot.appendRecords(&input); err != nil {
			return result, err
		}
		return analysisResult{SHA256: spec.SHA256, Records: input.Rows, Conclusions: []analysisFinding{}}, nil
	}
	err := s.piAgent.run(ctx, "execute-analysis", body{"source": spec.Source, "rows": rows}, &result, func() error {
		if spec.DataOnly && len(result.Conclusions) != 0 {
			return invalidPiOutput()
		}
		if result.SHA256 != spec.SHA256 || result.Records == nil || result.Conclusions == nil ||
			len(rows) == 0 && len(result.Records)+len(result.Conclusions) != 0 {
			return invalidPiOutput()
		}
		if err := validateAnalysisRecords(result.Records); err != nil {
			return err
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
	if spec.DataOnly {
		specification = maps.Clone(specification)
		specification["stage"] = "process-data"
		spec.Specification = specification
	}
	key := fingerprint([]any{analysisContract, scope, spec.PlanSHA256, specification})
	cache := &s.piAgent.analysisScripts
	if cached := cache.get(key); cached != nil {
		spec.Source, spec.SHA256 = cached.source, scriptDigest(cached.source)
		result, err := s.runAnalysis(ctx, spec, rows, &spec.Source)
		spec.SHA256 = scriptDigest(spec.Source)
		if err == nil {
			cache.save(key, spec.Source)
			result.SHA256 = spec.SHA256
		}
		if err == nil || ctx.Err() != nil {
			return spec, result, err
		}
		cache.discard(key, cached)
	}
	var candidate struct {
		Source string `json:"source"`
	}
	trialRows := rows
	if spec.DataOnly {
		trialRows = boundedTrialRows(rows)
	}
	err := s.piAgent.run(ctx, "generate-analysis", body{"specification": specification, "rows": trialRows}, &candidate, func() error {
		if spec.DataOnly {
			recipe, err := decodeRecipe(candidate.Source)
			if err != nil {
				return err
			}
			if id, ok := specification["datasetId"].(string); ok && recipe.Dataset != id {
				return invalidPiOutput()
			}
		}
		if strings.TrimSpace(candidate.Source) == "" || len(candidate.Source) > 32<<10 {
			return invalidPiOutput()
		}
		return nil
	})
	if err != nil {
		return spec, analysisResult{}, err
	}
	spec.Source, spec.SHA256 = candidate.Source, scriptDigest(candidate.Source)
	result, err := s.runAnalysis(ctx, spec, rows, &spec.Source)
	if err == nil {
		spec.SHA256 = scriptDigest(spec.Source)
		result.SHA256 = spec.SHA256
		cache.save(key, spec.Source)
	}
	return spec, result, err
}

// presentAnalysis uses the same findings as the service and escapes all text.
// Its sample count describes input rows even when a script filters or aggregates them.
func (sample *effectSample) presentAnalysis(result analysisResult) error {
	sample.analysisCount = new(len(sample.Rows))
	if sample.analysis != nil && sample.analysis.Plan.acrossRule() != "" {
		group, operands, err := sample.analysis.Plan.groupOperands(result.Records, len(sample.Rows))
		if err != nil {
			return err
		}
		sample.contribution = operands
		sample.presentGroups(group)
		return nil
	}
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
	if len(result.Conclusions) == 0 && (sample.analysis == nil || !sample.analysis.DataOnly) {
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
	return nil
}

// completeAnalysis evaluates the complete authorized dataset once, so global
// ranking, totals and ratios span database and HTTP pages. Never truncate a query.
func (s *Server) completeAnalysis(ctx context.Context, scan datasetScan, spec publishedRuleScript, name string, output serviceOutput) (body, int, error) {
	if spec.DataOnly && strings.HasPrefix(spec.Source, reducerPrefix) {
		return s.completeReducedAnalysis(ctx, scan, spec, name, output)
	}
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
