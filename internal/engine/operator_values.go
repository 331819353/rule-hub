package engine

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"sort"
	"time"
)

// operatorValue 计算、排序和判定始终使用有理数。最后交付时才格式化，避免舍入跨越业务阈值。
type operatorValue struct {
	MeasureValue
	number *big.Rat
}

// comparePeriod 返回同一对象指定偏移的月份，不以相邻行代替缺少的月份。
func comparePeriod(month string, offset int) string {
	d, err := time.Parse("2006-01", month)
	if err != nil {
		return ""
	}
	return d.AddDate(0, offset, 0).Format("2006-01")
}

// calculateValue 实现受控的精确代数，分别保留两侧原值和取数笔数，跨期按基期绝对值计算。
func calculateValue(m Measure, l, r *groupValue) (operatorValue, error) {
	v := operatorValue{number: new(big.Rat).Set(l.v), MeasureValue: MeasureValue{Object: l.keys, Period: l.month, Rows: []int{l.n}, Components: []string{l.v.RatString()}}}
	if r != nil {
		v.Rows = append(v.Rows, r.n)
		v.Components = append(v.Components, r.v.RatString())
		switch m.Formula {
		case "sum":
			v.number.Add(v.number, r.v)
		case "difference":
			v.number.Sub(v.number, r.v)
		case "ratio", "percent", "profitPercent", "mom", "yoy":
			if r.v.Sign() == 0 {
				return v, errors.New("分母为零，无法判断")
			}
			if m.Formula == "mom" || m.Formula == "yoy" {
				v.number.Sub(v.number, r.v)
				v.number.Quo(v.number, new(big.Rat).Abs(r.v))
			} else {
				v.number.Quo(v.number, r.v)
			}
			if m.Formula == "profitPercent" && r.v.Sign() < 0 {
				v.number.Sub(big.NewRat(2, 1), v.number)
			}
			if m.Formula != "ratio" {
				v.number.Mul(v.number, big.NewRat(100, 1))
			}
		default:
			return v, errors.New("不支持的双侧公式")
		}
	} else if m.Formula != "value" && m.Formula != "union" && m.Formula != "unionAll" {
		return v, errors.New("必要关联行或基期缺失")
	}
	if m.Scale != "" {
		scale := decimalOperand(m.Scale)
		if scale == nil {
			return v, errors.New("无效倍率")
		}
		v.number.Mul(v.number, scale)
	}
	v.Exact = v.number.RatString()
	return v, nil
}

// formulaRows 从各侧聚合结果按业务键对齐。集合分支保留来源，跨期要求各对象覆盖同一最新月。
func formulaRows(m Measure, left, right map[string]*groupValue) ([]operatorValue, error) {
	if len(left) == 0 && (!isUnion(m) || len(right) == 0) {
		return nil, errors.New("没有可核对的记录")
	}
	if m.Right != nil && !isUnion(m) && m.Join == "" && len(left) != len(right) {
		return nil, errors.New("关联两侧对象不一致")
	}
	var rows []operatorValue
	if isUnion(m) {
		for side, groups := range []map[string]*groupValue{left, right} {
			for _, g := range groups {
				v, err := calculateValue(m, g, nil)
				if err != nil {
					return nil, err
				}
				v.Side = side + 1
				rows = append(rows, v)
			}
		}
	} else {
		shift := map[string]int{"mom": -1, "yoy": -12}[m.Formula]
		latest := ""
		if shift != 0 {
			for _, g := range left {
				latest = max(latest, g.month)
			}
		}
		for k, g := range left {
			var other *groupValue
			if shift != 0 {
				if g.month != latest {
					if left[measureKey(g.keys, latest)] == nil {
						return nil, errors.New("有对象缺少当期数据")
					}
					continue
				}
				other = left[measureKey(g.keys, comparePeriod(g.month, shift))]
			} else if m.Right != nil {
				if m.Join == "manyToOne" {
					size := len(m.Right.By)
					if size >= len(g.keys) {
						return nil, errors.New("关联键粒度无效")
					}
					var prefix []string
					if size > 0 {
						prefix = g.keys[:size]
					}
					k = measureKey(prefix, g.month)
				}
				other = right[k]
			}
			v, err := calculateValue(m, g, other)
			if err != nil {
				return nil, err
			}
			rows = append(rows, v)
		}
	}
	sortValues(rows, "")
	if m.Formula == "union" {
		rows = distinctValues(rows)
	}
	return rows, nil
}

// isUnion 区分按键计算的双侧指标与结构对齐后按行合并的集合。
func isUnion(m Measure) bool { return m.Formula == "union" || m.Formula == "unionAll" }

// sortValues 业务名次只比较原值，同值以对象键和来源序号稳定展示。
func sortValues(rows []operatorValue, order string) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Period != b.Period {
			return a.Period < b.Period
		}
		if c := a.number.Cmp(b.number); order != "" && c != 0 {
			if order == "asc" {
				return c < 0
			}
			return c > 0
		}
		if c := slices.Compare(a.Object, b.Object); c != 0 {
			return c < 0
		}
		return a.Side < b.Side
	})
}

// distinctValues 按对象、月份及精确值去重。合并两侧相同结果时同时保留证据。
func distinctValues(rows []operatorValue) []operatorValue {
	seen := map[string]int{}
	var out []operatorValue
	for _, v := range rows {
		key := measureKey(v.Object, v.Period) + "|" + v.Exact
		if i, ok := seen[key]; ok {
			prior := &out[i]
			if prior.Side != v.Side && prior.Side != 3 {
				if prior.Side == 2 {
					out[i], v = v, *prior
				}
				prior.Side = 3
				prior.Rows = append(slices.Clone(prior.Rows), v.Rows...)
				prior.Components = append(slices.Clone(prior.Components), v.Components...)
			}
			continue
		}
		seen[key] = len(out)
		out = append(out, v)
	}
	return out
}

// windowValues 按自然月取值，只输出存在完整窗口的期间。边界以外没有窗口，内部缺期或重复键会阻止交付。
func windowValues(rows []operatorValue, s OperatorStep) ([]operatorValue, error) {
	offset := s.N
	if s.Op == "lag" {
		offset = -offset
	}
	byKey := map[string]operatorValue{}
	low, high := "9999-12", ""
	for _, v := range rows {
		key := measureKey(v.Object, v.Period)
		if _, ok := byKey[key]; ok || v.Period == "" {
			return nil, errors.New("月份窗口含重复键或缺少期间")
		}
		byKey[key] = v
		low = min(low, v.Period)
		high = max(high, v.Period)
	}
	var out []operatorValue
	for _, v := range rows {
		wanted := comparePeriod(v.Period, offset)
		if wanted < low || wanted > high {
			continue
		}
		prior, ok := byKey[measureKey(v.Object, wanted)]
		if !ok {
			return nil, errors.New("窗口内缺少必要月份")
		}
		prior.Period = v.Period
		prior.Rank = 0
		prior.Notice = ""
		prior.Tone = ""
		out = append(out, prior)
	}
	if len(rows) > 0 && len(out) == 0 {
		return nil, errors.New("没有完整的月份窗口")
	}
	sortValues(out, "")
	return out, nil
}

// applyStep 以只读父结果生成分支。排名与截取按月份重置，严格区分前 N 笔与保留并列。
func applyStep(parent []operatorValue, s OperatorStep) ([]operatorValue, error) {
	rows := slices.Clone(parent)
	switch s.Op {
	case "custom":
		if s.Custom == nil {
			return nil, errors.New("缺少自定义算子版本")
		}
		for _, step := range s.Custom.Steps {
			var err error
			rows, err = applyStep(rows, step)
			if err != nil {
				return nil, fmt.Errorf("「%s」%w", s.Custom.Name, err)
			}
		}
	case "compute":
		fn, err := parseExpression(s.Expression)
		if err != nil {
			return nil, err
		}
		for i, v := range rows {
			next, e := fn(v.number)
			if e != nil {
				return nil, e
			}
			rows[i].number = next
			rows[i].Exact = next.RatString()
			rows[i].Notice, rows[i].Tone, rows[i].Rank = "", "", 0
		}
	case "latest":
		month := ""
		for _, v := range rows {
			month = max(month, v.Period)
		}
		rows = slices.DeleteFunc(rows, func(v operatorValue) bool { return v.Period != month })
	case "having", "threshold":
		value := decimalOperand(s.Value)
		if value == nil || !validComparison(s.Compare) {
			return nil, errors.New("判断条件无效")
		}
		out := rows[:0]
		for _, v := range rows {
			match := compareOp(v.number.Cmp(value), s.Compare)
			if s.Op == "having" && !match {
				continue
			}
			if s.Op == "threshold" && match {
				v.Notice = s.Notice
				v.Tone = s.Tone
			}
			out = append(out, v)
		}
		return out, nil
	case "sort", "rank", "rowNumber", "denseRank":
		sortValues(rows, s.Order)
		start := 0
		for i := range rows {
			if i == 0 || rows[i].Period != rows[i-1].Period {
				start = i
			}
			rows[i].Rank = 0
			if s.Op == "sort" {
				continue
			}
			rows[i].Rank = i - start + 1
			if s.Op == "denseRank" && i > start {
				rows[i].Rank = rows[i-1].Rank
				if rows[i].number.Cmp(rows[i-1].number) != 0 {
					rows[i].Rank++
				}
			}
			if s.Op == "rank" && i > start && rows[i].number.Cmp(rows[i-1].number) == 0 {
				rows[i].Rank = rows[i-1].Rank
			}
		}
	case "offset":
		out := make([]operatorValue, 0, len(rows))
		start := 0
		for i, v := range rows {
			if i == 0 || v.Period != rows[i-1].Period {
				start = i
			}
			if i-start >= s.N {
				out = append(out, v)
			}
		}
		return out, nil
	case "limit":
		if s.N <= 0 {
			return nil, errors.New("截取笔数无效")
		}
		var out []operatorValue
		start := 0
		for i, v := range rows {
			if i == 0 || v.Period != rows[i-1].Period {
				start = i
			}
			if i-start < s.N || s.Ties && v.number.Cmp(rows[start+s.N-1].number) == 0 {
				out = append(out, v)
			}
		}
		return out, nil
	case "lag", "lead":
		return windowValues(rows, s)
	case "distinct":
		return distinctValues(rows), nil
	default:
		return nil, errors.New("无法执行未知算子")
	}
	return rows, nil
}

// Finish 按冻结拓扑各执行一次。后继共享只读父节点，最后一个消费者完成就释放父结果。
func (r *OperatorRun) Finish(ctx context.Context, totals map[string][]Rollup) ([]MeasureValue, error) {
	if r.failed != nil {
		return nil, r.failed
	}
	r.failed = errors.New("该执行已结束")
	defer r.Close()
	values := map[string][]operatorValue{}
	uses := map[string]int{}
	for _, n := range r.graph.Nodes {
		for _, id := range n.Parents {
			uses[id]++
		}
	}
	for _, id := range r.graph.Roots {
		uses[id]++
	}
	for _, n := range r.graph.Nodes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var err error
		stage := operatorRegistry[n.Op].stage
		trace := r.Trace[n.ID]
		start := time.Now()
		if stage == "formula" || stage == "result" {
			for _, id := range n.Parents {
				trace.Input += r.Trace[id].Output
			}
		}
		switch stage {
		case "detail":
			r.details[n.ID], err = r.detailRows(ctx, n)
			if err == nil {
				trace.Output = r.details[n.ID].Total
			}
		case "aggregate":
			if n.Op == "relAggregate" {
				err = r.consumeRelation(ctx, n)
				if err != nil {
					return nil, err
				}
			}
			if err = r.foldMetric(ctx, n, totals); err != nil {
				return nil, err
			}
			if r.large[n.ID] == nil {
				r.groups[n.ID], err = r.finishGroups(n, totals)
			}
			trace.Output = len(r.groups[n.ID])
		case "formula":
			var right map[string]*groupValue
			if len(n.Parents) > 1 {
				right = r.groups[n.Parents[1]]
			}
			if slices.ContainsFunc(n.Parents, func(id string) bool { return r.large[id] != nil }) {
				r.large[n.ID], err = r.largeFormula(n)
			} else {
				values[n.ID], err = formulaRows(*n.Calc, r.groups[n.Parents[0]], right)
			}
		case "result":
			if d := n.Step.Custom; d != nil && d.Version == 0 && trace.Input == 0 {
				return nil, errors.New("没有记录进入自定义算子，请调整试算范围后核对")
			}
			if src := r.large[n.Parents[0]]; src != nil {
				r.large[n.ID], err = largeStep(src, *n.Step)
			} else {
				values[n.ID], err = applyStep(values[n.Parents[0]], *n.Step)
			}
		}
		if stage == "formula" || stage == "result" {
			trace.Output = len(values[n.ID])
		}
		if f := r.large[n.ID]; f != nil {
			trace.Output = f.n
		}
		trace.Nanos += time.Since(start).Nanoseconds()
		if err != nil {
			return nil, fmt.Errorf("算子 %s（%s）%w", n.Op, n.ID[:8], err)
		}
		for _, id := range n.Parents {
			uses[id]--
			if uses[id] == 0 {
				if f := r.large[id]; f != nil {
					f.close()
					delete(r.large, id)
				}
				delete(values, id)
				delete(r.groups, id)
			}
		}
	}
	var out []MeasureValue
	r.tables = nil
	for i, id := range r.graph.Roots {
		m := r.measures[i]
		if m.Detail() {
			t := r.details[id]
			if t == nil {
				return nil, errors.New("明细输出未执行")
			}
			table := *t
			table.Metric = i
			r.tables = append(r.tables, table)
			continue
		}
		if m.Precision < 0 || m.Precision > 8 {
			return nil, errors.New("展示精度无效")
		}
		if f := r.large[id]; f != nil && values[id] == nil {
			if f.n > MaxOperatorGroups {
				return nil, errors.New("必要指标超过展示预算，请缩小查询范围")
			}
			if err := f.scan(0, f.n, func(_ int, row []any) error { values[id] = append(values[id], loadMetric(row)); return nil }); err != nil {
				return nil, err
			}
		}
		for _, v := range values[id] {
			v.Metric = i
			v.Value = v.number.FloatString(m.Precision)
			if decimalOperand(v.Value) == nil {
				return nil, errors.New("结果超出数值精度预算")
			}
			out = append(out, v.MeasureValue)
			if len(out) > MaxOperatorGroups {
				return nil, errors.New("必要指标超过展示预算，请缩小查询范围")
			}
		}
	}
	return out, nil
}
