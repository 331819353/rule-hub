package platform

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// metric 是带运算的合计指标：left 与 right 是字段标识或「metric:标识」，value 不为空时第二项是固定数值。
func metric(id, name, left, operator, right string, value any) engine.StructuredMetric {
	return engine.StructuredMetric{ID: id, Name: name, StructuredSubject: engine.StructuredSubject{Aggregation: "sum",
		FieldID: left, Operator: operator, RightFieldID: right, RightValue: value}}
}

// TestStructuredConstantArithmetic: 指标可以与固定数值运算以换算单位，换算结果可以继续参与其他指标的运算；
// 作者先写利润、后写它引用的成本时，平台自动先算成本。
func TestStructuredConstantArithmetic(t *testing.T) {
	out, _, mapped := runStructured(t, analysisRule("unit", func(r *engine.StructuredRule) {
		r.Name, r.Scope, r.Dimensions = "单位换算", validOnly, []string{"region"}
		r.Metrics = []engine.StructuredMetric{
			metric("rate", "利润率", "metric:profit", "/", "sales", nil),
			metric("profit", "利润", "sales", "-", "metric:cost", nil),
			metric("cost", "换算成本", "cost", "*", "", json.Number("0.5")),
			metric("small", "", "sales", "/", "", json.Number("10000")),
			metric("minus", "调整", "sales", "+", "", json.Number("-100")),
		}
		r.Filters = []engine.StructuredFilter{{StructuredGroup: when("", term("metric:profit", "gt", json.Number("500"))), Action: "keep"}}
	}))
	rows := out["单位换算"]
	// 华东 2100、成本 900；华北 1500、成本 1250；华南利润 200-25=175，被取舍条件去掉。
	for field, want := range map[string][]string{"区域": {"华东", "华北"}, "换算成本": {"450", "625"}, "利润": {"1650", "875"},
		"销售额合计除以10000": {"0.21", "0.15"}, "调整": {"2000", "1400"}} {
		got := column(rows, field)
		for i := range got {
			if strings.Contains(got[i], ".") {
				got[i] = strings.TrimRight(strings.TrimRight(got[i], "0"), ".")
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", field, got, want)
		}
	}
	if got := column(rows, "利润率"); len(got) != 2 || !strings.HasPrefix(got[0], "0.785") || !strings.HasPrefix(got[1], "0.583") {
		t.Errorf("rate = %v", got)
	}
	if got := mapped.Sentences["unit"]; !strings.Contains(got, "「换算成本」（「成本」合计 * 0.5）、「利润」（「销售额」合计 - 「换算成本」）、「利润率」（「利润」 / 「销售额」合计）") {
		t.Errorf("sentence = %q", got)
	}
}

// TestStructuredConstantRows: 逐行判断时同样可以与固定数值运算。
func TestStructuredConstantRows(t *testing.T) {
	out, _, _ := runStructured(t, analysisRule("row", func(r *engine.StructuredRule) {
		m := metric("wan", "销售额万元", "sales", "/", "", json.Number("10000"))
		m.Aggregation = ""
		r.Name, r.Metrics = "逐行换算", []engine.StructuredMetric{m}
		r.Filters = []engine.StructuredFilter{{StructuredGroup: when("", term("metric:wan", "gte", json.Number("0.09"))), Action: "keep"}}
	}))
	if got := column(out["逐行换算"], "销售额"); !slices.Equal(got, []string{"900", "9000"}) {
		t.Fatalf("rows = %v", got)
	}
}

// TestStructuredConstantProblems: 数值未填、除以 0、同时选了字段与数值、引用不存在的指标与循环引用都给出原因。
func TestStructuredConstantProblems(t *testing.T) {
	for name, tc := range map[string]struct {
		metrics []engine.StructuredMetric
		want    string
	}{
		"blank":    {[]engine.StructuredMetric{metric("a", "", "cost", "*", "", "")}, "固定数值"},
		"text":     {[]engine.StructuredMetric{metric("a", "", "cost", "*", "", "1万")}, "固定数值"},
		"zero":     {[]engine.StructuredMetric{metric("a", "", "cost", "/", "", json.Number("0.0"))}, "不能除以 0"},
		"both":     {[]engine.StructuredMetric{metric("a", "", "cost", "/", "sales", json.Number("2"))}, "只能是"},
		"missing":  {[]engine.StructuredMetric{metric("a", "", "cost", "/", "metric:x", nil)}, "已不存在"},
		"nothing":  {[]engine.StructuredMetric{metric("a", "", "cost", "/", "", nil)}, "第二项"},
		"operator": {[]engine.StructuredMetric{salesTotal, metric("a", "", "metric:s", "", "", nil)}, "须选择运算"},
		"cycle":    {[]engine.StructuredMetric{metric("a", "", "cost", "+", "metric:b", nil), metric("b", "", "cost", "+", "metric:a", nil)}, "循环引用"},
	} {
		rule := analysisRule("r", func(r *engine.StructuredRule) { r.Dimensions, r.Metrics = []string{"region"}, tc.metrics })
		plan := compileStructuredRules([]engine.StructuredRule{rule}, []structuredDataset{{ID: "orders", Name: "订单", Columns: structuredTestColumns}})
		if len(plan.Issues) == 0 || !strings.Contains(plan.Issues[0].Message, tc.want) || len(plan.Recipes) != 0 {
			t.Errorf("%s: issues = %+v", name, plan.Issues)
		}
	}
}

// TestStructuredOutputs: 输出设置决定结果有哪些字段及其先后；排序可以引用不输出的字段，隐藏维度后各行仍然保留，
// 没有列出的字段照常输出，结果中已经没有的字段不影响规则。
func TestStructuredOutputs(t *testing.T) {
	rule := func(outputs ...engine.StructuredOutput) engine.StructuredRule {
		return analysisRule("out", func(r *engine.StructuredRule) {
			r.Name, r.Scope, r.Dimensions = "输出", validOnly, []string{"region"}
			r.Metrics = []engine.StructuredMetric{metric("p", "利润", "sales", "-", "cost", nil), salesTotal}
			r.Tags = []engine.StructuredTag{{Label: "等级", Default: "普通", Cases: []engine.StructuredCase{{Value: "高", StructuredGroup: when("", term("metric:p", "gt", json.Number("1000")))}}}}
			r.Sort = []engine.StructuredSort{{Ref: "metric:s", Direction: "asc"}}
			r.Outputs = outputs
		})
	}
	// names 取出映射后结果的字段。
	names := func(plan structuredPlan) []string { return plan.Recipes[len(plan.Recipes)-1].Fields }
	_, _, all := runStructured(t, rule())
	if got := names(all); !slices.Equal(got, []string{"区域", "销售额合计", "成本合计", "利润", "等级"}) {
		t.Fatalf("default = %v", got)
	}
	if got := all.Columns["out"]; got[0].Ref != "region" || got[1].Ref != "metric:s" || got[2].Ref != "column:成本合计" || got[3].Ref != "metric:p" || got[4].Ref != "column:等级" {
		t.Fatalf("refs = %+v", got)
	}
	out, _, mapped := runStructured(t, rule(engine.StructuredOutput{Ref: "column:等级"}, engine.StructuredOutput{Ref: "metric:p"},
		engine.StructuredOutput{Ref: "metric:s", Hidden: true}, engine.StructuredOutput{Ref: "region", Hidden: true}, engine.StructuredOutput{Ref: "metric:gone"}))
	if got := names(mapped); !slices.Equal(got, []string{"等级", "利润", "成本合计"}) {
		t.Fatalf("fields = %v", got)
	}
	rows := out["输出"]
	// 仍按不输出的销售额升序：华南 200、华北 1500、华东 2100。
	if got := column(rows, "利润"); !slices.Equal(got, []string{"150", "250", "1200"}) {
		t.Fatalf("profit = %v", got)
	}
	if _, ok := rows[0]["区域"]; ok || !strings.HasSuffix(mapped.Sentences["out"], "；结果只输出「等级、利润、成本合计」") {
		t.Fatalf("row = %v, sentence = %q", rows[0], mapped.Sentences["out"])
	}
	none := all.Columns["out"]
	var hidden []engine.StructuredOutput
	for _, col := range none {
		hidden = append(hidden, engine.StructuredOutput{Ref: col.Ref, Hidden: true})
	}
	plan := compileStructuredRules([]engine.StructuredRule{rule(hidden...)}, []structuredDataset{{ID: "orders", Name: "订单", Columns: structuredTestColumns}})
	if len(plan.Issues) != 1 || !strings.Contains(plan.Issues[0].Message, "至少选择一个输出字段") || len(plan.Columns["out"]) != 5 {
		t.Fatalf("issues = %+v columns = %+v", plan.Issues, plan.Columns["out"])
	}
}

// TestStructuredOutputsHideDuplicates: 隐藏维度后剩余字段出现相同的行时，结果照常交付，不会因为重复而失败。
func TestStructuredOutputsHideDuplicates(t *testing.T) {
	out, _, _ := runStructured(t, analysisRule("dup", func(r *engine.StructuredRule) {
		r.Name, r.Dimensions, r.Metrics = "重复", []string{"region", "status"}, []engine.StructuredMetric{salesTotal}
		r.Outputs = []engine.StructuredOutput{{Ref: "region", Hidden: true}, {Ref: "metric:s", Hidden: true}}
	}))
	if got := column(out["重复"], "状态"); len(got) != 4 {
		t.Fatalf("rows = %v", got)
	}
}

// TestStructuredParts: 一个数据集的多条业务规则共用维度与指标，写入同一份结果；后面的规则可以用前面评分规则的总分，
// 停用的规则不参与，排序与输出设置对整份结果生效。
func TestStructuredParts(t *testing.T) {
	cases := func(value string, terms ...engine.StructuredTerm) []engine.StructuredCase {
		return []engine.StructuredCase{{Value: value, StructuredGroup: when("", terms...)}}
	}
	rule := analysisRule("parts", func(r *engine.StructuredRule) {
		r.Name, r.Scope, r.Dimensions, r.Metrics = "区域评估", validOnly, []string{"region"}, []engine.StructuredMetric{salesTotal, costTotal}
		r.Parts = []engine.StructuredPart{
			{ID: "a", Template: "classify", Name: "规模分类", Tags: []engine.StructuredTag{{Label: "规模", Default: "小", Cases: cases("大", term("metric:s", "gt", json.Number("1000")))}}},
			{ID: "b", Template: "score", Scoring: &engine.StructuredScoring{Label: "得分", Base: 10, Items: []engine.StructuredScoreItem{
				{Points: 50, StructuredGroup: when("", term("metric:c", "lt", json.Number("1000")))}, {Points: 30, StructuredGroup: when("", term("metric:s", "gt", json.Number("2000")))}}}},
			{ID: "off", Disabled: true, Template: "threshold", Filters: []engine.StructuredFilter{{Action: "drop", StructuredGroup: when("", term("metric:s", "gt", json.Number("0")))}}},
			{ID: "c", Template: "threshold", Filters: []engine.StructuredFilter{{Action: "keep", StructuredGroup: when("", term("score:b", "gte", json.Number("60")))}}},
			{ID: "d", Template: "tag", Tags: []engine.StructuredTag{{Label: "领先", Default: "否", Cases: cases("是", term("metric:s", "top", json.Number("1")))}}},
		}
		r.Sort = []engine.StructuredSort{{Ref: "score:b", Direction: "desc"}}
		r.Outputs = []engine.StructuredOutput{{Ref: "region"}, {Ref: "metric:c", Hidden: true}}
	})
	out, _, mapped := runStructured(t, rule)
	if len(mapped.Recipes) != 1 || len(out) != 1 {
		t.Fatalf("results = %v", out)
	}
	rows := out["区域评估"]
	// 华东 2100/900 得 90 分，华南 200/50 得 60 分，华北 1500/1250 得 10 分被第三条规则去掉。
	for field, want := range map[string][]string{"区域": {"华东", "华南"}, "规模": {"大", "小"}, "得分": {"90", "60"}, "领先": {"是", "否"}} {
		if got := column(rows, field); !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", field, got, want)
		}
	}
	if _, ok := rows[0]["成本合计"]; ok {
		t.Errorf("hidden column in %v", rows[0])
	}
	if got := mapped.Sentences["parts"]; !strings.Contains(got, "「规模分类」规则：标记「规模」") || !strings.Contains(got, "保留「得分」不低于 60 的结果") {
		t.Errorf("sentence = %q", got)
	}

	// 引用排在后面的总分、结果列重名、内容为空与标识重复都指出具体是哪一条规则。
	rule.Sort = nil
	rule.Parts = []engine.StructuredPart{rule.Parts[3], rule.Parts[1], rule.Parts[0], rule.Parts[0], {ID: "e"}}
	var fields []string
	for _, p := range rule.Problems() {
		fields = append(fields, p.Field)
	}
	if want := []string{"/parts/3/partId", "/parts/0/filters/0/conditions/0/ref", "/parts/3/tags/0/label", "/parts/4/template"}; !slices.Equal(fields, want) {
		t.Errorf("problems = %v", fields)
	}
}

// TestStructuredPlainOutput: 只选了数据集、没有任何规则时，结果是它的明细，字段由输出设置决定。
func TestStructuredPlainOutput(t *testing.T) {
	out, _, _ := runStructured(t, analysisRule("plain", func(r *engine.StructuredRule) {
		r.Name, r.Outputs = "明细", []engine.StructuredOutput{{Ref: "sales"}, {Ref: "region"}, {Ref: "month", Hidden: true}, {Ref: "status", Hidden: true}, {Ref: "cost", Hidden: true}}
	}))
	if rows := out["明细"]; len(rows) != 8 || len(rows[0]) != 2 {
		t.Fatalf("rows = %v", rows)
	}
}

// TestStructuredRowParts: 逐行判断同样支持多条规则写入一份结果并选择输出；汇总时先按过滤条件筛选明细再统计。
func TestStructuredRowParts(t *testing.T) {
	parts := []engine.StructuredPart{
		{ID: "a", Template: "threshold", Filters: []engine.StructuredFilter{{Action: "keep", StructuredGroup: when("", term("sales", "gt", json.Number("100")))}}},
		{ID: "b", Template: "score", Scoring: &engine.StructuredScoring{Items: []engine.StructuredScoreItem{{Points: 10, StructuredGroup: when("", term("sales", "gt", json.Number("500")))}}}},
		{ID: "c", Template: "classify", Tags: []engine.StructuredTag{{Label: "分类", Default: "其他", Cases: []engine.StructuredCase{{Value: "A 类", StructuredGroup: when("", term("score:b", "gt", json.Number("5")))}}}}},
	}
	out, _, _ := runStructured(t, analysisRule("rows", func(r *engine.StructuredRule) {
		r.Name, r.Scope, r.Parts = "明细", validOnly, parts
		r.Outputs = []engine.StructuredOutput{{Ref: "region"}, {Ref: "sales"}, {Ref: "month", Hidden: true}, {Ref: "status", Hidden: true}, {Ref: "cost", Hidden: true}}
	}))
	rows := out["明细"]
	if len(rows) == 0 || len(rows[0]) != 5 {
		t.Fatalf("rows = %v", rows)
	}
	for _, row := range rows {
		sales, _ := strconv.ParseFloat(fmt.Sprint(row["销售额"]), 64)
		if sales <= 100 || (fmt.Sprint(row["总分"]) == "10") != (sales > 500) || (row["分类"] == "A 类") != (sales > 500) {
			t.Errorf("row = %v", row)
		}
	}
}

// TestStructuredDraftColumns: 条件、比较值或新加的指标还没有填写时，仍给出可以输出的字段，且与填写完整后的引用一致。
func TestStructuredDraftColumns(t *testing.T) {
	refs := func(rule engine.StructuredRule) ([]string, int) {
		mapped := compileStructuredRules([]engine.StructuredRule{rule}, []structuredDataset{{ID: "orders", Name: "订单", Columns: structuredTestColumns}})
		var out []string
		for _, col := range mapped.Columns[rule.RuleID] {
			out = append(out, col.Ref)
		}
		return out, len(mapped.Issues)
	}
	build := func(grouped bool, value any) engine.StructuredRule {
		return analysisRule("draft", func(r *engine.StructuredRule) {
			ref := "sales"
			if grouped {
				ref, r.Dimensions, r.Metrics = "metric:s", []string{"region"}, []engine.StructuredMetric{salesTotal}
			}
			r.Parts = []engine.StructuredPart{
				{ID: "a", Template: "threshold", Filters: []engine.StructuredFilter{{Action: "keep", StructuredGroup: when("", term(ref, "gt", value))}}},
				{ID: "b", Template: "score", Scoring: &engine.StructuredScoring{Items: []engine.StructuredScoreItem{{Points: 10, StructuredGroup: when("", term(ref, "gt", value))}}}},
				{ID: "c", Template: "tag", Tags: []engine.StructuredTag{{Label: "标签", Cases: []engine.StructuredCase{{Value: "是", StructuredGroup: when("", term("score:b", "gt", value))}}}}},
			}
		})
	}
	for _, grouped := range []bool{false, true} {
		full, issues := refs(build(grouped, json.Number("1")))
		if issues != 0 || len(full) == 0 {
			t.Fatalf("full = %v, issues = %d", full, issues)
		}
		draft := build(grouped, "")
		if got, issues := refs(draft); issues == 0 || !slices.Equal(got, full) {
			t.Errorf("grouped %v: draft = %v, want %v", grouped, got, full)
		}
		// 刚加入、还没有选择第二项的计算指标只影响它自己。
		draft.Metrics = append(slices.Clone(draft.Metrics), engine.StructuredMetric{ID: "new", StructuredSubject: engine.StructuredSubject{Aggregation: map[bool]string{true: "sum"}[grouped], FieldID: "cost", Operator: "-"}})
		if got, _ := refs(draft); !slices.Equal(got, full) {
			t.Errorf("grouped %v: with unfinished metric = %v, want %v", grouped, got, full)
		}
	}
}
