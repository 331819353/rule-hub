package engine

import (
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/datafusion"
)

// 本文件把标量表达式树编译为 SQL。只收录能逐值复现的运算，其余返回「暂不支持」。

// dfCast、dfText 与 dfDecimal 沿用共用层的写法。
func dfCast(sql string, d dfDigits) string          { return datafusion.Cast(sql, d) }
func dfText(s string) string                        { return datafusion.Text(s) }
func dfDecimal(n *big.Rat) (string, dfDigits, bool) { return datafusion.Decimal(n) }

// number 取出数值部分，交给共用层运算。
func (v dfValue) number() datafusion.Number {
	return datafusion.Number{SQL: v.sql, Den: v.den, N: v.n, D: v.d}
}

// with 换成新的数值部分，类型与出错条件不变。
func (v dfValue) with(n datafusion.Number) dfValue {
	v.sql, v.den, v.n, v.d = n.SQL, n.Den, n.N, n.D
	return v
}

// dfAny 合并两个出错条件。
func dfAny(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return "(" + a + " OR " + b + ")"
}

// dfBool 返回可用于条件位置的文本，无类型空值按未知处理。
func dfBool(v dfValue) string {
	if v.kind == "null" {
		return "CAST(NULL AS BOOLEAN)"
	}
	return v.sql
}

// dfNumber 把无类型空值视为数值空值，其他类型不允许进入算术。
func dfNumber(v dfValue) (dfValue, error) {
	if v.kind == "null" {
		n := dfDigits{I: 1, S: 0}
		return dfValue{kind: "decimal", sql: "CAST(NULL AS " + n.SQL() + ")", n: n, fail: v.fail}, nil
	}
	if !relNumber(v.kind) {
		return v, dfNo("%s 参与数值运算", v.kind)
	}
	return v, nil
}

// dfPair 统一两个操作数的写法，供比较、NULLIF 与 IS DISTINCT FROM 使用。
func dfPair(a, b dfValue) (string, string, error) {
	if a.opaque || b.opaque {
		return dfInstant(a.sql), dfInstant(b.sql), nil
	}
	if relNumber(a.kind) || relNumber(b.kind) {
		a, err := dfNumber(a)
		if err != nil {
			return "", "", err
		}
		if b, err = dfNumber(b); err != nil {
			return "", "", err
		}
		left, right, err := datafusion.Align(a.number(), b.number())
		if err != nil {
			return "rh_key(" + dfRat(a) + ")", "rh_key(" + dfRat(b) + ")", nil
		}
		return left, right, nil
	}
	return a.sql, b.sql, nil
}

// dfUnify 把多个分支统一为同一类型和小数位；任一分支带分母时，其余分支以 1 作分母。
func dfUnify(kind string, vs []dfValue) ([]dfValue, error) {
	out := slices.Clone(vs)
	if !relNumber(kind) {
		return out, nil
	}
	numbers := make([]datafusion.Number, len(out))
	for i, v := range out {
		v, err := dfNumber(v)
		if err != nil {
			return nil, err
		}
		out[i], numbers[i] = v, v.number()
	}
	numbers, err := datafusion.Unify(numbers)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i] = out[i].with(numbers[i])
	}
	return out, nil
}

// expr 编译一个表达式。prefix 为列所在表的别名前缀。
// fail 记录该行会不会触发除零，并遵守原有的短路规则：没有求值的分支不报错。
func (c *dfCompiler) expr(x *relExpr, cols []dfColumn, prefix string) (dfValue, error) {
	switch x.op {
	case "field":
		f := cols[x.index]
		i := x.index
		if prefix == "join" {
			if i < c.joinAt {
				prefix = "l."
			} else {
				prefix = "r."
				i -= c.joinAt
			}
		}
		v := dfValue{kind: f.Type, sql: prefix + "c" + strconv.Itoa(i), n: f.n, d: f.d, opaque: f.opaque}
		if f.ratio {
			v.den = prefix + "d" + strconv.Itoa(i)
		}
		return v, nil
	case "literal":
		return dfLiteral(x)
	}
	args := make([]dfValue, len(x.args))
	for i, a := range x.args {
		v, err := c.expr(a, cols, prefix)
		if err != nil {
			return v, err
		}
		args[i] = v
	}
	out, err := dfApply(x, args)
	if err != nil {
		return out, err
	}
	if len(out.sql)+len(out.den)+len(out.fail) > datafusion.MaxSQL {
		return out, dfNo("表达式展开过长")
	}
	return out, nil
}

// dfLiteral 编译常量。数值写成带类型的文本，避免先按浮点解析而失真。
func dfLiteral(x *relExpr) (dfValue, error) {
	switch v := x.literal.(type) {
	case nil:
		if x.kind == "null" {
			return dfValue{kind: "null", sql: "NULL"}, nil
		}
	case bool:
		return dfValue{kind: "boolean", sql: strings.ToUpper(strconv.FormatBool(v))}, nil
	case relTimestamp:
		return dfValue{kind: x.kind, sql: dfText(v.String()), opaque: true}, nil
	case string:
		return dfValue{kind: x.kind, sql: dfText(v)}, nil
	case *big.Rat:
		if text, n, ok := dfDecimal(v); ok && n.Fits() {
			return dfValue{kind: x.kind, sql: dfCast("'"+text+"'", n), n: n}, nil
		}
	}
	return dfValue{}, dfNo("%s 常量", x.kind)
}

// dfApply 编译一次运算。
func dfApply(x *relExpr, args []dfValue) (dfValue, error) {
	out := dfValue{kind: x.kind}
	// 一般运算会依次求出全部参数，任一参数出错即报错；短路运算在各自分支中覆盖。
	for _, a := range args {
		out.fail = dfAny(out.fail, a.fail)
	}
	switch x.op {
	case "isnull":
		out.sql = "(" + args[0].sql + " IS NULL)"
		return out, nil
	case "and", "or":
		a, b := dfBool(args[0]), dfBool(args[1])
		stop := "FALSE"
		if x.op == "or" {
			stop = "TRUE"
		}
		out.sql = "(" + a + " " + strings.ToUpper(x.op) + " " + b + ")"
		out.fail = args[0].fail
		if args[1].fail != "" {
			out.fail = dfAny(out.fail, "("+a+" IS NOT "+stop+" AND "+args[1].fail+")")
		}
		return out, nil
	case "not":
		out.sql = "(NOT " + dfBool(args[0]) + ")"
		return out, nil
	case "=", "!=", "<>", ">", ">=", "<", "<=":
		a, b, err := dfPair(args[0], args[1])
		if err != nil {
			return out, err
		}
		op := x.op
		if op == "!=" {
			op = "<>"
		}
		out.sql = "(" + a + " " + op + " " + b + ")"
		if args[0].kind == "null" || args[1].kind == "null" {
			out.sql = "CAST(NULL AS BOOLEAN)"
		}
		return out, nil
	case "different":
		// 空值与空值相同，空值与任何值不同。
		if args[0].kind == "null" || args[1].kind == "null" {
			out.sql = "((" + args[0].sql + " IS NULL) <> (" + args[1].sql + " IS NULL))"
			return out, nil
		}
		a, b, err := dfPair(args[0], args[1])
		out.sql = "((" + args[0].sql + " IS NULL) <> (" + args[1].sql + " IS NULL) OR COALESCE(" + a + " <> " + b + ", FALSE))"
		return out, err
	case "in", "between":
		return dfMember(x.op, out, args)
	case "nullif":
		first := args[0]
		first.fail = out.fail
		if args[1].kind == "null" || first.kind == "null" {
			return first, nil
		}
		a, b, err := dfPair(args[0], args[1])
		if err != nil {
			return out, err
		}
		first.kind = x.kind
		first.sql = "CASE WHEN COALESCE(" + a + " = " + b + ", FALSE) THEN NULL ELSE " + first.sql + " END"
		return first, nil
	case "coalesce", "case":
		return dfChoose(x, args)
	case "neg", "pos", "abs", "+", "-", "*", "/":
		// 除以常量且倒数是有限小数（如 /100）时改为相乘，结果不必带分母，后续仍可求和。
		if n, ok := x.args[len(x.args)-1].literal.(*big.Rat); ok && x.op == "/" && n.Sign() != 0 {
			if text, digits, ok := dfDecimal(new(big.Rat).Inv(n)); ok {
				return dfMath("*", out, []dfValue{args[0], {kind: "decimal", sql: dfCast("'"+text+"'", digits), n: digits}})
			}
		}
		return dfMath(x.op, out, args)
	case "cast_decimal", "cast_numeric", "cast_integer", "cast_int":
		a := args[0]
		if a.kind == "integer" || x.kind == "decimal" && a.kind == "decimal" {
			a.kind = x.kind
			return a, nil
		}
	}
	return dfExtended(x, out, args)
}

// dfMember 编译 IN 与 BETWEEN。按顺序记录可能的错误，已能确定结论时跳过后续的错误。
func dfMember(op string, out dfValue, args []dfValue) (dfValue, error) {
	out.fail = args[0].fail
	stop := "TRUE"
	if op == "between" {
		stop = "FALSE"
	}
	compare := func(sign string, b dfValue) (string, error) {
		if args[0].kind == "null" || b.kind == "null" {
			return "CAST(NULL AS BOOLEAN)", nil
		}
		x, y, err := dfPair(args[0], b)
		return "(" + x + " " + sign + " " + y + ")", err
	}
	var parts []string
	for i, b := range args[1:] {
		sign := "="
		if op == "between" {
			sign = []string{">=", "<="}[i]
		}
		text, err := compare(sign, b)
		if err != nil {
			return out, err
		}
		if b.fail != "" {
			fail := b.fail
			if len(parts) > 0 {
				join := " OR "
				if op == "between" {
					join = " AND "
				}
				fail = "((" + strings.Join(parts, join) + ") IS NOT " + stop + " AND " + fail + ")"
			}
			out.fail = dfAny(out.fail, fail)
			if len(out.fail) > datafusion.MaxSQL {
				return out, dfNo("成员表达式过长")
			}
		}
		parts = append(parts, text)
	}
	// 清单至多 500 项。按二分合并，避免逐层嵌套过深。
	joiner := " OR "
	if op == "between" {
		joiner = " AND "
	}
	for len(parts) > 1 {
		var next []string
		for i := 0; i < len(parts); i += 2 {
			if i+1 == len(parts) {
				next = append(next, parts[i])
			} else {
				next = append(next, "("+parts[i]+joiner+parts[i+1]+")")
			}
		}
		parts = next
	}
	out.sql = parts[0]
	return out, nil
}

// dfChoose 编译 COALESCE 与 CASE。只有被选中的分支才会报错。
func dfChoose(x *relExpr, args []dfValue) (dfValue, error) {
	out := dfValue{kind: x.kind}
	if x.kind == "null" {
		return out, dfNo("无类型的条件结果")
	}
	var when []string
	values := args
	var conditions []dfValue
	if x.op == "case" {
		values = nil
		for i := 0; i+1 < len(args); i += 2 {
			conditions = append(conditions, args[i])
			when = append(when, dfBool(args[i]))
			values = append(values, args[i+1])
		}
		values = append(values, args[len(args)-1])
	} else {
		for _, a := range args[:len(args)-1] {
			when = append(when, "("+a.sql+" IS NOT NULL)")
		}
	}
	out.opaque = x.kind == "timestamp"
	values, err := dfUnify(x.kind, values)
	if err != nil {
		return out, err
	}
	pick := func(at func(dfValue) string) string {
		if len(when) == 0 {
			return at(values[0])
		}
		var b strings.Builder
		b.WriteString("CASE")
		for i, w := range when {
			fmt.Fprintf(&b, " WHEN %s THEN %s", w, at(values[i]))
		}
		b.WriteString(" ELSE " + at(values[len(values)-1]) + " END")
		return b.String()
	}
	out.sql = pick(func(v dfValue) string { return v.sql })
	out.n, out.d = values[0].n, values[0].d
	if values[0].den != "" {
		out.den = pick(func(v dfValue) string { return v.den })
	}
	fails := false
	for _, a := range args {
		fails = fails || a.fail != ""
	}
	if fails {
		var b strings.Builder
		b.WriteString("CASE")
		text := func(s string) string {
			if s == "" {
				return "FALSE"
			}
			return s
		}
		for i, w := range when {
			// CASE 先求条件，条件出错即报错；COALESCE 的条件就是取值本身。
			own := values[i].fail
			if conditions != nil {
				own = conditions[i].fail
			}
			if own != "" {
				b.WriteString(" WHEN " + own + " THEN TRUE")
			}
			branch := "FALSE"
			if conditions != nil {
				branch = text(values[i].fail)
			}
			b.WriteString(" WHEN " + w + " THEN " + branch)
		}
		b.WriteString(" ELSE " + text(values[len(values)-1].fail) + " END")
		out.fail = "(" + b.String() + ")"
	}
	return out, nil
}

// dfMath 编译四则运算。除法只交换分子分母，永远不在引擎内执行。
func dfMath(op string, out dfValue, args []dfValue) (dfValue, error) {
	a, err := dfNumber(args[0])
	if err != nil {
		return out, err
	}
	x := a.number()
	if len(args) == 1 {
		switch op {
		case "neg":
			x = x.Negate()
		case "abs":
			x = x.Abs()
		}
		return out.with(x), nil
	}
	b, err := dfNumber(args[1])
	if err != nil {
		return out, err
	}
	switch op {
	case "+", "-":
		x, err = x.Add(op, b.number())
	case "*":
		x, err = x.Times(b.number())
	default:
		x, err = x.Over(b.number())
		// 任一操作数为空时结果为空，不报除零。
		out.fail = dfAny(out.fail, "("+a.sql+" IS NOT NULL AND COALESCE("+b.sql+" = 0, FALSE))")
	}
	if err != nil && (a.den != "" || b.den != "") {
		return dfSplit(out, dfScalar(op, dfRat(a), dfRat(b))), nil
	}
	return out.with(x), err
}
