package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

func TestBudgetStyleCompilesApplicableCompleteRules(t *testing.T) {
	for _, instruction := range []string{
		"金额和百分比保留两位小数。达标用绿色，未达标用红色。",
		"金额和百分比均保留两位小数。达标用绿色，未达标用红色。",
		"未达成的指标标红色，达成的标绿色",
		"未达标 标红; 达标标绿. 金额及百分比保留2位小数.",
		"未达标显示为红色；金额与百分比保留两位小数，达标标注为绿色",
		"负差额及其达成率用红色，达标渠道的差额和达成率用绿色。金额和百分比按实际数值保留两位小数，指标名称用中文。",
	} {
		if !knownBudgetStyle(instruction) {
			t.Fatal(instruction)
		}
	}
	profile := &budgetProfile{actual: "actual", budget: "budget", channel: "channel", period: "period"}
	columns := []engine.Column{{FieldID: "a", Field: "actual", Type: "decimal"}, {FieldID: "b", Field: "budget", Type: "decimal"}, {FieldID: "c", Field: "channel", Type: "string"}, {FieldID: "p", Field: "period", Type: "date"}}
	rule := engine.AgentRule{RuleID: "style", Enabled: true, Instruction: "未达标标红，达标标绿。", RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"sales"}}}
	logic := engine.AgentRule{RuleID: "budget", Enabled: true, Instruction: channelBudgetInstruction + "。 月度额外展示渠道达成率走势。"}
	cfg := engine.Config{Datasets: []engine.Dataset{{DatasetID: "sales"}, {DatasetID: "other"}}, AgentStyleRules: []engine.AgentRule{rule}, AgentLogicRules: []engine.AgentRule{logic}}
	for _, monthly := range []bool{false, true} {
		profile.columns.Monthly = monthly
		plan, err := compileDatasetPlan(cfg, "sales", columns, engine.Table{}, profile)
		if err != nil || plan.Budget == nil || !plan.Budget.GapColors || len(plan.Budget.Views) < 4 || slices.Contains(plan.Budget.Views, "trend") != monthly {
			t.Fatalf("monthly=%v: %+v %v", monthly, plan, err)
		}
	}
	plan, err := compileDatasetPlan(cfg, "other", columns, engine.Table{}, profile)
	if err != nil || plan.Budget.GapColors || configuredBudgetColors(cfg.AgentStyleRules, "other") {
		t.Fatalf("style escaped scope: %+v %v", plan, err)
	}
	// Without a verifiable budget profile the style rule cannot be checked. It is
	// recorded and skipped instead of blocking the release.
	unverified, err := compileDatasetPlan(cfg, "sales", columns, engine.Table{}, nil)
	if err != nil || unverified == nil || len(unverified.Gaps) == 0 {
		t.Fatalf("budget styling without a profile: %+v %v", unverified, err)
	}
	if !slices.ContainsFunc(unverified.Gaps, func(gap capabilityGap) bool { return gap.Kind == gapKindStyle }) {
		t.Fatalf("style gap not recorded: %+v", unverified.Gaps)
	}
	for _, invalid := range []string{"达标标绿；低于八成才标红", "达标标绿，未达标用红色，额外突出甲渠道", "未达标标绿，达标标红", "达标标绿", "达标标绿，未达标标红；保留三位小数"} {
		cfg.AgentStyleRules[0].Instruction = invalid
		plan, err := compileDatasetPlan(cfg, "sales", columns, engine.Table{}, profile)
		if err != nil {
			t.Fatalf("%s blocked compilation: %v", invalid, err)
		}
		if len(plan.Gaps) == 0 {
			t.Fatalf("%s did not record a capability gap", invalid)
		}
	}
}

func TestHistoricalBudgetColorSurvivesPiAndOracleOnlyPaths(t *testing.T) {
	var pkg publishedRulePackage
	if err := json.Unmarshal([]byte(`{"contract":"oracle-budget-v1","scripts":[{"datasetId":"old","gapColors":true},{"datasetId":"plain","gapColors":false}]}`), &pkg); err != nil {
		t.Fatal(err)
	}
	rate := "7500"
	group := dbconnection.BudgetAggregate{Rows: 2, Actual: "150", Budget: "200", Gap: "-50", Attainment: &rate}
	for _, id := range []string{"old", "plain"} {
		script := pkg.script(id)
		if script.Plan != nil {
			t.Fatal("fixture must be a legacy package")
		}
		input := &budgetScriptDataset{ID: id, Name: id, expected: []dbconnection.BudgetAggregate{group}, frozenGapColors: &script.GapColors}
		verified := presentBudgetDataset(input, []string{"overview"}, !script.GapColors)
		if verified.GapColors != script.GapColors {
			t.Fatal("calculation narration overrode released style")
		}
		effect := oracleOnlyBudgetPreview("经营", []*budgetScriptDataset{input}).Verification
		if effect.ScriptSHA256 != "" || effect.Datasets[0].GapColors != script.GapColors {
			t.Fatal("incorrect Oracle-only verification", effect)
		}
		report, unitErr, topicErr := new(Server).addTopicPreviewConclusions(t.Context(), "经营", effect, serviceSkillDesign{})
		if report != nil || topicErr != nil || !recoverablePiFailure(unitErr) {
			t.Fatal("unexpected no-design Pi-down response", report, unitErr, topicErr)
		}
		item := effect.Datasets[0].Conclusions[0]
		parts, ok := item["summaryParts"].([]conclusionPart)
		if ok != script.GapColors || ok && (partsText(parts) != item["summary"] || !slices.ContainsFunc(parts, func(p conclusionPart) bool { return p.Text == "75.00%" && p.Tone == "below" })) {
			t.Fatal(item)
		}
		if !ok {
			continue
		}
		sections, _ := topicPreviewConclusionInputs(effect)
		summary := collectTopicConclusionInput("汇总", sections).verifiedSummary("经营")
		cell := summary.StyledText["/sections/0/rows/0/4"]
		if len(cell) != 1 || cell[0].Text != "-0.50" || cell[0].Tone != "below" {
			t.Fatal(summary)
		}
	}
}

func TestTopicRichTextStylesEachVerifiedFieldAndEvidence(t *testing.T) {
	evidence := map[string]topicConclusionEvidence{
		"r1": {ID: "r1", Values: map[string]string{"budgetGap": "0.00", "netRevenue": "0.00", "budgetStatus": "已达标"}, tones: map[string]string{"budgetGap": "met", "budgetStatus": "met"}},
		"r2": {ID: "r2", Values: map[string]string{"budgetGap": "-1.23", "attainmentRate": "不适用"}, tones: map[string]string{"budgetGap": "below"}},
	}
	report := topicConclusionReport{Title: "经营", Sections: []topicConclusionBlock{
		{Heading: "达成", Layout: "bullets", Items: []string{"净收入{{r1.netRevenue}}，差额{{r1.budgetGap}}，{{r1.budgetStatus}}；其他差额{{r2.budgetGap}}"}},
		{Heading: "总览", Layout: "table", Columns: []string{"差额", "达成率"}, Rows: [][]string{{"{{r2.budgetGap}}", "{{r2.attainmentRate}}"}}},
	}}
	if !report.resolve(evidence) {
		t.Fatal("valid evidence rejected")
	}
	parts := report.StyledText["/sections/0/items/0"]
	if partsText(parts) != report.Sections[0].Items[0] || !strings.Contains(partsText(parts), "0.00") {
		t.Fatal(parts)
	}
	var tones []string
	for _, p := range parts {
		if p.Field != "" {
			tones = append(tones, p.EvidenceID+"."+p.Field+"="+p.Tone)
		}
	}
	if !slices.Equal(tones, []string{"r1.netRevenue=", "r1.budgetGap=met", "r1.budgetStatus=met", "r2.budgetGap=below"}) || len(report.StyledText["/sections/1/rows/0/0"]) != 1 || report.StyledText["/sections/1/rows/0/1"] != nil {
		t.Fatal(report.StyledText)
	}
	forged := topicConclusionReport{Title: "标题", Sections: []topicConclusionBlock{{Heading: "摘要", Layout: "bullets", Items: []string{"{{r1.budgetGap}}"}}}, StyledText: map[string][]conclusionPart{"/title": {{Text: "标题", Tone: "met"}}}}
	if forged.resolve(evidence) {
		t.Fatal("accepted Pi-authored coloring")
	}
}

func TestBudgetTrendUsesBothObservations(t *testing.T) {
	firstRate, secondRate := "9000", "10000"
	group := body{"kind": "attainmentTrend", "direction": "up", "evidence": []dbconnection.BudgetAggregate{
		{Period: "一期", Channel: "线上", Gap: "-10", Attainment: &firstRate}, {Period: "二期", Channel: "线上", Gap: "0", Attainment: &secondRate},
	}}
	parts := budgetObservation(group, true)["summaryParts"].([]conclusionPart)
	var got []string
	for _, p := range parts {
		if p.Tone != "" {
			got = append(got, p.Text+"="+p.Tone)
		}
	}
	if !slices.Equal(got, []string{"90.00%=below", "100.00%=met"}) {
		t.Fatal(got)
	}
}

func TestNativeStylesFlowThroughBothConclusionAndTopicPreview(t *testing.T) {
	field := planField{ID: "amount-id", Alias: "amount", Type: "decimal"}
	plan := &datasetExecutionPlan{Contract: rowPlanContract, Fields: []planField{field}, Native: &nativePlan{Style: []engine.Rule{{RuleID: "color", Enabled: true, Action: engine.Action{Type: "setCellStyle", FieldID: field.ID}}}}}
	sample := effectSample{Result: engine.Result{Columns: []engine.Column{{FieldID: field.ID, Field: field.Alias, Type: field.Type}}, Rows: []engine.Row{
		{Data: map[string]any{"amount": "-1"}, Hits: []engine.Hit{{RuleID: "color"}}, Style: engine.RowStyle{Cells: map[string]engine.Highlight{"amount": {Highlight: "critical"}}}}, {Data: map[string]any{"amount": "0"}},
	}}}
	out, err := plan.rowOutput(sample.Result, "结果", "test", outputConclusions)
	if err != nil {
		t.Fatal(err)
	}
	conclusions := out["conclusions"].([]body)
	if conclusions[0]["style"].(engine.RowStyle).Cells["amount"].Highlight != "critical" || conclusions[1]["style"] != nil {
		t.Fatal(conclusions)
	}
	if err := sample.applyPlan(plan); err != nil {
		t.Fatal(err)
	}
	if sample.Rows[0].Style.Cells["amount"].Highlight != "critical" || len(sample.Rows[1].Style.Cells) != 0 {
		t.Fatal(sample.Rows)
	}
}

func TestBudgetPublishRejectsScriptThatChangesRequestedStyleOrViews(t *testing.T) {
	var calculated budgetScriptDisplay
	const source = "fixture"
	pi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct{ Dataset budgetScriptDataset }
		if json.NewDecoder(r.Body).Decode(&input) != nil {
			t.Error("invalid execute-package call")
			return
		}
		got := calculated
		got.ID = input.Dataset.ID
		got.Groups = referenceBudgetFixture(input.Dataset.Rows)
		_ = json.NewEncoder(w).Encode(budgetScriptResult{ScriptSHA256: scriptDigest(source), Datasets: []budgetScriptDisplay{got}})
	}))
	defer pi.Close()
	server := new(Server)
	if err := server.ConfigurePiAgent(pi.URL, "test"); err != nil {
		t.Fatal(err)
	}
	views := []string{"overview", "periods", "channels", "largestGaps"}
	rows := []budgetScriptRow{{Period: "2026-11", Channel: "直营", Actual: "90", Budget: "100"}}
	spec := publishedRuleScript{Grain: "month", Plan: &datasetExecutionPlan{Budget: &budgetPresentation{GapColors: true, Views: views}}, packageSource: packageSource{DatasetID: "sales"}}
	inputs := []packageReleaseInput{{spec: spec, input: &budgetScriptDataset{ID: "sales", Grain: "month", Rows: rows, expected: referenceBudgetFixture(rows)}}}
	sources := []packageSource{{DatasetID: "sales", Source: source}}
	for _, wrong := range []budgetScriptDisplay{{Views: views, GapColors: false}, {Views: []string{"channels", "overview"}, GapColors: true}} {
		calculated = wrong
		pkg, feedback, err := server.validateGeneratedPackage(t.Context(), inputs, sources)
		if err == nil || pkg != nil || !strings.Contains(feedback, "presentation") {
			t.Fatal("unverified display contract was accepted", pkg, feedback, err)
		}
	}
	calculated = budgetScriptDisplay{Views: views, GapColors: true}
	pkg, feedback, err := server.validateGeneratedPackage(t.Context(), inputs, sources)
	if err != nil || !pkg.script("sales").GapColors || !slices.Equal(pkg.script("sales").Views, views) {
		t.Fatal("verified presentation failed", pkg, feedback, err)
	}
}
