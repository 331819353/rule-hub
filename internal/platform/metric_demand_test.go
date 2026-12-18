package platform

import (
	"encoding/json"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// metricFixture 是一条过滤规则加两项指标需求：一项可由字段统计，一项口径不明确。
func metricFixture() engine.Config {
	rule := engine.AgentRule{RuleID: "r1", Enabled: true, Instruction: "只保留 import"}
	opt := draftRuleOptimization(ruleDrafts{Logic: []engine.AgentRule{rule}})
	opt.LogicCards[0].Category = engine.CardFilter
	opt.SourceLogicRules, opt.SourceDesign = []engine.AgentRule{rule}, "写明任务数与完成率"
	opt.Metrics = []engine.MetricDemand{{Name: "各代次任务数", Instruction: "按生成代次统计任务数", Basis: engine.MetricByField, DatasetIDs: []string{"ds"}},
		{Name: "完成率", Instruction: "任务完成率", Basis: engine.MetricMissing, Note: "没有说明分子分母"}}
	numberMetrics(&opt)
	return engine.Config{Datasets: []engine.Dataset{{DatasetID: "ds", TableID: "t"}}, AgentLogicRules: []engine.AgentRule{rule}, RuleOptimization: &opt, AnalysisMarkdown: "写明任务数与完成率"}
}

// TestMetricDemandCoverage 确认可统计的指标需求与规则一起列入发布覆盖清单，计划漏掉它就不能通过；
// 口径不明确的只作提示，修改设计思路后提示重新整理。
func TestMetricDemandCoverage(t *testing.T) {
	cfg := metricFixture()
	rows, source, err := reviewCoverage(cfg)
	if err != nil || source != "optimized" || len(rows) != 2 || rows[1].Kind != engine.CoverageMetric || rows[1].Applied[0] != "ds" {
		t.Fatalf("%+v %s %v", rows, source, err)
	}
	measure := func(rules ...string) engine.Measure {
		return engine.Measure{Label: "任务数", Formula: "value", Rules: rules, Left: engine.MeasureInput{Dataset: "ds", Op: "count", By: []string{"gen"}}}
	}
	fields := map[string]map[string]string{"ds": {"gen": "integer"}}
	if engine.CheckMeasures([]engine.Measure{measure("r1")}, rows, fields) == nil {
		t.Fatal("plan without the demanded metric accepted")
	}
	if err := engine.CheckMeasures([]engine.Measure{measure("r1", rows[1].RuleID)}, rows, fields); err != nil {
		t.Fatal(err)
	}
	gaps, changed := designDemands(cfg, cfg.AnalysisMarkdown, source)
	if len(gaps) != 1 || !strings.Contains(gaps[0], "分子分母") || changed {
		t.Fatal(gaps, changed)
	}
	if _, changed = designDemands(cfg, "改写后的思路", source); !changed {
		t.Fatal("design change missed")
	}
}

// TestMetricDemandsJoinPreviewChain 确认预览中指标需求须以 M 编号实现，口径不明确的不要求计算。
func TestMetricDemandsJoinPreviewChain(t *testing.T) {
	opt := metricFixture().RuleOptimization
	h := newRuleConfigMCPHandler(&unitAnalysisJob{optimization: opt, ids: map[string]string{"ds": "d1"},
		inputs: []conclusionDatasetInput{{ID: "d1", Columns: []engine.Column{{Field: "gen", Type: "integer"}}, Rows: []body{{"gen": 1}, {"gen": 2}}}}})
	if entries := h.metricEntries(); len(entries) != 2 || entries[0]["id"] != "M1" || entries[1]["basis"] != engine.MetricMissing {
		t.Fatal(entries)
	}
	run := func(steps string) []verificationIssue {
		t.Helper()
		if res := h.call(t.Context(), "process_dataset", json.RawMessage(`{"dataset":"d1","steps":[`+steps+`]}`)); res.IsError {
			t.Fatal(res.StructuredContent)
		}
		return h.runVerification().Failures
	}
	if failures := run(`{"op":"filter","ruleRef":"L1","conditions":[{"field":"gen","op":"gt","value":0}]}`); len(failures) != 1 || failures[0].RuleRef != "M1" {
		t.Fatal(failures)
	}
	if failures := run(`{"op":"aggregate","ruleRef":"M1","groupBy":["gen"],"metrics":[{"op":"count","alias":"任务数"}]}`); len(failures) != 0 {
		t.Fatal(failures)
	}
}

// TestMetricDemandSubmission 确认润色提交：有设计思路时必须给出 metrics，口径来源须有依据，没有设计思路时不得臆造。
func TestMetricDemandSubmission(t *testing.T) {
	task := rulePolishTask{Design: true, Sent: ruleDrafts{Logic: []engine.AgentRule{{RuleID: "r1", Enabled: true}}}, Fields: map[string]optimizationDataset{"ds": {}}}
	for name, tc := range map[string]struct {
		raw, want string
		design    bool
	}{
		"absent":   {`{}`, "缺少 metrics", true},
		"empty":    {`{"metrics":[]}`, "", true},
		"field":    {`{"metrics":[{"name":"数量","instruction":"计数","basis":"field","datasetIds":["ds"]}]}`, "", true},
		"dataset":  {`{"metrics":[{"name":"数量","instruction":"计数","basis":"field","datasetIds":["other"]}]}`, "不存在", true},
		"rule":     {`{"metrics":[{"name":"数量","instruction":"计数","basis":"rule","ruleIds":["r2"]}]}`, "规则 r2", true},
		"missing":  {`{"metrics":[{"name":"完成率","instruction":"完成率","basis":"missing"}]}`, "note", true},
		"invented": {`{"metrics":[{"name":"数量","instruction":"计数","basis":"field","datasetIds":["ds"]}]}`, "没有填写设计思路", false},
	} {
		task.Design = tc.design
		got := strings.Join(metricIssues(json.RawMessage(tc.raw), task), "\n")
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// TestDesignOnlyUnit 确认只有设计思路的单元：有可计算的指标时与带规则的单元一样编制与核对；
// 只有口径待补充的指标时按纯单元处理；之后新增规则，已整理的指标仍持续生效。
func TestDesignOnlyUnit(t *testing.T) {
	cfg := metricFixture()
	opt := *cfg.RuleOptimization
	opt.LogicCards, opt.StyleCards = []engine.RuleCard{}, []engine.RuleCard{}
	opt.SourceLogicRules, opt.DraftFingerprint = nil, ruleDrafts{}.fingerprint()
	cfg.AgentLogicRules, cfg.RuleOptimization = nil, &opt
	raw := func() json.RawMessage {
		out, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	rows, source, err := reviewCoverage(cfg)
	if err != nil || source != "optimized" || len(rows) != 1 || rows[0].Kind != engine.CoverageMetric || !sceneHasRules(raw()) {
		t.Fatal(rows, source, err)
	}
	h := newRuleConfigMCPHandler(&unitAnalysisJob{optimization: &opt, ids: map[string]string{"ds": "d1"}, inputs: []conclusionDatasetInput{{ID: "d1", Rows: []body{{"gen": 1}}}}})
	if failures := h.runVerification().Failures; len(failures) != 1 || failures[0].RuleRef != "M1" {
		t.Fatal(failures)
	}
	cfg.AgentLogicRules = []engine.AgentRule{{RuleID: "new", Enabled: true, Instruction: "新增规则"}}
	if kept, ok := standingPolish(&opt, cfg.AgentLogicRules, nil, cfg.RuleDatasetIDs()); !ok || len(kept.Metrics) != 2 {
		t.Fatal("metrics dropped after adding a rule")
	}
	cfg.AgentLogicRules = nil
	opt.Metrics = opt.Metrics[1:]
	if sceneHasRules(raw()) {
		t.Fatal("unit without computable metrics needs no chain")
	}
}
