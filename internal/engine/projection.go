package engine

import (
	"cmp"
	"slices"
)

type accessProjection struct {
	fields       map[string]Field
	dependencies map[string]map[string]bool
	columns      []Column
	visible      map[string]bool
	readable     []string
}

func allowed(ids []string, id string) bool {
	return ids == nil || slices.Contains(ids, id)
}

func conditionFields(condition Condition) []string {
	return activeConditionFields(condition, nil)
}

// A nil parameter map includes all declared operands for permission checks.
func activeConditionFields(condition Condition, params map[string]any) []string {
	if condition.FieldID != "" {
		if _, active := params[condition.Parameter]; condition.Parameter != "" && params != nil && !active {
			return nil
		}
		if condition.RightFieldID != "" {
			return []string{condition.FieldID, condition.RightFieldID}
		}
		return []string{condition.FieldID}
	}
	var refs []string
	for _, group := range [][]Condition{condition.All, condition.Any} {
		for _, child := range group {
			refs = append(refs, activeConditionFields(child, params)...)
		}
	}
	return refs
}

func orderedRules(rules []Rule) []Rule {
	enabled := make([]Rule, 0, len(rules))
	for _, rule := range rules {
		if rule.Enabled {
			enabled = append(enabled, rule)
		}
	}
	slices.SortFunc(enabled, func(a, b Rule) int { return cmp.Compare(a.Order, b.Order) })
	return enabled
}

func project(cfg Config, table Table, opts Options) accessProjection {
	columns := cfg.Columns
	if cfg.defaultDatasetColumns {
		columns = make([]ConfigColumn, 0, len(table.Fields))
		for _, field := range table.Fields {
			columns = append(columns, ConfigColumn{FieldID: field.ID, Label: field.Alias, Visible: true})
		}
	}
	projection := accessProjection{
		fields:       fieldTypes(cfg, table),
		dependencies: make(map[string]map[string]bool, len(table.Fields)+len(cfg.DerivedFields)),
		columns:      make([]Column, 0, len(columns)),
		visible:      make(map[string]bool, len(columns)),
		readable:     opts.ReadableFieldIDs,
	}
	for _, field := range table.Fields {
		projection.dependencies[field.ID] = map[string]bool{field.ID: true}
	}
	for _, field := range cfg.DerivedFields {
		projection.dependencies[field.FieldID] = map[string]bool{}
	}
	for _, rule := range orderedRules(cfg.LogicRules) {
		if rule.Action.FieldID == "" {
			continue
		}
		target := projection.dependencies[rule.Action.FieldID]
		for _, ref := range conditionFields(rule.Condition) {
			for dependency := range projection.dependencies[ref] {
				target[dependency] = true
			}
		}
	}
	for _, column := range columns {
		if !column.Visible || !projection.canRead(column.FieldID) || !allowed(opts.PublicFieldIDs, column.FieldID) {
			continue
		}
		field := projection.fields[column.FieldID]
		projection.columns = append(projection.columns, Column{
			FieldID: field.ID, Field: field.Alias, Label: column.Label, Type: field.Type, Format: column.Format,
		})
		projection.visible[field.ID] = true
	}
	return projection
}

type SourceProjection struct {
	fieldIDs map[string]bool
}

// SelectSourceFields selects physical columns after CheckQuery has validated
// the complete configuration, grants and parameters. Use these same fields for
// both the SQL SELECT and the engine's per-row contract checks.
func SelectSourceFields(cfg Config, table Table, opts Options, appliedParams map[string]any) SourceProjection {
	p := project(cfg, table, opts)
	required := make(map[string]bool, len(table.Fields))
	required[table.OrganizationFieldID] = true
	for _, id := range table.SortKeyFieldIDs {
		required[id] = true
	}
	for _, column := range p.columns {
		for id := range p.dependencies[column.FieldID] {
			required[id] = true
		}
	}
	for _, id := range filterFields(cfg, appliedParams) {
		required[id] = true
	}
	for _, rule := range cfg.LogicRules {
		if rule.Enabled {
			for _, id := range rule.ReferencedFields() {
				required[id] = true
			}
		}
	}
	for _, rule := range cfg.StyleRules {
		if rule.Enabled && p.canShowRule(rule) && p.visibleStyleTarget(rule.Action) {
			for _, id := range rule.ReferencedFields() {
				required[id] = true
			}
		}
	}
	return SourceProjection{fieldIDs: required}
}

func (p accessProjection) visibleStyleTarget(action Action) bool {
	return action.Type == "setRowStyle" || p.visible[action.FieldID]
}

// Fields resolves trusted column names from the complete registration in catalogue order.
// The zero value preserves full-row validation for other sources.
func (p SourceProjection) Fields(table Table) []Field {
	if p.fieldIDs == nil {
		return table.Fields
	}
	fields := make([]Field, 0, len(p.fieldIDs))
	for _, field := range table.Fields {
		if p.fieldIDs[field.ID] {
			fields = append(fields, field)
		}
	}
	return fields
}

func (projection accessProjection) canRead(id string) bool {
	for field := range projection.dependencies[id] {
		if !allowed(projection.readable, field) {
			return false
		}
	}
	return true
}

func (projection accessProjection) canShowRule(rule Rule) bool {
	if rule.Action.FieldID != "" && !projection.canRead(rule.Action.FieldID) {
		return false
	}
	for _, id := range conditionFields(rule.Condition) {
		if !projection.canRead(id) {
			return false
		}
	}
	return true
}

func ProjectColumns(cfg Config, table Table, opts Options) ([]Column, error) {
	if issues := Validate(cfg, table); len(issues) != 0 {
		return nil, invalidConfig(issues)
	}
	return project(cfg, table, opts).columns, nil
}

func PublicRules(cfg Config, table Table, publicRuleIDs []string, opts Options) (RulesView, error) {
	columns, err := ProjectColumns(cfg, table, opts)
	if err != nil {
		return RulesView{}, err
	}
	for i := range columns {
		columns[i].FieldID = ""
	}
	view := RulesView{
		Columns: columns, DerivedFields: []map[string]any{}, LogicRules: []map[string]any{}, StyleRules: []map[string]any{},
	}
	projection := project(cfg, table, opts)
	included := make(map[string]bool, len(columns))
	for id := range projection.visible {
		included[id] = true
	}
	knownRules := map[string]bool{}
	for _, group := range []struct {
		rules  []Rule
		output *[]map[string]any
	}{{cfg.LogicRules, &view.LogicRules}, {cfg.StyleRules, &view.StyleRules}} {
		for _, rule := range group.rules {
			knownRules[rule.RuleID] = true
		}
		for _, rule := range orderedRules(group.rules) {
			if !slices.Contains(publicRuleIDs, rule.RuleID) || !projection.canShowRule(rule) {
				continue
			}
			if !projection.canUseRule(rule, opts.UsableFieldIDs) {
				continue
			}
			for _, id := range conditionFields(rule.Condition) {
				included[id] = true
			}
			if rule.Action.FieldID != "" {
				included[rule.Action.FieldID] = true
			}
			*group.output = append(*group.output, serializeRule(rule, projection.fields))
		}
	}
	for _, id := range publicRuleIDs {
		if !knownRules[id] {
			return RulesView{}, invalidConfig([]Issue{issue("/config/scenes/publicRuleIds", "公开规则未在分析单元中登记")})
		}
	}
	for _, field := range cfg.DerivedFields {
		if included[field.FieldID] {
			decl := map[string]any{"field": field.Alias, "type": field.Type, "default": field.Default}
			if len(field.AllowedValues) != 0 {
				decl["allowedValues"] = field.AllowedValues
			}
			view.DerivedFields = append(view.DerivedFields, decl)
		}
	}
	return view, nil
}

func (projection accessProjection) canUseRule(rule Rule, usable []string) bool {
	for _, id := range conditionFields(rule.Condition) {
		for dependency := range projection.dependencies[id] {
			if !allowed(usable, dependency) {
				return false
			}
		}
	}
	if rule.Action.FieldID != "" {
		for dependency := range projection.dependencies[rule.Action.FieldID] {
			if !allowed(usable, dependency) {
				return false
			}
		}
	}
	return true
}

func serializeRule(rule Rule, fields map[string]Field) map[string]any {
	action := map[string]any{"type": rule.Action.Type}
	if rule.Action.FieldID != "" {
		action["field"] = fields[rule.Action.FieldID].Alias
	}
	if rule.Action.Value != nil {
		action["value"] = rule.Action.Value
	}
	if rule.Action.Style.Highlight != "" {
		action["style"] = rule.Action.Style
	}
	return map[string]any{
		"ruleId": rule.RuleID, "name": rule.Name, "order": rule.Order,
		"condition": serializeCondition(rule.Condition, fields), "action": action,
	}
}

func serializeCondition(condition Condition, fields map[string]Field) map[string]any {
	if condition.FieldID != "" {
		output := map[string]any{"field": fields[condition.FieldID].Alias, "operator": condition.Operator}
		if condition.RightFieldID != "" {
			output["rightField"] = fields[condition.RightFieldID].Alias
		}
		if condition.Value != nil {
			output["value"] = condition.Value
		}
		if condition.ValueSource != "" {
			output["valueSource"] = condition.ValueSource
		}
		return output
	}
	group, children := "all", condition.All
	if condition.All == nil {
		group, children = "any", condition.Any
	}
	output := make([]map[string]any, 0, len(children))
	for _, child := range children {
		output = append(output, serializeCondition(child, fields))
	}
	return map[string]any{group: output}
}

// ReferencedFields includes the operands and action target of this rule.
func (rule Rule) ReferencedFields() []string {
	fields := conditionFields(rule.Condition)
	if rule.Action.FieldID != "" {
		fields = append(fields, rule.Action.FieldID)
	}
	return fields
}
