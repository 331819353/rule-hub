package platform

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// variedJob 构造 n 个数据集、每个各有一条专属汇总规则的单元：字段名、规则都不同，批量加工合不到一起。
func variedJob(n int) *unitAnalysisJob {
	job := &unitAnalysisJob{title: "多主题分析", design: "## 概览\n逐个说明各数据集的合计。", orchestrating: true, fullRows: true, ids: map[string]string{}}
	opt := &engine.RuleOptimization{}
	for i := 1; i <= n; i++ {
		id, scope := fmt.Sprintf("d%d", i), fmt.Sprintf("s%d", i)
		job.ids[scope] = id
		job.inputs = append(job.inputs, conclusionDatasetInput{ID: id, Dataset: scope, Name: fmt.Sprintf("主题%d表", i),
			Columns: []engine.Column{{Field: "月份", Label: "月份", Type: "string"}, {Field: "金额", Label: "金额", Type: "decimal"}},
			Rows:    []body{{"月份": "2026-01", "金额": json.Number(fmt.Sprint(i))}, {"月份": "2026-02", "金额": json.Number(fmt.Sprint(i * 10))}, {"月份": "2026-02", "金额": json.Number("5")}}})
		opt.LogicCards = append(opt.LogicCards, engine.RuleCard{Title: fmt.Sprintf("规则%d", i), Category: engine.CardCalculation, Instruction: fmt.Sprintf("按月份汇总第 %d 类金额", i),
			RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{scope}}})
	}
	job.optimization = opt
	return job
}

// monthly 是一次按月汇总，标注规则 ref。
func monthly(dataset, ref string) string {
	return fmt.Sprintf(`{"dataset":%q,"name":"%s逐月","steps":[{"op":"aggregate","ruleRef":%q,"groupBy":["月份"],"metrics":[{"alias":"合计","op":"sum","field":"金额"}]}]}`, dataset, dataset, ref)
}

// groupOf 返回数据集所在的分组编号。
func groupOf(plans []unitGroupPlan, id string) int {
	for _, p := range plans {
		if slices.Contains(p.Datasets, id) {
			return p.Group
		}
	}
	return 0
}

// TestPlanDatasetGroups: 数据集多且各不相同时才分组，每个数据集恰好在一组，须关联的数据集始终同组。
func TestPlanDatasetGroups(t *testing.T) {
	if newRuleConfigMCPHandler(variedJob(18)).planDatasetGroups() != nil {
		t.Fatal("grouping is off by default")
	}
	datasetSplitMinimum = 16
	defer func() { datasetSplitMinimum = 0 }()
	plan := func(job *unitAnalysisJob) []unitGroupPlan { return newRuleConfigMCPHandler(job).planDatasetGroups() }
	plans := plan(variedJob(18))
	total := 0
	for _, p := range plans {
		total += len(p.Datasets)
		if len(p.Cards) != len(p.Datasets) {
			t.Fatalf("group %d should own the rules of its datasets: %+v", p.Group, p)
		}
	}
	if len(plans) != 3 || total != 18 {
		t.Fatalf("plans = %+v", plans)
	}
	if plan(variedJob(12)) != nil {
		t.Fatal("a small unit must stay in one session")
	}

	// 所有数据集规则与结构相同：批量加工已足够，不分组。
	same := variedJob(18)
	same.optimization.LogicCards = []engine.RuleCard{{Title: "汇总", Category: engine.CardCalculation, Instruction: "按月份汇总金额"}}
	if got := plan(same); got != nil {
		t.Fatalf("identical datasets should be batched: %+v", got)
	}

	// 规则要求关联两个数据集，或点名了适用范围之外的表：都须同组。
	joined := variedJob(18)
	joined.optimization.LogicCards = append(joined.optimization.LogicCards,
		engine.RuleCard{Title: "费用率", Category: engine.CardCalculation, Instruction: "关联两张表后计算费用率", RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"s1", "s8"}}},
		engine.RuleCard{Title: "达成率", Category: engine.CardCalculation, Instruction: "与主题12表按月份匹配目标", RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"s2"}}})
	plans = plan(joined)
	if len(plans) == 0 || groupOf(plans, "d1") != groupOf(plans, "d8") || groupOf(plans, "d2") != groupOf(plans, "d12") {
		t.Fatalf("related datasets were separated: %+v", plans)
	}
	// 一条规则要比较全部数据集：无法拆分。
	joined.optimization.LogicCards = append(joined.optimization.LogicCards, engine.RuleCard{Title: "总排名", Instruction: "各数据集合计后统一排名"})
	if got := plan(joined); got != nil {
		t.Fatalf("a rule over every dataset must keep the unit whole: %+v", got)
	}
	// 没有设计思路的单元走终表直接成稿，不分组。
	brief := variedJob(18)
	brief.design = ""
	if plan(brief) != nil {
		t.Fatal("a unit without a design must not be split")
	}
}

// TestDatasetGroupsShareRules: 同一条规则跨组时，各组只看到、只核验自己的数据集，理由与断言互不影响，汇总按全部数据集核验。
func TestDatasetGroupsShareRules(t *testing.T) {
	job := variedJob(4)
	job.optimization.LogicCards = []engine.RuleCard{{Title: "汇总", Category: engine.CardCalculation, Instruction: "按月份汇总金额"}}
	job.optimization.StyleCards = []engine.RuleCard{{Title: "排序", Category: engine.CardDisplay, Instruction: "按月份升序", RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"s3"}}}}
	h := newRuleConfigMCPHandler(job)
	h.groupPlans = []unitGroupPlan{{Group: 1, Cards: []string{"L1"}, Datasets: []string{"d1", "d2"}}, {Group: 2, Cards: []string{"L1", "S1"}, Datasets: []string{"d3", "d4"}}}
	g1, g2 := h.groupView(h.groupPlans[0]), h.groupView(h.groupPlans[1])

	ctx := okBody(t, g1.getUnitContext())
	if len(ctx["datasets"].([]body)) != 2 || len(ctx["stage"].(body)["otherDatasets"].([]body)) != 2 || len(ctx["polishedRules"].(body)["styleCards"].([]body)) != 0 {
		t.Fatalf("group 1 context = %+v", ctx["stage"])
	}
	if style := g2.styleCardEntries(); len(style) != 1 || style[0]["id"] != "S1" {
		t.Fatalf("group 2 should apply its display rule: %+v", style)
	}
	if _, ok := callProcess(g1, monthly("d1", "L1")); !ok {
		t.Fatal("process d1")
	}
	if text := fmt.Sprint(verify(t, g1, `{}`)["failures"]); !strings.Contains(text, "d2") || strings.Contains(text, "d3") {
		t.Fatalf("group 1 failures = %s", text)
	}
	// 本组的理由只对本组有效。
	if got := verify(t, g1, `{"waivers":[{"ruleRef":"L1","reason":"已在 d1 汇总"}]}`); got["status"] == verificationFailed {
		t.Fatalf("group 1 = %+v", got["failures"])
	}
	if text := fmt.Sprint(verify(t, g2, `{}`)["failures"]); !strings.Contains(text, "d3") || strings.Contains(text, "p1") {
		t.Fatalf("group 2 failures = %s", text)
	}
	for _, id := range []string{"d3", "d4"} {
		if _, ok := callProcess(g2, monthly(id, "L1、S1")); !ok && id == "d3" {
			t.Fatal("process d3")
		}
	}
	merged := verify(t, h.mergeView(), `{}`)
	if rules := merged["rules"].([]ruleVerification); len(rules) != 2 || len(rules[0].Datasets) != 4 {
		t.Fatalf("merge must verify every dataset: %+v", rules)
	}
}

// TestDatasetGroupDeclarationsAreSeparate: 两组分别为同一条规则声明断言，后声明的不覆盖先声明的。
func TestDatasetGroupDeclarationsAreSeparate(t *testing.T) {
	job := variedJob(2)
	job.optimization.LogicCards = []engine.RuleCard{{Title: "汇总", Instruction: "按月份汇总金额"}}
	h := newRuleConfigMCPHandler(job)
	const declare = `{"ruleRef":"L1","assertions":[{"kind":"total","description":"金额合计一致","sourceField":"金额","resultField":"合计"}]}`
	for i, id := range []string{"d1", "d2"} {
		g := h.groupView(unitGroupPlan{Group: i + 1, Cards: []string{"L1"}, Datasets: []string{id}})
		if res := callTool(t, g, "declare_assertions", json.RawMessage(declare)); res.IsError {
			t.Fatalf("declare on %s: %+v", id, res.StructuredContent)
		}
		if refs := g.scopedCardRefs(); len(refs) != 1 || len(refs[0].Assertions) != 1 || refs[0].Assertions[0].DatasetID != id {
			t.Fatalf("group %d assertions = %+v", i+1, refs)
		}
		if _, ok := callProcess(g, monthly(id, "L1")); !ok {
			t.Fatal("process", id)
		}
	}
	if got := h.logicCardRefs()[0].Assertions; len(got) != 2 {
		t.Fatalf("declared = %+v", got)
	}
}

// TestDatasetCountIsTraceable: 结论可以写明实际的数据集数量；数量不符，或同一数字用在别处时仍须有出处。
func TestDatasetCountIsTraceable(t *testing.T) {
	ledger := &numberLedger{datasets: 12}
	for text, want := range map[string]string{
		"共 12 个主题数据集": numberCheckPassed, "12个数据集均已计算": numberCheckPassed,
		"共 13 个数据集": numberCheckUnmatched, "12 个产品下降": numberCheckUnmatched, "12 万个数据集": numberCheckUnmatched,
	} {
		report := &topicConclusionReport{Title: text}
		if got := checkConclusionNumbers(report, ledger, numberCheckEnforce); got.Status != want {
			t.Errorf("%s: %s, want %s", text, got.Status, want)
		}
	}
}
