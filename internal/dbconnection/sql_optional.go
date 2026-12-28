package dbconnection

import (
	"fmt"
	"slices"
	"strings"
)

// hasAnyCall 是平台提供的多值匹配写法，执行前展开为数据库自带的函数。
const hasAnyCall = "HAS_ANY"

// sqlBlock 是一段可选条件在词法单元中的范围 [start, end)，不含方括号。
type sqlBlock struct{ start, end int }

// optionalBlocks 找出 [[AND …]] 与 [[OR …]] 并去掉外层方括号。要求以 AND 或 OR 开头，
// 因此不会与 StarRocks 的数组写法混淆，整段去掉后前后语句仍然完整。
func optionalBlocks(tokens []sqlToken) ([]sqlToken, []sqlBlock, error) {
	q := &SQLText{tokens: tokens}
	var out []sqlToken
	var blocks []sqlBlock
	for i := 0; i < len(tokens); i++ {
		if !q.punct(i, "[") || !q.punct(i+1, "[") || !q.word(i+2, "AND", "OR") {
			out = append(out, tokens[i])
			continue
		}
		start, brackets, parens, params := len(out), 2, 0, false
		j := i + 2
		for ; j < len(tokens) && brackets > 0; j++ {
			switch {
			case q.punct(j, "[") && q.punct(j+1, "[") && q.word(j+2, "AND", "OR"):
				return nil, nil, sqlErrorf("可选条件 [[ ]] 不能嵌套")
			case q.punct(j, "["):
				brackets++
			case q.punct(j, "]"):
				brackets--
			case q.punct(j, "("):
				parens++
			case q.punct(j, ")"):
				if parens--; parens < 0 {
					return nil, nil, sqlErrorf("可选条件 [[ ]] 中的括号不成对")
				}
			case tokens[j].kind == sqlParam:
				params = true
			}
			if brackets >= 2 {
				out = append(out, tokens[j])
			}
		}
		if brackets > 0 || !q.punct(j-2, "]") || parens != 0 {
			return nil, nil, sqlErrorf("可选条件须写作 [[AND 条件]]，并成对填写括号")
		}
		if !params {
			return nil, nil, sqlErrorf("可选条件 [[ ]] 中需要至少一个 :参数名")
		}
		blocks = append(blocks, sqlBlock{start, len(out)})
		i = j - 1
	}
	return out, blocks, nil
}

// OptionalParameter 判断参数是否只出现在可选条件中，这样的参数可以不传。
func (q *SQLText) OptionalParameter(name string) bool {
	found := false
	for i, t := range q.tokens {
		if t.kind != sqlParam || t.name != name {
			continue
		}
		if !slices.ContainsFunc(q.blocks, func(b sqlBlock) bool { return i >= b.start && i < b.end }) {
			return false
		}
		found = true
	}
	return found
}

// reduce 去掉缺少取值的可选条件，并对剩余语句重新执行全部检查，保证检查的就是实际执行的语句。
func (q *SQLText) reduce(values map[string]SQLValue) (*SQLText, error) {
	out := &SQLText{kind: q.kind}
	next := 0
	for _, b := range q.blocks {
		missing := slices.ContainsFunc(q.tokens[b.start:b.end], func(t sqlToken) bool {
			return t.kind == sqlParam && len(values[t.name].Values) == 0
		})
		if missing {
			out.tokens = append(out.tokens, q.tokens[next:b.start]...)
			next = b.end
		}
	}
	if next == 0 {
		return q, nil
	}
	out.tokens = append(out.tokens, q.tokens[next:]...)
	return out, out.check()
}

// hasAny 识别从 i 开始的 HAS_ANY(字段, :参数名)，返回参数与右括号的位置。
func (q *SQLText) hasAny(i int) (param, end int, ok bool) {
	if !q.word(i, hasAnyCall) || q.punct(i-1, ".") || !q.punct(i+1, "(") {
		return 0, 0, false
	}
	_, next := q.columnRef(i + 2)
	if next == i+2 || !q.punct(next, ",") || next+1 >= len(q.tokens) || q.tokens[next+1].kind != sqlParam || !q.punct(next+2, ")") {
		return 0, 0, false
	}
	return next + 1, next + 2, true
}

// multiValueSeparators 是多值字段常见的分隔符号，比较前统一为英文逗号。
var multiValueSeparators = []string{"，", "、", "；", ";", "|"}

// expandAny 将多值匹配展开为数据库可执行的条件。字段内容先统一分隔符，并去掉 JSON 数组的括号与引号，
// 再在两侧补逗号按完整的值比较，避免“冰箱”命中“冰箱冷柜”。取值仍全部经绑定传入。
func (q *SQLText) expandAny(start, end int, value SQLValue, index int) (string, []any, error) {
	var column strings.Builder
	for _, t := range q.tokens[start:end] {
		column.WriteString(t.text)
	}
	text := column.String()
	for _, s := range multiValueSeparators {
		text = "REPLACE(" + text + ", '" + s + "', ',')"
	}
	for _, s := range []string{"[", "]", `"`} {
		text = "REPLACE(" + text + ", '" + s + "', '')"
	}
	text = "TRIM(REPLACE(REPLACE(" + text + ", ', ', ','), ' ,', ','))"
	if q.kind == "oracle" {
		text = "',' || " + text + " || ','"
	} else {
		text = "CONCAT(',', " + text + ", ',')"
	}
	var parts []string
	var args []any
	for _, v := range value.Values {
		// 取值按同样的规则拆分，字段中不会保留这些符号。
		for _, item := range strings.FieldsFunc(fmt.Sprint(v), func(r rune) bool { return strings.ContainsRune("，、；;|,", r) }) {
			item = strings.TrimSpace(strings.NewReplacer("[", "", "]", "", `"`, "").Replace(item))
			if item == "" {
				continue
			}
			mark, arg, err := q.bind("string", ","+item+",", index+len(args))
			if err != nil {
				return "", nil, sqlErrorf("多值匹配的取值无效")
			}
			parts, args = append(parts, "INSTR("+text+", "+mark+") > 0"), append(args, arg)
		}
	}
	if len(parts) == 0 {
		return "(1 = 0)", nil, nil
	}
	if len(parts) > maxSQLListValues {
		return "", nil, sqlErrorf("多值匹配的取值过多，最多 %d 个", maxSQLListValues)
	}
	return "(" + strings.Join(parts, " OR ") + ")", args, nil
}
