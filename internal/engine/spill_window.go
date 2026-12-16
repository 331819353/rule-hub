package engine

import (
	"math/big"
	"slices"
)

// windowSpec 保存与内存窗口相同的类型检查结果。排序只在本分区内生效。
type windowSpec struct {
	keys           []int
	order          relOrder
	frame          relFrame
	op             string
	offset         int
	expr, fallback *relExpr
	agg            relAgg
}

// streamWindow 按分区、业务顺序及原序号稳定归并；不将原序号当作并列判断条件。
func streamWindow(t, out *rowStore, s RelStep) error {
	var w windowSpec
	check := relRun{ctx: t.s.ctx, dry: true, windowSpec: &w}
	if _, e := check.window(RelTable{Columns: t.cols}, s); e != nil {
		return e
	}
	cmp := keyed(w.keys)
	src, e := t.sorted(func(a, b []any) int {
		if c := cmp(a, b); c != 0 {
			return c
		}
		return w.order.compare(a, b)
	}, true)
	if e != nil {
		return e
	}
	defer src.close()
	result := t.s.table(nil)
	defer result.close()
	for pos := 0; pos < src.n; {
		end, err := src.endGroup(pos, src.n, cmp)
		if err != nil {
			return err
		}
		part := windowPartition{w: w, t: src, start: pos, end: end, left: pos, right: pos, lo: pos, hi: pos, sum: new(big.Rat)}
		if err = part.emit(result); err != nil {
			return err
		}
		pos = end
	}
	src.close()
	return result.restore(out)
}

// windowPartition 的窗口边界单调推进。可加减指标只保留累计状态，行值通过加密分页读取。
type windowPartition struct {
	w                                  windowSpec
	t                                  *rowStore
	start, end, left, right, lo, hi, n int
	sum                                *big.Rat
	groups                             *rowStore
	last                               any
	initialized                        bool
	deque                              []int32
}

// boundary 返回左闭右开边界。GROUPS 查分组首行索引，数值 RANGE 通过前进游标定位并列区间。
func (p *windowPartition) boundary(i, group, peer, next, delta, side int, row []any) (int, error) {
	if delta == -relInfinity {
		return p.start, nil
	}
	if delta == relInfinity {
		return p.end, nil
	}
	switch p.w.frame.mode {
	case "rows":
		return max(p.start, min(p.end, i+delta+side)), nil
	case "groups":
		j := group + delta + side
		if j < 0 {
			return p.start, nil
		}
		if j >= p.groups.n {
			return p.end, nil
		}
		r, e := p.groups.at(j)
		if e != nil {
			return 0, e
		}
		return r[0].(int), nil
	}
	if delta == 0 || row[p.w.order[0].index] == nil {
		if side == 0 {
			return peer, nil
		}
		return next, nil
	}
	key := p.w.order[0]
	if key.desc {
		delta = -delta
	}
	target := new(big.Rat).Add(row[key.index].(*big.Rat), relRat(delta))
	pos := &p.left
	if side == 1 {
		pos = &p.right
	}
	for *pos < p.end {
		r, e := p.t.at(*pos)
		if e != nil {
			return 0, e
		}
		if r[key.index] == nil {
			if !key.nullsFirst {
				break
			}
		} else {
			c := r[key.index].(*big.Rat).Cmp(target)
			if key.desc {
				c = -c
			}
			if c >= side {
				break
			}
		}
		*pos++
	}
	return *pos, nil
}

// term 在窗口移动时统一处理过滤与 NULL，避免把无效行计入分母。
func (p *windowPartition) term(i int) (any, error) {
	r, e := p.t.at(i)
	if e != nil {
		return nil, e
	}
	if pred := p.w.agg.filter; pred != nil {
		ok, e := pred.eval(r)
		if e != nil || ok != true {
			return nil, e
		}
	}
	return p.w.agg.value.eval(r)
}

// slide 维护可逆和及计数，极值通过单调行号队列取得。非可逆统计按完整窗口区间精确重算。
func (p *windowPartition) slide(lo, hi int) (any, error) {
	if p.initialized && lo == p.lo && hi == p.hi {
		return p.last, nil
	}
	op := p.w.agg.op
	if p.w.agg.distinct || !slices.Contains([]string{"count", "sum", "avg", "min", "max"}, op) {
		p.lo, p.hi = lo, hi
		return p.t.stat(p.w.agg, lo, hi)
	}
	extreme := op == "min" || op == "max"
	if extreme {
		for len(p.deque) > 0 && int(p.deque[0]) < lo {
			p.deque = p.deque[1:]
		}
	} else {
		for j := p.lo; j < min(lo, p.hi); j++ {
			v, e := p.term(j)
			if e != nil {
				return nil, e
			}
			if v == nil {
				continue
			}
			p.n--
			if op != "count" {
				p.sum.Sub(p.sum, v.(*big.Rat))
			}
		}
	}
	for j := max(p.hi, lo); j < hi; j++ {
		v, e := p.term(j)
		if e != nil {
			return nil, e
		}
		if v == nil {
			continue
		}
		if extreme {
			for len(p.deque) > 0 {
				prev, e := p.term(int(p.deque[len(p.deque)-1]))
				if e != nil {
					return nil, e
				}
				c := relCompare(prev, v)
				if op == "min" && c < 0 || op == "max" && c > 0 {
					break
				}
				p.deque = p.deque[:len(p.deque)-1]
			}
			p.deque = append(p.deque, int32(j))
		} else {
			p.n++
			if op != "count" {
				p.sum.Add(p.sum, v.(*big.Rat))
				if _, e = relBound(p.sum); e != nil {
					return nil, e
				}
			}
		}
	}
	p.lo, p.hi = lo, hi
	if extreme {
		if len(p.deque) == 0 {
			return nil, nil
		}
		return p.term(int(p.deque[0]))
	}
	if op == "count" {
		return relRat(p.n), nil
	}
	if p.n == 0 {
		return nil, nil
	}
	if op == "avg" {
		return relBound(new(big.Rat).Quo(p.sum, relRat(p.n)))
	}
	return new(big.Rat).Set(p.sum), nil
}

// emit 只为 GROUPS 建立可溢写的组首索引。排名、分布、前后值和聚合都使用同一完整分区。
func (p *windowPartition) emit(out *rowStore) error {
	w := p.w
	if w.frame.mode == "groups" {
		p.groups = p.t.s.table(nil)
		defer p.groups.close()
		for i := p.start; i < p.end; {
			if e := p.groups.add([]any{i}); e != nil {
				return e
			}
			next, e := p.t.endGroup(i, p.end, w.order.compare)
			if e != nil {
				return e
			}
			i = next
		}
	}
	group, peer, next := -1, p.start, p.start
	size := p.end - p.start
	return p.t.scan(p.start, p.end, func(i int, row []any) error {
		var e error
		if i == next {
			group++
			peer = i
			next, e = p.t.endGroup(i, p.end, w.order.compare)
			if e != nil {
				return e
			}
		}
		var value any
		pos := i - p.start
		switch w.op {
		case "rank":
			value = relRat(peer - p.start + 1)
		case "row_number":
			value = relRat(pos + 1)
		case "dense_rank":
			value = relRat(group + 1)
		case "percent_rank":
			value = big.NewRat(int64(peer-p.start), int64(max(1, size-1)))
		case "cume_dist":
			value = big.NewRat(int64(next-p.start), int64(size))
		case "ntile":
			width, extra := size/w.offset, size%w.offset
			if pos < (width+1)*extra {
				value = relRat(pos/(width+1) + 1)
			} else {
				value = relRat(extra + 1 + (pos-(width+1)*extra)/width)
			}
		default:
			lo, hi := p.start, p.end
			if w.op != "lag" && w.op != "lead" {
				lo, e = p.boundary(i, group, peer, next, w.frame.lo, 0, row)
				if e != nil {
					return e
				}
				hi, e = p.boundary(i, group, peer, next, w.frame.hi, 1, row)
				if e != nil {
					return e
				}
			}
			if w.op == "aggregate" {
				value, e = p.slide(lo, hi)
				p.last = value
				p.initialized = true
			} else {
				idx := lo
				switch w.op {
				case "lag":
					idx = i - w.offset
				case "lead":
					idx = i + w.offset
				case "last_value":
					idx = hi - 1
				case "nth_value":
					idx += w.offset - 1
				}
				if idx >= lo && idx < hi {
					v, err := p.t.at(idx)
					if err != nil {
						return err
					}
					value, e = w.expr.eval(v)
				} else if w.fallback != nil {
					value, e = w.fallback.eval(row)
				}
			}
		}
		if e != nil {
			return e
		}
		return out.add(append(slices.Clip(row[:len(row)-1]), value, row[len(row)-1]))
	})
}
