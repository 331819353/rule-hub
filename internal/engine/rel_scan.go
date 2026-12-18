package engine

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
)

// outputFields 逐级校验所有来源和输出列，后续聚合只可引用明细链保留或生成的字段。
func (in MeasureInput) outputFields(fields map[string]map[string]string) (map[string]string, error) {
	if in.Relation == nil {
		return fields[in.Dataset], nil
	}
	if in.Relation.Dataset != in.Dataset {
		return nil, errors.New("明细链与指标来源不一致")
	}
	cols, err := in.Relation.Schema(fields)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, c := range cols {
		out[c.ID] = c.Type
	}
	return out, nil
}

// Sources 遍历嵌套的关系链，返回需要真实读取的来源和字段投影。同一来源只请求一次。
func (in MeasureInput) Sources() []MeasureInput {
	if in.Relation == nil {
		return []MeasureInput{in}
	}
	var src []MeasureInput
	seen := map[string]bool{}
	var visit func(*Relation)
	visit = func(q *Relation) {
		if q == nil {
			return
		}
		if !seen[q.scanKey()] {
			seen[q.scanKey()] = true
			x := MeasureInput{Dataset: q.Dataset, APIInputs: q.APIInputs, Op: "rows", Month: q.Month, SplitMonthInput: q.SplitMonthInput}
			for _, c := range q.Fields {
				x.SourceFields = append(x.SourceFields, c.ID)
			}
			src = append(src, x)
		}
		for _, step := range q.Steps {
			visit(step.Right)
		}
	}
	visit(in.Relation)
	return src
}

// SourceInputs 展开公式两侧的输入；展示、权限、选择器裁剪和查询块使用同一份依赖。
func (m Measure) SourceInputs() []MeasureInput {
	var list []MeasureInput
	for _, in := range m.Inputs() {
		list = append(list, in.Sources()...)
	}
	return list
}

// Close 释放已写入的中间文件，调用方可在来源失败或尚未进入 Finish 时直接清理。
func (r *OperatorRun) Close() {
	if r.stream != nil {
		r.stream.UpdateStats(&r.Stats)
		r.stream.Close()
		r.stream = nil
	}
	if r.metric != nil {
		r.Stats.PeakTempBytes = max(r.Stats.PeakTempBytes, r.metric.res.peak)
		r.Stats.PeakBufferBytes = max(r.Stats.PeakBufferBytes, r.metric.peakBuffer)
		r.metric.close()
		r.metric = nil
	}
	r.large = nil
	r.groups = nil
}

// bufferFrame 对引用关系的输入保留可回读的授权流。普通聚合无需此缓存。
func (r *OperatorRun) bufferFrame(ctx context.Context, dataset string, b Result) error {
	if len(r.relations) == 0 {
		return nil
	}
	if r.stream == nil {
		stream, err := NewRelationStream(ctx, r.Trace, r.relations...)
		if err != nil {
			return err
		}
		r.stream = stream
	}
	// 每次来源读取可能有独立的短超时，不将已结束的上下文带到下一分支。
	r.stream.scope.ctx = ctx
	return r.stream.Push(dataset, b)
}

// consumeRelation 在来源全部完成后执行跨页变换，再交给原聚合节点，后续公式、分级、展示及独立核验复用旧路径。
func (r *OperatorRun) consumeRelation(ctx context.Context, n OperatorNode) error {
	in := *n.Input
	for _, src := range in.Sources() {
		if !r.read[src.ScanKey()] {
			return errors.New("缺少已完成的关联明细")
		}
	}
	if r.stream == nil {
		return errors.New("未收到明细投影")
	}
	r.stream.scope.ctx = ctx
	q := in.Relation
	in.Relation = nil
	local, err := NewOperatorRun([]Measure{{Left: in, Formula: "value"}})
	if err != nil {
		return err
	}
	if r.metric == nil {
		r.metric = newSpillScope(ctx)
	}
	local.metric = r.metric
	defer func() { local.metric = nil; local.Close() }()
	total := 0
	err = r.stream.Walk(q, func(table RelTable) error {
		total += len(table.Rows)
		batch := Result{}
		for _, c := range table.Columns {
			batch.Columns = append(batch.Columns, Column{FieldID: c.ID, Field: c.ID, Type: c.Type})
		}
		for _, v := range table.Rows {
			row := map[string]any{}
			for j, c := range table.Columns {
				if c.ID == in.Field && relNumber(c.Type) && in.Derive == nil && !slices.Contains(in.By, c.ID) && len(in.Where) == 0 {
					row[c.ID] = v[j]
					continue
				}
				row[c.ID], err = table.Value(v, j)
				if err != nil {
					return err
				}
			}
			batch.Rows = append(batch.Rows, Row{Data: row})
			if len(batch.Rows) >= 256 {
				if err = local.consume(ctx, in.Dataset, batch); err != nil {
					return err
				}
				batch.Rows = nil
			}
		}
		return local.consume(ctx, in.Dataset, batch)
	})
	if err != nil {
		return err
	}
	for _, node := range local.graph.Nodes {
		if node.Op == "aggregate" {
			r.groups[n.ID] = local.groups[node.ID]
			if f := local.large[node.ID]; f != nil {
				r.large[n.ID] = f
			}
		}
	}
	r.Trace[n.ID].Input = total
	r.Stats.Nodes = len(r.Trace)
	return nil
}

// evaluateRelations 兼容一次提供完整结果的调用方。按授权图逐源推入批次，多余数据集不参与运算。
func evaluateRelations(ms []Measure, data map[string]Result, totals map[string][]Rollup) ([]MeasureValue, error) {
	r, err := NewOperatorRun(ms)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	ctx := context.Background()
	for _, node := range r.graph.Nodes {
		if node.Op != "scan" {
			continue
		}
		if input, ok := data[node.Dataset]; ok {
			if err = ScanOperators(ctx, node.Dataset, func(push func(Result) error) error { return push(input) }, r); err != nil {
				return nil, err
			}
		}
	}
	return r.Finish(ctx, totals)
}

// DetailRowLimit 是一个明细输出最多交付的行数；超出部分只计入总数，报告注明已截取。
const DetailRowLimit = 1000

// DetailTable 是明细输出的交付结果：列按明细链的输出顺序，值已按列类型转换为可展示的值。
// Total 是完整执行后的行数，Rows 最多保留 DetailRowLimit 行。
type DetailTable struct {
	Metric  int         `json:"metric"`
	Columns []RelColumn `json:"columns"`
	Rows    [][]any     `json:"rows"`
	Total   int         `json:"total"`
}

// Truncated 表示还有未交付的行。
func (t DetailTable) Truncated() bool { return t.Total > len(t.Rows) }

// detailRows 在全部来源读取完成后执行明细链，逐页转换取值并只保留前 DetailRowLimit 行；
// AllDetailRows 为真时保留全部（总行数仍受关联计算的上限约束）。
// 与 consumeRelation 一样要求每个来源都已完整读取，避免用不完整的数据交付明细。
func (r *OperatorRun) detailRows(ctx context.Context, n OperatorNode) (*DetailTable, error) {
	in := *n.Input
	for _, src := range in.Sources() {
		if !r.read[src.ScanKey()] {
			return nil, errors.New("缺少已完成的明细来源")
		}
	}
	if r.stream == nil {
		return nil, errors.New("未收到明细投影")
	}
	r.stream.scope.ctx = ctx
	limit := DetailRowLimit
	if r.AllDetailRows {
		limit = math.MaxInt
	}
	out := &DetailTable{}
	err := r.stream.Walk(in.Relation, func(t RelTable) error {
		out.Columns = t.Columns
		out.Total += len(t.Rows)
		for _, v := range t.Rows {
			if len(out.Rows) >= limit {
				break
			}
			row := make([]any, len(v))
			for j := range v {
				value, err := t.Value(v, j)
				if err != nil {
					return err
				}
				row[j] = value
			}
			out.Rows = append(out.Rows, row)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Tables 返回最近一次 Finish 交付的明细输出，按指标顺序排列；Metric 指向原指标下标。
func (r *OperatorRun) Tables() []DetailTable { return r.tables }

// EvaluateDetails 在一次性提供的完整数据上执行明细输出，供效果预览等已读取全量授权数据的调用方使用。
// data 按数据集编号提供；带接口入参的扫描键也取同一数据集的结果。
func EvaluateDetails(ctx context.Context, ms []Measure, data map[string]Result) ([]DetailTable, error) {
	r, err := NewOperatorRun(ms)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	for _, node := range r.graph.Nodes {
		if node.Op != "scan" {
			continue
		}
		dataset, _, _ := strings.Cut(node.Dataset, "#")
		input, ok := data[dataset]
		if !ok {
			return nil, errors.New("缺少明细输出所需的数据集")
		}
		if err = ScanOperators(ctx, node.Dataset, func(push func(Result) error) error { return push(input) }, r); err != nil {
			return nil, err
		}
	}
	if _, err = r.Finish(ctx, nil); err != nil {
		return nil, err
	}
	return r.Tables(), nil
}
