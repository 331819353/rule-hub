package engine

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const maxJSONInteger = 9007199254740991

var decimalPattern = regexp.MustCompile(`^-?[0-9]+(?:\.[0-9]+)?$`)

func orderedType(kind string) bool {
	return slices.Contains([]string{"integer", "decimal", "date", "timestamp"}, kind)
}

func supportedType(kind string) bool {
	return orderedType(kind) || slices.Contains([]string{"string", "boolean", "stringList"}, kind)
}

func supportedOperator(kind, operator string) bool {
	switch operator {
	case "isNull", "isNotNull":
		return supportedType(kind)
	case "eq", "neq", "in", "notIn":
		return supportedType(kind) && kind != "stringList"
	case "contains", "notContains":
		return kind == "string"
	}
	// 文本也可比较大小，按字符逐位比较（适合定长编码、年月等），与数据库排序规则无关：
	// 数据库不下推文本大小比较，统一在读取后按此规则过滤，结果一致。
	return (orderedType(kind) || kind == "string") && slices.Contains([]string{"gt", "gte", "lt", "lte"}, operator)
}

func scalarComparisonOperator(operator string) bool {
	switch operator {
	case "eq", "neq", "gt", "gte", "lt", "lte":
		return true
	default:
		return false
	}
}

func normalized(kind string, value any) (any, bool) {
	switch kind {
	case "string":
		s, ok := value.(string)
		return s, ok
	case "boolean":
		b, ok := value.(bool)
		return b, ok
	case "integer":
		var n int64
		switch v := value.(type) {
		case int:
			n = int64(v)
		case int64:
			n = v
		case int32:
			n = int64(v)
		case float64:
			if math.Trunc(v) != v || v < -maxJSONInteger || v > maxJSONInteger {
				return nil, false
			}
			n = int64(v)
		case json.Number:
			raw := v.String()
			if _, exponent, found := strings.Cut(strings.ToLower(raw), "e"); found {
				scale, err := strconv.Atoi(exponent)
				if err != nil || scale < -len(raw) || scale > len(raw)+16 {
					return nil, false
				}
			}
			number, ok := new(big.Rat).SetString(raw)
			if !ok || !number.IsInt() || !number.Num().IsInt64() {
				return nil, false
			}
			n = number.Num().Int64()
		default:
			return nil, false
		}
		return n, n >= -maxJSONInteger && n <= maxJSONInteger
	case "decimal":
		s, ok := value.(string)
		return s, ok && decimalPattern.MatchString(s)
	case "date":
		s, ok := value.(string)
		if !ok || len(s) != len(time.DateOnly) || strings.HasPrefix(s, "0000-") {
			return nil, false
		}
		_, err := time.Parse(time.DateOnly, s)
		return s, err == nil
	case "timestamp":
		s, ok := value.(string)
		if !ok {
			return nil, false
		}
		t, err := time.Parse(time.RFC3339Nano, s)
		return t.Format(time.RFC3339Nano), err == nil
	case "stringList":
		switch list := value.(type) {
		case []string:
			return append([]string{}, list...), true
		case []any:
			items := make([]string, 0, len(list))
			for _, item := range list {
				text, ok := item.(string)
				if !ok {
					return nil, false
				}
				items = append(items, text)
			}
			return items, true
		}
	}
	return nil, false
}

func canonicalParameter(kind string, value any) any {
	switch kind {
	case "timestamp":
		t, _ := time.Parse(time.RFC3339Nano, value.(string))
		return t.UTC().Format(time.RFC3339Nano)
	case "decimal":
		raw := value.(string)
		sign := ""
		if strings.HasPrefix(raw, "-") {
			sign, raw = "-", raw[1:]
		}
		integer, fraction, _ := strings.Cut(raw, ".")
		integer, fraction = strings.TrimLeft(integer, "0"), strings.TrimRight(fraction, "0")
		if integer == "" {
			integer = "0"
		}
		if fraction != "" {
			return sign + integer + "." + fraction
		}
		if integer == "0" {
			return integer
		}
		return sign + integer
	default:
		return value
	}
}

func compare(kind string, left, right any) int {
	switch kind {
	case "integer":
		return cmp.Compare(left.(int64), right.(int64))
	case "decimal":
		a, _ := new(big.Rat).SetString(left.(string))
		b, _ := new(big.Rat).SetString(right.(string))
		return a.Cmp(b)
	case "timestamp":
		a, _ := time.Parse(time.RFC3339Nano, left.(string))
		b, _ := time.Parse(time.RFC3339Nano, right.(string))
		return a.Compare(b)
	case "boolean":
		a, b := left.(bool), right.(bool)
		if a == b {
			return 0
		}
		if a {
			return 1
		}
		return -1
	default:
		return strings.Compare(left.(string), right.(string))
	}
}

func matchOperator(kind, operator string, left, right any) bool {
	switch operator {
	case "isNull":
		return left == nil
	case "isNotNull":
		return left != nil
	}
	if left == nil || right == nil {
		return false
	}
	if operator == "in" || operator == "notIn" {
		found := slices.ContainsFunc(right.([]any), func(item any) bool { return compare(kind, left, item) == 0 })
		return found == (operator == "in")
	}
	if operator == "contains" || operator == "notContains" {
		ls, lok := left.(string)
		if !lok {
			return false
		}
		// 关键词可以是单个文本或文本列表：包含任一关键词即视为“包含”，不包含要求全部都不出现。
		var words []any
		switch r := right.(type) {
		case string:
			words = []any{r}
		case []any:
			words = r
		default:
			return false
		}
		found := slices.ContainsFunc(words, func(w any) bool {
			ws, ok := w.(string)
			return ok && strings.Contains(strings.ToLower(ls), strings.ToLower(ws))
		})
		return found == (operator == "contains")
	}
	result := compare(kind, left, right)
	switch operator {
	case "eq":
		return result == 0
	case "neq":
		return result != 0
	case "gt":
		return result > 0
	case "gte":
		return result >= 0
	case "lt":
		return result < 0
	case "lte":
		return result <= 0
	}
	return false
}

// MatchDecimal evaluates a compiled threshold with the same exact comparisons
// used by structured field conditions. Both operands use decimal notation.
func MatchDecimal(operator, left, right string) (match, valid bool) {
	if !scalarComparisonOperator(operator) || !decimalPattern.MatchString(left) || !decimalPattern.MatchString(right) {
		return false, false
	}
	return matchOperator("decimal", operator, left, right), true
}

func parameterValue(param Parameter, input any) (any, bool) {
	value, ok := normalized(param.Type, input)
	if !ok && param.Type == "timestamp" {
		if text, isString := input.(string); isString {
			value, ok = ParseLocalTimestamp(text, "")
		}
	}
	if !ok || param.Type == "stringList" {
		return nil, false
	}
	if len(param.Enum) > 0 && !slices.ContainsFunc(param.Enum, func(item any) bool {
		candidate, valid := normalized(param.Type, item)
		return valid && compare(param.Type, value, candidate) == 0
	}) {
		return nil, false
	}
	if param.Min != nil {
		candidate, valid := normalized(param.Type, param.Min)
		if !valid || compare(param.Type, value, candidate) < 0 {
			return nil, false
		}
	}
	if param.Max != nil {
		candidate, valid := normalized(param.Type, param.Max)
		if !valid || compare(param.Type, value, candidate) > 0 {
			return nil, false
		}
	}
	return canonicalParameter(param.Type, value), true
}

func declarationIssues(params []Parameter, constraints []Constraint, prefix string) []Issue {
	issues := []Issue{}
	byName := map[string]Parameter{}
	for i, param := range params {
		path := prefix + "/" + strconv.Itoa(i)
		if _, duplicate := byName[param.Name]; duplicate || param.Name == "" {
			issues = append(issues, issue(path+"/name", "参数名不能为空或重复"))
		}
		byName[param.Name] = param
		if !supportedType(param.Type) || param.Type == "stringList" {
			issues = append(issues, issue(path+"/type", "参数类型无效"))
			continue
		}
		for _, member := range param.Enum {
			if _, ok := normalized(param.Type, member); !ok {
				issues = append(issues, issue(path+"/enum", "参数枚举值与类型不匹配"))
				break
			}
		}
		min, minValid := normalized(param.Type, param.Min)
		max, maxValid := normalized(param.Type, param.Max)
		if (param.Min != nil || param.Max != nil) && !orderedType(param.Type) {
			issues = append(issues, issue(path, "该参数类型不能设置范围"))
		}
		if param.Min != nil && !minValid {
			issues = append(issues, issue(path+"/min", "参数最小值与类型不匹配"))
		}
		if param.Max != nil && !maxValid {
			issues = append(issues, issue(path+"/max", "参数最大值与类型不匹配"))
		}
		if minValid && maxValid && compare(param.Type, min, max) > 0 {
			issues = append(issues, issue(path, "参数最小值须小于或等于最大值"))
		}
		if param.Default != nil {
			if _, ok := parameterValue(param, param.Default); !ok {
				issues = append(issues, issue(path+"/default", "参数默认值不符合声明"))
			}
		}
	}
	for i, constraint := range constraints {
		left, leftOK := byName[constraint.Left]
		right, rightOK := byName[constraint.Right]
		if !leftOK || !rightOK || left.Type != right.Type || !orderedType(left.Type) || constraint.Operator != "lt" || constraint.Left == constraint.Right {
			issues = append(issues, issue(fmt.Sprintf("/parameterConstraints/%d", i), "参数约束须对两个同类型且可比较的参数使用严格小于"))
		}
	}
	return issues
}

func ValidateParameters(declarations []Parameter, constraints []Constraint) []Issue {
	return declarationIssues(declarations, constraints, "/parameters")
}

func NormalizeParams(declarations []Parameter, constraints []Constraint, params map[string]any) (map[string]any, error) {
	if issues := ValidateParameters(declarations, constraints); len(issues) != 0 {
		return nil, invalidConfig(issues)
	}
	result := map[string]any{}
	known := make(map[string]Parameter, len(declarations))
	for _, param := range declarations {
		known[param.Name] = param
		value, present := params[param.Name]
		if !present {
			value = param.Default
			if value == nil {
				if param.Required {
					return nil, parameterError(param.Name, "缺少必填参数 "+param.Name)
				}
				continue
			}
		}
		canonical, valid := parameterValue(param, value)
		if !valid {
			return nil, parameterError(param.Name, "参数 "+param.Name+" 的值不符合声明")
		}
		result[param.Name] = canonical
	}
	for name := range params {
		if _, ok := known[name]; !ok {
			return nil, parameterError(name, "未知参数 "+name)
		}
	}
	for _, constraint := range constraints {
		left, leftOK := result[constraint.Left]
		right, rightOK := result[constraint.Right]
		if leftOK && rightOK && compare(known[constraint.Left].Type, left, right) >= 0 {
			return nil, parameterError(constraint.Right, constraint.Left+" 必须早于或小于 "+constraint.Right)
		}
	}
	return result, nil
}

func parameterError(name, message string) *Error {
	return &Error{Code: "INVALID_PARAMETERS", Message: message, Field: "params." + name}
}
