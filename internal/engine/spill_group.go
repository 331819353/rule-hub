package engine

import (
	"context"
	"math/big"
	"slices"
	"strings"
)

// aggSpec 复用已按字段授权和类型检查的分组集掩码、表达式及聚合规则。
type aggSpec struct {
	keys, sets []int
	aggs       []relAgg
}

// streamAggregate 按分组键稳定排序，将同组所有页面作为一个连续区间计算。每个分组集恢复首次出现的顺序。
func streamAggregate(t, out *rowStore, s RelStep) error {
	var spec aggSpec
	check := relRun{dry: true, ctx: t.s.ctx, aggSpec: &spec}
	if _, e := check.step(RelTable{Columns: t.cols}, s, RelTable{}); e != nil {
		return e
	}
	for _, mask := range spec.sets {
		var keys []int
		for j, k := range spec.keys {
			if mask&(1<<(len(spec.keys)-1-j)) == 0 {
				keys = append(keys, k)
			}
		}
		src, dst := t, out
		var e error
		if len(keys) > 0 {
			src, e = t.sorted(keyed(keys), true)
			if e != nil {
				return e
			}
			dst = t.s.table(nil)
		}
		for i := 0; i < src.n || i == 0 && len(keys) == 0; {
			end := src.n
			row := make([]any, len(spec.keys), len(out.cols)+1)
			ordinal := 0
			if len(keys) > 0 {
				end, e = src.endGroup(i, src.n, keyed(keys))
				if e != nil {
					return e
				}
				first, err := src.at(i)
				if err != nil {
					return err
				}
				ordinal = first[len(first)-1].(int)
				for j, k := range spec.keys {
					if slices.Contains(keys, k) {
						row[j] = first[k]
					}
				}
			}
			if s.Op != "aggregate" && s.Op != "pivot" {
				row = append(row, relRat(mask))
			}
			for _, agg := range spec.aggs {
				v, err := src.stat(agg, i, end)
				if err != nil {
					return err
				}
				row = append(row, v)
			}
			if len(keys) > 0 {
				row = append(row, ordinal)
			}
			if e = dst.add(row); e != nil {
				return e
			}
			if len(keys) == 0 {
				break
			}
			i = end
		}
		if len(keys) > 0 {
			src.close()
			if e = dst.restore(out); e != nil {
				return e
			}
			dst.close()
		}
	}
	return nil
}

// stat 在有界行区间上运算。只有 DISTINCT、精确分位和中位数需要保存全部取值，超出小批时进入外部排序。
func (t *rowStore) stat(agg relAgg, lo, hi int) (any, error) {
	if e := t.s.res.charge(t.s.ctx, hi-lo); e != nil {
		return nil, e
	}
	r := relRun{ctx: t.s.ctx}
	quantile := agg.op == "median" || strings.HasPrefix(agg.op, "percentile_")
	if hi-lo <= 256 || !agg.distinct && !quantile {
		return r.aggregateValues(agg, hi-lo, func(i int) ([]any, error) { return t.at(lo + i) })
	}
	values := t.s.table(nil)
	defer values.close()
	e := t.scan(lo, hi, func(i int, row []any) error {
		if agg.filter != nil {
			v, e := agg.filter.eval(row)
			if e != nil || v != true {
				return e
			}
		}
		v, err := agg.value.eval(row)
		if err != nil || v == nil {
			return err
		}
		return values.add([]any{v, i})
	})
	if e != nil {
		return nil, e
	}
	if values.n == 0 {
		if agg.op == "count" {
			return relRat(0), nil
		}
		return nil, nil
	}
	sorted, e := values.sorted(keyed([]int{0}), false)
	if e != nil {
		return nil, e
	}
	defer sorted.close()
	values.close()
	if agg.distinct {
		unique := t.s.table(nil)
		defer unique.close()
		var last any
		if e = sorted.scan(0, sorted.n, func(_ int, row []any) error {
			if last != nil && relCompare(last, row[0]) == 0 {
				return nil
			}
			last = row[0]
			return unique.add(row)
		}); e != nil {
			return nil, e
		}
		sorted.close()
		sorted = unique
		if agg.op == "string_agg" {
			sorted, e = unique.sorted(byOrdinal, false)
			if e != nil {
				return nil, e
			}
			defer sorted.close()
		}
	}
	if quantile {
		return exactPercentile(agg, sorted.n, func(i int) (*big.Rat, error) {
			row, e := sorted.at(i)
			if e != nil {
				return nil, e
			}
			return row[0].(*big.Rat), nil
		})
	}
	agg.filter = nil
	agg.distinct = false
	agg.value = &relExpr{op: "field", index: 0, kind: agg.value.kind}
	return r.aggregateValues(agg, sorted.n, sorted.at)
}

// DistinctCounter 供目录预览跨批统计真实重复行，超出工作集时按完整序列化值归并。
type DistinctCounter struct{ values *rowStore }

// NewDistinctCounter 共享同一执行的暂存额度。
func NewDistinctCounter(ctx context.Context) *DistinctCounter {
	return &DistinctCounter{newSpillScope(ctx).table(nil)}
}

// Add 不依靠散列碰撞概率，保留可精确比较的完整值。
func (c *DistinctCounter) Add(v string) error { return c.values.add([]any{v}) }

// Count 在所有批次完成后对相邻的重复值仅计一次。
func (c *DistinctCounter) Count() (int, error) {
	sorted, e := c.values.sorted(keyed([]int{0}), false)
	if e != nil {
		return 0, e
	}
	defer sorted.close()
	n := 0
	last := ""
	e = sorted.scan(0, sorted.n, func(i int, v []any) error {
		s := v[0].(string)
		if i == 0 || last != s {
			n++
		}
		last = s
		return nil
	})
	return n, e
}

// Close 在正常结束和错误返回时释放任务私有文件。
func (c *DistinctCounter) Close() { c.values.s.close() }
