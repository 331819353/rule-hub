package platform

import (
	"encoding/json"
	"strings"
	"testing"

	"rulehub/internal/design"
	"rulehub/internal/engine"
)

// TestReadFlowCalls 覆盖字面量中的引号与括号、参数引用、具名实参和带后续参数的子链。
func TestReadFlowCalls(t *testing.T) {
	text := `datasource("订单").filter("金额(元)","gte",param("min",10)).join(datasource("门店").filter("状态","a\".b)"),"门店","编号","left").use("grade",2,{"line":param("x")}).limit(5,true)`
	calls, rest, err := readFlowCalls(text)
	if err != nil || rest != "" || len(calls) != 5 {
		t.Fatal(calls, rest, err)
	}
	if got := calls[1].summary(); got != "金额(元) 大于等于 参数「min」" {
		t.Fatal(got)
	}
	if inner := calls[2].args[0].chain; len(inner) != 2 || inner[1].summary() != `状态 等于 a".b)` || calls[2].summary() != "门店、编号、left" {
		t.Fatal(calls[2])
	}
	if calls[3].title(map[string]string{"grade": "评级"}) != "评级 v2" || calls[4].summary() != "前 5 项，保留末位并列" {
		t.Fatal(calls[3], calls[4])
	}
	if _, _, err := readFlowCalls(`datasource("订单"`); err == nil {
		t.Fatal("unterminated text must fail")
	}
}

// TestChainFlow 核对两种链路还原后的结构：加工调用统一引用编号并附规则；旧版指标的右侧数据单独成组后汇入。
func TestChainFlow(t *testing.T) {
	flow := chainFlow{Names: map[string]string{}}
	dict := chainDictionary{Datasets: map[string]string{"ds_a": "订单", "ds_b": "人数"}, Fields: map[string][]chainField{"ds_a": {{"fld_1", "城市", "string"}, {"fld_2", "金额", "number"}}, "ds_b": {{"fld_3", "人次", "number"}}}}
	flow.addCalls(&previewChain{Inputs: map[string]string{"d1": "ds_a", "d2": "ds_b"}, Calls: []previewCall{
		{ID: "p1", Args: json.RawMessage(`{"dataset":"ds_b","name":"有效人数","steps":[{"op":"Filter","ruleRef":"L1"}]}`)},
		{ID: "p2", Args: json.RawMessage(`{"dataset":"d1","steps":[{"op":"join","with":"有效人数","ruleRef":"L2、S1"},{"op":"sort","orderBy":[{"field":"fld_2"}]}]}`)},
	}}, dict)
	flow.addRules(engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "有效"}, {Title: "关联", Category: engine.CardCalculation, Instruction: "关联人数", SourceRuleIDs: []string{"r2"}}, {Title: "未使用"}}, StyleCards: []engine.RuleCard{{Title: "展示"}},
		Metrics: []engine.MetricDemand{{Name: "人均", Basis: engine.MetricByRule, RuleIDs: []string{"r2"}}}})
	second := flow.Datasets[1]
	if flow.Datasets[0].Input != "d2" || flow.Datasets[0].Steps[0].Op != "filter" || second.Steps[0].Detail["with"] != "p1" || len(second.Columns) != 1 || second.Columns[0].Label != "金额" {
		t.Fatalf("%+v", flow)
	}
	if len(flow.Rules) != 3 || flow.Rules[1].Title != "关联" || flow.Rules[2].Ref != "S1" ||
		flow.Rules[1].Kind != engine.CardCalculation || flow.Rules[1].Instruction != "关联人数" || strings.Join(flow.Rules[1].Metrics, "") != "人均" || len(flow.Rules[0].Metrics) != 0 {
		t.Fatalf("%+v", flow.Rules)
	}

	legacy := chainFlow{Names: map[string]string{}}
	legacy.addMeasure("m1", engine.Measure{Label: "人均", Unit: "元", Precision: 2, Formula: "ratio",
		Left: engine.MeasureInput{Dataset: "ds_a", Field: "fld_2", Op: "sum", By: []string{"fld_1"}}, Right: &engine.MeasureInput{Dataset: "ds_b", Field: "fld_3", Op: "sum"},
		Steps: []engine.OperatorStep{{Op: "sort", Order: "desc"}}}, dict)
	if len(legacy.Datasets) != 2 {
		t.Fatalf("%+v", legacy)
	}
	right, main := legacy.Datasets[0], legacy.Datasets[1]
	var titles []string
	for _, step := range main.Steps {
		titles = append(titles, strings.TrimSpace(step.Title+" "+step.Summary))
	}
	if right.Source != "人数" || main.Source != "订单" || main.Steps[2].Detail["with"] != right.ID || main.Output != "单位 元，保留 2 位小数" ||
		strings.Join(titles, "|") != "按字段分组 城市|求和 金额|比值|排序 从大到小" {
		t.Fatalf("%+v", legacy)
	}
}

// TestDesignView: 页面看到的用途与图形名称来自设计，YAML 含完整步骤；早于加工设计的链路没有这部分。
func TestDesignView(t *testing.T) {
	if designView(nil) != nil {
		t.Fatal("no design, no view")
	}
	view := designView(&design.Design{Unit: "经营", Recipes: []design.Recipe{{Name: "月度", Steps: json.RawMessage(`[{"op":"sort"}]`)}},
		Outputs: []design.Output{{From: "月度", Grain: []string{"月份"}, Fields: []string{"月份", "收入"}, UsedBy: []design.Use{
			{Type: design.UseChart, Intent: "收入走势", Card: "line"}, {Type: design.UseChart, Intent: "各月对比"}, {Type: design.UseConclusion, Focus: "收入是否增长"}}}}})
	if view == nil || !strings.Contains(view.YAML, "op: sort") {
		t.Fatalf("view = %+v", view)
	}
	out := view.Outputs[0]
	if len(out.Charts) != 2 || out.Charts[0].Card != "折线图" || out.Charts[1].Card != "" || len(out.Focuses) != 1 {
		t.Fatalf("output = %+v", out)
	}
}
