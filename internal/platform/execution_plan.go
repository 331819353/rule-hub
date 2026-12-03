package platform

import (
	"bytes"
	"cmp"
	"encoding/json"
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
var thresholdInstruction = regexp.MustCompile(`^当\s*(.+?)\s*(小于等于|大于等于|不等于|小于|大于|等于)\s*(-?[0-9]+(?:\.[0-9]+)?)\s*时\s*[,，]\s*(剔除该行|标记为\s*([\p{Han}A-Za-z0-9_-]{1,40}))$`)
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
	DatasetID      string              `json:"datasetId"`
	Contract       string              `json:"contract"`
	Steps          []executionStep     `json:"steps"`
	Sort           []sortStep          `json:"sort,omitempty"`
	Group          *groupPlan          `json:"group,omitempty"`
	Fields         []planField         `json:"fields"`
	Native         *nativePlan         `json:"structured,omitempty"`
	PhysicalInputs []string            `json:"physicalInputs,omitempty"`
	Budget         *budgetPresentation `json:"budgetPresentation,omitempty"`
	// Gaps lists capabilities this plan requested but could not evaluate. They
	// never block a release; they are recorded for maintainers instead.
	Gaps []capabilityGap `json:"capabilityGaps,omitempty"`
}

// sortStep orders the surviving rows of one dataset. Later entries break ties of
// earlier ones, so the declared rule order is the comparison order.
type sortStep struct {
	RuleID    string `json:"ruleId"`
	FieldID   string `json:"fieldId"`
	Alias     string `json:"field"`
	Type      string `json:"type"`
	Direction string `json:"direction"`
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
	for _, entry := range entries {
		rule := entry.rule
		path := fmt.Sprintf("/config/agentLogicRules/%d", entry.index)
		instruction := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rule.Instruction), "。"))
		var field, op, value, action, label string
		switch budgetInstruction(instruction) {
		case "统计前剔除负收入的退货记录，再按渠道汇总", "剔除负收入后按渠道汇总":
			if profile == nil {
				return nil, badConfig(path+"/instruction", "规则「"+rule.Name+"」需要包含收入和渠道的预算模板")
			}
			field, op, value, action = profile.actual, "lt", "0", "dropRow"
			plan.Contract = budgetPackageContract
		default:
			parts := thresholdInstruction.FindStringSubmatch(instruction)
			if parts == nil {
				if parts := groupInstruction.FindStringSubmatch(groupSpelling.Replace(instruction)); parts != nil {
					if !groupRuleApplies(cfg.RuleOptimization, rule.RuleID, scope) {
						continue
					}
					group, err := compileGroupInstruction(rule, parts, columns, path, cfg.RuleOptimization, scope)
					if err != nil {
						return nil, err
					}
					if plan.Group == nil {
						plan.Group = group
					} else if slices.Equal(plan.Group.Keys, group.Keys) {
						for _, metric := range group.Metrics {
							if !slices.Contains(plan.Group.Metrics, metric) {
								plan.Group.Metrics = append(plan.Group.Metrics, metric)
							}
						}
					} else {
						return nil, invalidGroupRule(path+"/instruction", "同一数据集的分组规则指定了不同的分组字段，请明确结果的分组维度")
					}
					continue
				}
				// An explicit ordering request is checked before the budget template
				// so a field name containing 「预算」 is not mistaken for one.
				if sortField, direction, isSort, _ := sortTarget(instruction); isSort {
					// A rule this dataset cannot act on never halts the others: it is
					// recorded as a gap so the answer still carries data and the
					// preview says which rule did not take effect.
					step, note, err := compileSortStep(rule, sortField, direction, columns, path)
					if err != nil {
						plan.Gaps = append(plan.Gaps, capabilityGap{RuleID: rule.RuleID, Kind: gapKindSort,
							Field: path + "/instruction", Instruction: rule.Instruction, Message: problemMessage(err)})
						continue
					}
					if note != "" {
						plan.Gaps = append(plan.Gaps, capabilityGap{RuleID: rule.RuleID, Kind: gapKindField,
							Field: path + "/instruction", Instruction: rule.Instruction, Message: note})
					}
					if step.Alias != "" {
						plan.Sort = append(plan.Sort, step)
					}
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
					_, _, _, sortLike := sortTarget(instruction)
					gap := capabilityGap{RuleID: rule.RuleID, Kind: gapKindInstruction, Field: path + "/instruction",
						Instruction: rule.Instruction, Message: "当前执行器尚不能将规则「" + rule.Name + "」完整编译为可验证的执行计划"}
					if sortLike {
						gap.Kind = gapKindSort
						gap.Message = "当前执行器只支持单字段升序或降序排序，规则「" + rule.Name + "」的排序要求未生效"
					}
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
			op = map[string]string{"小于": "lt", "小于等于": "lte", "大于": "gt", "大于等于": "gte", "等于": "eq", "不等于": "neq"}[parts[2]]
			value, action, label = parts[3], "dropRow", parts[5]
			if label != "" {
				action = "label"
			}
		}
		var matches []engine.Column
		for _, col := range columns {
			if col.FieldID == field || col.Field == field || col.Label == field {
				matches = append(matches, col)
			}
		}
		if len(matches) != 1 || (matches[0].Type != "integer" && matches[0].Type != "decimal") {
			return nil, badConfig(path+"/instruction", "规则「"+rule.Name+"」中的字段“"+field+"”须唯一对应当前数据集的可见数值列")
		}
		col := matches[0]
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
	if plan.Group != nil {
		if plan.Contract == budgetPackageContract {
			return nil, invalidGroupRule("/config/agentLogicRules", "同一数据集的通用分组和预算模板需要不同的汇总结果，请明确使用的口径")
		}
		plan.Contract = groupPlanContract
		// Only output keys or uniquely aggregated measures can order groups.
		groupColumns := plan.Group.columns(columns)
		plan.Sort = slices.DeleteFunc(plan.Sort, func(step sortStep) bool {
			_, ok := plan.Group.groupSortField(step, groupColumns)
			if !ok {
				plan.Gaps = append(plan.Gaps, capabilityGap{RuleID: step.RuleID, Kind: gapKindSort,
					Field: "/config/agentLogicRules", Message: "分组后的排序字段须为分组键或具有唯一聚合值的指标，字段“" + step.Alias + "”未用于排序"})
			}
			return !ok
		})
		for _, step := range plan.Steps {
			if step.Action == "label" {
				plan.Gaps = append(plan.Gaps, capabilityGap{RuleID: step.RuleID, Kind: gapKindLabel, Field: "/config/agentLogicRules",
					Message: "分组结果汇总多条来源记录，逐行标签不会出现在分组记录中"})
			}
		}
	} else if len(plan.Steps) == 0 && plan.Native == nil && len(plan.Sort) == 0 {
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
		required = required || slices.ContainsFunc(plan.Sort, func(s sortStep) bool { return s.FieldID == column.FieldID })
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
	if len(input.Config) == 0 {
		input.Config = o.Config
	}
	raw, err := s.prepareRuleConfiguration(rq, o.Code, input.Config)
	if err != nil {
		return nil, 0, err
	}
	if err := s.configShape(ruleConfigurations, raw); err != nil {
		return nil, 0, err
	}
	if !s.editableConfig(rq, ruleConfigurations, o.Config) || !s.editableConfig(rq, ruleConfigurations, raw) {
		return nil, 0, denied()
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
	records, conclusions []body
	sourceRows, keptRows int
}

func (plan *datasetExecutionPlan) evaluateRows(result engine.Result, output serviceOutput) (decisionBatch, error) {
	type keptRow struct {
		sortKey  map[string]any
		evidence body
		verdicts []body
		style    engine.RowStyle
	}
	kept := []keptRow{}
	dropped := 0
	for _, row := range result.Rows {
		evidence := body{}
		for _, field := range plan.Fields {
			evidence[field.Alias] = row.Data[field.Alias]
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
			value := row.Data[step.Alias]
			status, ok := step.evaluate(value)
			if !ok {
				return decisionBatch{}, issue(409, "CONFIGURATION_UNAVAILABLE", "业务值与执行计划的字段类型不一致", "")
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
			dropped++
			continue
		}
		kept = append(kept, keptRow{sortKey: row.Data, evidence: evidence, verdicts: verdicts, style: row.Style})
	}
	// A sort rule changes presentation order only; values and verdicts are
	// already final, so both projections are reordered from the same keys.
	if len(plan.Sort) > 0 {
		slices.SortStableFunc(kept, func(a, b keptRow) int {
			for _, step := range plan.Sort {
				order := compareSortValues(step.Type, a.sortKey[step.Alias], b.sortKey[step.Alias])
				if order == 0 {
					continue
				}
				if step.Direction == "desc" {
					return -order
				}
				return order
			}
			return 0
		})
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
	return decisionBatch{records, conclusions, max(result.Examined, len(result.Rows)), len(result.Rows) - dropped}, nil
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
	decisionField := "decision"
	for slices.ContainsFunc(plan.Fields, func(f planField) bool { return f.Alias == decisionField }) {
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
	for _, key := range keys {
		fmt.Fprintf(&lines, `<span class="line">保留行中，%s · %s：%d 条</span>`, html.EscapeString(names[key.id]), html.EscapeString(key.label), counts[key])
	}
	sample.plannedPreview = &ruleAgentPreview{Title: sample.name, HTML: lines.String(), SampleRows: []int{}, Notes: []string{}}
	sample.rowResult = &rowPreviewResult{SourceRowCount: batch.sourceRows, ResultRowCount: batch.keptRows, DroppedRowCount: dropped, Conclusions: batch.conclusions}
	sample.Rows, sample.Columns = rows, columns
	return nil
}
