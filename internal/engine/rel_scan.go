package engine

import (
	"context"
	"errors"
	"slices"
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
