package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// pushMetric 保存分组所需的最小投影。月份和维度沿用指标的文本比较，数值从不经浮点转换。
func (r *OperatorRun) pushMetric(ctx context.Context, n OperatorNode, keys []string, month string, raw any) error {
	if r.metric == nil {
		r.metric = newSpillScope(ctx)
	}
	r.metric.ctx = ctx
	f := r.large[n.ID]
	if f == nil {
		f = r.metric.table(nil)
		r.large[n.ID] = f
	}
	row := make([]any, len(keys)+2)
	row[0] = month
	for j, k := range keys {
		row[j+1] = k
	}
	if raw != nil {
		if _, precise := raw.(*big.Rat); !precise || n.Input.Op == "distinct" {
			raw = fmt.Sprint(raw)
		}
		row[len(row)-1] = raw
	}
	return f.add(row)
}

// compareDimensions 按月份及对象键对齐，维度前缀可用于多对一关联。
func compareDimensions(a, b []any) int {
	for i := 0; i < min(len(a), len(b)); i++ {
		if c := strings.Compare(a[i].(string), b[i].(string)); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(a), len(b))
}

// dimensionStrings 还原对象字段，保持空维度为 nil，与旧指标的签名一致。
func dimensionStrings(a []any) []string {
	var keys []string
	for _, k := range a {
		keys = append(keys, k.(string))
	}
	return keys
}

// foldMetric 逐个连续键归约。精确去重只持有前一个非空值，AVG 状态保留分子与笔数至整组完成。
func (r *OperatorRun) foldMetric(ctx context.Context, n OperatorNode, totals map[string][]Rollup) error {
	f := r.large[n.ID]
	if f == nil {
		return nil
	}
	f.s.ctx = ctx
	defer f.close()
	in := *n.Input
	last := 1 + len(in.By)
	distinct := in.Op == "distinct"
	order := func(a, b []any) int {
		c := compareDimensions(a[:last], b[:last])
		if !distinct || c != 0 {
			return c
		}
		return relCompare(a[last], b[last])
	}
	sorted, e := f.sorted(order, false)
	if e != nil {
		return e
	}
	defer sorted.close()
	delete(r.large, n.ID)
	reduced := r.metric.table(nil)
	var group *groupValue
	var previous []any
	// 组数超过交付上限后继续用有序流参与公式、排名和筛选。
	flush := func() error {
		if group == nil {
			return nil
		}
		row := []any{group.month, group.v, group.n}
		row = append(row, previous[1:last]...)
		return reduced.add(row)
	}
	e = sorted.scan(0, sorted.n, func(_ int, row []any) error {
		fresh := previous == nil || compareDimensions(previous[:last], row[:last]) != 0
		if fresh {
			if e := flush(); e != nil {
				return e
			}
			group = &groupValue{month: row[0].(string), v: new(big.Rat)}
		}
		raw := row[last]
		if distinct {
			if raw != nil {
				group.n++
				if fresh || previous[last] != raw {
					group.v.Add(group.v, big.NewRat(1, 1))
				}
			}
		} else if e := in.addValue(group, raw); e != nil {
			return e
		}
		previous = row
		return nil
	})
	if e != nil {
		return e
	}
	if e = flush(); e != nil {
		return e
	}
	if reduced.n > MaxOperatorGroups {
		if _, pushed := totals[in.InputKey()]; pushed {
			return errors.New("下推与 Go 分组数不一致或下推超过预算")
		}
		r.large[n.ID] = reduced
		r.Stats.Groups += reduced.n
		return nil
	}
	defer reduced.close()
	return reduced.scan(0, reduced.n, func(_ int, row []any) error {
		g := readGroup(row, false)
		r.groups[n.ID][measureKey(g.keys, g.month)] = g
		return nil
	})
}

// readGroup 解码归约行。小分组留给公共核对流程计算平均值。
func readGroup(row []any, avg bool) *groupValue {
	g := &groupValue{month: row[0].(string), v: row[1].(*big.Rat), n: row[2].(int), keys: dimensionStrings(row[3:])}
	if avg {
		g.v = new(big.Rat).Quo(g.v, big.NewRat(int64(g.n), 1))
	}
	return g
}

// metricOrder 保持交付期次、业务值、对象键、来源的排序规则，业务排名只比较数值。
func metricOrder(order string) rowCompare {
	return func(a, b []any) int {
		if a[0] != b[0] {
			return strings.Compare(a[0].(string), b[0].(string))
		}
		if order != "" {
			if c := relCompare(a[1], b[1]); c != 0 {
				if order == "asc" {
					return c
				}
				return -c
			}
		}
		if c := compareDimensions(a[10:], b[10:]); c != 0 {
			return c
		}
		return cmp.Compare(a[6].(int), b[6].(int))
	}
}

// saveMetric 将展示状态和两侧证据与精确值一同写入可回读流，避免分支污染。
func saveMetric(out *rowStore, v operatorValue) error {
	row := []any{v.Period, v.number, v.Rows[0], v.Components[0], nil, nil, v.Side, v.Rank, v.Notice, v.Tone}
	if len(v.Rows) > 1 {
		row[4], row[5] = v.Rows[1], v.Components[1]
	}
	for _, k := range v.Object {
		row = append(row, k)
	}
	return out.add(row)
}

// loadMetric 只在计算当前行或交付时构造完整对象。
func loadMetric(row []any) operatorValue {
	v := operatorValue{number: row[1].(*big.Rat)}
	v.Period, v.Exact, v.Object = row[0].(string), v.number.RatString(), dimensionStrings(row[10:])
	v.Rows = []int{row[2].(int)}
	v.Components = []string{row[3].(string)}
	if row[4] != nil {
		v.Rows = append(v.Rows, row[4].(int))
		v.Components = append(v.Components, row[5].(string))
	}
	v.Side, v.Rank, v.Notice, v.Tone = row[6].(int), row[7].(int), row[8].(string), row[9].(string)
	return v
}

// orderedGroups 将小侧转换为同序的只读流，仅临时流由调用方负责关闭。
func (r *OperatorRun) orderedGroups(id string) (*rowStore, error) {
	if f := r.large[id]; f != nil {
		return f, nil
	}
	f := r.metric.table(nil)
	defer f.close()
	for _, g := range r.groups[id] {
		row := []any{g.month, g.v, g.n}
		for _, k := range g.keys {
			row = append(row, k)
		}
		if e := f.add(row); e != nil {
			return nil, e
		}
	}
	return f.sorted(func(a, b []any) int {
		if a[0] != b[0] {
			return relCompare(a[0], b[0])
		}
		return compareDimensions(a[3:], b[3:])
	}, false)
}

// findPeriod 通过有序的月份与对象定位行。跨期不会用物理前一行补缺失月份。
func findPeriod(f *rowStore, period string, keys []any, start int, lo int) ([]any, int, error) {
	hi := f.n
	for lo < hi {
		mid := (lo + hi) / 2
		row, e := f.at(mid)
		if e != nil {
			return nil, lo, e
		}
		c := strings.Compare(row[0].(string), period)
		if c == 0 {
			c = compareDimensions(row[start:], keys)
		}
		if c < 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo == f.n {
		return nil, lo, nil
	}
	row, e := f.at(lo)
	if e != nil {
		return nil, lo, e
	}
	if row[0] != period || compareDimensions(row[start:], keys) != 0 {
		return nil, lo, nil
	}
	return row, lo, nil
}

// periodLookup 按源月份重置目标游标。每月首次定位后顺序归并，以免逐行随机解密远处的分块。
type periodLookup struct {
	source string
	pos    int
}

// next 每次命中后推进，当前月份对象键单调且唯一。跨月重新定位，缺少对应键时返回空值。
func (p *periodLookup) next(f *rowStore, row []any, want string, start int) ([]any, error) {
	month := row[0].(string)
	if month != p.source || p.pos == 0 {
		found, i, e := findPeriod(f, want, row[start:], start, 0)
		p.source, p.pos = month, i+1
		return found, e
	}
	for p.pos < f.n {
		v, e := f.at(p.pos)
		if e != nil {
			return nil, e
		}
		if v[0] != want {
			return nil, nil
		}
		c := compareDimensions(v[start:], row[start:])
		if c > 0 {
			return nil, nil
		}
		p.pos++
		if c == 0 {
			return v, nil
		}
	}
	return nil, nil
}

// largeFormula 共用小数据的精确代数。左右有序流按键归并，跨期和多对一必须完整匹配。
func (r *OperatorRun) largeFormula(n OperatorNode) (*rowStore, error) {
	m := *n.Calc
	out := r.metric.table(nil)
	var inputs []*rowStore
	for _, id := range n.Parents {
		f, e := r.orderedGroups(id)
		if e != nil {
			return nil, e
		}
		if r.large[id] == nil {
			defer f.close()
		}
		inputs = append(inputs, f)
	}
	left := inputs[0]
	if left.n == 0 && (!isUnion(m) || inputs[1].n == 0) {
		return nil, errors.New("没有可核对的记录")
	}
	if m.Right != nil && !isUnion(m) && m.Join == "" && left.n != inputs[1].n {
		return nil, errors.New("关联两侧对象不一致")
	}
	shift := map[string]int{"mom": -1, "yoy": -12}[m.Formula]
	latest := ""
	if shift != 0 {
		last, e := left.at(left.n - 1)
		if e != nil {
			return nil, e
		}
		latest = last[0].(string)
	}
	cursor := 0
	var lookup periodLookup
	for side, src := range inputs {
		if side > 0 && !isUnion(m) {
			break
		}
		avg := r.large[n.Parents[side]] != nil && m.Inputs()[side].Op == "avg"
		e := src.scan(0, src.n, func(_ int, row []any) error {
			g := readGroup(row, avg)
			var rhs *groupValue
			if shift != 0 {
				want := comparePeriod(latest, shift)
				if g.month != latest {
					want = latest
				}
				found, e := lookup.next(left, row, want, 3)
				if e != nil {
					return e
				}
				if found == nil {
					return errors.New("有对象缺少当期或基期数据")
				}
				if g.month != latest {
					return nil
				}
				rhs = readGroup(found, avg)
			} else if m.Right != nil && !isUnion(m) {
				keys := row[3:]
				if m.Join == "manyToOne" {
					if len(m.Right.By) >= len(keys) {
						return errors.New("关联键粒度无效")
					}
					keys = keys[:len(m.Right.By)]
				}
				right := inputs[1]
				for cursor < right.n {
					x, e := right.at(cursor)
					if e != nil {
						return e
					}
					c := strings.Compare(x[0].(string), g.month)
					if c == 0 {
						c = compareDimensions(x[3:], keys)
					}
					if c < 0 {
						cursor++
						continue
					}
					if c == 0 {
						rhs = readGroup(x, r.large[n.Parents[1]] != nil && m.Right.Op == "avg")
					}
					break
				}
			}
			v, e := calculateValue(m, g, rhs)
			if e != nil {
				return e
			}
			if isUnion(m) {
				v.Side = side + 1
			}
			return saveMetric(out, v)
		})
		if e != nil {
			return nil, e
		}
	}
	if isUnion(m) {
		defer out.close()
		sorted, e := out.sorted(metricOrder(""), false)
		if e != nil {
			return nil, e
		}
		if m.Formula == "unionAll" {
			return sorted, nil
		}
		defer sorted.close()
		return metricDistinct(sorted)
	}
	return out, nil
}

// metricDistinct 同一对象最多包含两个来源，按原顺序比较值并合并证据。计算过的流先按对象聚集，再按原顺序恢复。
func metricDistinct(src *rowStore) (*rowStore, error) {
	order := metricOrder("")
	sorted, e := src.sorted(func(a, b []any) int { return order(a[:len(a)-1], b[:len(b)-1]) }, true)
	if e != nil {
		return nil, e
	}
	defer sorted.close()
	work := src.s.table(nil)
	defer work.close()
	var prev []any
	flush := func() error {
		if prev == nil {
			return nil
		}
		return work.add(prev)
	}
	e = sorted.scan(0, sorted.n, func(_ int, row []any) error {
		end := len(row) - 1
		if prev != nil && row[0] == prev[0] && compareDimensions(prev[10:end], row[10:end]) == 0 && relCompare(prev[1], row[1]) == 0 {
			if prev[6] != row[6] && prev[6] != 3 {
				prev[6], prev[4], prev[5] = 3, row[2], row[3]
			}
			return nil
		}
		if err := flush(); err != nil {
			return err
		}
		prev = append([]any(nil), row...)
		return nil
	})
	if e != nil {
		return nil, e
	}
	if e = flush(); e != nil {
		return nil, e
	}
	out := src.s.table(nil)
	if e = work.restore(out); e != nil {
		return nil, e
	}
	return out, nil
}

// metricPeriod 实现严格的自然月前后期，缺期、重复对象或期间为空都阻止交付。
func metricPeriod(src *rowStore, s OperatorStep) (*rowStore, error) {
	sorted, e := src.sorted(metricOrder(""), false)
	if e != nil {
		return nil, e
	}
	defer sorted.close()
	out := src.s.table(nil)
	if src.n == 0 {
		return out, nil
	}
	first, e := sorted.at(0)
	if e != nil {
		return nil, e
	}
	last, e := sorted.at(src.n - 1)
	if e != nil {
		return nil, e
	}
	low, high := first[0].(string), last[0].(string)
	var prev []any
	var lookup periodLookup
	delta := s.N
	if s.Op == "lag" {
		delta = -delta
	}
	e = sorted.scan(0, src.n, func(_ int, row []any) error {
		if low == "" || prev != nil && prev[0] == row[0] && compareDimensions(prev[10:], row[10:]) == 0 {
			return errors.New("月份窗口含重复键或缺少期间")
		}
		prev = row
		wanted := comparePeriod(row[0].(string), delta)
		if wanted < low || wanted > high {
			return nil
		}
		x, e := lookup.next(sorted, row, wanted, 10)
		if e != nil {
			return e
		}
		if x == nil {
			return errors.New("窗口内缺少必要月份")
		}
		next := append([]any(nil), x...)
		next[0], next[7], next[8], next[9] = row[0], 0, "", ""
		return out.add(next)
	})
	if e != nil {
		return nil, e
	}
	if out.n == 0 {
		return nil, errors.New("没有完整的月份窗口")
	}
	return out, nil
}

// largeStep 每个节点只读取父流，按月重置名次和截取位置。自定义版本递归复用相同的执行语义。
func largeStep(src *rowStore, s OperatorStep) (*rowStore, error) {
	out := src.s.table(nil)
	switch s.Op {
	case "custom":
		if s.Custom == nil || len(s.Custom.Steps) == 0 {
			return nil, errors.New("缺少自定义算子版本")
		}
		work := src
		for _, step := range s.Custom.Steps {
			next, e := largeStep(work, step)
			if work != src {
				work.close()
			}
			if e != nil {
				return nil, fmt.Errorf("「%s」%w", s.Custom.Name, e)
			}
			work = next
		}
		return work, nil
	case "lag", "lead":
		return metricPeriod(src, s)
	case "distinct":
		return metricDistinct(src)
	case "sort", "rank", "rowNumber", "denseRank":
		sorted, e := src.sorted(metricOrder(s.Order), false)
		if e != nil {
			return nil, e
		}
		defer sorted.close()
		src = sorted
	case "limit":
		if s.N <= 0 {
			return nil, errors.New("截取笔数无效")
		}
	}
	latest := ""
	if s.Op == "latest" && src.n > 0 {
		last, e := src.at(src.n - 1)
		if e != nil {
			return nil, e
		}
		latest = last[0].(string)
	}
	var prev []any
	var cutoff any
	var pos, rank int
	err := src.scan(0, src.n, func(_ int, row []any) error {
		if prev == nil || prev[0] != row[0] {
			pos, rank, cutoff = 0, 0, nil
		}
		pos++
		changed := pos == 1 || relCompare(row[1], prev[1]) != 0
		prev = row
		switch s.Op {
		case "latest":
			if row[0] != latest {
				return nil
			}
		case "offset":
			if pos <= s.N {
				return nil
			}
		case "limit":
			if pos == s.N {
				cutoff = row[1]
			}
			if pos > s.N && (!s.Ties || relCompare(cutoff, row[1]) != 0) {
				return nil
			}
		case "sort", "rank", "rowNumber", "denseRank":
			if s.Op == "denseRank" && changed {
				rank++
			}
			if s.Op == "rank" && changed || s.Op == "rowNumber" {
				rank = pos
			}
			row = append([]any(nil), row...)
			row[7] = rank
		case "compute", "having", "threshold":
			next, e := applyStep([]operatorValue{loadMetric(row)}, s)
			if e != nil || len(next) == 0 {
				return e
			}
			return saveMetric(out, next[0])
		default:
			return errors.New("无法执行未知算子")
		}
		return out.add(row)
	})
	return out, err
}
