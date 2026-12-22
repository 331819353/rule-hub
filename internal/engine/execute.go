package engine

import (
	"context"
	"errors"
	"slices"
	"time"
)

type predicate func(RawRow) bool

type preparedRule struct {
	rule        Rule
	match       predicate
	reportMatch bool
}

func CheckQuery(cfg Config, table Table, params map[string]any, opts Options) (map[string]any, error) {
	if issues := Validate(cfg, table); len(issues) != 0 {
		return nil, invalidConfig(issues)
	}
	if err := validateExecutionGrant(cfg, table, opts); err != nil {
		return nil, err
	}
	return NormalizeParams(cfg.Parameters(), cfg.ParameterConstraints, params)
}

func Execute(ctx context.Context, cfg Config, table Table, rows []RawRow, params map[string]any, opts Options) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, queryError(err)
	}
	appliedParams, err := CheckQuery(cfg, table, params, opts)
	if err != nil {
		return Result{}, err
	}
	if opts.Limit <= 0 {
		opts.Limit = 100
	}
	if opts.ScanLimit <= 0 {
		opts.ScanLimit = 1000
	}
	projection := project(cfg, table, opts)
	targetParams := mappedParameters(cfg, appliedParams)
	filters := make([]predicate, 0, 1+len(cfg.ParameterBindings))
	if cfg.DataScope.FixedFilter != nil {
		if match := compileCondition(*cfg.DataScope.FixedFilter, projection.fields, targetParams); match != nil {
			filters = append(filters, match)
		}
	}
	for _, binding := range cfg.ParameterBindings {
		if value, ok := targetParams[binding.Name]; ok {
			filters = append(filters, fieldPredicate(projection.fields[binding.FieldID], binding.Operator, value))
		}
	}
	data, err := candidateRows(ctx, rows, table, filters, opts)
	if err != nil {
		return Result{}, err
	}
	logic := compileRules(cfg.LogicRules, projection)
	styles := compileRules(cfg.StyleRules, projection)
	result := Result{Columns: projection.columns, Rows: make([]Row, 0, min(opts.Limit, len(data))), AppliedParams: appliedParams}
	for i, candidate := range data {
		if err := ctx.Err(); err != nil {
			return Result{}, queryError(err)
		}
		if len(result.Rows) == opts.Limit || i == opts.ScanLimit {
			result.Truncated = true
			result.ScanLimited = i == opts.ScanLimit && len(result.Rows) < opts.Limit
			break
		}
		result.LastKey = candidate.key
		result.Examined++
		row, keep := applyRules(candidate.row, cfg, logic, styles, projection)
		if keep {
			if opts.IncludeSourceKeys {
				row.SourceKey = candidate.key
			}
			result.Rows = append(result.Rows, row)
		}
	}
	return result, nil
}

func validateExecutionGrant(cfg Config, table Table, opts Options) error {
	if table.OrganizationFieldID != "" && len(opts.OrganizationIDs) == 0 {
		return &Error{Code: "FORBIDDEN", Message: "当前主体未获准读取该结果表的组织"}
	}
	referenced := filterFields(cfg, nil)
	for _, group := range [][]Rule{cfg.LogicRules, cfg.StyleRules} {
		for _, rule := range orderedRules(group) {
			referenced = append(referenced, rule.ReferencedFields()...)
		}
	}
	fields := fieldTypes(Config{}, table)
	for _, id := range referenced {
		if _, physical := fields[id]; physical && !allowed(opts.UsableFieldIDs, id) {
			return &Error{Code: "FORBIDDEN", Message: "当前主体未获准使用分析单元所需字段"}
		}
	}
	return nil
}

// FilterFieldIDs 返回本次查询的固定过滤与生效参数用到的字段编号，供读取端核对过滤列是否真实返回。
func FilterFieldIDs(cfg Config, params map[string]any) []string { return filterFields(cfg, params) }

func filterFields(cfg Config, params map[string]any) []string {
	var fields []string
	if cfg.DataScope.FixedFilter != nil {
		fields = activeConditionFields(*cfg.DataScope.FixedFilter, params)
	}
	for _, binding := range cfg.ParameterBindings {
		if _, active := params[binding.Name]; active || params == nil {
			fields = append(fields, binding.FieldID)
		}
	}
	return fields
}

func mappedParameters(cfg Config, params map[string]any) map[string]any {
	values := make(map[string]any, len(params))
	for _, binding := range cfg.ParameterBindings {
		value, ok := params[binding.Name]
		if !ok {
			continue
		}
		if binding.Transform == "dateStartOfDay" {
			loc := TimestampLocation(cfg.DataScope.BusinessTimeZone)
			start, _ := time.ParseInLocation(time.DateOnly, value.(string), loc)
			value = start.UTC().Format(time.RFC3339Nano)
		}
		values[binding.Name] = value
	}
	return values
}

func compileCondition(condition Condition, fields map[string]Field, params map[string]any) predicate {
	if condition.FieldID != "" {
		field := fields[condition.FieldID]
		value := condition.Value
		switch {
		case condition.DateTextLayout != "":
			boundary, boundErr := time.Parse(condition.DateTextLayout, value.(string))
			return func(row RawRow) bool {
				text, ok := row[field.ID].(string)
				if !ok || boundErr != nil {
					return false
				}
				at, err := time.Parse(condition.DateTextLayout, text)
				return err == nil && matchOperator("date", condition.Operator, at.Format(time.DateOnly), boundary.Format(time.DateOnly))
			}
		case condition.RightFieldID != "":
			return func(row RawRow) bool {
				return matchOperator(field.Type, condition.Operator, row[field.ID], row[condition.RightFieldID])
			}
		case condition.Parameter != "":
			var present bool
			value, present = params[condition.Parameter]
			if !present {
				return nil
			}
		case condition.Operator == "in" || condition.Operator == "notIn":
			value, _ = normalizeMembers(field.Type, value)
		case scalarComparisonOperator(condition.Operator):
			value, _ = normalized(field.Type, value)
		}
		return fieldPredicate(field, condition.Operator, value)
	}
	children := condition.All
	anyGroup := children == nil
	if anyGroup {
		children = condition.Any
	}
	tests := make([]predicate, 0, len(children))
	for _, child := range children {
		if match := compileCondition(child, fields, params); match != nil {
			tests = append(tests, match)
		}
	}
	if len(tests) == 0 {
		return nil
	}
	if anyGroup {
		return func(row RawRow) bool {
			return slices.ContainsFunc(tests, func(test predicate) bool { return test(row) })
		}
	}
	return func(row RawRow) bool {
		return !slices.ContainsFunc(tests, func(test predicate) bool { return !test(row) })
	}
}

func fieldPredicate(field Field, operator string, value any) predicate {
	return func(row RawRow) bool { return matchOperator(field.Type, operator, row[field.ID], value) }
}

func compileRules(rules []Rule, projection accessProjection) []preparedRule {
	compiled := make([]preparedRule, 0, len(rules))
	for _, rule := range orderedRules(rules) {
		compiled = append(compiled, preparedRule{
			rule: rule, match: compileCondition(rule.Condition, projection.fields, nil),
			reportMatch: projection.canShowRule(rule),
		})
	}
	return compiled
}

type candidate struct {
	row RawRow
	key []any
}

func candidateRows(ctx context.Context, input []RawRow, table Table, filters []predicate, opts Options) ([]candidate, error) {
	physicalFields := fieldTypes(Config{}, table)
	if len(table.SortKeyFieldIDs) == 0 {
		return nil, sourceConfigurationError("结果表缺少稳定排序键")
	}
	keys := make([]Field, 0, len(table.SortKeyFieldIDs))
	for _, id := range table.SortKeyFieldIDs {
		field, ok := physicalFields[id]
		if !ok || !supportedType(field.Type) || field.Type == "stringList" {
			return nil, sourceConfigurationError("结果表的排序键无效")
		}
		keys = append(keys, field)
	}
	orgField, hasOrgField := physicalFields[table.OrganizationFieldID]
	if table.OrganizationFieldID != "" && (!hasOrgField || orgField.Type != "string") {
		return nil, sourceConfigurationError("结果表的组织字段无效")
	}
	after := make([]any, 0, len(opts.After))
	if len(opts.After) != 0 {
		if len(opts.After) != len(keys) {
			return nil, &Error{Code: "INVALID_CURSOR", Message: "续页位置的排序键无效"}
		}
		for i, field := range keys {
			if opts.After[i] == nil {
				// A null key value is a valid continuation position.
				after = append(after, nil)
				continue
			}
			value, valid := normalized(field.Type, opts.After[i])
			if !valid {
				return nil, &Error{Code: "INVALID_CURSOR", Message: "续页位置的排序键无效"}
			}
			after = append(after, value)
		}
	}
	fields := opts.SourceProjection.Fields(table)
	candidates := make([]candidate, 0, len(input))
	for _, source := range input {
		if err := ctx.Err(); err != nil {
			return nil, queryError(err)
		}
		if hasOrgField {
			id, ok := source[orgField.ID].(string)
			// A row whose organization value is missing or null belongs to no
			// authorized scope, so it is skipped instead of failing the read.
			if !ok || !slices.Contains(opts.OrganizationIDs, id) {
				continue
			}
		}
		row := make(RawRow, len(fields))
		for _, field := range fields {
			value, present := source[field.ID]
			if !present || value == nil {
				// Registered fields are never required: a missing or null source
				// value reads as null.
				row[field.ID] = nil
				continue
			}
			mapped, valid := normalized(field.Type, value)
			if !valid {
				return nil, sourceConfigurationError("业务行字段类型与登记不符")
			}
			row[field.ID] = mapped
		}
		if slices.ContainsFunc(filters, func(match predicate) bool { return !match(row) }) {
			continue
		}
		key := make([]any, 0, len(keys))
		for _, field := range keys {
			key = append(key, row[field.ID])
		}
		if len(after) == 0 || compareKey(keys, key, after) > 0 {
			candidates = append(candidates, candidate{row: row, key: key})
		}
	}
	slices.SortStableFunc(candidates, func(a, b candidate) int { return compareKey(keys, a.key, b.key) })
	if !table.NonUniqueSortKey {
		for i := 1; i < len(candidates); i++ {
			if compareKey(keys, candidates[i-1].key, candidates[i].key) == 0 {
				return nil, sourceConfigurationError("结果表的排序键不唯一")
			}
		}
	}
	return candidates, nil
}

// compareKey orders source keys. Registered fields are never required, so a
// key may hold null; nulls sort after every value to keep one total order
// across runs, pages and connectors.
func compareKey(fields []Field, a, b []any) int {
	for i, field := range fields {
		if n := compareKeyValue(field.Type, a[i], b[i]); n != 0 {
			return n
		}
	}
	return 0
}

func compareKeyValue(kind string, left, right any) int {
	switch {
	case left == nil && right == nil:
		return 0
	case left == nil:
		return 1
	case right == nil:
		return -1
	}
	return compare(kind, left, right)
}

func applyRules(row RawRow, cfg Config, logic, styles []preparedRule, projection accessProjection) (Row, bool) {
	for _, field := range cfg.DerivedFields {
		row[field.FieldID], _ = normalized(field.Type, field.Default)
	}
	result := Row{Data: make(map[string]any, len(projection.columns))}
	for _, compiled := range logic {
		if !compiled.match(row) {
			continue
		}
		action := compiled.rule.Action
		switch action.Type {
		case "dropRow":
			return Row{}, false
		case "setField", "classify":
			row[action.FieldID], _ = normalized(projection.fields[action.FieldID].Type, action.Value)
		case "appendTag":
			tags, tag := row[action.FieldID].([]string), action.Value.(string)
			if !slices.Contains(tags, tag) {
				row[action.FieldID] = append(tags, tag)
			}
		}
		if compiled.reportMatch {
			result.Hits = append(result.Hits, Hit{RuleID: compiled.rule.RuleID, Name: compiled.rule.Name, Kind: "logic"})
		}
	}
	for _, compiled := range styles {
		action := compiled.rule.Action
		if !compiled.reportMatch || !projection.visibleStyleTarget(action) || !compiled.match(row) {
			continue
		}
		if action.Type == "setRowStyle" {
			style := action.Style
			result.Style.Row = &style
		} else {
			if result.Style.Cells == nil {
				result.Style.Cells = map[string]Highlight{}
			}
			result.Style.Cells[projection.fields[action.FieldID].Alias] = action.Style
		}
		result.Hits = append(result.Hits, Hit{RuleID: compiled.rule.RuleID, Name: compiled.rule.Name, Kind: "style"})
	}
	for _, column := range projection.columns {
		result.Data[column.Field] = row[column.FieldID]
	}
	return result, true
}

func sourceConfigurationError(message string) *Error {
	return &Error{Code: "CONFIGURATION_UNAVAILABLE", Message: message}
}

func queryError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{Code: "SOURCE_TIMEOUT", Message: "结果表查询超时"}
	}
	return err
}
