package platform

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// closedTicketCard is a logic rule "按区域统计已结案工单（不含华北）的金额" with
// the assertions the polisher would derive from it.
func closedTicketCard() engine.RuleCard {
	return engine.RuleCard{
		Title:         "已结案工单按区域汇总",
		Instruction:   "只统计已结案工单，排除华北，按区域汇总金额",
		SourceRuleIDs: []string{"r1"},
		Assertions: []engine.RuleAssertion{
			{ID: "a1", Kind: engine.AssertionRowsMatch, DatasetID: "tickets", Description: "只含已结案工单",
				Conditions: []engine.AssertionCondition{{Field: "status", Op: "eq", Value: "closed"}}},
			{ID: "a2", Kind: engine.AssertionRowsExclude, DatasetID: "tickets", Description: "不含华北",
				Conditions: []engine.AssertionCondition{{Field: "region", Op: "eq", Value: "华北"}}},
			{ID: "a3", Kind: engine.AssertionCovers, DatasetID: "tickets", Description: "已结案且非华北的工单全部纳入",
				Conditions: []engine.AssertionCondition{{Field: "status", Op: "eq", Value: "closed"}, {Field: "region", Op: "ne", Value: "华北"}}},
			{ID: "a4", Kind: engine.AssertionTotal, DatasetID: "tickets", Description: "金额合计与源数据一致",
				Conditions:  []engine.AssertionCondition{{Field: "status", Op: "eq", Value: "closed"}, {Field: "region", Op: "ne", Value: "华北"}},
				ResultField: "金额合计", SourceField: "amount"},
		},
	}
}

// verificationJob returns a unit job over ticketDataset with one logic card.
func verificationJob(card engine.RuleCard) *unitAnalysisJob {
	opt := engine.RuleOptimization{LogicCards: []engine.RuleCard{card}, StyleCards: []engine.RuleCard{}, Changes: []string{}, Conflicts: []engine.RuleConflict{}}
	return &unitAnalysisJob{
		title:        "工单分析",
		optimization: &opt,
		inputs:       []conclusionDatasetInput{ticketDataset()},
		ids:          map[string]string{"tickets": "d1"},
	}
}

// process runs process_dataset through the handler and fails the test on error.
func process(t *testing.T, h *ruleConfigMCPHandler, args mcpProcessDatasetArgs) body {
	t.Helper()
	raw, _ := json.Marshal(args)
	res := h.call(context.Background(), "process_dataset", raw)
	if res.IsError {
		t.Fatalf("process_dataset failed: %+v", res.StructuredContent)
	}
	return res.StructuredContent.(body)
}

func verify(t *testing.T, h *ruleConfigMCPHandler, raw string) body {
	t.Helper()
	res := h.call(context.Background(), "verify_processing", json.RawMessage(raw))
	if res.IsError {
		t.Fatalf("verify_processing failed: %+v", res.StructuredContent)
	}
	return res.StructuredContent.(body)
}

// correctSteps implement the closed-ticket rule correctly.
func correctSteps() []mcpProcessStep {
	return []mcpProcessStep{
		{Op: "filter", RuleRef: "L1", Conditions: []mcpDatasetFilter{{Field: "status", Op: "eq", Value: "closed"}, {Field: "region", Op: "ne", Value: "华北"}}},
		{Op: "aggregate", RuleRef: "L1", GroupBy: []string{"region"}, Metrics: []mcpDatasetMetric{{Alias: "金额合计", Op: "sum", Field: "amount"}}},
	}
}

func failureCodes(report body) []string {
	var codes []string
	for _, f := range report["failures"].([]verificationIssue) {
		codes = append(codes, f.Code+":"+f.Assertion)
	}
	return codes
}

func TestVerifyProcessingPassesCorrectProcessing(t *testing.T) {
	h := newRuleConfigMCPHandler(verificationJob(closedTicketCard()))
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: correctSteps()})
	report := verify(t, h, `{}`)
	if report["status"] != verificationPassed {
		t.Fatalf("want passed, got %v failures=%+v warnings=%+v", report["status"], report["failures"], report["warnings"])
	}
	rules := report["rules"].([]ruleVerification)
	if len(rules) != 1 || rules[0].Level != "polish" || len(rules[0].Assertions) != 4 {
		t.Fatalf("unexpected rule summary: %+v", rules)
	}
	for _, a := range rules[0].Assertions {
		if a.Status != assertionPassed {
			t.Fatalf("assertion %s: %s %s", a.ID, a.Status, a.Detail)
		}
	}
}

// Each injected processing error must be caught by the assertion that guards it.
func TestVerifyProcessingCatchesInjectedErrors(t *testing.T) {
	cases := []struct {
		name  string
		steps []mcpProcessStep
		want  []string
	}{
		{
			name: "condition reversed",
			steps: []mcpProcessStep{
				{Op: "filter", RuleRef: "L1", Conditions: []mcpDatasetFilter{{Field: "status", Op: "ne", Value: "closed"}}},
				{Op: "aggregate", RuleRef: "L1", GroupBy: []string{"region"}, Metrics: []mcpDatasetMetric{{Alias: "金额合计", Op: "sum", Field: "amount"}}},
			},
			want: []string{"ASSERTION_FAILED:a1", "ASSERTION_FAILED:a3", "ASSERTION_FAILED:a4"},
		},
		{
			name: "exclusion missed",
			steps: []mcpProcessStep{
				{Op: "filter", RuleRef: "L1", Conditions: []mcpDatasetFilter{{Field: "status", Op: "eq", Value: "closed"}}},
				{Op: "aggregate", RuleRef: "L1", GroupBy: []string{"region"}, Metrics: []mcpDatasetMetric{{Alias: "金额合计", Op: "sum", Field: "amount"}}},
			},
			want: []string{"ASSERTION_FAILED:a2", "ASSERTION_FAILED:a4"},
		},
		{
			name: "wrong field summed",
			steps: []mcpProcessStep{
				{Op: "filter", RuleRef: "L1", Conditions: []mcpDatasetFilter{{Field: "status", Op: "eq", Value: "closed"}, {Field: "region", Op: "ne", Value: "华北"}}},
				{Op: "aggregate", RuleRef: "L1", GroupBy: []string{"region"}, Metrics: []mcpDatasetMetric{{Alias: "金额合计", Op: "sum", Field: "target"}}},
			},
			want: []string{"ASSERTION_FAILED:a4"},
		},
		{
			name: "rows dropped",
			steps: []mcpProcessStep{
				{Op: "filter", RuleRef: "L1", Conditions: []mcpDatasetFilter{{Field: "status", Op: "eq", Value: "closed"}, {Field: "region", Op: "eq", Value: "华东"}}},
				{Op: "aggregate", RuleRef: "L1", GroupBy: []string{"region"}, Metrics: []mcpDatasetMetric{{Alias: "金额合计", Op: "sum", Field: "amount"}}},
			},
			// 规则没有写明只看华东，筛选值同时判为写死。
			want: []string{"ASSERTION_FAILED:a3", "ASSERTION_FAILED:a4", "FILTER_VALUE_PINNED:"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newRuleConfigMCPHandler(verificationJob(closedTicketCard()))
			process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: tc.steps})
			report := verify(t, h, `{}`)
			got := failureCodes(report)
			if report["status"] != verificationFailed || strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("failures = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestVerifyProcessingUnifiedChecksWaiversAndReplacement(t *testing.T) {
	h := newRuleConfigMCPHandler(verificationJob(closedTicketCard()))

	// Nothing processed: the rule is not implemented.
	if codes := failureCodes(verify(t, h, `{}`)); len(codes) != 1 || codes[0] != "RULE_NOT_IMPLEMENTED:" {
		t.Fatalf("want RULE_NOT_IMPLEMENTED, got %v", codes)
	}

	// An unknown ruleRef fails; a wrong implementation fails its assertions.
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: []mcpProcessStep{{Op: "sort", RuleRef: "L9", OrderBy: []mcpDatasetOrder{{Field: "amount"}}}}})
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: []mcpProcessStep{{Op: "filter", RuleRef: "L1", Conditions: []mcpDatasetFilter{{Field: "status", Op: "eq", Value: "closed"}}}}})
	codes := failureCodes(verify(t, h, `{}`))
	if !strings.Contains(strings.Join(codes, ","), "RULE_REF_UNKNOWN") || !strings.Contains(strings.Join(codes, ","), "ASSERTION_FAILED:a2") {
		t.Fatalf("want unknown ref and a2 failures, got %v", codes)
	}

	// Replacing both datasets with correct processing clears every failure.
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Replaces: "p1", Steps: []mcpProcessStep{{Op: "sort", OrderBy: []mcpDatasetOrder{{Field: "amount"}}}}})
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Replaces: "p2", Steps: correctSteps()})
	if report := verify(t, h, `{}`); report["status"] != verificationPassed {
		t.Fatalf("want passed after replacement, got %v %v", report["status"], failureCodes(report))
	}
	if h.processed[1].SupersededBy != "p4" {
		t.Fatalf("p2 should be superseded by p4, got %q", h.processed[1].SupersededBy)
	}

	// A limited result is still checked for completeness against the rows kept
	// before the limit; its totals cannot be.
	h2 := newRuleConfigMCPHandler(verificationJob(closedTicketCard()))
	process(t, h2, mcpProcessDatasetArgs{Dataset: "d1", Steps: append(correctSteps(), mcpProcessStep{Op: "limit", RuleRef: "L1", Count: 1})})
	report := verify(t, h2, `{}`)
	notApplicable := 0
	for _, w := range report["warnings"].([]verificationIssue) {
		if w.Code == "ASSERTION_NOT_APPLICABLE" {
			notApplicable++
		}
	}
	if report["status"] != verificationWarnings || notApplicable != 1 {
		t.Fatalf("want one not-applicable warning, got %v %+v", report["status"], report["warnings"])
	}

	// A waiver with a reason clears an unimplemented rule.
	h3 := newRuleConfigMCPHandler(verificationJob(closedTicketCard()))
	if res := h3.call(context.Background(), "verify_processing", json.RawMessage(`{"waivers":[{"ruleRef":"L1","reason":""}]}`)); !res.IsError {
		t.Fatal("waiver without reason must be rejected")
	}
	if report := verify(t, h3, `{"waivers":[{"ruleRef":"L1","reason":"仅约束结论表述"}]}`); report["status"] != verificationPassed {
		t.Fatalf("waived rule should pass, got %v", failureCodes(report))
	}

	// A waiver never hides assertions where the rule was implemented: a
	// rule-wide waiver plus a wrong implementation still fails.
	h4 := newRuleConfigMCPHandler(verificationJob(closedTicketCard()))
	process(t, h4, mcpProcessDatasetArgs{Dataset: "d1", Steps: []mcpProcessStep{{Op: "filter", RuleRef: "L1", Conditions: []mcpDatasetFilter{{Field: "status", Op: "ne", Value: "closed"}}}}})
	if report := verify(t, h4, `{"waivers":[{"ruleRef":"L1","reason":"不需要"}]}`); report["status"] != verificationFailed {
		t.Fatalf("waiver must not hide failed assertions, got %v", report["status"])
	}
	// A dataset-scoped waiver on a dataset the rule does not apply to is ignored with a note
	// instead of an error: the author intent (this rule does not apply there) already holds,
	// and rejecting it made the agent retry the same waiver until the run stalled.
	res := h4.call(context.Background(), "verify_processing", json.RawMessage(`{"waivers":[{"ruleRef":"L1","datasetId":"d9","reason":"x"}]}`))
	if res.IsError {
		t.Fatalf("waiver outside the rule's scope should be ignored, got %+v", res.Content)
	}
	if !strings.Contains(res.Content[0].Text, "不适用于数据集") {
		t.Fatalf("ignored waiver should explain the rule's scope, got %+v", res.Content)
	}
}

func TestSubmitGateRejectsThenMarksUnverified(t *testing.T) {
	submit := func(h *ruleConfigMCPHandler) mcpToolResult {
		return h.call(context.Background(), "submit_unit_conclusion", json.RawMessage(`{
			"title":"结案情况","sections":[{"heading":"概况","layout":"bullets","items":["已结案"]}],"references":[]}`))
	}

	// Failing processing is held back twice, then delivered as unverified.
	h := newRuleConfigMCPHandler(verificationJob(closedTicketCard()))
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: []mcpProcessStep{{Op: "filter", RuleRef: "L1", Conditions: []mcpDatasetFilter{{Field: "status", Op: "eq", Value: "closed"}}}}})
	for i := 0; i < processingGateMaxRejects; i++ {
		res := submit(h)
		if !res.IsError || !strings.Contains(res.StructuredContent.(body)["feedback"].(string), "加工核验未通过") {
			t.Fatalf("submission %d should be held back: %+v", i+1, res.StructuredContent)
		}
	}
	if res := submit(h); res.IsError {
		t.Fatalf("third submission should be delivered: %+v", res.StructuredContent)
	}
	if v := h.acceptedReport().Verification; v == nil || v.Status != verificationUnverified || v.GateRejections != 2 {
		t.Fatalf("want unverified report after 2 rejections, got %+v", v)
	}

	// Correct processing is accepted at once and the agent's copy omits the report.
	h2 := newRuleConfigMCPHandler(verificationJob(closedTicketCard()))
	process(t, h2, mcpProcessDatasetArgs{Dataset: "d1", Steps: correctSteps()})
	res := submit(h2)
	if res.IsError {
		t.Fatalf("correct processing should be accepted: %+v", res.StructuredContent)
	}
	if res.StructuredContent.(body)["conclusion"].(*topicConclusionReport).Verification != nil {
		t.Fatal("conclusion returned to the agent must not carry the verification report")
	}
	if v := h2.acceptedReport().Verification; v == nil || v.Status != verificationPassed {
		t.Fatalf("want passed verification, got %+v", v)
	}
}

func TestDeclareAssertionsFallback(t *testing.T) {
	card := closedTicketCard()
	card.Assertions = nil
	h := newRuleConfigMCPHandler(verificationJob(card))
	ctx := context.Background()

	// get_unit_context reports the missing assertions.
	cards := h.call(ctx, "get_unit_context", json.RawMessage(`{}`)).StructuredContent.(body)["polishedRules"].(body)["logicCards"].([]body)
	if cards[0]["assertionSource"] != "none" {
		t.Fatalf("want assertionSource none, got %+v", cards[0])
	}

	bad := h.call(ctx, "declare_assertions", json.RawMessage(`{"ruleRef":"L1","assertions":[{"kind":"rows_match","description":"x","conditions":[{"field":"nope","op":"eq","value":1}]}]}`))
	if !bad.IsError {
		t.Fatal("assertion on an unknown field must be rejected")
	}
	ok := h.call(ctx, "declare_assertions", json.RawMessage(`{"ruleRef":"L1","assertions":[{"kind":"rows_match","description":"只含已结案","conditions":[{"field":"状态","op":"eq","value":"closed"}]}]}`))
	if ok.IsError {
		t.Fatalf("declare_assertions failed: %+v", ok.StructuredContent)
	}

	// The declared assertion is enforced with the agent level.
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: []mcpProcessStep{{Op: "filter", RuleRef: "L1", Conditions: []mcpDatasetFilter{{Field: "status", Op: "ne", Value: "closed"}}}}})
	report := verify(t, h, `{}`)
	rules := report["rules"].([]ruleVerification)
	if report["status"] != verificationFailed || rules[0].Level != "agent" || rules[0].Assertions[0].ID != "x1" {
		t.Fatalf("declared assertion not enforced: %v %+v", report["status"], rules)
	}

	// Once the rule is processed, assertions can no longer be declared.
	late := h.call(ctx, "declare_assertions", json.RawMessage(`{"ruleRef":"L1","assertions":[{"kind":"covers","description":"全部纳入"}]}`))
	if !late.IsError || !strings.Contains(late.StructuredContent.(body)["error"].(string), "之前声明") {
		t.Fatalf("late declaration must be rejected: %+v", late.StructuredContent)
	}

	// Cards with polisher assertions do not accept agent ones.
	h2 := newRuleConfigMCPHandler(verificationJob(closedTicketCard()))
	if res := h2.call(ctx, "declare_assertions", json.RawMessage(`{"ruleRef":"L1","assertions":[{"kind":"covers","description":"全部纳入"}]}`)); !res.IsError {
		t.Fatal("cards with polisher assertions must reject declarations")
	}
}

func TestPolisherAssertionsAreSanitizedNotFatal(t *testing.T) {
	sent := ruleDrafts{Logic: []engine.AgentRule{{RuleID: "r1", Enabled: true, Instruction: "只统计已结案工单"}}}
	raw := `{"summary":"","logicCards":[{"title":"结案","instruction":"只统计已结案工单","sourceRuleIds":["r1"],
		"assertions":[
			{"kind":"rows_match","datasetId":"tickets","description":"只含已结案","conditions":[{"field":"状态","op":"eq","value":"closed"}]},
			{"kind":"bogus","description":"无效类型"},
			{"kind":"rows_match","datasetId":"tickets","description":"未知字段","conditions":[{"field":"nope","op":"eq","value":1}]},
			{"kind":"total","description":"缺少字段的合计"}
		]}],"styleCards":[],"changes":[],"conflicts":[],"fieldNotes":[]}`
	result, feedback, ok := parsePolisherOutput(raw, sent)
	if !ok {
		t.Fatalf("polish with bad assertions must still parse: %s", feedback)
	}
	if n := len(result.LogicCards[0].Assertions); n != 2 {
		t.Fatalf("structural pass should keep 2 assertions, got %d", n)
	}
	fields := map[string]optimizationDataset{"tickets": {Name: "工单", Fields: []optimizationField{{Field: "status", Label: "状态", Type: "string"}}}}
	if dropped := sanitizeRuleAssertions(&result, fields); dropped != 1 {
		t.Fatalf("field pass should drop 1 assertion, dropped %d", dropped)
	}
	kept := result.LogicCards[0].Assertions
	if len(kept) != 1 || kept[0].ID != "a1" || kept[0].Conditions[0].Field != "status" {
		t.Fatalf("unexpected kept assertions: %+v", kept)
	}
	if !engine.ValidateRuleOptimization(result, sent.Logic, sent.Style, "tickets") {
		t.Fatal("sanitized result must validate")
	}
}

// TestAssertionConditionsResolveParameters: an assertion may name the request
// parameter ({param:code}) just like the processing it checks; it is resolved
// before checking instead of being compared literally.
func TestAssertionConditionsResolveParameters(t *testing.T) {
	card := closedTicketCard()
	card.Assertions = nil
	job := verificationJob(card)
	job.params = []unitParameter{{Code: "state", Name: "状态", Value: "clo"}}
	h := newRuleConfigMCPHandler(job)
	ctx := context.Background()
	if r := h.call(ctx, "declare_assertions", json.RawMessage(`{"ruleRef":"L1","assertions":[{"kind":"rows_match","description":"只含参数指定的状态","conditions":[{"field":"状态","op":"eq","value":"{param:state}{ctx:后缀}"}]}]}`)); r.IsError {
		t.Fatalf("declare_assertions failed: %+v", r.StructuredContent)
	}
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: []mcpProcessStep{{Op: "filter", RuleRef: "L1", Conditions: []mcpDatasetFilter{{Field: "status", Op: "eq", Value: "closed"}}}}})
	// {ctx:…} comes from the context the agent supplies with verification.
	report := verify(t, h, `{"context":{"后缀":"sed"}}`)
	rules := report["rules"].([]ruleVerification)
	if rules[0].Assertions[0].Status != assertionPassed {
		t.Fatalf("parameter in assertion not resolved: %v %+v", report["status"], rules[0].Assertions)
	}
	// The declared assertion itself keeps its reference for later runs.
	if h.declared["L1"][0].Conditions[0].Value != "{param:state}{ctx:后缀}" {
		t.Fatalf("declared assertion was mutated: %+v", h.declared["L1"])
	}
}

// TestProcessCapCountsActiveSets: replaced result sets stop counting toward
// the cap, so a correction with replaces always goes through.
func TestProcessCapCountsActiveSets(t *testing.T) {
	h := newRuleConfigMCPHandler(verificationJob(closedTicketCard()))
	step := []mcpProcessStep{{Op: "filter", Conditions: []mcpDatasetFilter{{Field: "status", Op: "eq", Value: "closed"}}}}
	for range mcpProcessMaxDatasets {
		process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: step})
	}
	raw, _ := json.Marshal(mcpProcessDatasetArgs{Dataset: "d1", Steps: step})
	if r := h.call(context.Background(), "process_dataset", raw); !r.IsError {
		t.Fatal("cap not enforced for a new result set")
	}
	raw, _ = json.Marshal(mcpProcessDatasetArgs{Dataset: "d1", Steps: step, Replaces: "p3"})
	if r := h.call(context.Background(), "process_dataset", raw); r.IsError {
		t.Fatalf("correction blocked by the cap: %+v", r.StructuredContent)
	}
}

func TestGateRejectionsContinueWhileFailuresFall(t *testing.T) {
	cases := []struct {
		rejections, last, failures int
		want                       bool
	}{
		{0, 0, 9, true},
		{1, 9, 9, true},  // within the base limit, regardless of progress
		{2, 5, 3, true},  // progress: one more chance
		{2, 3, 3, false}, // no progress: deliver as unverified
		{3, 3, 1, true},
		{4, 2, 1, false}, // hard cap
	}
	for _, c := range cases {
		if got := allowGateRejection(c.rejections, c.last, c.failures); got != c.want {
			t.Errorf("allowGateRejection(%d, %d, %d) = %v", c.rejections, c.last, c.failures, got)
		}
	}
}

func TestGateFeedbackGroupsStatementFailuresByObject(t *testing.T) {
	r := verificationReport{}
	r.fail(statementFailedCode, "L1", "d1", "s1", "规则 L1 表述断言 s1「国内行」（对象「国内」）未通过：国内利润同比应为 8.82%，未找到（最接近的表述：「国内；收入同比：+2.13%」）")
	r.fail(statementFailedCode, "L1", "d3", "s3", "规则 L1 表述断言 s3「GEA行」（对象「GEA」）未通过：GEA年累同比应为 -6%，未找到")
	r.fail(statementFailedCode, "L2", "d1", "s4", "规则 L2 表述断言 s4「国内利润」（对象「国内」）未通过：缺少「利润当月完成目标」")
	fb := r.gateFeedback()
	if !strings.Contains(fb, "- 「国内」：国内利润同比应为 8.82%，未找到；缺少「利润当月完成目标」") || !strings.Contains(fb, "- 「GEA」：GEA年累同比应为 -6%，未找到") {
		t.Fatalf("feedback = %s", fb)
	}
}

func TestTotalAssertionIsCheckedWhereItsColumnIs(t *testing.T) {
	// The rule is implemented twice: a filtered detail (no total column)
	// and the per-region total. The total is checked on the latter only;
	// the detail is not reported as a warning.
	h := newRuleConfigMCPHandler(verificationJob(closedTicketCard()))
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: correctSteps()[:1]})
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: correctSteps()})
	report := verify(t, h, `{}`)
	if report["status"] != verificationPassed {
		t.Fatalf("want passed, got %v warnings=%+v", report["status"], report["warnings"])
	}
	totals := 0
	for _, a := range report["rules"].([]ruleVerification)[0].Assertions {
		if a.ID == "a4" {
			totals++
			if a.Status != assertionPassed || a.Processed != "p2" {
				t.Fatalf("total checked on %s: %s %s", a.Processed, a.Status, a.Detail)
			}
		}
	}
	if totals != 1 {
		t.Fatalf("total reported %d times", totals)
	}

	// When no result has the column, one warning names every result.
	h = newRuleConfigMCPHandler(verificationJob(closedTicketCard()))
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: correctSteps()[:1]})
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: []mcpProcessStep{correctSteps()[0],
		{Op: "aggregate", RuleRef: "L1", GroupBy: []string{"region"}, Metrics: []mcpDatasetMetric{{Alias: "总额", Op: "sum", Field: "amount"}}}}})
	report = verify(t, h, `{}`)
	warnings := report["warnings"].([]verificationIssue)
	if report["status"] != verificationWarnings || len(warnings) != 1 || !strings.Contains(warnings[0].Message, "p1、p2") {
		t.Fatalf("status=%v warnings=%+v", report["status"], warnings)
	}
}

// TestTruncatedStepsSeesRankFilters checks that a filter on a ranking
// column counts as truncation like limit, and a filter on another column
// does not.
func TestTruncatedStepsSeesRankFilters(t *testing.T) {
	window := processedStepLog{Op: "window", Detail: body{"windows": []body{{"alias": "名次", "fn": "rank"}, {"alias": "累计", "fn": "cumsum"}}}}
	byRank := processedStepLog{Op: "filter", Detail: body{"conditions": []body{{"field": "名次", "op": "lte", "value": 3}}}}
	byExpr := processedStepLog{Op: "filter", Detail: body{"conditions": []body{{"expr": "{名次} <= 3"}}}}
	other := processedStepLog{Op: "filter", Detail: body{"conditions": []body{{"field": "累计", "op": "lte", "value": 3}}}}
	if !truncatedSteps([]processedStepLog{window, byRank}) || !truncatedSteps([]processedStepLog{window, byExpr}) || !truncatedSteps([]processedStepLog{{Op: "limit"}}) {
		t.Fatal("rank filter or limit not seen as truncation")
	}
	if truncatedSteps([]processedStepLog{window, other}) || truncatedSteps([]processedStepLog{byRank}) {
		t.Fatal("non-rank filter seen as truncation")
	}
}

func TestVerifyProcessingSkipsTruncatedSiblingWhenFullSummaryPasses(t *testing.T) {
	// A rule asking for both a full summary and a top-1 peak row is often
	// implemented by two processed datasets (p1 full summary, p2 top-1 peak).
	// Completeness and total assertions are already verified on p1, so p2's
	// limit truncation must not raise spurious ASSERTION_NOT_APPLICABLE warnings.
	h := newRuleConfigMCPHandler(verificationJob(closedTicketCard()))
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: correctSteps()})
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: append(append([]mcpProcessStep{}, correctSteps()...),
		mcpProcessStep{Op: "sort", RuleRef: "L1", OrderBy: []mcpDatasetOrder{{Field: "金额合计", Direction: "desc"}}},
		mcpProcessStep{Op: "limit", RuleRef: "L1", Count: 1},
	)})
	report := verify(t, h, `{}`)
	if report["status"] != verificationPassed {
		t.Fatalf("want passed without warnings, got status=%v failures=%+v warnings=%+v", report["status"], report["failures"], report["warnings"])
	}
	rules := report["rules"].([]ruleVerification)
	for _, a := range rules[0].Assertions {
		if a.Status != assertionPassed {
			t.Fatalf("expected all recorded assertions to be passed, got %+v", a)
		}
	}
}

func TestDeclareAssertionsRejectsContradictoryTotalScope(t *testing.T) {
	// L1 has no polished assertions, so the agent declares its own. If total
	// omits the region exclusion required by rows_exclude, declare_assertions
	// must reject the contradictory set upfront rather than locking it in.
	card := engine.RuleCard{Title: "全盘汇总", Instruction: "统计已结算且不含华北的工单金额", SourceRuleIDs: []string{"r1"}}
	h := newRuleConfigMCPHandler(verificationJob(card))
	contradictory := `{"ruleRef":"L1","assertions":[
		{"kind":"rows_match","description":"只含已结案","conditions":[{"field":"status","op":"eq","value":"closed"}]},
		{"kind":"rows_exclude","description":"排除华北","conditions":[{"field":"region","op":"eq","value":"华北"}]},
		{"kind":"total","description":"金额合计","resultField":"金额合计","sourceField":"amount","conditions":[{"field":"status","op":"eq","value":"closed"}]}
	]}`
	res := h.call(context.Background(), "declare_assertions", json.RawMessage(contradictory))
	if !res.IsError || !strings.Contains(res.StructuredContent.(body)["error"].(string), "自相矛盾") {
		t.Fatalf("expected self-contradiction error, got %+v", res.StructuredContent)
	}
	consistent := `{"ruleRef":"L1","assertions":[
		{"kind":"rows_match","description":"只含已结案","conditions":[{"field":"status","op":"eq","value":"closed"}]},
		{"kind":"rows_exclude","description":"排除华北","conditions":[{"field":"region","op":"eq","value":"华北"}]},
		{"kind":"total","description":"金额合计","resultField":"金额合计","sourceField":"amount","conditions":[{"field":"status","op":"eq","value":"closed"},{"field":"region","op":"ne","value":"华北"}]}
	]}`
	if ok := h.call(context.Background(), "declare_assertions", json.RawMessage(consistent)); ok.IsError {
		t.Fatalf("expected consistent assertions to succeed, got %+v", ok.StructuredContent)
	}
}

// unitTotalCard is the closed-ticket rule whose total is stated in 万元 while
// the source amount is in 元; divideBy declares the conversion when set.
func unitTotalCard(resultField, description string, divideBy float64) engine.RuleCard {
	card := closedTicketCard()
	a := &card.Assertions[3]
	a.ResultField, a.Description, a.DivideBy = resultField, description, divideBy
	return card
}

// tenThousandSteps sum the amount and convert it into 万元.
func tenThousandSteps(field string) []mcpProcessStep {
	return append(correctSteps(), mcpProcessStep{Op: "derive", RuleRef: "L1", Field: field, Expr: "{金额合计} / 10000"})
}

// totalStatus runs the steps and returns the status and detail of the total assertion a4.
func totalStatus(t *testing.T, card engine.RuleCard, steps []mcpProcessStep) (string, string) {
	t.Helper()
	h := newRuleConfigMCPHandler(verificationJob(card))
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: steps})
	report := verify(t, h, `{}`)
	for _, a := range report["rules"].([]ruleVerification)[0].Assertions {
		if a.ID == "a4" {
			return a.Status, a.Detail
		}
	}
	t.Fatal("total assertion not reported")
	return "", ""
}

// TestTotalAssertionConvertsUnits checks that a total stated in another unit
// than its source passes once converted: explicitly through divideBy, or by
// the unit its result field or description names. A result that is wrong in
// that unit still fails.
func TestTotalAssertionConvertsUnits(t *testing.T) {
	cases := []struct {
		name, field, description string
		divideBy                 float64
		steps                    []mcpProcessStep
		want                     string
	}{
		{"declared divisor", "金额折算", "金额合计折算后与源数据一致", 10000, tenThousandSteps("金额折算"), assertionPassed},
		{"unit in field name", "金额万元", "金额合计与源数据一致", 0, tenThousandSteps("金额万元"), assertionPassed},
		{"unit in description", "金额折算", "金额合计（万元）等于源数据金额（元）合计除以 10000", 0, tenThousandSteps("金额折算"), assertionPassed},
		{"no unit stated", "金额折算", "金额合计与源数据一致", 0, tenThousandSteps("金额折算"), assertionFailed},
		{"wrong value in the unit", "金额万元", "金额合计与源数据一致", 0,
			append(correctSteps(), mcpProcessStep{Op: "derive", RuleRef: "L1", Field: "金额万元", Expr: "{金额合计} / 1000"}), assertionFailed},
		{"declared divisor but unconverted result", "金额合计", "金额合计与源数据一致", 10000, correctSteps(), assertionFailed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			status, detail := totalStatus(t, unitTotalCard(c.field, c.description, c.divideBy), c.steps)
			if status != c.want {
				t.Fatalf("want %s, got %s: %s", c.want, status, detail)
			}
		})
	}
}

// TestDivideByOnlyForSummedTotals checks the structural rule for divideBy.
func TestDivideByOnlyForSummedTotals(t *testing.T) {
	total := engine.RuleAssertion{Kind: engine.AssertionTotal, Description: "合计", ResultField: "金额万元", SourceField: "amount", DivideBy: 10000}
	if !total.Valid() {
		t.Fatal("summed total with divideBy must be valid")
	}
	count := total
	count.Metric, count.SourceField = "count", ""
	negative := total
	negative.DivideBy = -1
	rows := engine.RuleAssertion{Kind: engine.AssertionRowsMatch, Description: "条件", DivideBy: 10,
		Conditions: []engine.AssertionCondition{{Field: "status", Op: "eq", Value: "closed"}}}
	for name, a := range map[string]engine.RuleAssertion{"count": count, "negative": negative, "rows_match": rows} {
		if a.Valid() {
			t.Fatalf("%s with divideBy must be invalid", name)
		}
	}
}

// TestDeclareAssertionsScopesToTheDatasetHoldingItsFields checks that an
// assertion without datasetId, on a rule over two datasets, is scoped to the
// one dataset holding its fields instead of being refused, and that it is
// refused when no dataset holds them.
func TestDeclareAssertionsScopesToTheDatasetHoldingItsFields(t *testing.T) {
	card := engine.RuleCard{Title: "金额与目标", Instruction: "工单金额对照区域目标", SourceRuleIDs: []string{"r1"}}
	job := verificationJob(card)
	job.inputs = append(job.inputs, conclusionDatasetInput{ID: "d2", Dataset: "targets", Section: "s1", Unit: "工单分析", Name: "区域目标",
		Columns: []engine.Column{{Field: "region", Label: "区域", Type: "string"}, {Field: "goal", Label: "目标值", Type: "decimal"}},
		Rows:    []body{{"region": "华东", "goal": json.Number("300")}}})
	job.ids["targets"] = "d2"
	h := newRuleConfigMCPHandler(job)
	ctx := context.Background()
	res := h.call(ctx, "declare_assertions", json.RawMessage(`{"ruleRef":"L1","assertions":[{"kind":"total","description":"金额合计","resultField":"金额合计","sourceField":"amount"}]}`))
	if res.IsError {
		t.Fatalf("assertion over d1's field must be scoped to d1, got %+v", res.StructuredContent)
	}
	if scoped, _ := res.StructuredContent.(body)["scoped"].([]string); len(scoped) != 1 || !strings.Contains(scoped[0], "d1") {
		t.Fatalf("the scoping must be reported: %+v", res.StructuredContent)
	}
	if got := h.declared["L1"][0].DatasetID; got != "d1" {
		t.Fatalf("assertion scoped to %q, want d1", got)
	}
	h = newRuleConfigMCPHandler(job)
	if res := h.call(ctx, "declare_assertions", json.RawMessage(`{"ruleRef":"L1","assertions":[{"kind":"total","description":"x","resultField":"x","sourceField":"nope"}]}`)); !res.IsError {
		t.Fatal("an assertion no dataset can check must be refused")
	}
}
