package engine

import (
	"context"
	"errors"

	"slices"

	"strings"
)

// RelationStream 按授权来源接收连续批次。同一来源的多个分支复用一份只读输入。
// 调用方必须 defer Close，且仅在所有来源确认到达末页后调用 Walk。
type RelationStream struct {
	scope  *spillScope
	data   map[string]*rowStore
	schema map[string][]Column

	trace map[string]*OperatorTrace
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

	defer func() {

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
	return false
}

// isBinaryStep 限定命名输入仅用于关联和集合节点。
func isBinaryStep(op string) bool {
	return strings.Contains(strings.ToLower(op), "join") || slices.Contains([]string{"unionRows", "unionAllRows", "intersect", "intersectAll", "except", "exceptAll"}, op)
}
