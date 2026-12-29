package platform

import (
	"errors"
	"fmt"
	"strings"
)

// 本文件解析 cases / default 的取值，以及条件比较值中的字段引用。
//
// 规则文案常把固定文字与算出的数值写在一起，例如「销售毛利率↓{降幅}%」。早先只识别整段的「{字段}」，其余写法原样输出，
// 报告里出现未替换的占位符；条件的比较值写成「{字段}」时则被当作文字比较，永远不成立。两处都不报错，因此统一在这里解析，
// 无法识别的引用一律报错。

// casePart 是取值中的一段：固定文字、字段引用或算式，三者取一。
type casePart struct {
	text  string
	field string
	node  mcpExprNode
}

// parseCaseValue 把取值拆成固定文字与花括号引用。不含花括号的取值返回 nil，按固定值处理。
// 花括号内先按字段名识别，其次按算式编译，因此「{round({增量} / 10000, 0)}万元」也能直接使用。
func parseCaseValue(value any, resolve func(string) (string, bool)) ([]casePart, error) {
	s, ok := value.(string)
	if !ok || !strings.Contains(s, "{") {
		return nil, nil
	}
	if trimmed := strings.TrimSpace(s); strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
		// 首尾空白只在整段都是引用时忽略，与原有的整段引用写法一致。
		s = trimmed
	}
	var parts []casePart
	fixed := ""
	for s != "" {
		open := strings.Index(s, "{")
		if open < 0 {
			parts, fixed = append(parts, casePart{text: s}), fixed+s
			break
		}
		if open > 0 {
			parts, fixed = append(parts, casePart{text: s[:open]}), fixed+s[:open]
		}
		end := closingBrace(s[open:])
		if end < 0 {
			return nil, fmt.Errorf("取值 %q 的花括号没有成对", value)
		}
		part, err := parseCaseRef(s[open+1:open+end], resolve)
		if err != nil {
			return nil, err
		}
		parts, s = append(parts, part), s[open+end+1:]
	}
	// 「-{降幅}」拼出来的是文字而不是负数，后续无法参与计算，要求写成算式。
	if len(parts) == 2 && fixed != "" && strings.Trim(fixed, "0123456789.+- ") == "" {
		return nil, fmt.Errorf("取值 %q 拼接后仍是数字，应写成算式，例如 {-1 * {字段}}", value)
	}
	return parts, nil
}

// closingBrace 返回与首个「{」配对的「}」的位置，没有配对时返回 -1。
func closingBrace(s string) int {
	depth := 0
	for i, r := range s {
		switch r {
		case '{':
			depth++
		case '}':
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return -1
}

// parseCaseRef 识别花括号内的字段或算式。
func parseCaseRef(ref string, resolve func(string) (string, bool)) (casePart, error) {
	name := strings.TrimSpace(ref)
	if field, ok := resolve(name); ok && name != "" {
		return casePart{field: field}, nil
	}
	if !strings.Contains(name, "{") {
		return casePart{}, fmt.Errorf("unknown field {%s}", name)
	}
	node, _, err := compileMCPExpr(name, resolve)
	if err != nil {
		return casePart{}, fmt.Errorf("取值中的算式 %q：%w", truncateRunes(name, 120), err)
	}
	return casePart{node: node}, nil
}

// conditionRef 识别写成「{字段}」的比较值，返回所引用的字段；普通比较值返回空串。
// 引用不存在的字段、或用在不支持字段比较的运算符上时报错，避免条件被当作文字比较而永远不成立。
func conditionRef(op string, value any, resolve func(string) (string, bool)) (string, error) {
	list, many := value.([]any)
	if !many {
		list = []any{value}
	}
	for _, item := range list {
		s, ok := item.(string)
		if s = strings.TrimSpace(s); !ok || !strings.HasPrefix(s, "{") || closingBrace(s) != len(s)-1 {
			continue
		}
		switch op {
		case "is_null", "is_not_null":
			return "", nil
		case "eq", "ne", "gt", "gte", "lt", "lte":
			if many {
				return "", fmt.Errorf("运算符 %s 的比较值不能是列表", op)
			}
		default:
			return "", fmt.Errorf("运算符 %s 的比较值不能引用字段 %s", op, s)
		}
		name := strings.TrimSpace(s[1 : len(s)-1])
		if field, ok := resolve(name); ok && name != "" {
			return field, nil
		}
		if strings.Contains(name, "{") {
			return "", errors.New("比较值是算式时，请把整个条件写成 expr，例如 {\"expr\":\"{当期} > {同期} * 2\"}")
		}
		return "", fmt.Errorf("unknown field %s", s)
	}
	return "", nil
}
