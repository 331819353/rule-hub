package platform

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// combinedJob 是两个渠道加一份预算：L1 要求先合计两个渠道再除以预算，L2 是同一条草稿拆出的排序。
func combinedJob() *unitAnalysisJob {
	sales := []engine.Column{{Field: "区域", Label: "区域", Type: "string"}, {Field: "状态", Label: "状态", Type: "string"}, {Field: "金额", Label: "金额", Type: "decimal"}}
	row := func(region, status, amount string) body {
		return body{"区域": region, "状态": status, "金额": json.Number(amount)}
	}
	total := func(id, dataset string) engine.RuleAssertion {
		return engine.RuleAssertion{ID: id, Kind: engine.AssertionTotal, DatasetID: dataset, Description: "有效金额合计", ResultField: "金额合计", SourceField: "金额",
			Conditions: []engine.AssertionCondition{{Field: "状态", Op: "eq", Value: "有效"}}}
	}
	scope := engine.RuleDatasetScope{DatasetIDs: []string{"dealer", "online", "budget"}}
	return &unitAnalysisJob{title: "预算达成", orchestrating: true, fullRows: true,
		ids: map[string]string{"dealer": "d1", "online": "d2", "budget": "d3"},
		inputs: []conclusionDatasetInput{
			{ID: "d1", Dataset: "dealer", Name: "经销订单", Columns: sales, Rows: []body{row("华东", "有效", "100"), row("华东", "作废", "999"), row("华南", "有效", "50")}},
			{ID: "d2", Dataset: "online", Name: "电商订单", Columns: sales, Rows: []body{row("华东", "有效", "60")}},
			{ID: "d3", Dataset: "budget", Name: "预算目标", Columns: []engine.Column{{Field: "区域", Label: "区域", Type: "string"}, {Field: "预算", Label: "预算", Type: "decimal"}},
				Rows: []body{{"区域": "华东", "预算": json.Number("200")}, {"区域": "华南", "预算": json.Number("100")}}},
		},
		optimization: &engine.RuleOptimization{LogicCards: []engine.RuleCard{
			{Title: "预算达成率", Category: engine.CardCalculation, Instruction: "先把经销订单、电商订单的有效金额合计为该区域销售金额，再除以预算目标中同一区域的预算，每个区域一行。",
				RuleDatasetScope: scope, SourceRuleIDs: []string{"M3"}, Assertions: []engine.RuleAssertion{total("a1", "dealer"), total("a2", "online")}},
			{Title: "达成率排序", Category: engine.CardDisplay, Instruction: "按达成率从高到低排列。", RuleDatasetScope: scope, SourceRuleIDs: []string{"M3"}},
		}},
	}
}

// combinedRecipes 组成设计：各渠道汇总，再以预算为主表并入 with 中的渠道。sum 是相加的算式，field 是合计的字段名。
func combinedRecipes(field, sum string, with ...string) string {
	joins := ""
	for _, id := range with {
		joins += fmt.Sprintf(`{"op":"join","ruleRef":"L1","with":"渠道汇总@%s","on":[{"left":"区域"}],"prefix":"%s_"},`, id, id)
	}
	return `{"recipes":[{"name":"渠道汇总","datasets":["d1","d2"],"steps":[
		{"op":"filter","conditions":[{"field":"状态","op":"eq","value":"有效"}]},
		{"op":"aggregate","groupBy":["区域"],"metrics":[{"alias":"渠道金额","op":"sum","field":"金额"}]}]},
	{"name":"达成率","datasets":["d3"],"steps":[` + joins + `
		{"op":"derive","ruleRef":"L1","field":"` + field + `","expr":"` + sum + `"},
		{"op":"derive","ruleRef":"L1","field":"达成率","expr":"round({` + field + `} / {预算} * 100, 2)"},
		{"op":"sort","ruleRef":"L2","orderBy":[{"field":"达成率","direction":"desc"}]}]}],
	"outputs":` + planOutputs("达成率:区域,"+field+",达成率") + `}`
}

const bothChannels = `{d1_渠道金额} + if(is_null({d2_渠道金额}), 0, {d2_渠道金额})`

// TestCombinedDatasets 只有同一分句点名多个数据集并要求相加时才算跨数据集合计。
func TestCombinedDatasets(t *testing.T) {
	names := map[string][]string{"d1": {"经销订单"}, "d2": {"电商订单", "网店订单"}, "d3": {"预算目标"}, "d4": {"订单"}}
	ids := []string{"d1", "d2", "d3", "d4"}
	for text, want := range map[string][]string{
		"先把经销订单、电商订单的销售金额合计为该区域销售金额，再除以预算目标的预算": {"d1", "d2"},
		"达成率等于经销订单与网店订单金额之和除以预算":                {"d1", "d2"},
		"把经销订单、电商订单的金额按区域合计，除以预算目标中的收入预算":       {"d1", "d2"},
		"对经销订单、电商订单的销售金额分别求和，每个区域一行":            nil,
		"将经销订单、电商订单分别按区域汇总":                     nil,
		"把经销订单的金额合计，再与电商订单比较":                   nil,
		// 各自合计后相减的，不是相加。
		"先把经销订单的数量合计为经销总数、电商订单的数量合计为电商总数，再用经销总数减去电商总数得到差额": nil,
		"用经销订单的销售金额合计减去电商订单的销售金额合计得到差额":                    nil,
		"把经销订单与电商订单的金额合计，再相减得到差额":                          nil,
		"将经销订单、电商订单的金额汇总，两者之差为缺口":                          nil,
		// 先相加再与其他数据集相减的，仍须相加。
		"把经销订单、电商订单的金额合计，再与预算目标相减":          {"d1", "d2"},
		"用预算目标的预算减去经销订单与电商订单金额之和":           {"d1", "d2"},
		"把经销订单、电商订单的金额合计减去预算目标的预算":          {"d1", "d2"},
		"按产品线汇总各数据集的数量字段：销售渠道的销售数量、库存的库存数量": nil,
	} {
		if got := combinedDatasets(engine.RuleCard{Category: engine.CardCalculation, Instruction: text}, ids, names); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", text, got, want)
		}
	}
	if got := combinedDatasets(engine.RuleCard{Category: engine.CardDisplay, Instruction: "把经销订单、电商订单合计为一列"}, ids, names); got != nil {
		t.Errorf("display card: %v", got)
	}
}

// TestCombinedPlanPasses 一份合并结果即可落实规则与它的排序，不要求各数据集单独实现，也不需要豁免。
func TestCombinedPlanPasses(t *testing.T) {
	for name, field := range map[string]string{"字段同名": "金额合计", "字段另起名": "两渠道金额"} {
		inner := newRuleConfigMCPHandler(combinedJob())
		h := newProcessingPlanHandler(inner)
		mustPlan(t, h, combinedRecipes(field, bothChannels, "d1", "d2"))
		okBody(t, h.call(t.Context(), "submit_processing_plan", json.RawMessage(`{}`)))
		report := inner.runVerification()
		if len(report.Failures) > 0 || len(report.Unchecked) > 0 {
			t.Fatalf("%s: failures %v unchecked %v", name, report.Failures, report.Unchecked)
		}
		if got := report.Rules[0].Assertions; len(got) != 1 || got[0].Status != assertionPassed {
			t.Fatalf("%s: assertions %+v", name, got)
		}
	}
}

// TestCombinedPlanCatchesPartialTotals 漏并数据集、各渠道分别除以预算、关联后留空都不能通过。
func TestCombinedPlanCatchesPartialTotals(t *testing.T) {
	for name, tc := range map[string]struct{ args, code string }{
		"只并入一个渠道":  {combinedRecipes("金额合计", `{d1_渠道金额} + 0`, "d1"), combinedTotalPartial},
		"并入但没有相加":  {combinedRecipes("金额合计", `{d1_渠道金额} + 0`, "d1", "d2"), "ASSERTION_FAILED"},
		"缺少的对象被留空": {combinedRecipes("金额合计", `{d1_渠道金额} + {d2_渠道金额}`, "d1", "d2"), "ASSERTION_FAILED"},
		"各渠道分别除以预算": {`{"recipes":[{"name":"达成率","datasets":["d1","d2"],"steps":[
			{"op":"filter","ruleRef":"L1","conditions":[{"field":"状态","op":"eq","value":"有效"}]},
			{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"alias":"金额合计","op":"sum","field":"金额"}]},
			{"op":"join","ruleRef":"L1、L2","with":"d3","on":[{"left":"区域"}]},
			{"op":"derive","ruleRef":"L1","field":"达成率","expr":"{金额合计} / {预算} * 100"}]}],"outputs":` + planOutputs("达成率:区域,金额合计,达成率") + `}`, combinedTotalMissing},
	} {
		h := newProcessingPlanHandler(newRuleConfigMCPHandler(combinedJob()))
		out := okBody(t, h.call(t.Context(), "run_processing_plan", json.RawMessage(tc.args)))
		raw, _ := json.Marshal(out["failures"])
		if out["status"] != "failed" || !strings.Contains(string(raw), tc.code) {
			t.Errorf("%s: %v", name, out)
		}
	}
}

// TestUncheckedRulesAreMarked 核对项一次也没能执行的规则列入 Unchecked，结论标为未验证，但不阻止发版。
func TestUncheckedRulesAreMarked(t *testing.T) {
	card := closedTicketCard()
	card.Assertions = card.Assertions[3:]
	h := newRuleConfigMCPHandler(verificationJob(card))
	steps := correctSteps()
	// 结果只有每组的最大值，没有合计；换了叫法的合计可以按数值核对，不属于这种情况（见 TestRenamedTotalCheckedByValue）。
	steps[1].Metrics[0].Op, steps[1].Metrics[0].Alias = "max", "单笔最高"
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Name: "汇总", Steps: steps})
	report := h.runVerification()
	if len(report.Failures) > 0 || !slices.Equal(report.Unchecked, []string{card.Title}) {
		t.Fatalf("failures %v unchecked %v", report.Failures, report.Unchecked)
	}
	reason := uncheckedReason(&topicConclusionReport{Verification: &report})
	if !strings.Contains(reason, card.Title) || !strings.Contains(reason, "未经验证") || len(releaseBlockers([]string{reason})) != 0 {
		t.Fatalf("reason = %q", reason)
	}
	// 同一断言在另一份结果上核对过，就不再算作无法检查。
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Name: "完整汇总", Steps: correctSteps()})
	if report := h.runVerification(); len(report.Unchecked) != 0 || uncheckedReason(&topicConclusionReport{Verification: &report}) != "" {
		t.Fatalf("unchecked = %v", report.Unchecked)
	}
}

// TestArrangedMergeIsEnforced 规则文字没有点名数据集时，按整理的合并步骤要求纳入全部数据集：
// 各自占自己 100%、把自己重复相加而漏掉其他渠道都不能通过；一份完整的结果即可落实。
func TestArrangedMergeIsEnforced(t *testing.T) {
	job := func() *unitAnalysisJob {
		j := combinedJob()
		j.optimization.LogicCards = []engine.RuleCard{{Title: "渠道占比", Instruction: "各渠道金额占全部渠道的比重", Category: engine.CardCalculation,
			RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"dealer", "online"}}}}
		j.optimization.Flows = []engine.DatasetFlow{{Name: "渠道占比", Grain: "每行一个区域", Kind: engine.FlowSummary,
			Datasets: []engine.FlowDataset{{DatasetID: "dealer", Role: "经销"}, {DatasetID: "online", Role: "电商"}},
			Steps:    []engine.FlowStep{{Category: engine.FlowMerge, Text: "按区域合并", Rules: []string{"L1"}}}}}
		return j
	}
	base := `{"name":"金额","datasets":["d1","d2"],"steps":[{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"alias":"渠道金额","op":"sum","field":"金额"}]}]}`
	share := func(scope string) string {
		return `{"recipes":[` + base + `,{"name":"占比","datasets":[` + scope + `],"input":"金额","steps":[
			{"op":"join","ruleRef":"L1","with":"金额@d2","on":[{"left":"区域"}],"prefix":"d2_"},
			{"op":"derive","ruleRef":"L1","field":"占比","expr":"{渠道金额} / ({渠道金额} + {d2_渠道金额}) * 100"}]}],"outputs":` + planOutputs("占比:区域,占比") + `}`
	}
	for name, tc := range map[string]struct{ args, code string }{
		"套用到每个渠道": {share(`"d1","d2"`), combinedTotalPartial},
		"各占自己":    {`{"recipes":[` + base + `],"outputs":` + planOutputs("金额:区域,渠道金额") + `}`, combinedTotalMissing},
		"合并一次":    {share(`"d1"`), ""},
	} {
		h := newProcessingPlanHandler(newRuleConfigMCPHandler(job()))
		text := h.call(t.Context(), "run_processing_plan", json.RawMessage(tc.args)).Content[0].Text
		if h.passed != (tc.code == "") || !strings.Contains(text, tc.code) {
			t.Errorf("%s: %s", name, text)
		}
	}
}

// TestSeveralMergesAreEnforced 同一规则在国内、海外两种用途中各自合并时，两组都要落实；只做一组或各数据集自减都不能通过。
func TestSeveralMergesAreEnforced(t *testing.T) {
	job := func() *unitAnalysisJob {
		j := combinedJob()
		one := func(id, dataset, amount string) conclusionDatasetInput {
			return conclusionDatasetInput{ID: id, Dataset: dataset, Name: dataset, Columns: []engine.Column{{Field: "对象", Label: "对象", Type: "string"}, {Field: "利润", Label: "利润", Type: "decimal"}},
				Rows: []body{{"对象": dataset, "利润": json.Number(amount)}}}
		}
		j.ids = map[string]string{"cn": "d1", "cnPool": "d2", "sea": "d3", "seaPool": "d4"}
		j.inputs = []conclusionDatasetInput{one("d1", "cn", "100"), one("d2", "cnPool", "30"), one("d3", "sea", "50"), one("d4", "seaPool", "-20")}
		j.optimization.LogicCards = []engine.RuleCard{{Title: "剔除统筹", Instruction: "管理利润减去统筹预提", Category: engine.CardCalculation,
			RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"cn", "cnPool", "sea", "seaPool"}}}}
		flow := func(name, a, b string) engine.DatasetFlow {
			return engine.DatasetFlow{Name: name, Grain: "一行", Kind: engine.FlowSummary, Datasets: []engine.FlowDataset{{DatasetID: a, Role: "利润"}, {DatasetID: b, Role: "统筹"}},
				Steps: []engine.FlowStep{{Category: engine.FlowMerge, Text: "合并后相减", Rules: []string{"L1"}}}}
		}
		j.optimization.Flows = []engine.DatasetFlow{flow("国内", "cn", "cnPool"), flow("海外", "sea", "seaPool")}
		return j
	}
	keyed := `{"name":"单行","datasets":["d1","d2","d3","d4"],"steps":[{"op":"derive","field":"键","expr":"1"}]}`
	net := func(name, from, with string) string {
		return `,{"name":"` + name + `","datasets":["` + from + `"],"input":"单行","steps":[{"op":"join","ruleRef":"L1","with":"单行@` + with + `","on":[{"left":"键"}],"prefix":"统筹_"},
			{"op":"derive","ruleRef":"L1","field":"剔除后","expr":"{利润} - {统筹_利润}"}]}`
	}
	self := `{"recipes":[{"name":"自减","datasets":["d1","d2","d3","d4"],"steps":[{"op":"derive","ruleRef":"L1","field":"剔除后","expr":"{利润} - {利润}"}]}],"outputs":` + planOutputs("自减:对象,剔除后") + `}`
	for name, tc := range map[string]struct {
		args  string
		codes []string
	}{
		"自减":   {self, []string{invariantSelfDiff, combinedTotalMissing}},
		"只做国内": {`{"recipes":[` + keyed + net("国内", "d1", "d2") + `],"outputs":` + planOutputs("国内:对象,剔除后") + `}`, []string{"d3"}},
		"两组都做": {`{"recipes":[` + keyed + net("国内", "d1", "d2") + net("海外", "d3", "d4") + `],"outputs":[` + strings.Trim(planOutputs("国内:对象,剔除后"), "[]") + `,` + strings.Trim(planOutputs("海外:对象,剔除后"), "[]") + `]}`, nil},
	} {
		h := newProcessingPlanHandler(newRuleConfigMCPHandler(job()))
		text := h.call(t.Context(), "run_processing_plan", json.RawMessage(tc.args)).Content[0].Text
		if h.passed != (tc.codes == nil) {
			t.Errorf("%s: %s", name, text)
		}
		for _, code := range tc.codes {
			if !strings.Contains(text, code) {
				t.Errorf("%s 缺少 %s: %s", name, code, text)
			}
		}
	}
}

// TestMergedResultWithoutRows 已合并全部数据集、但因规则没有命中而没有剩余行的结果，不算漏了合并。
func TestMergedResultWithoutRows(t *testing.T) {
	processSocket(t)
	job := combinedJob()
	job.optimization.LogicCards = []engine.RuleCard{{Title: "渠道占比", Instruction: "各渠道金额占全部渠道的比重", Category: engine.CardCalculation,
		RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"dealer", "online"}}}}
	job.optimization.Flows = []engine.DatasetFlow{{Name: "渠道占比", Grain: "每行一个区域", Kind: engine.FlowSummary,
		Datasets: []engine.FlowDataset{{DatasetID: "dealer", Role: "经销"}, {DatasetID: "online", Role: "电商"}},
		Steps:    []engine.FlowStep{{Category: engine.FlowMerge, Text: "按区域合并", Rules: []string{"L1"}}}}}
	recipe := func(last string) json.RawMessage {
		return json.RawMessage(`{"recipes":[{"name":"金额","datasets":["d1","d2"],"steps":[{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"alias":"渠道金额","op":"sum","field":"金额"}]}]},
			{"name":"占比","datasets":["d1"],"input":"金额","steps":[{"op":"join","ruleRef":"L1","with":"金额@d2","on":[{"left":"区域"}],"prefix":"d2_"},
			{"op":"derive","ruleRef":"L1","field":"占比","expr":"{渠道金额} / ({渠道金额} + {d2_渠道金额}) * 100"},
			{"op":"derive","ruleRef":"L1","field":"文案","cases":[{"when":[{"field":"占比","op":"gt","value":0}],"value":"占{round({占比}, 0)}%"}],"default":""},` + last + `]}],
			"outputs":` + planOutputs("占比:区域,占比") + `}`)
	}
	for name, last := range map[string]string{
		"没有命中": `{"op":"filter","ruleRef":"L1","conditions":[{"field":"占比","op":"gt","value":1000}]}`,
		"文案有值": `{"op":"filter","ruleRef":"L1","conditions":[{"expr":"is_not_null({文案}) == 1"}]}`,
	} {
		h := newProcessingPlanHandler(newRuleConfigMCPHandler(job))
		out := okBody(t, h.call(t.Context(), "run_processing_plan", recipe(last)))
		raw, _ := json.Marshal(out)
		if strings.Contains(string(raw), combinedTotalPartial) || strings.Contains(string(raw), combinedTotalMissing) {
			t.Errorf("%s: %s", name, raw)
		}
		rows := 0
		for _, p := range h.last.processed {
			if recipeOf(p.Name) == "占比" {
				rows = len(p.Rows)
			}
		}
		if (rows > 0) != (name == "文案有值") {
			t.Errorf("%s: %d rows", name, rows)
		}
	}
}
