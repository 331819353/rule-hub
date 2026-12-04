package platform

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

const rowPlanContract = "row-decisions-v1"
const plannedPackageContract = "dataset-plans-v1"

// The entire instruction must match. Unrecognized clauses must never disappear
// when converting a business rule to a publishable computation.
var thresholdInstruction = regexp.MustCompile(`^[当當]\s*(.+?)\s*(小[于於]等[于於]|大[于於]等[于於]|不等[于於]|小[于於]|大[于於]|等[于於])\s*(-?[0-9]+(?:\.[0-9]+)?)\s*[时時]\s*[,，]\s*(剔除[该該]行|[标標][记記][为為]\s*([\p{Han}A-Za-z0-9_-]{1,40}))$`)
var exactDecimal = regexp.MustCompile(`^-?[0-9]+(?:\.[0-9]+)?$`)

type planField struct {
	ID    string `json:"fieldId"`
	Alias string `json:"field"`
	Type  string `json:"type"`
}

type executionStep struct {
	RuleID string `json:"ruleId"`
	planField
	Operator  string                `json:"operator"`
	Value     string                `json:"value"`
	Action    string                `json:"action"`
	Label     string                `json:"label,omitempty"`
	TestCases []engine.RuleTestCase `json:"testCases"`
}

type nativePlan struct {
	Logic   []engine.Rule         `json:"logicRules,omitempty"`
	Style   []engine.Rule         `json:"styleRules,omitempty"`
	Derived []engine.DerivedField `json:"derivedFields,omitempty"`
}

func (p *nativePlan) referencedFields() []string {
	var ids []string
	if p != nil {
		for _, group := range [][]engine.Rule{p.Logic, p.Style} {
			for _, r := range group {
				ids = append(ids, r.ReferencedFields()...)
			}
		}
	}
	return ids
}

func (p *nativePlan) apply(cfg *engine.Config) {
	if p != nil {
		cfg.LogicRules, cfg.StyleRules, cfg.DerivedFields = p.Logic, p.Style, p.Derived
	}
}

func snapshotNativeRules(cfg engine.Config) *nativePlan {
	enabled := func(rules []engine.Rule) []engine.Rule {
		out := slices.DeleteFunc(slices.Clone(rules), func(rule engine.Rule) bool { return !rule.Enabled })
		slices.SortStableFunc(out, func(a, b engine.Rule) int { return cmp.Compare(a.Order, b.Order) })
		return out
	}
	p := &nativePlan{Logic: enabled(cfg.LogicRules), Style: enabled(cfg.StyleRules), Derived: cfg.DerivedFields}
	if len(p.Logic)+len(p.Style)+len(p.Derived) == 0 {
		return nil
	}
	return p
}

// PostgreSQL decodes a containing version with encoding/json. Keep JSON numbers
// intact until the engine validates their declared type and supported range.
func (p *nativePlan) UnmarshalJSON(raw []byte) error {
	type wire nativePlan
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	return decoder.Decode((*wire)(p))
}

type datasetExecutionPlan struct {
	DatasetID         string                    `json:"datasetId"`
	Contract          string                    `json:"contract"`
	Steps             []executionStep           `json:"steps"`
	Sort              []sortStep                `json:"sort,omitempty"`
	Limit             int                       `json:"limit,omitempty"`
	Calculations      []calculation             `json:"calculations,omitempty"`
	GroupCalculations []calculation             `json:"groupCalculations,omitempty"`
	Group             *groupPlan                `json:"group,omitempty"`
	resolvedBindings  []engine.RuleFieldBinding // Carried into the authoring contract after projection checks.
	Fields            []planField               `json:"fields"`
	Native            *nativePlan               `json:"structured,omitempty"`
	PhysicalInputs    []string                  `json:"physicalInputs,omitempty"`
	// Gaps lists capabilities this plan requested but could not evaluate. They
	// never block a release; they are recorded for maintainers instead.
	Gaps []capabilityGap `json:"capabilityGaps,omitempty"`
}

// sortStep orders the surviving rows of one dataset. Later entries break ties of
// earlier ones, so the declared rule order is the comparison order.
type sortStep struct {
	RuleID    string   `json:"ruleId"`
	FieldID   string   `json:"fieldId"`
	Alias     string   `json:"field"`
	Type      string   `json:"type"`
	Direction string   `json:"direction"`
	Custom    []string `json:"custom,omitempty"`
	Output    bool     `json:"output,omitempty"`
}

func compileDatasetPlan(cfg engine.Config, datasetID string, columns []engine.Column, table engine.Table) (*datasetExecutionPlan, error) {
	return compileDatasetPlanWith(cfg, datasetID, columns, table, false)
}

// compileLenientDatasetPlan compiles what the platform can execute natively and
// records every text rule it cannot compile as a gap, so the Pi-authored
// dataset script implements it instead of the rule blocking the dataset.
// Failing user acceptance examples and invalid structured configuration are
// still errors: they are contracts, not wording the compiler misread.
func compileLenientDatasetPlan(cfg engine.Config, datasetID string, columns []engine.Column, table engine.Table) (*datasetExecutionPlan, error) {
	return compileDatasetPlanWith(cfg, datasetID, columns, table, true)
}

// compileDatasetPlanWith is the shared compiler. In strict mode a text rule
// the compiler cannot bind is an error, which lets callers try business-term
// binding first; in lenient mode it becomes a gap for Pi.
func compileDatasetPlanWith(cfg engine.Config, datasetID string, columns []engine.Column, table engine.Table, lenient bool) (*datasetExecutionPlan, error) {
	plan := &datasetExecutionPlan{DatasetID: datasetID, Contract: rowPlanContract, Steps: []executionStep{}}
	// handOff records a rule-level compile failure as a Pi gap in lenient mode
	// and reports whether compilation may continue without that rule.
	handOff := func(rule engine.AgentRule, path string, err error) bool {
		if !lenient {
			return false
		}
		plan.Gaps = append(plan.Gaps, capabilityGap{RuleID: rule.RuleID, Kind: gapKindInstruction, Field: path, Instruction: rule.Instruction,
			Message: "规则「" + rule.Name + "」平台无法直接执行（" + asProblem(err).Message + "），由 Pi 根据本数据集的字段编写加工脚本"})
		return true
	}
	selected, _ := cfg.ForDataset(datasetID)
	plan.Native = snapshotNativeRules(selected)
	scope := rulePreviewScope(cfg, datasetID)
	type entry struct {
		index int
		rule  engine.AgentRule
	}
	var entries []entry
	for index, rule := range cfg.AgentLogicRules {
		if rule.Enabled && rule.AppliesToDataset(scope) {
			entries = append(entries, entry{index, rule})
		}
	}
	slices.SortStableFunc(entries, func(a, b entry) int { return b.rule.Weight - a.rule.Weight })
	workColumns := slices.Clone(columns)
	var orders []orderingRequest
	type deferredClause struct {
		text, path string
		rule       engine.AgentRule
	}
	var having []deferredClause
	var groupFormulas []entry
	formulas := map[int]bool{}
	// Bind named row expressions in priority order first. Sorting and grouping
	// can reference them independently of the position of their display rules.
	for _, e := range entries {
		instruction := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(e.rule.Instruction), "。"))
		name, expr, post := formulaDefinition(instruction)
		if name == "" {
			continue
		}
		path := fmt.Sprintf("/config/agentLogicRules/%d/instruction", e.index)
		if len(e.rule.TestCases) > 0 {
			err := invalidCalculation(path, "公式规则不接受逐行阈值样例")
			if !handOff(e.rule, path, err) {
				return nil, err
			}
			formulas[e.index] = true
			workColumns = append(workColumns, calculation{Alias: name}.column())
			continue
		}
		formulas[e.index] = true
		if post {
			groupFormulas = append(groupFormulas, e)
			continue
		}
		formula, err := compileCalculation(name, expr, workColumns, plan.Calculations)
		if errors.Is(err, errScriptExpression) {
			plan.Gaps = append(plan.Gaps, capabilityGap{RuleID: e.rule.RuleID, Kind: gapKindInstruction, Field: path, Message: err.Error()})
			workColumns = append(workColumns, calculation{Alias: name}.column())
			continue
		}
		if err != nil {
			failure := invalidCalculation(path, err.Error())
			if !handOff(e.rule, path, failure) {
				return nil, failure
			}
			workColumns = append(workColumns, calculation{Alias: name}.column())
			continue
		}
		plan.Calculations = append(plan.Calculations, formula)
		workColumns = append(workColumns, formula.column())
	}
	for _, entry := range entries {
		if formulas[entry.index] {
			continue
		}
		rule := entry.rule
		path := fmt.Sprintf("/config/agentLogicRules/%d", entry.index)
		instruction := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rule.Instruction), "。"))
		var field, op, value, action, label string
		{
			parts := thresholdInstruction.FindStringSubmatch(instruction)
			if parts == nil {
				if parts, rollup, total, cross, filter := parseGroupText(instruction); parts != nil {
					if !groupRuleApplies(cfg.RuleOptimization, rule.RuleID, scope) {
						continue
					}
					group, err := compileGroupInstruction(rule, parts, workColumns, path, cfg.RuleOptimization, scope)
					if err != nil {
						if handOff(rule, path+"/instruction", err) {
							continue
						}
						return nil, err
					}
					group.useBusinessLabels(cfg.RuleOptimization, rule.RuleID, scope)
					if rollup {
						group.addRollup(total)
					}
					if cross {
						group.Across = rule.RuleID
					}
					if filter != "" {
						having = append(having, deferredClause{filter, path, rule})
					}
					if plan.Group == nil {
						plan.Group = group
					} else {
						if plan.Group.Across == "" {
							plan.Group.Across = group.Across
						} else if group.Across != "" && slices.ContainsFunc(cfg.RuleDatasetIDs(), func(id string) bool {
							return acrossIncludes(cfg, plan.Group.Across, id) != acrossIncludes(cfg, group.Across, id)
						}) {
							failure := invalidGroupRule(path, "同一结果中的跨数据集分组层级须选择相同的数据集")
							if handOff(rule, path+"/instruction", failure) {
								continue
							}
							return nil, failure
						}
						plan.Group.mergeGroup(group)
					}
					continue
				}
				if havingClause.MatchString(ruleSpelling(instruction)) {
					having = append(having, deferredClause{ruleSpelling(instruction), path, rule})
					continue
				}
				if request, ok := orderingText(rule, path, instruction); ok {
					orders = append(orders, request)
					continue
				}
				// Any other wording is implemented by the Pi-authored dataset script.
				plan.Gaps = append(plan.Gaps, capabilityGap{RuleID: rule.RuleID, Kind: gapKindInstruction, Field: path + "/instruction",
					Instruction: rule.Instruction, Message: "规则「" + rule.Name + "」由 Pi 根据本数据集的字段编写加工脚本"})
				continue
			}
			field = strings.TrimSpace(parts[1])
			op = map[string]string{"小于": "lt", "小于等于": "lte", "大于": "gt", "大于等于": "gte", "等于": "eq", "不等于": "neq"}[ruleSpelling(parts[2])]
			value, action, label = parts[3], "dropRow", parts[5]
			if label != "" {
				action = "label"
			}
		}
		var matches []engine.Column
		for _, col := range workColumns {
			if col.FieldID == field || ruleSpelling(col.Field) == ruleSpelling(field) || ruleSpelling(col.Label) == ruleSpelling(field) {
				matches = append(matches, col)
			}
		}
		if len(matches) != 1 || (matches[0].Type != "integer" && matches[0].Type != "decimal") {
			// Typical for interface fields that carry numbers as text, or for a
			// business term that names no single column: Pi can still resolve it.
			failure := badConfig(path+"/instruction", "规则「"+rule.Name+"」中的字段“"+field+"”须唯一对应当前数据集的可见数值列")
			if handOff(rule, path+"/instruction", failure) {
				continue
			}
			return nil, failure
		}
		col := matches[0]
		if slices.ContainsFunc(plan.Calculations, func(c calculation) bool { return c.AfterFilter && c.Alias == col.Field }) {
			failure := invalidGroupRule(path, "行级阈值须使用窗口计算前可用的字段")
			if handOff(rule, path+"/instruction", failure) {
				continue
			}
			return nil, failure
		}
		step := executionStep{RuleID: rule.RuleID, planField: planField{col.FieldID, col.Field, col.Type}, Operator: op, Value: value, Action: action, Label: label}
		if len(value) > 80 || (col.Type == "integer" && strings.Contains(value, ".")) {
			failure := badConfig(path+"/instruction", "阈值超出字段类型或精度范围")
			if handOff(rule, path+"/instruction", failure) {
				continue
			}
			return nil, failure
		}
		if len(rule.TestCases) > 64 {
			return nil, badConfig(path+"/testCases", "每条规则最多允许 64 个业务样例")
		}
		step.TestCases = append(step.boundaryCases(), rule.TestCases...)
		for i, test := range step.TestCases {
			// Store numeric literals as decimal text so PostgreSQL JSONB cannot
			// normalize their wire spelling and change the released digest.
			raw := strings.TrimSpace(string(test.Input))
			if exactDecimal.MatchString(raw) {
				step.TestCases[i].Input, _ = json.Marshal(raw)
			}
			status, ok := step.evaluateCase(step.TestCases[i].Input)
			if !ok || status != test.Expected {
				return nil, badConfig(path+"/testCases", fmt.Sprintf("规则「%s」的样例 %d 未通过：期望 %s，实际 %s", rule.Name, i+1, test.Expected, status))
			}
		}
		plan.Steps = append(plan.Steps, step)
	}
	for index, rule := range cfg.AgentStyleRules {
		if rule.Enabled && rule.AppliesToDataset(scope) {
			// Style rules are applied by the conclusion writer and never change
			// row values; record them so the dataset script is still authored.
			path := fmt.Sprintf("/config/agentStyleRules/%d/instruction", index)
			plan.Gaps = append(plan.Gaps, capabilityGap{RuleID: rule.RuleID, Kind: gapKindStyle, Field: path,
				Instruction: rule.Instruction, Message: "样式规则「" + rule.Name + "」由结论阶段按样式要求展示"})
		}
	}
	if len(groupFormulas) > 0 && plan.Group == nil {
		failure := invalidGroupRule("/config/agentLogicRules", "分组后公式需要一条分组或全表汇总规则")
		if !lenient {
			return nil, failure
		}
		for _, e := range groupFormulas {
			handOff(e.rule, fmt.Sprintf("/config/agentLogicRules/%d/instruction", e.index), failure)
		}
		groupFormulas = nil
	}
	for _, e := range groupFormulas {
		name, expr, _ := formulaDefinition(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(e.rule.Instruction), "。")))
		c, err := compileCalculation(name, expr, plan.groupColumns(workColumns), plan.GroupCalculations)
		if errors.Is(err, errScriptExpression) {
			plan.Gaps = append(plan.Gaps, capabilityGap{RuleID: e.rule.RuleID, Kind: gapKindInstruction, Field: "/config/agentLogicRules", Message: err.Error()})
			continue
		}
		if err != nil {
			path := fmt.Sprintf("/config/agentLogicRules/%d/instruction", e.index)
			failure := invalidCalculation(path, err.Error())
			if handOff(e.rule, path, failure) {
				continue
			}
			return nil, failure
		}
		plan.GroupCalculations = append(plan.GroupCalculations, c)
	}
	for _, clause := range having {
		if plan.Group == nil {
			failure := invalidGroupRule(clause.path+"/instruction", "组筛选需要一条分组或全表汇总规则")
			if handOff(clause.rule, clause.path+"/instruction", failure) {
				continue
			}
			return nil, failure
		}
		if err := plan.bindHaving(clause.text, plan.groupColumns(workColumns)); err != nil {
			failure := invalidGroupRule(clause.path+"/instruction", err.Error())
			if handOff(clause.rule, clause.path+"/instruction", failure) {
				continue
			}
			return nil, failure
		}
	}
	for _, req := range orders {
		req.bind(plan, workColumns)
	}
	if plan.Group != nil {
		plan.Contract = groupPlanContract
		for _, step := range plan.Steps {
			if step.Action == "label" {
				plan.Gaps = append(plan.Gaps, capabilityGap{RuleID: step.RuleID, Kind: gapKindLabel, Field: "/config/agentLogicRules",
					Message: "分组结果汇总多条来源记录，逐行标签不会出现在分组记录中"})
			}
		}
	} else if len(plan.Steps) == 0 && plan.Native == nil && len(plan.Sort) == 0 && plan.Limit == 0 && len(plan.Calculations) == 0 {
		if len(plan.Gaps) == 0 {
			return nil, nil
		}
		// Enabled rules exist but none could take effect. The dataset still
		// answers: show its visible columns and let the recorded gaps explain
		// why no rule was applied, rather than failing the preview outright.
		plan.Fields = append(plan.Fields, allVisibleFields(columns)...)
		return plan, nil
	}
	nativeFields := plan.Native.referencedFields()
	if plan.Native != nil {
		for _, f := range plan.Native.Derived {
			nativeFields = append(nativeFields, f.FieldID)
		}
	}
	if plan.Native != nil {
		for _, rule := range plan.Native.Style {
			if rule.Action.Type == "setCellStyle" && !slices.ContainsFunc(columns, func(c engine.Column) bool { return c.FieldID == rule.Action.FieldID }) {
				return nil, badConfig("/config/styleRules", "单元格样式规则的目标须是可见列")
			}
		}
	}
	for _, column := range columns {
		required := slices.ContainsFunc(plan.Steps, func(s executionStep) bool { return s.ID == column.FieldID })
		required = required || slices.ContainsFunc(plan.Sort, func(s sortStep) bool { return !s.Output && s.FieldID == column.FieldID }) || slices.ContainsFunc(plan.Calculations, func(c calculation) bool { return c.uses(column.Field) })
		if slices.Contains(nativeFields, column.FieldID) || (plan.Group == nil && slices.Contains(table.SortKeyFieldIDs, column.FieldID)) ||
			(plan.Group != nil && plan.Group.usesField(column.FieldID)) {
			// Include visible identifiers so consumers can relate a verdict to a business row.
			required = true
		}
		if required {
			plan.Fields = append(plan.Fields, planField{column.FieldID, column.Field, column.Type})
		}
	}
	if len(plan.Fields) == 0 {
		// Nothing was projected yet rules are configured: fall back to the
		// dataset's visible columns so the preview and conclusions still render
		// while the gaps explain which rules did not take effect.
		plan.Fields = append(plan.Fields, allVisibleFields(columns)...)
		if len(plan.Fields) == 0 {
			return nil, badConfig("/config/columns", "请为规则判定配置至少一个可见的依据字段或结果字段")
		}
	}
	used := append(nativeFields, plan.fieldIDs()...)
	// Only physical dependencies can appear in a table grant. Derived outputs
	// are disclosed through the engine's transitive readable-field projection.
	for _, f := range table.Fields {
		if slices.Contains(used, f.ID) {
			plan.PhysicalInputs = append(plan.PhysicalInputs, f.ID)
		}
	}
	slices.Sort(plan.PhysicalInputs)
	return plan, nil
}

func (script publishedRuleScript) physicalInputs() []string {
	if script.Plan != nil && script.Plan.Native != nil {
		return script.Plan.PhysicalInputs
	}
	return script.FieldIDs
}

func (step executionStep) boundaryCases() []engine.RuleTestCase {
	scale := 0
	if _, frac, found := strings.Cut(step.Value, "."); found {
		scale = len(frac)
	}
	value, _ := new(big.Rat).SetString(step.Value)
	delta := big.NewRat(1, 1)
	if scale > 0 {
		delta.SetFrac(big.NewInt(1), new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(scale)), nil))
	}
	expect := map[string][3]bool{"lt": {true, false, false}, "lte": {true, true, false}, "gt": {false, false, true}, "gte": {false, true, true}, "eq": {false, true, false}, "neq": {true, false, true}}[step.Operator]
	result := []engine.RuleTestCase{}
	for i, input := range []*big.Rat{new(big.Rat).Sub(value, delta), value, new(big.Rat).Add(value, delta)} {
		raw, _ := json.Marshal(input.FloatString(scale))
		expected := "no_match"
		if expect[i] {
			expected = "match"
		}
		result = append(result, engine.RuleTestCase{Input: raw, Expected: expected})
	}
	return append(result, engine.RuleTestCase{Input: json.RawMessage("null"), Expected: "unknown"})
}

func (step executionStep) evaluateCase(input json.RawMessage) (string, bool) {
	var value any
	decoder := json.NewDecoder(strings.NewReader(string(input)))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return "invalid", false
	}
	return step.evaluate(value)
}

func (step executionStep) evaluate(value any) (string, bool) {
	if value == nil {
		return "unknown", true
	}
	var text string
	switch v := value.(type) {
	case string:
		text = v
	case json.Number:
		text = v.String()
	case int64:
		text = strconv.FormatInt(v, 10)
	default:
		return "invalid", false
	}
	if step.Type == "integer" && strings.Contains(text, ".") {
		return "invalid", false
	}
	match, valid := engine.MatchDecimal(step.Operator, text, step.Value)
	if !valid {
		return "invalid", false
	}
	if match {
		return "match", true
	}
	return "no_match", true
}

func (plan *datasetExecutionPlan) fieldIDs() []string {
	ids := make([]string, 0, len(plan.Fields))
	for _, field := range plan.Fields {
		ids = append(ids, field.ID)
	}
	slices.Sort(ids)
	return ids
}

func (plan *datasetExecutionPlan) checkFields(columns []engine.Column) bool {
	return !slices.ContainsFunc(plan.Fields, func(f planField) bool {
		return !slices.ContainsFunc(columns, func(c engine.Column) bool { return c.FieldID == f.ID && c.Field == f.Alias && c.Type == f.Type })
	})
}

func (s *Server) previewExecutionPlan(rq *request, o *object) (any, int, error) {
	var input struct {
		Config json.RawMessage `json:"config"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	raw := o.Config
	if len(input.Config) > 0 {
		prepared, err := s.prepareRuleConfiguration(rq, o.Code, input.Config)
		if err != nil {
			return nil, 0, err
		}
		raw = prepared
	}
	if !s.editableConfig(rq, ruleConfigurations, o.Config) || !s.editableConfig(rq, ruleConfigurations, raw) {
		return nil, 0, denied()
	}
	// Compile the published unit snapshot that the same saved rule would use on release.
	raw, err := ruleReleaseConfig(rq.tenant, raw)
	if err != nil {
		return nil, 0, err
	}
	if err := s.configShape(ruleConfigurations, raw); err != nil {
		return nil, 0, err
	}
	if err := s.validate(rq, ruleConfigurations, raw); err != nil {
		return nil, 0, err
	}
	checked, err := s.preflightRuleDatasets(rq, raw)
	if err != nil {
		return nil, 0, err
	}
	return checked.view(), 200, nil
}

type decisionBatch struct {
	records, conclusions             []body
	sourceRows, keptRows, resultRows int
}

func (plan *datasetExecutionPlan) evaluateRows(result engine.Result, output serviceOutput) (decisionBatch, error) {
	kept, err := plan.decideRows(result)
	if err != nil {
		return decisionBatch{}, err
	}
	return plan.finishRows(kept, max(result.Examined, len(result.Rows)), output), nil
}

type keptRow struct {
	evidence body
	verdicts []body
	style    engine.RowStyle
}

// decideRows projects authorized inputs and evaluates row formulas and filters
// once. Discarded rows never contribute to window or aggregate calculations.
func (plan *datasetExecutionPlan) decideRows(result engine.Result) ([]keptRow, error) {
	kept := make([]keptRow, 0, len(result.Rows))
	for _, row := range result.Rows {
		evidence := body{}
		for _, field := range plan.Fields {
			evidence[field.Alias] = row.Data[field.Alias]
		}
		for _, c := range plan.Calculations {
			if !c.AfterFilter {
				storeNumber(evidence, c.Alias, c.value(evidence))
			}
		}
		verdicts := []body{}
		if plan.Native != nil {
			for _, group := range [][]engine.Rule{plan.Native.Logic, plan.Native.Style} {
				for _, rule := range group {
					status := "no_match"
					if slices.ContainsFunc(row.Hits, func(hit engine.Hit) bool { return hit.RuleID == rule.RuleID }) {
						status = "match"
					}
					verdict := body{"ruleId": rule.RuleID, "status": status, "action": rule.Action.Type}
					if status == "match" && (rule.Action.Type == "classify" || rule.Action.Type == "setField" || rule.Action.Type == "appendTag") {
						verdict["value"] = rule.Action.Value
					}
					verdicts = append(verdicts, verdict)
				}
			}
		}
		drop := false
		for _, step := range plan.Steps {
			value := evidence[step.Alias]
			status, ok := step.evaluate(value)
			if !ok {
				return nil, issue(409, "CONFIGURATION_UNAVAILABLE", "业务值与执行计划的字段类型不一致", "")
			}
			if step.Action == "dropRow" && status == "match" {
				drop = true
				break
			}
			verdict := body{"ruleId": step.RuleID, "status": status, "field": step.Alias, "value": value,
				"operator": step.Operator, "threshold": step.Value}
			if status == "match" && step.Action == "label" {
				verdict["label"] = step.Label
			}
			if status == "unknown" {
				verdict["reason"] = "missing_value"
			}
			verdicts = append(verdicts, verdict)
		}
		if drop {
			continue
		}
		kept = append(kept, keptRow{evidence: evidence, verdicts: verdicts, style: row.Style})
	}
	return kept, nil
}

// finishRows applies partition calculations and global presentation rules to
// a complete working set. Both output projections share the same row order.
func (plan *datasetExecutionPlan) finishRows(kept []keptRow, examined int, output serviceOutput) decisionBatch {
	count := len(kept)
	if plan.hasWindow() {
		values := make([]body, len(kept))
		for i, row := range kept {
			values[i] = row.evidence
		}
		for _, c := range plan.Calculations {
			if c.AfterFilter {
				c.apply(values)
			}
		}
	}
	if plan.Group == nil {
		if len(plan.Sort) > 0 {
			slices.SortStableFunc(kept, func(a, b keptRow) int { return compareOrder(a.evidence, b.evidence, plan.Sort) })
		}
		if plan.Limit > 0 && len(kept) > plan.Limit {
			kept = kept[:plan.Limit]
		}
	}
	records, conclusions := []body{}, []body{}
	for _, row := range kept {
		if output != outputConclusions {
			record := body{"data": row.evidence, "decisions": row.verdicts}
			if plan.Native != nil {
				record["style"] = row.style
			}
			records = append(records, record)
		}
		if output != outputData {
			conclusion := body{"evidence": row.evidence, "decisions": row.verdicts}
			if row.style.Row != nil || len(row.style.Cells) > 0 {
				conclusion["style"] = row.style
			}
			conclusions = append(conclusions, conclusion)
		}
	}
	return decisionBatch{records, conclusions, examined, count, len(kept)}
}

func (plan *datasetExecutionPlan) rowDataset(name, hash string, sourceRows, keptRows int) body {
	status := "plan_verified"
	if sourceRows == 0 {
		status = "no_data"
	}
	return body{"datasetId": plan.DatasetID, "contract": plan.Contract, "name": name, "grain": "row", "planSha256": hash,
		"verification": status, "sourceRowCount": sourceRows, "droppedRowCount": sourceRows - keptRows, "resultRowCount": keptRows}
}

func (plan *datasetExecutionPlan) rowOutput(result engine.Result, name, hash string, output serviceOutput) (body, error) {
	batch, err := plan.evaluateRows(result, output)
	if err != nil {
		return nil, err
	}
	dataset := plan.rowDataset(name, hash, batch.sourceRows, batch.keptRows)
	dataset["resultRowCount"] = batch.resultRows
	if output != outputConclusions {
		dataset["records"] = batch.records
	}
	if output != outputData {
		dataset["conclusions"] = batch.conclusions
	}
	return dataset, nil
}

// Names need only be unique within the selected dataset. Keep the plan's
// evaluation order when numbering two rules with the same business name.
func (plan *datasetExecutionPlan) previewRuleNames(text []engine.AgentRule) map[string]string {
	names := map[string]string{}
	frequency := map[string]int{}
	var order []string
	add := func(id, name string) {
		if name == "" {
			name = "规则"
		}
		names[id] = name
		frequency[name]++
		order = append(order, id)
	}
	if plan.Native != nil {
		for _, group := range [][]engine.Rule{plan.Native.Logic, plan.Native.Style} {
			for _, rule := range group {
				add(rule.RuleID, rule.Name)
			}
		}
	}
	textNames := map[string]string{}
	for _, rule := range text {
		textNames[rule.RuleID] = rule.Name
	}
	for _, step := range plan.Steps {
		add(step.RuleID, textNames[step.RuleID])
	}
	occurrence := map[string]int{}
	for _, id := range order {
		name := names[id]
		if frequency[name] > 1 {
			occurrence[name]++
			names[id] = fmt.Sprintf("%s（%d）", name, occurrence[name])
		}
	}
	return names
}

// Preview and service execution use the same evaluator. The presentation is
// built only from values already projected for the previewing account.
func (sample *effectSample) applyPlan(plan *datasetExecutionPlan) error {
	if plan == nil {
		return nil
	}
	if !plan.checkFields(sample.Columns) || !packageFieldsUsable(sample.access.Usable, plan.PhysicalInputs) || !packageFieldsUsable(sample.access.Readable, plan.PhysicalInputs) {
		return denied()
	}
	if plan.Contract == groupPlanContract {
		return sample.applyGroupPlan(plan)
	}
	// Administrative preview presents both projections from the same evaluation.
	const previewOutputs serviceOutput = "preview"
	batch, err := plan.evaluateRows(sample.Result, previewOutputs)
	if err != nil {
		return err
	}
	rows := make([]engine.Row, 0, batch.keptRows)
	columns := []engine.Column{}
	for _, col := range sample.Columns {
		if slices.ContainsFunc(plan.Fields, func(f planField) bool { return col.FieldID == f.ID }) {
			columns = append(columns, col)
		}
	}
	for _, c := range plan.Calculations {
		columns = append(columns, c.column())
	}
	decisionField := "decision"
	for slices.ContainsFunc(columns, func(c engine.Column) bool { return c.Field == decisionField }) {
		decisionField += "_"
	}
	hasDecisions := len(plan.Steps) > 0 || (plan.Native != nil && len(plan.Native.Logic)+len(plan.Native.Style) > 0)
	if hasDecisions {
		columns = append(columns, engine.Column{Field: decisionField, Label: "规则判定", Type: "string"})
	}
	names := plan.previewRuleNames(sample.textRules)
	type verdictCount struct {
		id, label string
	}
	counts := map[verdictCount]int{}
	for _, record := range batch.records {
		data := maps.Clone(record["data"].(body))
		var labels []string
		for _, verdict := range record["decisions"].([]body) {
			status := verdict["status"].(string)
			label := map[string]string{"unknown": "无法判定", "no_match": "未命中", "match": "命中"}[status]
			if value, ok := verdict["label"].(string); ok {
				label = value
				if value == "未命中" || value == "无法判定" {
					label = "命中（" + value + "）"
				}
			}
			id := verdict["ruleId"].(string)
			name := names[id]
			verdict["ruleName"] = name
			entry := name + " · " + label
			labels = append(labels, entry)
			counts[verdictCount{id, label}]++
		}
		if hasDecisions {
			data[decisionField] = strings.Join(labels, "、")
		}
		style, _ := record["style"].(engine.RowStyle)
		rows = append(rows, engine.Row{Data: map[string]any(data), Style: style})
	}
	keys := make([]verdictCount, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b verdictCount) int {
		return cmp.Or(cmp.Compare(names[a.id], names[b.id]), cmp.Compare(a.id, b.id), cmp.Compare(a.label, b.label))
	})
	var lines strings.Builder
	dropped := batch.sourceRows - batch.keptRows
	fmt.Fprintf(&lines, `<span class="line">本次样本 %d 条，保留 %d 条，剔除 %d 条。</span>`, batch.sourceRows, batch.keptRows, dropped)
	if batch.keptRows > batch.resultRows {
		fmt.Fprintf(&lines, `<span class="line">按规则返回前 %d 条。</span>`, batch.resultRows)
	}
	for _, key := range keys {
		fmt.Fprintf(&lines, `<span class="line">保留行中，%s · %s：%d 条</span>`, html.EscapeString(names[key.id]), html.EscapeString(key.label), counts[key])
	}
	sample.plannedPreview = &ruleAgentPreview{Title: sample.name, HTML: lines.String(), SampleRows: []int{}, Notes: []string{}}
	sample.rowResult = &rowPreviewResult{SourceRowCount: batch.sourceRows, ResultRowCount: batch.resultRows, DroppedRowCount: dropped, Conclusions: batch.conclusions}
	sample.Rows, sample.Columns = rows, columns
	return nil
}
