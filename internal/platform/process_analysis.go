package platform

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/datafusion"
	"rulehub/internal/engine"
)

// 本文件翻译窗口、同环比与行转列。

// partitioned 返回各行所属分区的标识：分区内首行的次序。没有分区字段时全部行为一个分区。
func (c *processCompiler) partitioned(fields []string) (string, error) {
	var keys []string
	for _, f := range fields {
		list, err := c.keys(c.lookup(f))
		if err != nil {
			return "", err
		}
		keys = append(keys, list...)
	}
	over := ""
	if len(keys) > 0 {
		over = "PARTITION BY " + strings.Join(keys, ", ")
	}
	return "MIN(o) OVER (" + over + ")", nil
}

// window 翻译窗口步骤。先把分区标识 g 与分区内的序号写成临时表，其余函数只按这两个整数计算。行与行序不变。
func (c *processCompiler) window(atom *processAtom) error {
	c.flush()
	detail := atom.detail
	fields, _ := detail["partitionBy"].([]string)
	g, err := c.partitioned(fields)
	if err != nil {
		return err
	}
	order, err := c.ordering(orderSpecs(detail), "窗口排序")
	if err != nil {
		return err
	}
	within := "PARTITION BY g ORDER BY " + strings.Join(append(slices.Clone(order), "o"), ", ")
	// 分区标识要先成为列，才能在后面的窗口中使用。
	if c.rel.from, err = c.build.Emit("SELECT *, " + g + " AS g FROM " + c.rel.from); err != nil {
		return err
	}
	pos, rank, dense := c.fresh(), c.fresh(), c.fresh()
	list := append(c.live(), "o", "g", "CAST(ROW_NUMBER() OVER ("+within+") AS BIGINT) AS "+pos)
	for _, one := range []struct{ name, fn string }{{rank, "RANK"}, {dense, "DENSE_RANK"}} {
		sql := "CAST(1 AS BIGINT)"
		if len(order) > 0 {
			sql = "CAST(" + one.fn + "() OVER (PARTITION BY g ORDER BY " + strings.Join(order, ", ") + ") AS BIGINT)"
		}
		list = append(list, sql+" AS "+one.name)
	}
	c.store("SELECT " + strings.Join(list, ", ") + " FROM " + c.rel.from)
	partitions := c.measure("COUNT(*) FILTER (WHERE o = g)")
	c.prog.after = append(c.prog.after, func() { detail["partitions"] = *partitions })
	c.flush()

	const all, upTo = " OVER (PARTITION BY g)", " ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW)"
	ordered := " OVER (PARTITION BY g ORDER BY " + pos
	cells := maps.Clone(c.rel.cells)
	var exprs, aliases []string
	var numbers []datafusion.Number
	add := func(sql string) string {
		name := c.fresh()
		exprs = append(exprs, sql+" AS "+name)
		return name
	}
	count := func(name string) *processCell { return &processCell{form: cellCount, sql: name, digits: c.size()} }
	fns, _ := detail["windows"].([]body)
	// runs 记录连续段的标志列，同一字段只算一次。
	type run struct{ flag, start, id, size string }
	runs := map[string]*run{}
	runOf := func(field string) (*run, error) {
		if r := runs[field]; r != nil {
			return r, nil
		}
		n, err := c.number(c.lookup(field))
		if err != nil {
			return nil, err
		}
		r := &run{id: c.fresh(), size: c.fresh()}
		flag := "COALESCE(" + n.SQL + " <> 0, FALSE)"
		r.flag = add(flag)
		// 标志为真且上一行不为真，即为一段的开始。
		r.start = add("CASE WHEN " + flag + " AND NOT COALESCE(LAG(" + flag + ", 1)" + ordered + "), FALSE) THEN 1 ELSE 0 END")
		runs[field] = r
		return r, nil
	}
	for k, fn := range fns {
		name, _ := fn["fn"].(string)
		alias, _ := fn["alias"].(string)
		field, _ := fn["field"].(string)
		switch name {
		case "row_number":
			cells[alias] = count(pos)
		case "rank":
			cells[alias] = count(rank)
		case "dense_rank":
			cells[alias] = count(dense)
		case "partition_count":
			cells[alias] = count(add("CAST(COUNT(*)" + all + " AS BIGINT)"))
		case "run_id", "run_length":
			r, err := runOf(field)
			if err != nil {
				return err
			}
			if cells[alias] = count(r.id); name == "run_length" {
				cells[alias] = count(r.size)
			}
		case "lag", "lead":
			offset, _ := fn["offset"].(int)
			moved := &renamer{c: c, seen: map[string]string{}, wrap: func(col string) string {
				return strings.ToUpper(name) + "(" + col + ", " + strconv.Itoa(min(offset, c.bound)) + ")" + ordered + ")"
			}}
			cells[alias] = moved.cell(c.lookup(field))
			exprs = append(exprs, moved.exprs...)
		case "partition_min", "partition_max":
			n, err := c.number(c.lookup(field))
			if err != nil {
				return err
			}
			n.SQL = add(map[string]string{"partition_min": "MIN(", "partition_max": "MAX("}[name] + n.SQL + ")" + all)
			aliases, numbers = append(aliases, alias), append(numbers, n)
		case "cumsum", "partition_sum", "partition_avg", "share":
			n, err := c.widened(c.lookup(field))
			if err != nil {
				return err
			}
			frame := all
			if name == "cumsum" {
				frame = ordered + upTo
			}
			n.SQL = add(datafusion.Cast("SUM("+n.SQL+")"+frame, n.N))
			own, _ := c.number(c.lookup(field))
			switch name {
			case "partition_avg":
				n, err = withCount(n, add("NULLIF("+datafusion.Cast("COUNT("+own.SQL+")"+all, c.size())+", 0)"), c.size())
				if err != nil {
					return err
				}
			case "share":
				scale := any(100)
				if s := atom.step.Windows[k].Scale; s != nil {
					scale = s
				}
				factor, _ := parseMCPRat(scale)
				if n, err = c.scaled(own, n, factor); err != nil {
					return err
				}
			}
			aliases, numbers = append(aliases, alias), append(numbers, n)
		default:
			return datafusion.No("窗口函数 %s 未登记或不符合类型约束", name)
		}
	}
	emit := func(exprs []string) (err error) {
		if len(exprs) > 0 {
			c.rel.from, err = c.build.Emit("SELECT *, " + strings.Join(exprs, ", ") + " FROM " + c.rel.from)
		}
		return err
	}
	if err := emit(exprs); err != nil {
		return err
	}
	// 段号为到本行为止的开始次数，段长为同一段号内标志为真的行数；段外为空。
	var ids, sizes []string
	for _, field := range slices.Sorted(maps.Keys(runs)) {
		r := runs[field]
		ids = append(ids, "CASE WHEN "+r.flag+" THEN CAST(SUM("+r.start+")"+ordered+upTo+" AS BIGINT) END AS "+r.id)
		sizes = append(sizes, "CASE WHEN "+r.flag+" THEN CAST(COUNT(*) OVER (PARTITION BY g, "+r.id+") AS BIGINT) END AS "+r.size)
	}
	if err := emit(ids); err != nil {
		return err
	}
	if err := emit(sizes); err != nil {
		return err
	}
	settled, err := c.settleAll(numbers)
	if err != nil {
		return err
	}
	for i, alias := range aliases {
		cells[alias] = settled[i]
	}
	c.rel.cells = cells
	c.store("SELECT o, " + strings.Join(c.live(), ", ") + " FROM " + c.rel.from)
	return nil
}

// comparePeriod 翻译同环比。DataFusion 按期间格式换算基期并在同一分区内自关联。
// 同一分区内期间重复时报错；自关联只取每个期间的首行，因此重复的数据在报错之前也不会使行数膨胀。
func (c *processCompiler) comparePeriod(atom *processAtom) error {
	c.flush()
	detail := atom.detail
	period, _ := detail["period"].(string)
	keys, _ := detail["partitionBy"].([]string)
	values, _ := detail["fields"].([]string)
	kind, base, change := "process_m", "_上期", "_环比"
	if detail["mode"] == "yoy" {
		kind, base, change = "process_y", "_同期", "_同比"
	}
	g, err := c.partitioned(keys)
	if err != nil {
		return err
	}
	now, err := c.text(c.lookup(period), codeTrim)
	if err != nil {
		return err
	}
	// 期间写成日期、但全部是月初或全部是月末时，每个日期代表一个月，上一期是上个月而不是前一天。
	// 只有一个日期时无从判断，按日处理。
	live := c.live()
	c.store("SELECT " + strings.Join(live, ", ") + ", o, " + now + " AS now, rh_scalar('process_e',make_array(" + now + ")) AS edge FROM " + c.rel.from)
	c.store("SELECT *, CASE WHEN MIN(edge) OVER () = MAX(edge) OVER () AND MIN(now) OVER () <> MAX(now) OVER () THEN MIN(edge) OVER () ELSE 'day' END AS grain FROM " + c.rel.from)
	now = "now"
	prev := "rh_scalar(" + datafusion.Text(kind) + ",make_array(now, grain))"
	if c.rel.from, err = c.build.Emit("SELECT " + strings.Join(live, ", ") + ", o, " + g + " AS g, COALESCE(rh_scalar('process_k',make_array(" + now + ")), '') AS p, " + prev +
		" AS q, CAST(ROW_NUMBER() OVER (ORDER BY o) AS BIGINT) AS pos FROM " + c.rel.from); err != nil {
		return err
	}
	c.store("SELECT *, MIN(pos) OVER (PARTITION BY g, p) AS fst FROM " + c.rel.from)
	source := c.rel.from

	// 重复的期间：取回首个重复行的键，由平台给出原有的报错。
	names := append(slices.Clone(keys), period)
	shown := []string{"pos", "fst"}
	cells := map[string]*processCell{}
	for _, f := range names {
		cells[f] = c.lookup(f)
		shown = append(shown, restored(cells[f])...)
	}
	slices.Sort(shown)
	c.prog.extra = append(c.prog.extra, c.build.Query("SELECT "+strings.Join(slices.Compact(shown), ", ")+" FROM "+source+" WHERE pos <> fst ORDER BY o LIMIT 1"))
	extra := len(c.prog.extra) - 1
	unparsed := c.measure("COUNT(*) FILTER (WHERE q IS NULL)")
	c.flush()
	total := c.rel.count
	c.check(func(frames []*processFrame) error {
		if f := frames[extra]; f.rows > 0 {
			row := body{}
			for field, cell := range cells {
				row[field] = c.value(cell, f, 0)
			}
			return duplicatePeriodError(f.ints["fst"][0], f.ints["pos"][0], row, names)
		}
		if *unparsed == *total && *total > 0 {
			return unknownPeriodError(period)
		}
		return nil
	})

	found := c.fresh()
	list := []string{"l.o", "r.o AS " + found}
	for _, col := range live {
		list = append(list, "l."+col)
	}
	brought := &renamer{c: c, seen: map[string]string{}, wrap: func(col string) string { return "r." + col }}
	out := maps.Clone(c.rel.cells)
	old := make([]*processCell, len(values))
	current := make([]*processCell, len(values))
	for i, field := range values {
		current[i] = c.lookup(field)
		old[i] = brought.cell(current[i])
		out[field+base] = old[i]
	}
	c.store("SELECT " + strings.Join(append(list, brought.exprs...), ", ") + " FROM " + source + " l LEFT JOIN (SELECT * FROM " + source +
		" WHERE pos = fst) r ON l.g = r.g AND l.q = r.p")
	matched := c.measure("COUNT(" + found + ")")
	c.prog.after = append(c.prog.after, func() { detail["matched"], detail["unparsedPeriods"] = *matched, *unparsed })
	numbers := make([]datafusion.Number, len(values))
	hundred, _ := parseMCPRat(100)
	for i := range values {
		a, err := c.number(current[i])
		if err != nil {
			return err
		}
		b, err := c.number(old[i])
		if err != nil {
			return err
		}
		diff, err := a.Add("-", b)
		if err != nil {
			return err
		}
		if numbers[i], err = c.scaled(diff, b.Abs(), hundred); err != nil {
			return err
		}
	}
	settled, err := c.settleAll(numbers)
	if err != nil {
		return err
	}
	for i, field := range values {
		out[field+change] = settled[i]
	}
	c.rel.cells = out
	return nil
}

// pivotKey 返回行转列字段用于区分取值的表达式。文字按去掉首尾空白后的写法，空值与空文本同为「（空）」。
// 步骤算出的数值没有文字形式，直接按数值区分：写法由数值唯一确定，两者等价。
func (c *processCompiler) pivotKey(cell *processCell) (sql string, number bool, err error) {
	if cell.form == cellNumber || cell.form == cellCount {
		return cell.sql, true, nil
	}
	if sql, err = c.text(cell, codeTrim); err != nil {
		return "", false, err
	}
	return "CASE WHEN COALESCE(" + sql + ", '') = '' THEN " + datafusion.Text(emptyPivot) + " ELSE " + sql + " END", false, nil
}

// distinct 结束本次编译，改为查询行转列字段的不同取值，按首次出现的次序返回。多取一个即可判断是否超过列数上限。
func (c *processCompiler) distinct(atom *processAtom) error {
	c.flush()
	field, _ := atom.detail["pivot"].(string)
	cell := c.lookup(field)
	key, _, err := c.pivotKey(cell)
	if err != nil {
		return err
	}
	if key, err = c.extend(key); err != nil {
		return err
	}
	c.wanted = atom
	c.prog.sql = c.build.Query("SELECT " + strings.Join(append([]string{"o"}, restored(cell)...), ", ") + " FROM (SELECT *, ROW_NUMBER() OVER (PARTITION BY " + key +
		" ORDER BY o) AS nth FROM " + c.rel.from + ") u WHERE nth = 1 ORDER BY o LIMIT " + strconv.Itoa(mcpPivotMaxColumns+1))
	return c.finish()
}

// distinctValues 还原 distinct 查到的取值。结果不为 nil，以区分「没有取值」与「尚未查询」。
func (c *processCompiler) distinctValues(f *processFrame) []any {
	field, _ := c.wanted.detail["pivot"].(string)
	cell := c.lookup(field)
	out := make([]any, f.rows)
	for i := range out {
		out[i] = c.value(cell, f, i)
	}
	return out
}

// pivoted 使用引擎已去重的列名检查冲突，不在样本上执行汇总。
func (c *processCompiler) pivoted(atom *processAtom, columns []engine.Column, sample body) []engine.Column {
	_, next, detail, err := processPivot([]processedRow{{data: sample}}, columns, atom.step, atom.values)
	if err != nil {
		c.failed = failedProcessStep(atom, err)
		return nil
	}
	atom.detail = detail
	return next
}

// pivot 翻译行转列：各行先标明所属的列号，再按分组对每一列各做一次带条件的汇总。
func (c *processCompiler) pivot(atom *processAtom, columns []engine.Column, sample []body) error {
	c.flush()
	detail := atom.detail
	groups, _ := detail["groupBy"].([]string)
	names, _ := detail["columns"].([]string)
	field, _ := detail["pivot"].(string)
	prefix := atom.step.Prefix
	key, number, err := c.pivotKey(c.lookup(field))
	if err != nil {
		return err
	}
	split := "CASE"
	for j, name := range names {
		value := strings.TrimPrefix(name, prefix)
		when := key + " = " + datafusion.Text(value)
		if number {
			if when = key + " IS NULL"; value != emptyPivot {
				x, _ := parseMCPRat(value)
				if when, err = c.against(c.lookup(field), "=", x); err != nil {
					return err
				}
			}
		}
		split += " WHEN " + when + " THEN " + strconv.Itoa(j)
	}
	if len(names) == 0 {
		split += " WHEN FALSE THEN 0"
	}
	if split, err = c.extend("CAST(" + split + " END AS BIGINT)"); err != nil {
		return err
	}
	m := atom.step.Metrics[0]
	metric := aggregateMetric{op: strings.ToLower(strings.TrimSpace(m.Op))}
	if metric.op == "ratio_of_sums" {
		if metric.field, metric.denominator, metric.scale, err = resolveRatioOfSums(columns, sample, m); err != nil {
			return datafusion.No("步骤未通过校验")
		}
	} else if metric.op != "count" {
		metric.field, _ = resolveDatasetColumn(columns, sample, m.Field)
	}
	list := make([]aggregateMetric, len(names))
	for j, name := range names {
		list[j] = metric
		list[j].alias, list[j].when = name, split+" = "+strconv.Itoa(j)
	}
	if _, err := c.group(processGrouping{groups: groups, metrics: list, split: split}); err != nil {
		return err
	}
	count := c.rel.count
	c.prog.after = append(c.prog.after, func() { detail["groups"] = *count })
	return nil
}

// duplicatePeriodError 说明同环比中期间重复的两行，行号从 1 起。
func duplicatePeriodError(first, again int, row body, fields []string) error {
	return fmt.Errorf("第 %d 行与第 %d 行的分组字段与期间相同（%s），无法确定以哪一行为准。请先 aggregate，或把区分字段加入 partitionBy", first, again, describeKey(row, fields))
}

// unknownPeriodError 说明期间字段没有可识别的取值。
func unknownPeriodError(field string) error {
	return fmt.Errorf("period field %q: no value is a recognized period (YYYY, YYYY-MM, YYYYMM, YYYY年MM月, YYYY-Www, YYYYQn, YYYY-MM-DD, YYYYMMDD)", field)
}
