package platform

import (
	"errors"
	"slices"
	"strings"
	"time"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

// This is the set of type pairs for which the system can safely derive a conversion.
func supportsAutomaticParameter(paramType, fieldType string) bool {
	switch paramType {
	case "string":
		return slices.Contains([]string{"string", "integer", "decimal", "boolean", "date", "timestamp"}, fieldType)
	case "date":
		return slices.Contains([]string{"date", "timestamp", "string", "integer", "decimal"}, fieldType)
	case "integer", "decimal":
		return fieldType == "integer" || fieldType == "decimal" || fieldType == "string" || fieldType == "boolean"
	case "boolean":
		return fieldType == "boolean" || fieldType == "string" || fieldType == "integer" || fieldType == "decimal"
	case "timestamp":
		return fieldType == "timestamp"
	}
	return false
}

var automaticDateLayouts = func() []string {
	layouts := []string{"20060102", "060102", "02012006", "01022006", "2006-002"}
	for _, sep := range []string{"-", "/", ".", "_", " "} {
		for _, year := range []string{"2006", "06"} {
			for _, month := range []string{"01", "1", "Jan", "January"} {
				for _, day := range []string{"02", "2"} {
					layouts = append(layouts, year+sep+month+sep+day, day+sep+month+sep+year, month+sep+day+sep+year)
				}
			}
		}
	}
	for _, month := range []string{"01", "1"} {
		for _, day := range []string{"02", "2"} {
			layouts = append(layouts, "2006年"+month+"月"+day+"日", "2006年"+month+"月"+day+"号", "2006年"+month+"月"+day)
		}
	}
	return append(layouts, "Jan 2, 2006", "Jan 02, 2006", "January 2, 2006", "January 02, 2006", "2 Jan, 2006", "02 Jan, 2006", "2 January, 2006", "02 January, 2006",
		"2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006/01/02 15:04:05", "2006.01.02 15:04:05", "20060102150405", "2006-01-02 15:04", "2006-01-02T15:04",
		time.RFC3339, time.RFC3339Nano, "2006-01-02 15:04:05.000", "2006-01-02 15:04:05.000000", "2006-01-02 15:04:05.000000000")
}()

func automaticDateValue(text, layout string) (time.Time, bool) {
	value, err := time.Parse(layout, text)
	return value, err == nil && value.Year() > 0 && strings.EqualFold(value.Format(layout), text)
}

func automaticInputDay(text string, preferred string) (time.Time, bool) {
	// These wire forms explicitly put the year first, even when other compact
	// or two-digit formats happen to parse the same digits.
	for _, layout := range []string{"20060102", time.DateOnly, "2006/01/02", "2006.01.02", preferred} {
		if layout == "" || strings.Contains(layout, "15") {
			continue
		}
		if day, valid := automaticDateValue(text, layout); valid {
			return day, true
		}
	}
	var resolved time.Time
	seen := false
	for _, layout := range automaticDateLayouts {
		if strings.Contains(layout, "15") {
			continue
		}
		day, valid := automaticDateValue(text, layout)
		if valid {
			if seen && !resolved.Equal(day) {
				return time.Time{}, false
			}
			resolved = day
			seen = true
		}
	}
	return resolved, seen
}

type automaticDateFormat struct {
	layout     string
	letterCase string
	problem    string
}

func inferAutomaticDateFormat(values []any) automaticDateFormat {
	valid := slices.Clone(automaticDateLayouts)
	var samples []string
	allUpper, allLower := true, true
	for _, value := range values {
		text, ok := value.(string)
		if !ok || strings.TrimSpace(text) == "" {
			continue
		}
		if !slices.ContainsFunc(automaticDateLayouts, func(layout string) bool { _, matches := automaticDateValue(text, layout); return matches }) {
			return automaticDateFormat{} // This is an ordinary text column.
		}
		valid = slices.DeleteFunc(valid, func(layout string) bool { _, matches := automaticDateValue(text, layout); return !matches })
		samples = append(samples, text)
		allUpper = allUpper && text == strings.ToUpper(text)
		allLower = allLower && text == strings.ToLower(text)
	}
	if len(samples) == 0 {
		return automaticDateFormat{}
	}
	if len(valid) == 0 {
		return automaticDateFormat{problem: "目标字段含多种日期格式，请统一字段格式"}
	}
	for _, text := range samples {
		first, _ := automaticDateValue(text, valid[0])
		for _, other := range valid[1:] {
			date, _ := automaticDateValue(text, other)
			if !date.Equal(first) {
				return automaticDateFormat{problem: "无法确定目标字段的年、月、日顺序，请使用可明确识别的日期格式"}
			}
		}
	}
	format := automaticDateFormat{layout: valid[0]}
	if allUpper {
		format.letterCase = "upper"
	} else if allLower {
		format.letterCase = "lower"
	}
	return format
}

func (f automaticDateFormat) render(day time.Time) string {
	text := day.Format(f.layout)
	switch f.letterCase {
	case "upper":
		return strings.ToUpper(text)
	case "lower":
		return strings.ToLower(text)
	}
	return text
}

func (f automaticDateFormat) condition(b topicSearchBinding, day time.Time) engine.Condition {
	condition := engine.Condition{FieldID: b.FieldID, Operator: b.Operator, Value: f.render(day)}
	condition.OrderedDateText = isOrderedParameterComparison(b.Operator)
	if strings.Contains(f.layout, "15") || condition.OrderedDateText &&
		(!strings.HasPrefix(f.layout, "2006") || !strings.Contains(f.layout, "01") || !strings.Contains(f.layout, "02")) {
		condition.DateTextLayout = f.layout
		condition.Value = day.Format(f.layout)
	}
	return condition
}

type automaticParameterContext struct {
	server  *Server
	request *request
	tableID string
	grants  map[string]grant
	dates   map[string]automaticDateFormat
}

func (s *Server) automaticParameters(rq *request, cfg engine.Config, grants map[string]grant) *automaticParameterContext {
	return &automaticParameterContext{server: s, request: rq, tableID: cfg.DataScope.TableID, grants: grants, dates: map[string]automaticDateFormat{}}
}

func (c *automaticParameterContext) bind(b topicSearchBinding, p topicSearchParameter, value any, apiInputs map[string]any) (topicSearchBinding, error) {
	if b.Transform != "auto" {
		return b, nil
	}
	table, found := c.server.resolveTable(c.request.tenant, c.tableID)
	if !found || table.Disabled {
		return b, missing()
	}
	access, granted := c.grants[table.Table.ID]
	if !granted || access.Usable != nil && !includes(access.Usable, b.FieldID) {
		return b, denied()
	}
	index := slices.IndexFunc(table.Table.Fields, func(field engine.Field) bool { return field.ID == b.FieldID })
	if index < 0 || !supportsAutomaticParameter(p.Type, table.Table.Fields[index].Type) {
		return b, issue(409, "CONFIGURATION_UNAVAILABLE", "统一参数类型与目标字段不支持自动转换", "")
	}
	field := table.Table.Fields[index]
	b.autoFieldType = field.Type
	if field.Type != "string" || !mayNeedDateFormat(p.Type, value) {
		return b, nil
	}
	format, loaded := c.dates[field.ID]
	if !loaded {
		values, err := c.server.readResultFieldValues(c.request, table, field, access.Organizations, dbconnection.ResultValuePage{Limit: 64, Sample: true}, apiInputs)
		if err != nil {
			return b, err
		}
		format = inferAutomaticDateFormat(values)
		c.dates[field.ID] = format
	}
	if format.problem != "" || (p.Type == "date" && format.layout == "") {
		message := format.problem
		if message == "" {
			message = "未能从目标字段识别日期格式，请检查可用的数据样本"
		}
		return b, issue(409, "CONFIGURATION_UNAVAILABLE", message, "params."+p.Name)
	}
	b.autoDateFormat = format
	return b, nil
}

func mayNeedDateFormat(paramType string, value any) bool {
	if value == nil {
		return false
	}
	if paramType == "date" {
		return true
	}
	if paramType != "string" {
		return false
	}
	isDate := func(value any) bool {
		text, ok := value.(string)
		if !ok {
			return false
		}
		_, valid := automaticInputDay(text, "")
		return valid
	}
	if items, ok := value.([]any); ok {
		return slices.ContainsFunc(items, isDate)
	}
	return isDate(value)
}

func (b topicSearchBinding) automaticCondition(p topicSearchParameter, value any, timezone string) (engine.Condition, error) {
	if b.autoDateFormat.layout != "" {
		if day, valid := automaticInputDay(value.(string), b.autoDateFormat.layout); valid {
			return b.autoDateFormat.condition(b, day), nil
		}
		return engine.Condition{}, errors.New("参数值须为可识别的日期")
	}
	target := b.unitBinding()
	target.Transform = "identity"
	if p.Type == b.autoFieldType {
		return unitParameterCondition(target, p.Type, value, timezone)
	}
	switch p.Type + "/" + b.autoFieldType {
	case "integer/boolean", "decimal/boolean":
		if flag, valid := parseSearchBoolean(value); valid {
			return unitParameterCondition(target, "boolean", flag, timezone)
		}
		return engine.Condition{}, errors.New("数值转布尔字段时只能传入 0 或 1")
	case "boolean/integer", "boolean/decimal":
		var flag int64
		if value.(bool) {
			flag = 1
		}
		if b.autoFieldType == "integer" {
			return unitParameterCondition(target, "integer", flag, timezone)
		}
		target.Transform = "integerToDecimal"
		return unitParameterCondition(target, "integer", flag, timezone)
	case "date/timestamp":
		target.Transform = "dayTimestamp"
	case "date/integer", "date/decimal":
		day, _ := time.Parse(time.DateOnly, value.(string))
		compact := day.Format("20060102")
		if b.autoFieldType == "integer" {
			target.Transform = "stringToInteger"
			return unitParameterCondition(target, "string", compact, timezone)
		}
		return unitParameterCondition(target, "decimal", compact, timezone)
	case "string/date", "string/timestamp":
		text := value.(string)
		if day, valid := automaticInputDay(text, ""); valid {
			if b.autoFieldType == "timestamp" {
				target.Transform = "dayTimestamp"
			}
			return unitParameterCondition(target, "date", day.Format(time.DateOnly), timezone)
		}
		if b.autoFieldType == "timestamp" {
			if at, valid := automaticTextInstant(text, timezone); valid {
				return unitParameterCondition(target, "timestamp", at, timezone)
			}
			return engine.Condition{}, errors.New("参数值须为有效的日期、时间戳、10 位 Unix 秒或 13 位 Unix 毫秒")
		}
		return engine.Condition{}, errors.New("参数值须为可识别的日期")
	default:
		for transform, pair := range unitParameterTypeConversions {
			if pair == [2]string{p.Type, b.autoFieldType} {
				target.Transform = transform
				return unitParameterCondition(target, p.Type, value, timezone)
			}
		}
		return engine.Condition{}, errors.New("没有可用的参数转换")
	}
	return unitParameterCondition(target, p.Type, value, timezone)
}

func automaticTextInstant(text, timezone string) (string, bool) {
	if value, valid := parseSearchInstant(text); valid {
		return value, true
	}
	length := len(strings.TrimPrefix(text, "-"))
	if (length == 10 || length == 13) && integerParameterPattern.MatchString(text) {
		return parseSearchEpoch(text, length == 13)
	}
	return engine.ParseLocalTimestamp(text, timezone)
}
