package platform

import (
	"context"
	"encoding/json"
	"fmt"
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

// twoRuleJob is the ticket job with the closed-ticket rule (L1) and the
// 华南 rule (L2).
func twoRuleJob() *unitAnalysisJob {
	job := verificationJob(closedTicketCard())
	job.optimization.LogicCards = append(job.optimization.LogicCards, southCard())
	job.optimization.StyleCards = []engine.RuleCard{{Title: "高亮", Instruction: "金额标红"}}
	return job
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

func TestConcurrentBatchComputeKeepsIDsAndValuesApart(t *testing.T) {
	h := newRuleConfigMCPHandler(twoRuleJob())
	h.batchPlans = []unitBatchPlan{{Batch: 1, Tables: []string{"p1"}}, {Batch: 2, Tables: []string{"p2"}}}
	g1, g2 := h.batchView(h.batchPlans[0]), h.batchView(h.batchPlans[1])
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
	// 这一组已有 22 项，四次之后为 422 项，剩余 78 个名额。
	for range 4 {
		okBody(t, callTool(t, g1, "compute", body{"items": items}))
	}
	// 复现放不下时整批退回、模型反复重交直到停滞：现在照算前 78 项，点名其余的项，并说明名额已用完。
	items[78]["label"] = "放不下的第一项"
	partial := okBody(t, callTool(t, g1, "compute", body{"items": items[:80]}))
	if hint := partial["hint"].(string); len(partial["results"].([]body)) != 78 || !strings.Contains(hint, "前 78 项已计算并保存，其余 2 项没有计算：「放不下的第一项」、「x」") || !strings.Contains(hint, "名额已用完") {
		t.Fatalf("应算完剩余名额：%+v", partial)
	}
	// 名额用满后改为要求直接提交。
	if r := callTool(t, g1, "compute", body{"items": items[:1]}); !r.IsError || !strings.Contains(fmt.Sprint(r.StructuredContent), "不能再新增计算") {
		t.Fatalf("名额用满后的说明：%+v", r.StructuredContent)
	}
	if r := callTool(t, g2, "compute", body{"items": items}); r.IsError {
		t.Fatalf("group 2 should still have its own quota: %+v", r.StructuredContent)
	}

	// The merge stage sees each group's results to reuse them by id.
	h.batchFindings = map[int]*unitBatchFinding{2: {Batch: 2, Report: &topicConclusionReport{Title: "华南", Sections: []topicConclusionBlock{{Heading: "h", Layout: "bullets", Items: []string{"x"}}}}}}
	found := okBody(t, callTool(t, h.stageView(unitStageMerge), "get_group_findings", body{"group": 2}))
	computed := found["computed"].([]body)
	if len(computed) < 20 || computed[0]["label"] != "base" || computed[0]["value"] != "7" {
		t.Fatalf("merge should see group 2's results: %d %+v", len(computed), computed[:1])
	}
}
