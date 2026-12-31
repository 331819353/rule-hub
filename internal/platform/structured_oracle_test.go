package platform

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math/big"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"rulehub/internal/engine"
)

// 本文件核对「规则配置的含义」与「算子链路的结果」是否一致：随机生成页面上可以配出的规则，一边映射成算子链路交给执行服务计算，
// 一边由 oracle 按规则的业务含义直接逐行计算（不经过任何算子），逐行逐列比较两边的结果。
//
// 业务含义的约定：空值与空文本不参与统计，空值不参与排名，与空值的运算结果为空，大小比较遇到空值不成立；「不等于」「不属于」把空值视为满足；
// 除以 0 为空；排序时空值总在最后。

// oracleValue 是一个取值：nil、*big.Rat 或 string。
type oracleValue = any

// oracleRow 是一行，键为规则引用字段、指标与新增列时的写法（字段标识、metric:标识、column:列名、score:标识）。
type oracleRow map[string]oracleValue

// oracleOrderColumns 是测试订单的字段，编号字段含有以 0 开头的编号与空文本。
var oracleOrderColumns = []engine.Column{
	{FieldID: "region", Field: "区域", Label: "区域", Type: "string"}, {FieldID: "month", Field: "月份", Label: "月份", Type: "string"},
	{FieldID: "code", Field: "编号", Label: "编号", Type: "string"}, {FieldID: "day", Field: "日期", Label: "日期", Type: "date"},
	{FieldID: "sales", Field: "销售额", Label: "销售额", Type: "decimal"}, {FieldID: "cost", Field: "成本", Label: "成本", Type: "decimal"},
	{FieldID: "qty", Field: "数量", Label: "数量", Type: "integer"},
}

// oracleData 是一组随机数据：订单、目标（每个区域每月可有多行）与区域档案（每个区域一行）。
// columns 不为空时替换订单的字段。
type oracleData struct {
	orders, goals, areas []body
	columns              []engine.Column
}

// orderColumns 是订单的字段。
func (d oracleData) orderColumns() []engine.Column {
	if d.columns != nil {
		return d.columns
	}
	return oracleOrderColumns
}

// oracleGen 按随机数生成数据与规则。
type oracleGen struct {
	*rand.Rand
	grouped bool
	dims    []string
	period  string
	metrics []engine.StructuredMetric
	goals   bool
	areas   bool
}

// pick 随机取一项。
func pick[T any](r *rand.Rand, list ...T) T { return list[r.Intn(len(list))] }

// data 生成数据，数值字段含空值、负数、零与小数。
func (g *oracleGen) data() oracleData {
	number := func(blank int, choices ...string) any {
		if g.Intn(100) < blank {
			return nil
		}
		return json.Number(pick(g.Rand, choices...))
	}
	var d oracleData
	for i, n := 0, 6+g.Intn(20); i < n; i++ {
		d.orders = append(d.orders, body{"区域": pick[any](g.Rand, "华东", "华北", "华南", "西南", nil), "月份": pick(g.Rand, "2025-02", "2025-03", "2025-12", "2026-01", "2026-02", "2026-03"),
			"编号": pick(g.Rand, "001", "002", "010", "A1", "B2", ""), "日期": pick(g.Rand, "2026-01-05", "2026-02-10", "2026-03-01", "2026-03-31"),
			"销售额": number(15, "0", "100", "250.5", "-80", "999.99", "1200", "300"), "成本": number(15, "0", "50", "100", "333.33", "-20", "700"), "数量": number(10, "0", "1", "2", "3", "7")})
	}
	for i, n := 0, g.Intn(10); i < n; i++ {
		d.goals = append(d.goals, body{"区域": pick(g.Rand, "华东", "华北", "东北"), "月份": pick(g.Rand, "2026-01", "2026-02", "2026-03"), "目标额": number(10, "0", "500", "1000", "120.4")})
	}
	d.goals = append(d.goals, body{"区域": "华东", "月份": "2026-01", "目标额": json.Number("800")})
	for _, one := range [][2]string{{"华东", "南方"}, {"华南", "南方"}, {"华北", "北方"}} {
		d.areas = append(d.areas, body{"区域名": one[0], "大区": one[1]})
	}
	return d
}

// numeric 判断引用的对象是否为数值。
func (g *oracleGen) numeric(ref string) bool {
	if id, ok := strings.CutPrefix(ref, engine.StructuredMetricRef); ok {
		for _, m := range g.metrics {
			if m.ID == id {
				return m.Operator != "" || m.Transform != "" || m.Aggregation == "sum" || m.Aggregation == "avg" || strings.HasPrefix(m.Aggregation, "count") || g.numeric(m.FieldID)
			}
		}
	}
	return slices.Contains([]string{"sales", "cost", "qty", "rel:goals:goal"}, ref) || strings.HasPrefix(ref, engine.StructuredScorePrefix)
}

// term 生成一个条件。refs 是可以引用的对象，result 表示在结果上判断（可用排名与统计基准）。
func (g *oracleGen) term(refs []string, result bool) engine.StructuredTerm {
	t := engine.StructuredTerm{Ref: pick(g.Rand, refs...)}
	if id, metric := strings.CutPrefix(t.Ref, engine.StructuredMetricRef); metric && result && g.grouped && g.numeric(t.Ref) && g.Intn(5) == 0 {
		t.Operator, t.PeriodFieldID, t.Periods = pick(g.Rand, "rising", "falling"), "month", pick(g.Rand, 0, 0, 2, 3)
		// 带变换的指标与关联数据集的指标只能按月份判断，其余也可以按日期。
		if closure := (engine.StructuredRule{Metrics: g.metrics}).MetricClosure(id); !g.goals && g.Intn(3) == 0 && !slices.ContainsFunc(closure, func(m engine.StructuredMetric) bool { return m.Transform != "" }) {
			t.PeriodFieldID = "day"
		}
		return t
	}
	number := func() any {
		return json.Number(pick(g.Rand, "0", "1", "2", "50", "100", "100.5", "-20", "300", "1200"))
	}
	if g.numeric(t.Ref) {
		ops := []string{"gt", "gte", "lt", "lte", "eq", "ne", "in", "not_in", "is_null", "is_not_null", "between", "between"}
		if result {
			ops = append(ops, "top", "top", "bottom", "bottom")
		}
		switch t.Operator = pick(g.Rand, ops...); t.Operator {
		case "is_null", "is_not_null":
		case "top", "bottom":
			t.Value = 1 + g.Intn(4)
			// 可以只在某个维度取值相同的结果中排名；逐行判断时可以选任意字段。
			if among := g.dims; g.Intn(2) == 0 {
				if !g.grouped {
					among = []string{"region", "month"}
				}
				if len(among) > 0 {
					t.Within = pick(g.Rand, among...)
				}
			}
		case "between":
			t.Value, t.Upper = json.Number(pick(g.Rand, "-20", "0", "50")), json.Number(pick(g.Rand, "50", "300", "2000"))
		case "in", "not_in":
			t.Value = []any{number(), number()}
		default:
			t.Value = number()
			if strings.HasPrefix(t.Ref, engine.StructuredScorePrefix) || g.Intn(3) > 0 {
				break
			}
			base := &engine.StructuredBase{Type: "ref", Factor: pick(g.Rand, 0.0, 0, 1, 1.2, 0.5)}
			var others []string
			for _, ref := range refs {
				if ref != t.Ref && g.numeric(ref) && !strings.HasPrefix(ref, engine.StructuredScorePrefix) {
					others = append(others, ref)
				}
			}
			if len(others) > 0 {
				base.Ref = pick(g.Rand, others...)
			}
			if result && (base.Ref == "" || g.Intn(2) == 0) {
				base.Type, base.Ref = pick(g.Rand, "avg", "max", "min"), ""
				if len(g.dims) > 1 && g.Intn(2) == 0 {
					base.Within = pick(g.Rand, g.dims...)
				}
			}
			if base.Ref != "" || base.Type != "ref" {
				t.Value, t.Base = nil, base
			}
		}
		return t
	}
	field := t.Ref
	if id, ok := strings.CutPrefix(t.Ref, engine.StructuredMetricRef); ok {
		for _, m := range g.metrics {
			if m.ID == id {
				field = m.FieldID
			}
		}
	}
	values := map[string][]string{"region": {"华东", "华北", "东北"}, "month": {"2026-01", "2026-02", "2025-03"}, "code": {"001", "010", "A1"}, "day": {"2026-02-10", "2026-03-01"},
		"rel:areas:zone": {"南方", "北方"}, "rel:goals:month": {"2026-01", "2026-02"}, "rel:goals:area": {"华东", "华北"}}[field]
	ops := []string{"eq", "ne", "in", "not_in", "contains", "is_null", "is_not_null"}
	if field == "day" {
		ops = []string{"eq", "ne", "gt", "gte", "lt", "lte", "is_null"}
	}
	if field == "month" && t.Ref == field {
		ops = append(ops, "within", "within")
	}
	switch t.Operator = pick(g.Rand, ops...); t.Operator {
	case "is_null", "is_not_null":
	case "in", "not_in":
		t.Value = []any{pick(g.Rand, values...), pick(g.Rand, values...)}
	case "contains":
		t.Value = string([]rune(pick(g.Rand, values...))[0:1])
	case "within":
		t.Value, t.Format = pick(g.Rand, "this_month", "last_month", "last_months"), "month"
		if t.Value == "last_months" {
			t.Count = 1 + g.Intn(4)
		}
	default:
		t.Value = pick(g.Rand, values...)
	}
	return t
}

// group 生成一组条件，可带一层括号。
func (g *oracleGen) group(refs []string, result bool, depth int) engine.StructuredGroup {
	n, match := 1+g.Intn(3), pick(g.Rand, "", "all", "any")
	out := engine.StructuredGroup{Match: match}
	for range n {
		if depth < 2 && g.Intn(5) == 0 {
			inner := g.group(refs, result, depth+1)
			out.Conditions = append(out.Conditions, engine.StructuredTerm{Group: &inner})
			continue
		}
		out.Conditions = append(out.Conditions, g.term(refs, result))
	}
	return out
}

// rule 生成一条分析规则：汇总或逐行，带一到三条业务规则、排序、取前与输出设置。
func (g *oracleGen) rule() engine.StructuredRule {
	rule := engine.StructuredRule{RuleID: "r", Enabled: true, DatasetID: "orders", Kind: engine.StructuredKindAnalysis}
	g.grouped, g.dims, g.period, g.metrics = g.Intn(3) > 0, nil, "", nil
	g.areas, g.goals = g.Intn(3) == 0, g.grouped && g.Intn(4) == 0
	rows := []string{"region", "month", "code", "day", "sales", "cost", "qty"}
	if g.areas {
		rows = append(rows, "rel:areas:zone")
		rule.Related = append(rule.Related, engine.StructuredRelated{DatasetID: "areas", Keys: []engine.StructuredKey{{Left: "region", Right: "area"}}})
	}
	if g.goals {
		rule.Related = append(rule.Related, engine.StructuredRelated{DatasetID: "goals", Keys: []engine.StructuredKey{{Left: "region", Right: "area"}, {Left: "month", Right: "month"}}})
	}
	if g.Intn(2) == 0 {
		scope := g.group(rows, false, 0)
		rule.Scope = &scope
	}
	if g.grouped {
		choices := []string{"region", "month", "code"}
		if g.goals {
			choices = []string{"region", "month"}
		} else if g.areas {
			choices = append(choices, "rel:areas:zone")
		}
		g.Shuffle(len(choices), func(i, j int) { choices[i], choices[j] = choices[j], choices[i] })
		g.dims = choices[:g.Intn(3)]
		if slices.Contains(g.dims, "month") && g.Intn(3) > 0 {
			g.period = "month"
		}
	}
	rule.Dimensions, rule.PeriodFieldID = slices.Clone(g.dims), g.period
	for i, n := 0, g.Intn(4)+map[bool]int{true: 1, false: 0}[g.grouped]; i < n; i++ {
		g.metric(i, rows)
	}
	rule.Metrics = g.metrics

	refs := slices.Clone(g.dims)
	if !g.grouped {
		refs = slices.Clone(rows)
	}
	for _, m := range g.metrics {
		// 指标多给几份，使条件更多地落在指标上。
		refs = append(refs, engine.StructuredMetricRef+m.ID, engine.StructuredMetricRef+m.ID)
	}
	sortable := slices.Clone(refs)
	for i, n := 0, 1+g.Intn(3); i < n; i++ {
		part := engine.StructuredPart{ID: "p" + strconv.Itoa(i), Template: "expression", Disabled: g.Intn(8) == 0}
		own := slices.Clone(refs)
		if g.Intn(3) == 0 {
			part.Scoring = &engine.StructuredScoring{Label: "总分" + strconv.Itoa(i), Base: pick(g.Rand, 0.0, 0, 60)}
			for range 1 + g.Intn(3) {
				part.Scoring.Items = append(part.Scoring.Items, engine.StructuredScoreItem{StructuredGroup: g.group(refs, true, 0), Points: pick(g.Rand, 10.0, 20, -5, 2.5)})
			}
			own = append(own, engine.StructuredScoreRef, engine.StructuredScoreRef)
		}
		for range g.Intn(3) {
			part.Filters = append(part.Filters, engine.StructuredFilter{StructuredGroup: g.group(own, true, 0), Action: pick(g.Rand, "keep", "drop")})
		}
		for j := range g.Intn(3) {
			tag := engine.StructuredTag{Label: fmt.Sprintf("标记%d%d", i, j), Default: pick(g.Rand, "", "其他", "甲")}
			for k := range 1 + g.Intn(3) {
				tag.Cases = append(tag.Cases, engine.StructuredCase{StructuredGroup: g.group(own, true, 0), Value: []string{"甲", "乙", "丙"}[k]})
			}
			part.Tags = append(part.Tags, tag)
		}
		if part.Scoring == nil && len(part.Filters) == 0 && len(part.Tags) == 0 {
			continue
		}
		part.HitsOnly = len(part.Tags) > 0 && g.Intn(3) == 0
		if part.Scoring != nil && !part.Disabled {
			refs, sortable = append(refs, "score:"+part.ID), append(sortable, "score:"+part.ID, engine.StructuredScoreRef)
		}
		rule.Parts = append(rule.Parts, part)
	}
	if len(sortable) > 0 && g.Intn(2) == 0 {
		for range 1 + g.Intn(2) {
			rule.Sort = append(rule.Sort, engine.StructuredSort{Ref: pick(g.Rand, sortable...), Direction: pick(g.Rand, "", "asc", "desc")})
		}
	}
	if g.Intn(3) == 0 {
		rule.Limit = 1 + g.Intn(5)
	}
	if len(refs) > 1 && g.Intn(3) == 0 {
		rule.Outputs = []engine.StructuredOutput{{Ref: refs[len(refs)-1]}}
		if refs[0] != refs[len(refs)-1] {
			rule.Outputs = append(rule.Outputs, engine.StructuredOutput{Ref: refs[0], Hidden: true})
		}
	}
	return rule
}

// metric 生成第 i 个指标：字段的汇总、两项运算（字段、其他指标或固定数值），可带统计条件与变换。
func (g *oracleGen) metric(i int, rows []string) {
	numbers := []string{"sales", "cost", "qty"}
	m := engine.StructuredMetric{ID: "m" + strconv.Itoa(i), Name: pick(g.Rand, "", "指标"+strconv.Itoa(i))}
	operand := func() (string, *engine.StructuredGroup) {
		if len(g.metrics) > 0 && m.Operator != "" && g.Intn(4) == 0 {
			if other := engine.StructuredMetricRef + pick(g.Rand, g.metrics...).ID; g.numeric(other) {
				return other, nil
			}
		}
		field, among := pick(g.Rand, numbers...), rows
		if g.goals && g.Intn(2) == 0 {
			field, among = "rel:goals:goal", []string{"rel:goals:goal", "rel:goals:month", "rel:goals:area"}
		} else if m.Operator == "" && slices.Contains([]string{"count", "count_distinct", "max", "min"}, m.Aggregation) && g.Intn(2) == 0 {
			field = pick(g.Rand, "code", "month", "region")
			if m.Aggregation == "max" || m.Aggregation == "min" {
				field = "month"
			}
		}
		if g.grouped && g.Intn(3) == 0 {
			where := g.group(among, false, 1)
			return field, &where
		}
		return field, nil
	}
	if g.grouped {
		m.Aggregation = pick(g.Rand, "sum", "sum", "avg", "max", "min", "count", "count_distinct")
	}
	if !g.grouped || g.Intn(2) == 0 {
		m.Operator = pick(g.Rand, "+", "-", "*", "/", "/")
	}
	m.FieldID, m.Where = operand()
	if m.Operator != "" {
		if g.Intn(3) == 0 {
			m.RightValue = json.Number(pick(g.Rand, "10000", "0.5", "-3", "100"))
		} else {
			// 同一字段自己相减、相除没有意义，换一个字段。
			for m.RightFieldID = m.FieldID; m.RightFieldID == m.FieldID; {
				m.RightFieldID, m.RightWhere = operand()
			}
			if g.grouped && !strings.HasPrefix(m.RightFieldID, engine.StructuredMetricRef) && g.Intn(3) == 0 {
				m.RightAggregation = pick(g.Rand, "sum", "avg", "max", "count", "count_distinct")
			}
		}
	}
	g.metrics = append(g.metrics, m)
	if g.numeric(engine.StructuredMetricRef+m.ID) && g.Intn(3) == 0 {
		choices := []string{"share", "rank"}
		if g.period != "" {
			choices = append(choices, "cumulative", "mom", "yoy")
		} else if g.grouped {
			choices = append(choices, "mom", "yoy")
		}
		last := &g.metrics[len(g.metrics)-1]
		last.Transform = pick(g.Rand, choices...)
		switch {
		case (last.Transform == "mom" || last.Transform == "yoy") && g.period == "":
			// 期间可以不是维度，此时取最近一期。
			last.PeriodFieldID = "month"
		case last.Transform != "share" && last.Transform != "rank" || g.Intn(2) == 0:
		case !g.grouped:
			last.Within = pick(g.Rand, "region", "month")
		case len(g.dims) > 0:
			last.Within = pick(g.Rand, g.dims...)
		}
	}
}

// oracleRun 是对一条规则的独立计算。
type oracleRun struct {
	rule   engine.StructuredRule
	orders []oracleRow
	goals  []oracleRow
	rows   []oracleRow
	// base 是已算好的统计基准，键为条件的引用、种类与范围。
	base map[string]map[int]oracleValue
	// trends 是各趋势条件的结论，键为条件与行号。
	trends map[string]bool
}

// trend 独立判断一个趋势条件：按对象与期间重算整条规则的指标，再逐个对象看相邻两期。
func (o *oracleRun) trend(t engine.StructuredTerm) {
	objects := slices.DeleteFunc(slices.Clone(o.rule.Dimensions), func(id string) bool { return id == t.PeriodFieldID })
	inner := &oracleRun{goals: o.goals, rule: engine.StructuredRule{Scope: o.rule.Scope, Metrics: o.rule.Metrics, PeriodFieldID: t.PeriodFieldID, Dimensions: append(slices.Clone(objects), t.PeriodFieldID)}}
	for _, r := range o.orders {
		if !blankOracle(r[t.PeriodFieldID]) {
			inner.orders = append(inner.orders, r)
		}
	}
	series := map[string][]oracleRow{}
	for _, r := range inner.run() {
		series[partKey(r, objects)] = append(series[partKey(r, objects)], r)
	}
	for i, r := range o.rows {
		list := series[partKey(r, objects)]
		slices.SortFunc(list, func(a, b oracleRow) int { return order(a[t.PeriodFieldID], b[t.PeriodFieldID]) })
		hit := len(list) >= max(2, t.Periods)
		if hit && t.Periods > 0 {
			list = list[len(list)-t.Periods:]
		}
		for j := 1; j < len(list) && hit; j++ {
			a, b := list[j-1][t.Ref], list[j][t.Ref]
			hit = a != nil && b != nil && (t.Operator == "rising" && order(b, a) > 0 || t.Operator == "falling" && order(b, a) < 0)
		}
		o.trends[trendKey(t)+strconv.Itoa(i)] = hit
	}
}

// oracleValueOf 把 JSON 取值换成计算用的取值。
func oracleValueOf(v any) oracleValue {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		return x
	}
	if r, ok := new(big.Rat).SetString(fmt.Sprint(v)); ok {
		return r
	}
	return fmt.Sprint(v)
}

// oracleRows 把数据换成以字段标识为键的行。
func oracleRows(rows []body, columns []engine.Column, prefix string) []oracleRow {
	out := make([]oracleRow, len(rows))
	for i, r := range rows {
		out[i] = oracleRow{}
		for _, c := range columns {
			out[i][prefix+c.FieldID] = oracleValueOf(r[c.Field])
		}
	}
	return out
}

// blankOracle 判断取值为空或空文本。
func blankOracle(v oracleValue) bool { return v == nil || v == "" }

// same 判断两个取值相同，两个空值视为相同。
func same(a, b oracleValue) bool {
	x, xok := a.(*big.Rat)
	y, yok := b.(*big.Rat)
	if xok && yok {
		return x.Cmp(y) == 0
	}
	return !xok && !yok && a == b
}

// order 比较两个非空取值。
func order(a, b oracleValue) int {
	if x, ok := a.(*big.Rat); ok {
		if y, ok := b.(*big.Rat); ok {
			return x.Cmp(y)
		}
	}
	return strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
}

// oracleMonths 把月份换成序号，便于前后推算。
func oracleMonths(v oracleValue) (int, bool) {
	at, err := time.Parse("2006-01", fmt.Sprint(v))
	return at.Year()*12 + int(at.Month()), err == nil
}

// holds 判断一行是否满足条件；rows 是当前全部结果，i 是该行的位置，排名按 rows 计算。
func (o *oracleRun) holds(rows []oracleRow, i int, t engine.StructuredTerm) bool {
	if t.Group != nil {
		return o.match(rows, i, *t.Group)
	}
	if t.Trend() {
		return o.trends[trendKey(t)+rows[i]["#"].(*big.Rat).Num().String()]
	}
	v := rows[i][t.Ref]
	compare := func(op string, w oracleValue) bool {
		switch op {
		case "eq":
			return same(v, w)
		case "ne":
			return !same(v, w)
		}
		if v == nil || w == nil {
			return false
		}
		c := order(v, w)
		return op == "gt" && c > 0 || op == "gte" && c >= 0 || op == "lt" && c < 0 || op == "lte" && c <= 0
	}
	if t.Base != nil {
		w := rows[i][t.Base.Ref]
		if t.Base.Type != "ref" {
			w = o.base[t.Ref+t.Base.Type+t.Base.Within][int(rows[i]["#"].(*big.Rat).Num().Int64())]
		}
		if x, ok := w.(*big.Rat); ok && t.Base.Factor > 0 {
			factor, _ := new(big.Rat).SetString(strconv.FormatFloat(t.Base.Factor, 'f', -1, 64))
			w = new(big.Rat).Mul(x, factor)
		}
		return compare(t.Operator, w)
	}
	switch t.Operator {
	case "is_null":
		return blankOracle(v)
	case "is_not_null":
		return !blankOracle(v)
	case "in", "not_in":
		hit := slices.ContainsFunc(t.Value.([]any), func(w any) bool { return v != nil && same(v, oracleValueOf(w)) })
		return hit == (t.Operator == "in")
	case "contains":
		return v != nil && strings.Contains(strings.ToLower(fmt.Sprint(v)), strings.ToLower(fmt.Sprint(t.Value)))
	case "between":
		return compare("gte", oracleValueOf(t.Value)) && compare("lte", oracleValueOf(t.Upper))
	case "top", "bottom":
		if v == nil {
			return false
		}
		// 名次是比它更靠前的个数加一，空值不占名次；限定了范围时只与同一范围（及同一期间）的结果比较。
		rank, among := 1, []string{}
		if t.Within != "" {
			if among = append(among, t.Within); o.rule.PeriodFieldID != "" {
				among = append(among, o.rule.PeriodFieldID)
			}
		}
		for _, r := range rows {
			if partKey(r, among) != partKey(rows[i], among) {
				continue
			}
			if w := r[t.Ref]; w != nil && (t.Operator == "top" && order(w, v) > 0 || t.Operator == "bottom" && order(w, v) < 0) {
				rank++
			}
		}
		return rank <= t.Value.(int)
	case "within":
		at, ok := oracleMonths(v)
		now := 2026*12 + 3
		from, to := now, now
		switch t.Value {
		case "last_month":
			from, to = now-1, now-1
		case "last_months":
			from = now - t.Count + 1
		}
		return ok && at >= from && at <= to
	}
	return compare(t.Operator, oracleValueOf(t.Value))
}

// match 判断一行是否满足一组条件。
func (o *oracleRun) match(rows []oracleRow, i int, g engine.StructuredGroup) bool {
	for _, t := range g.Conditions {
		if hit := o.holds(rows, i, t); hit == (g.Match == "any") {
			return hit
		}
	}
	return g.Match != "any"
}

// aggregate 汇总一组行的一个字段。where 不为空时只统计满足条件的行：合计与计数没有满足的行时为 0。
func (o *oracleRun) aggregate(rows []oracleRow, agg, field string, where *engine.StructuredGroup) oracleValue {
	var list []*big.Rat
	var values []oracleValue
	distinct := map[string]bool{}
	outside := false
	for i, r := range rows {
		if where != nil && !o.match(rows, i, *where) {
			outside = true
			continue
		}
		v := r[field]
		if blankOracle(v) {
			continue
		}
		if x, ok := v.(*big.Rat); ok {
			list = append(list, x)
			distinct[x.RatString()] = true
		} else {
			distinct["text:"+fmt.Sprint(v)] = true
		}
		values = append(values, v)
	}
	switch agg {
	case "count":
		return big.NewRat(int64(len(values)), 1)
	case "count_distinct":
		return big.NewRat(int64(len(distinct)), 1)
	}
	if len(values) == 0 {
		if agg == "sum" && outside {
			return new(big.Rat)
		}
		return nil
	}
	switch agg {
	case "max":
		return slices.MaxFunc(values, order)
	case "min":
		return slices.MinFunc(values, order)
	}
	sum := new(big.Rat)
	for _, x := range list {
		sum.Add(sum, x)
	}
	if agg == "avg" {
		sum.Quo(sum, big.NewRat(int64(len(list)), 1))
	}
	return sum
}

// calculate 计算两项运算，任一为空或除以 0 时为空。
func calculate(op string, a, b oracleValue) oracleValue {
	x, ok := a.(*big.Rat)
	y, valid := b.(*big.Rat)
	if !ok || !valid || op == "/" && y.Sign() == 0 {
		return nil
	}
	out := new(big.Rat)
	switch op {
	case "+":
		return out.Add(x, y)
	case "-":
		return out.Sub(x, y)
	case "*":
		return out.Mul(x, y)
	}
	return out.Quo(x, y)
}

// sixDigits 按平台的约定把数值保留 6 位小数，其他取值原样返回。
func sixDigits(v oracleValue) oracleValue {
	if x, ok := v.(*big.Rat); ok {
		v, _ = new(big.Rat).SetString(x.FloatString(6))
	}
	return v
}

// partKey 是一行在几个字段上的取值，用于分组。
func partKey(r oracleRow, fields []string) string {
	parts := make([]string, len(fields))
	for i, f := range fields {
		parts[i] = fmt.Sprintf("%T%v", r[f], r[f])
	}
	return strings.Join(parts, "|")
}

// latest 独立计算期间不是维度时的环比与同比：按对象与期间重算整条规则，只取有数据的最近一期。
func (o *oracleRun) latest(k int) {
	m := o.rule.Metrics[k]
	ref, period := engine.StructuredMetricRef+m.ID, m.PeriodFieldID
	inner := &oracleRun{goals: o.goals, rule: engine.StructuredRule{Scope: o.rule.Scope, PeriodFieldID: period, Metrics: o.rule.Metrics, Dimensions: append(slices.Clone(o.rule.Dimensions), period)}}
	for _, r := range o.orders {
		if !blankOracle(r[period]) {
			inner.orders = append(inner.orders, r)
		}
	}
	var last oracleValue
	list := inner.run()
	for _, r := range list {
		if last == nil || order(r[period], last) > 0 {
			last = r[period]
		}
	}
	for _, r := range o.rows {
		r[ref] = nil
		for _, one := range list {
			if one[period] == last && partKey(one, o.rule.Dimensions) == partKey(r, o.rule.Dimensions) {
				r[ref] = one[ref]
			}
		}
	}
}

// transform 在算出的指标上求占比、排名、累计、环比或同比，改写该列。within 是占比与排名的比较范围。
func (o *oracleRun) transform(ref, kind, within string) {
	period := o.rule.PeriodFieldID
	others := slices.DeleteFunc(slices.Clone(o.rule.Dimensions), func(id string) bool { return id == period })
	var same []string
	if period != "" {
		same = []string{period}
	}
	if within != "" {
		same = append(same, within)
	}
	// 平台把每一步的结果保留 6 位小数，变换以保留后的数值计算；合计接近 0 时差别会放大到看得见。
	for _, r := range o.rows {
		r[ref] = sixDigits(r[ref])
	}
	out := make([]oracleValue, len(o.rows))
	for i, r := range o.rows {
		v, _ := r[ref].(*big.Rat)
		at, _ := oracleMonths(r[period])
		switch kind {
		case "share", "rank":
			total, rank := new(big.Rat), int64(1)
			for _, other := range o.rows {
				if w, ok := other[ref].(*big.Rat); ok && partKey(other, same) == partKey(r, same) {
					if total.Add(total, w); v != nil && w.Cmp(v) > 0 {
						rank++
					}
				}
			}
			if v == nil {
				continue
			}
			if out[i] = big.NewRat(rank, 1); kind == "share" {
				out[i] = nil
				if share, ok := calculate("/", v, total).(*big.Rat); ok {
					out[i] = share.Mul(share, big.NewRat(100, 1))
				}
			}
		default:
			var sum *big.Rat
			for _, other := range o.rows {
				w, ok := other[ref].(*big.Rat)
				then, _ := oracleMonths(other[period])
				if !ok || partKey(other, others) != partKey(r, others) {
					continue
				}
				if kind == "cumulative" && then <= at {
					if sum == nil {
						sum = new(big.Rat)
					}
					sum.Add(sum, w)
				}
				if v != nil && (kind == "mom" && then == at-1 || kind == "yoy" && then == at-12) && w.Sign() != 0 {
					change := new(big.Rat).Quo(new(big.Rat).Sub(v, w), new(big.Rat).Abs(w))
					out[i] = change.Mul(change, big.NewRat(100, 1))
				}
			}
			if sum != nil {
				out[i] = sum
			}
		}
	}
	for i := range o.rows {
		// 变换的结果同样保留 6 位小数，再供其他指标引用。
		o.rows[i][ref] = sixDigits(out[i])
	}
}

// baselines 按全部结果算好各条件要比较的平均值、最大值与最小值。
func (o *oracleRun) baselines() {
	for i := range o.rows {
		o.rows[i]["#"] = big.NewRat(int64(i), 1)
	}
	for _, part := range o.rule.ActiveParts() {
		var groups []engine.StructuredGroup
		if part.Scoring != nil {
			for _, item := range part.Scoring.Items {
				groups = append(groups, item.StructuredGroup)
			}
		}
		for _, f := range part.Filters {
			groups = append(groups, f.StructuredGroup)
		}
		for _, tag := range part.Tags {
			for _, c := range tag.Cases {
				groups = append(groups, c.StructuredGroup)
			}
		}
		for _, g := range groups {
			for _, t := range g.Terms() {
				if t.Trend() {
					o.trend(t)
				}
				if t.Base == nil || t.Base.Type == "ref" {
					continue
				}
				var fields []string
				for _, f := range []string{o.rule.PeriodFieldID, t.Base.Within} {
					if f != "" {
						fields = append(fields, f)
					}
				}
				values := map[int]oracleValue{}
				for i, r := range o.rows {
					var peers []oracleRow
					for _, other := range o.rows {
						if partKey(other, fields) == partKey(r, fields) {
							peers = append(peers, other)
						}
					}
					values[i] = o.aggregate(peers, t.Base.Type, t.Ref, nil)
				}
				o.base[t.Ref+t.Base.Type+t.Base.Within] = values
			}
		}
	}
}

// keep 只留下满足判断的行。判断先对全部行完成再取舍，因此排名不受取舍过程影响。
func (o *oracleRun) keep(hit func(i int) bool) {
	flags := make([]bool, len(o.rows))
	for i := range o.rows {
		flags[i] = hit(i)
	}
	var out []oracleRow
	for i, r := range o.rows {
		if flags[i] {
			out = append(out, r)
		}
	}
	o.rows = out
}

// run 按规则的含义算出结果行。
func (o *oracleRun) run() []oracleRow {
	o.base, o.trends = map[string]map[int]oracleValue{}, map[string]bool{}
	source := o.orders
	o.rows = source
	if o.rule.Scope != nil {
		o.keep(func(i int) bool { return o.match(source, i, *o.rule.Scope) })
	}
	details, groups := o.rows, [][]oracleRow{}
	if o.rule.Grouped() {
		at := map[string]int{}
		o.rows = nil
		if len(o.rule.Dimensions) == 0 {
			// 对全部数据统计时总有一行，没有明细时计数为 0、其余为空。
			o.rows, groups, at[""] = []oracleRow{{}}, append(groups, nil), 0
		}
		for _, r := range details {
			key := partKey(r, o.rule.Dimensions)
			i, ok := at[key]
			if !ok {
				i, at[key] = len(groups), len(groups)
				groups = append(groups, nil)
				row := oracleRow{}
				for _, id := range o.rule.Dimensions {
					row[id] = r[id]
				}
				o.rows = append(o.rows, row)
			}
			groups[i] = append(groups[i], r)
		}
	}
	metrics, _ := o.rule.MetricOrder()
	for _, k := range metrics {
		m := o.rule.Metrics[k]
		ref := engine.StructuredMetricRef + m.ID
		side := func(i int, agg, field string, where *engine.StructuredGroup) oracleValue {
			switch {
			case strings.HasPrefix(field, engine.StructuredMetricRef) || !o.rule.Grouped():
				return o.rows[i][field]
			case strings.HasPrefix(field, "rel:goals:"):
				var peers []oracleRow
				for _, g := range o.goals {
					hit := true
					for _, id := range o.rule.Dimensions {
						hit = hit && same(g[map[string]string{"region": "rel:goals:area", "month": "rel:goals:month"}[id]], o.rows[i][id])
					}
					if hit {
						peers = append(peers, g)
					}
				}
				// 关联数据集没有对应的行时指标为空。
				if len(peers) == 0 {
					return nil
				}
				return o.aggregate(peers, agg, field, where)
			}
			return o.aggregate(groups[i], agg, field, where)
		}
		values := make([]oracleValue, len(o.rows))
		for i := range o.rows {
			values[i] = side(i, m.Aggregation, m.FieldID, m.Where)
			if m.Operator != "" {
				right := oracleValueOf(m.RightValue)
				if m.RightValue == nil {
					right = side(i, m.RightAgg(), m.RightFieldID, m.RightWhere)
				}
				values[i] = calculate(m.Operator, values[i], right)
			}
		}
		for i := range o.rows {
			o.rows[i][ref] = values[i]
		}
		if m.PeriodFieldID != "" && !slices.Contains(o.rule.Dimensions, m.PeriodFieldID) {
			o.latest(k)
		} else if m.Transform != "" {
			if o.rule.PeriodFieldID == "" && m.PeriodFieldID != "" {
				// 期间是维度但规则没有指定期间：按指标自己的期间计算。
				o.rule.PeriodFieldID = m.PeriodFieldID
				o.transform(ref, m.Transform, m.Within)
				o.rule.PeriodFieldID = ""
			} else {
				o.transform(ref, m.Transform, m.Within)
			}
		}
	}
	// 指标都算完后保留 6 位小数：条件与排序看到的就是结果中的数值；指标之间的引用在此之前按原算式算完。
	for _, r := range o.rows {
		for _, m := range o.rule.Metrics {
			r[engine.StructuredMetricRef+m.ID] = sixDigits(r[engine.StructuredMetricRef+m.ID])
		}
	}
	o.baselines()
	for _, list := range o.base {
		for i, v := range list {
			list[i] = sixDigits(v)
		}
	}
	for _, part := range o.rule.ActiveParts() {
		o.part(part.StructuredPart)
	}
	if len(o.rule.Sort) > 0 {
		slices.SortStableFunc(o.rows, func(a, b oracleRow) int {
			for _, s := range o.rule.Sort {
				x, y := a[s.Ref], b[s.Ref]
				c := 0
				switch {
				case x == nil && y == nil:
				case x == nil:
					return 1
				case y == nil:
					return -1
				default:
					if c = order(x, y); s.Direction != "asc" {
						c = -c
					}
				}
				if c != 0 {
					return c
				}
			}
			return 0
		})
	}
	if o.rule.Limit > 0 && len(o.rows) > o.rule.Limit {
		o.rows = o.rows[:o.rule.Limit]
	}
	return o.rows
}

// part 执行一条业务规则：评分、取舍、标记、只列出命中的结果。
func (o *oracleRun) part(part engine.StructuredPart) {
	if s := part.Scoring; s != nil {
		totals := make([]*big.Rat, len(o.rows))
		for i := range o.rows {
			totals[i] = new(big.Rat).SetFloat64(s.Base)
			for _, item := range s.Items {
				if o.match(o.rows, i, item.StructuredGroup) {
					totals[i].Add(totals[i], new(big.Rat).SetFloat64(item.Points))
				}
			}
		}
		for i, r := range o.rows {
			r["column:"+cmp.Or(s.Label, "总分")], r[engine.StructuredScoreRef], r["score:"+part.ID] = totals[i], totals[i], totals[i]
		}
	}
	for _, f := range part.Filters {
		o.keep(func(i int) bool { return o.match(o.rows, i, f.StructuredGroup) == (f.Action == "keep") })
	}
	for _, tag := range part.Tags {
		values := make([]oracleValue, len(o.rows))
		for i := range o.rows {
			values[i] = tag.Default
			for _, c := range tag.Cases {
				if o.match(o.rows, i, c.StructuredGroup) {
					values[i] = c.Value
					break
				}
			}
		}
		for i, r := range o.rows {
			r["column:"+tag.Label] = values[i]
		}
	}
	if part.HitsOnly {
		o.keep(func(i int) bool {
			return slices.ContainsFunc(part.Tags, func(t engine.StructuredTag) bool { return o.rows[i]["column:"+t.Label] != t.Default })
		})
	}
}

// oracleDatasets 是映射用的三个数据集。
func oracleDatasets() []structuredDataset {
	return []structuredDataset{{ID: "orders", Name: "订单", Columns: oracleOrderColumns}, {ID: "goals", Name: "目标", Columns: targetTestColumns}, {ID: "areas", Name: "区域档案", Columns: areaTestColumns}}
}

// runChain 映射规则并执行算子链路，replay 为真时再把冻结的链路重放一次核对一致。返回结果行与可输出的字段；规则无法映射时 issues 不为空。
func runChain(t *testing.T, rule engine.StructuredRule, d oracleData, replay bool) (rows []body, columns []structuredColumn, issues []engine.Issue, err error) {
	rules := []engine.StructuredRule{rule}
	datasets := oracleDatasets()
	datasets[0].Columns = d.orderColumns()
	preview := compileStructuredRules(rules, datasets)
	if len(preview.Issues) > 0 {
		return nil, nil, preview.Issues, nil
	}
	job := &unitAnalysisJob{title: "核对", orchestrating: true, fullRows: true, ids: map[string]string{"orders": "d1", "goals": "d2", "areas": "d3"}, structured: rules}
	job.inputs = []conclusionDatasetInput{{ID: "d1", Dataset: "orders", Name: "订单", Columns: d.orderColumns(), Rows: d.orders},
		{ID: "d2", Dataset: "goals", Name: "目标", Columns: targetTestColumns, Rows: d.goals}, {ID: "d3", Dataset: "areas", Name: "区域档案", Columns: areaTestColumns, Rows: d.areas}}
	for i := range job.inputs {
		key, err := lockDatasetKey(job.inputs[i], nil, engine.Table{})
		if err != nil {
			return nil, nil, nil, err
		}
		if job.inputs[i].key, job.inputs[i].keys = key, (keyTracker{locked: true}); key.Source != keyNone {
			job.inputs[i].keys.add(key.Fields)
		}
	}
	job.logic = structuredDraftRules(rules, preview)
	opt := draftRuleOptimization(ruleDrafts{Logic: job.logic})
	job.optimization = &opt
	handler := newRuleConfigMCPHandler(job)
	mapped := structuredJobPlan(job, handler)
	if len(mapped.Issues) > 0 {
		return nil, nil, mapped.Issues, nil
	}
	plan := newProcessingPlanHandler(handler)
	plan.recipes, plan.outputs = mapped.design()
	if res := plan.run(t.Context(), json.RawMessage(`{}`)); res.IsError || !plan.settle() || !plan.passed && !onlyDataHints(res) {
		raw, _ := json.Marshal(res.StructuredContent)
		return nil, nil, nil, fmt.Errorf("run failed: %s", truncateRunes(string(raw), 1500))
	}
	_, finals := replayedOutputs(handler.processed)
	if len(finals) != 1 {
		return nil, nil, nil, fmt.Errorf("finals = %v", finals)
	}
	final := handler.processed[finals[0]]
	if !replay {
		return final.Rows, mapped.Columns[rule.RuleID], nil, nil
	}
	chain := &previewChain{Design: handler.design}
	for _, p := range handler.processed {
		chain.Calls = append(chain.Calls, previewCall{ID: p.ID, Args: p.Call})
	}
	replayed, err := replayPreviewChain(job, chain)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("replay: %w", err)
	}
	if jsonFingerprint(replayed[finals[0]].Rows) != jsonFingerprint(final.Rows) {
		return nil, nil, nil, fmt.Errorf("replay differs")
	}
	return final.Rows, mapped.Columns[rule.RuleID], nil, nil
}

// onlyDataHints 判断没有通过的核对项是否都只是对作者的提示：条件或关联在这组随机数据中没有一行符合，对比率又求了占比、累计，或同一指标自己相除。
func onlyDataHints(res mcpToolResult) bool {
	raw, _ := json.Marshal(res.StructuredContent)
	var out struct {
		Failures     []struct{ Code string }
		OutputIssues []string
		Missing      []any
		Errors       []any
	}
	if json.Unmarshal(raw, &out) != nil || len(out.Missing)+len(out.Errors) > 0 {
		return false
	}
	return !slices.ContainsFunc(out.Failures, func(f struct{ Code string }) bool {
		return !slices.Contains([]string{"FILTER_FIELD_MISMATCH", "RATE_SUMMED", "SELF_DIFFERENCE"}, f.Code)
	}) &&
		!slices.ContainsFunc(out.OutputIssues, func(text string) bool { return !strings.Contains(text, "没有一行匹配") })
}

// oracleShow 是取值的文字，用于报告与比较。
func oracleShow(v oracleValue) string {
	if r, ok := v.(*big.Rat); ok {
		f, _ := r.Float64()
		return strconv.FormatFloat(f, 'g', 9, 64)
	}
	if v == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%q", v)
}

// oracleDiff 逐行逐列比较，返回第一处不同，shares 是求占比的指标；名次与基准等辅助列不在规则的含义之内，不比较。
func oracleDiff(got []body, want []oracleRow, columns []structuredColumn, shares map[string]bool) string {
	if len(got) != len(want) {
		return fmt.Sprintf("rows: chain %d, expected %d", len(got), len(want))
	}
	for i := range got {
		for _, col := range columns {
			expected, known := want[i][col.Ref]
			actual, present := got[i][col.Name]
			if col.Hidden == present {
				return fmt.Sprintf("column %s hidden=%v present=%v", col.Name, col.Hidden, present)
			}
			if !known || col.Hidden {
				continue
			}
			// 没有「其余」取值的标记为空文本，与空值视为相同。
			if a, b := oracleValueOf(transportScalar(actual)), expected; blankOracle(a) && blankOracle(b) {
				continue
			} else if x, ok := b.(*big.Rat); ok {
				// 占比在结果中保留两位小数，条件与排序仍按未取整的数值判断。
				if strings.Contains(col.Name, "的比例") && shares[col.Ref] {
					x, _ = new(big.Rat).SetString(x.FloatString(2))
				}
				// 每一步的结果保留 6 位小数，连续运算的误差随数值大小放大，按相对误差比较。
				y, valid := new(big.Rat).SetString(fmt.Sprint(transportScalar(actual)))
				if actual == nil || !valid || oracleShow(x) != oracleShow(y) && new(big.Rat).Abs(new(big.Rat).Sub(x, y)).Cmp(new(big.Rat).Add(big.NewRat(1, 1000000), new(big.Rat).Abs(new(big.Rat).Mul(x, big.NewRat(1, 100000))))) > 0 {
					return fmt.Sprintf("row %d %s: chain %v, expected %s", i, col.Name, actual, oracleShow(b))
				}
			} else if fmt.Sprint(actual) != fmt.Sprint(b) {
				return fmt.Sprintf("row %d %s: chain %v, expected %s", i, col.Name, actual, oracleShow(b))
			}
		}
	}
	return ""
}

// TestStructuredOracle: 随机组合的规则经算子链路算出的结果，与按规则含义直接计算的结果逐行逐列一致。
// 种子固定，失败可以重现；RULEHUB_ORACLE_CASES 与 RULEHUB_ORACLE_SEED 用于在本地加大数量或换一批组合。
func TestStructuredOracle(t *testing.T) {
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", processSocket(t))
	defer func(now func() time.Time) { relativeNow = now }(relativeNow)
	relativeNow = func() time.Time { return time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC) }
	number := func(name string, fallback int) int {
		if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
			return n
		}
		return fallback
	}
	cases, first := number("RULEHUB_ORACLE_CASES", 80), number("RULEHUB_ORACLE_SEED", 1)
	var mu sync.Mutex
	var wg sync.WaitGroup
	var failures []string
	compared, nonEmpty, refused := 0, 0, map[string]int{}
	seeds := make(chan int)
	for range 6 {
		wg.Go(func() {
			for seed := range seeds {
				g := &oracleGen{Rand: rand.New(rand.NewSource(int64(seed)))}
				data := g.data()
				rule := g.rule()
				rows, columns, issues, err := runChain(t, rule, data, seed%4 == 0)
				o := &oracleRun{rule: rule, orders: oracleRows(data.orders, oracleOrderColumns, ""), goals: oracleRows(data.goals, targetTestColumns, "rel:goals:")}
				zones := map[any]any{}
				for _, r := range data.areas {
					zones[r["区域名"]] = r["大区"]
				}
				for _, r := range o.orders {
					r["rel:areas:zone"] = zones[r["region"]]
				}
				problem := ""
				if err != nil {
					problem = err.Error()
				} else if len(issues) == 0 {
					want := o.run()
					shares := map[string]bool{}
					for _, m := range rule.Metrics {
						shares[engine.StructuredMetricRef+m.ID] = m.Transform == engine.StructuredTransformShare
					}
					if problem = oracleDiff(rows, want, columns, shares); problem == "" && len(want) > 0 {
						mu.Lock()
						nonEmpty++
						mu.Unlock()
					}
				}
				mu.Lock()
				if len(issues) > 0 {
					refused[issues[0].Message]++
				} else {
					compared++
				}
				if problem != "" {
					raw, _ := json.Marshal(rule)
					failures = append(failures, fmt.Sprintf("seed %d: %s\n  %s", seed, problem, raw))
				}
				mu.Unlock()
			}
		})
	}
	for i := range cases {
		seeds <- first + i
	}
	close(seeds)
	wg.Wait()
	t.Logf("compared %d, with rows %d, refused %v", compared, nonEmpty, refused)
	slices.Sort(failures)
	if len(failures) > 0 {
		t.Fatalf("%d of %d differ:\n%s", len(failures), compared, strings.Join(failures[:min(len(failures), 200)], "\n"))
	}
	if compared < cases/2 || nonEmpty < cases/4 {
		t.Fatalf("too few comparable rules: %d of %d, %d with rows", compared, cases, nonEmpty)
	}
}

// TestStructuredTrendOracle: 「连续增长或下降」随机组合的结果与直接计算一致：全部期间或最近几期、一项或两项运算、保留、过滤与标记。
func TestStructuredTrendOracle(t *testing.T) {
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", processSocket(t))
	hits := 0
	for seed := range 40 {
		g := &oracleGen{Rand: rand.New(rand.NewSource(int64(seed)))}
		// 取值少而期间多，使增长、下降、持平与缺数据都会出现。
		var data oracleData
		for range 4 + g.Intn(10) {
			data.orders = append(data.orders, body{"区域": pick(g.Rand, "华东", "华北", "华南"), "月份": pick(g.Rand, "2026-01", "2026-02", "2026-03", "2026-04"), "编号": "001", "日期": "2026-03-01",
				"销售额": pick[any](g.Rand, json.Number("100"), json.Number("200"), json.Number("300"), json.Number("-50"), nil), "成本": pick[any](g.Rand, json.Number("0"), json.Number("50"), json.Number("80")), "数量": json.Number("1")})
		}
		rule := engine.StructuredRule{RuleID: "r", Enabled: true, DatasetID: "orders", Kind: engine.StructuredKindTrend, Subject: engine.StructuredSubject{Aggregation: pick(g.Rand, "sum", "avg", "max", "count"), FieldID: "sales"},
			Condition: engine.StructuredCondition{Operator: pick(g.Rand, "rising", "falling"), PeriodFieldID: "month", Periods: pick(g.Rand, 0, 2, 3)}, Action: engine.StructuredAction{Type: pick(g.Rand, "keep", "drop", "tag")}}
		if rule.Action.Type == "tag" {
			rule.Action.Label = "趋势"
		}
		if g.Intn(4) > 0 {
			rule.Dimensions = []string{"region"}
		}
		if g.Intn(3) == 0 {
			rule.Subject.Operator, rule.Subject.RightFieldID = pick(g.Rand, "-", "/"), "cost"
		}
		if g.Intn(3) == 0 {
			rule.Scope = &engine.StructuredGroup{Conditions: []engine.StructuredTerm{{Ref: "sales", Operator: "ne", Value: json.Number("200")}}}
		}
		rows, columns, issues, err := runChain(t, rule, data, true)
		if err != nil || len(issues) > 0 {
			t.Fatalf("seed %d: %v %v", seed, err, issues)
		}

		// 先按维度与月份汇总，再逐个对象看相邻两期。
		o := &oracleRun{rule: engine.StructuredRule{Scope: rule.Scope, Dimensions: append(slices.Clone(rule.Dimensions), "month"),
			Metrics: []engine.StructuredMetric{{ID: "m", StructuredSubject: rule.Subject}}}, orders: oracleRows(data.orders, oracleOrderColumns, "")}
		series, first := map[string][]oracleRow{}, []string{}
		for _, r := range o.run() {
			key := partKey(r, rule.Dimensions)
			if series[key] == nil {
				first = append(first, key)
			}
			series[key] = append(series[key], r)
		}
		var want []string
		for _, key := range first {
			list := series[key]
			slices.SortFunc(list, func(a, b oracleRow) int { return order(a["month"], b["month"]) })
			enough := len(list) >= max(2, rule.Condition.Periods)
			if n := rule.Condition.Periods; n > 0 && enough {
				list = list[len(list)-n:]
			}
			hit := enough
			for i := 1; i < len(list) && hit; i++ {
				a, b := list[i-1]["metric:m"], list[i]["metric:m"]
				hit = a != nil && b != nil && (rule.Condition.Operator == "rising" && order(b, a) > 0 || rule.Condition.Operator == "falling" && order(b, a) < 0)
			}
			if hit {
				hits++
			}
			name := fmt.Sprint(list[0]["region"])
			if rule.Action.Type == "tag" {
				want = append(want, name+map[bool]string{true: "是", false: "否"}[hit])
			} else if hit == (rule.Action.Type == "keep") {
				want = append(want, name)
			}
		}
		var got []string
		for _, r := range rows {
			name := fmt.Sprint(r["区域"])
			if rule.Action.Type == "tag" {
				name += fmt.Sprint(r["趋势"])
			}
			got = append(got, name)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			raw, _ := json.Marshal(rule)
			t.Errorf("seed %d: chain %v, expected %v (%v)\n%s\n%v", seed, got, want, columns, raw, data.orders)
		}
	}
	if hits < 5 {
		t.Fatalf("too few trends: %d", hits)
	}
}

// oracleOrder 是一行只含区域、销售额与成本的订单，数值为空文本时为空值。
func oracleOrder(region, sales, cost string) body {
	number := func(s string) any {
		if s == "" {
			return nil
		}
		return json.Number(s)
	}
	return body{"区域": region, "月份": "2026-03", "编号": "001", "日期": "2026-03-01", "销售额": number(sales), "成本": number(cost), "数量": json.Number("1")}
}

// TestStructuredBlankRanking: 没有数据的对象不参与排名：「排名后 1 名」选出数值最小的，而不是空值；升序排列时空值也在最后。
func TestStructuredBlankRanking(t *testing.T) {
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", processSocket(t))
	data := oracleData{orders: []body{oracleOrder("华东", "300", "1"), oracleOrder("华北", "", "1"), oracleOrder("华南", "100", "1"), oracleOrder("西南", "200", "1")}}
	rank := salesTotal
	rank.ID, rank.Transform = "k", engine.StructuredTransformRank
	build := func(edit func(*engine.StructuredRule)) string {
		rows, _, issues, err := runChain(t, analysisRule("r", func(r *engine.StructuredRule) {
			r.Dimensions, r.Metrics = []string{"region"}, []engine.StructuredMetric{salesTotal, rank}
			edit(r)
		}), data, true)
		if err != nil || len(issues) > 0 {
			t.Fatal(err, issues)
		}
		return strings.Join(column(rows, "区域"), ",") + " " + strings.Join(column(rows, "销售额合计排名"), ",")
	}
	if got := build(func(r *engine.StructuredRule) {
		r.Filters = []engine.StructuredFilter{{Action: "keep", StructuredGroup: when("", term("metric:s", "bottom", 1))}}
	}); got != "华南 3" {
		t.Errorf("bottom = %s", got)
	}
	if got := build(func(r *engine.StructuredRule) { r.Sort = []engine.StructuredSort{{Ref: "metric:s", Direction: "asc"}} }); got != "华南,西南,华东,华北 3,2,1,<nil>" {
		t.Errorf("ascending = %s", got)
	}
}

// TestStructuredShareUnrounded: 占比按未取整的数值判断，结果中显示两位小数；按占比设条件的规则能通过核验。
func TestStructuredShareUnrounded(t *testing.T) {
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", processSocket(t))
	share := salesTotal
	share.Transform = engine.StructuredTransformShare
	// 三个区域各占 33.333…%：不低于 33.333 成立；若先取整为 33.33 就不成立。
	rows, _, issues, err := runChain(t, analysisRule("r", func(r *engine.StructuredRule) {
		r.Dimensions, r.Metrics = []string{"region"}, []engine.StructuredMetric{share}
		r.Filters = []engine.StructuredFilter{{Action: "keep", StructuredGroup: when("", term("metric:s", "gte", json.Number("33.333")))}}
	}), oracleData{orders: []body{oracleOrder("华东", "100", "1"), oracleOrder("华北", "100", "1"), oracleOrder("华南", "100", "1")}}, true)
	if err != nil || len(issues) > 0 {
		t.Fatal(err, issues)
	}
	if got := column(rows, "销售额合计占全部的比例"); !slices.Equal(got, []string{"33.33", "33.33", "33.33"}) {
		t.Fatalf("shares = %v", got)
	}
}

// TestStructuredManyParts: 一个数据集的规则较多时，映射出的步骤超过智能体编写时的上限也能执行；过多时在规则页指出，不会到运行时才失败。
func TestStructuredManyParts(t *testing.T) {
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", processSocket(t))
	build := func(n int) engine.StructuredRule {
		return analysisRule("r", func(r *engine.StructuredRule) {
			r.Dimensions, r.Metrics = []string{"region"}, []engine.StructuredMetric{salesTotal}
			for i := range n {
				r.Parts = append(r.Parts, engine.StructuredPart{ID: "p" + strconv.Itoa(i), Template: "threshold",
					Filters: []engine.StructuredFilter{{Action: "drop", StructuredGroup: when("", term("metric:s", "eq", i))}}})
			}
		})
	}
	data := oracleData{orders: []body{oracleOrder("华东", "3", "1"), oracleOrder("华北", "500", "1")}}
	rows, _, issues, err := runChain(t, build(20), data, true)
	if err != nil || len(issues) > 0 || strings.Join(column(rows, "区域"), ",") != "华北" {
		t.Fatalf("rows = %v, %v, %v", rows, issues, err)
	}
	if _, _, issues, _ = runChain(t, build(80), data, false); len(issues) == 0 || !strings.Contains(issues[0].Message, "规则过多") {
		t.Fatalf("issues = %v", issues)
	}
}

// TestStructuredHitsOnlyDefault: 各分支的标记值都与「其余」相同时分不出哪些命中，须在配置时指出，不能列出全部结果。
func TestStructuredHitsOnlyDefault(t *testing.T) {
	mapped := compileStructuredRules([]engine.StructuredRule{analysisRule("r", func(r *engine.StructuredRule) {
		r.HitsOnly = true
		r.Tags = []engine.StructuredTag{{Label: "等级", Default: "高", Cases: []engine.StructuredCase{{Value: "高", StructuredGroup: when("", term("sales", "gt", 1))}}}}
	})}, oracleDatasets())
	if len(mapped.Issues) != 1 || !strings.HasSuffix(mapped.Issues[0].Field, "/hitsOnly") {
		t.Fatalf("issues = %+v", mapped.Issues)
	}
}

// TestStructuredBlankText: 空文本与「为空」的含义一致，带不带统计条件都不计数，也不会成为最小值。
func TestStructuredBlankText(t *testing.T) {
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", processSocket(t))
	blank := oracleOrder("华东", "100", "1")
	blank["编号"] = ""
	where := when("", term("sales", "gt", 0))
	count := func(id, agg string, where *engine.StructuredGroup) engine.StructuredMetric {
		return engine.StructuredMetric{ID: id, Name: id, StructuredSubject: engine.StructuredSubject{Aggregation: agg, FieldID: "code", Where: where}}
	}
	rows, _, issues, err := runChain(t, analysisRule("r", func(r *engine.StructuredRule) {
		r.Dimensions = []string{"region"}
		r.Metrics = []engine.StructuredMetric{count("a", "count", nil), count("b", "count", &where), count("c", "count_distinct", nil), count("d", "count_distinct", &where), count("e", "min", nil)}
	}), oracleData{orders: []body{blank, oracleOrder("华东", "200", "1")}}, true)
	if err != nil || len(issues) > 0 {
		t.Fatal(err, issues)
	}
	if got := cells(rows, "a", "b", "c", "d", "e"); got != "1/1/1/1/001" {
		t.Fatalf("counts = %s", got)
	}
	// 对全部数据统计而没有明细时，带不带统计条件的计数都是 0。
	rows, _, issues, err = runChain(t, analysisRule("r", func(r *engine.StructuredRule) {
		none := when("", term("sales", "gt", 9999))
		r.Scope, r.Metrics = &none, []engine.StructuredMetric{count("a", "count", nil), count("b", "count", &where)}
	}), oracleData{orders: []body{blank}}, true)
	if err != nil || len(issues) > 0 {
		t.Fatal(err, issues)
	}
	if got := cells(rows, "a", "b"); got != "0/0" {
		t.Fatalf("empty counts = %s", got)
	}
}

// TestStructuredNestedPrecision: 指标引用另一个很小的比值时不受中间取整影响。
func TestStructuredNestedPrecision(t *testing.T) {
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", processSocket(t))
	rows, _, issues, err := runChain(t, analysisRule("r", func(r *engine.StructuredRule) {
		r.Dimensions = []string{"region"}
		r.Metrics = []engine.StructuredMetric{metric("a", "单位数量", "qty", "/", "sales", nil), metric("b", "还原", "qty", "/", "metric:a", nil)}
	}), oracleData{orders: []body{oracleOrder("华东", "7000", "1")}}, true)
	if err != nil || len(issues) > 0 {
		t.Fatal(err, issues)
	}
	// 1 ÷ (1 ÷ 7000) = 7000；若用取整后的 0.000143 会得到 6993。
	if got := cells(rows, "还原"); got != "7000" {
		t.Fatalf("nested = %s", got)
	}
}

// TestStructuredNamedText: 文字与日期的最大、最小值起了名称后仍是原来的取值，并能用于条件。
func TestStructuredNamedText(t *testing.T) {
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", processSocket(t))
	late := oracleOrder("华东", "100", "1")
	late["月份"], late["日期"] = "2026-04", "2026-04-05"
	top := func(id, name, field string) engine.StructuredMetric {
		return engine.StructuredMetric{ID: id, Name: name, StructuredSubject: engine.StructuredSubject{Aggregation: "max", FieldID: field}}
	}
	rows, _, issues, err := runChain(t, analysisRule("r", func(r *engine.StructuredRule) {
		r.Dimensions = []string{"region"}
		r.Metrics = []engine.StructuredMetric{top("a", "最近月份", "month"), top("b", "最近日期", "day")}
		r.Filters = []engine.StructuredFilter{{Action: "keep", StructuredGroup: when("", term("metric:a", "eq", "2026-04"))}}
	}), oracleData{orders: []body{late, oracleOrder("华东", "200", "1"), oracleOrder("华北", "200", "1")}}, true)
	if err != nil || len(issues) > 0 {
		t.Fatal(err, issues)
	}
	if got := cells(rows, "区域", "最近月份", "最近日期"); got != "华东/2026-04/2026-04-05" {
		t.Fatalf("named = %s", got)
	}
}
