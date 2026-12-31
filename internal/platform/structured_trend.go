package platform

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

// 本文件实现指标的趋势条件「持续增长」「持续下降」，以及期间不是维度时的环比与同比。
//
// 规则的结果每个对象一行，而趋势要逐期比较，因此另用一套步骤按「对象 + 期间」重算同一个指标，
// 与上期比较后得出每个对象是否成立，再把结论对齐到结果的每一行。取舍、标记与评分只看这一列结论，
// 所以趋势可以与其他条件用「且」「或」及括号任意组合，一份结果中也可以判断多个指标的趋势。

// structuredTrendNames 是趋势方向的名称，用于文字与列名。
var structuredTrendNames = map[string]string{engine.StructuredOpRising: "增长", engine.StructuredOpFalling: "下降"}

// trimMetric 取出引用中的指标标识。
func trimMetric(ref string) string { return strings.TrimPrefix(ref, engine.StructuredMetricRef) }

// trendKey 是一个趋势条件的标识，内容相同的条件只判断一次。
func trendKey(t engine.StructuredTerm) string {
	return jsonFingerprint([]any{t.Ref, t.Operator, t.PeriodFieldID, t.Periods})
}

// trendTerm 把趋势条件落成对判断列的检查，并给出文字，如 按「月份」最近 3 期持续增长。at 是条件在规则中的路径。
func (c *structuredCompiler) trendTerm(st *analysisState, t engine.StructuredTerm, target structuredTarget, at string) (mcpDatasetFilter, string, bool) {
	period, ok := c.column(t.PeriodFieldID, at+"/periodFieldId", "所选的期间字段")
	if !ok {
		return mcpDatasetFilter{}, "", false
	}
	if !target.numeric {
		c.fail(at+"/operator", "只有数值才能判断持续增长或下降")
		return mcpDatasetFilter{}, "", false
	}
	column := st.trends[trendKey(t)]
	if column == "" {
		// 判断步骤无法生成时，原因已由 trends 记录。
		return mcpDatasetFilter{}, "", false
	}
	text := "按「" + period.Field + "」"
	if t.Periods > 0 {
		text += fmt.Sprintf("最近 %d 期", t.Periods)
	}
	return mcpDatasetFilter{Field: column, Op: "eq", Value: 1}, text + "持续" + structuredTrendNames[t.Operator], true
}

// trends 在取舍与标记之前算好各趋势条件的结论，使前面规则的取舍不影响后面的判断。每个条件一套辅助步骤，
// 放入 c.helpers；返回把结论对齐到当前结果的步骤。比较的期数与满足的期数留在结果中，便于核对结论的来历。
func (c *structuredCompiler) trends(st *analysisState) []mcpProcessStep {
	st.trends = map[string]string{}
	type placedTerm struct {
		engine.StructuredTerm
		at string
	}
	var list []placedTerm
	for _, placed := range resultGroups(st.rule) {
		for _, t := range placed.group.Terms() {
			target, ok := st.metrics[trimMetric(t.Ref)]
			_, known := c.byID[t.PeriodFieldID]
			// 引用的指标或期间有问题时由条件本身报告。
			if !t.Trend() || !ok || !known || !target.numeric || slices.ContainsFunc(list, func(o placedTerm) bool { return trendKey(o.StructuredTerm) == trendKey(t) }) {
				continue
			}
			list = append(list, placedTerm{t, placed.path})
		}
	}
	var steps []mcpProcessStep
	for _, t := range list {
		target := st.metrics[trimMetric(t.Ref)]
		// 只有一个趋势条件时列名从简，多个时冠以指标名称以便区分。
		prefix := ""
		if len(list) > 1 {
			prefix = target.column
		}
		total := st.frame.add(prefix + map[bool]string{true: "比较期数", false: "期数"}[t.Periods > 0])
		counted := st.frame.add(prefix + structuredTrendNames[t.Operator] + "期数")
		// 期数先以辅助列带入，再写成结果中的列（见下）。
		rawTotal, rawCounted, flag := st.frame.helper(total+"原值"), st.frame.helper(counted+"原值"), st.frame.helper("趋势成立")
		helper, ok := c.trendRecipe(st.rule, t.StructuredTerm, t.at, target, rawTotal, rawCounted, flag)
		if !ok {
			continue
		}
		steps = append(steps, c.align(st, helper, []string{rawTotal, rawCounted, flag})...)
		// 期间全部为空的对象没有可比较的期次，期数写为 0。
		for _, pair := range [][2]string{{total, rawTotal}, {counted, rawCounted}} {
			fill := c.step("derive")
			fill.Field, fill.Expr = pair[0], "if(is_null({"+pair[1]+"}), 0, {"+pair[1]+"})"
			steps = append(steps, fill)
		}
		st.trends[trendKey(t.StructuredTerm)] = flag
	}
	return steps
}

// align 登记一套按对象计算的辅助步骤，返回把它的 fields 列带入当前结果的步骤。没有维度时两边各只有一个对象，
// 用取值相同的辅助列对齐。
func (c *structuredCompiler) align(st *analysisState, helper structuredRecipe, fields []string) []mcpProcessStep {
	var steps []mcpProcessStep
	on := make([]mcpJoinKey, 0, len(helper.Grain))
	for _, name := range helper.Grain {
		on = append(on, mcpJoinKey{Left: name, Right: name})
	}
	if len(on) == 0 {
		if st.aligned == "" {
			st.aligned = st.frame.helper(structuredRelatedKey)
			key := c.step("derive")
			key.Field, key.Expr = st.aligned, "1"
			steps = append(steps, key)
		}
		key := c.step("derive")
		key.Field, key.Expr = st.aligned, "1"
		helper.Steps, helper.Fields = append(helper.Steps, key), append(helper.Fields, st.aligned)
		on = []mcpJoinKey{{Left: st.aligned, Right: st.aligned}}
	}
	join := c.step("join")
	join.With, join.On, join.How, join.Fields = structuredHelperMark+strconv.Itoa(len(c.helpers)), on, "left", fields
	c.helpers = append(c.helpers, helper)
	return append(steps, join)
}

// periodSeries 是一个指标按「对象 + 期间」重算的结果：steps 是计算步骤，column 是指标所在的列，objects 是确定对象的维度。
type periodSeries struct {
	steps   []mcpProcessStep
	frame   *structuredFrame
	column  string
	objects []string
	period  string
}

// series 按对象与期间重算指标 id，供逐期比较。对象由期间以外的维度确定；期间为空的明细排不出先后，不参与计算。
// 占比与排名在每个期间内比较。at 是使用它的条件或指标的路径，what 说明用途，用于报告问题。
func (c *structuredCompiler) series(rule engine.StructuredRule, id, periodID, at, what string) (periodSeries, bool) {
	inner := &structuredCompiler{ds: c.ds, byID: c.byID, links: c.links, helpers: c.helpers, wheres: c.wheres, names: map[string]string{}, path: c.path, ref: c.ref}
	sub := engine.StructuredRule{RuleID: rule.RuleID, DatasetID: rule.DatasetID, Kind: rule.Kind, Related: rule.Related, PeriodFieldID: periodID}
	sub.Dimensions = append(slices.DeleteFunc(slices.Clone(rule.Dimensions), func(id string) bool { return id == periodID }), periodID)
	dated := engine.StructuredTerm{Ref: periodID, Operator: engine.StructuredOpIsNotNull}
	scope := engine.StructuredGroup{Conditions: []engine.StructuredTerm{dated}}
	if g := groupValue(rule.Scope); len(g.Conditions) > 0 {
		if g.Match == "any" {
			g = engine.StructuredGroup{Conditions: []engine.StructuredTerm{{Group: rule.Scope}}}
		}
		scope.Conditions = append(slices.Clone(g.Conditions), dated)
	}
	sub.Scope = &scope
	own := false
	for _, m := range rule.MetricClosure(id) {
		// 指标在这里用默认列名：作者起的名称可能与期间字段相同。各变换仍按它原来的期间计算。
		m.Name, m.PeriodFieldID = "", rule.TransformPeriod(m)
		sub.Metrics = append(sub.Metrics, m)
		own = own || slices.ContainsFunc(operands(m.StructuredSubject), func(o structuredOperand) bool { return c.linkOf(o.field) == nil })
	}
	if !own {
		// 指标全部来自关联数据集时，仍以本数据集出现过的期间为准，用一项计数取得这些期间。
		first := c.ds.Columns[0]
		sub.Metrics = append(sub.Metrics, engine.StructuredMetric{StructuredSubject: engine.StructuredSubject{Aggregation: engine.StructuredAggCount, FieldID: cmp.Or(first.FieldID, first.Field)}})
	}
	frame := &structuredFrame{derived: map[string]string{}}
	for _, col := range c.ds.Columns {
		frame.fields = append(frame.fields, col.Field)
	}
	state := &analysisState{rule: sub, frame: frame, metrics: map[string]structuredTarget{}, grouped: true}
	steps, _, _, _, ok := inner.measures(state)
	c.helpers = inner.helpers
	if len(inner.issues) > 0 || !ok {
		for _, problem := range inner.issues {
			c.fail(at, "%s：%s", what, problem.Message)
		}
		return periodSeries{}, false
	}
	return periodSeries{steps: steps, frame: frame, column: state.metrics[id].column, period: c.byID[periodID].Field,
		objects: c.dimensionNames(engine.StructuredRule{Dimensions: sub.Dimensions[:len(sub.Dimensions)-1]})}, true
}

// recipe 是一套辅助步骤，每个对象一行。label 用于命名。
func (c *structuredCompiler) recipe(rule engine.StructuredRule, steps []mcpProcessStep, objects, fields []string, label string) structuredRecipe {
	return structuredRecipe{DatasetID: c.ds.ID, Dataset: c.ds.Name, ref: c.ds.Ref, RuleIDs: []string{rule.RuleID}, Steps: steps,
		Grain: objects, Fields: append(slices.Clone(objects), fields...), label: recipeNameText(label)}
}

// latestChange 求期间不是维度时的环比与同比：按对象与期间算出各期的变化，只取全部数据中最近的一期，再对齐到每个对象。
// 各对象比较的是同一期，最近一期没有数据的对象为空。结果带有本期与上期（同期）的数值，便于核对。
// column 是指标未变换时的列，base 与 change 是结果中上期值与变化率的列名；at 是指标的路径。
func (c *structuredCompiler) latestChange(st *analysisState, m engine.StructuredMetric, column, base, change, at string) ([]mcpProcessStep, bool) {
	what := "计算「" + column + "」的" + structuredTransformNames[m.Transform]
	list, ok := c.series(st.rule, m.ID, st.rule.TransformPeriod(m), at+"/periodFieldId", what)
	if !ok {
		return nil, false
	}
	recent := list.frame.add("倒序期次")
	number := c.step("window")
	number.OrderBy = []mcpDatasetOrder{{Field: list.period, Direction: "desc"}}
	number.Windows = []mcpWindowFunc{{Alias: recent, Fn: "dense_rank"}}
	latest := c.step("filter")
	latest.Conditions, latest.Match = []mcpDatasetFilter{{Field: recent, Op: "eq", Value: 1}}, "all"
	steps := append(list.steps, number, latest)
	name := structuredTransformNames[m.Transform]
	plain := strings.TrimSuffix(list.column, "_"+name)
	// 辅助步骤中的列名按默认取名，这里换成结果中的列名。
	current := st.frame.add(column + "_本期")
	st.frame.fields = append(st.frame.fields, base, change)
	fields := []string{current, base, change}
	for i, from := range []string{plain, plain + strings.TrimPrefix(base, column), list.column} {
		if list.frame.has(fields[i]) {
			continue
		}
		rename := c.step("derive")
		rename.Field, rename.Expr = fields[i], "{"+from+"}"
		steps = append(steps, rename)
	}
	keep := c.step("select")
	keep.Fields = append(slices.Clone(list.objects), fields...)
	helper := c.recipe(st.rule, append(steps, keep), list.objects, fields, column+"最近一期"+name)
	return c.align(st, helper, fields), true
}

// trendRecipe 是判断一个趋势条件的步骤：按对象与期间算出指标，取上期值逐期比较，再按对象统计满足的期数得出结论。
// 对象由期间以外的维度确定；期间本身也是维度时，同一对象的各期结果得到相同的结论。
//
// 「持续增长」指每一期都比上一期高，持平或缺少数值都不算：全部期间时要求增长期数等于期数减一且至少有两期；
// 指定最近 N 期时只看最近的 N-1 次比较，要求全部为增长，不足 N 期的不成立。期间为空的明细排不出先后，不参与判断。
//
// total、counted 与 flag 是步骤结果中期数、满足期数与结论的列名；at 是条件所在条件组的路径，用于报告问题。
func (c *structuredCompiler) trendRecipe(rule engine.StructuredRule, t engine.StructuredTerm, at string, target structuredTarget, total, counted, flag string) (structuredRecipe, bool) {
	list, ok := c.series(rule, trimMetric(t.Ref), t.PeriodFieldID, at, "判断「"+target.column+"」的趋势")
	if !ok {
		return structuredRecipe{}, false
	}
	steps, frame, metric, objects, period := list.steps, list.frame, list.column, list.objects, list.period

	previous, better := frame.add("上期"+metric), frame.add(structuredTrendNames[t.Operator]+"标记")
	lag := c.step("window")
	lag.PartitionBy, lag.OrderBy = objects, []mcpDatasetOrder{{Field: period, Direction: "asc"}}
	lag.Windows = []mcpWindowFunc{{Alias: previous, Fn: "lag", Field: metric, Offset: 1}}
	mark := c.step("derive")
	mark.Field, mark.Default = better, 0
	sign := map[bool]string{true: ">", false: "<"}[t.Operator == engine.StructuredOpRising]
	mark.Cases = []mcpDeriveCase{{When: []mcpDatasetFilter{{Expr: "{" + metric + "} " + sign + " {" + previous + "}"}}, Value: 1}}
	steps = append(steps, lag, mark)
	if t.Periods > 0 {
		recent := frame.add("倒序期次")
		number := c.step("window")
		number.PartitionBy, number.OrderBy = objects, []mcpDatasetOrder{{Field: period, Direction: "desc"}}
		number.Windows = []mcpWindowFunc{{Alias: recent, Fn: "row_number"}}
		latest := c.step("filter")
		latest.Conditions, latest.Match = []mcpDatasetFilter{{Field: recent, Op: "lte", Value: t.Periods - 1}}, "all"
		steps = append(steps, number, latest)
	}
	summary := c.step("aggregate")
	summary.GroupBy = objects
	summary.Metrics = []mcpDatasetMetric{{Alias: total, Op: "count", Field: period}, {Alias: counted, Op: "sum", Field: better}}
	verdict := c.step("derive")
	verdict.Field, verdict.Default = flag, 0
	when := []mcpDatasetFilter{{Expr: "{" + counted + "} >= {" + total + "} - 1"}, {Field: total, Op: "gte", Value: 2}}
	if t.Periods > 0 {
		when = []mcpDatasetFilter{{Field: counted, Op: "gte", Value: t.Periods - 1}}
	}
	verdict.Cases = []mcpDeriveCase{{When: when, Match: "all", Value: 1}}
	return c.recipe(rule, append(steps, summary, verdict), objects, []string{total, counted, flag},
		target.column+"按"+period+structuredTrendNames[t.Operator]+"趋势"), true
}
