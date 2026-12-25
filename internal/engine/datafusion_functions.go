package engine

import (
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"slices"
)

// dfScalar 只允许编译器给出固定函数名，数据一律作为 Arrow 列或已转义的字面量传入。
func dfScalar(op string, args ...string) string {
	return "rh_scalar(" + dfText(op) + ", make_array(" + strings.Join(args, ", ") + "))"
}

// dfString 将 SQL 表达式转换成供函数读取的文本。数值不经过浮点转换。
func dfString(sql string) string { return "CAST(" + sql + " AS VARCHAR)" }

// dfInstant 按 UTC 时刻比较不同偏移的时间戳，显示仍使用原始文本。
func dfInstant(sql string) string { return dfScalar("instant", dfString(sql)) }

// dfRat 为计算或相等比较生成最简分数，普通十进制也可使用这个编码。
func dfRat(v dfValue) string {
	d := "'1'"
	if v.den != "" {
		d = dfString(v.den)
	}
	return "rh_ratio(" + dfString(v.sql) + "," + d + ")"
}

// dfCanonical 保持普通列的原生类型，只对需要规范化的键转换。
func dfCanonical(f dfColumn, i int, prefix string) string {
	name := prefix + "c" + strconv.Itoa(i)
	if f.opaque {
		return dfInstant(name)
	}
	if f.ratio {
		return dfRat(dfValue{sql: name, den: prefix + "d" + strconv.Itoa(i)})
	}
	if relNumber(f.Type) && prefix != "" {
		return dfRat(dfValue{sql: name})
	}
	return name
}

// dfSplit 将统计函数给出的分数还原为两列。强制转换超出精度时引擎明确失败。
func dfSplit(out dfValue, text string) dfValue {
	out.n, out.d = dfDigits{I: 76}, dfDigits{I: 76}
	out.sql = dfCast("split_part("+text+", '/', 1)", out.n)
	out.den = dfCast("coalesce(nullif(split_part("+text+", '/', 2), ''), '1')", out.d)
	return out
}

// dfDisplay 只在转成展示文字时舍入分数。
func dfDisplay(v dfValue) string {
	if relNumber(v.kind) {
		return dfScalar("display", dfRat(v))
	}
	return dfString(v.sql)
}

// dfExtended 编译日期、文本和精确算术。通配符在 DataFusion 的正则引擎中匹配。
func dfExtended(x *relExpr, out dfValue, args []dfValue) (dfValue, error) {
	a := args[0]
	var values []string
	for _, v := range args {
		if relNumber(v.kind) {
			values = append(values, dfRat(v))
		} else {
			values = append(values, dfString(v.sql))
		}
	}
	switch x.op {
	case "like", "ilike":
		flags := ""
		if x.op == "ilike" {
			flags = ", 'i'"
		}
		out.sql = "regexp_like(" + values[0] + "," + dfScalar("pattern", values[1]) + flags + ")"
	case "contains", "starts_with", "ends_with":
		out.sql = x.op + "(" + strings.Join(values, ", ") + ")"
	case "length", "char_length", "octet_length":
		out.n = dfDigits{I: 10}
		out.sql = dfCast(x.op+"("+values[0]+")", out.n)
	case "concat", "concat_ws", "||":
		for i, v := range args {
			values[i] = dfDisplay(v)
		}
		text := x.op + "(" + strings.Join(values, ", ") + ")"
		if x.op == "||" {
			text = "(" + strings.Join(values, " || ") + ")"
		}
		out.sql = dfScalar("bounded", text)
	case "cast_text", "cast_varchar", "cast_string":
		out.sql = dfScalar("bounded", dfDisplay(a))
	case "cast_bool", "cast_boolean":
		out.sql = "CAST(" + dfDisplay(a) + " AS BOOLEAN)"
	case "cast_timestamp", "cast_date", "year", "month", "day", "quarter", "weekday", "date_add", "date_trunc", "datediff":
		out.sql = dfScalar(x.op, values...)
		out.opaque = x.kind == "timestamp"
		if relNumber(x.kind) {
			out.n = dfDigits{I: 10}
			out.sql = dfCast(out.sql, out.n)
		}
	case "greatest", "least":
		vs, err := dfUnify(x.kind, args)
		if err != nil {
			return out, err
		}
		var keys, raw []string
		for _, v := range vs {
			key := v.sql
			if v.den != "" {
				key = "rh_key(" + dfRat(v) + ")"
			} else if v.opaque {
				key = dfInstant(key)
			}
			keys = append(keys, key)
			raw = append(raw, v.sql)
		}
		out.n, out.d, out.opaque = vs[0].n, vs[0].d, vs[0].opaque
		best := x.op + "(" + strings.Join(keys, ",") + ")"
		if vs[0].den == "" && !out.opaque {
			out.sql = best
			break
		}
		choose := func(den bool) string {
			text := "CASE "
			for i, v := range vs {
				item := raw[i]
				if den {
					item = v.den
				}
				text += "WHEN " + keys[i] + " = " + best + " THEN " + item + " "
			}
			return text + "END"
		}
		out.sql = choose(false)
		if vs[0].den != "" {
			out.den = choose(true)
		}
	case "cast_integer", "cast_int", "cast_decimal", "cast_numeric", "round", "trunc", "ceil", "ceiling", "floor", "sign", "sqrt", "%", "mod", "power":
		if x.op == "round" {
			places := 0
			if len(args) > 1 {
				places = -1
				if v, ok := x.args[1].literal.(*big.Rat); ok && v.IsInt() && v.Num().IsInt64() {
					places = int(v.Num().Int64())
				}
			}
			if places >= 0 && places <= 24 && relNumber(a.kind) {
				if n, err := a.number().Round(places); err == nil {
					return out.with(n), nil
				}
			}
		}
		if x.op == "mod" || x.op == "%" {
			out.fail = dfAny(out.fail, "("+a.sql+" IS NOT NULL AND "+args[1].sql+" = 0)")
		}
		if strings.HasPrefix(x.op, "cast_") && relNumber(a.kind) {
			values[0] = dfDisplay(a)
		}
		return dfSplit(out, dfScalar(x.op, values...)), nil
	case "upper", "lower", "trim", "ltrim", "rtrim", "replace", "substr", "substring", "left", "right", "split_part", "json_value":
		out.sql = dfScalar(x.op, values...)
	default:
		return out, dfNo("未知标量函数 %s", x.op)
	}
	return out, nil
}

// dfAggregation 同时服务分组与窗口。优先使用原生聚合，仅将精确统计的最终计算交给已注册函数。
func dfAggregation(a relAgg, v dfValue, where, over, ordinal string, count dfDigits) (dfValue, error) {
	out := dfValue{kind: a.kind}
	distinct := ""
	if a.distinct {
		distinct = "DISTINCT "
	}
	agg := func(fn, body string) string { return fn + "(" + distinct + body + ")" + where + over }
	switch a.op {
	case "count":
		arg := v.sql
		if a.distinct && v.den != "" {
			arg = dfRat(v)
		}
		if a.distinct && v.opaque {
			arg = dfInstant(arg)
		}
		out.sql, out.n = dfCast(agg("COUNT", arg), count), count
		return out, nil
	case "bool_and", "bool_or", "every":
		op := "bool_and"
		if a.op == "bool_or" {
			op = a.op
		}
		out.sql = agg(op, v.sql)
		return out, nil
	case "string_agg":
		order := ""
		if over == "" {
			order = " ORDER BY " + ordinal
		}
		// 先按输入次序收集再去重，保留每个值的首次出现位置。
		fn := "string_agg:"
		if a.distinct {
			fn = "distinct_agg:"
		}
		out.sql = "rh_stat(" + dfText(fn+a.sep) + ",array_agg(" + dfDisplay(v) + order + ")" + where + over + ")"
		return out, nil
	case "min", "max":
		if v.opaque {
			direction := " ASC"
			if a.op == "max" {
				direction = " DESC"
			}
			out.sql = "first_value(" + v.sql + " ORDER BY " + dfInstant(v.sql) + direction + " NULLS LAST)" + where + over
			out.opaque = true
			return out, nil
		}
		if v.den == "" {
			out.sql, out.n = agg(a.op, v.sql), v.n
			return out, nil
		}
	case "sum", "avg":
		if v.den == "" {
			out.n = dfDigits{I: v.n.I + count.I, S: v.n.S}
			if !out.n.Fits() {
				return out, dfNo("合计超过 %d 位", dfMaxDigits)
			}
			out.sql = dfCast(agg("SUM", dfCast(v.sql, out.n)), out.n)
			if a.op == "avg" {
				out.d = count
				out.den = dfCast("NULLIF("+agg("COUNT", v.sql)+", 0)", count)
			}
			return out, nil
		}
	}
	op := a.op
	if op == "median" || strings.HasPrefix(op, "percentile") {
		op += ":" + a.fraction.RatString()
	}
	return dfSplit(out, "rh_stat("+dfText(op)+","+agg("array_agg", dfRat(v))+")"), nil
}

// dfBoundary 将已验证的有符号窗口偏移转成固定的 SQL 关键字。
func dfBoundary(n int) string {
	switch n {
	case 0:
		return "CURRENT ROW"
	case -relInfinity:
		return "UNBOUNDED PRECEDING"
	case relInfinity:
		return "UNBOUNDED FOLLOWING"
	}
	if n < 0 {
		return strconv.Itoa(-n) + " PRECEDING"
	}
	return strconv.Itoa(n) + " FOLLOWING"
}

// window 在分区内计算窗口，输出仍按原次序。排名只用业务排序键，行偏移另加稳定次序。
func (c *dfCompiler) window(t dfTable, col RelColumn, w windowSpec) (dfTable, error) {
	keys, err := dfKeys(t, w.keys, "窗口分区")
	if err != nil {
		return t, err
	}
	part := ""
	if len(keys) > 0 {
		part = "PARTITION BY " + strings.Join(keys, ",")
	}
	var order []string
	for _, k := range w.order {
		key, e := dfSortKey(t.cols[k.index], k.index)
		if e != nil {
			return t, e
		}
		order = append(order, key+dfOrder{Desc: k.desc, NullsFirst: k.nullsFirst}.Direction())
	}
	peers := part
	if len(order) > 0 {
		peers += " ORDER BY " + strings.Join(order, ",")
	}
	stable := part + dfOrderBy(t.order, "", order)
	frame := peers
	if w.frame.mode == "rows" {
		frame = stable
	}
	if frame == "" || len(order) == 0 && w.frame.mode != "rows" {
		frame = part + " ORDER BY CAST(1 AS BIGINT)"
	}
	frame += " " + strings.ToUpper(w.frame.mode) + " BETWEEN " + dfBoundary(w.frame.lo) + " AND " + dfBoundary(w.frame.hi)
	over := func(clause string) string { return " OVER (" + clause + ")" }
	digits := dfDigits{I: len(strconv.Itoa(max(1, t.rows)))}
	out := dfValue{kind: col.Type, n: digits}
	switch w.op {
	case "rank", "dense_rank", "row_number", "ntile":
		arg := ""
		clause := peers
		if w.op == "row_number" || w.op == "ntile" {
			clause = stable
		}
		if w.op == "ntile" {
			arg = strconv.Itoa(w.offset)
		}
		out.sql = dfCast(w.op+"("+arg+")"+over(clause), digits)
	case "percent_rank", "cume_dist":
		total := "COUNT(*)" + over(part)
		out.sql = dfCast("COUNT(*)"+over(peers+" RANGE BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW"), digits)
		if len(order) == 0 {
			out.sql = dfCast(total, digits)
		}
		if w.op == "percent_rank" {
			out.sql = dfCast("CAST(RANK()"+over(peers)+" AS BIGINT)-1", digits)
			total = "GREATEST(" + total + "-1, 1)"
		}
		out.den, out.d = dfCast(total, digits), digits
	case "aggregate":
		a := w.agg
		v, e := c.expr(a.value, t.cols, "")
		if e != nil {
			return t, e
		}
		where := ""
		if a.filter != nil {
			f, e := c.expr(a.filter, t.cols, "")
			if e != nil {
				return t, e
			}
			c.guard(t, f.fail)
			where = " FILTER (WHERE " + dfBool(f) + ")"
		}
		c.guard(t, v.fail)
		out, err = dfAggregation(a, v, where, over(frame), "", digits)
		if err != nil {
			return t, err
		}
	default:
		v, e := c.expr(w.expr, t.cols, "")
		if e != nil {
			return t, e
		}
		c.guard(t, v.fail)
		var fallback dfValue
		if w.fallback != nil {
			fallback, err = c.expr(w.fallback, t.cols, "")
			if err != nil {
				return t, err
			}
			vs, e := dfUnify(col.Type, []dfValue{v, fallback})
			if e != nil {
				return t, e
			}
			v, fallback = vs[0], vs[1]
		}
		fn := func(arg, other string) string {
			switch w.op {
			case "lag", "lead":
				suffix := ", " + strconv.Itoa(w.offset) + ")" + over(stable)
				stored := w.op + "(" + arg + suffix
				if other != "" {
					stored = "CASE WHEN " + w.op + "(1" + suffix + " IS NULL THEN " + other + " ELSE " + stored + " END"
				}
				return stored
			case "nth_value":
				arg += ", " + strconv.Itoa(w.offset)
			}
			return w.op + "(" + arg + ")" + over(frame)
		}
		out = v
		out.sql = fn(v.sql, fallback.sql)
		if v.den != "" {
			out.den = fn(v.den, fallback.den)
		}
	}
	idx := strconv.Itoa(len(t.cols))
	items := append(carry(t), out.sql+" AS c"+idx)
	if out.den != "" {
		items = append(items, out.den+" AS d"+idx)
	}
	t.cols = append(slices.Clone(t.cols), dfColumn{RelColumn: col, n: out.n, d: out.d, ratio: out.den != "", opaque: out.opaque})
	t.name, err = c.emit("SELECT " + strings.Join(items, ",") + " FROM " + t.name)
	return t, err
}

// unpivot 每个选中字段贡献一条分支，最终按原行序和参数位置交错输出，保留空单元格。
func (c *dfCompiler) unpivot(t dfTable, cols []RelColumn, s RelStep) (dfTable, error) {
	ids, err := relFind(t.schema(), s.Args[0])
	if err != nil {
		return t, err
	}
	var keep []int
	for i := range t.cols {
		if !slices.Contains(ids, i) {
			keep = append(keep, i)
		}
	}
	var values []dfValue
	for _, i := range ids {
		v, e := c.expr(relField(i, t.cols[i].RelColumn), t.cols, "")
		if e != nil {
			return t, e
		}
		values = append(values, v)
	}
	values, err = dfUnify(cols[len(cols)-1].Type, values)
	if err != nil {
		return t, err
	}
	out := dfTable{rows: min(c.limit, t.rows*len(ids)), over: t.rows*len(ids) > c.limit, order: []dfOrder{{}, {}}}
	for _, i := range keep {
		out.cols = append(out.cols, t.cols[i])
	}
	last := values[0]
	out.cols = append(out.cols, dfColumn{RelColumn: cols[len(keep)]}, dfColumn{RelColumn: cols[len(keep)+1], n: last.n, d: last.d, ratio: last.den != "", opaque: last.opaque})
	var branches []string
	for pos, i := range ids {
		var items []string
		for j, k := range keep {
			items = append(items, fmt.Sprintf("c%d AS c%d", k, j))
			if t.cols[k].ratio {
				items = append(items, fmt.Sprintf("d%d AS d%d", k, j))
			}
		}
		items = append(items, fmt.Sprintf("%s AS c%d, %s AS c%d", dfText(t.cols[i].Name), len(keep), values[pos].sql, len(keep)+1))
		if last.den != "" {
			items = append(items, fmt.Sprintf("%s AS d%d", values[pos].den, len(keep)+1))
		}
		items = append(items, fmt.Sprintf("%s AS o0,%d AS o1", dfRank(t), pos))
		branches = append(branches, "SELECT "+strings.Join(items, ",")+" FROM "+t.name)
	}
	out.name, err = c.emit(strings.Join(branches, " UNION ALL "))
	return c.opened(out, true), err
}
