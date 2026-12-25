package engine

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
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

	graph     *OperatorGraph
	stream    *RelationStream
	relations []*Relation
	measures  []Measure
	groups    map[string]map[string]*groupValue
	read      map[string]bool
	failed    error
	// 分组和去重键可排序回读，不把所有不同值放入常驻映射。
	metric *spillScope
	large  map[string]*rowStore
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
	r := &OperatorRun{details: map[string]*DetailTable{}, large: map[string]*rowStore{}, graph: g, measures: ms, groups: map[string]map[string]*groupValue{}, read: map[string]bool{}}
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
		if n.Op == "aggregate" || n.Op == "relAggregate" {
			r.groups[n.ID] = map[string]*groupValue{}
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
			r.groups = nil
			r.Close()
			continue
		}
		r.read[dataset] = true
		r.Stats.Reads++
	}
	return err
}

// matchInput 按授权输出类型比较字面量。与 WHERE 一样，空值不满足普通比较条件。
func matchInput(w Predicate, v any, kind string) (bool, error) {
	if v == nil {
		return false, nil
	}
	if !validComparison(w.Op) {
		return false, errors.New("未知筛选条件")
	}
	raw := fmt.Sprint(v)
	if kind == "integer" || kind == "decimal" {
		a, b := decimalOperand(raw), decimalOperand(w.Value)
		if a == nil || b == nil {
			return false, errors.New("筛选条件不是有效数值")
		}
		return compareOp(a.Cmp(b), w.Op), nil
	}
	return compareOp(strings.Compare(raw, w.Value), w.Op), nil
}

// deriveNumber 使用独立的投影值，防止在一个分支中改变另一分支的原始行、分组键或筛选值。
func deriveNumber(in MeasureInput, row Row, columns map[string]Column) (any, error) {
	v := row.Data[columns[in.Field].Field]
	d := in.Derive
	switch d.Op {
	case "coalesce":
		if v == nil {
			v = d.Value
		}
	case "cast":
		if v != nil && decimalOperand(fmt.Sprint(v)) == nil {
			return nil, errors.New("字段无法转换为十进制数")
		}
	case "case":
		if d.When == nil {
			return nil, errors.New("缺少派生条件")
		}
		c := columns[d.When.Field]
		ok, err := matchInput(*d.When, row.Data[c.Field], c.Type)
		if err != nil {
			return nil, err
		}
		if ok {
			v = d.Value
		}
	default:
		return nil, errors.New("未知数值投影")
	}
	return v, nil
}

// consume 使用批次内的列索引和行掩码执行有向图。分支只读同一份输入，下一批不保留本批数据。
func (r *OperatorRun) consume(ctx context.Context, dataset string, b Result) error {
	columns := map[string]Column{}
	for _, c := range b.Columns {
		columns[c.FieldID] = c
	}
	var nodes []OperatorNode
	for _, n := range r.graph.Nodes {
		if n.Dataset != dataset || operatorRegistry[n.Op].stage == "result" || operatorRegistry[n.Op].stage == "formula" {
			continue
		}
		if n.Op == "project" {
			for _, id := range n.Fields {
				if columns[id].Field == "" {
					return errors.New("必要字段不可见，请核对授权")
				}
			}
		}
		nodes = append(nodes, n)
	}
	if err := r.bufferFrame(ctx, dataset, b); err != nil {
		return err
	}
	r.Stats.Batches++
	r.Stats.Rows += len(b.Rows)
	pass := make(map[string]bool, len(nodes))
	derived := map[string]any{}
	for _, row := range b.Rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, n := range nodes {
			take := n.Op == "scan" || pass[n.Parents[0]]
			pass[n.ID] = take
			if !take {
				continue
			}
			trace := r.Trace[n.ID]
			trace.Input++
			start := time.Now()
			switch n.Op {
			case "filter":
				for _, w := range n.Where {
					c := columns[w.Field]
					ok, err := matchInput(w, row.Data[c.Field], c.Type)
					if err != nil {
						return err
					}
					if !ok {
						pass[n.ID] = false
						break
					}
				}
			case "derive":
				v, err := deriveNumber(*n.Input, row, columns)
				if err != nil {
					return err
				}
				derived[n.ID] = v
			case "aggregate":
				in := *n.Input
				var keys []string
				for _, id := range in.By {
					v := row.Data[columns[id].Field]
					if v == nil {
						return errors.New("关联键缺失")
					}
					keys = append(keys, fmt.Sprint(v))
				}
				month := ""
				if in.Month != "" {
					month = fmt.Sprint(row.Data[columns[in.Month].Field])
					if len(month) >= 10 {
						month = month[:7]
					}
					if _, err := time.Parse("2006-01", month); err != nil {
						return errors.New("期间字段须为年月或日期")
					}
				}
				value := row.Data[columns[in.Field].Field]
				if in.Derive != nil {
					value = derived[n.Parents[0]]
				}
				if len(keys) > 0 || month != "" || in.Op == "distinct" {
					if err := r.pushMetric(ctx, n, keys, month, value); err != nil {
						return err
					}
				} else if err := in.addGroup(r.groups[n.ID], keys, month, value); err != nil {
					return err
				}
			}
			trace.Nanos += time.Since(start).Nanoseconds()
			if pass[n.ID] && n.Op != "aggregate" {
				trace.Output++
			}
		}
	}
	return nil
}

// sqlGroups 把下推结果转换为完整分组，核对粒度、重复、唯一键与行数后才能参与运算。
func sqlGroups(in MeasureInput, rollups []Rollup) (map[string]*groupValue, error) {
	out := map[string]*groupValue{}
	if len(rollups) > MaxOperatorGroups {
		return nil, errors.New("下推分组超过预算")
	}
	for _, x := range rollups {
		key := measureKey(x.Keys, x.Month)
		v := decimalOperand(x.Value)
		emptyCount := x.Count == 0 && (in.Op == "count" || in.Op == "distinct") && v != nil && v.Sign() == 0
		if v == nil || out[key] != nil || x.Count <= 0 && !emptyCount || in.Op == "unique" && x.Count != 1 || len(x.Keys) != len(in.By) || (in.Month == "") != (x.Month == "") {
			return nil, errors.New("下推结果不完整或关联键重复")
		}
		out[key] = &groupValue{keys: x.Keys, month: x.Month, n: x.Count, v: v}
	}
	return out, nil
}

// finishGroups 试算同时读取了 Go 和数据库结果时按键逐组比对，连最终被过滤的组也核对。平均值只除一次。
func (r *OperatorRun) finishGroups(n OperatorNode, totals map[string][]Rollup) (map[string]*groupValue, error) {
	in := *n.Input
	groups := r.groups[n.ID]
	rows, pushed := totals[in.InputKey()]
	// 关联聚合依赖每个实际分支，不能用不含入参的逻辑编号核对已完成的读取。
	if !pushed && slices.ContainsFunc(in.Sources(), func(src MeasureInput) bool { return !r.read[src.ScanKey()] }) {
		return nil, errors.New("缺少完整的授权数据集")
	}
	if pushed {
		db, err := sqlGroups(in, rows)
		if err != nil {
			return nil, err
		}
		if r.read[in.ScanKey()] {
			if len(db) != len(groups) {
				return nil, errors.New("下推与 Go 分组数不一致")
			}
			for k, x := range groups {
				y := db[k]
				if y == nil || x.n != y.n || x.v.Cmp(y.v) != 0 {
					return nil, errors.New("下推与 Go 数值或证据笔数不一致")
				}
			}
		}
		groups = db
		r.Stats.SQLBlocks++
	}
	r.Stats.Groups += len(groups)
	for _, g := range groups {
		if in.Op == "avg" {
			if g.n == 0 {
				return nil, errors.New("平均值没有有效记录")
			}
			g.v.Quo(g.v, big.NewRat(int64(g.n), 1))
		}
		g.distinct = nil
	}
	return groups, nil
}
