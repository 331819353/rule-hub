package platform

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// structuredTestColumns 是测试用订单数据集的字段：字段标识与名称不同，规则按标识引用、步骤按名称执行。
var structuredTestColumns = []engine.Column{
	{FieldID: "region", Field: "区域", Label: "区域", Type: "string"},
	{FieldID: "month", Field: "月份", Label: "月份", Type: "string"},
	{FieldID: "status", Field: "状态", Label: "状态", Type: "string"},
	{FieldID: "sales", Field: "销售额", Label: "销售额", Type: "decimal"},
	{FieldID: "cost", Field: "成本", Label: "成本", Type: "decimal"},
}

// structuredTestJob 构造一个数据集的编排任务：华东逐月增长，华北先升后降，华南只有一个月且含一行无效订单。
func structuredTestJob(rules ...engine.StructuredRule) (*unitAnalysisJob, *ruleConfigMCPHandler) {
	row := func(region, month, status string, sales, cost int) body {
		return body{"区域": region, "月份": month, "状态": status, "销售额": json.Number(fmt.Sprint(sales)), "成本": json.Number(fmt.Sprint(cost))}
	}
	job := &unitAnalysisJob{title: "订单分析", orchestrating: true, fullRows: true, ids: map[string]string{"orders": "d1"}, structured: rules}
	job.inputs = []conclusionDatasetInput{{ID: "d1", Dataset: "orders", Name: "订单", Columns: structuredTestColumns, Rows: []body{
		row("华东", "2026-01", "有效", 500, 200), row("华东", "2026-02", "有效", 700, 300), row("华东", "2026-03", "有效", 900, 400),
		row("华北", "2026-01", "有效", 400, 300), row("华北", "2026-02", "有效", 800, 700), row("华北", "2026-03", "有效", 300, 250),
		row("华南", "2026-03", "有效", 200, 50), row("华南", "2026-03", "无效", 9000, 10),
	}}}
	plan := compileStructuredRules(rules, []structuredDataset{{ID: "orders", Name: "订单", Columns: structuredTestColumns}})
	job.logic = structuredDraftRules(rules, plan)
	opt := draftRuleOptimization(ruleDrafts{Logic: job.logic})
	job.optimization = &opt
	return job, newRuleConfigMCPHandler(job)
}

// 测试中常用的子句。
var (
	validOnly  = &engine.StructuredGroup{Conditions: []engine.StructuredTerm{{Ref: "status", Operator: "eq", Value: "有效"}}}
	salesTotal = engine.StructuredMetric{ID: "s", StructuredSubject: engine.StructuredSubject{Aggregation: "sum", FieldID: "sales"}}
	costTotal  = engine.StructuredMetric{ID: "c", StructuredSubject: engine.StructuredSubject{Aggregation: "sum", FieldID: "cost"}}
)

// analysisRule 是一条启用的分析规则，edit 填写各子句。
func analysisRule(id string, edit func(*engine.StructuredRule)) engine.StructuredRule {
	rule := engine.StructuredRule{RuleID: id, Enabled: true, DatasetID: "orders", Kind: engine.StructuredKindAnalysis}
	edit(&rule)
	return rule
}

// term 是引用指标或字段的一个条件。
func term(ref, op string, value any) engine.StructuredTerm {
	return engine.StructuredTerm{Ref: ref, Operator: op, Value: value}
}

// when 是一组条件，match 为空时须全部满足。
func when(match string, terms ...engine.StructuredTerm) engine.StructuredGroup {
	return engine.StructuredGroup{Match: match, Conditions: terms}
}

// runStructured 映射并执行规则，返回各份结果的行（按结果名称）。
func runStructured(t *testing.T, rules ...engine.StructuredRule) (map[string][]body, *ruleConfigMCPHandler, structuredPlan) {
	t.Helper()
	// 步骤由执行服务计算，未提供地址时跳过。
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", processSocket(t))
	job, handler := structuredTestJob(rules...)
	mapped := structuredJobPlan(job, handler)
	if len(mapped.Issues) > 0 {
		t.Fatalf("mapping issues: %+v", mapped.Issues)
	}
	plan := newProcessingPlanHandler(handler)
	plan.recipes, plan.outputs = mapped.design()
	res := plan.run(t.Context(), json.RawMessage(`{}`))
	if res.IsError {
		t.Fatalf("run failed: %+v", res.StructuredContent)
	}
	if !plan.settle() {
		t.Fatalf("design not adopted: %+v", res.StructuredContent)
	}
	out := map[string][]body{}
	for _, p := range handler.processed {
		rows := make([]body, len(p.Rows))
		for i, r := range p.Rows {
			rows[i] = r
		}
		out[recipeOf(p.Name)] = rows
	}
	return out, handler, mapped
}

// column 取出结果中一列的文字，便于比较。
func column(rows []body, field string) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = fmt.Sprint(transportScalar(r[field]))
	}
	return out
}

// TestStructuredScopeGroupFilter: 范围条件先筛明细，再按维度统计，最后按指标取舍——「指标」在「维度」下「超过」某值时「保留」。
func TestStructuredScopeGroupFilter(t *testing.T) {
	out, _, mapped := runStructured(t, analysisRule("big", func(r *engine.StructuredRule) {
		r.Scope, r.Dimensions, r.Metrics = validOnly, []string{"region"}, []engine.StructuredMetric{salesTotal}
		r.Filters = []engine.StructuredFilter{{StructuredGroup: when("", term("metric:s", "gt", json.Number("1000"))), Action: "keep"}}
	}))
	// 无效订单的 9000 已被范围条件去掉，华南只剩 200。
	rows := out["按区域汇总结果"]
	if got := column(rows, "区域"); !slices.Equal(got, []string{"华东", "华北"}) {
		t.Fatalf("regions = %v", got)
	}
	if got := column(rows, "销售额合计"); !slices.Equal(got, []string{"2100", "1500"}) {
		t.Fatalf("totals = %v", got)
	}
	want := "仅看「状态」等于「有效」的数据；按「区域」统计「销售额」合计；保留「销售额合计」超过 1000 的结果"
	if got := mapped.Sentences["big"]; got != want {
		t.Fatalf("sentence = %q", got)
	}
	ops := make([]string, len(mapped.Recipes[0].Steps))
	for i, step := range mapped.Recipes[0].Steps {
		ops[i] = step.Op
	}
	if len(mapped.Recipes) != 1 || !slices.Equal(ops, []string{"filter", "aggregate", "filter"}) {
		t.Fatalf("steps = %v", ops)
	}
}

// TestStructuredMetricsAndTransforms: 一条规则可以算多个指标，并带两个指标的运算、占比与排名；排序后取前几行。
func TestStructuredMetricsAndTransforms(t *testing.T) {
	margin := engine.StructuredMetric{ID: "r", Name: "投入产出比", StructuredSubject: engine.StructuredSubject{Aggregation: "sum", FieldID: "sales", Operator: "/", RightFieldID: "cost"}}
	share := salesTotal
	share.ID, share.Transform = "p", engine.StructuredTransformShare
	out, _, mapped := runStructured(t, analysisRule("mix", func(r *engine.StructuredRule) {
		r.Name, r.Scope, r.Dimensions = "区域经营", validOnly, []string{"region"}
		r.Metrics = []engine.StructuredMetric{salesTotal, costTotal, margin, share}
		r.Sort, r.Limit = []engine.StructuredSort{{Ref: "metric:r", Direction: "desc"}}, 2
	}))
	rows := out["区域经营"]
	// 华南 200/50=4，华东 2100/900≈2.33，华北 1500/1250=1.2；取前两行。
	if got := column(rows, "区域"); !slices.Equal(got, []string{"华南", "华东"}) {
		t.Fatalf("order = %v (%v)", got, rows)
	}
	if got := column(rows, "成本合计"); !slices.Equal(got, []string{"50", "900"}) {
		t.Fatalf("costs = %v", got)
	}
	// 占比按取前之前的全部区域计算：华东 2100 / 3800。
	if got := column(rows, "销售额合计占全部的比例")[1]; !strings.HasPrefix(got, "55.26") {
		t.Fatalf("share = %v", got)
	}
	if !strings.Contains(mapped.Sentences["mix"], "「销售额」合计占全部的比例") || !strings.HasSuffix(mapped.Sentences["mix"], "按「投入产出比」降序排列；取前 2 行") {
		t.Fatalf("sentence = %q", mapped.Sentences["mix"])
	}
}

// TestStructuredPeriodTransforms: 把一个维度指定为期间后，可以求环比与累计。
func TestStructuredPeriodTransforms(t *testing.T) {
	mom, total := salesTotal, salesTotal
	mom.ID, mom.Transform = "m", engine.StructuredTransformMoM
	total.ID, total.Transform = "t", engine.StructuredTransformCumulative
	out, _, _ := runStructured(t, analysisRule("trend", func(r *engine.StructuredRule) {
		r.Scope, r.Dimensions, r.PeriodFieldID = validOnly, []string{"region", "month"}, "month"
		r.Metrics = []engine.StructuredMetric{mom, total}
		r.Filters = []engine.StructuredFilter{{StructuredGroup: when("", term("region", "eq", "华东")), Action: "keep"}}
		r.Sort = []engine.StructuredSort{{Ref: "month", Direction: "asc"}}
	}))
	rows := out["按区域、月份汇总结果"]
	if got := column(rows, "销售额合计累计"); !slices.Equal(got, []string{"500", "1200", "2100"}) {
		t.Fatalf("cumulative = %v (%v)", got, rows)
	}
	// 环比：700/500-1 = 40%。
	if got := column(rows, "销售额合计_环比")[1]; !strings.HasPrefix(got, "40") {
		t.Fatalf("mom = %v", got)
	}
}

// TestStructuredDropAndTags: 过滤按「或」的条件组去掉结果，空值没有命中而保留；标记按分支取值。
func TestStructuredDropAndTags(t *testing.T) {
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", processSocket(t))
	rule := analysisRule("detail", func(r *engine.StructuredRule) {
		r.Filters = []engine.StructuredFilter{{StructuredGroup: when("any", term("cost", "gte", json.Number("300")), term("status", "eq", "无效")), Action: "drop"}}
		r.Tags = []engine.StructuredTag{{Label: "规模", Default: "小", Cases: []engine.StructuredCase{
			{StructuredGroup: when("", term("sales", "gte", json.Number("700"))), Value: "大"},
			{StructuredGroup: when("", term("sales", "between", json.Number("300")), term("region", "ne", "华南")), Value: "中"},
		}}}
	})
	rule.Tags[0].Cases[1].Conditions[0].Upper = json.Number("699")
	job, handler := structuredTestJob(rule)
	job.inputs[0].Rows = append(job.inputs[0].Rows, body{"区域": "西北", "月份": "2026-03", "状态": "有效", "销售额": json.Number("1"), "成本": nil})
	mapped := structuredJobPlan(job, handler)
	if len(mapped.Issues) > 0 {
		t.Fatalf("issues: %+v", mapped.Issues)
	}
	plan := newProcessingPlanHandler(handler)
	plan.recipes, plan.outputs = mapped.design()
	if res := plan.run(t.Context(), json.RawMessage(`{}`)); res.IsError || !plan.settle() {
		t.Fatalf("run failed: %+v", res.StructuredContent)
	}
	p := handler.processed[0]
	var got []string
	for _, r := range p.Rows {
		got = append(got, fmt.Sprintf("%v%v%v", r["区域"], transportScalar(r["销售额"]), r["规模"]))
	}
	// 成本不低于 300 的（华东 02、03，华北 01、02）与无效订单被去掉；成本为空的西北保留。
	if want := "华东500中,华北300中,华南200小,西北1小"; strings.Join(got, ",") != want {
		t.Fatalf("rows = %v", got)
	}
	if slices.Contains(columnFields(p), "命中过滤条件") {
		t.Fatalf("helper column should be removed: %v", columnFields(p))
	}
}

// trendOf 是一个趋势条件：指标按月份持续增长或下降，periods 为 0 时看全部期间。
func trendOf(ref, op string, periods int) engine.StructuredTerm {
	return engine.StructuredTerm{Ref: ref, Operator: op, PeriodFieldID: "month", Periods: periods}
}

// TestStructuredTrend: 持续增长、下降是指标的条件，可与其他条件组合，也可在一份结果中判断多个指标。
func TestStructuredTrend(t *testing.T) {
	build := func(edit func(*engine.StructuredRule)) engine.StructuredRule {
		return analysisRule("r", func(r *engine.StructuredRule) {
			r.Scope, r.Dimensions, r.Metrics = validOnly, []string{"region"}, []engine.StructuredMetric{salesTotal, costTotal}
			edit(r)
		})
	}
	keep := func(g engine.StructuredGroup) func(*engine.StructuredRule) {
		return func(r *engine.StructuredRule) {
			r.Filters = []engine.StructuredFilter{{StructuredGroup: g, Action: "keep"}}
		}
	}
	// 华东销售额与成本都逐月增长；华北先升后降；华南只有一期。
	out, _, mapped := runStructured(t, build(keep(when("", trendOf("metric:s", "rising", 0), term("metric:s", "gt", json.Number("1000"))))))
	rows := out["按区域汇总结果"]
	if got := column(rows, "区域"); !slices.Equal(got, []string{"华东"}) || column(rows, "销售额合计")[0] != "2100" || column(rows, "增长期数")[0] != "2" || column(rows, "期数")[0] != "3" {
		t.Fatalf("rising and large = %v", rows)
	}
	if want := "仅看「状态」等于「有效」的数据；按「区域」统计「销售额」合计、「成本」合计；保留「销售额合计」按「月份」持续增长 且 「销售额合计」超过 1000 的结果"; mapped.Sentences["r"] != want {
		t.Fatalf("sentence = %q", mapped.Sentences["r"])
	}
	// 两个指标的趋势用「或」相连：华东收入增长，华北最近两期成本下降（700→250）。
	out, _, _ = runStructured(t, build(keep(when("any", trendOf("metric:s", "rising", 0), trendOf("metric:c", "falling", 2)))))
	rows = out["按区域汇总结果"]
	if got := column(rows, "区域"); len(got) != 2 || !slices.Contains(got, "华东") || !slices.Contains(got, "华北") {
		t.Fatalf("either trend = %v", rows)
	}
	for _, f := range []string{"销售额合计增长期数", "成本合计下降期数"} {
		if rows[0][f] == nil {
			t.Fatalf("missing %s in %v", f, rows[0])
		}
	}
	// 期间同时是维度：同一区域的各月得到相同的结论。
	out, _, _ = runStructured(t, build(func(r *engine.StructuredRule) {
		r.Dimensions, r.PeriodFieldID = []string{"region", "month"}, "month"
		r.Tags = []engine.StructuredTag{{Label: "走势", Default: "否", Cases: []engine.StructuredCase{{StructuredGroup: when("", trendOf("metric:s", "rising", 0)), Value: "是"}}}}
	}))
	rows = out["按区域、月份汇总结果"]
	if len(rows) != 7 {
		t.Fatalf("rows by month = %v", rows)
	}
	for _, r := range rows {
		if (r["区域"] == "华东") != (r["走势"] == "是") {
			t.Fatalf("trend by month = %v", r)
		}
	}
	// 没有维度时判断全部数据：各月合计 900、1500、1400，不是持续增长，最近两期下降。
	out, _, mapped = runStructured(t, build(func(r *engine.StructuredRule) {
		r.Dimensions = nil
		r.Tags = []engine.StructuredTag{{Label: "走势", Default: "平稳", Cases: []engine.StructuredCase{
			{StructuredGroup: when("", trendOf("metric:s", "rising", 0)), Value: "上升"}, {StructuredGroup: when("", trendOf("metric:s", "falling", 2)), Value: "回落"}}}}
	}))
	last := mapped.Recipes[len(mapped.Recipes)-1]
	if rows = out[last.Name]; len(rows) != 1 || rows[0]["走势"] != "回落" || slices.Contains(last.Fields, structuredRelatedKey) || slices.Contains(last.Fields, "趋势成立") {
		t.Fatalf("overall trend = %v %v", rows, last.Fields)
	}
}

// TestStructuredMetricOptions: 期间不是维度时的环比取最近一期；占比与排名可限定范围；运算两侧可用不同的聚合方式；「介于」可直接用「或」相连。
func TestStructuredMetricOptions(t *testing.T) {
	mom := salesTotal
	mom.ID, mom.Name, mom.Transform, mom.PeriodFieldID = "g", "增长", engine.StructuredTransformMoM, "month"
	each := engine.StructuredMetric{ID: "e", Name: "单均", StructuredSubject: engine.StructuredSubject{Aggregation: "sum", FieldID: "sales", Operator: "/", RightFieldID: "month", RightAggregation: "count_distinct"}}
	out, handler, mapped := runStructured(t, analysisRule("r", func(r *engine.StructuredRule) {
		r.Scope, r.Dimensions, r.Metrics = validOnly, []string{"region"}, []engine.StructuredMetric{salesTotal, mom, each}
		r.Tags = []engine.StructuredTag{{Label: "关注", Default: "否", Cases: []engine.StructuredCase{{Value: "是",
			StructuredGroup: when("any", engine.StructuredTerm{Ref: "metric:g", Operator: "between", Value: json.Number("-70"), Upper: json.Number("-60")}, term("metric:e", "gte", json.Number("700")))}}}}
	}))
	got := map[string]string{}
	for _, r := range out["按区域汇总结果"] {
		v := func(f string) string { return fmt.Sprint(transportScalar(r[f])) }
		got[v("区域")] = strings.Join([]string{v("增长_本期"), v("增长_上期"), v("增长_环比"), v("单均"), v("关注")}, " ")
	}
	// 华东 900 对 700；华北 300 对 800，下降 62.5%；华南没有上期。
	want := map[string]string{"华东": "900 700 28.571429 700 是", "华北": "300 800 -62.5 500 是", "华南": "200 <nil> <nil> 200 否"}
	if !maps.Equal(got, want) {
		t.Fatalf("got %v\n%s", got, mapped.Sentences["r"])
	}
	percents := map[string]bool{}
	for _, p := range handler.processed {
		percentColumns(p.Call, percents)
	}
	if !percents["增长_环比"] || percents["增长_本期"] || !strings.Contains(mapped.Sentences["r"], "最近一期按「月份」的环比") {
		t.Fatalf("percents = %v, sentence = %s", percents, mapped.Sentences["r"])
	}
	// 每个月的第 1 名：1 月与 3 月华东、2 月华北；占比在同一区域内合计为 100。
	out, _, mapped = runStructured(t, analysisRule("r", func(r *engine.StructuredRule) {
		share := salesTotal
		share.ID, share.Transform, share.Within = "p", engine.StructuredTransformShare, "region"
		r.Scope, r.Dimensions, r.Metrics = validOnly, []string{"region", "month"}, []engine.StructuredMetric{salesTotal, share}
		r.Filters = []engine.StructuredFilter{{Action: "keep", StructuredGroup: when("", engine.StructuredTerm{Ref: "metric:s", Operator: "top", Value: 1, Within: "month"})}}
		r.Sort = []engine.StructuredSort{{Ref: "month", Direction: "asc"}}
	}))
	rows := out["按区域、月份汇总结果"]
	if !slices.Equal(column(rows, "区域"), []string{"华东", "华北", "华东"}) || !slices.Equal(column(rows, "销售额合计占同区域的比例"), []string{"23.81", "53.33", "42.86"}) || !strings.Contains(mapped.Sentences["r"], "在同一「月份」内") {
		t.Fatalf("ranked = %v\n%s", rows, mapped.Sentences["r"])
	}
}

// TestStructuredMetricOptionIssues: 期间与范围选得不对时指到对应的选项。
func TestStructuredMetricOptionIssues(t *testing.T) {
	metric := func(transform, period, within string) engine.StructuredMetric {
		m := salesTotal
		m.Transform, m.PeriodFieldID, m.Within = transform, period, within
		return m
	}
	for name, c := range map[string]struct {
		dims  []string
		m     engine.StructuredMetric
		field string
	}{
		"没有期间":    {[]string{"region"}, metric("mom", "", ""), "/metrics/0/periodFieldId"},
		"累计缺少维度":  {[]string{"region"}, metric("cumulative", "month", ""), "/metrics/0/periodFieldId"},
		"范围不是维度":  {[]string{"region"}, metric("share", "", "month"), "/metrics/0/within"},
		"期间字段已移除": {[]string{"region"}, metric("mom", "gone", ""), "/metrics/0/periodFieldId"},
	} {
		plan := compileStructuredRules([]engine.StructuredRule{analysisRule("r", func(r *engine.StructuredRule) {
			r.Dimensions, r.Metrics = c.dims, []engine.StructuredMetric{c.m}
		})}, []structuredDataset{{ID: "orders", Name: "订单", Columns: structuredTestColumns}})
		if len(plan.Issues) == 0 || plan.Issues[0].Field != "/config/structuredRules/0"+c.field {
			t.Errorf("%s: %+v", name, plan.Issues)
		}
	}
}

// TestStructuredTrendIssues: 趋势条件用错位置或没有填完时指出原因，不进入链路。
func TestStructuredTrendIssues(t *testing.T) {
	for name, c := range map[string]struct {
		want string
		edit func(*engine.StructuredRule)
	}{
		"过滤明细": {"/scope/conditions/0/operator", func(r *engine.StructuredRule) {
			scope := when("", trendOf("sales", "rising", 0))
			r.Scope = &scope
		}},
		"维度": {"/filters/0/conditions/0/operator", func(r *engine.StructuredRule) { r.Filters[0].Conditions[0].Ref = "region" }},
		"逐行": {"/filters/0/conditions/0/operator", func(r *engine.StructuredRule) {
			r.Dimensions, r.Metrics = nil, []engine.StructuredMetric{{ID: "s", StructuredSubject: engine.StructuredSubject{FieldID: "sales", Operator: "-", RightFieldID: "cost"}}}
		}},
		"没有期间":  {"/filters/0/conditions/0/periodFieldId", func(r *engine.StructuredRule) { r.Filters[0].Conditions[0].PeriodFieldID = "" }},
		"期间不存在": {"/filters/0/conditions/0/periodFieldId", func(r *engine.StructuredRule) { r.Filters[0].Conditions[0].PeriodFieldID = "gone" }},
		"只有一期":  {"/filters/0/conditions/0/periods", func(r *engine.StructuredRule) { r.Filters[0].Conditions[0].Periods = 1 }},
		"不是数值": {"/filters/0/conditions/0/operator", func(r *engine.StructuredRule) {
			r.Metrics[0].Aggregation, r.Metrics[0].FieldID = "max", "status"
		}},
	} {
		plan := compileStructuredRules([]engine.StructuredRule{analysisRule("r", func(r *engine.StructuredRule) {
			r.Dimensions, r.Metrics = []string{"region"}, []engine.StructuredMetric{salesTotal}
			r.Filters = []engine.StructuredFilter{{StructuredGroup: when("", trendOf("metric:s", "rising", 0)), Action: "keep"}}
			c.edit(r)
		})}, []structuredDataset{{ID: "orders", Name: "订单", Columns: structuredTestColumns}})
		if len(plan.Issues) != 1 || plan.Issues[0].Field != "/config/structuredRules/0"+c.want || len(plan.Recipes) > 0 {
			t.Errorf("%s: %+v", name, plan.Issues)
		}
	}
}

// TestStructuredLegacyRules: 早期的趋势规则与单句规则改写成指标的条件，判断结果不变。
func TestStructuredLegacyRules(t *testing.T) {
	trend := func(id string, subject engine.StructuredSubject, cond engine.StructuredCondition, action string) engine.StructuredRule {
		return engine.StructuredRule{RuleID: id, Enabled: true, DatasetID: "orders", Kind: engine.StructuredKindTrend, Scope: validOnly,
			Subject: subject, Dimensions: []string{"region"}, Condition: cond, Action: engine.StructuredAction{Type: action}}
	}
	sales := engine.StructuredSubject{Aggregation: "sum", FieldID: "sales"}
	out, _, mapped := runStructured(t, trend("up", sales, engine.StructuredCondition{Operator: "rising", PeriodFieldID: "month"}, "drop"))
	// 华东三个月逐月增长，被过滤；华北先升后降、华南只有一期，都不算持续增长。
	if got := column(out["按区域汇总结果"], "区域"); !slices.Equal(got, []string{"华北", "华南"}) {
		t.Fatalf("after dropping rising regions = %v (%v)", got, out)
	}
	if want := "仅看「状态」等于「有效」的数据；按「区域」统计「销售额」合计；过滤掉「销售额合计」按「月份」持续增长的结果"; mapped.Sentences["up"] != want {
		t.Fatalf("sentence = %q", mapped.Sentences["up"])
	}
	out, _, _ = runStructured(t, trend("up2", sales, engine.StructuredCondition{Operator: "rising", PeriodFieldID: "month", Periods: 2}, "keep"))
	// 只看最近两期：华东 700→900 增长；华北 800→300 下降；华南不足两期。
	if got := column(out["按区域汇总结果"], "区域"); !slices.Equal(got, []string{"华东"}) {
		t.Fatalf("rising over the last two periods = %v", got)
	}
	ratio := engine.StructuredSubject{Aggregation: "sum", FieldID: "sales", Operator: "/", RightFieldID: "cost"}
	out, _, _ = runStructured(t, trend("margin", ratio, engine.StructuredCondition{Operator: "falling", PeriodFieldID: "month"}, "keep"))
	// 销售额/成本：华东 2.5→2.33→2.25 持续下降；华北 1.33→1.14→1.2 不是。
	if got := column(out["按区域汇总结果"], "区域"); !slices.Equal(got, []string{"华东"}) {
		t.Fatalf("falling margin = %v", got)
	}
	// 早期的单句规则：对象、条件与动作改写成一个指标与一次取舍。
	legacy := engine.StructuredRule{RuleID: "old", Enabled: true, DatasetID: "orders", Subject: sales, Dimensions: []string{"region"},
		Condition: engine.StructuredCondition{Operator: "top", Value: json.Number("2")}, Action: engine.StructuredAction{Type: "keep"}}
	out, _, mapped = runStructured(t, legacy)
	if got := column(out["按区域汇总结果"], "区域"); len(got) != 2 || !slices.Contains(got, "华南") || !slices.Contains(got, "华东") {
		t.Fatalf("legacy top regions = %v", got)
	}
	if want := "按「区域」统计「销售额」合计；保留「销售额合计」排名前 2 名的结果"; mapped.Sentences["old"] != want {
		t.Fatalf("legacy sentence = %q", mapped.Sentences["old"])
	}
}

// TestStructuredIssues: 字段不存在、类型不符或内容不全的规则不进入链路，并指出位置。
func TestStructuredIssues(t *testing.T) {
	rules := []engine.StructuredRule{
		analysisRule("gone", func(r *engine.StructuredRule) {
			r.Dimensions, r.Metrics = []string{"region"}, []engine.StructuredMetric{{ID: "m", StructuredSubject: engine.StructuredSubject{Aggregation: "sum", FieldID: "profit"}}}
		}),
		analysisRule("text", func(r *engine.StructuredRule) {
			r.Dimensions, r.Metrics = []string{"region"}, []engine.StructuredMetric{{ID: "m", StructuredSubject: engine.StructuredSubject{Aggregation: "sum", FieldID: "status"}}}
		}),
		analysisRule("value", func(r *engine.StructuredRule) {
			r.Filters = []engine.StructuredFilter{{StructuredGroup: when("", term("sales", "gt", "很多")), Action: "keep"}}
		}),
		analysisRule("detail", func(r *engine.StructuredRule) {
			r.Dimensions, r.Metrics = []string{"region"}, []engine.StructuredMetric{salesTotal}
			r.Filters = []engine.StructuredFilter{{StructuredGroup: when("", term("status", "eq", "有效")), Action: "keep"}}
		}),
		analysisRule("period", func(r *engine.StructuredRule) {
			m := salesTotal
			m.Transform = engine.StructuredTransformMoM
			r.Dimensions, r.Metrics = []string{"region"}, []engine.StructuredMetric{m}
		}),
		analysisRule("empty", func(r *engine.StructuredRule) { r.Dimensions = []string{"region"} }),
		analysisRule("ok", func(r *engine.StructuredRule) {
			r.Filters = []engine.StructuredFilter{{StructuredGroup: when("", term("sales", "gt", json.Number("1"))), Action: "keep"}}
		}),
		{RuleID: "off", DatasetID: "orders"},
	}
	plan := compileStructuredRules(rules, []structuredDataset{{ID: "orders", Name: "订单", Columns: structuredTestColumns}})
	fields := make([]string, len(plan.Issues))
	for i, issue := range plan.Issues {
		fields[i] = issue.Field
	}
	want := []string{"/config/structuredRules/0/metrics/0/fieldId", "/config/structuredRules/1/metrics/0/aggregation",
		"/config/structuredRules/2/filters/0/conditions/0/value", "/config/structuredRules/3/filters/0/conditions/0/ref",
		"/config/structuredRules/4/metrics/0/periodFieldId", "/config/structuredRules/5/metrics"}
	if !slices.Equal(fields, want) {
		t.Fatalf("issue fields = %v", fields)
	}
	if len(plan.Refs) != 1 || plan.Refs["ok"] != "L1" || len(plan.Recipes) != 1 {
		t.Fatalf("only the valid rule should be mapped: %v %+v", plan.Refs, plan.Recipes)
	}
	drafts := structuredDraftRules(rules, plan)
	if len(drafts) != len(rules) || drafts[0].Enabled || !drafts[6].Enabled || drafts[6].Instruction != "保留「销售额」超过 1 的结果" {
		t.Fatalf("drafts = %+v", drafts)
	}
	// 没有映射成功的规则草稿内容为空，只由规则本身的问题说明原因，不提示作者填写看不到的规则指令。
	draft := engine.Config{RuleMode: engine.RuleModeStructured, DataScope: engine.Scope{TableID: "t"}, StructuredRules: rules, AgentLogicRules: drafts}
	for _, structured := range []bool{true, false} {
		if !structured {
			draft.RuleMode = ""
		}
		asked := slices.ContainsFunc(engine.AgentConfigIssues(draft), func(i engine.Issue) bool { return strings.HasSuffix(i.Field, "/instruction") })
		if asked == structured {
			t.Fatalf("structured=%v, instruction asked=%v", structured, asked)
		}
	}
	cfg := engine.Config{RuleMode: engine.RuleModeStructured, DataScope: engine.Scope{TableID: "t"}, StructuredRules: []engine.StructuredRule{rules[6], rules[6]}}
	if issues := cfg.StructuredRuleIssues(); len(issues) == 0 {
		t.Fatalf("duplicate rule ids should be reported")
	}
}

// TestStructuredBrief: 没有设计思路时结论由规则结果直接生成——每份结果一节，逐条写明规则的子句与行数并附结果表；有设计思路时交给撰写者。
func TestStructuredBrief(t *testing.T) {
	_, handler, _ := runStructured(t,
		analysisRule("big", func(r *engine.StructuredRule) {
			r.Scope, r.Dimensions, r.Metrics = validOnly, []string{"region"}, []engine.StructuredMetric{salesTotal}
			r.Filters = []engine.StructuredFilter{{StructuredGroup: when("", term("metric:s", "gt", json.Number("1000"))), Action: "keep"}}
		}),
		analysisRule("none", func(r *engine.StructuredRule) {
			r.Dimensions, r.Metrics = []string{"month"}, []engine.StructuredMetric{salesTotal}
			r.Filters = []engine.StructuredFilter{{StructuredGroup: when("", term("metric:s", "gt", json.Number("99999"))), Action: "keep"}}
		}))
	call := json.RawMessage(`{"steps":[{"op":"window","windows":[{"alias":"销售额合计占全部的比例","fn":"share","field":"销售额合计"},{"alias":"名次","fn":"rank"}]},{"op":"compare_period","mode":"mom","fields":["销售额合计"]}]}`)
	if got := percentColumns(call, nil); len(got) != 2 || !got["销售额合计占全部的比例"] || !got["销售额合计_环比"] || !shareField.MatchString("销售额合计占全部的比例") || !shareField.MatchString("销售额合计占同期全部的比例") {
		t.Fatalf("percent columns = %v", got)
	}
	handler.job.inputs[0].Section = "unit"
	report := handler.structuredBrief(t.Context())
	if report == nil || !report.bound || len(report.Sections) != 3 || len(report.ProcessedDatasets) != 2 || report.Design == nil {
		t.Fatalf("report = %+v", report)
	}
	lead, table, empty := report.Sections[0], report.Sections[1], report.Sections[2]
	wantItems := []string{"规则：仅看「状态」等于「有效」的数据", "规则：按「区域」统计「销售额」合计", "规则：保留「销售额合计」超过 1000 的结果"}
	if lead.Heading != "按区域汇总结果" || len(lead.Items) != 4 || !slices.Equal(lead.Items[:3], wantItems) || !strings.Contains(lead.Items[3], "得到 2 个「区域」") {
		t.Fatalf("lead = %+v", lead)
	}
	if table.Layout != "table" || len(table.Rows) != 2 || !strings.Contains(fmt.Sprint(table.Rows), "华东") || strings.Contains(fmt.Sprint(table.Rows), "华南") {
		t.Fatalf("table = %+v", table)
	}
	if !strings.Contains(strings.Join(empty.Items, ""), "没有符合规则的数据") {
		t.Fatalf("empty = %+v", empty)
	}
	handler.job.design = "## 概览\n说明各区域销售情况。"
	if handler.structuredBrief(t.Context()) != nil {
		t.Fatalf("a unit with a design should be written by the agent")
	}
}
