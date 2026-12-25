package platform

import (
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
	// 从实际期间自关联核对基期值，避免只测试独立格式化函数。
	compare := func(in, base, mode string) (*processedDataset, error) {
		data := channelWeeks()
		data.Rows = []body{{"WEEK": in, "GMV": "10"}}
		if base != "" {
			data.Rows = append(data.Rows, body{"WEEK": base, "GMV": "4"})
		}
		return executeMCPProcess("p1", data, mcpProcessDatasetArgs{Steps: []mcpProcessStep{{Op: "compare_period", Period: "WEEK", Mode: mode, Fields: []string{"GMV"}}}})
	}
	for _, c := range cases {
		got, err := compare(c.in, c.want, c.mode)
		if err != nil || len(got.Rows) != 2 || cellText(got.Rows[0][map[string]string{"mom": "GMV_上期", "yoy": "GMV_同期"}[c.mode]]) != "4" {
			t.Error(c, err)
		}
	}
	for _, bad := range []string{"", "11月", "2026-13", "2026-W60", "本期", "2026-02-30"} {
		if _, err := compare(bad, "", "mom"); err == nil {
			t.Error("accepted invalid period", bad)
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
	res := h.processDataset(raw)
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
	if inv, _ := h.processDataset(raw).StructuredContent.(body)["invariants"].(body); inv == nil {
		t.Fatal("pivot sum of a rate not flagged")
	}
	raw, _ = json.Marshal(mcpProcessDatasetArgs{Dataset: "d1", Steps: []mcpProcessStep{
		{Op: "aggregate", GroupBy: []string{"CHANNEL"}, Metrics: []mcpDatasetMetric{{Alias: "转化率", Op: "ratio_of_sums", Field: "PAYUSERS", Denominator: "VISITORS", Scale: 100}}},
	}})
	if inv := h.processDataset(raw).StructuredContent.(body)["invariants"]; inv != nil {
		t.Fatalf("ratio_of_sums flagged: %+v", inv)
	}
}

// TestWindowRuns checks run_id / run_length on the energy scene's 东郊站
// (capacity 100, heavy at >= 80%): runs 9–11 (3 hours) and 18–21 (4 hours).
// The hour after a run (12, 22) is not part of it — the off-by-one a
// cumsum-built segmentation made — and a filter plus aggregate gives each
// run's length and its first and last hour.
func TestWindowRuns(t *testing.T) {
	loads := []int{40, 35, 32, 30, 30, 34, 45, 60, 72, 82, 85, 80, 70, 66, 64, 68, 74, 78, 81, 90, 88, 84, 60, 48}
	in := conclusionDatasetInput{ID: "d1", Columns: []engine.Column{
		{Field: "STATION", Type: "string"}, {Field: "HOUR", Type: "integer"}, {Field: "LOAD", Type: "decimal"}, {Field: "CAP", Type: "decimal"},
	}}
	for _, h := range []int{23, 5, 12, 9, 22, 18, 0, 11, 21, 10, 20, 19, 1, 2, 3, 4, 6, 7, 8, 13, 14, 15, 16, 17} {
		in.Rows = append(in.Rows, body{"STATION": "东郊站", "HOUR": json.Number(fmt.Sprint(h)), "LOAD": json.Number(fmt.Sprint(loads[h])), "CAP": json.Number("100")})
	}
	p := runSteps(t, in,
		mcpProcessStep{Op: "derive", Field: "重载", Expr: "{LOAD} / {CAP} * 100 >= 80"},
		mcpProcessStep{Op: "window", PartitionBy: []string{"STATION"}, OrderBy: []mcpDatasetOrder{{Field: "HOUR"}},
			Windows: []mcpWindowFunc{{Alias: "段号", Fn: "run_id", Field: "重载"}, {Alias: "段长", Fn: "run_length", Field: "重载"}}},
	)
	for hour, want := range map[string][2]string{"9": {"1", "3"}, "11": {"1", "3"}, "12": {"", ""}, "18": {"2", "4"}, "21": {"2", "4"}, "22": {"", ""}} {
		at := body{"STATION": "东郊站", "HOUR": hour}
		if got := [2]string{cell(t, p, at, "段号"), cell(t, p, at, "段长")}; got != want {
			t.Errorf("hour %s: run %v, want %v", hour, got, want)
		}
	}
	runs := runSteps(t, in,
		mcpProcessStep{Op: "derive", Field: "重载", Expr: "{LOAD} / {CAP} * 100 >= 80"},
		mcpProcessStep{Op: "window", PartitionBy: []string{"STATION"}, OrderBy: []mcpDatasetOrder{{Field: "HOUR"}},
			Windows: []mcpWindowFunc{{Alias: "段号", Fn: "run_id", Field: "重载"}}},
		mcpProcessStep{Op: "filter", Conditions: []mcpDatasetFilter{{Field: "段号", Op: "is_not_null"}}},
		mcpProcessStep{Op: "aggregate", GroupBy: []string{"STATION", "段号"}, Metrics: []mcpDatasetMetric{
			{Op: "count", Alias: "小时数"}, {Op: "min", Field: "HOUR", Alias: "起"}, {Op: "max", Field: "HOUR", Alias: "止"}}},
	)
	if got := [3]string{cell(t, runs, body{"段号": "2"}, "小时数"), cell(t, runs, body{"段号": "2"}, "起"), cell(t, runs, body{"段号": "2"}, "止")}; got != [3]string{"4", "18", "21"} {
		t.Fatalf("second run %v", got)
	}
	if _, err := executeMCPProcess("p1", in, mcpProcessDatasetArgs{Steps: []mcpProcessStep{
		{Op: "window", Windows: []mcpWindowFunc{{Alias: "n", Fn: "run_id", Field: "LOAD"}}}}}); err == nil {
		t.Fatal("run_id without orderBy accepted")
	}
}
