package platform

import (
	"encoding/json"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// chainHandler 按给定步骤加工一份区域明细，返回其处理器。
func chainHandler(t *testing.T, calls ...string) *ruleConfigMCPHandler {
	t.Helper()
	column := func(name, kind string) engine.Column { return engine.Column{Field: name, Label: name, Type: kind} }
	in := conclusionDatasetInput{ID: "d1", Name: "明细", Dataset: "x", Columns: []engine.Column{column("区域", "string"), column("收入", "decimal"), column("预算", "decimal")},
		Rows: []body{{"区域": "华南", "收入": "80", "预算": "1"}, {"区域": "华南", "收入": "9", "预算": "0.1"}, {"区域": "华东", "收入": "120", "预算": "1"}}}
	h := newRuleConfigMCPHandler(&unitAnalysisJob{ids: map[string]string{"x": "d1"}, inputs: []conclusionDatasetInput{in}})
	for _, call := range calls {
		if r := h.processDataset(json.RawMessage(`{"dataset":"d1","steps":[` + call + `]}`)); r.IsError {
			t.Fatalf("%+v", r.Content)
		}
	}
	return h
}

// TestCompareChains 命名与单位不同但口径一致时判为一致；口径或范围不同时列出差异。
func TestCompareChains(t *testing.T) {
	const main = `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"营业收入"},{"op":"sum","field":"预算","alias":"收入预算"}]}`
	for name, c := range map[string]struct{ other, status, measure string }{
		"改名并换算单位": {`{"op":"derive","ruleRef":"L1","field":"预算元","expr":"{预算} * 10000"},{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"收入合计"},{"op":"sum","field":"预算元","alias":"收入预算元"}]}`, recomputeAgree, ""},
		"口径不同":    {`{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"avg","field":"收入","alias":"营业收入"}]}`, recomputeDiffer, "营业收入"},
		"范围不同":    {`{"op":"filter","ruleRef":"L1","conditions":[{"field":"收入","op":"gt","value":100}]},{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"营业收入"}]}`, recomputeDiffer, "对象范围"},
	} {
		got := compareChains(chainHandler(t, main), chainHandler(t, c.other))
		if got.Status != c.status || c.measure != "" && (len(got.Differences) == 0 || got.Differences[0].Measure != c.measure) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// TestIndependentJobHidesPolisherReading 独立重算只能看到规则文字，看不到断言、指标需求、设计思路与自订算子。
func TestIndependentJobHidesPolisherReading(t *testing.T) {
	job := &unitAnalysisJob{title: "单元", design: "设计机密", optimization: &engine.RuleOptimization{
		LogicCards: []engine.RuleCard{{Title: "规则", Instruction: "按区域汇总", Assertions: []engine.RuleAssertion{{ID: "a1", Description: "断言机密"}}}},
		Metrics:    []engine.MetricDemand{{Name: "指标机密", Basis: "field"}}}}
	h := &chainRecomputeHandler{inner: newRuleConfigMCPHandler(independentJob(job))}
	raw, _ := json.Marshal(h.inner.getUnitContext())
	if text := string(raw); strings.Contains(text, "机密") || !strings.Contains(text, "按区域汇总") {
		t.Fatal(text)
	}
	for _, tool := range h.tools() {
		if strings.Contains(tool.Name, "conclusion") {
			t.Fatal(tool.Name)
		}
	}
	// 有草稿时只读草稿，润色后的理解不能带入。
	job.logic = []engine.AgentRule{{RuleID: "r1", Name: "草稿", Enabled: true, Instruction: "计算平均毛利率"}}
	raw, _ = json.Marshal(newRuleConfigMCPHandler(independentJob(job)).getUnitContext())
	if text := string(raw); strings.Contains(text, "按区域汇总") || !strings.Contains(text, "计算平均毛利率") {
		t.Fatal(text)
	}
	if len(job.optimization.LogicCards[0].Assertions) != 1 {
		t.Fatal("原任务的断言被清空")
	}
}

// TestRecomputeCoverage 规则在任一数据集上落实即可提交；完全没有落实的规则仍退回。
func TestRecomputeCoverage(t *testing.T) {
	h := chainHandler(t, `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"营业收入"}]}`)
	other := conclusionDatasetInput{ID: "d2", Name: "费用", Dataset: "y", Columns: h.job.inputs[0].Columns[:1], Rows: []body{{"区域": "华南"}}}
	h.job.ids["y"], h.job.inputs = "d2", append(h.job.inputs, other)
	h.job.optimization = &engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "收入", Instruction: "按区域汇总收入"}}}
	r := &chainRecomputeHandler{inner: h}
	if got := r.call(t.Context(), "submit_recompute", json.RawMessage(`{}`)); got.IsError {
		t.Fatalf("%+v", got.Content)
	}
	h.job.optimization.LogicCards = append(h.job.optimization.LogicCards, engine.RuleCard{Title: "费用", Instruction: "按区域汇总费用"})
	if got := (&chainRecomputeHandler{inner: h}).call(t.Context(), "submit_recompute", json.RawMessage(`{}`)); !got.IsError {
		t.Fatal("没有落实的规则应退回")
	}
}
