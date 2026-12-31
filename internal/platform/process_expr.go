package platform

import (
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"rulehub/internal/datafusion"
)

// 本文件把筛选条件与公式翻译为引擎表达式，规则逐条对应 matchMCPFilter 与 mcpExprNode.eval。

// cellTraits 是一列可能出现的取值类型，按输入的全部取值推出，筛选之后仍是上界。
type cellTraits struct{ number, text, loop bool }

// traits 推算一列的取值类型。
func (c *processCompiler) traits(cell *processCell) (out cellTraits, err error) {
	switch cell.form {
	case cellInput, cellLiteral:
		col, err := c.scanned(cell)
		if err != nil {
			return out, err
		}
		return cellTraits{col.number, col.text, col.loop}, nil
	case cellNumber, cellCount:
		return cellTraits{number: true}, nil
	case cellPhrase:
		return cellTraits{text: true}, nil
	}
	for _, part := range cell.parts {
		t, err := c.traits(part)
		if err != nil {
			return out, err
		}
		out = cellTraits{out.number || t.number, out.text || t.text, out.loop || t.loop}
	}
	return out, nil
}

// scanned 返回输入字段或写明取值的概况。
func (c *processCompiler) scanned(cell *processCell) (*processColumn, error) {
	if cell.form == cellLiteral {
		return constantCell(cell.value)
	}
	col := c.tables[cell.table].column(cell.field)
	if col.odd != "" {
		return nil, datafusion.No("%s", col.odd)
	}
	return col, nil
}

// noNumber 是空数值。
func noNumber() datafusion.Number {
	d := datafusion.Digits{I: 1}
	return datafusion.Number{SQL: datafusion.Cast("NULL", d), N: d}
}

// number 返回一列的数值，不能解析为数值的取值为空。
func (c *processCompiler) number(cell *processCell) (datafusion.Number, error) {
	switch cell.form {
	case cellNumber:
		return datafusion.Number{SQL: cell.sql, N: cell.digits}, nil
	case cellCount:
		return datafusion.Number{SQL: datafusion.Cast(cell.sql, cell.digits), N: cell.digits}, nil
	case cellCase:
		var list []datafusion.Number
		for _, part := range cell.parts {
			n, err := c.number(part)
			if err != nil {
				return n, err
			}
			list = append(list, n)
		}
		// 最值、错位与基期可能没有取到任何一行，此时 hit 为空，结果也须为空，不能落到默认分支。
		return choose(list, func(i int) string { return cell.hit + " = " + strconv.Itoa(i) }, true)
	case cellPhrase:
		return noNumber(), nil
	}
	col, err := c.scanned(cell)
	switch {
	case err != nil:
		return datafusion.Number{}, err
	case !col.number:
		return noNumber(), nil
	case !col.digits.Fits():
		return datafusion.Number{}, datafusion.No("输入数值超过 %d 位", datafusion.MaxDigits)
	case cell.form == cellLiteral:
		return datafusion.Constant(col.rational())
	}
	n := datafusion.Number{SQL: c.need(cell, codeNumber), N: col.digits}
	if col.unit != nil {
		den := col.unit.String()
		n.D = datafusion.Digits{I: len(den)}
		n.Den = datafusion.Cast(datafusion.Text(den), n.D)
	}
	return n, nil
}

// text 返回一列的某种文字写法。计算列通过 DataFusion 格式化，保证与六位小数的交付规则一致。
func (c *processCompiler) text(cell *processCell, kind byte) (string, error) {
	const none = "CAST(NULL AS VARCHAR)"
	switch cell.form {
	case cellNumber, cellCount:
		if kind == codeText || kind == codeOrder {
			return none, nil
		}
		num := "CAST(" + cell.sql + " AS VARCHAR)"
		if kind == codeKey {
			return "'num:' || rh_ratio(" + num + ",'1')", nil
		}
		text := "rh_scalar('display',make_array(" + num + "))"
		return text, nil
	case cellCase:
		out := "CASE " + cell.hit
		for i, part := range cell.parts {
			sql, err := c.text(part, kind)
			if err != nil {
				return "", err
			}
			out += " WHEN " + strconv.Itoa(i) + " THEN " + sql
		}
		return out + " END", nil
	case cellPhrase:
		// 拼接遇到空值时结果为空，与 value 的还原方式一致。
		var list []string
		for _, part := range cell.parts {
			sql, err := c.text(part, codeWhole)
			if err != nil {
				return "", err
			}
			list = append(list, sql)
		}
		out := "(" + strings.Join(list, " || ") + ")"
		switch kind {
		case codeKey:
			out = "('str:' || " + out + ")"
		case codeLower:
			out = "LOWER(" + out + ")"
		case codeTrim:
			out = "BTRIM(" + out + ", " + datafusion.Text(" \t\r\n") + ")"
		}
		return out, nil
	}
	col, err := c.scanned(cell)
	if err != nil {
		return "", err
	}
	if (kind == codeText || kind == codeOrder) && !col.text {
		return none, nil
	}
	if cell.form == cellLiteral {
		if text, ok := col.encode(cell.value, 0, kind); ok {
			return datafusion.Text(text), nil
		}
		return none, nil
	}
	return c.need(cell, kind), nil
}

// seconds 返回一列按时间解析的秒数。步骤算出的数值不是时间。
func (c *processCompiler) seconds(cell *processCell) (string, error) {
	const none = "CAST(NULL AS BIGINT)"
	switch cell.form {
	case cellInput:
		if _, err := c.scanned(cell); err != nil {
			return "", err
		}
		return c.need(cell, codeSecond), nil
	case cellLiteral:
		if at, ok := mcpExprTime(cell.value); ok {
			return "CAST(" + strconv.FormatInt(at.Unix(), 10) + " AS BIGINT)", nil
		}
	case cellCase:
		out := "CASE " + cell.hit
		for i, part := range cell.parts {
			sql, err := c.seconds(part)
			if err != nil {
				return "", err
			}
			out += " WHEN " + strconv.Itoa(i) + " THEN " + sql
		}
		return out + " END", nil
	}
	return none, nil
}

// keys 返回判断两个取值是否相同所用的列，与 canonicalKeyString 等价：数值相等即相同，文字须逐字相同，空值自成一类。
// 各列按空值相等比较；取值为空时各列都为空。
func (c *processCompiler) keys(cell *processCell) ([]string, error) {
	t, err := c.traits(cell)
	if err != nil {
		return nil, err
	}
	if t.loop {
		sql, err := c.text(cell, codeKey)
		return []string{sql}, err
	}
	var out []string
	if t.number || !t.text {
		n, err := c.number(cell)
		if err != nil {
			return nil, err
		}
		out = append(out, n.SQL)
	}
	if t.text {
		sql, err := c.text(cell, codeText)
		if err != nil {
			return nil, err
		}
		out = append(out, sql)
	}
	return out, nil
}

// pairKeys 返回关联两侧的键，各列一一对应且类型相同。
func (c *processCompiler) pairKeys(a, b *processCell) (left, right []string, err error) {
	x, err := c.traits(a)
	if err != nil {
		return nil, nil, err
	}
	y, err := c.traits(b)
	if err != nil {
		return nil, nil, err
	}
	pair := func(kind byte) error {
		l, err := c.text(a, kind)
		if err != nil {
			return err
		}
		r, err := c.text(b, kind)
		left, right = append(left, l), append(right, r)
		return err
	}
	if x.loop || y.loop {
		err = pair(codeKey)
		return left, right, err
	}
	if x.number || y.number || !x.text && !y.text {
		l, err := c.number(a)
		if err != nil {
			return nil, nil, err
		}
		r, err := c.number(b)
		if err != nil {
			return nil, nil, err
		}
		both := l.N.Union(r.N)
		if !both.Fits() {
			return nil, nil, datafusion.No("关联键超过 %d 位", datafusion.MaxDigits)
		}
		left, right = append(left, datafusion.Cast(l.SQL, both)), append(right, datafusion.Cast(r.SQL, both))
	}
	if x.text || y.text {
		if err := pair(codeText); err != nil {
			return nil, nil, err
		}
	}
	return left, right, nil
}

// present 判断取值不为空。空文本不算空。
func (c *processCompiler) present(cell *processCell) (string, error) {
	keys, err := c.keys(cell)
	if err != nil {
		return "", err
	}
	for i, k := range keys {
		keys[i] = k + " IS NOT NULL"
	}
	return "(" + strings.Join(keys, " OR ") + ")", nil
}

// blank 判断取值为空或为空文本，对应 is_null。只含空格的文本不算空。
func (c *processCompiler) blank(cell *processCell) (string, error) {
	present, err := c.present(cell)
	if err != nil {
		return "", err
	}
	t, err := c.traits(cell)
	if err != nil {
		return "", err
	}
	kind, empty := byte(codeText), ""
	if t.loop {
		kind, empty = codeKey, canonicalKeyString("")
	}
	if !t.text {
		return "(NOT " + present + ")", nil
	}
	sql, err := c.text(cell, kind)
	return "(NOT " + present + " OR COALESCE(" + sql + " = " + datafusion.Text(empty) + ", FALSE))", err
}

// conditions 合并各条件，结果只有真与假。
func (c *processCompiler) conditions(list []compiledCondition, any bool) (string, error) {
	parts := make([]string, len(list))
	for i, one := range list {
		var err error
		if one.expr != nil {
			var v processValue
			if v, err = c.expr(one.expr); err == nil {
				parts[i] = v.holds()
			}
		} else if one.ref != "" {
			parts[i], err = c.compareCells(c.lookup(one.field), one.op, c.lookup(one.ref))
		} else {
			parts[i], err = c.condition(c.lookup(one.field), one.op, one.value)
		}
		if err != nil {
			return "", err
		}
	}
	if any {
		return "(" + strings.Join(parts, " OR ") + ")", nil
	}
	return "(" + strings.Join(parts, " AND ") + ")", nil
}

// compareCells 比较同一行的两个字段，规则与 matchMCPFilter 取另一字段的值作比较时相同：两侧都是数值按数值比较，
// 否则按文字；eq、ne 把空值视为相同，比较大小时任一为空即不成立。
func (c *processCompiler) compareCells(a *processCell, op string, b *processCell) (string, error) {
	if op == "eq" || op == "ne" {
		left, right, err := c.pairKeys(a, b)
		if err != nil {
			return "", err
		}
		for i := range left {
			left[i] = "(" + left[i] + " IS NOT DISTINCT FROM " + right[i] + ")"
		}
		sql := "(" + strings.Join(left, " AND ") + ")"
		if op == "ne" {
			sql = "(NOT " + sql + ")"
		}
		return sql, nil
	}
	sign := map[string]string{"gt": ">", "gte": ">=", "lt": "<", "lte": "<="}[op]
	if sign == "" {
		return "", datafusion.No("条件 %s 不能引用字段", op)
	}
	x, err := c.number(a)
	if err != nil {
		return "", err
	}
	y, err := c.number(b)
	if err != nil {
		return "", err
	}
	l, r, err := datafusion.Align(x, y)
	if err != nil {
		return "", err
	}
	out := "(" + l + " " + sign + " " + r + ")"
	s, err := c.traits(a)
	if err != nil {
		return "", err
	}
	t, err := c.traits(b)
	if err != nil {
		return "", err
	}
	if s.text || t.text {
		// 两侧都没有数值时可按期间补零后的写法比较；含数值时须用全部取值的文字。
		kind := byte(codeWhole)
		if !s.number && !t.number {
			kind = codeOrder
		}
		if l, err = c.text(a, kind); err != nil {
			return "", err
		}
		if r, err = c.text(b, kind); err != nil {
			return "", err
		}
		out += ", (" + l + " " + sign + " " + r + ")"
	}
	return "COALESCE(" + out + ", FALSE)", nil
}

// condition 翻译一个字段条件，结果只有真与假。
func (c *processCompiler) condition(cell *processCell, op string, target any) (string, error) {
	sure := func(sql string) string { return "COALESCE(" + sql + ", FALSE)" }
	switch op {
	case "is_null":
		return c.blank(cell)
	case "is_not_null":
		sql, err := c.blank(cell)
		return "(NOT " + sql + ")", err
	case "eq", "ne":
		var sql string
		var err error
		if target == nil {
			sql, err = c.present(cell)
			sql = "(NOT " + sql + ")"
		} else {
			sql, err = c.equal(cell, target)
		}
		if op == "ne" {
			sql = "(NOT " + sql + ")"
		}
		return sql, err
	case "in", "not_in":
		var list []any
		switch x := target.(type) {
		case []any:
			list = x
		case string:
			for _, part := range strings.Split(x, ",") {
				list = append(list, strings.TrimSpace(part))
			}
		default:
			list = []any{target}
		}
		parts := []string{"FALSE"}
		for _, item := range list {
			if item == nil {
				continue
			}
			sql, err := c.equal(cell, item)
			if err != nil {
				return "", err
			}
			parts = append(parts, sql)
		}
		sql := "(" + strings.Join(parts, " OR ") + ")"
		if op == "not_in" {
			sql = "(NOT " + sql + ")"
		}
		return sql, nil
	case "gt", "gte", "lt", "lte":
		if target == nil {
			return "FALSE", nil
		}
		sql, err := c.compare(cell, map[string]string{"gt": ">", "gte": ">=", "lt": "<", "lte": "<="}[op], target)
		return sure(sql), err
	case "contains", "not_contains", "starts_with", "ends_with":
		if target == nil {
			if op == "not_contains" {
				present, err := c.present(cell)
				return "(NOT " + present + ")", err
			}
			return "FALSE", nil
		}
		if _, err := constantCell(target); err != nil {
			return "", err
		}
		text, err := c.text(cell, codeLower)
		if err != nil {
			return "", err
		}
		call := map[string]string{"starts_with": "STARTS_WITH", "ends_with": "ENDS_WITH"}[op]
		if call == "" {
			call = "CONTAINS"
		}
		sql := sure(call + "(" + text + ", " + datafusion.Text(strings.ToLower(fmt.Sprint(target))) + ")")
		if op == "not_contains" {
			sql = "(NOT " + sql + ")"
		}
		return sql, nil
	}
	return "", datafusion.No("条件 %s 未登记或不符合类型约束", op)
}

// equal 判断取值与给定的非空取值相同，空值为假。
func (c *processCompiler) equal(cell *processCell, target any) (string, error) {
	want, err := constantCell(target)
	if err != nil {
		return "", err
	}
	t, err := c.traits(cell)
	if err != nil {
		return "", err
	}
	if t.loop {
		sql, err := c.text(cell, codeKey)
		return "COALESCE(" + sql + " = " + datafusion.Text(canonicalKeyString(target)) + ", FALSE)", err
	}
	if x := want.rational(); x != nil {
		if !t.number {
			return "FALSE", nil
		}
		sql, err := c.against(cell, "=", x)
		return "COALESCE(" + sql + ", FALSE)", err
	}
	if !t.text {
		return "FALSE", nil
	}
	sql, err := c.text(cell, codeText)
	return "COALESCE(" + sql + " = " + datafusion.Text(fmt.Sprint(target)) + ", FALSE)", err
}

// against 比较一列的数值与常数。
func (c *processCompiler) against(cell *processCell, op string, x *big.Rat) (string, error) {
	n, err := c.number(cell)
	if err != nil {
		return "", err
	}
	want, err := datafusion.Constant(x)
	if err != nil {
		return "", err
	}
	a, b, err := datafusion.Align(n, want)
	return "(" + a + " " + op + " " + b + ")", err
}

// compare 比较大小。两边都是数值时按数值，否则按文字逐字节比较，与 compareMCPValues 一致。
func (c *processCompiler) compare(cell *processCell, op string, target any) (string, error) {
	want, err := constantCell(target)
	if err != nil {
		return "", err
	}
	t, err := c.traits(cell)
	if err != nil {
		return "", err
	}
	literal := datafusion.Text(fmt.Sprint(target))
	x := want.rational()
	if x == nil {
		kind := byte(codeWhole)
		if !t.number {
			kind, literal = codeOrder, datafusion.Text(orderText(fmt.Sprint(target)))
		}
		sql, err := c.text(cell, kind)
		return "(" + sql + " " + op + " " + literal + ")", err
	}
	var number, text string
	if t.number {
		if number, err = c.against(cell, op, x); err != nil || !t.text {
			return number, err
		}
	}
	if text, err = c.text(cell, codeText); err != nil {
		return "", err
	}
	text = "(" + text + " " + op + " " + literal + ")"
	if number == "" {
		return text, nil
	}
	return "COALESCE(" + number + ", " + text + ")", nil
}

// processValue 是一个公式节点的结果。cond 非空时为真假值，可为空；需要数值时再换成 1 与 0。
type processValue struct {
	num  datafusion.Number
	cond string
}

// numeric 返回数值形式。
func (v processValue) numeric() datafusion.Number {
	if v.cond == "" {
		return v.num
	}
	d := datafusion.Digits{I: 1}
	return datafusion.Number{SQL: datafusion.Cast("CASE WHEN "+v.cond+" THEN 1 WHEN NOT "+v.cond+" THEN 0 END", d), N: d}
}

// holds 判断结果不为空且不为零。
func (v processValue) holds() string {
	if v.cond != "" {
		return "COALESCE(" + v.cond + ", FALSE)"
	}
	return "COALESCE(" + v.num.SQL + " <> 0, FALSE)"
}

// known 判断结果不为空。
func (v processValue) known() string {
	if v.cond != "" {
		return "(" + v.cond + ") IS NOT NULL"
	}
	return "(" + v.num.SQL + ") IS NOT NULL"
}

// maxInlineExpr 是直接嵌入上层表达式的最大长度。更长的先写为一列，避免交叉相乘时成倍重复。
const maxInlineExpr = 240

// expr 只把字面量编码成常数，含纯常量的复合运算也交由 DataFusion 处理。
func (c *processCompiler) expr(node mcpExprNode) (processValue, error) {
	switch literal := node.(type) {
	case mcpExprNumber:
		n, err := datafusion.Constant(literal.value)
		return processValue{num: n}, err
	case mcpExprNull, mcpExprString:
		return processValue{num: noNumber()}, nil
	}
	v, err := c.node(node)
	if err != nil {
		return v, err
	}
	if len(v.cond) > maxInlineExpr {
		v.cond, err = c.extend(v.cond)
		return v, err
	}
	if v.cond == "" && len(v.num.SQL)+len(v.num.Den) > maxInlineExpr {
		v.num, err = c.hoist(v.num)
	}
	return v, err
}

// node 按节点类型翻译。
func (c *processCompiler) node(node mcpExprNode) (out processValue, err error) {
	switch n := node.(type) {
	case mcpExprField:
		out.num, err = c.number(c.lookup(n.field))
	case mcpExprTextCompare:
		out.cond, err = c.textCompare(n)
	case mcpExprNegate:
		var v processValue
		if v, err = c.expr(n.inner); err == nil {
			out.num = v.numeric().Negate()
		}
	case mcpExprBinary:
		var list []datafusion.Number
		if list, err = c.arguments(n.left, n.right); err != nil {
			return out, err
		}
		switch n.op {
		case '+', '-':
			out.num, err = list[0].Add(string(n.op), list[1])
		case '*':
			out.num, err = list[0].Times(list[1])
		default:
			out.num, err = quotient(list[0], list[1])
		}
	case mcpExprCompare:
		out.cond, err = c.compareNodes(n)
	case mcpExprLogic:
		var a, b processValue
		if a, err = c.expr(n.left); err != nil {
			return out, err
		}
		if b, err = c.expr(n.right); err != nil {
			return out, err
		}
		op := " AND "
		if n.or {
			op = " OR "
		}
		out.cond = "(" + a.holds() + op + b.holds() + ")"
	case mcpExprNot:
		var v processValue
		if v, err = c.expr(n.inner); err != nil {
			return out, err
		}
		if out.cond = "(NOT " + v.cond + ")"; v.cond == "" {
			out.cond = "(" + v.num.SQL + " = 0)"
		}
	case mcpExprCall:
		return c.call(n)
	default:
		err = datafusion.No("公式写法未登记或不符合类型约束")
	}
	return out, err
}

// arguments 依次翻译各参数并取数值形式。
func (c *processCompiler) arguments(nodes ...mcpExprNode) ([]datafusion.Number, error) {
	out := make([]datafusion.Number, len(nodes))
	for i, n := range nodes {
		v, err := c.expr(n)
		if err != nil {
			return nil, err
		}
		out[i] = v.numeric()
	}
	return out, nil
}

// quotient 计算商，除数为零时为空。
func quotient(a, b datafusion.Number) (datafusion.Number, error) {
	b.SQL = datafusion.Cast("NULLIF("+b.SQL+", 0)", b.N)
	return a.Over(b)
}

// textCompare 比较字段的文字，两边都去掉首尾空白，字段为空时结果为空。
func (c *processCompiler) textCompare(n mcpExprTextCompare) (string, error) {
	cell := c.lookup(n.field)
	if _, err := constantCell(n.text); err != nil {
		return "", err
	}
	text, err := c.text(cell, codeTrim)
	if err != nil {
		return "", err
	}
	op := " <> "
	if n.equal {
		op = " = "
	}
	return "(" + text + op + datafusion.Text(n.text) + ")", nil
}

// compareNodes 比较两个数值。任一为空而两边都是时间字段时，改为比较时刻。
func (c *processCompiler) compareNodes(n mcpExprCompare) (string, error) {
	op := map[string]string{"==": "=", "!=": "<>"}[n.op]
	if op == "" {
		op = n.op
	}
	list, err := c.arguments(n.left, n.right)
	if err != nil {
		return "", err
	}
	a, b, err := datafusion.Align(list[0], list[1])
	if err != nil {
		return "", err
	}
	sql := "(" + a + " " + op + " " + b + ")"
	left, ok := n.left.(mcpExprField)
	right, also := n.right.(mcpExprField)
	if !ok || !also {
		return sql, nil
	}
	for _, field := range []string{left.field, right.field} {
		t, err := c.traits(c.lookup(field))
		if err != nil {
			return "", err
		}
		if !t.text {
			return sql, nil
		}
	}
	from, err := c.seconds(c.lookup(left.field))
	if err != nil {
		return "", err
	}
	to, err := c.seconds(c.lookup(right.field))
	return "COALESCE(" + sql + ", " + from + " " + op + " " + to + ")", err
}

// call 翻译函数调用。
func (c *processCompiler) call(n mcpExprCall) (out processValue, err error) {
	switch n.name {
	case "is_null", "is_not_null":
		// 直接写字段时按筛选条件的含义判断，文字也算有值，与 mcpExprCall.eval 一致。
		if f, ok := n.args[0].(mcpExprField); ok {
			out.cond, err = c.condition(c.lookup(f.field), n.name, nil)
			return out, err
		}
		v, err := c.expr(n.args[0])
		if err != nil {
			return out, err
		}
		if out.cond = "(" + v.known() + ")"; n.name == "is_null" {
			out.cond = "(NOT " + out.cond + ")"
		}
		return out, nil
	case "if":
		when, err := c.expr(n.args[0])
		if err != nil {
			return out, err
		}
		list, err := c.arguments(n.args[1:]...)
		if err != nil {
			return out, err
		}
		out.num, err = choose(list, func(i int) string {
			if i == 0 {
				return when.holds()
			}
			return "TRUE"
		}, false)
		return out, err
	case "days_between", "hours_between":
		from, err := c.seconds(c.lookup(n.fields[0]))
		if err != nil {
			return out, err
		}
		to, err := c.seconds(c.lookup(n.fields[1]))
		if err != nil {
			return out, err
		}
		unit := "86400"
		if n.name == "hours_between" {
			unit = "3600"
		}
		// 秒数为 64 位整数，差值不超过 19 位。
		d, u := datafusion.Digits{I: 19}, datafusion.Digits{I: 5}
		out.num = datafusion.Number{SQL: datafusion.Cast("("+to+" - "+from+")", d), N: d, Den: datafusion.Cast(unit, u), D: u}
		return out, nil
	case "round":
		return c.round(n)
	case "abs", "pct", "growth", "min", "max", "pick", "range_min", "range_max":
	default:
		return out, datafusion.No("函数 %s 未登记或不符合类型约束", n.name)
	}
	list, err := c.arguments(n.args...)
	if err != nil {
		return out, err
	}
	switch n.name {
	case "abs":
		out.num = list[0].Abs()
	case "pct", "growth":
		a, base := list[0], list[1]
		if n.name == "growth" {
			if a, err = a.Add("-", base); err != nil {
				return out, err
			}
			// 与 mcp_expr.go 的直接求值一致，除以基期的绝对值。
			base = base.Abs()
		}
		if a, err = quotient(a, base); err != nil {
			return out, err
		}
		hundred, _ := datafusion.Constant(big.NewRat(100, 1))
		out.num, err = a.Times(hundred)
	case "min", "max":
		out.num, err = c.extreme(list, n.name == "max")
	case "pick":
		if err = plainIndex(list[0]); err != nil {
			return out, err
		}
		out.num, err = choose(list[1:], func(i int) string { return list[0].SQL + " = " + strconv.Itoa(i+1) }, true)
	default:
		out.num, err = c.span(list, n.name == "range_max")
	}
	return out, err
}

// plainIndex 要求序号为普通定点数，并在 64 位以内。
func plainIndex(n datafusion.Number) error {
	if n.Den != "" || n.N.I > 18 {
		return datafusion.No("序号不是有限小数")
	}
	return nil
}

// processRatio 将定点分子分母传到 DataFusion 的精确数值函数。
func processRatio(n datafusion.Number) string {
	den := "'1'"
	if n.Den != "" {
		den = "CAST(" + n.Den + " AS VARCHAR)"
	}
	return "rh_ratio(CAST(" + n.SQL + " AS VARCHAR)," + den + ")"
}

// round 固定位数直接使用定点算术，动态位数按行校验并限制在 0 至 10。
func (c *processCompiler) round(n mcpExprCall) (out processValue, err error) {
	places := int64(0)
	if len(n.args) == 2 {
		literal, fixed := n.args[1].(mcpExprNumber)
		if !fixed {
			args, err := c.arguments(n.args...)
			if err != nil {
				return out, err
			}
			precision := datafusion.Digits{I: args[0].N.I + args[0].D.S + 1, S: 10}
			if !precision.Fits() {
				return out, datafusion.No("取整超过 %d 位", datafusion.MaxDigits)
			}
			sql := "rh_scalar('process_round',make_array(" + processRatio(args[0]) + "," + processRatio(args[1]) + "))"
			return processValue{num: datafusion.Number{SQL: datafusion.Cast(sql, precision), N: precision}}, nil
		}
		p := literal.value
		if !p.IsInt() {
			return processValue{num: noNumber()}, nil
		}
		places = p.Num().Int64()
	}
	v, err := c.expr(n.args[0])
	if err != nil {
		return out, err
	}
	number := v.numeric()
	places = min(max(places, 0), 10)
	if number.Den != "" || number.N.S > int(places) {
		if number, err = c.hoist(number); err != nil {
			return out, err
		}
	}
	out.num, err = roundNumber(number, int(places))
	return out, err
}

// roundNumber 按「远离零的四舍五入」保留 places 位（0 至 10）小数，结果与有理数计算一致。
//
// 优先使用引擎内的定点算术。该写法要把分子、分母放大后再相除，中间位数按类型上界推算，多位小数相除再求增长率时，
// 取值本身不大也会超过 76 位，整次加工因此报「取整需要超过 76 位」。此时改用动态位数取整已在使用的精确分数函数，
// 它只读取实际的分子与分母，不受中间位数限制。结果的整数位取推算上界与类型余量中较小者，实际取值放不下时转换会报错，不会截断。
func roundNumber(n datafusion.Number, places int) (datafusion.Number, error) {
	out, err := n.Round(places)
	if err == nil {
		return out, nil
	}
	d := datafusion.Digits{I: min(n.N.I+n.D.S+1, datafusion.MaxDigits-places), S: places}
	sql := "rh_scalar('process_round',make_array(" + processRatio(n) + ",'" + strconv.Itoa(places) + "'))"
	return datafusion.Number{SQL: datafusion.Cast(sql, d), N: d}, nil
}

// choose 取首个条件成立的分支。strict 为真时没有条件成立即为空，否则最后一个分支为默认。
func choose(list []datafusion.Number, when func(int) string, strict bool) (datafusion.Number, error) {
	list, err := datafusion.Unify(list)
	if err != nil {
		return datafusion.Number{}, err
	}
	out := list[0]
	pick := func(part func(datafusion.Number) string) string {
		sql := "CASE"
		for i, n := range list {
			if i == len(list)-1 && !strict {
				sql += " ELSE " + part(n)
			} else {
				sql += " WHEN " + when(i) + " THEN " + part(n)
			}
		}
		return sql + " END"
	}
	out.SQL = datafusion.Cast(pick(func(n datafusion.Number) string { return n.SQL }), out.N)
	if out.Den != "" {
		out.Den = datafusion.Cast(pick(func(n datafusion.Number) string { return n.Den }), out.D)
	}
	return out, nil
}

// extreme 取各参数的最值，任一为空即为空。
func (c *processCompiler) extreme(list []datafusion.Number, largest bool) (datafusion.Number, error) {
	missing := make([]string, len(list))
	ratio := false
	for i, n := range list {
		missing[i] = "(" + n.SQL + ") IS NULL"
		ratio = ratio || n.Den != ""
	}
	null := strings.Join(missing, " OR ")
	if !ratio {
		list, err := datafusion.Unify(list)
		if err != nil {
			return datafusion.Number{}, err
		}
		parts := make([]string, len(list))
		for i, n := range list {
			parts[i] = n.SQL
		}
		name := "LEAST("
		if largest {
			name = "GREATEST("
		}
		return datafusion.Number{SQL: datafusion.Cast("CASE WHEN "+null+" THEN NULL ELSE "+name+strings.Join(parts, ", ")+") END", list[0].N), N: list[0].N}, nil
	}
	// 带分母的数值不能直接比较大小，逐个判断是否不劣于其余各项。
	op := " <= "
	if largest {
		op = " >= "
	}
	best := make([]string, len(list))
	for i := range list {
		parts := []string{"NOT (" + null + ")"}
		for j := range list {
			if i == j {
				continue
			}
			a, b, err := datafusion.Align(list[i], list[j])
			if err != nil {
				return datafusion.Number{}, err
			}
			parts = append(parts, a+op+b)
		}
		best[i] = strings.Join(parts, " AND ")
	}
	return choose(list, func(i int) string { return best[i] }, true)
}

// span 取第 i 至第 j 个取值中的最值。区间无效或区间内有空值时为空。
func (c *processCompiler) span(list []datafusion.Number, largest bool) (datafusion.Number, error) {
	from, to, values := list[0], list[1], list[2:]
	for _, n := range []datafusion.Number{from, to} {
		if err := plainIndex(n); err != nil {
			return n, err
		}
	}
	for _, n := range values {
		if n.Den != "" {
			return n, datafusion.No("区间最值的取值不是有限小数")
		}
	}
	values, err := datafusion.Unify(values)
	if err != nil {
		return datafusion.Number{}, err
	}
	bad := []string{"(" + from.SQL + ") IS NULL", "(" + to.SQL + ") IS NULL", from.SQL + " < 1", to.SQL + " > " + strconv.Itoa(len(values)), from.SQL + " > " + to.SQL,
		from.SQL + " % 1 <> 0", to.SQL + " % 1 <> 0"}
	parts := make([]string, len(values))
	for i, n := range values {
		inside := from.SQL + " <= " + strconv.Itoa(i+1) + " AND " + to.SQL + " >= " + strconv.Itoa(i+1)
		bad = append(bad, "("+inside+" AND "+n.SQL+" IS NULL)")
		parts[i] = "CASE WHEN " + inside + " THEN " + n.SQL + " END"
	}
	name := "LEAST("
	if largest {
		name = "GREATEST("
	}
	d := values[0].N
	return datafusion.Number{SQL: datafusion.Cast("CASE WHEN "+strings.Join(bad, " OR ")+" THEN NULL ELSE "+name+strings.Join(parts, ", ")+") END", d), N: d}, nil
}

// exactProduct 把可能超过 DECIMAL256 中间精度的连乘编译为等价的 DataFusion 有理数表达式。
// 在派生步骤的输出边界才取六位小数，最终结果仍必须能装入定点列。
func (c *processCompiler) exactProduct(node mcpExprNode) (*processCell, error) {
	var factors []string
	var collect func(mcpExprNode) error
	collect = func(node mcpExprNode) error {
		if b, ok := node.(mcpExprBinary); ok && b.op == '*' {
			if err := collect(b.left); err != nil {
				return err
			}
			return collect(b.right)
		}
		value, err := c.expr(node)
		if err != nil {
			return err
		}
		factors = append(factors, processRatio(value.numeric()))
		return nil
	}
	if err := collect(node); err != nil {
		return nil, err
	}
	digits := datafusion.Digits{I: datafusion.MaxDigits - 6, S: 6}
	text := "rh_scalar('process_product',make_array(" + strings.Join(factors, ",") + "))"
	return c.settle(datafusion.Number{SQL: datafusion.Cast(text, digits), N: digits})
}
