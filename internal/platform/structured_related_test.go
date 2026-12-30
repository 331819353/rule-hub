package platform

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"rulehub/internal/engine"
)

// 关联测试用的两个数据集：各区域的月度目标（一对多，用来核对不会重复累加）与区域档案（一对一，带入所属大区）。
var (
	targetTestColumns = []engine.Column{{FieldID: "area", Field: "区域", Label: "区域", Type: "string"}, {FieldID: "month", Field: "月份", Label: "月份", Type: "string"},
		{FieldID: "goal", Field: "目标额", Label: "目标额", Type: "decimal"}}
	areaTestColumns = []engine.Column{{FieldID: "area", Field: "区域名", Label: "区域名", Type: "string"}, {FieldID: "zone", Field: "大区", Label: "大区", Type: "string"}}
)

// relatedTestDatasets 是映射用的三个数据集：订单、目标与区域档案。
func relatedTestDatasets() []structuredDataset {
	return []structuredDataset{{ID: "orders", Name: "订单", Columns: structuredTestColumns}, {ID: "goals", Name: "目标", Columns: targetTestColumns},
		{ID: "areas", Name: "区域档案", Columns: areaTestColumns}}
}

// runRelated 在三个数据集上映射并执行规则，另把冻结的链路重放一次，两次结果须一致。返回交付的结果行。
func runRelated(t *testing.T, rules ...engine.StructuredRule) (map[string][]body, structuredPlan) {
	t.Helper()
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", processSocket(t))
	job, _ := structuredTestJob(rules...)
	goal := func(area, month, value string) body {
		return body{"区域": area, "月份": month, "目标额": json.Number(value)}
	}
	job.inputs = append(job.inputs,
		conclusionDatasetInput{ID: "d2", Dataset: "goals", Name: "目标", Columns: targetTestColumns, Rows: []body{
			goal("华东", "2026-01", "1000"), goal("华东", "2026-02", "1000"), goal("华北", "2026-01", "3000"), goal("西南", "2026-01", "500")}},
		conclusionDatasetInput{ID: "d3", Dataset: "areas", Name: "区域档案", Columns: areaTestColumns, Rows: []body{
			{"区域名": "华东", "大区": "南方"}, {"区域名": "华南", "大区": "南方"}, {"区域名": "华北", "大区": "北方"}}})
	job.ids["goals"], job.ids["areas"] = "d2", "d3"
	// 与正式编排一致：没有声明唯一键的数据集按全部维度推断，关联须在这种情况下也能执行。
	for i := range job.inputs {
		key, err := lockDatasetKey(job.inputs[i], nil, engine.Table{})
		if err != nil {
			t.Fatal(err)
		}
		job.inputs[i].key, job.inputs[i].keys = key, keyTracker{locked: true}
		if key.Source != keyNone {
			job.inputs[i].keys.add(key.Fields)
		}
	}
	preview := compileStructuredRules(rules, relatedTestDatasets())
	job.logic = structuredDraftRules(rules, preview)
	opt := draftRuleOptimization(ruleDrafts{Logic: job.logic})
	job.optimization = &opt
	handler := newRuleConfigMCPHandler(job)
	mapped := structuredJobPlan(job, handler)
	if len(mapped.Issues) > 0 {
		t.Fatalf("mapping issues: %+v", mapped.Issues)
	}
	plan := newProcessingPlanHandler(handler)
	plan.recipes, plan.outputs = mapped.design()
	res := plan.run(t.Context(), json.RawMessage(`{}`))
	if res.IsError || !plan.settle() || !plan.passed {
		raw, _ := json.Marshal(res.StructuredContent)
		t.Fatalf("run failed: %s", raw)
	}
	_, finals := replayedOutputs(handler.processed)
	if len(finals) != len(rules) {
		t.Fatalf("each rule should deliver one result, got %d", len(finals))
	}
	out := map[string][]body{}
	chain := &previewChain{Design: handler.design}
	for _, p := range handler.processed {
		out[recipeOf(p.Name)] = append([]body{}, p.Rows...)
		chain.Calls = append(chain.Calls, previewCall{ID: p.ID, Args: p.Call})
	}
	replayed, err := replayPreviewChain(job, chain)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	for i, p := range replayed {
		if a, b := jsonFingerprint(p.Rows), jsonFingerprint(handler.processed[i].Rows); a != b {
			t.Fatalf("replayed %s differs", p.Name)
		}
	}
	return out, mapped
}

// cells 把几列拼成便于比较的文字，按行排序。
func cells(rows []body, fields ...string) string {
	out := make([]string, len(rows))
	for i, r := range rows {
		var parts []string
		for _, f := range fields {
			if _, ok := r[f]; !ok {
				return "missing column " + f
			}
			parts = append(parts, column([]body{r}, f)[0])
		}
		out[i] = strings.Join(parts, "/")
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// TestStructuredConditionalMetrics: 一个指标可以只统计满足条件的明细，且不影响其他指标；没有满足的明细时合计与计数为 0。
func TestStructuredConditionalMetrics(t *testing.T) {
	invalid := when("", term("status", "eq", "无效"))
	big := when("", term("sales", "gte", json.Number("700")))
	metric := func(id, name, agg, field string, where *engine.StructuredGroup) engine.StructuredMetric {
		return engine.StructuredMetric{ID: id, Name: name, StructuredSubject: engine.StructuredSubject{Aggregation: agg, FieldID: field, Where: where}}
	}
	ratio := metric("r", "无效率", "sum", "sales", &invalid)
	ratio.Operator, ratio.RightFieldID = "/", "sales"
	out, mapped := runRelated(t, analysisRule("cond", func(r *engine.StructuredRule) {
		r.Dimensions = []string{"region"}
		r.Metrics = []engine.StructuredMetric{ratio, metric("n", "大单数", "count", "status", &big), metric("a", "大单均值", "avg", "sales", &big), metric("d", "大单月数", "count_distinct", "month", &big)}
	}))
	rows := out["按区域汇总结果"]
	if got := cells(rows, "区域", "销售额合计（无效）", "销售额合计", "大单数", "大单月数"); got != "华东/0/2100/2/2 华北/0/1500/1/1 华南/9000/9200/1/1" {
		t.Fatalf("rows = %s (%v)", got, rows)
	}
	if got := cells(rows, "区域", "大单均值"); got != "华东/800 华北/800 华南/9000" {
		t.Fatalf("averages = %s", got)
	}
	if got := cells(rows, "无效率"); !strings.Contains(got, "0.978") || !strings.HasPrefix(got, "0 0 ") {
		t.Fatalf("ratio = %s", got)
	}
	if want := "「销售额」合计（仅统计「状态」等于「无效」） / 「销售额」合计"; !strings.Contains(mapped.Sentences["cond"], want) {
		t.Fatalf("sentence = %q", mapped.Sentences["cond"])
	}
}

// TestStructuredRelatedMetrics: 完成率＝订单合计 ÷ 目标合计。两边先各自汇总再对齐，一对多不会重复累加；没有目标的区域为空。
func TestStructuredRelatedMetrics(t *testing.T) {
	goals := []engine.StructuredRelated{{DatasetID: "goals", Keys: []engine.StructuredKey{{Left: "region", Right: "area"}}}}
	january := when("", term("rel:goals:month", "eq", "2026-01"))
	rate := engine.StructuredMetric{ID: "r", Name: "完成率", StructuredSubject: engine.StructuredSubject{Aggregation: "sum", FieldID: "sales", Operator: "/", RightFieldID: "rel:goals:goal"}}
	first := engine.StructuredMetric{ID: "j", StructuredSubject: engine.StructuredSubject{Aggregation: "sum", FieldID: "rel:goals:goal", Where: &january}}
	out, mapped := runRelated(t,
		analysisRule("rate", func(r *engine.StructuredRule) {
			r.Related, r.Scope, r.Dimensions, r.Metrics = goals, validOnly, []string{"region"}, []engine.StructuredMetric{rate, first}
		}),
		analysisRule("whole", func(r *engine.StructuredRule) {
			r.Name, r.Related, r.Scope, r.Metrics = "整体完成", goals, validOnly, []engine.StructuredMetric{rate}
		}))
	if got := cells(out["按区域汇总结果"], "区域", "销售额合计", "目标额合计", "完成率", "目标额合计（2026-01）"); got != "华东/2100/2000/1.05/1000 华北/1500/3000/0.5/3000 华南/200/<nil>/<nil>/<nil>" {
		t.Fatalf("rows = %s", got)
	}
	// 没有维度时两边各得一行整体合计：3800 / 5500；对齐用的辅助列不出现在结果中。
	if got := cells(out["整体完成"], "销售额合计", "目标额合计"); got != "3800/5500" || strings.Contains(jsonText(out["整体完成"]), structuredRelatedKey) {
		t.Fatalf("whole = %s %v", got, out["整体完成"])
	}
	if want := "关联「目标」（区域 对应 区域）；仅看"; !strings.HasPrefix(mapped.Sentences["rate"], want) {
		t.Fatalf("sentence = %q", mapped.Sentences["rate"])
	}
}

// jsonText 是取值的 JSON 文字，便于检查是否含有某一列。
func jsonText(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// TestStructuredRelatedLookup: 关联字段用作维度与条件时逐行带入；再以带入的字段为对应字段时先后关联。
func TestStructuredRelatedLookup(t *testing.T) {
	areas := []engine.StructuredRelated{{DatasetID: "areas", Keys: []engine.StructuredKey{{Left: "region", Right: "area"}}}}
	out, _ := runRelated(t,
		analysisRule("zone", func(r *engine.StructuredRule) {
			r.Related, r.Scope, r.Dimensions, r.Metrics = areas, validOnly, []string{"rel:areas:zone"}, []engine.StructuredMetric{salesTotal}
		}),
		analysisRule("rows", func(r *engine.StructuredRule) {
			south := when("", term("rel:areas:zone", "eq", "南方"), term("month", "eq", "2026-03"))
			r.Name, r.Related, r.Scope = "南方明细", areas, &south
		}))
	if got := cells(out["按大区汇总结果"], "大区", "销售额合计"); got != "北方/1500 南方/2300" {
		t.Fatalf("zones = %s", got)
	}
	if got := cells(out["南方明细"], "区域", "大区", "销售额"); got != "华东/南方/900 华南/南方/200 华南/南方/9000" {
		t.Fatalf("detail = %s", got)
	}
}

// TestStructuredLookupConflict: 同一对应值在关联数据集中有多行且取值不同，不能任取一行，须报错。
func TestStructuredLookupConflict(t *testing.T) {
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", processSocket(t))
	rule := analysisRule("zone", func(r *engine.StructuredRule) {
		r.Related = []engine.StructuredRelated{{DatasetID: "areas", Keys: []engine.StructuredKey{{Left: "region", Right: "area"}}}}
		r.Dimensions, r.Metrics = []string{"rel:areas:zone"}, []engine.StructuredMetric{salesTotal}
	})
	job, _ := structuredTestJob(rule)
	job.inputs = append(job.inputs, conclusionDatasetInput{ID: "d2", Dataset: "areas", Name: "区域档案", Columns: areaTestColumns, Rows: []body{
		{"区域名": "华东", "大区": "南方"}, {"区域名": "华东", "大区": "北方"}, {"区域名": "华北", "大区": "北方"}, {"区域名": "华南", "大区": "南方"}}})
	job.ids["areas"] = "d2"
	if err := job.lockKey(nil, engine.Table{}); err != nil {
		t.Fatal(err)
	}
	job.logic = structuredDraftRules([]engine.StructuredRule{rule}, compileStructuredRules([]engine.StructuredRule{rule}, relatedTestDatasets()))
	opt := draftRuleOptimization(ruleDrafts{Logic: job.logic})
	job.optimization = &opt
	handler := newRuleConfigMCPHandler(job)
	mapped := structuredJobPlan(job, handler)
	plan := newProcessingPlanHandler(handler)
	plan.recipes, plan.outputs = mapped.design()
	res := plan.run(t.Context(), json.RawMessage(`{}`))
	raw, _ := json.Marshal(res.StructuredContent)
	if !strings.Contains(string(raw), "无法确定取哪一行") {
		t.Fatalf("conflicting lookup should fail: %s", raw)
	}
}

// TestStructuredBaselines: 与平均值、另一个指标及其倍数比较；基准在取舍之前算好，后面的条件不受前面取舍影响。
func TestStructuredBaselines(t *testing.T) {
	against := func(ref, op string, base engine.StructuredBase) engine.StructuredTerm {
		return engine.StructuredTerm{Ref: ref, Operator: op, Base: &base}
	}
	out, mapped := runRelated(t,
		analysisRule("avg", func(r *engine.StructuredRule) {
			r.Scope, r.Dimensions, r.Metrics = validOnly, []string{"region"}, []engine.StructuredMetric{salesTotal, costTotal}
			// 平均 3800/3≈1266.7：先去掉华南，再与平均值比较；若基准随取舍变化（1800），华北就不会保留。
			r.Filters = []engine.StructuredFilter{{StructuredGroup: when("", term("region", "ne", "华南")), Action: "keep"},
				{StructuredGroup: when("", against("metric:s", "gt", engine.StructuredBase{Type: "avg"})), Action: "keep"}}
			r.Tags = []engine.StructuredTag{{Label: "利润", Default: "低", Cases: []engine.StructuredCase{
				{StructuredGroup: when("", against("metric:s", "gte", engine.StructuredBase{Type: "ref", Ref: "metric:c", Factor: 1.5})), Value: "高"}}}}
		}),
		analysisRule("within", func(r *engine.StructuredRule) {
			r.Name, r.Scope, r.Dimensions, r.Metrics = "区域内较高的月份", validOnly, []string{"region", "month"}, []engine.StructuredMetric{salesTotal}
			r.Filters = []engine.StructuredFilter{{StructuredGroup: when("", against("metric:s", "gt", engine.StructuredBase{Type: "avg", Within: "region"})), Action: "keep"}}
		}),
		analysisRule("field", func(r *engine.StructuredRule) {
			r.Name = "成本接近销售额"
			r.Scope = &engine.StructuredGroup{Conditions: []engine.StructuredTerm{against("sales", "lt", engine.StructuredBase{Type: "ref", Ref: "cost", Factor: 1.2})}}
		}))
	if got := cells(out["按区域汇总结果"], "区域", "利润"); got != "华东/高 华北/低" {
		t.Fatalf("above average = %s (%v)", got, out["按区域汇总结果"])
	}
	if got := cells(out["区域内较高的月份"], "区域", "月份"); got != "华东/2026-03 华北/2026-02" {
		t.Fatalf("within = %s", got)
	}
	if got := cells(out["成本接近销售额"], "区域", "月份"); got != "华北/2026-02" && got != "华北/2026-02 华北/2026-03" {
		t.Fatalf("field = %s", got)
	}
	for id, want := range map[string]string{"avg": "超过全部结果的平均值", "within": "超过同区域结果的平均值", "field": "低于「成本」的 1.2 倍"} {
		if !strings.Contains(mapped.Sentences[id], want) {
			t.Fatalf("%s sentence = %q", id, mapped.Sentences[id])
		}
	}
}

// TestStructuredRelativeTime: 相对时间按执行当天换算。同一条冻结的链路换一天执行，范围随之移动。
func TestStructuredRelativeTime(t *testing.T) {
	defer func(now func() time.Time) { relativeNow = now }(relativeNow)
	// 东八区 2026-04-01 凌晨，世界时还在 3 月，须按业务时区算作 4 月。
	relativeNow = func() time.Time { return time.Date(2026, 3, 31, 17, 0, 0, 0, time.UTC) }
	last := engine.StructuredGroup{Conditions: []engine.StructuredTerm{{Ref: "month", Operator: "within", Value: "last_month", Format: "month"}}}
	rule := analysisRule("time", func(r *engine.StructuredRule) {
		r.Scope, r.Dimensions, r.Metrics = &last, []string{"month"}, []engine.StructuredMetric{salesTotal}
	})
	out, mapped := runRelated(t, rule)
	if got := cells(out["按月份汇总结果"], "月份", "销售额合计"); got != "2026-03/10400" {
		t.Fatalf("last month = %s", got)
	}
	if !strings.Contains(mapped.Sentences["time"], "仅看「月份」在上月内的数据") {
		t.Fatalf("sentence = %q", mapped.Sentences["time"])
	}
	relativeNow = func() time.Time { return time.Date(2026, 3, 5, 0, 0, 0, 0, time.UTC) }
	out, _ = runRelated(t, rule)
	if got := cells(out["按月份汇总结果"], "月份"); got != "2026-02" {
		t.Fatalf("a month earlier = %s", got)
	}
	// 时间戳以世界时保存，边界也换算成世界时。
	ref := engine.RelativeDateRef(engine.StructuredTerm{Value: "this_month", Format: engine.DateFormatTimestamp}, "start")
	if got, err := substituteParamValue(ref, nil); err != nil || got != "2026-02-28T16:00:00Z" {
		t.Fatalf("timestamp bound = %v %v", got, err)
	}
	bounds := map[string][2]string{"today": {"2026-03-05", "2026-03-06"}, "this_week": {"2026-03-02", "2026-03-09"}, "last_week": {"2026-02-23", "2026-03-02"},
		"last_days": {"2026-02-04", "2026-03-06"}, "last_months": {"2025-10", "2026-04"}, "last_quarter": {"2025-10", "2026-01"}, "this_year": {"2026-01", "2027-01"}}
	for name, want := range bounds {
		count := map[string]int{"last_days": 30, "last_months": 6}[name]
		for i, edge := range []string{"start", "end"} {
			if got, err := substituteParamValue(engine.RelativeDateRef(engine.StructuredTerm{Value: name, Count: count}, edge), nil); err != nil || got != want[i] {
				t.Fatalf("%s %s = %v %v, want %s", name, edge, got, err, want[i])
			}
		}
	}
}

// TestStructuredExtendedIssues: 新增的配置不完整或无法执行时指出位置与原因，不进入链路。
func TestStructuredExtendedIssues(t *testing.T) {
	goals := []engine.StructuredRelated{{DatasetID: "goals", Keys: []engine.StructuredKey{{Left: "region", Right: "area"}}}}
	goal := engine.StructuredMetric{ID: "g", StructuredSubject: engine.StructuredSubject{Aggregation: "sum", FieldID: "rel:goals:goal"}}
	cases := []struct {
		field, message string
		edit           func(*engine.StructuredRule)
	}{
		{"/related/0/keys", "没有对应字段", func(r *engine.StructuredRule) { // 按月份统计，却没有给出月份的对应字段
			r.Related, r.Dimensions, r.Metrics = goals, []string{"region", "month"}, []engine.StructuredMetric{salesTotal, goal}
		}},
		{"/related", "没有关联的数据集", func(r *engine.StructuredRule) {
			r.Dimensions, r.Metrics = []string{"region"}, []engine.StructuredMetric{salesTotal, goal}
		}},
		{"/metrics", "至少保留一个来自「订单」的指标", func(r *engine.StructuredRule) {
			r.Related, r.Dimensions, r.Metrics = goals, []string{"region"}, []engine.StructuredMetric{goal}
		}},
		{"/scope/conditions/0/base/type", "放到结果条件", func(r *engine.StructuredRule) {
			r.Scope = &engine.StructuredGroup{Conditions: []engine.StructuredTerm{{Ref: "sales", Operator: "gt", Base: &engine.StructuredBase{Type: "avg"}}}}
		}},
		{"/scope/conditions/0/value", "只精确到月份", func(r *engine.StructuredRule) {
			r.Scope = &engine.StructuredGroup{Conditions: []engine.StructuredTerm{{Ref: "month", Operator: "within", Value: "last_days", Count: 30, Format: "month"}}}
		}},
		{"/metrics/0/where/conditions/0/ref", "只能按该数据集自己的字段", func(r *engine.StructuredRule) {
			g := goal
			g.Where = &engine.StructuredGroup{Conditions: []engine.StructuredTerm{term("status", "eq", "有效")}}
			r.Related, r.Dimensions, r.Metrics = goals, []string{"region"}, []engine.StructuredMetric{g, salesTotal}
		}},
	}
	for i, c := range cases {
		plan := compileStructuredRules([]engine.StructuredRule{analysisRule("r", c.edit)}, relatedTestDatasets())
		if len(plan.Issues) != 1 || plan.Issues[0].Field != "/config/structuredRules/0"+c.field || !strings.Contains(plan.Issues[0].Message, c.message) {
			t.Errorf("case %d issues = %+v", i, plan.Issues)
		}
	}
}

// TestStructuredTemplates: 评分逐项加总并可按总分评级与排序，扣分与起始分计入总分；只列出命中的结果时去掉没有命中的行。
func TestStructuredTemplates(t *testing.T) {
	score := func(op string, value string) engine.StructuredGroup {
		return when("", term(engine.StructuredScoreRef, op, json.Number(value)))
	}
	out, mapped := runRelated(t,
		analysisRule("score", func(r *engine.StructuredRule) {
			r.Template, r.Scope, r.Dimensions, r.Metrics = engine.StructuredTemplateScore, validOnly, []string{"region"}, []engine.StructuredMetric{salesTotal}
			r.Scoring = &engine.StructuredScoring{Base: 50, Items: []engine.StructuredScoreItem{
				{Name: "规模", StructuredGroup: when("", term("metric:s", "gt", json.Number("1000"))), Points: 30},
				{StructuredGroup: when("", term("metric:s", "top", json.Number("1"))), Points: 20.5},
				// 与平均值比较：全部区域平均约 1266.7，其一半只有华南低于。
				{Name: "偏低", StructuredGroup: when("", engine.StructuredTerm{Ref: "metric:s", Operator: "lt", Base: &engine.StructuredBase{Type: "avg", Factor: 0.5}}), Points: -40}}}
			r.Tags = []engine.StructuredTag{{Label: "评级", Default: "C", Cases: []engine.StructuredCase{{StructuredGroup: score("gte", "100"), Value: "A"}, {StructuredGroup: score("gte", "80"), Value: "B"}}}}
			r.Sort = []engine.StructuredSort{{Ref: engine.StructuredScoreRef, Direction: "desc"}}
		}),
		analysisRule("risk", func(r *engine.StructuredRule) {
			r.Name, r.Template, r.Scope, r.Dimensions, r.Metrics = "风险门店", engine.StructuredTemplateRisk, validOnly, []string{"region"}, []engine.StructuredMetric{salesTotal}
			r.HitsOnly = true
			r.Tags = []engine.StructuredTag{{Label: "风险等级", Default: "无风险", Cases: []engine.StructuredCase{{StructuredGroup: when("", term("metric:s", "lt", json.Number("500"))), Value: "高风险"}}}}
		}))
	// 有效销售额：华东 2100、华北 1500、华南 200。
	if got := cells(out["按区域评分结果"], "区域", "规模得分", "评分项2得分", "偏低得分", "总分", "评级"); got != "华东/30/20.5/0/100.5/A 华北/30/0/0/80/B 华南/0/0/-40/10/C" {
		t.Fatalf("score = %s", got)
	}
	if got := cells(out["风险门店"], "区域", "风险等级"); got != "华南/高风险" {
		t.Fatalf("risk = %s", got)
	}
	if text := mapped.Sentences["score"]; !strings.Contains(text, "评分「总分」：起始 50 分，「销售额合计」超过 1000 加 30 分") || !strings.Contains(text, "扣 40 分") {
		t.Fatalf("sentence = %s", text)
	}
	bad := analysisRule("bad", func(r *engine.StructuredRule) {
		self := score("gt", "1")
		r.Template, r.Dimensions, r.Metrics, r.HitsOnly = "other", []string{"region"}, []engine.StructuredMetric{salesTotal}, true
		r.Scope = &self
		r.Scoring = &engine.StructuredScoring{Items: []engine.StructuredScoreItem{{StructuredGroup: self}}}
	})
	var fields []string
	for _, p := range bad.Problems() {
		fields = append(fields, p.Field)
	}
	for _, want := range []string{"/template", "/scope/conditions/0/ref", "/scoring/items/0/conditions/0/ref", "/scoring/items/0/points", "/hitsOnly"} {
		if !slices.Contains(fields, want) {
			t.Fatalf("problems = %v, missing %s", fields, want)
		}
	}
}

// TestStructuredBrackets: 括号内外的「且」「或」各自成立，用在范围、统计条件、取舍与标记中结果都正确，且判断列不进入结果。
func TestStructuredBrackets(t *testing.T) {
	bracket := func(match string, terms ...engine.StructuredTerm) engine.StructuredTerm {
		g := when(match, terms...)
		return engine.StructuredTerm{Group: &g}
	}
	region := func(name string) engine.StructuredTerm { return term("region", "eq", name) }
	big := term("metric:s", "gt", json.Number("1000"))
	named := func(id string, edit func(*engine.StructuredRule)) engine.StructuredRule {
		return analysisRule(id, func(r *engine.StructuredRule) {
			r.Name, r.Scope, r.Dimensions, r.Metrics = id, validOnly, []string{"region"}, []engine.StructuredMetric{salesTotal}
			edit(r)
		})
	}
	east := func(g engine.StructuredGroup) *engine.StructuredGroup { return &g }
	out, mapped := runRelated(t,
		// 有效销售额：华东 2100、华北 1500、华南 200。
		named("keep", func(r *engine.StructuredRule) {
			r.Filters = []engine.StructuredFilter{{Action: "keep", StructuredGroup: when("", big, bracket("any", region("华南"), region("华东")))}}
		}),
		named("drop", func(r *engine.StructuredRule) {
			r.Filters = []engine.StructuredFilter{{Action: "drop", StructuredGroup: when("any", region("华南"), bracket("", region("华东"), big))}}
		}),
		named("tag", func(r *engine.StructuredRule) {
			r.Tags = []engine.StructuredTag{{Label: "重点", Default: "否", Cases: []engine.StructuredCase{{Value: "是",
				StructuredGroup: when("any", region("华南"), bracket("", big, bracket("any", region("华东"), region("华南"))))}}}}
		}),
		named("scope", func(r *engine.StructuredRule) {
			r.Scope = east(when("", append(slices.Clone(validOnly.Conditions), bracket("any", region("华东"), region("华北")))...))
		}),
		named("where", func(r *engine.StructuredRule) {
			m := salesTotal
			m.Where = east(when("any", region("华南"), bracket("", region("华东"), term("region", "ne", "华北"))))
			r.Metrics = []engine.StructuredMetric{m}
			r.Filters = []engine.StructuredFilter{{Action: "keep", StructuredGroup: when("", term("metric:s", "gt", json.Number("0")))}}
		}))
	for id, want := range map[string]string{"keep": "华东", "drop": "华北", "scope": "华东 华北", "where": "华东 华南"} {
		if got := cells(out[id], "区域"); got != want {
			t.Errorf("%s = %s, want %s", id, got, want)
		}
	}
	if got := cells(out["tag"], "区域", "重点"); got != "华东/是 华北/否 华南/是" {
		t.Errorf("tag = %s", got)
	}
	for id, rows := range out {
		for _, row := range rows {
			for name := range row {
				if strings.Contains(name, "括号条件") {
					t.Fatalf("%s 的结果中出现了判断列 %s", id, name)
				}
			}
		}
	}
	if text := mapped.Sentences["tag"]; !strings.Contains(text, "或 （「销售额合计」超过 1000 且 （「区域」") {
		t.Errorf("sentence = %s", text)
	}
	deep := analysisRule("deep", func(r *engine.StructuredRule) {
		g := when("", bracket("", bracket("", bracket("", region("华东")))))
		r.Scope = &g
	})
	if problems := deep.Problems(); !slices.ContainsFunc(problems, func(p engine.Issue) bool { return strings.Contains(p.Message, "最多嵌套") }) {
		t.Errorf("problems = %v", problems)
	}
}
