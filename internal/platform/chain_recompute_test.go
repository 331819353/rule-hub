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
	h := newChainRecomputeHandler(independentJob(job))
	raw, _ := json.Marshal(h.call(t.Context(), "get_unit_context", nil))
	if text := string(raw); strings.Contains(text, "机密") || !strings.Contains(text, "按区域汇总") {
		t.Fatal(text)
	}
	for _, tool := range h.tools() {
		if strings.Contains(tool.Name, "conclusion") || strings.Contains(tool.Name, "declare") {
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

// TestRecomputeCoverage 规则在任一数据集上落实即可提交；完全没有落实的规则仍退回。独立重算不要求输出与用途。
func TestRecomputeCoverage(t *testing.T) {
	job := chainHandler(t).job
	other := conclusionDatasetInput{ID: "d2", Name: "费用", Dataset: "y", Columns: job.inputs[0].Columns[:1], Rows: []body{{"区域": "华南"}}}
	job.ids["y"], job.inputs = "d2", append(job.inputs, other)
	job.optimization = &engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "收入", Instruction: "按区域汇总收入"}}}
	const plan = `{"recipes":[{"name":"区域收入","datasets":["d1"],"steps":[{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"营业收入"}]}]}]}`
	submit := func() (*chainRecomputeHandler, mcpToolResult) {
		h := newChainRecomputeHandler(job)
		if r := h.call(t.Context(), "run_processing_plan", json.RawMessage(plan)); r.IsError {
			t.Fatalf("%+v", r.Content)
		}
		return h, h.call(t.Context(), "submit_recompute", json.RawMessage(`{}`))
	}
	if h, got := submit(); got.IsError || !h.finished() || len(h.plan.inner.processed) != 1 {
		t.Fatalf("%+v", got.Content)
	}
	job.optimization.LogicCards = append(job.optimization.LogicCards, engine.RuleCard{Title: "费用", Instruction: "按区域汇总费用"})
	if _, got := submit(); !got.IsError {
		t.Fatal("没有落实的规则应退回")
	}
}

// TestChainComparisonIntegrity 用同一组授权行构造不同的链，验证总计、倍率与同名列不能被巧合相等的其他列掩盖。
func TestChainComparisonIntegrity(t *testing.T) {
	const total = `{"op":"aggregate","ruleRef":"L1","metrics":[{"op":"sum","field":"收入","alias":"收入"}]}`
	const regional = `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"收入"}]}`
	for _, tc := range []struct{ name, main, independent string }{
		{"全表合计无分组键", total, `{"op":"aggregate","ruleRef":"L1","metrics":[{"op":"avg","field":"收入","alias":"收入"}]}`},
		{"同单位金额差百倍", regional, `{"op":"derive","ruleRef":"L1","field":"乘积","expr":"{收入} * 100"},{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"乘积","alias":"收入"}]}`},
		{"同名列错误但旁列碰巧正确", `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"avg","field":"收入","alias":"收入"},{"op":"sum","field":"收入","alias":"预算合计"}]}`, regional},
		{"明确万元不能直接按元比", `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"收入（万元）"}]}`, `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"收入（元）"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := compareChains(chainHandler(t, tc.main), chainHandler(t, tc.independent))
			if r.Status != recomputeDiffer || len(r.Differences) != 1 || r.Compared != 0 {
				t.Fatalf("错误的金额未识别：%+v", r)
			}
		})
	}
	// 同名同值出自不同源，或只读到了局部数据，都不能算作两条独立链已达成一致。
	for _, change := range []func(*processedDataset){
		func(p *processedDataset) { p.Source = "d2" },
		func(p *processedDataset) { p.Partial = true },
	} {
		other := chainHandler(t, regional)
		change(other.processed[0])
		if r := compareChains(chainHandler(t, regional), other); r.Status == recomputeAgree || r.Compared != 0 {
			t.Errorf("跨来源或局部数据被判为一致：%+v", r)
		}
	}
}

// TestRecomputeCannotCertifyIncompleteCoverage 复核轮次耗尽也不能把缺少必要步骤的结果当成核验合格。
func TestRecomputeCannotCertifyIncompleteCoverage(t *testing.T) {
	inner := chainHandler(t)
	inner.job.optimization = &engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "收入", Instruction: "按区域汇总收入"}}}
	h := newChainRecomputeHandler(inner.job)
	for i := 0; i < chainRecomputeRejects+1; i++ {
		if r := h.call(t.Context(), "submit_recompute", json.RawMessage(`{"platformFinalSubmission":true}`)); !r.IsError || h.finished() {
			t.Fatal("缺少规则的重算被当成有效提交")
		}
	}
}

// TestChainAnnotation 检查一方把样式条件做成列、另一方只算业务指标时仍能独立核对数值。
// 两方都有标注时还要检查文字，防止不同标签因无法解析为数字就被放行。
func TestChainAnnotation(t *testing.T) {
	const group = `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"合计收入"}]}`
	const label = `,{"op":"derive","field":"关注程度","ruleRef":"L2","cases":[{"when":[{"expr":"{合计收入} > 100"}],"value":"优先"}],"default":"普通"}`
	a := chainHandler(t, group+label)
	b := chainHandler(t, group)
	for _, r := range []*chainRecomputeReport{compareChains(a, b), compareChains(b, a)} {
		if r.Status != recomputePartial || r.Compared != 1 || len(r.Uncompared) != 1 || !strings.Contains(r.Uncompared[0], "关注程度") {
			t.Fatalf("分组后的标注不应阻止数值核对 %+v", r)
		}
	}
	c := chainHandler(t, group+label)
	if r := compareChains(a, c); r.Status != recomputeAgree || r.Compared != 2 {
		t.Fatalf("相同结果没有对齐 %+v", r)
	}
	c.processed[0].Rows[0]["关注程度"] = "不同"
	if r := compareChains(a, c); r.Status != recomputeDiffer || r.Compared != 1 {
		t.Fatalf("不同标注未识别 %+v", r)
	}
}

// TestChainCoverage 验证双向覆盖、复合键和生效的规则版本，防止重复使用同一列或混用草稿。
func TestChainCoverage(t *testing.T) {
	const both = `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"收入"},{"op":"sum","field":"预算","alias":"预算"}]}`
	const one = `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"收入"}]}`
	a, b := chainHandler(t, both), chainHandler(t, one)
	for _, r := range []*chainRecomputeReport{compareChains(a, b), compareChains(b, a)} {
		if r.Status != recomputePartial || len(r.Uncompared) != 1 || r.Compared != 1 {
			t.Errorf("覆盖缺口未保留 %+v", r)
		}
	}
	p := &processedDataset{Columns: []engine.Column{{Field: "省", Type: "string"}, {Field: "市", Type: "string"}}, Rows: []body{{"省": "甲", "市": "乙"}, {"省": "乙", "市": "甲"}, {"省": "甲·乙", "市": nil}, {"省": "甲·乙", "市": ""}}}
	if table, ok := newChainTable(p); !ok || len(table.keys) != 4 {
		t.Error("复合对象键发生碰撞")
	}
	job := &unitAnalysisJob{logic: []engine.AgentRule{{Enabled: true, Instruction: "新草稿"}}, optimization: &engine.RuleOptimization{SourceLogicRules: []engine.AgentRule{{Enabled: true, Instruction: "生效草稿"}}}}
	if got := independentJob(job).optimization.LogicCards; len(got) != 1 || got[0].Instruction != "生效草稿" {
		t.Fatalf("重算使用了不同版本 %+v", got)
	}
}

// TestSplitAggregateAlias 一边分两次加工、另一边一次完成，同源同算子的改名指标仍能落在同一项上。
func TestSplitAggregateAlias(t *testing.T) {
	const aggregate = `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"营业收入"}]}`
	const limit = `{"op":"limit","ruleRef":"L2","count":1}`
	main := chainHandler(t, aggregate)
	if res := main.processDataset(json.RawMessage(`{"dataset":"p1","steps":[` + limit + `]}`)); res.IsError {
		t.Fatal(res.Content)
	}
	other := chainHandler(t, strings.Replace(aggregate, "营业收入", "收入总和", 1)+","+limit)
	if r := compareChains(main, other); r.Status != recomputeAgree || r.Compared != 1 {
		t.Fatalf("拆步后口径丢失 %+v", r)
	}
}

// TestRateFormsAgree 同一比率一边写成百分数、一边写成小数时视为一致；数值确实不同，或不是比率的指标差百倍，仍须指出。
func TestRateFormsAgree(t *testing.T) {
	chain := func(name, expr string) string {
		return `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"收入"},{"op":"sum","field":"预算","alias":"预算"}]},
			{"op":"derive","ruleRef":"L1","field":"` + name + `","expr":"` + expr + `"}`
	}
	percent, decimal := chain("完成率", "round({收入} / {预算} * 100, 2)"), chain("完成率", "{收入} / {预算}")
	for _, tc := range []struct {
		name, main, independent string
		differ                  int
	}{
		{"百分数对小数", percent, decimal, 0},
		{"小数对百分数", decimal, percent, 0},
		{"pct 函数对小数", chain("完成率", "pct({收入}, {预算})"), decimal, 0},
		{"相差一个百分点", chain("完成率", "{收入} / {预算} * 100 + 1"), decimal, 1},
		{"小数一侧相差一个百分点", chain("完成率", "{收入} / {预算} + 0.01"), percent, 1},
		{"单价差百倍", chain("单价", "{收入} / {预算} * 100"), chain("单价", "{收入} / {预算}"), 1},
	} {
		if r := compareChains(chainHandler(t, tc.main), chainHandler(t, tc.independent)); len(r.Differences) != tc.differ || r.Compared != 3-tc.differ {
			t.Errorf("%s: %+v", tc.name, r)
		}
	}
}
