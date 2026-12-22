package platform

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/engine"
)

// relationStep 只识别聚合之前的明细操作，保持旧指标、月度窗口和双侧公式的调用语义。
func relationStep(c chainCall) bool {
	return c.Stage == "relation" || c.Method == "offset" || c.Method == "distinct" || c.Method == "limit" && len(c.args) == 1 || c.Method == "having" && len(c.args) == 1
}

// chainInput 把明细部分编译为可复用关系，之后的普通指标继续交由原解析器校验。
func (d chainDictionary) chainInput(calls []chainCall) (engine.MeasureInput, []chainCall, error) {
	cut := 0
	for i, c := range calls {
		if c.Stage == "aggregate" || c.Stage == "formula" {
			break
		}
		if relationStep(c) {
			cut = i + 1
		}
	}
	if cut == 0 {
		return d.input(calls)
	}
	var in engine.MeasureInput
	q, err := d.bindRelation(calls[:cut])
	if err != nil {
		return in, nil, err
	}
	cols, err := q.Schema(d.types)
	if err != nil {
		return in, nil, err
	}
	if cut == len(calls) {
		return engine.MeasureInput{Dataset: q.Dataset, Op: "rows", Relation: q}, nil, nil
	}
	local := d
	local.Fields = map[string][]chainField{}
	for _, c := range cols {
		local.Fields[q.Dataset] = append(local.Fields[q.Dataset], chainField{ID: c.ID, Name: c.Name, Type: c.Type})
	}
	tail := append([]chainCall{calls[0]}, calls[cut:]...)
	in, rest, err := local.input(tail)
	if err != nil {
		return in, nil, err
	}
	if in.SplitMonthInput != "" {
		if q.SplitMonthInput != "" || !slices.ContainsFunc(q.Fields, func(f engine.RelColumn) bool { return f.ID == in.Month }) {
			return in, nil, errors.New("分月读取必须指定未改名的来源月份列")
		}
		q.SplitMonthInput = in.SplitMonthInput
		q.Month = in.Month
		in.SplitMonthInput = ""
	}
	in.Relation = q
	return in, rest, nil
}

// bindRelation 为每个来源绑定权限字典和版本。命名引用由关系执行器按前向顺序检查，杜绝循环。
func (d chainDictionary) bindRelation(calls []chainCall) (*engine.Relation, error) {
	id, err := d.datasetID(calls[0].str(0))
	if err != nil {
		return nil, err
	}
	q := &engine.Relation{Version: 1, Dataset: id}
	for _, f := range d.Fields[id] {
		q.Fields = append(q.Fields, engine.RelColumn{ID: f.ID, Name: f.Name, Type: f.Type})
	}
	var keys []string
	for _, c := range calls[1:] {
		if c.Method == "input" {
			q.APIInputs, err = d.bindInput(id, q.APIInputs, c)
			if err != nil {
				return nil, err
			}
			continue
		}
		s := engine.RelStep{Op: c.Method, Params: c.params}
		for _, v := range c.args {
			switch x := v.(type) {
			case []chainCall:
				s.Right, err = d.bindRelation(x)
				if err != nil {
					return nil, err
				}
			case string:
				s.Args = append(s.Args, x)
			case int:
				s.Args = append(s.Args, strconv.Itoa(x))
			default:
				return nil, errors.New("明细步骤参数类型不符")
			}
		}
		if c.Method == "group" {
			for _, k := range s.Args {
				if strings.TrimSpace(k) == "" || strings.Contains(k, ",") {
					return nil, errors.New("分组键须分别填写，含逗号的列请使用字段编号")
				}
			}
			keys = append(keys, s.Args...)
			continue
		}
		if len(keys) > 0 && c.Method != "aggregate" && c.Stage != "aggregate" {
			return nil, errors.New("group 后请先聚合，再处理结果")
		}
		switch {
		case c.Method == "aggregate":
			s.Args = append([]string{strings.Join(keys, ",")}, s.Args...)
			keys = nil
		case c.Stage == "aggregate":
			if c.Method == "unique" {
				return nil, errors.New("明细子链不支持 unique，请使用显式聚合")
			}
			field := "*"
			if len(s.Args) > 0 {
				field = "\"" + strings.ReplaceAll(s.Args[0], "\"", "\"\"") + "\""
			}
			method := c.Method
			if method == "countDistinct" {
				method = "count"
				field = "distinct " + field
			}
			s = engine.RelStep{Op: "aggregate", Args: []string{strings.Join(keys, ","), method + "(" + field + ") AS value"}}
			keys = nil
		case c.Method == "month":
			if q.Month != "" {
				return nil, errors.New("重复月份设置")
			}
			q.Month, err = logicalID(d.fieldNames(id), c.str(0), "月份字段")
			if err != nil {
				return nil, err
			}
			continue
		case c.Method == "splitMonth":
			if q.Month == "" || q.SplitMonthInput != "" || !slices.Contains(d.Months[id], c.str(0)) {
				return nil, errors.New("请先指定来源月份字段和已绑定的分月参数")
			}
			q.SplitMonthInput = c.str(0)
			continue
		case c.Method == "filter":
		case !relationStep(c):
			return nil, fmt.Errorf("第 %d 步 %s 不能用于明细链", c.position, c.Method)
		}
		q.Steps = append(q.Steps, s)
	}
	if len(keys) != 0 {
		return nil, errors.New("子链分组后请指定聚合")
	}
	if q.Month != "" && q.SplitMonthInput == "" {
		return nil, errors.New("明细中的 month 只用于分月读取；指标月份请在明细处理之后设置")
	}
	return q, nil
}

// relationText 从已核验的参数反向生成链。内层输入按子链显示，字符串不会被当作代码。
func (d chainDictionary) relationText(q *engine.Relation) string {
	var text strings.Builder
	text.WriteString(chainCallText("datasource", chainName(d.Datasets, q.Dataset)))
	text.WriteString(inputCalls(q.APIInputs))
	if q.SplitMonthInput != "" {
		text.WriteString(chainCallText("month", chainName(d.fieldNames(q.Dataset), q.Month)))
		text.WriteString(chainCallText("splitMonth", q.SplitMonthInput))
	}
	for _, s := range q.Steps {
		var args []any
		if s.Right != nil {
			args = append(args, chainInputText(d.relationText(s.Right)))
		}
		if s.Op == "aggregate" {
			if s.Args[0] != "" {
				var keys []any
				for _, k := range strings.Split(s.Args[0], ",") {
					keys = append(keys, k)
				}
				text.WriteString(chainCallText("group", keys...))
			}
			s.Args = s.Args[1:]
		}
		for i, v := range s.Args {
			if p := s.Params[i]; p != nil {
				args = append(args, paramText(p, v))
				continue
			}
			if s.Op == "offset" || s.Op == "limit" || s.Op == "limitRows" {
				n, _ := strconv.Atoi(v)
				args = append(args, n)
			} else {
				args = append(args, v)
			}
		}
		text.WriteString(chainCallText(s.Op, args...))
	}
	return text.String()
}

// relationOutput 用有序行列支持同名显示字段及 NULL，浏览器与下游使用同一份数据契约。
type relationOutput struct {
	Columns []engine.RelColumn `json:"columns"`
	Rows    [][]any            `json:"rows"`
	Count   int                `json:"-"`
}

// processTable 逐个读取经授权的上游，全部成功后计算多列结果。仅当前请求持有明细，错误时不返回局部行。
func (s *Server) processTable(rq *request, m engine.Measure, g map[string]grant, params map[string]any, plan *operatorRead) (*relationOutput, *engine.OperatorRun, error) {
	grid := &relationOutput{}
	sampleBytes := 0
	run, err := s.walkTable(rq, m, g, params, plan, func(batch relationOutput) error {
		grid.Columns = batch.Columns
		grid.Count += len(batch.Rows)
		// 大文本预览同时控制行数与编码字节数，完整计数和后续批次不受影响。
		for _, row := range batch.Rows {
			if len(grid.Rows) >= 100 || sampleBytes >= 4<<20 {
				break
			}
			b, e := json.Marshal(row)
			if e != nil {
				return e
			}
			sampleBytes += len(b)
			if sampleBytes <= 4<<20 || len(grid.Rows) == 0 {
				grid.Rows = append(grid.Rows, row)
			}
		}
		return nil
	})
	if err != nil {
		return nil, run, err
	}
	return grid, run, nil
}

// walkTable 按批读取授权输入并检查输出的每一个值。试算仅收集前 100 行，发布数据集的下游接收全部批次。
func (s *Server) walkTable(rq *request, m engine.Measure, g map[string]grant, params map[string]any, plan *operatorRead, visit func(relationOutput) error) (*engine.OperatorRun, error) {
	ctx := rq.r.Context()
	run := &engine.OperatorRun{Trace: map[string]*engine.OperatorTrace{}}
	ms, bound, e := bindMeasures([]engine.Measure{m}, params)
	if e != nil {
		return run, e
	}
	m = ms[0]
	stream, e := engine.NewRelationStream(ctx, run.Trace, m.Left.Relation)
	if e != nil {
		return run, blockedPlan(e.Error())
	}
	defer stream.Close()
	defer stream.UpdateStats(&run.Stats)
	for _, src := range m.SourceInputs() {
		id := src.Dataset
		a := rq.tenant.Datasets[id]
		if a == nil {
			return run, missing()
		}
		access, ok := g[id]
		if !ok || access.Revoked {
			return run, denied()
		}
		start := time.Now()
		count := 0
		read, restore := plan.withFilters(engine.SourceFilterFields([]engine.Measure{m}, src.ScanKey()))
		e = s.walkAssetResults(rq, a, g, params, bound.inputs[src.ScanKey()], read, func(result engine.Result) error {
			count += len(result.Rows)
			run.Stats.Batches++
			run.Stats.Rows += len(result.Rows)
			if err := stream.Push(src.ScanKey(), result); err != nil {
				return blockedPlan(err.Error())
			}
			return nil
		})
		restore()
		if e != nil {
			return run, e
		}
		run.Stats.Reads++
		key := fmt.Sprintf("s%d", run.Stats.Reads)
		run.Trace[key] = &engine.OperatorTrace{ID: key, Op: "scan", Input: count, Output: count, Nanos: time.Since(start).Nanoseconds(), StartedAt: start.UnixMilli(), FinishedAt: time.Now().UnixMilli()}
	}
	var visitErr error
	e = stream.Walk(m.Left.Relation, func(t engine.RelTable) error {
		out := relationOutput{Columns: t.Columns, Rows: make([][]any, len(t.Rows))}
		for i, v := range t.Rows {
			row := make([]any, len(v))
			for j := range v {
				value, err := t.Value(v, j)
				if err != nil {
					return err
				}
				row[j] = value
			}
			out.Rows[i] = row
		}
		visitErr = visit(out)
		return visitErr
	})
	run.Stats.Nodes = len(run.Trace)
	if visitErr != nil {
		return run, visitErr
	}
	if e != nil {
		return run, blockedPlan(e.Error())
	}
	return run, nil
}
