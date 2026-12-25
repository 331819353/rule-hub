package platform

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"rulehub/internal/engine"
)

const planDesign = "先说明整体收入表现，再分析费用。\n把各区域收入画成看得出高低的横条。费用类型用饼图。需要列出区域收入明细。"

// planUnits 返回两个单元的加工结果：区域收入与费用构成。
func planUnits() []topicUnitConclusion {
	region := resultInput("区域收入", []string{"区域:string", "营业收入:decimal", "同比:decimal"}, []any{"东", 60, 20}, []any{"南", 40, -9})
	fee := resultInput("费用", []string{"费用类型:string", "费用金额:decimal", "占比:decimal"}, []any{"人工", 60, 60}, []any{"物流", 40, 40})
	return []topicUnitConclusion{
		{SectionCode: "sales", Unit: "收入", material: &unitAnalysisJob{inputs: []conclusionDatasetInput{region}}},
		{SectionCode: "cost", Unit: "费用", design: "不要使用折线图。", material: &unitAnalysisJob{inputs: []conclusionDatasetInput{fee}}},
	}
}

// goodPlan 是符合 planDesign 的提交。
func goodPlan() body {
	return body{
		"sections": []body{{"heading": "收入表现", "focus": "整体收入与区域差异", "units": []string{"u1"}, "basis": "说明整体收入表现"},
			{"heading": "费用分析", "focus": "费用由哪些部分组成", "units": []string{"u2"}, "basis": "分析费用"}},
		"charts": []body{{"chart": "c1", "type": "bar", "metrics": []string{"营业收入"}, "basis": "把各区域收入画成看得出高低的横条"},
			{"chart": "c2", "type": "pie", "basis": "费用类型用饼图"}, {"chart": "c2", "type": "line", "avoid": true, "basis": "不要使用折线图"}},
		"data":  []body{{"result": "r1", "basis": "需要列出区域收入明细"}},
		"unmet": []body{},
	}
}

// planCatalog 整理测试材料。
func planCatalog(t *testing.T) outputCatalog {
	t.Helper()
	catalog, ok := newOutputCatalog(planDesign, planUnits(), nil)
	if !ok || len(catalog.charts) != 2 || len(catalog.results) != 2 {
		t.Fatalf("%v %+v", ok, catalog)
	}
	return catalog
}

// TestOutputPlanSubmit 逐项核对计划：编号、指标、原文摘录、板块约束与文字中写明的图形要求缺一不可；
// 有问题的计划即使是最后一次提交也不采用；材料不含任何业务取值。
func TestOutputPlanSubmit(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(body)
	}{
		{"good", "", func(body) {}},
		{"missing chart", "没有安排图形要求「费用类型用饼图」", func(p body) { p["charts"] = p["charts"].([]body)[:1] }},
		{"wrong type", "没有安排图形要求「费用类型用饼图」", func(p body) { p["charts"].([]body)[1]["type"] = "bar" }},
		{"denial needs no entry", "", func(p body) { p["charts"] = p["charts"].([]body)[:2] }},
		{"denied type", "c2 不能使用 line", func(p body) {
			p["charts"] = append(p["charts"].([]body)[:1], body{"chart": "c2", "type": "line", "basis": "不要使用折线图"})
		}},
		{"denial as basis", "不能作为指定 bar 的依据", func(p body) {
			p["charts"].([]body)[2] = body{"chart": "c1", "type": "bar", "basis": "不要使用折线图"}
		}},
		{"denial as gap", "请从 unmet 中删去", func(p body) {
			p["unmet"] = []body{{"output": "chart", "basis": "不要使用折线图", "reason": "没有折线图"}}
		}},
		{"unmet explains", "", func(p body) {
			p["charts"] = append(p["charts"].([]body)[:1], p["charts"].([]body)[2])
			p["unmet"] = []body{{"output": "chart", "basis": "费用类型用饼图", "reason": "没有费用类型"}}
		}},
		{"unknown chart", "「c9」不存在", func(p body) { p["charts"].([]body)[0]["chart"] = "c9" }},
		{"unknown metric", "指标「利润」不在", func(p body) { p["charts"].([]body)[0]["metrics"] = []string{"利润"} }},
		{"unknown type", "不在 chartTypes 中", func(p body) { p["charts"].([]body)[0]["type"] = "radar" }},
		{"duplicate", "重复指定了 c1", func(p body) {
			p["charts"] = append(p["charts"].([]body), body{"chart": "c1", "type": "column", "basis": "把各区域收入"})
		}},
		{"invented basis", "charts 第 1 项的 basis", func(p body) { p["charts"].([]body)[0]["basis"] = "用雷达图" }},
		{"unknown result", "「r9」不存在", func(p body) { p["data"].([]body)[0]["result"] = "r9" }},
		{"uncovered basis", "须单独成为一个板块", func(p body) { p["sections"].([]body)[0]["basis"] = "" }},
		{"unknown unit", "单元「u9」不存在", func(p body) { p["sections"].([]body)[0]["units"] = []string{"u9"} }},
		{"no sections", "sections 须有", func(p body) { p["sections"] = []body{} }},
		{"no focus", "focus 须为", func(p body) { p["sections"].([]body)[0]["focus"] = " " }},
	} {
		h := newOutputPlanHandler(planCatalog(t))
		p := goodPlan()
		tc.change(p)
		p["platformFinalSubmission"] = true
		raw, _ := json.Marshal(p)
		result := h.call(t.Context(), "submit_output_plan", raw)
		if (tc.want == "") != (h.accepted() != nil) || !strings.Contains(result.Content[0].Text, tc.want) {
			t.Errorf("%s: %s", tc.name, result.Content[0].Text)
		}
	}
	raw, _ := json.Marshal(planCatalog(t).request())
	for _, value := range []string{"人工", "物流", "60"} {
		if strings.Contains(string(raw), value) {
			t.Errorf("request exposes %q: %s", value, raw)
		}
	}
	empty := planUnits()
	empty[0].material.inputs[0].Rows = nil
	// 本次没有数据的结果仍可规划，但图形安排不完整，执行时须退回按设计思路文字判断。
	catalog, ok := newOutputCatalog(planDesign, empty, nil)
	if !ok || !catalog.partial {
		t.Errorf("empty result: ok=%t partial=%t", ok, catalog.partial)
	}
	partial := outputPlan{Partial: true, Charts: []plannedChart{{Type: "pie"}}}
	if _, chosen := partial.chooseCards(nil); chosen {
		t.Error("a partial plan must not choose cards")
	}
	empty[0].material = nil
	if _, ok := newOutputCatalog(planDesign, empty, nil); ok {
		t.Error("a unit without processed results cannot be planned")
	}
}

// TestOutputPlanDenials 写明不要的类型由平台写入每张适用的卡片；主题点名指定的卡片除外，主题的要求优先于单元。
func TestOutputPlanDenials(t *testing.T) {
	pie := func(basis string) outputPlanDraft {
		var draft outputPlanDraft
		raw, _ := json.Marshal(body{"charts": []body{{"chart": "c2", "type": "pie", "basis": basis}},
			"sections": []body{{"heading": "", "focus": "要点", "units": []string{"u1", "u2"}}}})
		_ = json.Unmarshal(raw, &draft)
		return draft
	}
	for _, tc := range []struct {
		name, topic, unit, want string
		draft                   outputPlanDraft
	}{
		{"topic denies", "说明经营质量。不要用饼图。", "", "c2 不能使用 pie", pie("说明经营质量")},
		{"topic excepts one", "不要用饼图。费用类型用饼图。", "", "", pie("费用类型用饼图")},
		{"topic overrides unit", "费用看各部分占整体多少。", "不要用饼图。", "", pie("费用看各部分占整体多少")},
		{"unit denies", "说明经营质量。", "费用要看构成。不要用饼图。", "c2 不能使用 pie", pie("费用要看构成")},
	} {
		units := planUnits()
		units[1].design = tc.unit
		catalog, _ := newOutputCatalog(tc.topic, units, nil)
		_, problems := catalog.resolve(tc.draft)
		text := strings.Join(problems, "\n")
		if strings.Contains(text, "c2 不能使用 pie") != (tc.want != "") {
			t.Errorf("%s: %s", tc.name, text)
		}
	}
	units := planUnits()
	units[1].design = ""
	draft := pie("")
	draft.Charts = nil
	catalog, _ := newOutputCatalog("说明经营质量。不要用饼图。", units, nil)
	plan, _ := catalog.resolve(draft)
	charts, _ := resultCharts(units, nil, "", &plan)
	if len(plan.Charts) != 2 || charts[1].CardType == cardPie {
		t.Errorf("%+v %s", plan.Charts, charts[1].CardType)
	}
}

// TestOutputPlanCoversDeclaredTitles 作者限定标题时，计划须恰好包含这些板块；只给方向时每个单元都要用到。
func TestOutputPlanCoversDeclaredTitles(t *testing.T) {
	section := func(heading string, units ...string) plannedSection {
		return plannedSection{Heading: heading, Focus: "要点", Units: units}
	}
	for _, tc := range []struct {
		design, want string
		sections     []plannedSection
	}{
		{"## 展示标题\n1. 收入\n2. 费用", "缺少板块「费用」", []plannedSection{section("收入", "u1")}},
		{"## 展示标题\n1. 收入\n2. 费用", "", []plannedSection{section("收入", "u1"), section("费用", "u2")}},
		{"## 展示标题\n1. 收入\n2. 费用", "没有板块使用单元「费用」", []plannedSection{section("收入", "u1"), section("费用")}},
		{"只写收入。", "", []plannedSection{{Heading: "收入", Focus: "要点", Units: []string{"u1"}, Basis: "只写收入"}}},
		{"不要写费用。", "", []plannedSection{{Heading: "收入", Focus: "要点", Units: []string{"u1"}, Basis: "不要写"}}},
		{"先看收入，再分析费用。", "没有板块使用单元「费用」", []plannedSection{{Heading: "收入", Focus: "要点", Units: []string{"u1"}, Basis: "先看收入，再分析费用"}}},
		{"先看收入，再分析费用。", "「先看收入」须单独成为一个板块", []plannedSection{{Heading: "收入与费用", Focus: "要点", Units: []string{"u1", "u2"}, Basis: "先看收入，再分析费用"}}},
		{"先看收入，再分析费用。", "「再分析费用」须单独成为一个板块", []plannedSection{{Heading: "收入", Focus: "要点", Units: []string{"u1", "u2"}, Basis: "先看收入"}}},
		{"先看收入，再分析费用。", "", []plannedSection{{Heading: "收入", Focus: "要点", Units: []string{"u1"}, Basis: "看收入"}, {Heading: "费用", Focus: "要点", Units: []string{"u2"}, Basis: "分析费用"}}},
		{"先按收入排序，再列出前三名。", "", []plannedSection{{Heading: "排名", Focus: "要点", Units: []string{"u1", "u2"}, Basis: "先按收入排序，再列出前三名"}}},
		{"关注经营质量。不要用饼图。", "没有板块使用单元「费用」", []plannedSection{{Heading: "质量", Focus: "要点", Units: []string{"u1"}, Basis: "关注经营质量"}}},
		{"关注经营质量", "没有板块使用单元「费用」", []plannedSection{section("经营质量", "u1")}},
		{"关注经营质量", "", []plannedSection{section("经营质量", "u1", "u2")}},
	} {
		units := planUnits()
		units[1].design = ""
		catalog, _ := newOutputCatalog(tc.design, units, nil)
		_, problems := catalog.resolve(outputPlanDraft{Sections: tc.sections})
		if text := strings.Join(problems, "\n"); (tc.want == "") != (text == "") || !strings.Contains(text, tc.want) {
			t.Errorf("%q: %s", tc.design, text)
		}
	}
}

// TestOutputPlanExecution 三类输出都按计划执行：文字中认不出的图形说法也能落实，点名的数据排在前面，
// 板块交给主题综合；卡片对不上时退回按文字判断。
func TestOutputPlanExecution(t *testing.T) {
	h := newOutputPlanHandler(planCatalog(t))
	raw, _ := json.Marshal(goodPlan())
	h.call(t.Context(), "submit_output_plan", raw)
	plan := h.accepted()
	if plan == nil {
		t.Fatal("plan rejected")
	}
	stored, _ := json.Marshal(plan)
	plan = decodeOutputPlan(stored)
	types := func(charts []resultChartSpec) string {
		var out []string
		for _, c := range charts {
			out = append(out, c.CardType)
		}
		return strings.Join(out, " ")
	}
	before, _ := resultCharts(planUnits(), nil, planDesign, nil)
	after, notes := resultCharts(planUnits(), nil, planDesign, plan)
	if types(before) != "combo pie" || types(after) != "bar pie" || len(notes) != 0 && !strings.Contains(strings.Join(notes, ""), "单位") {
		t.Fatalf("before %s after %s notes %v", types(before), types(after), notes)
	}
	for _, s := range after[0].Series {
		if s.Selected != (s.Name == "营业收入") {
			t.Errorf("%s selected=%v", s.Name, s.Selected)
		}
	}
	stale := *plan
	stale.Charts = []plannedChart{{Section: "gone", Dataset: "x", Type: cardLine}}
	if charts, _ := resultCharts(planUnits(), nil, "费用类型用条形图", &stale); types(charts) != "combo bar" {
		t.Errorf("stale plan: %s", types(charts))
	}

	plan.Data = []plannedData{{Section: "cost", Dataset: "费用"}}
	data := typedResult(resultData, "经营", planUnits(), nil, "", plan)["datasets"].([]resultDataset)
	if data[0].ResultID != "cost.1" || data[1].ResultID != "sales.1" {
		t.Errorf("order %s %s", data[0].ResultID, data[1].ResultID)
	}

	handler := newAnalysisTopicMCPHandler(nil, "经营", planDesign, planUnits(), nil)
	if text := handler.getTopicContext().Content[0].Text; strings.Contains(text, "outputPlan") {
		t.Error("no plan expected")
	}
	handler.plan = plan
	if text := handler.getTopicContext().Content[0].Text; !strings.Contains(text, `"heading":"费用分析"`) || !strings.Contains(text, `"units":["u2"]`) || !strings.Contains(text, "结论中不要画图") {
		t.Error(text)
	}
}

// planTopic 返回引用两个已发布单元的主题与租户。
func planTopic() (*tenantState, topicConfig) {
	tenant := &tenantState{ID: "t", Resources: map[string]map[string]*object{"scenes": {}}}
	topic := topicConfig{Name: "经营", Compiled: &engine.CompiledTopicPlan{Format: topicPlanDeep, Bindings: map[string]string{"sales": "a", "cost": "b"}}}
	for _, code := range []string{"sales", "cost"} {
		one := 1
		tenant.Resources["scenes"][code] = &object{Code: code, CurrentVersion: &one, Versions: map[int]*version{1: {Version: 1, Config: json.RawMessage(`{"name":"` + code + `"}`)}}}
		topic.Sections = append(topic.Sections, section{Code: code, Title: code, Scene: code, Version: 1})
	}
	return tenant, topic
}

// TestOutputPlanKey 设计思路、单元标题与链路变化都会重新规划；输出类型等无关设置不影响；没有任何设计思路时不规划。
func TestOutputPlanKey(t *testing.T) {
	tenant, topic := planTopic()
	key := outputPlanKey(tenant, topic, "思路")
	if key == "" || outputPlanKey(tenant, topic, "") != "" || outputPlanKey(tenant, topicConfig{}, "思路") != "" {
		t.Fatal("unexpected key")
	}
	topic.Outputs = &topicOutputs{Conclusions: true, Types: []string{resultConclusion}}
	if outputPlanKey(tenant, topic, "思路") != key {
		t.Error("output types must not change the key")
	}
	topic.Compiled.Bindings["cost"] = "c"
	if outputPlanKey(tenant, topic, "思路") == key || outputPlanKey(tenant, topic, "思路二") == outputPlanKey(tenant, topic, "思路") {
		t.Error("chain and design must change the key")
	}
}

// TestPreviewOutputPlan 主智能体读一次材料，被退回后修正并采用；并发的预览只规划一次；失败后短时间内不再等待；
// 发行版冻结的计划直接使用，不调用智能体。
func TestPreviewOutputPlan(t *testing.T) {
	s := new(Server)
	platform := httptest.NewServer(http.HandlerFunc(s.ServeHTTP))
	defer platform.Close()
	if err := s.ConfigureInternalURL(platform.URL); err != nil {
		t.Fatal(err)
	}
	var runs atomic.Int32
	var broken atomic.Bool
	// together 在两次预览都登记之后关闭，保证它们确实同时进行。
	together := make(chan struct{})
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		runs.Add(1)
		<-together
		var req unifiedAgentRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if broken.Load() || req.Skill != mcpOutputPlanDomain {
			http.Error(w, `{"error":"model_provider_rejected"}`, http.StatusBadGateway)
			return
		}
		call := func(name string, args any) map[string]any {
			payload, _ := json.Marshal(body{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": body{"name": name, "arguments": args}})
			httpReq, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, req.MCPURL, bytes.NewReader(payload))
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq.Header.Set("Authorization", "Bearer "+req.ExecutionToken)
			resp, err := http.DefaultClient.Do(httpReq)
			if err != nil {
				t.Error(err)
				return nil
			}
			defer resp.Body.Close()
			var out struct {
				Result struct {
					StructuredContent map[string]any `json:"structuredContent"`
				} `json:"result"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&out)
			return out.Result.StructuredContent
		}
		if request := call("get_output_request", body{}); request["topicDesign"] != planDesign {
			t.Errorf("%v", request)
		}
		incomplete := goodPlan()
		incomplete["charts"] = []body{}
		if rejected := call("submit_output_plan", incomplete); rejected["accepted"] != false {
			t.Errorf("%v", rejected)
		}
		_ = json.NewEncoder(w).Encode(call("submit_output_plan", goodPlan())["conclusion"])
	}))
	defer agent.Close()
	if err := s.ConfigureAgent(agent.URL, "test"); err != nil {
		t.Fatal(err)
	}
	tenant, topic := planTopic()
	rq := &request{tenant: tenant}
	names := func() chartNames { return nil }
	prepare := func(design string) func() *outputPlan {
		return s.previewOutputPlan(t.Context(), rq, topic, design, planUnits(), mcpSessionMeta{TenantID: "t", Mode: "preview"}, names)
	}

	var wg sync.WaitGroup
	waits := []func() *outputPlan{prepare(planDesign), prepare(planDesign)}
	close(together)
	for _, wait := range waits {
		wg.Go(func() {
			if plan := wait(); plan == nil || len(plan.Charts) != 3 || !slices.Equal(plan.Sections[1].Units, []string{"cost"}) {
				t.Errorf("%+v", plan)
			}
		})
	}
	wg.Wait()
	if runs.Load() != 1 {
		t.Errorf("planned %d times", runs.Load())
	}

	broken.Store(true)
	if prepare("另一份思路")() != nil {
		t.Error("a failed run has no plan")
	}
	failed := runs.Load()
	if prepare("另一份思路")() != nil || runs.Load() != failed {
		t.Error("a recent failure must not be retried")
	}

	frozen, _ := json.Marshal(outputPlan{Format: outputPlanFormat, Data: []plannedData{{Section: "sales", Dataset: "区域收入"}}})
	topic.Compiled.Output = frozen
	if plan := prepare("第三份思路")(); plan == nil || len(plan.Data) != 1 || runs.Load() != failed {
		t.Error("the frozen plan must be used")
	}
	topic.Compiled.Output = json.RawMessage(`{"format":"output-plan/v0"}`)
	if topic.frozenOutputPlan() != nil {
		t.Error("unknown formats are ignored")
	}
}
