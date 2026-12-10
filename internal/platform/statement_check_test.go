package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// lossDatasets returns an overseas profit dataset (d1) and a monthly trend
// dataset (d2) for 制冷 product groups, plus one 热水器 row (Kwikot) that is
// not part of 制冷. The analysis month is March (M3 is the current month).
func lossDatasets() []conclusionDatasetInput {
	n := func(s string) json.Number { return json.Number(s) }
	profitCols := []engine.Column{{Field: "ENTITY_NAME", Type: "string"}, {Field: "YL_SJ", Type: "decimal"}, {Field: "YL_TQ", Type: "decimal"},
		{Field: "YLJ_MB", Type: "decimal"}, {Field: "YL_TB", Type: "decimal"}}
	trendCols := []engine.Column{{Field: "ENTITY_NAME", Type: "string"}, {Field: "M1", Type: "decimal"}, {Field: "M2", Type: "decimal"}, {Field: "M3", Type: "decimal"}}
	return []conclusionDatasetInput{
		{ID: "d1", Dataset: "profit", Name: "产品利润-海外", Columns: profitCols, Rows: []body{
			{"ENTITY_NAME": "Haier-制冷", "YL_SJ": n("-5980"), "YL_TQ": n("-5761"), "YLJ_MB": n("-5000"), "YL_TB": n("12")},
			{"ENTITY_NAME": "GEA-制冷", "YL_SJ": n("-6563"), "YL_TQ": n("-7000"), "YLJ_MB": n("-6000"), "YL_TB": n("-1")},
			{"ENTITY_NAME": "FPA-制冷", "YL_SJ": n("1200"), "YL_TQ": n("1090"), "YLJ_MB": n("1714"), "YL_TB": n("-19")},
			{"ENTITY_NAME": "Candy-制冷", "YL_SJ": n("-981"), "YL_TQ": n("450"), "YLJ_MB": n("300"), "YL_TB": n("23")},
			{"ENTITY_NAME": "Kwikot-热水器", "YL_SJ": n("-420"), "YL_TQ": n("-600"), "YLJ_MB": n("-380"), "YL_TB": n("5")},
		}},
		{ID: "d2", Dataset: "trend", Name: "产业利润趋势-海外", Columns: trendCols, Rows: []body{
			{"ENTITY_NAME": "Haier-制冷", "M1": n("100"), "M2": n("-50"), "M3": n("-5980")},
			{"ENTITY_NAME": "GEA-制冷", "M1": n("-1"), "M2": n("20"), "M3": n("-6563")},
			{"ENTITY_NAME": "FPA-制冷", "M1": n("90"), "M2": n("80"), "M3": n("1200")},
			{"ENTITY_NAME": "Candy-制冷", "M1": n("100"), "M2": n("200"), "M3": n("-981")},
		}},
	}
}

// lossObjects are the product groups of the current industry, located by
// "{品牌}-{ctx:产业名称}" — the industry name the agent works out.
func lossObjects() []engine.StatementObject {
	obj := func(name, brand string, aliases ...string) engine.StatementObject {
		return engine.StatementObject{Name: name, Aliases: aliases, Conditions: []engine.AssertionCondition{
			{Field: "ENTITY_NAME", Op: "eq", Value: brand + "-{ctx:产业名称}"}}}
	}
	return []engine.StatementObject{obj("海尔海外", "Haier", "Haier"), obj("GEA", "GEA"), obj("FPA", "FPA"), obj("CANDY", "Candy"), obj("Kwikot", "Kwikot")}
}

// lossStatements encodes rule A0 (revenue growth with sign, current profit)
// and rules C1–C3 (loss branches by priority), plus order and presence.
func lossStatements() []engine.StatementAssertion {
	const loss = "{YL_SJ} < 0"
	return []engine.StatementAssertion{
		{Kind: "statement", DatasetID: "trend", Description: "年内首次亏损", Objects: lossObjects(), Group: "亏损", Priority: 1,
			When:     "pick({param:month.month}, {M1}, {M2}, {M3}) < 0 and range_min(1, {param:month.month} - 1, {M1}, {M2}, {M3}) >= 0",
			Keywords: []string{"年内首次亏损"}},
		{Kind: "statement", DatasetID: "profit", Description: "增亏且超目标：较目标增亏", Objects: lossObjects(), Group: "亏损", Priority: 2,
			When:     loss + " and {YL_TQ} < 0 and abs({YL_SJ}) > abs({YL_TQ}) and {YLJ_MB} < 0 and abs({YL_SJ}) > abs({YLJ_MB})",
			Keywords: []string{"较目标增亏"}, Values: []engine.StatementValue{{Label: "较目标增亏额", Expr: "abs({YL_SJ}) - abs({YLJ_MB})", Unit: "万", Red: true}}},
		{Kind: "statement", DatasetID: "profit", Description: "增亏", Objects: lossObjects(), Group: "亏损", Priority: 3,
			When:     loss + " and {YL_TQ} < 0 and abs({YL_SJ}) > abs({YL_TQ})",
			Keywords: []string{"增亏"}, Forbidden: []string{"较目标"}, Values: []engine.StatementValue{{Label: "增亏额", Expr: "abs({YL_SJ}) - abs({YL_TQ})", Unit: "万", Red: true}}},
		{Kind: "statement", DatasetID: "profit", Description: "减亏但仍超目标", Objects: lossObjects(), Group: "亏损", Priority: 4,
			When:     loss + " and {YL_TQ} < 0 and abs({YL_SJ}) < abs({YL_TQ}) and {YLJ_MB} < 0 and abs({YL_SJ}) > abs({YLJ_MB})",
			Keywords: []string{"减亏", "较目标增亏"},
			Values: []engine.StatementValue{{Label: "减亏比例", Expr: "(abs({YL_TQ}) - abs({YL_SJ})) / abs({YL_TQ}) * 100", Unit: "%"},
				{Label: "较目标增亏额", Expr: "abs({YL_SJ}) - abs({YLJ_MB})", Unit: "万", Red: true}}},
		{Kind: "statement", DatasetID: "profit", Description: "增亏（同期盈利）", Objects: lossObjects(), Group: "亏损", Priority: 5,
			When: loss + " and {YL_TQ} >= 0 and abs({YL_SJ}) > {YL_TQ}", Keywords: []string{"增亏", "同期盈利"}},
		{Kind: "statement", DatasetID: "profit", Description: "盈利不输出亏损文案", Objects: lossObjects(), Group: "亏损", Priority: 9,
			When: "{YL_SJ} >= 0", Expect: "absent", Keywords: []string{"增亏", "减亏", "首次亏损"}},
		{Kind: "statement", DatasetID: "profit", Description: "收入同比带正负号、当月利润", Objects: lossObjects(),
			Keywords: []string{"收入"}, Values: []engine.StatementValue{{Label: "收入同比", Expr: "{YL_TB}", Unit: "%", Signed: true},
				{Label: "当月利润", Expr: "abs({YL_SJ})", Unit: "万"}}},
		{Kind: "order", DatasetID: "profit", Description: "海尔海外→GEA→FPA→CANDY→Kwikot", Objects: lossObjects()},
		{Kind: "presence", DatasetID: "profit", Description: "对象行按实际存在输出", Objects: lossObjects()},
	}
}

// lossConclusion is a correct conclusion for the loss datasets.
func lossConclusion() []string {
	return []string{
		`<strong>海尔海外</strong>：收入+12%，当月亏损5980万（同期-5761万），<span style="color:#d93025;font-weight:bold">较目标增亏980万</span>`,
		`<strong>GEA</strong>：收入同增-1%，当月亏损6563万，较同期减亏6.24%，但<span class="badge critical">较目标增亏563万</span>`,
		`<strong>FPA</strong>：收入同增-19%，当月利润1200万`,
		`<strong>CANDY</strong>：收入同增+23%，当月亏损981万，年内首次亏损`,
	}
}

// lossScope returns the statement scope with the March analysis month.
func lossScope(ctx map[string]string) (*statementScope, []logicCardRef) {
	inputs := lossDatasets()
	sc := &statementScope{
		params:  []unitParameter{{Code: "month", Name: "分析月份", Value: "2026-03"}},
		ctx:     ctx,
		ctxDefs: []engine.StatementContextVar{{Name: "产业名称", Description: "当前产业的中文名称"}},
		inputs:  map[string]conclusionDatasetInput{},
	}
	ids := map[string]string{"profit": "d1", "trend": "d2"}
	for _, in := range inputs {
		sc.inputs[in.ID] = in
	}
	var statements []engine.StatementAssertion
	for i, st := range lossStatements() {
		st.Normalize()
		st.ID = "s" + string(rune('1'+i))
		st.DatasetID = ids[st.DatasetID]
		statements = append(statements, st)
	}
	return sc, []logicCardRef{{ID: "L1", Datasets: []string{"d1", "d2"}, Statements: statements, StatementSource: "polish"}}
}

// runLossCheck checks bullet items and returns failures by assertion id.
func runLossCheck(t *testing.T, items []string, ctx map[string]string) (map[string]string, map[string][]assertionResult) {
	t.Helper()
	sc, cards := lossScope(ctx)
	report := &topicConclusionReport{Title: "制冷快报", Sections: []topicConclusionBlock{{Heading: "海外产品组", Layout: "bullets", Items: items}}}
	results, failures, warnings := checkConclusionStatements(cards, sc, report)
	if len(warnings) > 0 {
		t.Fatalf("unexpected warnings: %+v", warnings)
	}
	out := map[string]string{}
	for _, f := range failures {
		out[f.Assertion] += f.Message + "\n"
	}
	return out, results
}

// TestStatementChecksAcceptCorrectConclusion: every branch is decided from
// the data and the correct wording passes, including figures shown in 万 and
// percent, signs, red runs and the industry the agent supplied as context.
func TestStatementChecksAcceptCorrectConclusion(t *testing.T) {
	failures, results := runLossCheck(t, lossConclusion(), map[string]string{"产业名称": "制冷"})
	if len(failures) > 0 {
		t.Fatalf("correct conclusion failed: %v", failures)
	}
	passed := map[string]bool{}
	for _, r := range results["L1"] {
		if r.Status != assertionPassed {
			t.Fatalf("unexpected result %+v", r)
		}
		passed[r.ID+"/"+r.Object] = true
	}
	// Branches: Haier s2, GEA s4, CANDY s1, FPA s6 (absent); signs s7 for all
	// four; Kwikot (热水器) is not part of 制冷 and is skipped.
	for _, want := range []string{"s2/海尔海外", "s4/GEA", "s1/CANDY", "s6/FPA", "s7/海尔海外", "s7/FPA", "s8/", "s9/"} {
		if !passed[want] {
			t.Fatalf("missing passed result %s in %v", want, passed)
		}
	}
	for key := range passed {
		if strings.HasSuffix(key, "Kwikot") || strings.HasPrefix(key, "s3/") || strings.HasPrefix(key, "s5/") {
			t.Fatalf("non-applicable branch was checked: %s", key)
		}
	}
}

// TestStatementChecksDetectInjectedErrors: each kind of mistake the rules
// forbid is caught by the assertion that covers it.
func TestStatementChecksDetectInjectedErrors(t *testing.T) {
	ctx := map[string]string{"产业名称": "制冷"}
	replace := func(i int, old, new string) []string {
		items := lossConclusion()
		items[i] = strings.Replace(items[i], old, new, 1)
		return items
	}
	cases := []struct {
		name  string
		items []string
		id    string
		want  string
	}{
		{"wrong formula", replace(0, "较目标增亏980万", "较目标增亏219万"), "s2", "应为 980万"},
		{"wrong branch", replace(0, "较目标增亏980万", "增亏219万"), "s2", "缺少「较目标增亏」"},
		{"wrong field", replace(0, "当月亏损5980万", "当月亏损5761万（同期-5761万）"), "s7", "当月利润应为 5980万"},
		{"missing red", replace(1, `<span class="badge critical">较目标增亏563万</span>`, "较目标增亏563万"), "s4", "须用红色字体"},
		{"missing sign", replace(0, "收入+12%", "收入12%"), "s7", "须带正负号"},
		{"wrong priority", replace(3, "年内首次亏损", "增亏981万（同期盈利）"), "s1", "缺少「年内首次亏损」"},
		{"loss wording on a profit", replace(2, "当月利润1200万", "当月利润1200万，增亏110万"), "s6", "不应输出"},
		{"extra Ferroli-like row", append(lossConclusion(), "Kwikot：当月亏损420万"), "s9", "本期数据中没有「Kwikot」"},
		{"missing object", append(lossConclusion()[:2:2], lossConclusion()[3]), "s9", "结论没有提到「FPA」"},
		{"wrong order", []string{lossConclusion()[1], lossConclusion()[0], lossConclusion()[2], lossConclusion()[3]}, "s8", "「海尔海外」排在「GEA」之后"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			failures, _ := runLossCheck(t, tc.items, ctx)
			if !strings.Contains(failures[tc.id], tc.want) {
				t.Fatalf("want %s failure containing %q, got %v", tc.id, tc.want, failures)
			}
		})
	}

	// Without the industry name the objects cannot be located: the agent is
	// told which context value to provide.
	failures, _ := runLossCheck(t, lossConclusion(), nil)
	if !strings.Contains(failures["s2"], "缺少上下文「产业名称」") || !strings.Contains(failures["s2"], "context") {
		t.Fatalf("missing context not reported: %v", failures)
	}
}

// TestStatementUnitsTablesAndTones checks table rows carry column labels and
// red detection covers colour names, hex, rgb and tone classes.
func TestStatementUnitsTablesAndTones(t *testing.T) {
	report := &topicConclusionReport{Sections: []topicConclusionBlock{{Heading: "完成率", Layout: "table",
		Columns: []string{"对象", "收入完成率"}, Rows: [][]string{{"海尔海外", `<span style="color:rgb(200,30,30)">仅78.4%</span>`}}}}}
	units := conclusionStatementUnits(report)
	if len(units) != 1 || string(units[0].text) != "对象：海尔海外；收入完成率：仅78.4%" || units[0].lead != len([]rune("对象：海尔海外")) {
		t.Fatalf("unexpected units: %q", string(units[0].text))
	}
	if !units[0].red[len(units[0].red)-1] || units[0].red[0] {
		t.Fatal("red flags not applied to the coloured run only")
	}
	for color, red := range map[string]bool{"#d93025": true, "#c00": true, "red": true, "crimson": true, "#137333": false, "#1a73e8": false, "orange": false} {
		if isRedColor(color) != red {
			t.Fatalf("isRedColor(%s) = %v", color, !red)
		}
	}
	if !redTag(`span class="badge below"`) || redTag(`span style="background-color:#d93025;color:#ffffff"`) {
		t.Fatal("redTag misreads classes or background colours")
	}
}

// TestSubmitGateRejectsWrongStatements runs the handler: a conclusion that
// breaks a statement is sent back with feedback naming the object and the
// expected figure, and the corrected one is accepted with results attached.
func TestSubmitGateRejectsWrongStatements(t *testing.T) {
	inputs := lossDatasets()
	statements := lossStatements()
	for i := range statements {
		statements[i].Normalize()
		statements[i].ID = "s" + string(rune('1'+i))
	}
	opt := engine.RuleOptimization{
		LogicCards:       []engine.RuleCard{{Title: "亏损判定", Instruction: "按优先级判定亏损", Statements: statements}},
		StatementContext: []engine.StatementContextVar{{Name: "产业名称", Description: "当前产业的中文名称"}},
	}
	job := &unitAnalysisJob{title: "制冷", design: "亏损快报", inputs: inputs, optimization: &opt,
		ids: map[string]string{"profit": "d1", "trend": "d2"}, params: []unitParameter{{Code: "month", Name: "分析月份", Value: "2026-03"}}}
	h := newRuleConfigMCPHandler(job)
	ctx := context.Background()

	unitCtx := h.call(ctx, "get_unit_context", json.RawMessage(`{}`)).StructuredContent.(body)
	polished := unitCtx["polishedRules"].(body)
	if polished["statementContext"] == nil || polished["logicCards"].([]body)[0]["statements"] == nil {
		t.Fatalf("context lacks statements: %+v", polished)
	}
	// The rule only constrains wording here: waive processing.
	if r := h.call(ctx, "verify_processing", json.RawMessage(`{"waivers":[{"ruleRef":"L1","reason":"只约束结论表述"}],"context":{"产业名称":"制冷"}}`)); r.IsError {
		t.Fatalf("verify failed: %+v", r.StructuredContent)
	}

	submit := func(items []string) mcpToolResult {
		raw, _ := json.Marshal(body{"title": "制冷快报", "sections": []body{{"heading": "海外产品组", "layout": "bullets", "items": items}}, "references": []body{}})
		return h.call(ctx, "submit_unit_conclusion", raw)
	}
	wrong := lossConclusion()
	wrong[0] = strings.Replace(wrong[0], "较目标增亏980万", "较目标增亏219万", 1)
	r := submit(wrong)
	if !r.IsError {
		t.Fatal("wrong statement accepted")
	}
	feedback := r.StructuredContent.(body)["feedback"].(string)
	if !strings.Contains(feedback, "结论表述与规则不符") || !strings.Contains(feedback, "海尔海外") || !strings.Contains(feedback, "980万") {
		t.Fatalf("feedback lacks object or expected figure: %s", feedback)
	}
	if r := submit(lossConclusion()); r.IsError {
		t.Fatalf("corrected conclusion rejected: %+v", r.StructuredContent)
	}
	report := h.acceptedReport()
	if report.Verification.Status != verificationPassed || len(report.Verification.Rules[0].Statements) == 0 || report.Verification.GateRejections != 1 {
		t.Fatalf("unexpected verification: %+v", report.Verification)
	}
}

// TestSanitizeRuleStatements binds datasets, normalizes field names in
// conditions and expressions, and drops statements with unknown fields or
// broken expressions.
func TestSanitizeRuleStatements(t *testing.T) {
	fields := map[string]optimizationDataset{"ds1": {Name: "利润", Fields: []optimizationField{
		{Field: "YLSJ", Label: "当月利润", SourceName: "YL_SJ", Type: "decimal"}, {Field: "ENTITYNAME", SourceName: "ENTITY_NAME", Type: "string"}}}}
	obj := []engine.StatementObject{{Name: "GEA", Conditions: []engine.AssertionCondition{{Field: "ENTITY_NAME", Op: "eq", Value: "GEA-{ctx:产业名称}"}}}}
	result := engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "亏损", Statements: []engine.StatementAssertion{
		{Kind: "statement", Description: "亏损额", Objects: obj, When: "{YL_SJ} < 0", Keywords: []string{"亏损"}, Values: []engine.StatementValue{{Expr: "abs({当月利润})", Unit: "万"}}},
		{Kind: "statement", Description: "未知字段", Objects: obj, When: "{NOPE} < 0", Keywords: []string{"亏损"}},
		{Kind: "statement", Description: "坏表达式", Objects: obj, When: "{YL_SJ} <", Keywords: []string{"亏损"}},
	}}}}
	result.DropInvalidStatements()
	if dropped := sanitizeRuleStatements(&result, fields); dropped != 2 {
		t.Fatalf("dropped %d, want 2", dropped)
	}
	st := result.LogicCards[0].Statements
	if len(st) != 1 || st[0].DatasetID != "ds1" || st[0].When != "{YLSJ} < 0" || st[0].Values[0].Expr != "abs({YLSJ})" ||
		st[0].Objects[0].Conditions[0].Field != "ENTITYNAME" || st[0].ID != "s1" || st[0].Expect != "present" {
		t.Fatalf("unexpected sanitized statement: %+v", st)
	}
}

// TestStatementLocatorAndAbsentMasking: a statement whose locator finds no
// object at all is reported rather than silently passed, and a broad
// forbidden word inside wording another applicable branch requires (「亏损」
// in 「当月亏损」) is not a violation.
func TestStatementLocatorAndAbsentMasking(t *testing.T) {
	sc, cards := lossScope(map[string]string{"产业名称": "制冷"})
	wrong := engine.StatementAssertion{ID: "s20", Kind: "statement", DatasetID: "d1", Description: "编码误作名称", Expect: "present",
		Objects:  []engine.StatementObject{{Name: "GEA", Conditions: []engine.AssertionCondition{{Field: "ENTITY_NAME", Op: "eq", Value: "GEA-BU0102"}}}},
		Keywords: []string{"收入"}}
	display := engine.StatementAssertion{ID: "s21", Kind: "statement", DatasetID: "d1", Description: "亏损时写当月亏损", Expect: "present",
		Objects: lossObjects()[:1], When: "{YL_SJ} < 0", Keywords: []string{"当月亏损"}}
	quiet := engine.StatementAssertion{ID: "s22", Kind: "statement", DatasetID: "d1", Description: "不输出亏损归因", Expect: "absent",
		Objects: lossObjects()[:1], When: "{YL_SJ} < 0", Keywords: []string{"亏损"}}
	cards[0].Statements = []engine.StatementAssertion{wrong, display, quiet}
	report := &topicConclusionReport{Sections: []topicConclusionBlock{{Heading: "海外", Layout: "bullets", Items: []string{"海尔海外：收入+12%，当月亏损5980万"}}}}
	results, failures, warnings := checkConclusionStatements(cards, sc, report)
	if len(failures) > 0 {
		t.Fatalf("masked wording reported: %+v", failures)
	}
	if len(warnings) != 1 || warnings[0].Assertion != "s20" || !strings.Contains(warnings[0].Message, "没有找到任何对象") {
		t.Fatalf("unlocatable statement not reported: %+v", warnings)
	}
	if len(results["L1"]) != 3 {
		t.Fatalf("unexpected results: %+v", results)
	}
	report.Sections[0].Items[0] += "，亏损扩大"
	if _, failures, _ := checkConclusionStatements(cards, sc, report); len(failures) != 1 || failures[0].Assertion != "s22" {
		t.Fatalf("unmasked forbidden word not reported: %+v", failures)
	}
}

// TestOrderFlagsObjectsWithoutData: an order assertion lists the rule's full
// roster, so an object of it that has no data this period (Kwikot in 制冷)
// but is given figures fails even without a presence assertion.
func TestOrderFlagsObjectsWithoutData(t *testing.T) {
	sc, cards := lossScope(map[string]string{"产业名称": "制冷"})
	var order []engine.StatementAssertion
	for _, st := range cards[0].Statements {
		if st.Kind == engine.StatementOrder {
			order = append(order, st)
		}
	}
	cards[0].Statements = order
	items := append(lossConclusion(), "Kwikot：当月亏损420万")
	_, failures, _ := checkConclusionStatements(cards, sc, &topicConclusionReport{Sections: []topicConclusionBlock{{Heading: "海外", Layout: "bullets", Items: items}}})
	if len(failures) != 1 || !strings.Contains(failures[0].Message, "本期数据中没有「Kwikot」") {
		t.Fatalf("phantom object not flagged by order: %+v", failures)
	}
	// A roster spanning datasets: the order statement sits on a dataset that
	// holds only the domestic row (d3); objects found in another dataset of
	// the analysis still exist this period and are not flagged.
	sc.inputs["d3"] = conclusionDatasetInput{ID: "d3", Name: "产业收入-国内", Columns: []engine.Column{{Field: "ENTITY_NAME", Type: "string"}},
		Rows: []body{{"ENTITY_NAME": "制冷"}}}
	for i := range cards[0].Statements {
		cards[0].Statements[i].DatasetID = "d3"
	}
	if _, failures, _ := checkConclusionStatements(cards, sc, &topicConclusionReport{Sections: []topicConclusionBlock{{Heading: "海外", Layout: "bullets", Items: lossConclusion()}}}); len(failures) > 0 {
		t.Fatalf("objects in another dataset flagged as missing: %+v", failures)
	}
	for i := range cards[0].Statements {
		cards[0].Statements[i].DatasetID = order[i].DatasetID
	}
	// Naming it without figures is fine.
	items[len(items)-1] = "制冷产业不涉及 Kwikot。"
	if _, failures, _ := checkConclusionStatements(cards, sc, &topicConclusionReport{Sections: []topicConclusionBlock{{Heading: "海外", Layout: "bullets", Items: items}}}); len(failures) > 0 {
		t.Fatalf("mention without figures flagged: %+v", failures)
	}
}

// TestStatementValueFromAnotherDataset: one statement about an object can
// show figures from two datasets; each value is computed on the object's row
// in its own dataset, and sanitization checks its fields there.
func TestStatementValueFromAnotherDataset(t *testing.T) {
	sc, cards := lossScope(map[string]string{"产业名称": "制冷"})
	st := engine.StatementAssertion{ID: "s30", Kind: "statement", DatasetID: "d2", Description: "趋势+利润", Expect: "present",
		Objects:  lossObjects()[:1],
		Keywords: []string{"当月亏损"},
		Values: []engine.StatementValue{{Label: "当月亏损", Expr: "abs({M3})", Unit: "万"},
			{Label: "收入同比", DatasetID: "d1", Expr: "{YL_TB}", Unit: "%", Signed: true}}}
	cards[0].Statements = []engine.StatementAssertion{st}
	report := func(text string) *topicConclusionReport {
		return &topicConclusionReport{Sections: []topicConclusionBlock{{Heading: "海外", Layout: "bullets", Items: []string{text}}}}
	}
	if _, failures, warnings := checkConclusionStatements(cards, sc, report("海尔海外：收入+12%，当月亏损5980万")); len(failures)+len(warnings) > 0 {
		t.Fatalf("cross-dataset value failed: %+v %+v", failures, warnings)
	}
	if _, failures, _ := checkConclusionStatements(cards, sc, report("海尔海外：收入+11%，当月亏损5980万")); len(failures) != 1 || !strings.Contains(failures[0].Message, "收入同比应为 +12%") && !strings.Contains(failures[0].Message, "收入同比应为 12%") {
		t.Fatalf("wrong cross-dataset value not caught: %+v", failures)
	}

	fields := map[string]optimizationDataset{
		"rev":    {Name: "收入", Fields: []optimizationField{{Field: "ENTITYNAME", Type: "string"}, {Field: "YLTB", Type: "decimal"}}},
		"profit": {Name: "利润", Fields: []optimizationField{{Field: "ENTITYNAME", Type: "string"}, {Field: "YLSJ", Type: "decimal"}}},
	}
	obj := []engine.StatementObject{{Name: "GEA", Conditions: []engine.AssertionCondition{{Field: "ENTITYNAME", Op: "eq", Value: "GEA-{ctx:产业名称}"}}}}
	result := engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "A0", Statements: []engine.StatementAssertion{
		{Kind: "statement", DatasetID: "rev", Description: "跨数据集", Objects: obj, Keywords: []string{"收入"},
			Values: []engine.StatementValue{{Expr: "{YLTB}", Unit: "%"}, {DatasetID: "profit", Expr: "{YLSJ}", Unit: "万"}}},
		{Kind: "statement", DatasetID: "rev", Description: "利润字段写进收入", Objects: obj, Keywords: []string{"收入"},
			Values: []engine.StatementValue{{Expr: "{YLSJ}", Unit: "万"}}},
	}}}}
	result.DropInvalidStatements()
	if dropped := sanitizeRuleStatements(&result, fields); dropped != 1 || len(result.LogicCards[0].Statements) != 1 || result.LogicCards[0].Statements[0].Values[1].DatasetID != "profit" {
		t.Fatalf("unexpected sanitize result: dropped=%d %+v", dropped, result.LogicCards[0].Statements)
	}
}

// TestRepairConditionField: a name written on the code column is moved to the
// one column that holds it; correct conditions, numbers, unresolved
// placeholders and ambiguous cases are left alone.
func TestRepairConditionField(t *testing.T) {
	in := conclusionDatasetInput{ID: "d1",
		Columns: []engine.Column{{Field: "ENTITY", Type: "string"}, {Field: "ENTITY_NAME", Type: "string"}, {Field: "ALIAS", Type: "string"}},
		Rows: []body{
			{"ENTITY": "HR0102", "ENTITY_NAME": "Haier-制冷", "ALIAS": "海尔"},
			{"ENTITY": "GE0102", "ENTITY_NAME": "GEA-制冷", "ALIAS": "GEA-制冷"},
		}}
	cases := []struct {
		cond engine.AssertionCondition
		want string
	}{
		{engine.AssertionCondition{Field: "ENTITY", Op: "eq", Value: "Haier-制冷"}, "ENTITY_NAME"},
		{engine.AssertionCondition{Field: "ENTITY", Op: "in", Value: []any{"Haier-制冷", "GEA-制冷"}}, "ENTITY_NAME"},
		{engine.AssertionCondition{Field: "ENTITY", Op: "eq", Value: "HR0102"}, "ENTITY"},
		{engine.AssertionCondition{Field: "ENTITY", Op: "eq", Value: "GEA-制冷"}, "ENTITY"}, // two columns hold it
		{engine.AssertionCondition{Field: "ENTITY", Op: "eq", Value: "Haier-{ctx:产业名称}"}, "ENTITY"},
		{engine.AssertionCondition{Field: "ENTITY", Op: "contains", Value: "Haier"}, "ENTITY"},
		{engine.AssertionCondition{Field: "ENTITY", Op: "eq", Value: "FPA-制冷"}, "ENTITY"},
	}
	for _, c := range cases {
		if got := repairConditionField(in, c.cond); got != c.want {
			t.Errorf("%+v: got %s, want %s", c.cond, got, c.want)
		}
	}
	// conditionFieldBySamples does the same at polish time from samples.
	ds := optimizationDataset{Fields: []optimizationField{
		{Field: "ENTITY", Type: "string", SampleValues: []string{"HR0102", "GE0102"}},
		{Field: "ENTITY_NAME", Type: "string", SampleValues: []string{"Haier-制冷", "GEA-洗涤"}},
	}}
	if got := conditionFieldBySamples(ds, "ENTITY", "in", []any{"Haier-{ctx:产业名称}", "GEA-{ctx:产业名称}"}); got != "ENTITY_NAME" {
		t.Errorf("sample repair: got %s", got)
	}
	if got := conditionFieldBySamples(ds, "ENTITY", "eq", "HR{param:x}"); got != "ENTITY" {
		t.Errorf("sample repair moved a matching code: got %s", got)
	}
}

func TestStatementLocatorNarrowedBySiblingLocator(t *testing.T) {
	// The trend table now carries the industry code on every row, and the
	// first-loss statement is located by it: four rows per object. The
	// profit statements of the same objects locate by ENTITY_NAME, which the
	// trend table also has, so the platform narrows to the object's own row.
	sc, cards := lossScope(map[string]string{"产业名称": "制冷"})
	trend := sc.inputs["d2"]
	trend.Columns = append(trend.Columns, engine.Column{Field: "PART_CODE", Type: "string"})
	for _, r := range trend.Rows {
		r["PART_CODE"] = "BU0102"
	}
	sc.inputs["d2"] = trend
	for i, o := range cards[0].Statements[0].Objects {
		o.Conditions = []engine.AssertionCondition{{Field: "PART_CODE", Op: "eq", Value: "BU0102"}}
		cards[0].Statements[0].Objects[i] = o
	}
	report := &topicConclusionReport{Title: "制冷快报", Sections: []topicConclusionBlock{{Heading: "海外产品组", Layout: "bullets", Items: lossConclusion()}}}
	results, failures, warnings := checkConclusionStatements(cards, sc, report)
	if len(failures) > 0 || len(warnings) > 0 {
		t.Fatalf("failures=%+v warnings=%+v", failures, warnings)
	}
	// CANDY's first loss was judged from its own trend row.
	judged := false
	for _, r := range results["L1"] {
		if r.ID == "s1" && r.Object == "CANDY" && r.Status == assertionPassed {
			judged = true
		}
	}
	if !judged {
		t.Fatalf("first-loss statement not judged: %+v", results["L1"])
	}
}

func TestStatementOrderSkipsSummarySentences(t *testing.T) {
	// A closing summary that names several objects does not count as an
	// object row out of order.
	items := append(lossConclusion(), "整体看，海尔海外与 GEA 亏损额均超目标，CANDY 首次转亏")
	if failures, _ := runLossCheck(t, items, map[string]string{"产业名称": "制冷"}); len(failures) > 0 {
		t.Fatalf("failures = %v", failures)
	}
	// A real object row out of order still fails, naming the sentence.
	items = append(lossConclusion()[1:], lossConclusion()[0])
	failures, _ := runLossCheck(t, items, map[string]string{"产业名称": "制冷"})
	if !strings.Contains(failures["s8"], "排在") || !strings.Contains(failures["s8"], "海尔海外：收入") {
		t.Fatalf("failures = %v", failures)
	}
}

func TestStatementCheckRejectsRuleInternalWording(t *testing.T) {
	sc, cards := lossScope(map[string]string{"产业名称": "制冷"})
	for _, extra := range []string{
		"国内当期利润为正，不输出亏损文案。",
		"海尔海外收入完成率95.2%，均在80%~100%区间，不输出完成率文案。",
		"CANDY利润完成率为-327%，按亏损判定口径输出归因文案。",
		"GEA利润完成率90.62%，处于区间内不作提示。",
	} {
		report := &topicConclusionReport{Title: "制冷快报", Sections: []topicConclusionBlock{
			{Heading: "海外产品组", Layout: "bullets", Items: lossConclusion()},
			{Heading: "说明", Layout: "bullets", Items: []string{extra}},
		}}
		_, failures, _ := checkConclusionStatements(cards, sc, report)
		if len(failures) != 1 || failures[0].Code != ruleWordingCode {
			t.Errorf("%q: failures = %+v", extra, failures)
		}
	}
	// Ordinary prose with 「输出」 is fine.
	report := &topicConclusionReport{Title: "制冷快报", Sections: []topicConclusionBlock{
		{Heading: "海外产品组", Layout: "bullets", Items: lossConclusion()},
		{Heading: "说明", Layout: "bullets", Items: []string{"制冷产品产量输出稳定，出口订单增加。"}},
	}}
	if _, failures, _ := checkConclusionStatements(cards, sc, report); len(failures) > 0 {
		t.Fatalf("plain prose rejected: %+v", failures)
	}
}

func TestPolishedPerObjectStatementsAreMerged(t *testing.T) {
	// The polisher wrote each completion-rate branch once per object; five
	// objects × three branches is 15 statements, plus order. Merged, the
	// three branches cover all five objects and CANDY is not cut off.
	objects := []string{"海尔海外", "GEA", "FPA", "CANDY", "Kwikot"}
	var statements []engine.StatementAssertion
	for _, name := range objects {
		obj := engine.StatementObject{Name: name, Conditions: []engine.AssertionCondition{{Field: "ENTITY_NAME", Op: "eq", Value: name}}}
		statements = append(statements,
			engine.StatementAssertion{Kind: "statement", DatasetID: "d1", Description: name + "利润完成率≤80%", Objects: []engine.StatementObject{obj},
				When: "{WCL} <= 80", Group: name + "利润完成率", Priority: 1, Keywords: []string{name + "利润完成率仅"},
				Values: []engine.StatementValue{{Label: name + "利润完成率", Expr: "{WCL}", Unit: "%"}}},
			engine.StatementAssertion{Kind: "statement", DatasetID: "d1", Description: name + "利润完成率≥100%", Objects: []engine.StatementObject{obj},
				When: "{WCL} >= 100", Group: name + "利润完成率", Priority: 2, Keywords: []string{"利润当月完成目标"}},
			engine.StatementAssertion{Kind: "statement", DatasetID: "d1", Description: name + "利润完成率在区间内不输出", Objects: []engine.StatementObject{obj},
				When: "{WCL} > 80 and {WCL} < 100", Group: name + "利润完成率", Priority: 3, Expect: "absent", Keywords: []string{"利润完成率仅", "利润当月完成目标"}})
	}
	statements = append(statements, engine.StatementAssertion{Kind: "order", DatasetID: "d1", Description: "顺序"})
	merged := engine.MergeObjectStatements(statements)
	if len(merged) != 4 {
		t.Fatalf("merged into %d statements: %+v", len(merged), merged)
	}
	first := merged[0]
	if len(first.Objects) != 5 || first.Group != "利润完成率" || first.Description != "利润完成率≤80%" || first.Values[0].Label != "利润完成率" ||
		strings.Join(first.Keywords, ",") != "利润完成率仅" {
		t.Fatalf("first = %+v", first)
	}
	// A branch that differs (another threshold) is not merged.
	statements[3].When = "{WCL} <= 70"
	if got := engine.MergeObjectStatements(statements); len(got) != 5 {
		t.Fatalf("different branches merged: %d", len(got))
	}
}

func TestStatementAboutRosterAbsentObjectIsNotWarned(t *testing.T) {
	// Kwikot is on the order roster but has no 制冷 row: a statement only
	// about it has nothing to check and is not reported as a bad locator.
	sc, cards := lossScope(map[string]string{"产业名称": "制冷"})
	kwikot := lossObjects()[4]
	only := engine.StatementAssertion{ID: "s20", Kind: "statement", DatasetID: "d1", Description: "Kwikot 行（仅热水器）", Objects: []engine.StatementObject{kwikot}, Keywords: []string{"收入"}}
	only.Normalize()
	cards[0].Statements = append(cards[0].Statements, only)
	report := &topicConclusionReport{Title: "制冷快报", Sections: []topicConclusionBlock{{Heading: "海外产品组", Layout: "bullets", Items: lossConclusion()}}}
	if _, failures, warnings := checkConclusionStatements(cards, sc, report); len(failures)+len(warnings) > 0 {
		t.Fatalf("failures=%+v warnings=%+v", failures, warnings)
	}
	// A wrong locator for an object the roster does find is still reported.
	wrong := only
	wrong.ID = "s21"
	wrong.Objects = []engine.StatementObject{{Name: "GEA", Conditions: []engine.AssertionCondition{{Field: "ENTITY_NAME", Op: "eq", Value: "GEA制冷"}}}}
	cards[0].Statements = append(cards[0].Statements, wrong)
	if _, _, warnings := checkConclusionStatements(cards, sc, report); len(warnings) != 1 || warnings[0].Assertion != "s21" {
		t.Fatalf("warnings = %+v", warnings)
	}
}

// lineScope is a production-line dataset whose rules talk about every line:
// the polisher writes one object (「{LINENAME}」 or 「产线」) located by the
// plant, which matches every line row.
func lineScope(name string) (*statementScope, []logicCardRef) {
	in := conclusionDatasetInput{ID: "d1", Columns: []engine.Column{
		{Field: "PLANTCODE", Type: "string"}, {Field: "LINECODE", Type: "string"},
		{Field: "LINENAME", Label: "产线名称", Type: "string"}, {Field: "PLANQTY", Type: "integer"}, {Field: "ACTUALQTY", Type: "integer"},
	}, Rows: []body{
		{"PLANTCODE": "P1", "LINECODE": "L11", "LINENAME": "总装一线", "PLANQTY": 50000, "ACTUALQTY": 48600},
		{"PLANTCODE": "P1", "LINECODE": "L12", "LINENAME": "总装二线", "PLANQTY": 40000, "ACTUALQTY": 37000},
		{"PLANTCODE": "P1", "LINECODE": "L13", "LINENAME": "钣金线", "PLANQTY": 30000, "ACTUALQTY": 30300},
	}}
	sc := &statementScope{params: []unitParameter{{Code: "plant", Value: "P1"}}, inputs: map[string]conclusionDatasetInput{"d1": in}}
	obj := []engine.StatementObject{{Name: name, Conditions: []engine.AssertionCondition{{Field: "PLANTCODE", Op: "eq", Value: "{param:plant}"}}}}
	statements := []engine.StatementAssertion{
		{ID: "s1", Kind: engine.StatementKind, DatasetID: "d1", Description: "达成率<95%输出未达成", Objects: obj,
			When: "{ACTUALQTY} / {PLANQTY} * 100 < 95", Group: "达成", Priority: 1, Expect: "present", Keywords: []string{"产量未达成"},
			Values: []engine.StatementValue{{Label: "达成率", Expr: "round({ACTUALQTY} / {PLANQTY} * 100, 2)", Unit: "%"}}},
		{ID: "s2", Kind: engine.StatementKind, DatasetID: "d1", Description: "达成率≥95%不输出", Objects: obj,
			When: "{ACTUALQTY} / {PLANQTY} * 100 >= 95", Group: "达成", Priority: 2, Expect: "absent", Keywords: []string{"产量未达成"}},
	}
	return sc, []logicCardRef{{ID: "L1", Datasets: []string{"d1"}, Statements: statements, StatementSource: "polish"}}
}

func TestStatementObjectStandsForEveryMatchedRow(t *testing.T) {
	for _, name := range []string{"{LINENAME}", "{line_name}", "产线", "{NO_SUCH_FIELD}"} {
		t.Run(name, func(t *testing.T) {
			sc, cards := lineScope(name)
			report := func(items ...string) *topicConclusionReport {
				return &topicConclusionReport{Sections: []topicConclusionBlock{{Heading: "产线", Layout: "bullets", Items: items}}}
			}
			// Correct: only 总装二线 (92.50%) is flagged.
			results, failures, warnings := checkConclusionStatements(cards, sc, report(
				"总装一线产量达成率97.20%。", "总装二线产量达成率92.50%，产量未达成。", "钣金线产量达成率101.00%。"))
			if name == "{NO_SUCH_FIELD}" {
				// An unknown placeholder cannot name the rows: unchecked, not passed.
				if len(warnings) == 0 {
					t.Fatalf("expected unchecked warnings, results=%+v", results)
				}
				return
			}
			if len(failures) > 0 || len(warnings) > 0 {
				t.Fatalf("failures=%+v warnings=%+v", failures, warnings)
			}
			objects := map[string]bool{}
			for _, r := range results["L1"] {
				objects[r.Object] = true
			}
			if !objects["总装一线"] || !objects["总装二线"] || !objects["钣金线"] {
				t.Fatalf("objects=%v", objects)
			}
			// Wrong value for 总装二线 and a branch written for 钣金线.
			_, failures, _ = checkConclusionStatements(cards, sc, report(
				"总装一线产量达成率97.20%。", "总装二线产量达成率92.40%，产量未达成。", "钣金线产量达成率101.00%，产量未达成。"))
			text := fmt.Sprint(failures)
			if len(failures) != 2 || !strings.Contains(text, "总装二线") || !strings.Contains(text, "钣金线") {
				t.Fatalf("failures=%+v", failures)
			}
		})
	}
}

func TestStatementObjectRowsSharingANameAreGrouped(t *testing.T) {
	// Store attributes repeat on each category row: a statement on them is
	// checked once per store; one on sales (which differ per row and need a
	// total) is reported as unchecked, not judged on a single row.
	in := conclusionDatasetInput{ID: "d1", Columns: []engine.Column{
		{Field: "STORENAME", Type: "string"}, {Field: "CATEGORY", Type: "string"},
		{Field: "SAMESTOREFLAG", Type: "string"}, {Field: "SALESAMT", Type: "decimal"},
	}, Rows: []body{
		{"STORENAME": "南京店", "CATEGORY": "生鲜", "SAMESTOREFLAG": "N", "SALESAMT": 100},
		{"STORENAME": "南京店", "CATEGORY": "食品", "SAMESTOREFLAG": "N", "SALESAMT": 200},
		{"STORENAME": "上海店", "CATEGORY": "生鲜", "SAMESTOREFLAG": "Y", "SALESAMT": 300},
		{"STORENAME": "上海店", "CATEGORY": "食品", "SAMESTOREFLAG": "Y", "SALESAMT": 400},
	}}
	sc := &statementScope{inputs: map[string]conclusionDatasetInput{"d1": in}}
	obj := []engine.StatementObject{{Name: "{STORENAME}"}}
	cards := []logicCardRef{{ID: "L1", Datasets: []string{"d1"}, StatementSource: "polish", Statements: []engine.StatementAssertion{
		{ID: "s1", Kind: engine.StatementKind, DatasetID: "d1", Description: "新店不考核", Objects: obj,
			When: "{SAMESTOREFLAG} = 'N'", Group: "新店", Priority: 1, Expect: "present", Keywords: []string{"新店"}},
		{ID: "s2", Kind: engine.StatementKind, DatasetID: "d1", Description: "销售额", Objects: obj,
			Group: "销售", Priority: 1, Expect: "present", Values: []engine.StatementValue{{Label: "销售额", Expr: "{SALESAMT}"}}},
	}}}
	report := &topicConclusionReport{Sections: []topicConclusionBlock{{Heading: "门店", Layout: "bullets",
		Items: []string{"南京店为新店，本月不考核，销售额300元。", "上海店销售额700元。"}}}}
	results, failures, warnings := checkConclusionStatements(cards, sc, report)
	if len(failures) > 0 {
		t.Fatalf("failures=%+v", failures)
	}
	judged := map[string]string{}
	for _, r := range results["L1"] {
		judged[r.ID+"/"+r.Object] = r.Status
	}
	if judged["s1/南京店"] != assertionPassed {
		t.Fatalf("new-store statement not judged per store: %+v", results["L1"])
	}
	if len(warnings) != 2 || !strings.Contains(fmt.Sprint(warnings), "按对象汇总") {
		t.Fatalf("warnings=%+v", warnings)
	}
}

// regionScope is store sales by category: a region and a store each span
// several rows, and the floor area repeats on each of a store's rows.
func regionScope(statements ...engine.StatementAssertion) (*statementScope, []logicCardRef) {
	in := conclusionDatasetInput{ID: "d1", Columns: []engine.Column{
		{Field: "REGION", Type: "string"}, {Field: "STORECODE", Type: "string"}, {Field: "CATEGORY", Type: "string"},
		{Field: "STOREAREA", Type: "integer"}, {Field: "SALESAMT", Type: "decimal"}, {Field: "COSTAMT", Type: "decimal"},
	}, Rows: []body{
		{"REGION": "华东", "STORECODE": "S1", "CATEGORY": "生鲜", "STOREAREA": 1000, "SALESAMT": 600, "COSTAMT": 500},
		{"REGION": "华东", "STORECODE": "S1", "CATEGORY": "食品", "STOREAREA": 1000, "SALESAMT": 400, "COSTAMT": 330},
		{"REGION": "华东", "STORECODE": "S2", "CATEGORY": "生鲜", "STOREAREA": 500, "SALESAMT": 1000, "COSTAMT": 800},
		{"REGION": "华北", "STORECODE": "S3", "CATEGORY": "生鲜", "STOREAREA": 800, "SALESAMT": 1000, "COSTAMT": 850},
	}}
	sc := &statementScope{inputs: map[string]conclusionDatasetInput{"d1": in}}
	for i := range statements {
		statements[i].Kind, statements[i].DatasetID = engine.StatementKind, "d1"
		statements[i].ID = "s" + string(rune('1'+i))
	}
	return sc, []logicCardRef{{ID: "L1", Datasets: []string{"d1"}, Statements: statements, StatementSource: "polish"}}
}

func TestStatementObjectAggregatesOverItsRows(t *testing.T) {
	// 华东 margin = (2000-1630)/2000 = 18.50%, 华北 = 15.00% (< 18: 偏低).
	margin := "round((sum({SALESAMT}) - sum({COSTAMT})) / sum({SALESAMT}) * 100, 2)"
	low := func(objs []engine.StatementObject) []engine.StatementAssertion {
		return []engine.StatementAssertion{
			{Description: "毛利率偏低", Objects: objs, When: margin + " < 18", Group: "毛利", Priority: 1, Keywords: []string{"毛利率偏低"},
				Values: []engine.StatementValue{{Label: "毛利率", Expr: margin, Unit: "%"}}},
			{Description: "毛利率正常", Objects: objs, Group: "毛利", Priority: 2, Expect: engine.StatementAbsent, Keywords: []string{"毛利率偏低"}},
		}
	}
	report := func(items ...string) *topicConclusionReport {
		return &topicConclusionReport{Sections: []topicConclusionBlock{{Heading: "大区", Layout: "bullets", Items: items}}}
	}
	good := report("华东毛利率18.50%。", "华北毛利率15.00%，毛利率偏低。")
	bad := report("华东毛利率18.50%，毛利率偏低。", "华北毛利率15.10%，毛利率偏低。")
	for name, objs := range map[string][]engine.StatementObject{
		// A template over every row, grouped by region …
		"template": {{Name: "{REGION}"}},
		// … and named regions, each located by its own condition.
		"named": {
			{Name: "华东", Conditions: []engine.AssertionCondition{{Field: "REGION", Op: "eq", Value: "华东"}}},
			{Name: "华北", Conditions: []engine.AssertionCondition{{Field: "REGION", Op: "eq", Value: "华北"}}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			sc, cards := regionScope(low(objs)...)
			results, failures, warnings := checkConclusionStatements(cards, sc, good)
			if len(failures) > 0 || len(warnings) > 0 {
				t.Fatalf("failures=%+v warnings=%+v", failures, warnings)
			}
			judged := map[string]bool{}
			for _, r := range results["L1"] {
				judged[r.Object] = true
			}
			if !judged["华东"] || !judged["华北"] {
				t.Fatalf("results=%+v", results["L1"])
			}
			_, failures, _ = checkConclusionStatements(cards, sc, bad)
			if text := fmt.Sprint(failures); len(failures) != 2 || !strings.Contains(text, "华东") || !strings.Contains(text, "华北") {
				t.Fatalf("failures=%+v", failures)
			}
		})
	}
	// Floor area counts once per store: 华东 sales per m² = 2000 / 1500.
	sc, cards := regionScope(engine.StatementAssertion{Description: "坪效", Objects: []engine.StatementObject{{Name: "{REGION}"}}, Group: "坪效", Priority: 1,
		Values: []engine.StatementValue{{Label: "坪效", Expr: "round(sum({SALESAMT}) / sum_once({STORECODE}, {STOREAREA}), 2)"}}})
	_, failures, warnings := checkConclusionStatements(cards, sc, report("华东坪效1.33。", "华北坪效1.25。"))
	if len(failures) > 0 || len(warnings) > 0 {
		t.Fatalf("failures=%+v warnings=%+v", failures, warnings)
	}
}

func TestObjectAggregatesOnlyInStatements(t *testing.T) {
	resolve := func(name string) (string, bool) { return name, true }
	if _, _, err := compileMCPExpr("sum({A})", resolve); err == nil {
		t.Fatal("derive expressions must not take object aggregates")
	}
	if _, _, err := compileStatementExpr("sum(sum({A}))", resolve); err == nil {
		t.Fatal("nested aggregates must be rejected")
	}
	node, _, err := compileStatementExpr("sum({A}) / count() + avg({A}) - min_of({A}) + max_of({A})", resolve)
	if err != nil {
		t.Fatal(err)
	}
	// Rows 2, 4, empty: sum 6 / count 3 + avg 3 - min 2 + max 4 = 7.
	v, ok := node.eval(groupedRow([]body{{"A": 2}, {"A": 4}, {"A": nil}}))
	if !ok || v.RatString() != "7" {
		t.Fatalf("got %v %v", v, ok)
	}
}

func TestStatementMedianNthLastAndTimeComparison(t *testing.T) {
	resolve := func(n string) (string, bool) { return n, true }
	// Rows out of period order: nth_last orders by P, so the latest period
	// is 2026-11 (rate 87) and the streak 95 > 93 > 90 > 87 holds.
	rows := []body{
		{"P": "2026-10", "R": json.Number("90")}, {"P": "2026-08", "R": json.Number("95")},
		{"P": "2026-11", "R": json.Number("87")}, {"P": "2026-09", "R": json.Number("93")},
	}
	streak := "nth_last(1, {P}, {R}) < nth_last(2, {P}, {R}) and nth_last(2, {P}, {R}) < nth_last(3, {P}, {R}) and nth_last(3, {P}, {R}) < nth_last(4, {P}, {R})"
	node, _, err := compileStatementExpr(streak, resolve)
	if err != nil {
		t.Fatal(err)
	}
	if !mcpExprHolds(node.eval(groupedRow(rows))) {
		t.Fatal("streak should hold")
	}
	rows[3]["R"] = json.Number("89") // 2026-09 below 2026-10: broken
	if mcpExprHolds(node.eval(groupedRow(rows))) {
		t.Fatal("broken streak must not hold")
	}
	// Beyond the rows: null, so the condition does not hold.
	if far, _, _ := compileStatementExpr("nth_last(5, {P}, {R}) > 0", resolve); mcpExprHolds(far.eval(groupedRow(rows))) {
		t.Fatal("nth_last past the first row must be null")
	}
	for _, bad := range []string{"nth_last(0, {P}, {R})", "nth_last({P}, {R})", "nth_last(1, 2, {R})"} {
		if _, _, err := compileStatementExpr(bad, resolve); err == nil {
			t.Fatalf("%s must be rejected", bad)
		}
	}
	// Median: odd and even counts, nulls skipped.
	med, _, _ := compileStatementExpr("median({R})", resolve)
	if v, ok := med.eval(groupedRow([]body{{"R": 3}, {"R": 1}, {"R": nil}, {"R": 2}})); !ok || v.RatString() != "2" {
		t.Fatalf("median odd = %v", v)
	}
	if v, ok := med.eval(groupedRow([]body{{"R": 4}, {"R": 1}, {"R": 2}, {"R": 3}})); !ok || v.RatString() != "5/2" {
		t.Fatalf("median even = %v", v)
	}
	// Two timestamp fields compare by instant; count on-time rows.
	ontime, _, _ := compileStatementExpr("sum({D} <= {PR})", resolve)
	orders := []body{
		{"D": "2026-11-03 08:00:00", "PR": "2026-11-03 09:00:00"}, {"D": "2026-11-04 10:00:00", "PR": "2026-11-03 09:00:00"},
		{"D": "2026-11-05 09:00:00", "PR": "2026-11-05 09:00:00"}, {"D": nil, "PR": "2026-11-05 09:00:00"},
	}
	if v, ok := ontime.eval(groupedRow(orders)); !ok || v.RatString() != "2" {
		t.Fatalf("on-time count = %v %v", v, ok)
	}
	// Dataset-wide aggregates: a hub's median against the network median.
	hubs := []body{{"H": "北", "X": 3}, {"H": "北", "X": 3.2}, {"H": "南", "X": 2}, {"H": "南", "X": 2.2}, {"H": "西", "X": 2.4}}
	high, _, err := compileStatementExpr("median({X}) > 1.2 * all_median({X})", resolve)
	if err != nil {
		t.Fatal(err)
	}
	north := withAllRows(groupedRow(hubs[:2]), hubs) // 3.1 > 1.2 * 2.4
	south := withAllRows(groupedRow(hubs[2:4]), hubs)
	if !mcpExprHolds(high.eval(north)) || mcpExprHolds(high.eval(south)) {
		t.Fatal("all_median comparison wrong")
	}
	if c, _, _ := compileStatementExpr("all_count()", resolve); func() bool { v, ok := c.eval(north); return !ok || v.RatString() != "5" }() {
		t.Fatal("all_count wrong")
	}
	// Without the dataset the value is unknown, never the object's own.
	if _, ok := high.eval(groupedRow(hubs[:2])); ok {
		t.Fatal("all_median without dataset rows must be null")
	}
	if hubs[0][mcpAllRowsKey] != nil {
		t.Fatal("withAllRows must not modify source rows")
	}
}

func TestStatementReferencesAnotherDataset(t *testing.T) {
	// Sales are per category row in d1, targets per store in d2: a store's
	// completion compares its total sales with its own target, found by the
	// store code both datasets share (the amount columns are not keys).
	sc, cards := regionScope(
		engine.StatementAssertion{Description: "未达标", Objects: []engine.StatementObject{{Name: "{STORECODE}"}}, Group: "完成", Priority: 1,
			When: "sum({SALESAMT}) / {d2:TARGETAMT} * 100 < 90", Keywords: []string{"未达标"},
			Values: []engine.StatementValue{{Label: "完成率", Expr: "round(sum({SALESAMT}) / {d2:TARGETAMT} * 100, 2)", Unit: "%"}}},
		engine.StatementAssertion{Description: "达标", Objects: []engine.StatementObject{{Name: "{STORECODE}"}}, Group: "完成", Priority: 2,
			Expect: engine.StatementAbsent, Keywords: []string{"未达标"}},
	)
	sc.inputs["d2"] = conclusionDatasetInput{ID: "d2", Columns: []engine.Column{
		{Field: "STORE_CODE", Type: "string"}, {Field: "CATEGORY", Type: "string"}, {Field: "SALESAMT", Type: "decimal"}, {Field: "TARGETAMT", Type: "decimal"},
	}, Rows: []body{
		// CATEGORY means something else here: it must not be taken as a key.
		{"STORE_CODE": "S1", "CATEGORY": "全部", "SALESAMT": 1, "TARGETAMT": 1200},
		{"STORE_CODE": "S2", "CATEGORY": "全部", "SALESAMT": 1, "TARGETAMT": 1000},
		{"STORE_CODE": "S3", "CATEGORY": "全部", "SALESAMT": 1, "TARGETAMT": 1000},
	}}
	cards[0].Datasets = []string{"d1", "d2"}
	report := func(items ...string) *topicConclusionReport {
		return &topicConclusionReport{Sections: []topicConclusionBlock{{Heading: "门店", Layout: "bullets", Items: items}}}
	}
	results, failures, warnings := checkConclusionStatements(cards, sc, report("S1完成率83.33%，未达标。", "S2完成率100%。", "S3完成率100%。"))
	if len(failures) > 0 || len(warnings) > 0 {
		t.Fatalf("failures=%+v warnings=%+v", failures, warnings)
	}
	if len(results["L1"]) != 3 {
		t.Fatalf("results=%+v", results["L1"])
	}
	_, failures, _ = checkConclusionStatements(cards, sc, report("S1完成率83.33%。", "S2完成率100%，未达标。", "S3完成率100%。"))
	if text := fmt.Sprint(failures); len(failures) != 2 || !strings.Contains(text, "S1") || !strings.Contains(text, "S2") {
		t.Fatalf("failures=%+v", failures)
	}
}

func TestSanitizeKeepsReferencesToAnotherDataset(t *testing.T) {
	fields := map[string]optimizationDataset{
		"sales":  {Name: "销售", Fields: []optimizationField{{Field: "SALESAMT", Label: "销售额", Type: "decimal"}, {Field: "STORENAME", Type: "string"}}},
		"target": {Name: "目标", Fields: []optimizationField{{Field: "TARGETAMT", Label: "目标额", Type: "decimal"}}},
	}
	st := func(when string) engine.StatementAssertion {
		return engine.StatementAssertion{Kind: "statement", DatasetID: "sales", Description: "完成率", Objects: []engine.StatementObject{{Name: "{STORENAME}"}},
			When: when, Keywords: []string{"未达标"}}
	}
	result := engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "完成", Statements: []engine.StatementAssertion{
		st("sum({销售额}) / {target:目标额} < 0.9"), st("{target:NOPE} > 0"), st("{other:TARGETAMT} > 0"),
	}}}}
	result.DropInvalidStatements()
	if dropped := sanitizeRuleStatements(&result, fields); dropped != 2 {
		t.Fatalf("dropped %d, want 2", dropped)
	}
	if got := result.LogicCards[0].Statements[0].When; got != "sum({SALESAMT}) / {target:TARGETAMT} < 0.9" {
		t.Fatalf("when = %q", got)
	}
}

func TestSanitizeDropsGroupsShadowedByAnUnconditionalBranch(t *testing.T) {
	fields := map[string]optimizationDataset{"ds1": {Name: "销售", Fields: []optimizationField{
		{Field: "SALESAMT", Type: "decimal"}, {Field: "GROSSPROFIT", Type: "decimal"}, {Field: "REGION", Type: "string"}}}}
	obj := []engine.StatementObject{{Name: "{REGION}"}}
	margin := "sum({GROSSPROFIT}) / sum({SALESAMT}) * 100"
	result := engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "毛利", Statements: []engine.StatementAssertion{
		// The 偏低 branch lost its condition: it would shadow the absent one.
		{Kind: "statement", Description: "偏低", Objects: obj, Group: "毛利", Priority: 1, Keywords: []string{"毛利率偏低"}},
		{Kind: "statement", Description: "正常", Objects: obj, When: margin + " >= 18", Group: "毛利", Priority: 2, Expect: "absent", Keywords: []string{"毛利率偏低"}},
		// A catch-all as the last branch is fine.
		{Kind: "statement", Description: "超额", Objects: obj, When: margin + " >= 30", Group: "高毛利", Priority: 1, Keywords: []string{"高毛利"}},
		{Kind: "statement", Description: "其余", Objects: obj, Group: "高毛利", Priority: 2, Expect: "absent", Keywords: []string{"高毛利"}},
	}}}}
	result.DropInvalidStatements()
	if dropped := sanitizeRuleStatements(&result, fields); dropped != 2 {
		t.Fatalf("dropped %d, want 2", dropped)
	}
	st := result.LogicCards[0].Statements
	if len(st) != 2 || st[0].Group != "高毛利" || st[0].ID != "s1" || st[1].ID != "s2" {
		t.Fatalf("kept %+v", st)
	}
}

func TestSanitizeDropsTotalsOfRatiosAndAverages(t *testing.T) {
	fields := map[string]optimizationDataset{"ds1": {Name: "科室", Fields: []optimizationField{
		{Field: "DRUGREVENUE", Label: "药品收入", Type: "decimal"}, {Field: "AVGLOS", Label: "平均住院日", Type: "decimal"}}}}
	total := func(result, source string) engine.RuleAssertion {
		return engine.RuleAssertion{Kind: engine.AssertionTotal, DatasetID: "ds1", Description: result, ResultField: result, SourceField: source, Metric: "sum"}
	}
	result := engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "科室", Assertions: []engine.RuleAssertion{
		total("药品收入合计", "DRUGREVENUE"), total("药占比", "DRUGREVENUE"), total("住院日合计", "AVGLOS"), total("bed_usage_rate", "DRUGREVENUE"),
	}}}}
	if dropped := sanitizeRuleAssertions(&result, fields); dropped != 3 {
		t.Fatalf("dropped %d, want 3: %+v", dropped, result.LogicCards[0].Assertions)
	}
	if a := result.LogicCards[0].Assertions; len(a) != 1 || a[0].ResultField != "药品收入合计" {
		t.Fatalf("kept %+v", a)
	}
}

func TestForeignRefToOwnDatasetBecomesPlainField(t *testing.T) {
	h := newRuleConfigMCPHandler(&unitAnalysisJob{ids: map[string]string{"ds_rev": "d1", "ds_profit": "d2"}})
	if got := h.mapForeignRefs("{ds_profit:YLSJ} - {ds_rev:SR}", "d2"); got != "{YLSJ} - {d1:SR}" {
		t.Fatalf("got %q", got)
	}
	if got := h.mapForeignRefs("{ds_profit:YLSJ}", "d1"); got != "{d2:YLSJ}" {
		t.Fatalf("got %q", got)
	}
}

func TestStatementAbsentCheckStopsAtTheObjectsSentence(t *testing.T) {
	// 钣金线 met its plan; the next sentence of the same line talks about
	// other lines without naming them and must not count against it — but a
	// second sentence that names 钣金线 again still does.
	sc, cards := lineScope("{LINENAME}")
	report := func(items ...string) *topicConclusionReport {
		return &topicConclusionReport{Sections: []topicConclusionBlock{{Heading: "产线", Layout: "bullets", Items: items}}}
	}
	_, failures, _ := checkConclusionStatements(cards, sc, report(
		"总装一线产量达成率97.20%。", "总装二线产量达成率92.50%，产量未达成。",
		"钣金线产量达成率101.00%，表现最好。产量未达成的产线集中在总装车间。"))
	if len(failures) > 0 {
		t.Fatalf("failures=%+v", failures)
	}
	_, failures, _ = checkConclusionStatements(cards, sc, report(
		"总装一线产量达成率97.20%。", "总装二线产量达成率92.50%，产量未达成。",
		"钣金线产量达成率101.00%。钣金线产量未达成。"))
	if len(failures) != 1 {
		t.Fatalf("failures=%+v", failures)
	}
}

// TestStatementMaxStreak checks the longest-run aggregates on the energy
// scene's 西城站 loads (capacity 120, heavy at >= 80%): two 3-hour runs,
// 10–12 and 14–16, so the earliest wins; rows arrive out of hour order.
func TestStatementMaxStreak(t *testing.T) {
	resolve := func(n string) (string, bool) { return n, true }
	loads := map[int]int{9: 92, 10: 96, 11: 100, 12: 97, 13: 90, 14: 98, 15: 99, 16: 100, 17: 94}
	var rows []body
	for _, h := range []int{16, 9, 12, 14, 10, 17, 13, 11, 15} {
		rows = append(rows, body{"H": json.Number(strconv.Itoa(h)), "L": json.Number(strconv.Itoa(loads[h])), "C": json.Number("120")})
	}
	cond := "{L} / {C} * 100 >= 80"
	for expr, want := range map[string]string{
		"max_streak({H}, " + cond + ")":   "3",
		"streak_start({H}, " + cond + ")": "10",
		"streak_end({H}, " + cond + ")":   "12",
	} {
		node, _, err := compileStatementExpr(expr, resolve)
		if err != nil {
			t.Fatal(expr, err)
		}
		if v, ok := node.eval(groupedRow(rows)); !ok || v.RatString() != want {
			t.Fatalf("%s = %v %v, want %s", expr, v, ok, want)
		}
	}
	// No qualifying row: the length is 0 and the start is empty.
	none := "{L} > 1000"
	if n, _, _ := compileStatementExpr("max_streak({H}, "+none+") == 0", resolve); !mcpExprHolds(n.eval(groupedRow(rows))) {
		t.Fatal("no run must have length 0")
	}
	if n, _, _ := compileStatementExpr("streak_start({H}, "+none+") >= 0", resolve); mcpExprHolds(n.eval(groupedRow(rows))) {
		t.Fatal("no run must have an empty start")
	}
	for _, bad := range []string{"max_streak(" + cond + ")", "max_streak({H})"} {
		if _, _, err := compileStatementExpr(bad, resolve); err == nil {
			t.Fatalf("%s must not compile", bad)
		}
	}
}

// classScope is the education scene's 一班: three subject rows per student,
// 杨帆 absent from English; totals 张伟 275, 刘洋 275, 王芳 255, 黄敏 255,
// 李娜 200, 陈静 183, 赵磊 176. Top three with shared ranks (1, 1, 3, 3),
// students with a missing subject excluded, is 张伟 刘洋 王芳 黄敏.
func classScope() (*statementScope, []logicCardRef) {
	scores := []struct {
		name string
		s    [3]any
	}{
		{"张伟", [3]any{92, 95, 88}}, {"王芳", [3]any{85, 90, 80}}, {"李娜", [3]any{78, 40, 82}}, {"刘洋", [3]any{88, 92, 95}},
		{"陈静", [3]any{60, 58, 65}}, {"杨帆", [3]any{72, 85, nil}}, {"赵磊", [3]any{55, 62, 59}}, {"黄敏", [3]any{90, 84, 81}},
	}
	in := conclusionDatasetInput{ID: "d1", Columns: []engine.Column{
		{Field: "CLASSNAME", Type: "string"}, {Field: "STUDENTNAME", Type: "string"}, {Field: "SUBJECT", Type: "string"}, {Field: "SCORE", Type: "decimal"},
	}}
	for _, st := range scores {
		for i, subj := range []string{"语文", "数学", "英语"} {
			in.Rows = append(in.Rows, body{"CLASSNAME": "一班", "STUDENTNAME": st.name, "SUBJECT": subj, "SCORE": st.s[i]})
		}
	}
	sc := &statementScope{inputs: map[string]conclusionDatasetInput{"d1": in}}
	obj := []engine.StatementObject{{Name: "{STUDENTNAME}", Conditions: []engine.AssertionCondition{{Field: "CLASSNAME", Op: "eq", Value: "一班"}}}}
	rank := "rank_desc(sum({SCORE}), {CLASSNAME}, count({SCORE}) == 3)"
	statements := []engine.StatementAssertion{
		{ID: "s1", Kind: engine.StatementKind, DatasetID: "d1", Description: "前三名（并列同名次）列出", Objects: obj,
			When: rank + " <= 3", Group: "前三", Priority: 1, Expect: "present", Keywords: []string{"前三名"}},
		{ID: "s2", Kind: engine.StatementKind, DatasetID: "d1", Description: "其余不列入前三", Objects: obj,
			When: rank + " > 3", Group: "前三", Priority: 2, Expect: "absent", Keywords: []string{"前三名"}},
	}
	return sc, []logicCardRef{{ID: "L3", Datasets: []string{"d1"}, Statements: statements, StatementSource: "polish"}}
}

// TestStatementRankSharesTiesAmongObjects checks rank_desc end to end: the
// row_number reading that drops 黄敏 (tied third) fails, listing a student
// outside the top three fails, the competition-rank list passes, and 杨帆
// (a missing subject) takes no part either way.
func TestStatementRankSharesTiesAmongObjects(t *testing.T) {
	sc, cards := classScope()
	report := func(line string) *topicConclusionReport {
		return &topicConclusionReport{Sections: []topicConclusionBlock{{Heading: "各班总分前三名", Layout: "bullets", Items: []string{line}}}}
	}
	_, failures, warnings := checkConclusionStatements(cards, sc, report("一班前三名：张伟（275分）、刘洋（275分）、王芳（255分）、黄敏（255分）。"))
	if len(failures) > 0 || len(warnings) > 0 {
		t.Fatalf("correct list: failures=%+v warnings=%+v", failures, warnings)
	}
	_, failures, _ = checkConclusionStatements(cards, sc, report("一班前三名：刘洋（275分）、张伟（275分）、王芳（255分）。"))
	if len(failures) != 1 || !strings.Contains(failures[0].Message, "黄敏") {
		t.Fatalf("dropped tie: failures=%+v", failures)
	}
	_, failures, _ = checkConclusionStatements(cards, sc, report("一班前三名：张伟、刘洋、王芳、黄敏、李娜。"))
	if len(failures) != 1 || !strings.Contains(failures[0].Message, "李娜") {
		t.Fatalf("extra student: failures=%+v", failures)
	}
	// Expression level: ranks and the excluded student.
	resolve := func(n string) (string, bool) { return n, true }
	node, _, err := compileStatementExpr("rank_desc(sum({SCORE}), {CLASSNAME}, count({SCORE}) == 3)", resolve)
	if err != nil {
		t.Fatal(err)
	}
	in := sc.inputs["d1"]
	byName := map[string][]body{}
	var order []string
	for _, r := range in.Rows {
		n := r["STUDENTNAME"].(string)
		if byName[n] == nil {
			order = append(order, n)
		}
		byName[n] = append(byName[n], r)
	}
	var peers [][]body
	for _, n := range order {
		peers = append(peers, byName[n])
	}
	for name, want := range map[string]string{"张伟": "1", "刘洋": "1", "王芳": "3", "黄敏": "3", "李娜": "5", "赵磊": "7"} {
		if v, ok := node.eval(withPeers(groupedRow(byName[name]), peers)); !ok || v.RatString() != want {
			t.Fatalf("%s rank %v %v, want %s", name, v, ok, want)
		}
	}
	if _, ok := node.eval(withPeers(groupedRow(byName["杨帆"]), peers)); ok {
		t.Fatal("a student with a missing subject has no rank")
	}
	for _, bad := range []string{"rank_desc()", "rank_desc(sum({SCORE}), {CLASSNAME}, 1, 2)", "sum(rank_desc({SCORE}))"} {
		if _, _, err := compileStatementExpr(bad, resolve); err == nil {
			t.Fatalf("%s must not compile", bad)
		}
	}
}

// TestStatementListLeadIn checks the list lead-in: an object listed under
// 「产量未达成的产线：」 is described by it (钣金线 listed there fails), but a
// colon closed off by a semicolon or a lead-in naming another object hands
// nothing on.
func TestStatementListLeadIn(t *testing.T) {
	sc, cards := lineScope("{LINENAME}")
	report := func(items ...string) *topicConclusionReport {
		return &topicConclusionReport{Sections: []topicConclusionBlock{{Heading: "产线", Layout: "bullets", Items: items}}}
	}
	ok := []string{
		"产量未达成的产线：总装二线（达成率92.50%）。总装一线达成率97.20%，钣金线达成率101.00%。",
		"总装二线产量未达成：达成率92.50%；钣金线：达成率101.00%；总装一线：达成率97.20%。",
	}
	for _, line := range ok {
		if _, failures, _ := checkConclusionStatements(cards, sc, report(line)); len(failures) > 0 {
			t.Fatalf("%s: failures=%+v", line, failures)
		}
	}
	_, failures, _ := checkConclusionStatements(cards, sc, report("产量未达成的产线：总装二线（92.50%）、钣金线（101.00%）。总装一线达成率97.20%。"))
	if len(failures) != 1 || !strings.Contains(failures[0].Message, "钣金线") {
		t.Fatalf("listed under the lead-in: failures=%+v", failures)
	}
}

// TestStatementRankInTable checks a ranking written as a table: the heading
// 「各班总分前三名」 says why every student in it is listed, so 李娜 (rank 5)
// in the third-place column fails and the correct table passes.
func TestStatementRankInTable(t *testing.T) {
	sc, cards := classScope()
	table := func(third string) *topicConclusionReport {
		return &topicConclusionReport{Sections: []topicConclusionBlock{{Heading: "各班总分前三名", Layout: "table",
			Columns: []string{"班级", "第 1 名", "第 2 名", "第 3 名"},
			Rows:    [][]string{{"一班", "刘洋 275 分、张伟 275 分（并列第 1）", "—", third}}}}}
	}
	if _, failures, warnings := checkConclusionStatements(cards, sc, table("王芳 255 分、黄敏 255 分（并列第 3）")); len(failures) > 0 || len(warnings) > 0 {
		t.Fatalf("correct table: failures=%+v warnings=%+v", failures, warnings)
	}
	_, failures, _ := checkConclusionStatements(cards, sc, table("王芳 255 分、黄敏 255 分、李娜 200 分"))
	if len(failures) != 1 || !strings.Contains(failures[0].Message, "李娜") {
		t.Fatalf("李娜 listed: failures=%+v", failures)
	}
}

// TestStatementPlanUpgradeAcrossPeriods checks the expression the polisher
// is shown for 「套餐等级高于上月」: ordinal levels through if(), the two
// periods through nth_last, and count() == 2 for customers present in both.
func TestStatementPlanUpgradeAcrossPeriods(t *testing.T) {
	resolve := func(n string) (string, bool) { return n, true }
	level := `if({PLAN} == "企业版", 3, if({PLAN} == "专业版", 2, 1))`
	expr := "count() == 2 and nth_last(1, {P}, " + level + ") > nth_last(2, {P}, " + level + ")"
	node, _, err := compileStatementExpr(expr, resolve)
	if err != nil {
		t.Fatal(err)
	}
	rows := func(prev, cur string) []body {
		var out []body
		if cur != "" {
			out = append(out, body{"P": "2026-11", "PLAN": cur})
		}
		if prev != "" {
			out = append(out, body{"P": "2026-10", "PLAN": prev})
		}
		return out
	}
	for _, c := range []struct {
		prev, cur string
		want      bool
	}{{"专业版", "企业版", true}, {"基础版", "专业版", true}, {"企业版", "专业版", false}, {"基础版", "基础版", false}, {"", "企业版", false}} {
		if got := mcpExprHolds(node.eval(groupedRow(rows(c.prev, c.cur)))); got != c.want {
			t.Errorf("%s→%s: %v, want %v", c.prev, c.cur, got, c.want)
		}
	}
}

// TestStatementValuesReadHoursAndRanks checks that a statement value may be
// an hour or a rank: 「18时至21时」 answers 起始小时 18 and 结束小时 21,
// while the figure ledger still treats them as wording.
func TestStatementValuesReadHoursAndRanks(t *testing.T) {
	got := map[float64]bool{}
	for _, n := range extractStatementNumbers("东郊站连续重载4小时（18时至21时），排第3名，2026-11-20") {
		got[n.value] = true
	}
	for _, want := range []float64{4, 18, 21, 3} {
		if !got[want] {
			t.Errorf("missing %v in %v", want, got)
		}
	}
	if got[2026] || got[20] {
		t.Errorf("date parts read as values: %v", got)
	}
	for _, n := range extractNumbers("18时至21时，第3名", false) {
		t.Errorf("ledger reads %v", n.value)
	}
}

func TestStatementCheckHonorsCardRowAssertions(t *testing.T) {
	// Card L3 excludes CANCELLED rows via rows_match (orderStatus == SETTLED).
	// Even if statement s1's object locator only specifies regionName == 华南大区,
	// statement evaluation must inherit L3's row assertions so the CANCELLED
	// 2025-10 row (profit 18) is excluded and YoY profit drop is -20.00% ((48-60)/60),
	// not -38.46% ((48-78)/78).
	d1 := conclusionDatasetInput{
		ID:   "d1",
		Name: "实绩",
		Columns: []engine.Column{
			{Field: "periodYm", Type: "string"},
			{Field: "regionName", Type: "string"},
			{Field: "orderStatus", Type: "string"},
			{Field: "profitWan", Type: "decimal"},
		},
		Rows: []body{
			{"periodYm": "2026-10", "regionName": "华南大区", "orderStatus": "SETTLED", "profitWan": "48"},
			{"periodYm": "2025-10", "regionName": "华南大区", "orderStatus": "SETTLED", "profitWan": "60"},
			{"periodYm": "2025-10", "regionName": "华南大区", "orderStatus": "CANCELLED", "profitWan": "18"},
		},
	}
	cards := []logicCardRef{{
		ID:       "L3",
		Datasets: []string{"d1"},
		Assertions: []engine.RuleAssertion{{
			ID: "a1", Kind: engine.AssertionRowsMatch, DatasetID: "d1",
			Conditions: []engine.AssertionCondition{{Field: "orderStatus", Op: "eq", Value: "SETTLED"}},
		}},
		Statements: []engine.StatementAssertion{{
			ID: "s1", Kind: engine.StatementKind, DatasetID: "d1", Expect: "present",
			Objects:  []engine.StatementObject{{Name: "华南大区", Conditions: []engine.AssertionCondition{{Field: "regionName", Op: "eq", Value: "华南大区"}}}},
			When:     `(sum(if({periodYm} == "2026-10", {profitWan}, 0)) - sum(if({periodYm} == "2025-10", {profitWan}, 0))) / abs(sum(if({periodYm} == "2025-10", {profitWan}, 0))) * 100 <= 0`,
			Keywords: []string{"增收不增利"},
			Values: []engine.StatementValue{{
				Label: "利润同比下滑幅度",
				Expr:  `(sum(if({periodYm} == "2026-10", {profitWan}, 0)) - sum(if({periodYm} == "2025-10", {profitWan}, 0))) / abs(sum(if({periodYm} == "2025-10", {profitWan}, 0))) * 100`,
				Unit:  "%",
				Red:   true,
			}},
		}},
	}}
	sc := &statementScope{inputs: map[string]conclusionDatasetInput{"d1": d1}}
	rep := &topicConclusionReport{Sections: []topicConclusionBlock{{
		Heading: "分级", Layout: "bullets",
		Items: []string{`华南大区：利润同比下滑幅度 <span style="color:#c62828">-20.00%</span>，判定为增收不增利。`},
	}}}
	if _, failures, warnings := checkConclusionStatements(cards, sc, rep); len(failures) > 0 || len(warnings) > 0 {
		t.Fatalf("expected 0 failures and 0 warnings with card row filter inherited, got failures=%+v warnings=%+v", failures, warnings)
	}
}

