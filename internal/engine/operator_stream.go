package engine

import (
	"context"
	"errors"
	"fmt"

	"slices"
	"time"
)

// OperatorStats 只统计当前执行的数量，不记录任何字段值或来源凭据。
type OperatorStats struct {
	PeakStateBytes  int   `json:"peakStateBytes"`
	PeakBufferBytes int   `json:"peakBufferBytes"`
	PeakTempBytes   int   `json:"peakTempBytes"`
	APIBytes        int   `json:"apiBytes"`
	Millis          int64 `json:"millis"`
	Pages           int   `json:"pages"`
	SourceRows      int   `json:"sourceRows"`
	SourceBytes     int   `json:"sourceBytes"`
	Nodes           int   `json:"nodes"`
	Batches         int   `json:"batches"`
	Rows            int   `json:"rows"`
	Groups          int   `json:"groups"`
	Reads           int   `json:"reads"`
	SQLBlocks       int   `json:"sqlBlocks"`
}

// OperatorTrace 只记录节点 ID、时间与基数。下推的明细数未知时不从聚合行数反推。
type OperatorTrace struct {
	ID, Op                string
	Input, Output         int
	Nanos                 int64
	StartedAt, FinishedAt int64
	// Engine 为 datafusion 时，多个步骤合并执行：没有单独的耗时，起止时间为整条链的起止时间。
	Engine string `json:",omitempty"`
}

// OperatorRun 一次请求独享的聚合状态。输入按数据集顺序消费，完成或终止后不保留明细。
type OperatorRun struct {
	// AllDetailRows 为真时明细输出保留全部行，默认只保留前 DetailRowLimit 行。
	AllDetailRows bool

	graph                 *OperatorGraph
	stream                *RelationStream
	relations             []*Relation
	measures              []Measure
	sources               map[string]*metricInput
	displayBeforeDecision bool
	read                  map[string]bool
	failed                error
	// 分组和去重键可排序回读，不把所有不同值放入常驻映射。
	metric *spillScope

	// details 按 relRows 节点保存明细输出；tables 在 Finish 结束后按指标顺序交付。
	details map[string]*DetailTable
	tables  []DetailTable
	Stats   OperatorStats
	Trace   map[string]*OperatorTrace
}

// NewOperatorRun 为通过审批的指标构造拓扑。请求裁剪后只构造被选中的分支，绝不复用上次状态。
func NewOperatorRun(ms []Measure) (*OperatorRun, error) {
	// 模板中的占位只用于静态类型检查，执行层拒绝把尚未解析的参数当成实际值。
	for _, m := range ms {
		for _, use := range m.ParameterUses() {
			if use.Method != "input" {
				return nil, errors.New("请先解析算子参数")
			}
		}
	}
	g, err := BuildOperatorGraph(ms)
	if err != nil {
		return nil, err
	}
	r := &OperatorRun{details: map[string]*DetailTable{}, graph: g, measures: ms, sources: map[string]*metricInput{}, read: map[string]bool{}}
	r.Stats.Nodes = len(g.Nodes)
	for _, m := range ms {
		for _, in := range m.Inputs() {
			if in.Relation != nil {
				r.relations = append(r.relations, in.Relation)
			}
		}
	}
	r.Trace = make(map[string]*OperatorTrace, len(g.Nodes))
	for _, n := range g.Nodes {
		r.Trace[n.ID] = &OperatorTrace{ID: n.ID, Op: n.Op}
		if n.Op == "aggregate" {
			src := r.sources[n.Dataset]
			if src == nil {
				src = &metricInput{}
				r.sources[n.Dataset] = src
			}
			for _, field := range n.Input.FieldIDs() {
				if !slices.Contains(src.fields, field) {
					src.fields = append(src.fields, field)
				}
			}
		}
	}
	return r, nil
}

// RecordRead 标明来源读取的实际时间区间。时间戳不代表数据源提供了一致快照。
func (r *OperatorRun) RecordRead(dataset string, start, end time.Time) {
	for _, n := range r.graph.Nodes {
		if n.Op == "scan" && n.Dataset == dataset {
			trace := r.Trace[n.ID]
			trace.StartedAt = start.UnixMilli()
			trace.FinishedAt = end.UnixMilli()
		}
	}
}

// ScanOperators 同一授权扫描同步送达各独立试算方案。只有读到末页才提交完成标记，失败后永久作废本次状态。
func ScanOperators(ctx context.Context, dataset string, read func(func(Result) error) error, runs ...*OperatorRun) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var rows int
	var visitErr error
	for _, r := range runs {
		if r.failed != nil {
			return r.failed
		}
		if r.read[dataset] || !slices.ContainsFunc(r.graph.Nodes, func(n OperatorNode) bool { return n.Op == "scan" && n.Dataset == dataset }) {
			return errors.New("数据集未声明或重复扫描")
		}
	}
	err := read(func(batch Result) error {
		if visitErr != nil {
			return visitErr
		}
		rows += max(batch.Examined, len(batch.Rows))
		if batch.Truncated || batch.ScanLimited || rows > streamBudget(ctx).limits.Rows {
			visitErr = errors.New("数据不完整或超过读取预算")
			return visitErr
		}
		for _, r := range runs {
			if visitErr = r.consume(ctx, dataset, batch); visitErr != nil {
				return visitErr
			}
		}
		return nil
	})
	if visitErr != nil {
		err = visitErr
	}
	if err == nil {
		err = ctx.Err()
	}
	for _, r := range runs {
		if err != nil {
			r.failed = err

			r.Close()
			continue
		}
		r.read[dataset] = true
		r.Stats.Reads++
	}
	return err
}

// metricInput 保存授权读取的原始投影。每个来源只暂存一次，筛选、投影和计算均由执行服务完成。
type metricInput struct {
	fields []string
	kinds  map[string]string
	rows   *rowStore
}

// consume 核对当前批次的字段权限和类型，再按固定顺序保存原始单元格。缺失值以 Arrow NULL 传递。
func (r *OperatorRun) consume(ctx context.Context, dataset string, b Result) error {
	cols := map[string]Column{}
	for _, c := range b.Columns {
		cols[c.FieldID] = c
	}
	for _, n := range r.graph.Nodes {
		if n.Dataset != dataset {
			continue
		}
		if n.Op == "project" {
			for _, id := range n.Fields {
				if cols[id].Field == "" {
					return errors.New("必要字段不可见，请核对授权")
				}
			}
		}
		if n.Op == "scan" || n.Op == "project" {
			t := r.Trace[n.ID]
			t.Input += len(b.Rows)
			t.Output += len(b.Rows)
		}
	}
	if err := r.bufferFrame(ctx, dataset, b); err != nil {
		return err
	}
	r.Stats.Batches++
	r.Stats.Rows += len(b.Rows)
	src := r.sources[dataset]
	if src == nil {
		return nil
	}
	if r.metric == nil {
		r.metric = newSpillScope(ctx)
	}
	r.metric.ctx = ctx
	if src.rows == nil {
		src.rows = r.metric.table(nil)
		src.kinds = map[string]string{}
	}
	for _, id := range src.fields {
		if old, ok := src.kinds[id]; ok && old != cols[id].Type {
			return errors.New("跨页指标结构发生变化")
		}
		src.kinds[id] = cols[id].Type
	}
	for _, row := range b.Rows {
		cells := make([]any, len(src.fields))
		for i, id := range src.fields {
			if v := row.Data[cols[id].Field]; v != nil {
				cells[i] = fmt.Sprint(v)
			}
		}
		if err := src.rows.add(cells); err != nil {
			return err
		}
	}
	return nil
}
