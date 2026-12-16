package engine

import (
	"errors"
	"math/big"
	"slices"
	"strings"
)

// relAgg 指标在分组和窗口之间共享表达式、空值与去重规则。单个指标可有自己的 FILTER。
type relAgg struct {
	op, kind, name string
	value, filter  *relExpr
	distinct       bool
	sep            string
	fraction       *big.Rat
}

// relAggParse 解析函数、可选 DISTINCT、FILTER 和列别名。禁用未声明函数。
func relAggParse(text string, cols []RelColumn) (relAgg, error) {
	p := newRelParser(text, cols)
	a := relAgg{op: strings.ToLower(p.pop()), kind: "decimal", sep: ",", fraction: big.NewRat(1, 2)}
	p.require("(")
	a.distinct = p.eat("distinct")
	if p.eat("*") {
		if a.op != "count" || a.distinct {
			p.fail("仅 COUNT(*) 可使用星号")
		}
		a.value = relLiteral(relRat(1), "integer")
	} else {
		a.value = p.expr(1)
	}
	switch a.op {
	case "count":
		a.kind = "integer"
	case "min", "max":
		a.kind = a.value.kind
	case "bool_and", "bool_or", "every":
		a.kind = "boolean"
		if a.value.kind != "boolean" {
			p.fail("布尔聚合需要布尔输入")
		}
	case "string_agg":
		a.kind = "string"
		p.require(",")
		sep := p.pop()
		if len(sep) < 2 || sep[0] != '\'' {
			p.fail("分隔符必须是字符串常量")
		} else {
			a.sep = strings.ReplaceAll(sep[1:len(sep)-1], "''", "'")
		}
	case "sum", "avg", "median", "variance", "var_samp", "var_pop", "stddev", "stddev_samp", "stddev_pop", "percentile_cont", "percentile_disc":
		if !relNumber(a.value.kind) {
			p.fail("统计函数需要数值字段")
		}
		if strings.HasPrefix(a.op, "percentile_") {
			p.require(",")
			a.fraction = decimalOperand(p.pop())
			if a.fraction == nil || a.fraction.Sign() < 0 || a.fraction.Cmp(relRat(1)) > 0 {
				p.fail("分位值必须在 0 到 1 之间")
			}
		}
	default:
		p.fail("不支持此聚合函数")
	}
	p.require(")")
	if p.eat("filter") {
		p.require("(")
		p.require("where")
		a.filter = p.expr(1)
		if a.filter.kind != "boolean" {
			p.fail("FILTER 需要布尔条件")
		}
		p.require(")")
	}
	if p.eat("as") {
		a.name = relIdent(p.pop())
	}
	return a, p.done()
}

// relAggValue 始终在所有页面完成后计算分位值和样本统计。空组仅 COUNT 返回零。
func (r *relRun) relAggValue(a relAgg, rows [][]any) (any, error) {
	return r.aggregateValues(a, len(rows), func(i int) ([]any, error) { return rows[i], nil })
}

// aggregateValues 对同一组执行精确计算。at 可以从已认证的暂存页中按需读取。
func (r *relRun) aggregateValues(a relAgg, count int, at func(int) ([]any, error)) (any, error) {
	if err := r.check(count); err != nil {
		return nil, err
	}
	n := 0
	sum, squares := new(big.Rat), new(big.Rat)
	var best any
	var list []*big.Rat
	var text strings.Builder
	var seen map[string]bool
	if a.distinct {
		seen = map[string]bool{}
	}
	for i := 0; i < count; i++ {
		row, e := at(i)
		if e != nil {
			return nil, e
		}
		if i%256 == 0 && r.ctx.Err() != nil {
			return nil, r.ctx.Err()
		}
		if a.filter != nil {
			v, err := a.filter.eval(row)
			if err != nil {
				return nil, err
			}
			if v != true {
				continue
			}
		}
		v, err := a.value.eval(row)
		if err != nil {
			return nil, err
		}
		if v == nil {
			continue
		}
		if seen != nil {
			k := relHashValue(v)
			if seen[k] {
				continue
			}
			seen[k] = true
		}
		n++
		switch a.op {
		case "count":
		case "min", "max":
			if n == 1 || a.op == "min" && relCompare(v, best) < 0 || a.op == "max" && relCompare(v, best) > 0 {
				best = v
			}
		case "bool_and", "every":
			best = n == 1 && v == true || best == true && v == true
		case "bool_or":
			best = best == true || v == true
		case "string_agg":
			if n > 1 {
				text.WriteString(a.sep)
			}
			text.WriteString(relText(v))
			if text.Len() > 65536 {
				return nil, errors.New("拼接结果超过 64 KiB")
			}
		case "median", "percentile_cont", "percentile_disc":
			list = append(list, v.(*big.Rat))
		default:
			x := v.(*big.Rat)
			sum.Add(sum, x)
			if a.op != "sum" && a.op != "avg" {
				squares.Add(squares, new(big.Rat).Mul(x, x))
			}
			if sum.Denom().BitLen() > 2048 {
				return nil, errors.New("聚合数值精度超限")
			}
		}
	}
	if a.op == "count" {
		return relRat(n), nil
	}
	if n == 0 {
		return nil, nil
	}
	switch a.op {
	case "sum":
		return relBound(sum)
	case "avg":
		return relBound(sum.Quo(sum, relRat(n)))
	case "string_agg":
		return text.String(), nil
	case "median", "percentile_cont", "percentile_disc":
		slices.SortFunc(list, func(a, b *big.Rat) int { return a.Cmp(b) })
		return exactPercentile(a, n, func(i int) (*big.Rat, error) { return list[i], nil })
	case "variance", "var_samp", "var_pop", "stddev", "stddev_samp", "stddev_pop":
		divisor := n
		if !strings.HasSuffix(a.op, "_pop") {
			divisor--
		}
		if divisor == 0 {
			return nil, nil
		}
		v := squares.Sub(squares, sum.Quo(sum.Mul(sum, sum), relRat(n)))
		v.Quo(v, relRat(divisor))
		if strings.HasPrefix(a.op, "stddev") {
			return relMath("sqrt", []any{v})
		}
		return relBound(v)
	}
	return best, nil
}

// exactPercentile 内存及磁盘排序后使用完全相同的分位点和插值规则。
func exactPercentile(a relAgg, n int, at func(int) (*big.Rat, error)) (any, error) {
	end := n - 1
	if a.op == "percentile_disc" {
		end = n
	}
	index := new(big.Rat).Mul(a.fraction, relRat(end))
	k := int(new(big.Int).Quo(index.Num(), index.Denom()).Int64())
	if a.op == "percentile_disc" {
		if k > 0 && index.IsInt() {
			k--
		}
		return at(k)
	}
	v, e := at(k)
	if e != nil {
		return nil, e
	}
	if index.IsInt() {
		return v, nil
	}
	next, e := at(k + 1)
	if e != nil {
		return nil, e
	}
	delta := new(big.Rat).Sub(next, v)
	delta.Mul(delta, index.Sub(index, relRat(k)))
	return relBound(delta.Add(delta, v))
}

// relGroups 生成分组清单。掩码最低位对应最后一列，区分真实 NULL 与汇总层级补空。
func relGroups(cols []RelColumn, op, keys string) ([]int, []int, error) {
	var all, sets []int
	if op == "groupingSets" {
		var groups [][]int
		for _, part := range strings.Split(keys, ";") {
			ids, err := relFind(cols, part)
			if err != nil {
				return nil, nil, err
			}
			groups = append(groups, ids)
			for _, i := range ids {
				if !slices.Contains(all, i) {
					all = append(all, i)
				}
			}
		}
		if len(groups) > 32 || len(all) > 12 {
			return nil, nil, errors.New("分组集超过预算")
		}
		for _, group := range groups {
			mask := 0
			for _, i := range all {
				mask *= 2
				if !slices.Contains(group, i) {
					mask++
				}
			}
			sets = append(sets, mask)
		}
	} else {
		var err error
		all, err = relFind(cols, keys)
		if err != nil {
			return nil, nil, err
		}
		if len(all) > 12 || op == "cube" && len(all) > 6 {
			return nil, nil, errors.New("分组维度过多")
		}
		sets = []int{0}
		if op == "cube" {
			sets = relIDs(1 << len(all))
		} else if op == "rollup" {
			for i := range all {
				sets = append(sets, (1<<(i+1))-1)
			}
		}
	}
	return all, sets, nil
}

// aggregate 同次扫描按稳定顺序分组，聚合列共享该组的行引用，最后再执行 HAVING。
func (r *relRun) aggregate(t RelTable, s RelStep) (RelTable, error) {
	var out RelTable
	if len(s.Args) < 2 {
		return out, errors.New("请指定分组与聚合列")
	}
	keys, sets, err := relGroups(t.Columns, s.Op, s.Args[0])
	if err != nil {
		return out, err
	}
	for _, id := range keys {
		out.Columns = append(out.Columns, t.Columns[id])
	}
	if s.Op != "aggregate" {
		out.Columns = append(out.Columns, relColumn("grouping_id", "integer"))
	}
	aggs := []relAgg{}
	for _, expr := range s.Args[1:] {
		a, e := relAggParse(expr, t.Columns)
		if e != nil {
			return out, e
		}
		if a.name == "" {
			return out, errors.New("每个聚合列需要 AS 名称")
		}
		aggs = append(aggs, a)
		out.Columns = append(out.Columns, relColumn(a.name, a.kind))
	}
	if r.aggSpec != nil {
		*r.aggSpec = aggSpec{keys, sets, aggs}
	}
	if err = r.validate(out); err != nil || r.dry {
		return out, err
	}
	for _, mask := range sets {
		var subset []int
		for j, k := range keys {
			if mask&(1<<(len(keys)-j-1)) == 0 {
				subset = append(subset, k)
			}
		}
		group := map[string]int{}
		buckets := [][][]any{}
		if len(subset) == 0 {
			group[""] = 0
			buckets = append(buckets, nil)
		}
		for _, row := range t.Rows {
			if err = r.check(len(subset) + 1); err != nil {
				return RelTable{}, err
			}
			k := relKey(row, subset)
			i, ok := group[k]
			if !ok {
				i = len(buckets)
				group[k] = i
				buckets = append(buckets, nil)
			}
			buckets[i] = append(buckets[i], row)
		}
		for _, rows := range buckets {
			row := make([]any, len(keys), len(out.Columns))
			for j, k := range keys {
				if slices.Contains(subset, k) {
					row[j] = rows[0][k]
				}
			}
			if s.Op != "aggregate" {
				row = append(row, relRat(mask))
			}
			for _, agg := range aggs {
				v, e := r.relAggValue(agg, rows)
				if e != nil {
					return RelTable{}, e
				}
				row = append(row, v)
			}
			if err = relAppend(&out, row); err != nil {
				return RelTable{}, err
			}
		}
	}
	return out, nil
}

// reshape 把指定类别转换为受控的聚合列，或把多列变换为带字段名的纵向明细。
func (r *relRun) reshape(t RelTable, s RelStep) (RelTable, error) {
	var out RelTable
	a := s.Args
	if s.Op == "pivot" {
		if len(a) < 4 {
			return out, errors.New("透视需要分组、维度、聚合和类别")
		}
		i, err := relSchema(t.Columns).index(a[1])
		if err != nil {
			return out, err
		}
		args := []string{a[0]}
		for _, val := range a[3:] {
			field := "\"" + strings.ReplaceAll(t.Columns[i].ID, "\"", "\"\"") + "\""
			alias := "\"" + strings.ReplaceAll(val, "\"", "\"\"") + "\""
			lit := "'" + strings.ReplaceAll(val, "'", "''") + "'"
			args = append(args, a[2]+" FILTER (WHERE "+field+" = CAST("+lit+" AS "+t.Columns[i].Type+")) AS "+alias)
		}
		return r.aggregate(t, RelStep{Op: "aggregate", Args: args})
	}
	if len(a) != 3 {
		return out, errors.New("逆透视需要字段列表、名称列与值列")
	}
	ids, err := relFind(t.Columns, a[0])
	if err != nil || len(ids) == 0 {
		return out, errors.New("逆透视字段无效")
	}
	typ := t.Columns[ids[0]].Type
	for _, i := range ids {
		typ = commonType(typ, t.Columns[i].Type)
		if typ == "" {
			return out, errors.New("逆透视字段类型不同")
		}
	}
	keep := []int{}
	for i, c := range t.Columns {
		if !slices.Contains(ids, i) {
			keep = append(keep, i)
			out.Columns = append(out.Columns, c)
		}
	}
	out.Columns = append(out.Columns, relColumn(a[1], "string"), relColumn(a[2], typ))
	for _, v := range t.Rows {
		if err = r.check(len(ids)); err != nil {
			return RelTable{}, err
		}
		for _, i := range ids {
			row := make([]any, 0, len(out.Columns))
			for _, k := range keep {
				row = append(row, v[k])
			}
			row = append(row, t.Columns[i].Name, v[i])
			if err = relAppend(&out, row); err != nil {
				return RelTable{}, err
			}
		}
	}
	return out, nil
}
