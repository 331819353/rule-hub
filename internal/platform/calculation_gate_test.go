package platform

import (
	"encoding/json"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// resultText 返回工具结果的全部文字，便于检查平台给智能体的说明。
func resultText(t *testing.T, r mcpToolResult) string {
	t.Helper()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestCalculationCannotBeWaived 计算规则没有任何实现时，核验不得因豁免而通过，提交也须说明缺哪条规则。
// 否则智能体以为已完成，整份结论会在会话结束后被最终检查丢弃。
func TestCalculationCannotBeWaived(t *testing.T) {
	h := scopedRulesHandler(t)
	h.process(t, `{"op":"filter","ruleRef":"L1","conditions":[{"field":"报表","op":"eq","value":"2026-03"}]},{"op":"sort","ruleRef":"L3","orderBy":[{"field":"月份"}]}`)
	text := resultText(t, verifyCall(h, json.RawMessage(`{"waivers":[{"ruleRef":"L2","reason":"只约束文案"}]}`)))
	if !strings.Contains(text, `"status":"failed"`) || !strings.Contains(text, "逐月汇总") {
		t.Fatalf("豁免计算规则后核验仍然通过：%s", text)
	}
	if missingCalculation(h.job.optimization, new(h.runVerification())) == "" {
		t.Fatal("核验与最终检查口径不一致")
	}
}

// TestUnreachableCalculationFailsFirst 规则指向的数据集没有读入时无法计算，在启动智能体之前就说明原因。
func TestUnreachableCalculationFailsFirst(t *testing.T) {
	agent := &planAgent{}
	job := scopedRulesHandler(t).job
	job.optimization.LogicCards[1].RuleDatasetScope = engine.RuleDatasetScope{DatasetIDs: []string{"removed"}}
	_, err := newPlanServer(t, agent).runUnitAnalysisStages(t.Context(), job)
	if err == nil || asProblem(err).Code != "CALCULATION_INCOMPLETE" || !strings.Contains(asProblem(err).Message, "逐月汇总") || len(agent.sessions) != 0 {
		t.Fatalf("%v 会话数 %d", err, len(agent.sessions))
	}
}

// TestForbiddenInsideKeyword 按要求写「未达成」不算出现禁用的「达成」，单独写出「达成」仍须发现；反向要求不受影响。
func TestForbiddenInsideKeyword(t *testing.T) {
	for _, tc := range []struct {
		text, forbidden string
		keywords        []string
		want            bool
	}{
		{"厨电；核对结论：未达成", "达成", []string{"未达成"}, false},
		{"厨电；收入达成，利润未达成", "达成", []string{"未达成"}, true},
		{"冰箱：未达成", "未达成", []string{"达成"}, true},
		{"冰箱：达成", "达成", []string{"达成"}, true},
	} {
		if got := standaloneWord(normalizedText(tc.text), tc.forbidden, tc.keywords); got != tc.want {
			t.Errorf("%s 禁用 %s：%t", tc.text, tc.forbidden, got)
		}
	}
}

// TestWaiverForListedRule 上下文列出的指标与样式编号不必进入加工链路时，豁免它们不能让整次核验报错，也不影响其他规则的核对。
func TestWaiverForListedRule(t *testing.T) {
	h := scopedRulesHandler(t)
	h.job.optimization.Metrics = []engine.MetricDemand{{Name: "达成率", Basis: "rule"}}
	h.job.optimization.StyleCards = []engine.RuleCard{{Title: "标红", Category: engine.CardRender}}
	r := verifyCall(h, json.RawMessage(`{"waivers":[{"ruleRef":"M1","reason":"由规则实现"},{"ruleRef":"S1","reason":"样式"},{"ruleRef":"L2","reason":"文案"}]}`))
	text := resultText(t, r)
	if r.IsError || !strings.Contains(text, `"status":"failed"`) || !strings.Contains(text, "waiverNotes") {
		t.Fatalf("豁免多余编号中断了核验：%s", text)
	}
	for _, ref := range []string{"M1", "S1", "L2"} {
		if !strings.Contains(text, ref) {
			t.Errorf("没有说明 %s", ref)
		}
	}
	if len(h.waivers) != 0 {
		t.Fatalf("记录了无效豁免 %+v", h.waivers)
	}
}

// TestGapNamesWrongStart 步骤标注了规则、但起始数据集不适用时，须指出从哪个数据集重新开始，而不只是说没有实现。
func TestGapNamesWrongStart(t *testing.T) {
	h := scopedRulesHandler(t)
	other := h.job.inputs[0]
	other.ID, other.Dataset, other.Name = "d2", "y", "趋势"
	h.job.inputs = append(h.job.inputs, other)
	h.job.ids["y"] = "d2"
	h.job.optimization.LogicCards[1].RuleDatasetScope = engine.RuleDatasetScope{DatasetIDs: []string{"y"}}
	h.process(t, scopeFilter+scopeSum)
	report := h.runVerification()
	if len(report.Failures) == 0 || report.Failures[0].RuleRef != "L2" || !strings.Contains(report.Failures[0].Message, "p1（起始数据集 d1） 已标注") || !strings.Contains(report.Failures[0].Message, "d2") {
		t.Fatalf("%+v", report.Failures)
	}
}

// parallelFailures 用两组并列判定（收入、利润各写达成或未达成）核对一段结论，返回未通过的断言。
func parallelFailures(t *testing.T, block topicConclusionBlock) []string {
	t.Helper()
	in := conclusionDatasetInput{ID: "d1", Name: "达成", Dataset: "x", Rows: []body{{"产业": "厨电", "a": "101.7", "b": "-80"}}, Columns: []engine.Column{
		{Field: "产业", Label: "产业", Type: "string"}, {Field: "a", Label: "收入完成率", Type: "decimal"}, {Field: "b", Label: "利润完成率", Type: "decimal"}}}
	var statements []engine.StatementAssertion
	for _, m := range [][2]string{{"a", "收入"}, {"b", "利润"}} {
		for _, b := range [][3]string{{">=", "达成", "未达成"}, {"<", "未达成", "达成"}} {
			st := engine.StatementAssertion{ID: m[0] + b[0], Kind: engine.StatementKind, DatasetID: "d1", Description: m[1] + "判定", Group: m[1], When: "{" + m[0] + "} " + b[0] + " 100",
				Keywords: []string{b[1]}, Forbidden: []string{b[2]}, Objects: []engine.StatementObject{{Name: "厨电", Conditions: []engine.AssertionCondition{{Field: "产业", Op: "eq", Value: "厨电"}}}}}
			st.Normalize()
			statements = append(statements, st)
		}
	}
	sc := &statementScope{inputs: map[string]conclusionDatasetInput{"d1": in}}
	_, failures, warnings := checkConclusionStatements([]logicCardRef{{ID: "L2", Datasets: []string{"d1"}, Statements: statements}}, sc, &topicConclusionReport{Sections: []topicConclusionBlock{block}})
	if len(warnings) > 0 {
		t.Fatalf("%+v", warnings)
	}
	var out []string
	for _, f := range failures {
		out = append(out, f.Assertion)
	}
	return out
}

// TestParallelVerdicts 同一对象并列写出两项相反的判定时，按各自的指标核对：写对不误报，写反、漏写或都写成同一判定仍须发现。
func TestParallelVerdicts(t *testing.T) {
	bullets := func(text string) topicConclusionBlock {
		return topicConclusionBlock{Heading: "达成", Layout: "bullets", Items: []string{text}}
	}
	for text, wrong := range map[string]bool{
		"厨电：收入达成，利润未达成。": false,
		"厨电：收入完成率 101.7%，收入达成情况为达成；利润完成率 -80.0%，利润达成情况为未达成。": false,
		"厨电：收入完成率 101.7%，达成；利润完成率 -80.0%，未达成。":               false,
		"厨电：利润未达成，但收入达成。":                                    false,
		"厨电：收入未达成，利润达成。":                                     true,
		"厨电：收入未达成，利润未达成。":                                    true,
		"厨电：收入达成，利润达成。":                                      true,
		"厨电：收入达成情况见附表，利润未达成。":                                true,
	} {
		if got := parallelFailures(t, bullets(text)); (len(got) > 0) != wrong {
			t.Errorf("%s 未通过项 %v", text, got)
		}
	}
	table := func(a, b string) topicConclusionBlock {
		return topicConclusionBlock{Heading: "明细", Layout: "table", Columns: []string{"产业", "收入达成情况", "利润达成情况"}, Rows: [][]string{{"厨电", a, b}}}
	}
	if got := parallelFailures(t, table("达成", "未达成")); len(got) > 0 {
		t.Errorf("表格误报 %v", got)
	}
	if got := parallelFailures(t, table("未达成", "达成")); len(got) == 0 {
		t.Error("表格写反没有发现")
	}
}
