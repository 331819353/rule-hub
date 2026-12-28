package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
	"testing"

	"rulehub/internal/engine"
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

// TestComputeOverflowKeepsFirstItems 核对单次项数超限时照算前 100 项，并列出其余项的名称；补交后全部算出。
func TestComputeOverflowKeepsFirstItems(t *testing.T) {
	h := newRuleConfigMCPHandler(verificationJob(closedTicketCard()))
	items := make([]body, 140)
	for i := range items {
		items[i] = body{"label": fmt.Sprintf("数字%d", i+1), "expr": "1 + 1"}
	}
	// 第 2 项引用同一次调用中的第 1 项，截断后编号仍须对应。
	items[1]["expr"] = "{c1} * 3"

	if res := callTool(t, h, "compute", body{"items": items[:0]}); !res.IsError || !strings.Contains(fmt.Sprint(res.StructuredContent), "没有收到任何计算项") {
		t.Fatalf("空清单的说明：%+v", res.StructuredContent)
	}
	// 恰好 100 项不提示超量。
	res := okBody(t, callTool(t, newRuleConfigMCPHandler(verificationJob(closedTicketCard())), "compute", body{"items": items[:100]}))
	if strings.Contains(res["hint"].(string), "没有计算") {
		t.Fatalf("未超量不应提示：%v", res["hint"])
	}
	// 只超出 2 项：保留前 100 项，点名剩余 2 项。
	res = okBody(t, callTool(t, h, "compute", body{"items": items[:102]}))
	hint := res["hint"].(string)
	for _, want := range []string{"收到 102 项", "其余 2 项没有计算", "「数字101」、「数字102」。"} {
		if !strings.Contains(hint, want) {
			t.Errorf("提示应包含“%s”，实际：%s", want, hint)
		}
	}
	if got := res["results"].([]body); len(got) != 100 || got[1]["value"] != "6" || len(h.computed) != 100 {
		t.Fatalf("应保存前 100 项，实际返回 %d 项、保存 %d 项", len(got), len(h.computed))
	}
	// 补交剩余项，编号接续。
	res = okBody(t, callTool(t, h, "compute", body{"items": items[100:102]}))
	if got := res["results"].([]body); len(got) != 2 || got[0]["id"] != "c101" || strings.Contains(res["hint"].(string), "没有计算") {
		t.Fatalf("补交结果：%+v", res)
	}
	// 超出很多时名称只列一部分。
	hint = okBody(t, callTool(t, h, "compute", body{"items": items}))["hint"].(string)
	if !strings.Contains(hint, "其余 40 项没有计算") || !strings.Contains(hint, "「数字130」等。") || strings.Contains(hint, "数字131") {
		t.Errorf("名称应有上限：%s", hint)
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
	// Once replaced, the wrong result is no longer a source. (200 is also the
	// total of the new p2「金额合计」column, so only p1 must be gone.)
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: correctSteps()})
	h.processed[0].SupersededBy = "p2"
	if e, ok := find("200"); ok && strings.Contains(e.label, "p1") {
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

// TestComputeAcceptsColumnTotals checks that whole-column totals of source and
// processed datasets are valid operands, while sums of rates and text-typed
// numbers are not recorded.
func TestComputeAcceptsColumnTotals(t *testing.T) {
	h := newRuleConfigMCPHandler(verificationJob(closedTicketCard()))
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: correctSteps()})
	// 290 is the total of d1 金额, 300 of d1 目标, 200 of p1 金额合计.
	res := h.call(context.Background(), "compute", json.RawMessage(`{"items":[{"label":"源金额合计","expr":"290"},{"label":"目标完成率","expr":"pct(290, 300)"},{"label":"已结案占比","expr":"pct(200, 290)"}]}`))
	if res.IsError {
		t.Fatalf("column totals must be valid operands: %+v", res.StructuredContent)
	}

	l := &numberLedger{}
	l.addColumnTotals([]body{{"rate": "10", "period": "202610", "qty": "3"}, {"rate": "20", "period": "202611", "qty": "4"}},
		[]engine.Column{{Field: "rate", Label: "完成率", Type: "decimal"}, {Field: "period", Label: "期间", Type: "string"}, {Field: "qty", Label: "数量", Type: "integer"}},
		ledgerProcessed, "p1")
	if len(l.entries) != 1 || l.entries[0].abs != 7 || !strings.Contains(l.entries[0].label, "数量") {
		t.Fatalf("only the additive numeric column may be totalled: %+v", l.entries)
	}
}

// TestComputeReportsEveryUnknownLiteral checks that one refusal names every
// unknown number of the call, hints at a unit conversion when the number is
// a ledger value scaled by a power of ten, and records nothing.
func TestComputeReportsEveryUnknownLiteral(t *testing.T) {
	h := newRuleConfigMCPHandler(verificationJob(closedTicketCard()))
	process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Steps: correctSteps()})
	res := h.call(context.Background(), "compute", json.RawMessage(`{"items":[{"label":"甲","expr":"pct(150, 333)"},{"label":"乙","expr":"{c1} + 444"},{"label":"万元","expr":"0.029 * 2"}]}`))
	if !res.IsError {
		t.Fatal("unknown literals must be refused")
	}
	msg := res.StructuredContent.(body)["error"].(string)
	for _, want := range []string{"333", "444", "0.029", "290 / 10000"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error must mention %q: %s", want, msg)
		}
	}
	if len(h.computed) != 0 {
		t.Fatalf("refused call must not record results, have %d", len(h.computed))
	}
}

// TestNumberCheckReadsTableHeaders checks that integers in a rank column are
// not reconciled, and that a bare cell takes the unit its column header
// states, while a header without a unit leaves the cell as written.
func TestNumberCheckReadsTableHeaders(t *testing.T) {
	ledger := &numberLedger{}
	ledger.add(big.NewRat(18130000, 1), ledgerProcessed, "p1 销售额元")
	table := func(columns ...string) *topicConclusionReport {
		return &topicConclusionReport{Title: "品类", Sections: []topicConclusionBlock{{Heading: "品类销售", Layout: "table",
			Columns: columns, Rows: [][]string{{"11", "生鲜", "1813.00"}, {"12", "食品", "1813.00"}}}}}
	}
	check := checkConclusionNumbers(table("排名", "品类", "销售额（万元）"), ledger, numberCheckEnforce)
	if check.Total != 2 || check.Matched != 2 {
		t.Fatalf("rank cells skipped and 万元 cells traced: total=%d matched=%d unmatched=%+v", check.Total, check.Matched, check.Unmatched)
	}
	check = checkConclusionNumbers(table("门店数", "品类", "销售额"), ledger, numberCheckEnforce)
	if check.Matched != 0 || len(check.Unmatched) != 4 {
		t.Fatalf("without rank header or unit, cells are checked as written: matched=%d unmatched=%+v", check.Matched, check.Unmatched)
	}
	for header, want := range map[string]float64{"销售额（万元）": 1e4, "客流 (万人次)": 1e4, "营收亿元": 1e8, "目标完成率": 1, "万元以上门店数": 1} {
		if got := headerUnitScale(header); got != want {
			t.Errorf("headerUnitScale(%q) = %v, want %v", header, got, want)
		}
	}
}

// TestOrdinalsWithSpacesAreNotQuantities checks that 第/前/后 mark a rank even
// when a space separates them from the number.
func TestOrdinalsWithSpacesAreNotQuantities(t *testing.T) {
	got := numberTexts("两家门店坪效分列第 5 与第 13 位，前 12 名中有 31 家达标")
	if len(got) != 1 || got[0] != "31" {
		t.Fatalf("only the count 31 is a quantity, got %v", got)
	}
}

// TestNumberCheckCatchesRatioWrittenAsPercent 检查以小数存放的比值直接加百分号（0.26 写成 0.26%）
// 被列为不符并给出乘 100 后的写法，而正确换算的 26% 和单位已是 % 的列照常通过。
func TestNumberCheckCatchesRatioWrittenAsPercent(t *testing.T) {
	cols := []engine.Column{{Field: "margin", Label: "毛利率"}, {Field: "defect", Label: "不良率", Unit: "%"}, {Field: "sales", Label: "销售额"}}
	rows := []body{{"margin": "0.2635", "defect": "0.32", "sales": "0.5"}, {"margin": "0.31", "defect": "0.4", "sales": "2"}}
	ledger := &numberLedger{}
	ledger.addColumnRows(rows, rows, cols, ledgerProcessed, "p1「品类毛利」")
	text := func(s string) *topicConclusionReport {
		return &topicConclusionReport{Title: "品类", Sections: []topicConclusionBlock{{Heading: "毛利", Items: []string{s}}}}
	}
	check := checkConclusionNumbers(text("空调毛利率为 0.26%，冰箱为 0.31%。"), ledger, numberCheckEnforce)
	if check.Status != numberCheckUnmatched || len(check.Misattributed) != 2 || check.Matched != check.Total {
		t.Fatalf("bare ratios must be flagged: %+v", check)
	}
	if src := check.Misattributed[0].Source; !strings.Contains(src, "应为 26%") || !strings.Contains(src, "毛利率") {
		t.Fatalf("hint must give the percent and the column: %s", src)
	}
	check = checkConclusionNumbers(text("空调毛利率为 26.35%，冰箱为 31%。"), ledger, numberCheckEnforce)
	if check.Status != numberCheckPassed || len(check.Misattributed) != 0 {
		t.Fatalf("scaled percents must pass: %+v", check)
	}
	// 单位已是 % 的列存放的就是百分数，0.32% 是正确写法。
	check = checkConclusionNumbers(text("不良率为 0.32%。"), ledger, numberCheckEnforce)
	if check.Status != numberCheckPassed {
		t.Fatalf("percent-unit column must pass as written: %+v", check)
	}
	if got := fractionColumns(rows, cols); !got["margin"] || got["defect"] || got["sales"] {
		t.Fatalf("fraction columns: %v", got)
	}
	// 数值超出 ±1 的比率列已是百分数。
	if got := fractionColumns([]body{{"margin": "26.5"}, {"margin": "0.5"}}, cols); got["margin"] {
		t.Fatalf("percent-valued rate column marked as fraction: %v", got)
	}
}
