package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// channelWeeks is per-channel weekly sales over three weeks across a year
// boundary, with a rate column (转化率) that must not be summed.
func channelWeeks() conclusionDatasetInput {
	row := func(ch, wk string, gmv, users, visitors int) body {
		return body{"CHANNEL": ch, "WEEK": wk, "GMV": json.Number(fmt.Sprint(gmv)), "PAYUSERS": json.Number(fmt.Sprint(users)),
			"VISITORS": json.Number(fmt.Sprint(visitors)), "CVR": json.Number(fmt.Sprintf("%.2f", float64(users)/float64(visitors)*100))}
	}
	return conclusionDatasetInput{ID: "d1", Name: "渠道周数据", Columns: []engine.Column{
		{Field: "CHANNEL", Type: "string"}, {Field: "WEEK", Type: "string"}, {Field: "GMV", Type: "decimal"},
		{Field: "PAYUSERS", Type: "integer"}, {Field: "VISITORS", Type: "integer"}, {Field: "CVR", Label: "转化率", Type: "decimal"},
	}, Rows: []body{
		row("直播", "2025-W52", 100, 30, 1000), row("直播", "2026-W01", 150, 45, 1500), row("直播", "2026-W02", 120, 24, 1200),
		row("搜索", "2025-W52", 200, 20, 400), row("搜索", "2026-W01", 180, 18, 600), row("搜索", "2026-W02", 0, 0, 500),
	}}
}

// runSteps executes steps on a dataset and fails on error.
func runSteps(t *testing.T, in conclusionDatasetInput, steps ...mcpProcessStep) *processedDataset {
	t.Helper()
	p, err := executeMCPProcess("p1", in, mcpProcessDatasetArgs{Steps: steps})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// cell finds the row whose key fields match and returns field as text.
func cell(t *testing.T, p *processedDataset, match body, field string) string {
	t.Helper()
	for _, r := range p.Rows {
		ok := true
		for k, v := range match {
			if cellText(r[k]) != v {
				ok = false
			}
		}
		if ok {
			return cellText(r[field])
		}
	}
	t.Fatalf("no row %v", match)
	return ""
}

func TestPreviousPeriodFormats(t *testing.T) {
	cases := []struct{ in, mode, want string }{
		{"2026-11", "mom", "2026-10"}, {"2026-01", "mom", "2025-12"}, {"2026-11", "yoy", "2025-11"},
		{"202601", "mom", "202512"}, {"2026/3", "mom", "2026/2"}, {"2026年1月", "mom", "2025年12月"},
		{"2026-W01", "mom", "2025-W52"}, {"2021-W01", "mom", "2020-W53"}, {"2026W48", "mom", "2026W47"}, {"2026-W53", "yoy", "2025-W52"},
		{"2026Q1", "mom", "2025Q4"}, {"2026-Q3", "yoy", "2025-Q3"},
		{"2026", "mom", "2025"}, {"2026-03-01", "mom", "2026-02-28"}, {"2024-02-29", "yoy", "2023-02-28"},
	}
	for _, c := range cases {
		got, ok := previousPeriod(c.in, c.mode)
		if !ok || got != c.want {
			t.Errorf("previousPeriod(%q, %s) = %q %v, want %q", c.in, c.mode, got, ok, c.want)
		}
	}
	for _, bad := range []string{"", "11月", "2026-13", "2026-W60", "本期"} {
		if got, ok := previousPeriod(bad, "mom"); ok {
			t.Errorf("previousPeriod(%q) = %q, want unrecognized", bad, got)
		}
	}
}

func TestComparePeriodAcrossYearAndZeroBase(t *testing.T) {
	p := runSteps(t, channelWeeks(),
		mcpProcessStep{Op: "compare_period", Period: "WEEK", Mode: "mom", PartitionBy: []string{"CHANNEL"}, Fields: []string{"GMV"}},
		mcpProcessStep{Op: "filter", Conditions: []mcpDatasetFilter{{Field: "WEEK", Op: "eq", Value: "2026-W01"}}})
	// 直播 150 vs 100 (2025-W52, across the year): +50%; 搜索 180 vs 200: -10%.
	if got := cell(t, p, body{"CHANNEL": "直播"}, "GMV_环比"); got != "50" {
		t.Fatalf("直播 环比 = %s", got)
	}
	if got := cell(t, p, body{"CHANNEL": "搜索"}, "GMV_上期"); got != "200" {
		t.Fatalf("搜索 上期 = %s", got)
	}
	// Lineage stays the row's own source row: the 2026-W01 rows only.
	for _, l := range p.Lineage {
		if len(l) != 1 || (l[0] != 2 && l[0] != 5) {
			t.Fatalf("lineage %v", p.Lineage)
		}
	}
	// The first week has no base: empty, not zero.
	all := runSteps(t, channelWeeks(), mcpProcessStep{Op: "compare_period", Period: "WEEK", Mode: "mom", PartitionBy: []string{"CHANNEL"}, Fields: []string{"GMV"}})
	if got := cell(t, all, body{"CHANNEL": "直播", "WEEK": "2025-W52"}, "GMV_环比"); got != "" {
		t.Fatalf("first week change = %q", got)
	}
	// Ambiguous keys are refused instead of picking a row.
	if _, err := executeMCPProcess("p1", channelWeeks(), mcpProcessDatasetArgs{Steps: []mcpProcessStep{
		{Op: "compare_period", Period: "WEEK", Mode: "mom", Fields: []string{"GMV"}}}}); err == nil || !strings.Contains(err.Error(), "partitionBy") {
		t.Fatalf("err = %v", err)
	}
}

func TestWindowFunctions(t *testing.T) {
	p := runSteps(t, channelWeeks(), mcpProcessStep{Op: "window", PartitionBy: []string{"CHANNEL"},
		OrderBy: []mcpDatasetOrder{{Field: "WEEK"}},
		Windows: []mcpWindowFunc{
			{Alias: "序号", Fn: "row_number"}, {Alias: "累计GMV", Fn: "cumsum", Field: "GMV"},
			{Alias: "上周GMV", Fn: "lag", Field: "GMV"}, {Alias: "占比", Fn: "share", Field: "GMV"},
			{Alias: "排名", Fn: "rank"}, {Alias: "渠道合计", Fn: "partition_sum", Field: "GMV"},
		}})
	at := body{"CHANNEL": "直播", "WEEK": "2026-W02"}
	for field, want := range map[string]string{"序号": "3", "累计GMV": "370", "上周GMV": "150", "渠道合计": "370"} {
		if got := cell(t, p, at, field); got != want {
			t.Errorf("%s = %s, want %s", field, got, want)
		}
	}
	if got := cell(t, p, body{"CHANNEL": "直播", "WEEK": "2025-W52"}, "上周GMV"); got != "" {
		t.Errorf("first lag = %q", got)
	}
	// 搜索 shares: 200/380.
	if got := cell(t, p, body{"CHANNEL": "搜索", "WEEK": "2025-W52"}, "占比"); !strings.HasPrefix(got, "52.63") {
		t.Errorf("share = %s", got)
	}
	// Rows keep their input order and lineage.
	if len(p.Rows) != 6 || cellText(p.Rows[0]["WEEK"]) != "2025-W52" || p.Lineage[4][0] != 5 {
		t.Fatalf("rows %v lineage %v", p.Rows, p.Lineage)
	}
	// Ranking without an order is refused.
	if _, err := executeMCPProcess("p1", channelWeeks(), mcpProcessDatasetArgs{Steps: []mcpProcessStep{
		{Op: "window", Windows: []mcpWindowFunc{{Alias: "n", Fn: "rank"}}}}}); err == nil {
		t.Fatal("rank without orderBy accepted")
	}
}

func TestRatioOfSumsAndPivot(t *testing.T) {
	p := runSteps(t, channelWeeks(), mcpProcessStep{Op: "aggregate", GroupBy: []string{"CHANNEL"}, Metrics: []mcpDatasetMetric{
		{Alias: "整体转化率", Op: "ratio_of_sums", Field: "PAYUSERS", Denominator: "VISITORS", Scale: 100},
		{Alias: "平均转化率", Op: "avg", Field: "CVR"},
	}})
	// 搜索: 38/1500 = 2.5333%; the average of rates is 3.27 — different.
	if got := cell(t, p, body{"CHANNEL": "搜索"}, "整体转化率"); !strings.HasPrefix(got, "2.5333") {
		t.Fatalf("ratio_of_sums = %s", got)
	}
	// Median: 直播 GMV 100, 150, 120 → 120; 搜索 200, 180, 0 → 180; the
	// pivot takes median too.
	md := runSteps(t, channelWeeks(), mcpProcessStep{Op: "aggregate", GroupBy: []string{"CHANNEL"}, Metrics: []mcpDatasetMetric{{Alias: "中位GMV", Op: "median", Field: "GMV"}}})
	if a, b := cell(t, md, body{"CHANNEL": "直播"}, "中位GMV"), cell(t, md, body{"CHANNEL": "搜索"}, "中位GMV"); a != "120" || b != "180" {
		t.Fatalf("median = %s, %s", a, b)
	}
	all := runSteps(t, channelWeeks(), mcpProcessStep{Op: "aggregate", Metrics: []mcpDatasetMetric{{Alias: "m", Op: "median", Field: "GMV"}}})
	if got := all.Rows[0]["m"]; cellText(got) != "135" { // 0,100,120,150,180,200 → (120+150)/2
		t.Fatalf("overall median = %v", got)
	}
	pv := runSteps(t, channelWeeks(), mcpProcessStep{Op: "pivot", GroupBy: []string{"CHANNEL"}, Field: "WEEK", Prefix: "GMV_",
		Metrics: []mcpDatasetMetric{{Op: "sum", Field: "GMV"}}})
	if got := cell(t, pv, body{"CHANNEL": "搜索"}, "GMV_2026-W01"); got != "180" {
		t.Fatalf("pivot cell = %s", got)
	}
	if len(pv.Columns) != 4 || len(pv.Lineage[0]) != 3 {
		t.Fatalf("columns %v lineage %v", pv.Columns, pv.Lineage)
	}
}

func TestInvariantsCatchRatesInNewOperatorsImmediately(t *testing.T) {
	in := channelWeeks()
	h := newRuleConfigMCPHandler(&unitAnalysisJob{title: "渠道", inputs: []conclusionDatasetInput{in}})
	raw, _ := json.Marshal(mcpProcessDatasetArgs{Dataset: "d1", Steps: []mcpProcessStep{
		{Op: "window", PartitionBy: []string{"CHANNEL"}, OrderBy: []mcpDatasetOrder{{Field: "WEEK"}}, Windows: []mcpWindowFunc{{Alias: "累计转化率", Fn: "cumsum", Field: "CVR"}}},
	}})
	res := h.call(context.Background(), "process_dataset", raw)
	if res.IsError {
		t.Fatalf("%+v", res.StructuredContent)
	}
	inv, _ := res.StructuredContent.(body)["invariants"].(body)
	if inv == nil || !strings.Contains(fmt.Sprint(inv["failures"]), invariantRateSummed) {
		t.Fatalf("invariants = %+v", inv)
	}
	// A pivot summing a rate is caught too; ratio_of_sums is not flagged.
	raw, _ = json.Marshal(mcpProcessDatasetArgs{Dataset: "d1", Steps: []mcpProcessStep{
		{Op: "pivot", GroupBy: []string{"CHANNEL"}, Field: "WEEK", Metrics: []mcpDatasetMetric{{Op: "sum", Field: "CVR"}}},
	}})
	if inv, _ := h.call(context.Background(), "process_dataset", raw).StructuredContent.(body)["invariants"].(body); inv == nil {
		t.Fatal("pivot sum of a rate not flagged")
	}
	raw, _ = json.Marshal(mcpProcessDatasetArgs{Dataset: "d1", Steps: []mcpProcessStep{
		{Op: "aggregate", GroupBy: []string{"CHANNEL"}, Metrics: []mcpDatasetMetric{{Alias: "转化率", Op: "ratio_of_sums", Field: "PAYUSERS", Denominator: "VISITORS", Scale: 100}}},
	}})
	if inv := h.call(context.Background(), "process_dataset", raw).StructuredContent.(body)["invariants"]; inv != nil {
		t.Fatalf("ratio_of_sums flagged: %+v", inv)
	}
}
