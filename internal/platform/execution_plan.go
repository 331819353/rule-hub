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
	Budget            *budgetPresentation       `json:"budgetPresentation,omitempty"`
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

func compileDatasetPlan(cfg engine.Config, datasetID string, columns []engine.Column, table engine.Table, profile *budgetProfile) (*datasetExecutionPlan, error) {
	plan := &datasetExecutionPlan{DatasetID: datasetID, Contract: rowPlanContract, Steps: []executionStep{}}
	selected, _ := cfg.ForDataset(datasetID)
	plan.Native = snapshotNativeRules(selected)
	scope := rulePreviewScope(cfg, datasetID)
	var presentation budgetPresentation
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
	type deferredClause struct{ text, path string }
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
		// Preserve the complete legacy budget sentence when it uses equals signs.
		if _, budget, err := resolveBudgetInstruction(instruction, profile); budget && err == nil {
			continue
		}
		path := fmt.Sprintf("/config/agentLogicRules/%d/instruction", e.index)
		if len(e.rule.TestCases) > 0 {
			return nil, invalidCalculation(path, "公式规则不接受逐行阈值样例")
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
			return nil, invalidCalculation(path, err.Error())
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
		switch budgetInstruction(instruction) {
		case "统计前剔除负收入的退货记录，再按渠道汇总", "剔除负收入后按渠道汇总":
			if profile == nil {
				// API and non-template database inputs bind their own income and
				// channel aliases in the authored script.
				plan.Gaps = append(plan.Gaps, capabilityGap{RuleID: rule.RuleID, Kind: gapKindBudget, Field: path + "/instruction",
					Instruction: rule.Instruction, Message: "由 Pi 根据本数据集的收入和渠道字段编写加工脚本"})
				continue
			}
			field, op, value, action = profile.actual, "lt", "0", "dropRow"
			plan.Contract = budgetPackageContract
		default:
			parts := thresholdInstruction.FindStringSubmatch(instruction)
			if parts == nil {
				if parts, rollup, total, cross, filter := parseGroupText(instruction); parts != nil {
					if !groupRuleApplies(cfg.RuleOptimization, rule.RuleID, scope) {
						continue
					}
					group, err := compileGroupInstruction(rule, parts, workColumns, path, cfg.RuleOptimization, scope)
					if err != nil {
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
						having = append(having, deferredClause{filter, path})
					}
					if plan.Group == nil {
						plan.Group = group
					} else {
						if plan.Group.Across == "" {
							plan.Group.Across = group.Across
						} else if group.Across != "" && slices.ContainsFunc(cfg.RuleDatasetIDs(), func(id string) bool {
							return acrossIncludes(cfg, plan.Group.Across, id) != acrossIncludes(cfg, group.Across, id)
						}) {
							return nil, invalidGroupRule(path, "同一结果中的跨数据集分组层级须选择相同的数据集")
						}
						plan.Group.mergeGroup(group)
					}
					continue
				}
				if havingClause.MatchString(ruleSpelling(instruction)) {
					having = append(having, deferredClause{ruleSpelling(instruction), path})
					continue
				}
				if request, ok := orderingText(rule, path, instruction); ok {
					orders = append(orders, request)
					continue
				}
				views, budget, err := resolveBudgetInstruction(instruction, profile)
				if err != nil {
					// Only a missing platform capability is recorded and skipped. A
					// business question (an unqualified attribution request, for
					// example) still needs an answer before the rule can ship.
					if err.Details["responsibility"] != "platform" {
						err.Field = path + "/instruction"
						err.Message = "规则「" + rule.Name + "」" + err.Message
						return nil, err
					}
					gap := gapFromProblem(err, gapKindBudget, rule, path+"/instruction", "")
					gap.Instruction, gap.RuleID = rule.Instruction, rule.RuleID
					plan.Gaps = append(plan.Gaps, gap)
					continue
				}
				if !budget {
					gap := capabilityGap{RuleID: rule.RuleID, Kind: gapKindInstruction, Field: path + "/instruction",
						Instruction: rule.Instruction, Message: "当前执行器尚不能将规则「" + rule.Name + "」完整编译为可验证的执行计划"}
					plan.Gaps = append(plan.Gaps, gap)
					continue
				}
				if len(rule.TestCases) != 0 {
					return nil, badConfig(path+"/testCases", "预算汇总按期间和渠道复算，逐行阈值样例不适用于此规则")
				}
				plan.Contract = budgetPackageContract
				presentation.Views = mergeBudgetViews(presentation.Views, views)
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
			return nil, badConfig(path+"/instruction", "规则「"+rule.Name+"」中的字段“"+field+"”须唯一对应当前数据集的可见数值列")
		}
		col := matches[0]
		if slices.ContainsFunc(plan.Calculations, func(c calculation) bool { return c.AfterFilter && c.Alias == col.Field }) {
			return nil, invalidGroupRule(path, "行级阈值须使用窗口计算前可用的字段")
		}
		step := executionStep{RuleID: rule.RuleID, planField: planField{col.FieldID, col.Field, col.Type}, Operator: op, Value: value, Action: action, Label: label}
		if len(value) > 80 || (col.Type == "integer" && strings.Contains(value, ".")) {
			return nil, badConfig(path+"/instruction", "阈值超出字段类型或精度范围")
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
			if profile == nil || !knownBudgetStyle(rule.Instruction) || len(rule.TestCases) != 0 {
				// A style rule this executor cannot verify is recorded and skipped:
				// it is applied at render time and never changes row values.
				path := fmt.Sprintf("/config/agentStyleRules/%d/instruction", index)
				plan.Gaps = append(plan.Gaps, capabilityGap{RuleID: rule.RuleID, Kind: gapKindStyle, Field: path,
					Instruction: rule.Instruction, Message: "当前执行器尚不能完整验证样式规则「" + rule.Name + "」在此数据集上的效果，发版后仅按样式设置展示"})
				continue
			}
			presentation.GapColors = true
			plan.Contract = budgetPackageContract
		}
	}
	if len(groupFormulas) > 0 && plan.Group == nil {
		return nil, invalidGroupRule("/config/agentLogicRules", "分组后公式需要一条分组或全表汇总规则")
	}
	for _, e := range groupFormulas {
		name, expr, _ := formulaDefinition(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(e.rule.Instruction), "。")))
		c, err := compileCalculation(name, expr, plan.groupColumns(workColumns), plan.GroupCalculations)
		if errors.Is(err, errScriptExpression) {
			plan.Gaps = append(plan.Gaps, capabilityGap{RuleID: e.rule.RuleID, Kind: gapKindInstruction, Field: "/config/agentLogicRules", Message: err.Error()})
			continue
		}
		if err != nil {
			return nil, invalidCalculation(fmt.Sprintf("/config/agentLogicRules/%d/instruction", e.index), err.Error())
		}
		plan.GroupCalculations = append(plan.GroupCalculations, c)
	}
	for _, clause := range having {
		if plan.Group == nil {
			return nil, invalidGroupRule(clause.path+"/instruction", "组筛选需要一条分组或全表汇总规则")
		}
		if err := plan.bindHaving(clause.text, plan.groupColumns(workColumns)); err != nil {
			return nil, invalidGroupRule(clause.path+"/instruction", err.Error())
		}
	}
	for _, req := range orders {
		req.bind(plan, workColumns)
	}
	if plan.Contract == budgetPackageContract && (len(plan.Calculations) > 0 || plan.Limit > 0) {
		return nil, invalidGroupRule("/config/agentLogicRules", "预算模板与通用计算或行数限制需要不同的输出，请选择一种口径")
	}
	if plan.Group != nil {
		if plan.Contract == budgetPackageContract {
			return nil, invalidGroupRule("/config/agentLogicRules", "同一数据集的通用分组和预算模板需要不同的汇总结果，请明确使用的口径")
		}
		plan.Contract = groupPlanContract
		for _, step := range plan.Steps {
			if step.Action == "label" {
				plan.Gaps = append(plan.Gaps, capabilityGap{RuleID: step.RuleID, Kind: gapKindLabel, Field: "/config/agentLogicRules",
					Message: "分组结果汇总多条来源记录，逐行标签不会出现在分组记录中"})
			}
		}
	} else if len(plan.Steps) == 0 && plan.Native == nil && len(plan.Sort) == 0 && plan.Limit == 0 && len(plan.Calculations) == 0 {
		if profile == nil {
			if len(plan.Gaps) == 0 {
				return nil, nil
			}
			// Enabled rules exist but none could take effect. The dataset still
			// answers: show its visible columns and let the recorded gaps explain
			// why no rule was applied, rather than failing the preview outright.
			plan.Fields = append(plan.Fields, allVisibleFields(columns)...)
			return plan, nil
		}
		// Preserve the original budget template only when no rule specifies another output.
		plan.Contract = budgetPackageContract
	}
	if plan.Contract == budgetPackageContract && plan.Native != nil {
		// A budget contract and per-row output cannot both be published. Record
		// the gap and fall back to the row plan so the release still proceeds.
		var reason, kind string
		switch {
		case len(plan.Native.Style) > 0:
			reason, kind = "渠道预算汇总无法输出逐行样式", gapKindStyle
		case slices.ContainsFunc(plan.Native.Logic, func(r engine.Rule) bool { return r.Action.Type != "dropRow" }):
			reason, kind = "渠道预算汇总只支持结构化剔除行规则", gapKindLabel
		case len(plan.Native.Derived) > 0:
			reason, kind = "渠道预算汇总无法输出逐行派生字段", gapKindDerived
		}
		if reason != "" {
			plan.Gaps = append(plan.Gaps, capabilityGap{Kind: kind, Field: "/config/agentLogicRules", Message: reason + "，已按逐行规则执行"})
			plan.Contract = rowPlanContract
			plan.Budget = nil
			presentation = budgetPresentation{}
		}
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
	var budgetFields []string
	if plan.Contract == budgetPackageContract {
		plan.Budget = &presentation
		budgetFields = packageFieldIDs(profile, columns)
	}
	for _, column := range columns {
		required := slices.ContainsFunc(plan.Steps, func(s executionStep) bool { return s.ID == column.FieldID })
		required = required || slices.ContainsFunc(plan.Sort, func(s sortStep) bool { return !s.Output && s.FieldID == column.FieldID }) || slices.ContainsFunc(plan.Calculations, func(c calculation) bool { return c.uses(column.Field) })
		if plan.Contract == budgetPackageContract {
			if required && column.Field != profile.actual {
				plan.Gaps = append(plan.Gaps, capabilityGap{Kind: gapKindBudget, Field: "/config/agentLogicRules",
					Message: "渠道预算汇总仅支持对收入字段的前置筛选，非收入字段的规则未生效"})
				required = false
			} else {
				required = slices.Contains(budgetFields, column.FieldID)
			}
		} else if slices.Contains(nativeFields, column.FieldID) || (plan.Group == nil && slices.Contains(table.SortKeyFieldIDs, column.FieldID)) ||
			(plan.Group != nil && plan.Group.usesField(column.FieldID)) {
			// Include visible identifiers so consumers can relate a verdict to a business row.
			required = true
		}
		if required {
			plan.Fields = append(plan.Fields, planField{column.FieldID, column.Field, column.Type})
		}
	}
	if plan.Contract == budgetPackageContract && slices.ContainsFunc(plan.Steps, func(s executionStep) bool { return s.Action != "dropRow" }) {
		plan.Gaps = append(plan.Gaps, capabilityGap{Kind: gapKindLabel, Field: "/config/agentLogicRules",
			Message: "当前执行器无法在渠道预算汇总中执行逐行标签，已按逐行规则执行"})
		plan.Contract = rowPlanContract
		plan.Budget = nil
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

func (plan *datasetExecutionPlan) filterBudgetRows(rows []engine.Row) ([]engine.Row, error) {
	if len(plan.Steps) == 0 {
		sortRows(rows, plan.Sort)
		return rows, nil
	}
	kept := make([]engine.Row, 0, len(rows))
	for _, row := range rows {
		drop := false
		for _, step := range plan.Steps {
			status, ok := step.evaluate(row.Data[step.Alias])
			if !ok || status == "unknown" {
				return nil, budgetSampleInvalid()
			}
			if status == "match" {
				drop = true
				break
			}
		}
		if !drop {
			kept = append(kept, row)
		}
	}
	sortRows(kept, plan.Sort)
	return kept, nil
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
	if plan.Contract == budgetPackageContract {
		if plan.Budget != nil {
			sample.budgetColors = &plan.Budget.GapColors
			sample.budgetViews = plan.Budget.Views
		}
		var err error
		sample.Rows, err = plan.filterBudgetRows(sample.Rows)
		return err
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
