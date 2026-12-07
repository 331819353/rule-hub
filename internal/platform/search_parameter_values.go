package platform

import (
	"cmp"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/engine"
)

const maxSearchListItems = 500

func isSearchListOperator(operator string) bool {
	return operator == "in" || operator == "notIn"
}

type searchRange struct {
	Min          any  `json:"min,omitempty"`
	Max          any  `json:"max,omitempty"`
	ExclusiveMin bool `json:"exclusiveMin,omitempty"`
	ExclusiveMax bool `json:"exclusiveMax,omitempty"`
}

// The engine keeps exact decimals as strings. Write them as JSON numbers in API inputs.
func (p topicSearchParameter) apiInputValue(value any) any {
	if p.Type != "decimal" || value == nil {
		return value
	}
	switch v := value.(type) {
	case string:
		return json.Number(v)
	case []any:
		values := make([]any, len(v))
		for i, item := range v {
			values[i] = p.apiInputValue(item)
		}
		return values
	case searchRange:
		v.Min, v.Max = p.apiInputValue(v.Min), p.apiInputValue(v.Max)
		return v
	}
	return value
}

func rangeParameterType(kind string) bool {
	return kind == "date" || kind == "timestamp" || kind == "integer" || kind == "decimal"
}

func (p topicSearchParameter) wireFormat() string {
	if p.Type == "date" {
		return p.dateFormat()
	}
	if p.Type == "timestamp" && p.InputFormat == "" {
		return "RFC3339"
	}
	return p.InputFormat
}

func (p topicSearchParameter) normalizeInput(input any, field string) (any, error) {
	switch p.inputShape() {
	case "list":
		items, err := parseSearchList(input)
		if err != nil {
			return nil, issue(400, "INVALID_PARAMETERS", err.Error(), field)
		}
		seen := map[any]bool{}
		values := make([]any, 0, len(items))
		for i, item := range items {
			value, err := p.normalizeScalar(item, field+"["+strconv.Itoa(i)+"]", true)
			if err != nil {
				return nil, err
			}
			if !seen[value] {
				seen[value] = true
				values = append(values, value)
			}
		}
		// Equivalent lists share the same normalized query and cursor identity.
		slices.SortFunc(values, func(a, b any) int {
			if a == nil || b == nil {
				switch {
				case a == b:
					return 0
				case a == nil:
					return -1
				default:
					return 1
				}
			}
			return strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
		})
		return values, nil
	case "range":
		return p.normalizeRange(input, field)
	default:
		return p.normalizeScalar(input, field, true)
	}
}

func parseSearchList(input any) ([]any, error) {
	var values []any
	switch list := input.(type) {
	case []any:
		values = list
	case []string:
		for _, item := range list {
			values = append(values, item)
		}
	case string:
		reader := csv.NewReader(strings.NewReader(normalizeFullWidthListCommas(list)))
		reader.TrimLeadingSpace = true
		fields, err := reader.Read()
		if err != nil {
			return nil, errors.New("清单须为 JSON 数组或一行逗号分隔的值")
		}
		if _, err := reader.Read(); err != io.EOF {
			return nil, errors.New("清单文本须为一行逗号分隔的值")
		}
		for _, field := range fields {
			field = strings.TrimSpace(field)
			if field == "" {
				return nil, errors.New("逗号分隔的清单不可包含空项")
			}
			values = append(values, field)
		}
	default:
		return nil, errors.New("清单须为 JSON 数组或逗号分隔的文本")
	}
	if len(values) == 0 || len(values) > maxSearchListItems {
		return nil, errors.New("清单须包含 1 至 500 项")
	}
	return values, nil
}

// normalizeFullWidthListCommas converts unquoted full-width Chinese commas (，)
// into ASCII commas so list inputs accept both "a,b,c" and "a，b，c" while
// keeping quoted literals intact.
func normalizeFullWidthListCommas(raw string) string {
	if !strings.ContainsRune(raw, '，') {
		return raw
	}
	var out strings.Builder
	out.Grow(len(raw))
	inQuotes := false
	for _, r := range raw {
		switch {
		case r == '"':
			inQuotes = !inQuotes
			out.WriteRune(r)
		case r == '，' && !inQuotes:
			out.WriteByte(',')
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

func (p topicSearchParameter) normalizeScalar(input any, field string, nullable bool) (any, error) {
	invalid := func(message string) (any, error) { return nil, issue(400, "INVALID_PARAMETERS", message, field) }
	if input == nil && nullable {
		return nil, nil
	}
	switch p.Type {
	case "date":
		if day, ok := parseSearchDate(input, topicDateFormats[p.dateFormat()]); ok {
			return day, nil
		}
		return invalid("日期须使用 " + p.dateFormat() + " 格式，并且是有效日期")
	case "timestamp":
		format := p.wireFormat()
		if format == "epochSeconds" || format == "epochMilliseconds" {
			if value, ok := parseSearchEpoch(input, format == "epochMilliseconds"); ok {
				return value, nil
			}
			return invalid("时间戳须为有效的 Unix " + map[string]string{"epochSeconds": "秒", "epochMilliseconds": "毫秒"}[format] + "整数")
		}
		if value, ok := parseSearchInstant(input); ok {
			return value, nil
		}
		if text, ok := input.(string); ok {
			if value, valid := engine.ParseLocalTimestamp(text, ""); valid {
				return value, nil
			}
		}
		return invalid("时间戳须使用 RFC3339 或有效的本地日期时间")
	case "integer":
		if value, ok := normalizeSearchInteger(input); ok {
			return value, nil
		}
		return invalid("整数须在安全整数范围内，可以使用十进制整数文本")
	case "decimal":
		if number, ok := input.(json.Number); ok {
			input = number.String()
		}
	case "boolean":
		if value, ok := parseSearchBoolean(input); ok {
			return value, nil
		}
		return invalid("布尔值须为 true、false、1 或 0")
	}
	if value, ok := normalizeUnitParameterValue(p.Type, input); ok {
		return value, nil
	}
	return invalid("参数值与声明的类型不匹配")
}

func parseSearchDate(input any, layout string) (string, bool) {
	raw, ok := input.(string)
	day, err := time.Parse(layout, raw)
	if !ok || layout == "" || err != nil || day.Year() == 0 || day.Format(layout) != raw {
		return "", false
	}
	return day.Format(time.DateOnly), true
}

func parseSearchInstant(input any) (string, bool) {
	text, ok := input.(string)
	if !ok {
		return "", false
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	at = at.UTC()
	return at.Format(time.RFC3339Nano), err == nil && at.Year() >= 1 && at.Year() <= 9999
}

func parseSearchEpoch(input any, milliseconds bool) (string, bool) {
	if number, ok := input.(json.Number); ok {
		input = number.String()
	}
	value, valid := normalizeSearchInteger(input)
	if !valid {
		return "", false
	}
	epoch := value.(int64)
	at := time.Unix(epoch, 0)
	if milliseconds {
		at = time.UnixMilli(epoch)
	}
	at = at.UTC()
	if at.Year() < 1 || at.Year() > 9999 {
		return "", false
	}
	return at.Format(time.RFC3339Nano), true
}

func normalizeSearchInteger(input any) (any, bool) {
	if text, ok := input.(string); ok {
		return parseUnitParameterInteger(text)
	}
	return normalizeUnitParameterValue("integer", input)
}

func parseSearchBoolean(input any) (bool, bool) {
	if value, ok := input.(bool); ok {
		return value, true
	}
	switch value := input.(type) {
	case string:
		switch value {
		case "true", "1":
			return true, true
		case "false", "0":
			return false, true
		}
	case json.Number, int, int64:
		if n, valid := normalizeSearchInteger(value); valid {
			return n == int64(1), n == int64(0) || n == int64(1)
		}
	}
	return false, false
}

func (p topicSearchParameter) normalizeRange(input any, field string) (any, error) {
	values, ok := input.(map[string]any)
	if !ok || !rangeParameterType(p.Type) {
		return nil, issue(400, "INVALID_PARAMETERS", "区间须为包含 min 或 max 的对象", field)
	}
	var result searchRange
	for name, value := range values {
		switch name {
		case "min", "max":
			value, err := p.normalizeScalar(value, field+"."+name, false)
			if err != nil {
				return nil, err
			}
			if name == "min" {
				result.Min = value
			} else {
				result.Max = value
			}
		case "exclusiveMin", "exclusiveMax":
			flag, ok := value.(bool)
			if !ok {
				return nil, issue(400, "INVALID_PARAMETERS", "区间边界标记须为布尔值", field+"."+name)
			}
			if name == "exclusiveMin" {
				result.ExclusiveMin = flag
			} else {
				result.ExclusiveMax = flag
			}
		default:
			return nil, issue(400, "INVALID_PARAMETERS", "未知的区间属性", field+"."+name)
		}
	}
	if result.Min == nil && result.Max == nil || result.ExclusiveMin && result.Min == nil || result.ExclusiveMax && result.Max == nil {
		return nil, issue(400, "INVALID_PARAMETERS", "请提供至少一个区间边界，排除标记须有对应边界", field)
	}
	if result.Min != nil && result.Max != nil {
		ordered := compareSearchBounds(p.Type, result.Min, result.Max)
		if ordered > 0 || ordered == 0 && (result.ExclusiveMin || result.ExclusiveMax) {
			return nil, issue(400, "INVALID_PARAMETERS", "区间下界和上界须形成有效区间", field)
		}
	}
	return result, nil
}

func compareSearchBounds(kind string, min, max any) int {
	switch kind {
	case "integer":
		return cmp.Compare(min.(int64), max.(int64))
	case "decimal":
		a, _ := new(big.Rat).SetString(min.(string))
		b, _ := new(big.Rat).SetString(max.(string))
		return a.Cmp(b)
	case "timestamp":
		a, _ := time.Parse(time.RFC3339Nano, min.(string))
		b, _ := time.Parse(time.RFC3339Nano, max.(string))
		return a.Compare(b)
	default:
		return strings.Compare(min.(string), max.(string))
	}
}

func (b topicSearchBinding) resolvedCondition(p topicSearchParameter, value any, timezone string) (engine.Condition, error) {
	if b.FallbackToRaw {
		if p.inputShape() == "list" {
			return sparseTextMapCondition(b, value.([]any)), nil
		}
		return sparseTextMapCondition(b, []any{value}), nil
	}
	switch p.inputShape() {
	case "list":
		var operator string
		switch b.Operator {
		case "in", "eq":
			operator = "eq"
		case "notIn", "neq":
			operator = "neq"
		default:
			return engine.Condition{}, errors.New("清单只支持等于、属于、不等于或不属于比较")
		}
		b.Operator = operator
		items := value.([]any)
		conditions := make([]engine.Condition, 0, len(items))
		var members []any
		for _, item := range items {
			condition, err := b.resolveScalar(p, item, timezone)
			if err != nil {
				return engine.Condition{}, err
			}
			if condition.DateTextLayout != "" {
				conditions = append(conditions, condition)
				continue
			}
			switch condition.Operator {
			case "eq", "neq":
				members = append(members, condition.Value)
			case "in", "notIn":
				members = append(members, condition.Value.([]any)...)
			default:
				conditions = append(conditions, condition)
			}
		}
		if len(members) > 0 {
			setOperator := "in"
			if operator == "neq" {
				setOperator = "notIn"
			}
			conditions = append(conditions, engine.Condition{FieldID: b.FieldID, Operator: setOperator, Value: members})
		}
		if operator == "neq" {
			return engine.Condition{All: conditions}, nil
		}
		return engine.Condition{Any: conditions}, nil
	case "range":
		bounds := value.(searchRange)
		var conditions []engine.Condition
		for _, bound := range []struct {
			value any
			open  bool
			op    string
		}{{bounds.Min, bounds.ExclusiveMin, "gt"}, {bounds.Max, bounds.ExclusiveMax, "lt"}} {
			if bound.value == nil {
				continue
			}
			b.Operator = bound.op
			if !bound.open {
				b.Operator += "e"
			}
			condition, err := b.resolveScalar(p, bound.value, timezone)
			if err != nil {
				return engine.Condition{}, err
			}
			condition.OrderedDateText = condition.OrderedDateText || p.Type == "date" && topicDateFormats[b.Transform] != ""
			conditions = append(conditions, condition)
		}
		return engine.Condition{All: conditions}, nil
	default:
		return b.resolveScalar(p, value, timezone)
	}
}

func (b topicSearchBinding) resolveScalar(p topicSearchParameter, value any, timezone string) (engine.Condition, error) {
	if value != nil {
		if b.Transform == "auto" {
			return b.automaticCondition(p, value, timezone)
		}
		return unitParameterCondition(b.unitBinding(), p.Type, value, timezone)
	}
	if b.unitBinding().UsesValueMap() || b.Operator != "eq" && b.Operator != "neq" {
		return engine.Condition{}, errors.New("空值须配合原值的等于、不等于或清单匹配使用")
	}
	operator := "isNull"
	if b.Operator == "neq" {
		operator = "isNotNull"
	}
	return engine.Condition{FieldID: b.FieldID, Operator: operator}, nil
}
