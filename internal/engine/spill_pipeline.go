package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// RelationStream 按授权来源接收连续批次。同一来源的多个分支复用一份只读输入。
// 调用方必须 defer Close，且仅在所有来源确认到达末页后调用 Walk。
type RelationStream struct {
	scope  *spillScope
	data   map[string]*rowStore
	schema map[string][]Column
	saved  map[string]*rowStore
	trace  map[string]*OperatorTrace
}

// NewRelationStream 初始化执行所需的列契约。数据源只保存一次，允许不同指标引用同一个投影。
func NewRelationStream(ctx context.Context, trace map[string]*OperatorTrace, queries ...*Relation) (*RelationStream, error) {
	stream := &RelationStream{scope: newSpillScope(ctx), data: map[string]*rowStore{}, schema: map[string][]Column{}, trace: trace}
	var bind func(*Relation) error
	bind = func(q *Relation) error {
		if q == nil {
			return nil
		}
		if prior := stream.data[q.scanKey()]; prior != nil && !slices.Equal(prior.cols, q.Fields) {
			return errors.New("共用读取的明细投影不一致")
		}
		stream.data[q.scanKey()] = stream.scope.table(q.Fields)
		for _, step := range q.Steps {
			if e := bind(step.Right); e != nil {
				return e
			}
		}
		return nil
	}
	for _, q := range queries {
		if q == nil {
			continue
		}
		if _, e := q.Schema(nil); e != nil {
			return nil, e
		}
		if e := bind(q); e != nil {
			return nil, e
		}
	}
	return stream, nil
}

// Close 回收请求私有的中间结果及文件。
func (s *RelationStream) Close() {
	if s != nil {
		s.scope.close()
		s.data = nil
		s.saved = nil
	}
}

// UpdateStats 聚合各轮排序、暂存与缓冲区的峰值。
func (s *RelationStream) UpdateStats(stats *OperatorStats) {
	stats.PeakTempBytes = max(stats.PeakTempBytes, s.scope.res.peak)
	stats.PeakBufferBytes = max(stats.PeakBufferBytes, s.scope.peakBuffer)
}

// Push 使用封存字段类型逐批解析。空页也必须声明一致的投影，单个外部大批次继续切成小批。
func (s *RelationStream) Push(dataset string, b Result) error {
	f := s.data[dataset]
	if f == nil {
		return nil
	}
	if b.Truncated || b.ScanLimited {
		return errors.New("明细读取不完整")
	}
	if prev, ok := s.schema[dataset]; !ok {
		s.schema[dataset] = slices.Clone(b.Columns)
	} else if !slices.EqualFunc(prev, b.Columns, func(a, b Column) bool { return a.FieldID == b.FieldID && a.Field == b.Field && a.Type == b.Type }) {
		return errors.New("跨页明细结构发生变化")
	}
	q := &Relation{Dataset: dataset, Fields: f.cols}
	for lo := 0; ; lo += 1024 {
		part := b
		part.Rows = b.Rows[lo:min(lo+1024, len(b.Rows))]
		r := relRun{ctx: s.scope.ctx, data: map[string]Result{dataset: part}}
		t, e := r.bindRows(q)
		if e != nil {
			return e
		}
		for _, row := range t.Rows {
			if e = f.add(row); e != nil {
				return e
			}
		}
		if lo+1024 >= len(b.Rows) {
			break
		}
	}
	return nil
}

// Walk 在完整输入上执行按序链，输出按批交给下游且不保留旧批。失败的下游不能获得成功凭证。
func (s *RelationStream) Walk(q *Relation, visit func(RelTable) error) error {
	s.saved = map[string]*rowStore{}
	defer func() {
		s.saved = nil
		for f := range s.scope.files {
			if !s.pinned(f) {
				f.close()
			}
		}
	}()
	f, e := s.evaluate(q)
	if e != nil {
		return e
	}
	if f.n == 0 {
		return visit(RelTable{Columns: f.cols})
	}
	for lo := 0; lo < f.n; {
		p, err := f.page(lo)
		if err != nil {
			return err
		}
		if err = visit(RelTable{Columns: f.cols, Rows: p.rows}); err != nil {
			return err
		}
		lo += len(p.rows)
	}
	return s.scope.ctx.Err()
}

// pinned 检查上游及命名中间流仍有后续消费者。
func (s *RelationStream) pinned(f *rowStore) bool {
	for _, v := range s.data {
		if v == f {
			return true
		}
	}
	for _, v := range s.saved {
		if v == f {
			return true
		}
	}
	return false
}

// run 逐个节点解析并执行，上一份中间表在最后一次使用后立即释放。
func (s *RelationStream) run(q *Relation) (*rowStore, error) {
	t := s.data[q.scanKey()]
	if _, ok := s.schema[q.scanKey()]; !ok || t == nil {
		return nil, errors.New("缺少已完成的来源输入")
	}
	for j, step := range q.Steps {
		if e := s.scope.ctx.Err(); e != nil {
			return nil, e
		}
		started := time.Now()
		var right *rowStore
		var e error
		if step.Right != nil {
			right, e = s.run(step.Right)
			if e != nil {
				return nil, e
			}
		} else if isBinaryStep(step.Op) {
			if len(step.Args) == 0 {
				return nil, errors.New("缺少右侧输入")
			}
			right = s.saved[step.Args[0]]
			step.Args = step.Args[1:]
			step.Right = &Relation{}
			if right == nil {
				return nil, errors.New("缺少命名结果")
			}
		}
		count := t.n
		if right != nil {
			count += right.n
		}
		next := t
		if step.Op == "with" {
			s.saved[step.Args[0]] = t
		} else {
			next, e = s.apply(t, right, step)
		}
		if e != nil {
			return nil, fmt.Errorf("第 %d 个明细步骤 %s，%w", j+1, step.Op, e)
		}
		if s.trace != nil {
			id := fmt.Sprintf("r%d", len(s.trace)+1)
			s.trace[id] = &OperatorTrace{ID: id, Op: step.Op, Input: count, Output: next.n, StartedAt: started.UnixMilli(), FinishedAt: time.Now().UnixMilli(), Nanos: time.Since(started).Nanoseconds()}
		}
		if next != t && !s.pinned(t) {
			t.close()
		}
		if right != nil && !s.pinned(right) {
			right.close()
		}
		t = next
	}
	return t, nil
}

// isBinaryStep 限定命名输入仅用于关联和集合节点。
func isBinaryStep(op string) bool {
	return strings.Contains(strings.ToLower(op), "join") || slices.Contains([]string{"unionRows", "unionAllRows", "intersect", "intersectAll", "except", "exceptAll"}, op)
}

// apply 只对逐行算子复用逐批求值逻辑，所有依赖全局顺序或基数的算子使用完整流。
func (s *RelationStream) apply(t, right *rowStore, step RelStep) (*rowStore, error) {
	dry := relRun{ctx: s.scope.ctx, dry: true}
	var tr RelTable
	if right != nil {
		tr.Columns = right.cols
	}
	columns, e := dry.step(RelTable{Columns: t.cols}, step, tr)
	if e != nil {
		return nil, e
	}
	out := s.scope.table(columns.Columns)
	switch step.Op {
	case "orderBy":
		o, err := relOrdering(t.cols, strings.Join(step.Args, ","))
		if err != nil {
			return nil, err
		}
		return t.sorted(o.compare, false)
	case "limitRows", "limit", "offset":
		n, _ := strconv.Atoi(step.Args[0])
		lo, hi := 0, min(t.n, n)
		if step.Op == "offset" {
			lo, hi = hi, t.n
		}
		e = t.scan(lo, hi, func(_ int, row []any) error { return out.add(row) })
	case "distinctRows", "distinct", "unionRows", "unionAllRows", "intersect", "intersectAll", "except", "exceptAll":
		e = streamSet(t, right, out, step)
	case "join", "joinOn", "crossJoin", "semiJoin", "antiJoin":
		e = streamJoin(t, right, out, step)
	case "aggregate", "cube", "rollup", "groupingSets", "pivot":
		e = streamAggregate(t, out, step)
	case "window":
		e = streamWindow(t, out, step)
	default:
		for i := 0; i < t.n; {
			p, err := t.page(i)
			if err != nil {
				return nil, err
			}
			r := relRun{ctx: s.scope.ctx}
			// 每批最多 1024 行，宽表逆透视按展开倍率进一步切分。
			width := len(p.rows)
			if step.Op == "unpivot" {
				width = min(width, max(1, 4096/len(t.cols)))
			}
			for pos := 0; pos < len(p.rows); pos += width {
				b, err := r.step(RelTable{Columns: t.cols, Rows: p.rows[pos:min(pos+width, len(p.rows))]}, step, RelTable{})
				if err != nil {
					return nil, err
				}
				for _, row := range b.Rows {
					if err = out.add(row); err != nil {
						return nil, err
					}
				}
			}
			i += len(p.rows)
		}
	}
	return out, e
}
