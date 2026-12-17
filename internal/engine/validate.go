package engine

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

func issue(path, message string) Issue {
	return Issue{Code: "INVALID_CONFIGURATION", Message: message, Field: path}
}

func invalidConfig(issues []Issue) *Error {
	return &Error{Code: "INVALID_CONFIGURATION", Message: "配置校验失败", Issues: issues}
}

func fieldTypes(cfg Config, table Table) map[string]Field {
	fields := make(map[string]Field, len(table.Fields)+len(cfg.DerivedFields))
	for _, field := range table.Fields {
		fields[field.ID] = field
	}
	for _, field := range cfg.DerivedFields {
		fields[field.FieldID] = Field{ID: field.FieldID, Alias: field.Alias, Type: field.Type}
	}
	return fields
}

func bindingsByName(cfg Config) map[string]ParameterBinding {
	bindings := make(map[string]ParameterBinding, len(cfg.ParameterBindings))
	for _, binding := range cfg.ParameterBindings {
		bindings[binding.Name] = binding
	}
	return bindings
}

func Validate(cfg Config, table Table) []Issue {
	issues := declarationIssues(cfg.Parameters(), cfg.ParameterConstraints, "/parameterBindings")
	if strings.TrimSpace(cfg.Name) == "" {
		issues = append(issues, issue("/name", "请填写分析单元名称"))
	}
	if cfg.DataScope.TableID == "" || cfg.DataScope.TableID != table.ID {
		issues = append(issues, issue("/dataScope/tableId", "请选择已登记的结果表"))
	}
	if cfg.DataScope.BusinessTimeZone != "" {
		if _, err := time.LoadLocation(cfg.DataScope.BusinessTimeZone); err != nil || cfg.DataScope.BusinessTimeZone == "Local" {
			issues = append(issues, issue("/dataScope/businessTimeZone", "业务时区须使用有效的固定名称"))
		}
	}
	physicalFields := fieldTypes(Config{}, table)
	bindings := bindingsByName(cfg)
	for i, binding := range cfg.ParameterBindings {
		path := fmt.Sprintf("/parameterBindings/%d", i)
		field, ok := physicalFields[binding.FieldID]
		if !ok {
			issues = append(issues, issue(path+"/fieldId", "参数绑定字段不在当前结果表中"))
			continue
		}
		if !supportedOperator(field.Type, binding.Operator) || !scalarComparisonOperator(binding.Operator) || binding.Operator == "neq" {
			issues = append(issues, issue(path+"/operator", "参数绑定运算符不适用于字段类型"))
		}
		switch binding.Transform {
		case "":
			if binding.Type != field.Type {
				issues = append(issues, issue(path+"/type", "参数类型与绑定字段不匹配"))
			}
		case "dateStartOfDay":
			if binding.Type != "date" || field.Type != "timestamp" {
				issues = append(issues, issue(path+"/transform", "日期转时间点需要日期参数和时间戳字段"))
			}
		default:
			issues = append(issues, issue(path+"/transform", "不支持该参数转换"))
		}
	}
	if cfg.DataScope.FixedFilter != nil {
		issues = append(issues, conditionIssues(*cfg.DataScope.FixedFilter, physicalFields, bindings, "/dataScope/fixedFilter")...)
	}
	fields, derived := fieldTypes(cfg, table), map[string]DerivedField{}
	seenIDs, seenAliases := map[string]bool{}, map[string]bool{}
	for _, field := range table.Fields {
		seenIDs[field.ID], seenAliases[field.Alias] = true, true
	}
	for i, field := range cfg.DerivedFields {
		path := fmt.Sprintf("/derivedFields/%d", i)
		if field.FieldID == "" || seenIDs[field.FieldID] {
			issues = append(issues, issue(path+"/fieldId", "派生字段标识不能为空或重复"))
		}
		if field.Alias == "" || seenAliases[field.Alias] {
			issues = append(issues, issue(path+"/alias", "派生字段别名不能为空或重复"))
		}
		seenIDs[field.FieldID], seenAliases[field.Alias] = true, true
		derived[field.FieldID] = field
		if _, valid := normalized(field.Type, field.Default); !valid {
			issues = append(issues, issue(path+"/default", "派生字段默认值与字段类型不匹配"))
		}
		if len(field.AllowedValues) != 0 && !allowedValue(field, field.Default) {
			issues = append(issues, issue(path+"/allowedValues", "分类字段须为字符串，默认值须在分类范围中"))
		}
	}
	seenColumns := map[string]bool{}
	for i, column := range cfg.Columns {
		path := fmt.Sprintf("/columns/%d", i)
		if _, ok := fields[column.FieldID]; !ok || seenColumns[column.FieldID] {
			issues = append(issues, issue(path+"/fieldId", "展示字段不存在或重复"))
		}
		seenColumns[column.FieldID] = true
		if strings.TrimSpace(column.Label) == "" {
			issues = append(issues, issue(path+"/label", "请填写展示列标题"))
		}
	}
	ruleIDs := map[string]bool{}
	issues = append(issues, ruleIssues(cfg.LogicRules, false, fields, derived, ruleIDs)...)
	issues = append(issues, ruleIssues(cfg.StyleRules, true, fields, derived, ruleIDs)...)
	for i := range issues {
		issues[i].Field = "/config" + issues[i].Field
	}
	return issues
}

func ruleIssues(rules []Rule, styles bool, fields map[string]Field, derived map[string]DerivedField, ruleIDs map[string]bool) []Issue {
	prefix := "/logicRules"
	if styles {
		prefix = "/styleRules"
	}
	issues := []Issue{}
	orders := map[int]bool{}
	for i, rule := range rules {
		path := fmt.Sprintf("%s/%d", prefix, i)
		if rule.RuleID == "" || ruleIDs[rule.RuleID] {
			issues = append(issues, issue(path+"/ruleId", "规则标识不能为空或重复"))
		}
		ruleIDs[rule.RuleID] = true
		if strings.TrimSpace(rule.Name) == "" {
			issues = append(issues, issue(path+"/name", "请填写规则名称"))
		}
		if rule.Order < 1 || orders[rule.Order] {
			issues = append(issues, issue(path+"/order", "同类规则的顺序须为唯一正整数"))
		}
		orders[rule.Order] = true
		issues = append(issues, conditionIssues(rule.Condition, fields, nil, path+"/condition")...)
		if message := actionIssue(rule.Action, styles, fields, derived); message != "" {
			issues = append(issues, issue(path+"/action", message))
		}
	}
	return issues
}

func actionIssue(action Action, styles bool, fields map[string]Field, derived map[string]DerivedField) string {
	if styles {
		switch action.Type {
		case "setCellStyle":
			if _, ok := fields[action.FieldID]; !ok {
				return "样式规则的目标列不存在"
			}
		case "setRowStyle":
			if action.FieldID != "" {
				return "行样式不能指定目标列"
			}
		default:
			return "不支持该样式动作"
		}
		if action.Value != nil || !slices.Contains([]string{"info", "warning", "critical"}, action.Style.Highlight) {
			return "样式动作须指定有效高亮值"
		}
		return ""
	}
	if action.Style.Highlight != "" {
		return "逻辑动作不能设置样式"
	}
	if action.Type == "dropRow" {
		if action.FieldID != "" || action.Value != nil {
			return "移除行不能指定字段或值"
		}
		return ""
	}
	field, exists := derived[action.FieldID]
	if !exists {
		return "逻辑动作的目标必须是已声明的派生字段"
	}
	switch action.Type {
	case "setField":
		if _, valid := normalized(field.Type, action.Value); !valid || (len(field.AllowedValues) != 0 && !allowedValue(field, action.Value)) {
			return "赋值不符合派生字段类型或分类范围"
		}
	case "classify":
		if !allowedValue(field, action.Value) {
			return "分类结果不在派生字段的允许范围内"
		}
	case "appendTag":
		if _, valid := action.Value.(string); !valid || field.Type != "stringList" {
			return "标签动作须向标签字段追加字符串"
		}
	default:
		return "不支持该逻辑动作"
	}
	return ""
}

func allowedValue(field DerivedField, value any) bool {
	text, ok := value.(string)
	return field.Type == "string" && ok && slices.Contains(field.AllowedValues, text)
}

func conditionIssues(condition Condition, fields map[string]Field, bindings map[string]ParameterBinding, path string) []Issue {
	if condition.LocalParameterID != "" {
		return []Issue{issue(path+"/localParameterId", "局部参数须在数据集筛选条件中引用，且取值须适用于该运算符")}
	}
	if condition.All != nil || condition.Any != nil {
		children, group := condition.All, "all"
		if condition.All == nil {
			children, group = condition.Any, "any"
		}
		if (condition.All != nil && condition.Any != nil) || len(children) == 0 || condition.FieldID != "" ||
			condition.Operator != "" || condition.Parameter != "" || condition.Value != nil || condition.RightFieldID != "" ||
			condition.ValueSource != "" {
			return []Issue{issue(path, "分组须为单个 all 或 any，且至少包含一个子条件")}
		}
		var issues []Issue
		for i, child := range children {
			issues = append(issues, conditionIssues(child, fields, bindings, fmt.Sprintf("%s/%s/%d", path, group, i))...)
		}
		return issues
	}
	field, exists := fields[condition.FieldID]
	if !exists {
		return []Issue{issue(path+"/fieldId", "条件字段不存在")}
	}
	if condition.localParameterType != "" && condition.localParameterType != field.Type {
		return []Issue{issue(path+"/localParameterId", "局部参数类型须与筛选字段相同")}
	}
	dateTextBound := condition.OrderedDateText && field.Type == "string" && scalarComparisonOperator(condition.Operator)
	if !supportedOperator(field.Type, condition.Operator) && !dateTextBound {
		return []Issue{issue(path+"/operator", "运算符不适用于字段类型")}
	}
	if condition.ValueSource != "" {
		switch {
		case condition.ValueSource != "fieldValue" && condition.ValueSource != "fixedValue":
			return []Issue{issue(path+"/valueSource", "条件值来源须为字段值或固定值")}
		case condition.RightFieldID != "" || condition.Parameter != "" ||
			condition.Operator == "isNull" || condition.Operator == "isNotNull" || condition.Value == nil:
			return []Issue{issue(path+"/valueSource", "只有常量条件可以指定值来源")}
		}
	}
	if condition.RightFieldID != "" {
		rightField, ok := fields[condition.RightFieldID]
		if !ok || rightField.Type != field.Type {
			return []Issue{issue(path+"/rightFieldId", "比较字段须存在且类型相同")}
		}
		if !scalarComparisonOperator(condition.Operator) {
			return []Issue{issue(path+"/operator", "字段间比较须使用标量运算符")}
		}
		if condition.Parameter != "" || condition.Value != nil {
			return []Issue{issue(path+"/rightFieldId", "比较字段、常量和参数只能选择一种")}
		}
		return nil
	}
	if condition.Parameter != "" {
		binding, ok := bindings[condition.Parameter]
		if !ok || binding.FieldID != condition.FieldID || condition.Value != nil || !scalarComparisonOperator(condition.Operator) {
			return []Issue{issue(path+"/parameter", "条件参数须绑定同一字段并使用标量运算符")}
		}
		return nil
	}
	switch condition.Operator {
	case "isNull", "isNotNull":
		if condition.Value != nil {
			return []Issue{issue(path+"/value", "空值条件不能指定比较值")}
		}
	case "in", "notIn":
		if items, ok := normalizeMembers(field.Type, condition.Value); !ok || len(items) == 0 {
			return []Issue{issue(path+"/value", "列表条件需要非空且元素同类型的数组")}
		}
	case "contains", "notContains":
		// 包含可填一个关键词或关键词列表（任一命中即包含）。
		if _, single := condition.Value.(string); single {
			break
		}
		if items, ok := normalizeMembers(field.Type, condition.Value); !ok || len(items) == 0 {
			return []Issue{issue(path+"/value", "包含条件需要关键词或非空的关键词列表")}
		}
	default:
		if _, valid := normalized(field.Type, condition.Value); !valid {
			return []Issue{issue(path+"/value", "比较值与条件字段类型不匹配")}
		}
	}
	return nil
}

func normalizeMembers(kind string, value any) ([]any, bool) {
	var input []any
	switch items := value.(type) {
	case []any:
		input = items
	case []string:
		input = make([]any, len(items))
		for i, item := range items {
			input[i] = item
		}
	default:
		return nil, false
	}
	members := make([]any, 0, len(input))
	for _, item := range input {
		normalizedItem, valid := normalized(kind, item)
		if !valid {
			return nil, false
		}
		members = append(members, normalizedItem)
	}
	return members, true
}
