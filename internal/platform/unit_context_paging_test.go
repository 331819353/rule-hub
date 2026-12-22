package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"rulehub/internal/engine"
)

// southCard is a second logic rule over the ticket dataset: only 华南 tickets.
func southCard() engine.RuleCard {
	return engine.RuleCard{
		Title:       "华南工单",
		Instruction: "只看华南区域的工单",
		Assertions: []engine.RuleAssertion{
			{ID: "a1", Kind: engine.AssertionRowsMatch, DatasetID: "tickets", Description: "只含华南",
				Conditions: []engine.AssertionCondition{{Field: "region", Op: "eq", Value: "华南"}}},
		},
	}
}

// manyCardJob returns a ticket job with n logic cards whose instructions are
// instructionRunes long, and a design of designRunes.
func manyCardJob(n, instructionRunes, designRunes int) *unitAnalysisJob {
	cards := make([]engine.RuleCard, 0, n)
	for i := range n {
		cards = append(cards, engine.RuleCard{Title: fmt.Sprintf("规则%d", i+1), Instruction: strings.Repeat("说", instructionRunes)})
	}
	opt := engine.RuleOptimization{LogicCards: cards, StyleCards: []engine.RuleCard{{Title: "高亮", Instruction: "金额标红"}}}
	var design strings.Builder
	design.WriteString("## 总览\n")
	for design.Len() < designRunes*3 {
		design.WriteString("分析各区域工单金额与结案情况。\n")
		if design.Len()%4000 < 60 {
			design.WriteString("## 区域细分\n")
		}
	}
	return &unitAnalysisJob{
		title:        "工单分析",
		design:       design.String(),
		optimization: &opt,
		inputs:       []conclusionDatasetInput{ticketDataset()},
		ids:          map[string]string{"tickets": "d1"},
	}
}

func callTool(t *testing.T, h *ruleConfigMCPHandler, name string, args any) mcpToolResult {
	t.Helper()
	raw, _ := json.Marshal(args)
	return h.call(context.Background(), name, raw)
}

func okBody(t *testing.T, res mcpToolResult) body {
	t.Helper()
	if res.IsError {
		t.Fatalf("tool failed: %+v", res.StructuredContent)
	}
	return res.StructuredContent.(body)
}

func TestUnitContextIsUnchangedWhenItFits(t *testing.T) {
	h := newRuleConfigMCPHandler(verificationJob(closedTicketCard()))
	out := okBody(t, h.getUnitContext())
	if _, tiered := out["contextPaging"]; tiered {
		t.Fatalf("small context should not be tiered: %+v", out["contextPaging"])
	}
	logic := out["polishedRules"].(body)["logicCards"].([]body)
	if logic[0]["instruction"] == nil {
		t.Fatalf("small context should carry full cards: %+v", logic[0])
	}
}

func TestUnitContextTiersAndPagesLargeContext(t *testing.T) {
	h := newRuleConfigMCPHandler(manyCardJob(20, 1500, 12000))
	res := h.getUnitContext()
	out := okBody(t, res)
	if size := len(res.Content[0].Text); size > unitContextInlineBudget {
		t.Fatalf("tiered context is %d bytes, want <= %d", size, unitContextInlineBudget)
	}
	if out["contextPaging"] == nil || out["designOutline"] == nil {
		t.Fatalf("expected tiered context with design outline: %v", out["contextPaging"])
	}
	rules := out["polishedRules"].(body)
	index := rules["logicCards"].([]body)
	if len(index) != 20 || index[0]["instruction"] != nil || index[0]["id"] != "L1" {
		t.Fatalf("expected a 20-card index without instructions, got %+v", index[0])
	}

	// Cards by id come back whole.
	part := okBody(t, callTool(t, h, "get_unit_context_part", body{"part": "logicCards", "ids": []string{"L3", "l5"}}))
	items := part["items"].([]body)
	if len(items) != 2 || items[0]["id"] != "L3" || items[1]["instruction"] == nil {
		t.Fatalf("unexpected cards by id: %+v", part)
	}
	// Paging by offset reports where to continue and stays within budget.
	page := callTool(t, h, "get_unit_context_part", body{"part": "logicCards", "offset": 0, "limit": 16})
	pageOut := okBody(t, page)
	if len(page.Content[0].Text) > unitContextPartBudget+2048 {
		t.Fatalf("page too large: %d bytes", len(page.Content[0].Text))
	}
	next, ok := pageOut["nextOffset"].(int)
	if !ok || next <= 0 || next != len(pageOut["items"].([]body)) {
		t.Fatalf("expected nextOffset after a trimmed page: %+v", pageOut["nextOffset"])
	}
	// The design reads to the end in pages.
	offset := out["designPaging"].(body)["nextOffset"].(int)
	read := []rune(out["designMarkdown"].(string))
	for range 20 {
		d := okBody(t, callTool(t, h, "get_unit_context_part", body{"part": "design", "offset": offset}))
		read = append(read, []rune(d["text"].(string))...)
		if d["done"].(bool) {
			break
		}
		offset = d["nextOffset"].(int)
	}
	if string(read) != h.job.design {
		t.Fatalf("paged design does not reassemble the original (%d vs %d runes)", len(read), len([]rune(h.job.design)))
	}
	// Unknown ids are reported with the range available.
	if res := callTool(t, h, "get_unit_context_part", body{"part": "logicCards", "ids": []string{"L99"}}); !res.IsError {
		t.Fatalf("unknown id should fail")
	}
}

func TestPlanUnitGroups(t *testing.T) {
	if plans := newRuleConfigMCPHandler(manyCardJob(10, 100, 100)).planUnitGroups(); plans != nil {
		t.Fatalf("a small rule set should not be split: %+v", plans)
	}
	plans := newRuleConfigMCPHandler(manyCardJob(30, 100, 100)).planUnitGroups()
	if len(plans) != 3 || len(plans[0].Cards) != 12 || plans[2].Cards[len(plans[2].Cards)-1] != "L30" {
		t.Fatalf("unexpected plan for 30 cards: %+v", plans)
	}
	// Large cards split by size; never more than unitMaxGroups groups.
	plans = newRuleConfigMCPHandler(manyCardJob(200, 2000, 100)).planUnitGroups()
	if len(plans) != unitMaxGroups {
		t.Fatalf("got %d groups, want %d", len(plans), unitMaxGroups)
	}
	seen := 0
	for _, p := range plans {
		seen += len(p.Cards)
	}
	if seen != 200 {
		t.Fatalf("plans cover %d cards, want 200", seen)
	}
}

// twoRuleJob is the ticket job with the closed-ticket rule (L1) and the
// 华南 rule (L2).
func twoRuleJob() *unitAnalysisJob {
	job := verificationJob(closedTicketCard())
	job.optimization.LogicCards = append(job.optimization.LogicCards, southCard())
	job.optimization.StyleCards = []engine.RuleCard{{Title: "高亮", Instruction: "金额标红"}}
	return job
}

func TestGroupStagesShareStateAndMergeSeesFindings(t *testing.T) {
	h := newRuleConfigMCPHandler(twoRuleJob())
	plans := []unitGroupPlan{{Group: 1, Cards: []string{"L1"}}, {Group: 2, Cards: []string{"L2"}}}
	h.groupPlans = plans
	g1, g2 := h.groupView(plans[0]), h.groupView(plans[1])

	// Each group sees only its own rules and no style rules.
	ctx1 := okBody(t, g1.getUnitContext())
	logic := ctx1["polishedRules"].(body)["logicCards"].([]body)
	if len(logic) != 1 || logic[0]["id"] != "L1" || len(ctx1["polishedRules"].(body)["styleCards"].([]body)) != 0 {
		t.Fatalf("group 1 context: %+v", ctx1["polishedRules"])
	}
	if ctx1["stage"].(body)["kind"] != unitStageGroup {
		t.Fatalf("group context should name the stage")
	}

	// Group 2 processes its rule first; group 1 must not treat that ruleRef
	// as unknown, and must verify only L1.
	process(t, g2, mcpProcessDatasetArgs{Dataset: "d1", Name: "华南工单", Steps: []mcpProcessStep{
		{Op: "filter", RuleRef: "L2", Conditions: []mcpDatasetFilter{{Field: "region", Op: "eq", Value: "华南"}}},
	}})
	process(t, g1, mcpProcessDatasetArgs{Dataset: "d1", Name: "已结案汇总", Steps: correctSteps()})
	report := verify(t, g1, `{}`)
	if report["status"] == verificationFailed {
		t.Fatalf("group 1 verification failed: %+v", report["failures"])
	}
	if rules := report["rules"].([]ruleVerification); len(rules) != 1 || rules[0].RuleRef != "L1" {
		t.Fatalf("group 1 should verify L1 only: %+v", rules)
	}
	// A waiver for another group's rule is refused in a group stage.
	if res := callTool(t, g1, "verify_processing", body{"waivers": []body{{"ruleRef": "L2", "reason": "x"}}}); !res.IsError {
		t.Fatalf("waiver outside the group should fail")
	}

	submit := func(stage *ruleConfigMCPHandler, title, dataset string) mcpToolResult {
		return callTool(t, stage, "submit_unit_conclusion", body{
			"title":      title,
			"sections":   []body{{"heading": title + "发现", "layout": "bullets", "items": []string{title + "要点"}}},
			"references": []body{{"dataset": dataset, "row": 1}},
		})
	}
	if res := submit(g1, "已结案", "p2"); res.IsError {
		t.Fatalf("group 1 submit failed: %+v", res.StructuredContent)
	}
	if h.acceptedReport() != nil {
		t.Fatalf("a group submission must not be the unit conclusion")
	}

	// With only group 1 done, the merge stage names group 2 as missing.
	merge := h.mergeView()
	mctx := okBody(t, merge.getUnitContext())
	if missing, _ := mctx["missingGroups"].([]body); len(missing) != 1 || missing[0]["group"] != 2 {
		t.Fatalf("expected group 2 missing: %+v", mctx["missingGroups"])
	}
	if res := submit(g2, "华南", "p1"); res.IsError {
		t.Fatalf("group 2 submit failed: %+v", res.StructuredContent)
	}

	mctx = okBody(t, merge.getUnitContext())
	index := mctx["groupFindings"].([]body)
	if len(index) != 2 || index[0]["rules"] != "L1" || mctx["missingGroups"] != nil {
		t.Fatalf("merge index: %+v missing=%v", index, mctx["missingGroups"])
	}
	if len(mctx["processedDatasets"].([]body)) != 2 {
		t.Fatalf("merge should list the shared processed datasets: %+v", mctx["processedDatasets"])
	}
	names := []string{}
	for _, tool := range merge.tools() {
		names = append(names, tool.Name)
	}
	if !slices.Contains(names, "get_group_findings") || slices.Contains(toolNames(g1.tools()), "get_group_findings") {
		t.Fatalf("get_group_findings belongs to the merge stage only: %v", names)
	}
	found := okBody(t, callTool(t, merge, "get_group_findings", body{"group": 2}))
	if found["title"] != "华南" || len(found["references"].([]body)) != 1 {
		t.Fatalf("group findings: %+v", found)
	}
	if res := callTool(t, g1, "get_group_findings", body{"group": 2}); !res.IsError {
		t.Fatalf("group stages cannot read findings")
	}

	// When the merge stage cannot finish, the drafts are joined in order.
	fallback := h.mergeFindingsFallback()
	if fallback == nil || len(fallback.Sections) != 2 || fallback.Sections[0].Heading != "已结案发现" || fallback.Verification == nil {
		t.Fatalf("fallback report: %+v", fallback)
	}
	if fallback.Title != "工单分析" || len(fallback.Evidence) != 2 {
		t.Fatalf("fallback title/evidence: %q %d", fallback.Title, len(fallback.Evidence))
	}

	// The merge stage's own submission is the unit conclusion, checked
	// against every rule.
	res := callTool(t, merge, "submit_unit_conclusion", body{
		"title":      "工单结论",
		"sections":   []body{{"heading": "结论", "layout": "bullets", "items": []string{"已结案与华南工单均已分析"}}},
		"references": []body{{"dataset": "p2", "row": 1}},
	})
	if res.IsError {
		t.Fatalf("merge submit failed: %+v", res.StructuredContent)
	}
	accepted := h.acceptedReport()
	if accepted == nil || len(accepted.Verification.Rules) != 2 {
		t.Fatalf("merge conclusion should be verified against both rules: %+v", accepted)
	}
}

func toolNames(tools []mcpToolDefinition) []string {
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		out = append(out, tool.Name)
	}
	return out
}

func TestTopicUnitConclusionsSummarizeAndServeDetails(t *testing.T) {
	units := make([]topicUnitConclusion, 0, 30)
	for i := range 30 {
		units = append(units, topicUnitConclusion{
			SectionCode: fmt.Sprintf("s%d", i+1),
			Unit:        fmt.Sprintf("单元%d", i+1),
			Status:      unitStatusComplete,
			design:      strings.Repeat("设计", 900),
			Report: &topicConclusionReport{
				Title:    fmt.Sprintf("单元%d结论", i+1),
				Sections: []topicConclusionBlock{{Heading: "概况", Layout: "paragraphs", Items: []string{strings.Repeat("营收 350 万元，", 200)}}},
				Evidence: []topicConclusionEvidence{{ID: "d1.1", Data: body{"amount": "350"}}},
			},
		})
	}
	h := newAnalysisTopicMCPHandler(nil, "经营总览", "## 概况", units, nil)

	topicCtx := h.call(context.Background(), "get_topic_context", nil)
	if len(topicCtx.Content[0].Text) > topicContextInlineBudget || topicCtx.StructuredContent.(body)["contextPaging"] == nil {
		t.Fatalf("topic context should be shortened: %d bytes", len(topicCtx.Content[0].Text))
	}
	if res := h.call(context.Background(), "get_unit_conclusion_detail", json.RawMessage(`{"ids":["u1"]}`)); !res.IsError {
		t.Fatalf("details need get_unit_conclusions first")
	}

	list := h.call(context.Background(), "get_unit_conclusions", nil)
	out := list.StructuredContent.(body)
	if len(list.Content[0].Text) > topicContextInlineBudget || out["contextPaging"] == nil {
		t.Fatalf("unit list should be summarized: %d bytes", len(list.Content[0].Text))
	}
	first := out["units"].([]body)[0]
	if first["conclusion"] != nil || first["conclusionSummary"].(body)["title"] != "单元1结论" {
		t.Fatalf("summary entry: %+v", first)
	}

	detail := h.call(context.Background(), "get_unit_conclusion_detail", json.RawMessage(`{"ids":["u2","U3","u99"]}`))
	d := detail.StructuredContent.(body)
	got := d["units"].([]body)
	if detail.IsError || len(got) != 2 || got[0]["id"] != "u2" || got[0]["conclusion"] == nil {
		t.Fatalf("detail: %+v", d)
	}
	if fmt.Sprint(d["unknown"]) != "[u99]" {
		t.Fatalf("unknown ids should be listed: %v", d["unknown"])
	}
	// Citations made from details still resolve.
	submit := h.call(context.Background(), "submit_topic_conclusion", json.RawMessage(`{"title":"总览","sections":[{"heading":"综合","layout":"bullets","items":["营收 350 万元"]}],"references":["u2.e1"],"platformFinalSubmission":true}`))
	if submit.IsError || len(h.acceptedReport().Evidence) != 1 {
		t.Fatalf("submit with detail citation: %+v", submit.StructuredContent)
	}
}

func TestContextOverflowFailureRetriesWithFeedback(t *testing.T) {
	err := piResponseFailure(502, "model_run_failed", "context_overflow")
	if !retryablePiFailure(err) {
		t.Fatalf("context overflow should be retried")
	}
	if got := piReasonFeedback(err); got != "retry_context_overflow" {
		t.Fatalf("feedback = %q", got)
	}
}

// stubRelay records nothing; it only marks a caller stream in the context.
type stubRelay struct{}

func (stubRelay) RelayEvent(string, []byte) error { return nil }
func (stubRelay) Relayed() bool                   { return false }

func TestStagedRunFallsBackToJoinedFindings(t *testing.T) {
	s := &Server{}
	h := newRuleConfigMCPHandler(twoRuleJob())
	plans := []unitGroupPlan{{Group: 1, Cards: []string{"L1"}}, {Group: 2, Cards: []string{"L2"}}, {Group: 3, Cards: []string{"L2"}}}
	ctx := withConclusionRelay(context.Background(), stubRelay{})

	var stages []string
	run := func(ctx context.Context, stage *ruleConfigMCPHandler, label string, notes []string) (*topicConclusionReport, error) {
		if stage.stage == unitStageGroup && conclusionRelayFromContext(ctx) != nil {
			t.Errorf("group stage %d must not write into the caller stream", stage.group)
		}
		if stage.stage == unitStageMerge {
			if conclusionRelayFromContext(ctx) == nil {
				t.Errorf("the merge stage streams the conclusion to the caller")
			}
			stages = append(stages, "merge")
			return nil, invalidPiOutput()
		}
		if stage.group == 3 {
			return nil, invalidPiOutput()
		}
		steps := correctSteps()
		if stage.group == 2 {
			steps = []mcpProcessStep{{Op: "filter", RuleRef: "L2", Conditions: []mcpDatasetFilter{{Field: "region", Op: "eq", Value: "华南"}}}}
		}
		process(t, stage, mcpProcessDatasetArgs{Dataset: "d1", Name: label, Steps: steps})
		processed := fmt.Sprintf("p%d", len(stage.processedSummaries()))
		res := callTool(t, stage, "submit_unit_conclusion", body{
			"title":      label,
			"sections":   []body{{"heading": label, "layout": "bullets", "items": []string{"要点"}}},
			"references": []body{{"dataset": processed, "row": 1}},
		})
		if res.IsError {
			return nil, fmt.Errorf("submit failed: %v", res.StructuredContent)
		}
		return nil, nil
	}
	report, err := s.runStagedUnitAnalysis(ctx, h.job, h, plans, run)
	if err != nil {
		t.Fatalf("staged run: %v", err)
	}
	if len(stages) != 1 || report == nil || len(report.Sections) != 2 || report.Verification == nil {
		t.Fatalf("expected the joined drafts of groups 1 and 2: %+v", report)
	}

	// No group producing anything is the unit's failure.
	empty := newRuleConfigMCPHandler(twoRuleJob())
	fail := func(context.Context, *ruleConfigMCPHandler, string, []string) (*topicConclusionReport, error) {
		return nil, invalidPiOutput()
	}
	if _, err := s.runStagedUnitAnalysis(context.Background(), empty.job, empty, plans[:2], fail); err == nil {
		t.Fatalf("all groups failing should fail the unit")
	}
}

// southSteps implement the 华南 rule (L2).
func southSteps() []mcpProcessStep {
	return []mcpProcessStep{{Op: "filter", RuleRef: "L2", Conditions: []mcpDatasetFilter{{Field: "region", Op: "eq", Value: "华南"}}}}
}

func processRaw(h *ruleConfigMCPHandler, args mcpProcessDatasetArgs) mcpToolResult {
	raw, _ := json.Marshal(args)
	return h.call(context.Background(), "process_dataset", raw)
}

func TestProcessedDatasetQuotaIsPerStage(t *testing.T) {
	// A single-session run keeps the unit-wide cap.
	single := newRuleConfigMCPHandler(twoRuleJob())
	for i := range mcpProcessMaxDatasets {
		process(t, single, mcpProcessDatasetArgs{Dataset: "d1", Name: fmt.Sprintf("s%d", i), Steps: correctSteps()})
	}
	if res := processRaw(single, mcpProcessDatasetArgs{Dataset: "d1", Steps: correctSteps()}); !res.IsError {
		t.Fatalf("single-session run should stop at %d datasets", mcpProcessMaxDatasets)
	}

	h := newRuleConfigMCPHandler(twoRuleJob())
	plans := []unitGroupPlan{{Group: 1, Cards: []string{"L1"}}, {Group: 2, Cards: []string{"L2"}}}
	h.groupPlans = plans
	g1, g2 := h.groupView(plans[0]), h.groupView(plans[1])

	// Group 2 fills its quota first; group 1 still gets its own full quota.
	for i := range mcpProcessMaxDatasets {
		process(t, g2, mcpProcessDatasetArgs{Dataset: "d1", Name: fmt.Sprintf("g2-%d", i), Steps: southSteps()})
	}
	first := process(t, g1, mcpProcessDatasetArgs{Dataset: "d1", Name: "g1-0", Steps: correctSteps()})
	own := first["dataset"].(string)
	for i := 1; i < mcpProcessMaxDatasets; i++ {
		process(t, g1, mcpProcessDatasetArgs{Dataset: "d1", Name: fmt.Sprintf("g1-%d", i), Steps: correctSteps()})
	}
	res := processRaw(g1, mcpProcessDatasetArgs{Dataset: "d1", Steps: correctSteps()})
	if !res.IsError || !strings.Contains(fmt.Sprint(res.StructuredContent), "per group") || !strings.Contains(fmt.Sprint(res.StructuredContent), own) {
		t.Fatalf("group 1 over quota should be told its own sets: %+v", res.StructuredContent)
	}

	// Group 1 cannot replace group 2's datasets, only its own.
	res = processRaw(g1, mcpProcessDatasetArgs{Dataset: "d1", Steps: correctSteps(), Replaces: "p1"})
	if !res.IsError || !strings.Contains(fmt.Sprint(res.StructuredContent), "分组 2") {
		t.Fatalf("replacing another group's dataset should fail: %+v", res.StructuredContent)
	}
	replacement := process(t, g1, mcpProcessDatasetArgs{Dataset: "d1", Steps: correctSteps(), Replaces: own})
	// Group 2's work is intact and still passes its own verification.
	if report := verify(t, g2, `{}`); report["status"] == verificationFailed {
		t.Fatalf("group 2 verification broke: %+v", report["failures"])
	}

	// The merge stage has its own quota and may replace any group's dataset.
	merge := h.mergeView()
	process(t, merge, mcpProcessDatasetArgs{Dataset: "d1", Name: "merge", Steps: southSteps(), Replaces: "p1"})
	process(t, merge, mcpProcessDatasetArgs{Dataset: "d1", Name: "merge-new", Steps: correctSteps()})
	summaries := okBody(t, merge.getUnitContext())["processedDatasets"].([]body)
	byID := map[string]string{}
	for _, s := range summaries {
		byID[s["id"].(string)] = s["builtBy"].(string)
	}
	if byID[replacement["dataset"].(string)] != "分组 1" || byID["p2"] != "分组 2" {
		t.Fatalf("processed datasets should name the stage that built them: %v", byID)
	}
}

func TestConcurrentGroupProcessingRespectsQuota(t *testing.T) {
	h := newRuleConfigMCPHandler(twoRuleJob())
	plans := []unitGroupPlan{{Group: 1, Cards: []string{"L1"}}, {Group: 2, Cards: []string{"L2"}}}
	h.groupPlans = plans
	var wg sync.WaitGroup
	for _, plan := range plans {
		stage := h.groupView(plan)
		steps := correctSteps()
		if plan.Group == 2 {
			steps = southSteps()
		}
		for range mcpProcessMaxDatasets + 5 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				processRaw(stage, mcpProcessDatasetArgs{Dataset: "d1", Steps: steps})
			}()
		}
	}
	wg.Wait()
	counts := map[int]int{}
	for _, p := range h.processed {
		counts[h.owners[p.ID]]++
	}
	if counts[1] != mcpProcessMaxDatasets || counts[2] != mcpProcessMaxDatasets {
		t.Fatalf("each group should store exactly its quota, got %v", counts)
	}
}

func TestConcurrentGroupComputeKeepsIDsAndValuesApart(t *testing.T) {
	h := newRuleConfigMCPHandler(twoRuleJob())
	plans := []unitGroupPlan{{Group: 1, Cards: []string{"L1"}}, {Group: 2, Cards: []string{"L2"}}}
	h.groupPlans = plans
	g1, g2 := h.groupView(plans[0]), h.groupView(plans[1])
	var wg sync.WaitGroup
	for i := range 40 {
		stage, expr := g1, "1 + 1"
		if i%2 == 1 {
			stage, expr = g2, "3 + 4"
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Each call computes a value and one that refers to it by the
			// id it predicts; that id must be the one it gets.
			res := callTool(t, stage, "compute", body{"items": []body{{"label": "base", "expr": expr}}})
			if res.IsError {
				t.Errorf("compute failed: %+v", res.StructuredContent)
			}
		}()
	}
	wg.Wait()
	if len(h.computed) != 40 {
		t.Fatalf("expected 40 distinct results, got %d", len(h.computed))
	}
	for id, v := range h.computed {
		want := map[int]string{1: "2", 2: "7"}[h.owners[id]]
		if v.RatString() != want {
			t.Fatalf("%s owned by group %d holds %s, want %s", id, h.owners[id], v.RatString(), want)
		}
	}

	// References within one call resolve to the ids the call stores.
	res := okBody(t, callTool(t, g1, "compute", body{"items": []body{{"label": "a", "expr": "5"}, {"label": "b", "expr": "{c41} * 2"}}}))
	got := res["results"].([]body)
	if got[0]["id"] != "c41" || got[1]["value"] != "10" {
		t.Fatalf("in-call reference: %+v", got)
	}

	// The cap is per stage: group 2 is unaffected by group 1 filling its quota.
	items := make([]body, 0, computeMaxItems)
	for range computeMaxItems {
		items = append(items, body{"label": "x", "expr": "1"})
	}
	for {
		if r := callTool(t, g1, "compute", body{"items": items}); r.IsError {
			if !strings.Contains(fmt.Sprint(r.StructuredContent), "per execution stage") {
				t.Fatalf("unexpected error: %+v", r.StructuredContent)
			}
			break
		}
	}
	if r := callTool(t, g2, "compute", body{"items": items}); r.IsError {
		t.Fatalf("group 2 should still have its own quota: %+v", r.StructuredContent)
	}

	// The merge stage sees each group's results to reuse them by id.
	h.groupFindings = map[int]*unitGroupFinding{2: {Group: 2, Cards: []string{"L2"}, Report: &topicConclusionReport{Title: "华南", Sections: []topicConclusionBlock{{Heading: "h", Layout: "bullets", Items: []string{"x"}}}}}}
	found := okBody(t, callTool(t, h.mergeView(), "get_group_findings", body{"group": 2}))
	computed := found["computed"].([]body)
	if len(computed) < 20 || computed[0]["label"] != "base" || computed[0]["value"] != "7" {
		t.Fatalf("merge should see group 2's results: %d %+v", len(computed), computed[:1])
	}
}
