package platform

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"rulehub/internal/engine"
)

// flowFixture 是两份订单加一份预算：L1 适用于全部数据集但预算没有状态字段，L2 只适用于订单，L3 合并三者，M1 由字段统计。
func flowFixture() (engine.RuleOptimization, map[string]optimizationDataset) {
	orders := []optimizationField{{Field: "region", Label: "区域"}, {Field: "status", Label: "状态"}, {Field: "amt", Label: "金额"}}
	fields := map[string]optimizationDataset{
		"dealer": {Name: "经销订单", Fields: orders}, "online": {Name: "电商订单", Fields: orders},
		"budget": {Name: "预算目标", Fields: []optimizationField{{Field: "region", Label: "区域"}, {Field: "budget", Label: "预算"}}},
	}
	card := func(title string, datasets ...string) engine.RuleCard {
		return engine.RuleCard{Title: title, Instruction: title, Category: engine.CardCalculation, RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: datasets}, SourceRuleIDs: []string{title}}
	}
	return engine.RuleOptimization{LogicCards: []engine.RuleCard{card("只统计有效订单"), card("按区域汇总", "dealer", "online"), card("预算达成率", "dealer", "online", "budget")},
		Metrics: []engine.MetricDemand{{Name: "订单数", Basis: engine.MetricByField, DatasetIDs: []string{"dealer"}}, {Name: "缺口径", Basis: engine.MetricMissing}}}, fields
}

const (
	flowRegion = `{"name":"区域汇总","grain":"每行一个区域","datasets":[{"datasetId":"d1"}],"steps":[
		{"category":"format","text":"保留两位小数","rules":["L2"]},
		{"category":"filter","text":"只保留有效订单","rules":["L1"]},{"category":"group","text":"按区域分组","rules":["L2"]},
		{"category":"aggregate","text":"金额求和","rules":["L2"]},{"category":"window","text":"排名","window":{"kind":"rank","within":"全部区域","order":"金额从高到低","result":"名次"},"rules":["L2"]},
		{"category":"filter","text":"名次不超过 3","rules":["L2"]}]}`
	flowBudgetUse = `{"name":"预算达成","grain":"每行一个区域","datasets":[{"datasetId":"d1","role":"经销金额"},{"datasetId":"d2","role":"电商金额"},{"datasetId":"d3","role":"预算"}],
		"steps":[{"category":"merge","text":"按区域合并","rules":["L3"]},{"category":"calculate","text":"达成率","rules":["L3"]}]}`
	flowCount = `{"name":"订单数","grain":"整体一行","datasets":[{"datasetId":"d1"}],"steps":[{"category":"aggregate","text":"计数","rules":["M1"]}]}`
)

var flowOrderIDs = []string{"dealer", "online", "budget"}

// TestFlowSubmit 适用于该数据集的每条规则都要有步骤或说明原因；不适用的数据集、缺少的窗口说明等逐条退回。
func TestFlowSubmit(t *testing.T) {
	opt, fields := flowFixture()
	submit := func(dataset, raw string) (*flowHandler, string) {
		clear := opt
		clear.LogicCards = slices.Clone(opt.LogicCards)
		clear.LogicCards[2].Instruction = "两类订单相加后除以预算"
		h := newFlowWork(clear, nil, flowOrderIDs, fields).handler(dataset)
		r := h.call(t.Context(), "submit_polished_rules", json.RawMessage(raw))
		return h, r.Content[0].Text
	}
	h, text := submit("dealer", `{"flows":[`+flowRegion+`,`+flowBudgetUse+`,`+flowCount+`]}`)
	if !h.finished() || len(h.flows) != 3 {
		t.Fatal(text)
	}
	region := h.flows[0]
	var order []string
	for _, s := range region.Steps {
		order = append(order, s.Category)
	}
	// 展示格式移到最后，汇总之后的筛选归为结果筛选，粒度类型由步骤得出。
	if region.Kind != engine.FlowSummary || !region.Uses("dealer") || strings.Join(order, ",") != "filter,group,aggregate,window,result_filter,format" {
		t.Fatalf("%+v", region)
	}
	if h, text := submit("budget", `{"flows":[`+flowBudgetUse+`],"skips":[{"rule":"L1","reason":"没有状态字段"}]}`); !h.finished() || !slices.Equal(h.skips[0].DatasetIDs, []string{"budget"}) {
		t.Fatal(text)
	}
	for name, c := range map[string][3]string{
		"规则没有步骤": {"dealer", `{"flows":[` + flowRegion + `,` + flowBudgetUse + `]}`, "规则 M1「订单数」还没有步骤"},
		"没有说明跳过": {"budget", `{"flows":[` + flowBudgetUse + `]}`, "规则 L1「只统计有效订单」还没有步骤"},
		"规则不适用":  {"budget", `{"flows":[` + strings.Replace(flowRegion, "d1", "d3", 1) + `]}`, "规则 L2 不适用于「预算目标」"},
		"代写其他数据": {"dealer", `{"flows":[` + strings.Replace(flowRegion, "d1", "d2", 1) + `]}`, "本次只整理「经销订单」"},
		"窗口没有顺序": {"dealer", `{"flows":[` + strings.Replace(flowRegion, `"order":"金额从高到低",`, ``, 1) + `]}`, "须用 order 写明按什么顺序"},
		"合并没有作用": {"dealer", `{"flows":[` + strings.Replace(flowBudgetUse, `,"role":"预算"`, ``, 1) + `]}`, "写明 role"},
		"分组没有汇总": {"dealer", `{"flows":[{"name":"x","grain":"每行一个区域","datasets":[{"datasetId":"d1"}],"steps":[{"category":"group","text":"按区域","rules":["L2"]}]}]}`, "分组之后没有汇总"},
		"唯一数据跳过": {"dealer", `{"flows":[` + flowRegion + `],"skips":[{"rule":"M1","reason":"x"}]}`, "规则 M1 不能在全部适用的数据集上跳过"},
	} {
		if h, text := submit(c[0], c[1]); h.finished() || !strings.Contains(text, c[2]) {
			t.Errorf("%s: %s", name, text)
		}
	}
	// 规则没有要求合到一起计算的合并只提醒一次。
	doubtful := newFlowWork(opt, nil, flowOrderIDs, fields).handler("dealer")
	merged := json.RawMessage(`{"flows":[` + flowRegion + `,` + flowBudgetUse + `,` + flowCount + `]}`)
	if r := doubtful.submit(merged); !r.IsError || !strings.Contains(r.Content[0].Text, "只是各自汇总") {
		t.Fatal(r.Content[0].Text)
	}
	if r := doubtful.submit(merged); r.IsError {
		t.Fatal(r.Content[0].Text)
	}
	// 最后一次提交保留没有问题的用途。
	if h, text := submit("dealer", `{"platformFinalSubmission":true,"flows":[`+flowRegion+`,`+strings.Replace(flowBudgetUse, "d3", "d9", 1)+`]}`); !h.finished() || len(h.flows) != 1 {
		t.Fatal(text)
	}
}

// TestFlowRequest 每个数据集只收到适用的规则；先整理的合并用途与规则相同的数据集随请求带上，保存的结果不被改动。
func TestFlowRequest(t *testing.T) {
	opt, fields := flowFixture()
	opt.LogicCards[2].Instruction = "两类订单相加后除以预算"
	opt.Metrics = nil
	saved := opt
	saved.Flows = []engine.DatasetFlow{{Name: "旧用途", Datasets: []engine.FlowDataset{{DatasetID: "online"}, {DatasetID: "removed"}}}}
	w := newFlowWork(opt, &saved, append(slices.Clone(flowOrderIDs), "unknown"), fields)
	first := w.handler("dealer")
	if r := first.submit(json.RawMessage(`{"flows":[` + flowRegion + `,` + flowBudgetUse + `]}`)); r.IsError {
		t.Fatal(r.Content[0].Text)
	}
	w.flows = first.flows
	raw, _ := json.Marshal(w.handler("online").request)
	for _, want := range []string{`"task":"arrange_steps"`, `"focus":{"id":"d2"`, `"旧用途"`, "amt（金额）", `"similar":[{"name":"区域汇总"`, `"arranged":[{"name":"预算达成"`} {
		if !strings.Contains(string(raw), want) {
			t.Error(want, string(raw))
		}
	}
	if strings.Contains(string(raw), "removed") || saved.Flows[0].Datasets[0].DatasetID != "online" || first.flows[0].Datasets[0].DatasetID != "dealer" {
		t.Fatal(string(raw), saved.Flows)
	}
	budget := w.handler("budget")
	if raw, _ := json.Marshal(budget.request); strings.Contains(string(raw), "按区域汇总") {
		t.Fatal(string(raw))
	}
	// 合并用途已覆盖 L3，只剩 L1 需要交代；全部交代过的数据集不再发起会话。
	if r := budget.submit(json.RawMessage(`{"flows":[],"skips":[{"rule":"L1","reason":"没有状态字段"}]}`)); r.IsError {
		t.Fatal(r.Content[0].Text)
	}
	w.rules = w.rules[2:]
	if w.handler("budget") != nil {
		t.Fatal("nothing is left to arrange")
	}
}

// TestSameFlows 步骤相同、各自加工的用途合为一种，原有内容不变。
func TestSameFlows(t *testing.T) {
	flow := func(name, dataset string) engine.DatasetFlow {
		return engine.DatasetFlow{Name: name, Grain: "每行一个区域", Datasets: []engine.FlowDataset{{DatasetID: dataset}}, Steps: []engine.FlowStep{{Category: engine.FlowSort, Text: "x"}}}
	}
	all := []engine.DatasetFlow{flow("甲", "a"), flow("乙", "b")}
	if got := sameFlows(all); len(got) != 1 || len(got[0].Datasets) != 2 || len(all[0].Datasets) != 1 {
		t.Fatal(got, all)
	}
}

// TestArrangeOneByOne 数据集逐个整理：前一个完成才开始下一个，每完成一个就报告一次；某个失败时继续下一个。
func TestArrangeOneByOne(t *testing.T) {
	s := new(Server)
	platform := httptest.NewServer(http.HandlerFunc(s.ServeHTTP))
	defer platform.Close()
	if err := s.ConfigureInternalURL(platform.URL); err != nil {
		t.Fatal(err)
	}
	var running, overlap atomic.Int32
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if running.Add(1) > 1 {
			overlap.Add(1)
		}
		defer running.Add(-1)
		var req unifiedAgentRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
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
		focus, _ := call("get_polish_context", body{})["focus"].(map[string]any)
		if focus["id"] == "d2" {
			http.Error(w, `{}`, http.StatusInternalServerError)
			return
		}
		args := json.RawMessage(`{"flows":[` + flowRegion + `,` + flowBudgetUse + `,` + flowCount + `]}`)
		if focus["id"] == "d3" {
			args = json.RawMessage(`{"flows":[],"skips":[{"rule":"L1","reason":"没有状态字段"}]}`)
		}
		_ = json.NewEncoder(w).Encode(call("submit_polished_rules", args)["conclusion"])
	}))
	defer agent.Close()
	if err := s.ConfigureAgent(agent.URL, "test"); err != nil {
		t.Fatal(err)
	}
	opt, fields := flowFixture()
	opt.LogicCards[2].Instruction = "两类订单相加后除以预算"
	v := &skillReviewer{s: s, title: "预算", meta: mcpSessionMeta{TenantID: "t1", Actor: "u1", Mode: "preview"}}
	var seen []string
	wait := v.arrangeRuleFlows(t.Context(), newFlowWork(opt, nil, flowOrderIDs, fields), &opt, func(data body) error {
		p := data["progress"].(arrangeProgress)
		seen = append(seen, fmt.Sprintf("%s:%d/%d", p.Current, len(p.Done), len(data["flows"].([]engine.DatasetFlow))))
		return nil
	})
	wait()
	if want := []string{"dealer:0/0", "online:1/3", "budget:2/3", ":3/3"}; !slices.Equal(seen, want) || overlap.Load() != 0 {
		t.Fatal(seen, overlap.Load())
	}
	if len(opt.Flows) != 3 || len(opt.FlowSkips) != 1 {
		t.Fatal(opt.Flows, opt.FlowSkips)
	}
}

// TestOffFlow 加工步骤齐全且先后一致才算按整理的步骤执行；合并用途只核对合并及其后的步骤。
func TestOffFlow(t *testing.T) {
	step := func(category string) engine.FlowStep {
		return engine.FlowStep{Category: category, Text: category, Rules: []string{"L1"}}
	}
	flow := engine.DatasetFlow{Name: "区域前三", Datasets: []engine.FlowDataset{{DatasetID: "dealer"}, {DatasetID: "online"}},
		Steps: []engine.FlowStep{step(engine.FlowFilter), step(engine.FlowGroup), step(engine.FlowAggregate), step(engine.FlowWindowStep), step(engine.FlowResultFilter), step(engine.FlowFormat)}}
	merged := engine.DatasetFlow{Name: "达成", Datasets: []engine.FlowDataset{{DatasetID: "dealer", Role: "a"}, {DatasetID: "budget", Role: "b"}},
		Steps: []engine.FlowStep{step(engine.FlowFilter), step(engine.FlowMerge), step(engine.FlowAggregate), step(engine.FlowSort)}}
	h := &ruleConfigMCPHandler{job: combinedJob()}
	h.job.optimization.Flows = []engine.DatasetFlow{flow, merged}
	result := func(id, input string, ops ...string) *processedDataset {
		p := &processedDataset{ID: id, Input: input}
		for _, op := range ops {
			op, with, _ := strings.Cut(op, "@")
			s := processedStepLog{Op: op}
			if with != "" {
				s.Detail = body{"with": with}
			}
			p.Steps = append(p.Steps, s)
		}
		return p
	}
	never := func(string, string) bool { return false }
	good := []*processedDataset{result("p1", "d1", "filter", "aggregate"), result("p2", "p1", "window", "filter"), result("p3", "d2", "filter", "aggregate", "window", "filter"),
		result("p4", "d3", "join@p1", "derive", "sort")}
	if names, _ := h.offFlow(good, never); len(names) != 0 {
		t.Fatal(names)
	}
	// d2 先排名后汇总，且达成结果没有排序。
	bad := []*processedDataset{good[0], good[1], result("p3", "d2", "window", "filter", "aggregate"), result("p4", "d3", "join@p1")}
	names, details := h.offFlow(bad, never)
	if !slices.Equal(names, []string{"区域前三", "达成"}) || !strings.Contains(details[0], "，d2 上没有") {
		t.Fatal(names, details)
	}
	if names, _ := h.offFlow(bad, func(string, string) bool { return true }); len(names) != 0 {
		t.Fatal("waived rules need no steps", names)
	}
}

// TestFlowReachesDesign 设计上下文带上整理的步骤；不一致只提醒一次，仍不一致时标注而不阻止发版。独立重算看不到这些步骤。
func TestFlowReachesDesign(t *testing.T) {
	job := combinedJob()
	job.optimization.Flows = []engine.DatasetFlow{{Name: "达成率", Grain: "每行一个区域", Kind: engine.FlowSummary,
		Datasets: []engine.FlowDataset{{DatasetID: "dealer", Role: "经销金额"}, {DatasetID: "budget", Role: "预算"}},
		Steps:    []engine.FlowStep{{Category: engine.FlowMerge, Text: "按区域合并", Rules: []string{"L1"}}, {Category: engine.FlowLimit, Text: "取前 1 名", Rules: []string{"L2"}}}}}
	h := newProcessingPlanHandler(newRuleConfigMCPHandler(job))
	raw, _ := json.Marshal(h.context())
	if !strings.Contains(string(raw), "取前几名：取前 1 名 [L2]") || !strings.Contains(string(raw), `"d3":"预算"`) {
		t.Fatal(string(raw))
	}
	h.independent = true
	if raw, _ := json.Marshal(h.context()); strings.Contains(string(raw), "datasetFlows") {
		t.Fatal("the recomputation must read the rules on its own")
	}
	h.independent = false
	recipes := json.RawMessage(combinedRecipes("销售金额", bothChannels, "d1", "d2"))
	first := h.run(t.Context(), recipes).Content[0].Text
	if h.passed || !strings.Contains(first, "用途「达成率」要求依次") {
		t.Fatal(first)
	}
	if second := h.run(t.Context(), json.RawMessage(`{}`)).Content[0].Text; !h.passed {
		t.Fatal(second)
	}
	if report := h.last.runVerification(); !slices.Equal(report.OffFlow, []string{"达成率"}) {
		t.Fatal(report.OffFlow)
	}
	if left := releaseBlockers([]string{"「达成率」" + offFlowNotice}); len(left) != 0 {
		t.Fatal(left)
	}
}
