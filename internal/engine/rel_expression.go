package engine

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// relToken 只接受标量语法。双引号标识字段，单引号表示文本，转义使用两个相同引号。
var relToken = regexp.MustCompile("^(?:[\\p{L}_][\\p{L}\\p{N}_.$]*|[0-9]+(?:\\.[0-9]+)?|'(?:[^']|'')*'|\"(?:[^\"]|\"\")*\"|<>|!=|<=|>=|\\|\\||[=<>(),+*/%\\-])")

type relParser struct {
	tokens     []string
	pos, depth int
	cols       relSchema
	err        error
}
type relExpr struct {
	op, kind string
	literal  any
	index    int
	args     []*relExpr
}

// newRelParser 限制词元数和长度，拒绝注释、多语句、子查询文本和未闭合字面量。
func newRelParser(text string, cols []RelColumn) *relParser {
	p := &relParser{cols: cols}
	for text = strings.TrimSpace(text); text != ""; text = strings.TrimSpace(text) {
		tok := relToken.FindString(text)
		if tok == "" || len(tok) > 2048 || len(p.tokens) >= 512 {
			p.err = errors.New("表达式存在无效字符、过长或引号不匹配")
			break
		}
		p.tokens = append(p.tokens, tok)
		text = text[len(tok):]
	}
	return p
}

// peek 关键字不区分大小写，字段引用始终保留原文。
func (p *relParser) peek() string {
	if p.pos >= len(p.tokens) {
		return ""
	}
	return strings.ToLower(p.tokens[p.pos])
}

// pop 保留错误位置，不重复消费输入。
func (p *relParser) pop() string {
	if p.pos >= len(p.tokens) {
		p.fail("表达式不完整")
		return ""
	}
	v := p.tokens[p.pos]
	p.pos++
	return v
}

// eat 只消费期望的关键字或分隔符。
func (p *relParser) eat(token string) bool {
	if p.peek() != token {
		return false
	}
	p.pos++
	return true
}

// require 对必需的闭合标志提供可定位错误。
func (p *relParser) require(token string) {
	if !p.eat(token) {
		p.fail("缺少 " + token)
	}
}

// fail 保留第一个故障，错误中不回显数据值。
func (p *relParser) fail(msg string) {
	if p.err == nil {
		p.err = fmt.Errorf("词元 %d，%s", p.pos+1, msg)
	}
}

// done 必须完整消费表达式，防止部分解析后继续运行。
func (p *relParser) done() error {
	if p.peek() != "" {
		p.fail("未识别的表达式尾部")
	}
	return p.err
}

// relIdent 还原显式引用的字段名称。
func relIdent(v string) string {
	if len(v) > 1 && v[0] == '"' {
		return strings.ReplaceAll(v[1:len(v)-1], "\"\"", "\"")
	}
	return v
}

// relLiteral 生成不依赖行内容的常量节点。
func relLiteral(v any, k string) *relExpr { return &relExpr{op: "literal", kind: k, literal: v} }

// relField 预绑定列的位置，后续每行不再查找名称。
func relField(i int, c RelColumn) *relExpr { return &relExpr{op: "field", index: i, kind: c.Type} }

// expr 按 SQL 的 NOT、AND、OR 与算术优先级建立有限表达式树。
func (p *relParser) expr(minimum int) *relExpr {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > 40 || p.err != nil {
		p.fail("表达式嵌套超过 40 层")
		return relLiteral(nil, "null")
	}
	x := p.atom()
	for p.err == nil {
		op := p.peek()
		prec := 0
		switch op {
		case "or":
			prec = 1
		case "and":
			prec = 2
		case "=", "!=", "<>", ">", ">=", "<", "<=", "is", "between", "in", "like", "ilike", "not":
			prec = 3
		case "||":
			prec = 4
		case "+", "-":
			prec = 5
		case "*", "/", "%":
			prec = 6
		}
		if prec < minimum || prec == 0 {
			break
		}
		p.pos++
		neg := op == "not"
		if neg {
			op = strings.ToLower(p.pop())
			if !slices.Contains([]string{"in", "between", "like", "ilike"}, op) {
				p.fail("NOT 后须为 IN、BETWEEN 或 LIKE")
				break
			}
		}
		switch op {
		case "is":
			neg = p.eat("not")
			if p.eat("distinct") {
				p.require("from")
				x = p.call("different", x, p.expr(4))
			} else if p.eat("null") {
				x = p.call("isnull", x)
			} else if p.eat("unknown") {
				if x.kind != "boolean" && x.kind != "null" {
					p.fail("IS UNKNOWN 需要布尔表达式")
				}
				x = p.call("isnull", x)
			} else if p.eat("true") {
				x = p.call("different", x, relLiteral(true, "boolean"))
				neg = !neg
			} else if p.eat("false") {
				x = p.call("different", x, relLiteral(false, "boolean"))
				neg = !neg
			} else {
				p.fail("IS 后缺少 NULL、UNKNOWN、TRUE、FALSE 或 DISTINCT FROM")
			}
		case "between":
			a := p.expr(4)
			p.require("and")
			b := p.expr(4)
			x = p.call("between", x, a, b)
		case "in":
			p.require("(")
			args := []*relExpr{x}
			for p.err == nil {
				args = append(args, p.expr(1))
				if !p.eat(",") {
					break
				}
			}
			p.require(")")
			x = p.call("in", args...)
		default:
			x = p.call(op, x, p.expr(prec+1))
		}
		if neg {
			x = p.call("not", x)
		}
	}
	return x
}

// atom 解析常量、列、函数、条件和显式类型转换。拒绝未知函数及未绑定的字段。
func (p *relParser) atom() *relExpr {
	switch {
	case p.eat("("):
		v := p.expr(1)
		p.require(")")
		return v
	case p.eat("-"):
		return p.call("neg", p.expr(7))
	case p.eat("+"):
		return p.call("pos", p.expr(7))
	case p.eat("not"):
		return p.call("not", p.expr(3))
	case p.eat("null"):
		return relLiteral(nil, "null")
	case p.eat("true"):
		return relLiteral(true, "boolean")
	case p.eat("false"):
		return relLiteral(false, "boolean")
	case p.eat("case"):
		var base *relExpr
		if p.peek() != "when" {
			base = p.expr(1)
		}
		var args []*relExpr
		for p.err == nil && p.eat("when") {
			w := p.expr(1)
			if base != nil {
				w = p.call("=", base, w)
			}
			p.require("then")
			args = append(args, w, p.expr(1))
		}
		alt := relLiteral(nil, "null")
		if p.eat("else") {
			alt = p.expr(1)
		}
		p.require("end")
		return p.call("case", append(args, alt)...)
	}
	token := p.pop()
	if token == "" {
		return relLiteral(nil, "null")
	}
	if token[0] == '\'' {
		return relLiteral(strings.ReplaceAll(token[1:len(token)-1], "''", "'"), "string")
	}
	if token[0] >= '0' && token[0] <= '9' {
		v := decimalOperand(token)
		if v == nil {
			p.fail("十进制数无效")
		}
		return relLiteral(v, "decimal")
	}
	if p.eat("(") {
		name := strings.ToLower(token)
		if name == "cast" {
			arg := p.expr(1)
			p.require("as")
			typ := strings.ToLower(p.pop())
			p.require(")")
			return p.call("cast_"+typ, arg)
		}
		var args []*relExpr
		if !p.eat(")") {
			for p.err == nil {
				args = append(args, p.expr(1))
				if !p.eat(",") {
					break
				}
			}
			p.require(")")
		}
		return p.call(name, args...)
	}
	i, e := p.cols.index(relIdent(token))
	if e != nil {
		p.fail(e.Error())
		return relLiteral(nil, "null")
	}
	return relField(i, p.cols[i])
}

// call 同时核对函数签名与输出类型，死分支和空输入也不能绕过授权检查。
func (p *relParser) call(op string, args ...*relExpr) *relExpr {
	x := &relExpr{op: op, args: args}
	if p.err != nil {
		return x
	}
	n := len(args)
	lo, hi := 1, 1
	switch op {
	case "and", "or", "=", "!=", "<>", ">", ">=", "<", "<=", "different", "like", "ilike", "||", "+", "-", "*", "/", "%", "nullif", "mod", "power", "left", "right", "date_trunc", "datediff", "json_value", "contains", "starts_with", "ends_with":
		lo, hi = 2, 2
	case "between", "if", "replace", "date_add", "split_part":
		lo, hi = 3, 3
	case "in":
		lo, hi = 2, 501 // 字段与最多 500 个标准化后的清单成员。
	case "greatest", "least", "concat_ws":
		lo, hi = 2, 128
	case "case":
		lo, hi = 3, 129
	case "concat", "coalesce":
		hi = 128
	case "round", "trunc":
		hi = 2
	case "substr", "substring":
		lo, hi = 2, 3
	}
	if n < lo || n > hi {
		p.fail("函数 " + op + " 参数数目不符")
		return x
	}
	if op == "if" {
		op = "case"
		x.op = op
	}
	require := func(i int, kind string) {
		k := args[i].kind
		if k != "null" && k != kind && !(kind == "decimal" && relNumber(k)) {
			p.fail(op + " 输入类型不符")
		}
	}
	unify := func(k string) {
		x.kind = commonType(x.kind, k)
		if x.kind == "" {
			p.fail(op + " 的输入类型不兼容，请显式转换")
		}
	}
	x.kind = "null"
	switch op {
	case "isnull":
		x.kind = "boolean"
	case "and", "or", "not":
		for i := range args {
			require(i, "boolean")
		}
		x.kind = "boolean"
	case "=", "!=", "<>", ">", ">=", "<", "<=", "in", "between", "different", "nullif", "coalesce", "greatest", "least":
		for _, a := range args {
			unify(a.kind)
		}
		if op == "nullif" {
			x.kind = args[0].kind
		} else if op != "coalesce" && op != "greatest" && op != "least" {
			x.kind = "boolean"
		}
	case "like", "ilike", "contains", "starts_with", "ends_with":
		require(0, "string")
		require(1, "string")
		x.kind = "boolean"
	case "case":
		if n%2 == 0 {
			p.fail("CASE 缺少分支")
			return x
		}
		for i := 0; i < n-1; i += 2 {
			require(i, "boolean")
			unify(args[i+1].kind)
		}
		unify(args[n-1].kind)
	case "+", "-", "*", "/", "%", "mod", "power", "neg", "pos", "abs", "floor", "ceil", "ceiling", "round", "trunc", "sign", "sqrt":
		for i := range args {
			require(i, "decimal")
		}
		x.kind = "decimal"
	case "cast_integer", "cast_int":
		x.kind = "integer"
	case "cast_decimal", "cast_numeric":
		x.kind = "decimal"
	case "cast_boolean", "cast_bool":
		x.kind = "boolean"
	case "cast_date":
		x.kind = "date"
	case "cast_timestamp":
		x.kind = "timestamp"
	case "cast_string", "cast_text", "cast_varchar", "concat", "concat_ws", "||":
		x.kind = "string"
	case "length", "char_length", "octet_length":
		require(0, "string")
		x.kind = "integer"
	case "lower", "upper", "trim", "ltrim", "rtrim", "replace", "substr", "substring", "left", "right", "split_part", "json_value":
		require(0, "string")
		x.kind = "string"
		for i := 1; i < n; i++ {
			if op == "replace" || op == "split_part" && i == 1 || op == "json_value" {
				require(i, "string")
			} else {
				require(i, "decimal")
			}
		}
	case "year", "month", "day", "quarter", "weekday", "datediff":
		x.kind = "integer"
	case "date_trunc", "date_add":
		require(0, "string")
		if op == "date_add" {
			require(1, "decimal")
		}
		x.kind = "date"
	default:
		p.fail("未知标量函数 " + op)
	}
	return x
}

// relParseExpr 显式 AS 是计算列的稳定名称，裸字段沿用原列身份。
func relParseExpr(text string, cols []RelColumn, alias bool) (*relExpr, string, error) {
	p := newRelParser(text, cols)
	v := p.expr(1)
	name := ""
	if alias && p.eat("as") {
		name = relIdent(p.pop())
	}
	return v, name, p.done()
}
