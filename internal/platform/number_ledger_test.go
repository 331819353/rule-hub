package platform

import (
	"context"
	"encoding/json"
	"math/big"
	"strings"
	"testing"
)

// numberTexts returns the written form of every quantity extracted from text.
func numberTexts(text string) []string {
	var out []string
	for _, n := range extractNumbers(text, true) {
		out = append(out, n.text)
	}
	return out
}

func TestExtractNumbersKeepsQuantitiesAndSkipsWording(t *testing.T) {
	cases := []struct {
		text string
		want string
	}{
		{"营收 160,085,395.62 元，同比增长 12.5%", "160,085,395.62|12.5%"},
		{"预算缺口约 406.27 万元，总额 1.6 亿", "406.27万|1.6亿"},
		{"毛利率下降 3.2 个百分点，退货率 2.7‰", "3.2个百分点|2.7‰"},
		{"2026年11月 第3周 前5名 共4个大区 近12个月", ""},
		{"2026-11-01 至 2026/11/30 09:30 统计", ""},
		{"规则 L1、结果集 p2、Q3、TOP5 与 #d93025", ""},
		{"有 3 个区域、8 条工单、15 条超时", "15"},
		{"华东 36021 单，达成率 103.94%", "36021|103.94%"},
		{"峰值 2.5k 次", "2.5k"},
		{"共 36021 单，近 30 天", "36021|30"},
	}
	for _, tc := range cases {
		if got := strings.Join(numberTexts(tc.text), "|"); got != tc.want {
			t.Errorf("extract %q = %q, want %q", tc.text, got, tc.want)
		}
	}
}

func TestLedgerMatchesAtDisplayPrecisionAndScale(t *testing.T) {
	l := &numberLedger{}
	add := func(s, label string) {
		r, _ := new(big.Rat).SetString(s)
		l.add(r, ledgerProcessed, label)
	}
	add("160085395.62", "营收")
	add("0.234567", "占比")
	add("-4062747.44", "缺口")
	add("103.948", "达成率")
	l.addText("毛利率低于28%时预警", ledgerRule, "规则")

	match := func(text string) bool {
		ns := extractNumbers(text, true)
		if len(ns) != 1 {
			t.Fatalf("%q: want one number, got %v", text, ns)
		}
		_, ok := l.match(ns[0])
		return ok
	}
	for _, text := range []string{"160,085,395.62", "1.60亿", "1.6亿", "16008.54万", "23.46%", "23.5%", "0.23", "406.27万", "103.95%", "103.9%", "28%", "0.28"} {
		if !match(text) {
			t.Errorf("%q should trace to the ledger", text)
		}
	}
	// A bare small count must match exactly: 12 is not 12.43%.
	add("12.43", "占比")
	if match("12 个组合") {
		t.Error("bare count 12 must not trace to 12.43")
	}
	add("12", "行数")
	if !match("12 个组合") {
		t.Error("bare count 12 should trace to an exact 12")
	}
	// Truncated or wrong values fall outside the rounding window.
	for _, text := range []string{"160,085,395.7", "1.7亿", "23.4%", "103.94%", "406.2万"} {
		if match(text) {
			t.Errorf("%q must not trace to the ledger", text)
		}
	}
}

func TestComputeRequiresLedgerOperandsAndChainsResults(t *testing.T) {
	h := newRuleConfigMCPHandler(verificationJob(closedTicketCard()))
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: correctSteps()})
	ctx := context.Background()
	call := func(raw string) mcpToolResult { return h.call(ctx, "compute", json.RawMessage(raw)) }

	res := call(`{"items":[{"label":"已结案金额合计","expr":"150 + 50"},{"label":"华东占比","expr":"round(pct(150, {c1}), 1)"},{"label":"换算","expr":"{c1} / 10000"}]}`)
	if res.IsError {
		t.Fatalf("compute failed: %+v", res.StructuredContent)
	}
	results := res.StructuredContent.(body)["results"].([]body)
	if results[0]["value"] != "200" || results[1]["value"] != "75" || results[2]["value"] != "0.02" {
		t.Fatalf("unexpected results: %+v", results)
	}

	// A literal not seen in this execution is refused, and nothing is recorded.
	bad := call(`{"items":[{"label":"x","expr":"{c1} + 1"},{"label":"编造","expr":"pct(150, 333)"}]}`)
	if !bad.IsError || !strings.Contains(bad.StructuredContent.(body)["error"].(string), "333") {
		t.Fatalf("fabricated operand must be refused: %+v", bad.StructuredContent)
	}
	if len(h.computed) != 3 {
		t.Fatalf("refused call must not record results, have %d", len(h.computed))
	}
	if res := call(`{"items":[{"label":"除零","expr":"150 / 0"}]}`); !res.IsError {
		t.Fatal("division by zero must be reported")
	}
	if res := call(`{"items":[{"label":"","expr":"150"}]}`); !res.IsError {
		t.Fatal("label is required")
	}
}

func TestSubmitNumberCheckModes(t *testing.T) {
	conclusion := func(extra string) json.RawMessage {
		raw, _ := json.Marshal(body{
			"title": "2026年12月已结案工单：华东占 <strong>75.0%</strong>",
			"sections": []body{
				{"heading": "区域汇总", "layout": "table", "columns": []string{"区域", "金额合计"}, "rows": [][]string{{"华东", "150"}, {"华南", "50"}}},
				{"heading": "结论", "layout": "bullets", "items": []string{"已结案金额共 200 元，前 2 名区域见上表" + extra}},
			},
			"references": []body{},
		})
		return raw
	}
	setup := func(mode string) *ruleConfigMCPHandler {
		h := newRuleConfigMCPHandler(verificationJob(closedTicketCard()))
		h.numberMode = mode
		process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: correctSteps()})
		if res := h.call(context.Background(), "compute", json.RawMessage(`{"items":[{"label":"合计","expr":"150 + 50"},{"label":"华东占比","expr":"pct(150, {c1})"}]}`)); res.IsError {
			t.Fatalf("compute failed: %+v", res.StructuredContent)
		}
		return h
	}
	submit := func(h *ruleConfigMCPHandler, extra string) mcpToolResult {
		return h.call(context.Background(), "submit_unit_conclusion", conclusion(extra))
	}

	// Every figure traced: passed in enforce mode, with sources recorded.
	h := setup(numberCheckEnforce)
	if res := submit(h, ""); res.IsError {
		t.Fatalf("traceable conclusion rejected: %+v", res.StructuredContent)
	}
	check := h.acceptedReport().NumberCheck
	if check == nil || check.Status != numberCheckPassed || check.Total != 4 || check.Matched != 4 {
		t.Fatalf("unexpected check: %+v", check)
	}
	if !strings.Contains(check.Traced[0].Source, "计算 c2") {
		t.Fatalf("75.0%% should trace to compute c2, got %+v", check.Traced[0])
	}

	// Audit records an invented figure without blocking.
	h = setup(numberCheckAudit)
	if res := submit(h, "，环比增长 37.5%"); res.IsError {
		t.Fatalf("audit must not block: %+v", res.StructuredContent)
	}
	check = h.acceptedReport().NumberCheck
	if check.Status != numberCheckUnmatched || len(check.Unmatched) != 1 || check.Unmatched[0].Text != "37.5%" || !strings.Contains(check.Unmatched[0].Context, "环比增长") {
		t.Fatalf("unexpected audit check: %+v", check)
	}

	// Enforce sends it back twice, then delivers it unverified.
	h = setup(numberCheckEnforce)
	for i := 0; i < numberGateMaxRejects; i++ {
		res := submit(h, "，环比增长 37.5%")
		if !res.IsError || !strings.Contains(res.StructuredContent.(body)["feedback"].(string), "37.5%") {
			t.Fatalf("submission %d should be sent back: %+v", i+1, res.StructuredContent)
		}
	}
	if res := submit(h, "，环比增长 37.5%"); res.IsError {
		t.Fatalf("third submission should be delivered: %+v", res.StructuredContent)
	}
	if check := h.acceptedReport().NumberCheck; check.Status != numberCheckUnverified || check.Rejections != 2 {
		t.Fatalf("want unverified after 2 rejections, got %+v", check)
	}

	// Off (the zero value of handlers built outside a server) skips the check,
	// and the agent's copy never carries it.
	h = setup("")
	res := submit(h, "，环比增长 37.5%")
	if res.IsError || h.acceptedReport().NumberCheck != nil {
		t.Fatalf("off must skip the check: %+v", res.StructuredContent)
	}
	h = setup(numberCheckAudit)
	res = submit(h, "")
	if res.StructuredContent.(body)["conclusion"].(*topicConclusionReport).NumberCheck != nil {
		t.Fatal("the conclusion returned to the agent must not carry the number check")
	}
}

func TestQueryResultsAndSupersededDatasetsInLedger(t *testing.T) {
	h := newRuleConfigMCPHandler(verificationJob(closedTicketCard()))
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: []mcpProcessStep{{Op: "aggregate", GroupBy: []string{"status"}, Metrics: []mcpDatasetMetric{{Alias: "目标合计", Op: "sum", Field: "target"}}}}})
	find := func(text string) (ledgerEntry, bool) { return h.numberLedger().match(extractNumbers(text, true)[0]) }
	if e, ok := find("200"); !ok || !strings.Contains(e.label, "p1") {
		t.Fatalf("processed cell 200 should be in the ledger, got %+v", e)
	}
	// Once replaced, the wrong result is no longer a source.
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Replaces: "p1", Steps: correctSteps()})
	if e, ok := find("200"); ok {
		t.Fatalf("superseded p1 must leave the ledger, still found %+v", e)
	}
	raw, _ := json.Marshal(mcpQueryDatasetArgs{Dataset: "d1", Metrics: []mcpDatasetMetric{{Alias: "目标合计", Op: "sum", Field: "target"}}})
	if res := h.call(context.Background(), "query_dataset", raw); res.IsError {
		t.Fatalf("query failed: %+v", res.StructuredContent)
	}
	if e, ok := find("300"); !ok || e.kind != ledgerQuery {
		t.Fatalf("query result 300 should be in the ledger, got %+v %v", e, ok)
	}
}

func TestNumberCheckConfiguration(t *testing.T) {
	s := &Server{}
	if s.numberCheckMode() != numberCheckEnforce {
		t.Fatal("default mode must be enforce")
	}
	if err := s.ConfigureNumberCheck("AUDIT"); err != nil || s.numberCheckMode() != numberCheckAudit {
		t.Fatalf("audit: %v %s", err, s.numberCheckMode())
	}
	if err := s.ConfigureNumberCheck("strict"); err == nil {
		t.Fatal("unknown mode must be rejected")
	}
}
