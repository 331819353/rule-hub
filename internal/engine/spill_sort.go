package engine

import (
	"container/heap"
	"slices"
	"sort"
)

// rowCompare 只比较业务键，稳定归并使用来源次序打破平局，不改变窗口并列定义。
type rowCompare func(a, b []any) int
type mergeHead struct {
	i, until int
	batch    rowCache
	row      []any
}
type mergeQueue struct {
	heads   []*mergeHead
	compare rowCompare
}

// Len 返回未耗尽的有序段数。
func (q mergeQueue) Len() int { return len(q.heads) }

// Less 使用原有序段位置保持相等行稳定。
func (q mergeQueue) Less(i, j int) bool {
	a, b := q.heads[i], q.heads[j]
	c := q.compare(a.row, b.row)
	return c < 0 || c == 0 && a.i < b.i
}

// Swap 只交换游标指针。
func (q mergeQueue) Swap(i, j int) { q.heads[i], q.heads[j] = q.heads[j], q.heads[i] }

// Push 加入一个就绪的段首。
func (q *mergeQueue) Push(v any) { q.heads = append(q.heads, v.(*mergeHead)) }

// Pop 弹出空段，解除对解码页的引用。
func (q *mergeQueue) Pop() any {
	n := len(q.heads) - 1
	v := q.heads[n]
	q.heads[n] = nil
	q.heads = q.heads[:n]
	return v
}

// advance 只在跨块时读取文件，避免多路归并频繁淘汰缓存。
func (h *mergeHead) advance(f *rowStore) error {
	if h.i >= h.batch.first+len(h.batch.rows) {
		b, e := f.page(h.i)
		if e != nil {
			return e
		}
		h.batch = b
	}
	h.row = h.batch.rows[h.i-h.batch.first]
	return nil
}

// mergeRuns 每个输入段最多驻留一批，完整合并后才能释放上一轮文件。
func (f *rowStore) mergeRuns(out *rowStore, ends []int, compare rowCompare) error {
	q := mergeQueue{compare: compare}
	for j := 1; j < len(ends); j++ {
		h := &mergeHead{i: ends[j-1], until: ends[j]}
		if e := h.advance(f); e != nil {
			return e
		}
		heap.Push(&q, h)
	}
	for q.Len() > 0 {
		h := q.heads[0]
		if e := out.add(h.row); e != nil {
			return e
		}
		h.i++
		if h.i == h.until {
			heap.Pop(&q)
			continue
		}
		if e := h.advance(f); e != nil {
			return e
		}
		heap.Fix(&q, 0)
	}
	return nil
}

// sorted 分段稳定排序后在两份有界暂存间归并。可追加原序号用于分组、窗口和集合恢复输入次序。
func (f *rowStore) sorted(compare rowCompare, number bool) (*rowStore, error) {
	return f.sortRange(0, f.n, compare, number)
}

// sortRange 排序任意子区间，不复制无关分区。
func (f *rowStore) sortRange(lo, hi int, compare rowCompare, number bool) (*rowStore, error) {
	out := f.s.table(f.cols)
	ends := []int{0}
	var buf [][]any
	size := 0
	flush := func() error {
		if len(buf) == 0 {
			return nil
		}
		sort.SliceStable(buf, func(i, j int) bool { return compare(buf[i], buf[j]) < 0 })
		for _, r := range buf {
			if e := out.add(r); e != nil {
				return e
			}
		}
		ends = append(ends, out.n)
		buf = nil
		size = 0
		return nil
	}
	err := f.scan(lo, hi, func(i int, row []any) error {
		if number {
			row = append(slices.Clip(row), i)
		}
		size += rowCost(row)
		f.s.peakBuffer = max(f.s.peakBuffer, size)
		buf = append(buf, row)
		if size >= f.s.res.limits.SortBytes {
			return flush()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err = flush(); err != nil {
		return nil, err
	}
	for len(ends) > 2 {
		next := f.s.table(f.cols)
		groups := []int{0}
		for pos := 0; pos < len(ends)-1; pos += maxMergeInputs {
			if err = out.mergeRuns(next, ends[pos:min(len(ends), pos+maxMergeInputs+1)], compare); err != nil {
				return nil, err
			}
			groups = append(groups, next.n)
		}
		out.close()
		out = next
		ends = groups
	}
	return out, nil
}

// byOrdinal 比较最后一列内置行号。
func byOrdinal(a, b []any) int { return a[len(a)-1].(int) - b[len(b)-1].(int) }

// restore 顺序还原后移除内部列，不将私有行号传入业务表达式。
func (f *rowStore) restore(out *rowStore) error {
	sorted, e := f.sorted(byOrdinal, false)
	if e != nil {
		return e
	}
	defer sorted.close()
	return sorted.scan(0, sorted.n, func(_ int, row []any) error { return out.add(row[:len(row)-1]) })
}

// byKeys 对两份结构的关联键做等价排序，空值作为单独的分组。
func byKeys(a, b []any, left, right []int) int {
	for i, j := range left {
		if c := relCompare(a[j], b[right[i]]); c != 0 {
			return c
		}
	}
	return 0
}

// keyed 生成投影键的比较器，省略非键字段。
func keyed(keys []int) rowCompare { return func(a, b []any) int { return byKeys(a, b, keys, keys) } }

// endGroup 找到当前连续等值区间，直接返回半开尾部，允许单个热点键占据整份输入。
func (f *rowStore) endGroup(lo, hi int, compare rowCompare) (int, error) {
	first, e := f.at(lo)
	if e != nil {
		return 0, e
	}
	for j := lo + 1; j < hi; j++ {
		if j%1024 == 0 && f.s.ctx.Err() != nil {
			return 0, f.s.ctx.Err()
		}
		row, e := f.at(j)
		if e != nil {
			return 0, e
		}
		if compare(first, row) != 0 {
			return j, nil
		}
	}
	return hi, nil
}
