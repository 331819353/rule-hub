package engine

import (
	"errors"

	"slices"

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

// windowSpec 保存窗口编译时的类型检查结果。排序只在本分区内生效。
type windowSpec struct {
	keys           []int
	order          relOrder
	frame          relFrame
	op             string
	offset         int
	expr, fallback *relExpr
	agg            relAgg
}

// window 绑定分区、排序、窗口边界和结果列。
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
	return out, r.validate(out)
}
