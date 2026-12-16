package engine

import (
	"errors"
	"math/big"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// relFrame 将 ROWS、GROUPS 和 RANGE 边界编译为可复用的窗口。默认 RANGE 包括所有并列行。
type relFrame struct {
	mode   string
	lo, hi int
}

const relInfinity = MaxOperatorRows + 1

// parseRelFrame 解析有界偏移和无界标记，区分逻辑窗口、物理行窗口及同值组窗口。
func parseRelFrame(raw string, order relOrder, cols []RelColumn) (relFrame, error) {
	raw = strings.Join(strings.Fields(strings.ToLower(raw)), " ")
	if raw == "" {
		return relFrame{"range", -relInfinity, 0}, nil
	}
	if raw == "all" {
		return relFrame{"rows", -relInfinity, relInfinity}, nil
	}
	mode, rest, hasMode := strings.Cut(raw, " ")
	if !hasMode || !slices.Contains([]string{"rows", "range", "groups"}, mode) {
		mode = "rows"
		rest = raw
	}
	start, end, ok := strings.Cut(strings.TrimPrefix(rest, "between "), " and ")
	if !ok && !strings.HasPrefix(rest, "between ") {
		end = "current row"
		ok = true
	}
	parse := func(v string) (int, bool) {
		switch v {
		case "unbounded preceding":
			return -relInfinity, true
		case "unbounded following":
			return relInfinity, true
		case "current row":
			return 0, true
		}
		n, part, ok := strings.Cut(v, " ")
		x, e := strconv.Atoi(n)
		if !ok || e != nil || x < 0 || x > MaxOperatorRows {
			return 0, false
		}
		if part == "preceding" {
			return -x, true
		}
		return x, part == "following"
	}
	a, v := parse(start)
	b, w := parse(end)
	if !ok || !v || !w || a > b || a == relInfinity || b == -relInfinity {
		return relFrame{}, errors.New("窗口请指定 ALL 或 ROWS、GROUPS、RANGE BETWEEN 起点 AND 终点")
	}
	if mode == "range" && (a != -relInfinity && a != 0 || b != relInfinity && b != 0) && (len(order) != 1 || !relNumber(cols[order[0].index].Type)) {
		return relFrame{}, errors.New("带偏移的 RANGE 仅支持一个数值排序字段")
	}
	return relFrame{mode, a, b}, nil
}

// bounds 返回左闭右开的区间。GROUPS 按并列组定位，RANGE 对单列数值按排序方向二分查找。
func (f relFrame) bounds(i, group int, starts []int, order relOrder, rows [][]any) (int, int) {
	size := len(rows)
	if f.mode == "rows" {
		return min(size, max(0, i+f.lo)), max(0, min(size, i+f.hi+1))
	}
	if f.mode == "groups" {
		return starts[min(len(starts)-1, max(0, group+f.lo))], starts[min(len(starts)-1, max(0, group+f.hi+1))]
	}
	bound := func(delta, side int) int {
		if delta == -relInfinity {
			return 0
		}
		if delta == relInfinity {
			return size
		}
		if delta == 0 || rows[i][order[0].index] == nil {
			return starts[group+side]
		}
		key := order[0]
		if key.desc {
			delta = -delta
		}
		end := new(big.Rat).Add(rows[i][key.index].(*big.Rat), relRat(delta))
		return sort.Search(size, func(j int) bool {
			v := rows[j][key.index]
			if v == nil {
				return !key.nullsFirst
			}
			cmp := v.(*big.Rat).Cmp(end)
			if key.desc {
				cmp = -cmp
			}
			return cmp >= side
		})
	}
	return bound(f.lo, 0), bound(f.hi, 1)
}

// window 先对每个分区建立稳定的排序索引。只追加结果列，不改变明细顺序，展示顺序须显式 orderBy。
func (r *relRun) window(t RelTable, s RelStep) (RelTable, error) {
	var out RelTable
	a := s.Args
	if len(a) < 4 || len(a) > 5 {
		return out, errors.New("窗口需要别名、函数、分区键和排序")
	}
	keys, err := relFind(t.Columns, a[2])
	if err != nil {
		return out, err
	}
	var order relOrder
	if strings.TrimSpace(a[3]) != "" {
		order, err = relOrdering(t.Columns, a[3])
		if err != nil {
			return out, err
		}
	}
	frame := ""
	if len(a) == 5 {
		frame = a[4]
	}
	bounds, err := parseRelFrame(frame, order, t.Columns)
	if err != nil {
		return out, err
	}
	p := newRelParser(a[1], t.Columns)
	op := strings.ToLower(p.pop())
	p.require("(")
	kind := "integer"
	offset := 1
	var expr, fallback *relExpr
	var agg relAgg
	switch op {
	case "rank", "row_number", "dense_rank", "percent_rank", "cume_dist":
		if op == "percent_rank" || op == "cume_dist" {
			kind = "decimal"
		}
	case "ntile":
		offset, err = strconv.Atoi(p.pop())
	case "lag", "lead", "first_value", "last_value", "nth_value":
		expr = p.expr(1)
		kind = expr.kind
		if op == "nth_value" {
			p.require(",")
			offset, err = strconv.Atoi(p.pop())
		} else if (op == "lag" || op == "lead") && p.eat(",") {
			offset, err = strconv.Atoi(p.pop())
			if p.eat(",") {
				fallback = p.expr(1)
				kind = commonType(kind, fallback.kind)
				if kind == "" {
					return out, errors.New("窗口默认值和取值类型不兼容")
				}
			}
		}
	default:
		agg, err = relAggParse(a[1], t.Columns)
		if err != nil {
			return out, err
		}
		if agg.name != "" {
			return out, errors.New("窗口别名应放在第一个参数")
		}
		kind = agg.kind
		op = "aggregate"
	}
	if err != nil || offset < 0 || offset == 0 && op != "lag" && op != "lead" || offset > MaxOperatorRows {
		return out, errors.New("窗口偏移或桶数无效")
	}
	if op != "aggregate" {
		p.require(")")
		if e := p.done(); e != nil {
			return out, e
		}
	}
	if len(a) == 5 && op != "aggregate" && !strings.HasSuffix(op, "_value") {
		return out, errors.New("只有聚合及取值函数可指定窗口边界")
	}
	if r.windowSpec != nil {
		*r.windowSpec = windowSpec{keys, order, bounds, op, offset, expr, fallback, agg}
	}
	out.Columns = append(slices.Clone(t.Columns), relColumn(a[0], kind))
	if err = r.validate(out); err != nil || r.dry {
		return out, err
	}
	groups := map[string][]int{}
	for i, row := range t.Rows {
		k := relKey(row, keys)
		groups[k] = append(groups[k], i)
	}
	out.Rows = make([][]any, len(t.Rows))
	textBytes := 0
	for _, ids := range groups {
		sort.SliceStable(ids, func(i, j int) bool { return order.compare(t.Rows[ids[i]], t.Rows[ids[j]]) < 0 })
		size := len(ids)
		rows := make([][]any, size)
		for i, k := range ids {
			rows[i] = t.Rows[k]
		}
		// 对最常用的滑动和、计数、平均采用前缀差，跨页和跨分区均不重复扫描。
		fast := op == "aggregate" && !agg.distinct && agg.filter == nil && slices.Contains([]string{"count", "sum", "avg"}, agg.op)
		var nums []*big.Rat
		var counts []int
		if fast {
			nums = make([]*big.Rat, size+1)
			counts = make([]int, size+1)
			nums[0] = new(big.Rat)
			for i, row := range rows {
				v, e := agg.value.eval(row)
				if e != nil {
					return RelTable{}, e
				}
				counts[i+1] = counts[i]
				nums[i+1] = nums[i]
				if v != nil {
					counts[i+1]++
					if agg.op != "count" {
						nums[i+1] = new(big.Rat).Add(nums[i], v.(*big.Rat))
						if _, e = relBound(nums[i+1]); e != nil {
							return RelTable{}, e
						}
					}
				}
			}
		}
		// 分区内仅建立一次并列边界，累计值、排名和 GROUPS 使用相同的并列定义。
		starts := []int{0}
		for i := 1; i < size; i++ {
			if order.compare(rows[i-1], rows[i]) != 0 {
				starts = append(starts, i)
			}
		}
		starts = append(starts, size)
		dense, rank, peers := 0, 0, 0
		for i, k := range ids {
			if err = r.check(1); err != nil {
				return RelTable{}, err
			}
			if i == peers {
				dense++
				rank = i + 1
				peers = starts[dense]
			}
			first, last := bounds.bounds(i, dense-1, starts, order, rows)
			var value any
			switch op {
			case "row_number":
				value = relRat(i + 1)
			case "rank":
				value = relRat(rank)
			case "dense_rank":
				value = relRat(dense)
			case "percent_rank":
				value = big.NewRat(int64(rank-1), int64(max(1, size-1)))
			case "cume_dist":
				value = big.NewRat(int64(peers), int64(size))
			case "ntile":
				width, extra := size/offset, size%offset
				if i < (width+1)*extra {
					value = relRat(i/(width+1) + 1)
				} else {
					value = relRat(extra + 1 + (i-(width+1)*extra)/width)
				}
			case "lag", "lead", "first_value", "last_value", "nth_value":
				index := first
				switch op {
				case "lag":
					index = i - offset
				case "lead":
					index = i + offset
				case "last_value":
					index = last - 1
				case "nth_value":
					index += offset - 1
				}
				if index >= 0 && index < size && (op == "lag" || op == "lead" || index >= first && index < last) {
					value, err = expr.eval(rows[index])
				} else if fallback != nil {
					value, err = fallback.eval(rows[i])
				}
			case "aggregate":
				if fast {
					n := counts[last] - counts[first]
					if agg.op == "count" {
						value = relRat(n)
					} else if n > 0 {
						v := new(big.Rat).Sub(nums[last], nums[first])
						if agg.op == "avg" {
							v.Quo(v, relRat(n))
						}
						value = v
					}
				} else {
					value, err = r.relAggValue(agg, rows[first:last])
				}
			}
			if err != nil {
				return RelTable{}, err
			}
			if v, ok := value.(string); ok {
				textBytes += len(v)
				if textBytes > 64<<20 {
					return RelTable{}, errors.New("窗口文本超过暂存预算")
				}
			}
			out.Rows[k] = append(slices.Clone(rows[i]), value)
		}
	}
	return out, nil
}
