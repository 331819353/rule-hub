package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// ticketDataset is a small closed/open ticket table used by the processing tests.
func ticketDataset() conclusionDatasetInput {
	return conclusionDatasetInput{
		ID:      "d1",
		Dataset: "tickets",
		Section: "s1",
		Unit:    "工单分析",
		Name:    "工单明细",
		Columns: []engine.Column{
			{Field: "region", Label: "区域", Type: "string"},
			{Field: "status", Label: "状态", Type: "string"},
			{Field: "created_at", Label: "创建时间", Type: "timestamp"},
			{Field: "closed_at", Label: "结案时间", Type: "timestamp"},
			{Field: "amount", Label: "金额", Type: "decimal"},
			{Field: "target", Label: "目标", Type: "decimal"},
		},
		Rows: []body{
			{"region": "华东", "status": "closed", "created_at": "2026-12-01 08:00:00", "closed_at": "2026-12-03 08:00:00", "amount": json.Number("120"), "target": json.Number("100")},
			{"region": "华东", "status": "open", "created_at": "2026-12-02 08:00:00", "closed_at": nil, "amount": json.Number("80"), "target": json.Number("100")},
			{"region": "华南", "status": "closed", "created_at": "2026-12-01 00:00:00", "closed_at": "2026-12-01 12:00:00", "amount": json.Number("50"), "target": json.Number("0")},
			{"region": "华东", "status": "closed", "created_at": "2026-12-04 00:00:00", "closed_at": "2026-12-05 00:00:00", "amount": json.Number("30"), "target": json.Number("60")},
			{"region": "华北", "status": "closed", "created_at": "2026-12-02 00:00:00", "closed_at": "2026-12-06 00:00:00", "amount": json.Number("10"), "target": json.Number("40")},
		},
	}
}

func intPtr(v int) *int { return &v }

func TestProcessDatasetFilterDeriveAggregateSortKeepsLineage(t *testing.T) {
	p, err := executeMCPProcess("p1", ticketDataset(), mcpProcessDatasetArgs{
		Dataset: "d1",
		Name:    "已结案工单按区域",
		Steps: []mcpProcessStep{
			{Op: "filter", RuleRef: "L1", Conditions: []mcpDatasetFilter{{Field: "状态", Op: "eq", Value: "closed"}}},
			{Op: "derive", RuleRef: "L2", Field: "处理天数", Expr: "days_between({创建时间}, {结案时间})"},
			{Op: "derive", RuleRef: "L2", Field: "达成率", Expr: "round({金额} / {目标} * 100, 2)"},
			{Op: "aggregate", RuleRef: "L3", GroupBy: []string{"区域"}, Metrics: []mcpDatasetMetric{
				{Alias: "工单数", Op: "count"},
				{Alias: "平均处理天数", Op: "avg", Field: "处理天数"},
				{Alias: "金额合计", Op: "sum", Field: "金额"},
			}},
			{Op: "sort", OrderBy: []mcpDatasetOrder{{Field: "金额合计", Direction: "desc"}}},
		},
	})
	if err != nil {
		t.Fatalf("process failed: %v", err)
	}
	// Step log: filter drops the open ticket, derives keep rows, aggregate makes 3 regions.
	wantRows := [][2]int{{5, 4}, {4, 4}, {4, 4}, {4, 3}, {3, 3}}
	for i, step := range p.Steps {
		if step.InputRows != wantRows[i][0] || step.OutputRows != wantRows[i][1] {
			t.Fatalf("step %d rows = %d→%d, want %v", i+1, step.InputRows, step.OutputRows, wantRows[i])
		}
	}
	if p.Steps[0].RuleRef != "L1" || p.Steps[0].Detail["droppedRows"] != 1 {
		t.Fatalf("unexpected filter log: %+v", p.Steps[0])
	}
	// Division by zero (华南 target 0) yields null rather than a fabricated value.
	if p.Steps[2].Detail["nullRows"] != 1 {
		t.Fatalf("expected one null 达成率 from division by zero, got %+v", p.Steps[2].Detail)
	}
	if len(p.Rows) != 3 {
		t.Fatalf("want 3 groups, got %d", len(p.Rows))
	}
	east := p.Rows[0]
	if east["region"] != "华东" || east["工单数"] != 2 || east["金额合计"] != "150" || east["平均处理天数"] != "1.5" {
		t.Fatalf("unexpected 华东 group: %+v", east)
	}
	// Lineage: the 华东 group comes from source rows 1 and 4 (row 2 was open).
	if !slices.Equal(p.Lineage[0], []int{1, 4}) {
		t.Fatalf("华东 lineage = %v, want [1 4]", p.Lineage[0])
	}
	if p.Source != "d1" || p.Input != "d1" {
		t.Fatalf("unexpected source/input: %s/%s", p.Source, p.Input)
	}
}

func TestProcessDatasetChainedLineageAndCases(t *testing.T) {
	first, err := executeMCPProcess("p1", ticketDataset(), mcpProcessDatasetArgs{
		Steps: []mcpProcessStep{
			{Op: "filter", RuleRef: "L1", Match: "any", Conditions: []mcpDatasetFilter{
				{Field: "region", Op: "eq", Value: "华南"},
				{Field: "region", Op: "eq", Value: "华北"},
			}},
			{Op: "derive", RuleRef: "L2", Field: "金额等级", Cases: []mcpDeriveCase{
				{When: []mcpDatasetFilter{{Field: "amount", Op: "gte", Value: 50}}, Value: "高"},
			}, Default: "低"},
			{Op: "derive", Field: "区域副本", Cases: []mcpDeriveCase{
				{When: []mcpDatasetFilter{{Field: "region", Op: "is_not_null"}}, Value: "{区域}"},
			}},
		},
	})
	if err != nil {
		t.Fatalf("first process failed: %v", err)
	}
	if len(first.Rows) != 2 || first.Rows[0]["金额等级"] != "高" || first.Rows[1]["金额等级"] != "低" || first.Rows[1]["区域副本"] != "华北" {
		t.Fatalf("unexpected first rows: %+v", first.Rows)
	}
	if !slices.Equal(first.Lineage[0], []int{3}) || !slices.Equal(first.Lineage[1], []int{5}) {
		t.Fatalf("unexpected first lineage: %v", first.Lineage)
	}

	// Processing p1 again still maps rows to the original d1 rows.
	second, err := executeMCPProcess("p2", first.asInput(), mcpProcessDatasetArgs{
		Steps: []mcpProcessStep{
			{Op: "sort", OrderBy: []mcpDatasetOrder{{Field: "amount"}}},
			{Op: "select", Fields: []string{"区域", "金额等级"}},
			{Op: "limit", Count: 1},
		},
	})
	if err != nil {
		t.Fatalf("second process failed: %v", err)
	}
	if second.Input != "p1" || second.Source != "d1" || second.SourceName != "工单明细" {
		t.Fatalf("unexpected chain identity: input=%s source=%s name=%s", second.Input, second.Source, second.SourceName)
	}
	if len(second.Rows) != 1 || len(second.Rows[0]) != 2 || second.Rows[0]["region"] != "华北" || !slices.Equal(second.Lineage[0], []int{5}) {
		t.Fatalf("unexpected chained result: rows=%+v lineage=%v", second.Rows, second.Lineage)
	}
}

func TestProcessDatasetRejectsInvalidSteps(t *testing.T) {
	cases := []struct {
		name string
		step mcpProcessStep
		want string
	}{
		{"unknown op", mcpProcessStep{Op: "unpivot"}, "unsupported op"},
		{"unknown filter field", mcpProcessStep{Op: "filter", Conditions: []mcpDatasetFilter{{Field: "nope", Op: "eq", Value: 1}}}, "unknown field"},
		{"derive existing field", mcpProcessStep{Op: "derive", Field: "金额", Expr: "{金额} * 2"}, "already exists"},
		{"derive bad expr", mcpProcessStep{Op: "derive", Field: "x", Expr: "{金额} * "}, "expr"},
		{"derive unknown function", mcpProcessStep{Op: "derive", Field: "x", Expr: "sqrt({金额})"}, "unsupported function"},
		{"derive both forms", mcpProcessStep{Op: "derive", Field: "x", Expr: "1", Cases: []mcpDeriveCase{{When: []mcpDatasetFilter{{Field: "region", Op: "is_null"}}, Value: 1}}}, "exactly one"},
		{"aggregate no metrics", mcpProcessStep{Op: "aggregate", GroupBy: []string{"region"}}, "at least one metric"},
		{"duplicate alias", mcpProcessStep{Op: "aggregate", GroupBy: []string{"region"}, Metrics: []mcpDatasetMetric{{Alias: "region", Op: "count"}}}, "duplicate"},
		{"limit zero", mcpProcessStep{Op: "limit"}, "count >= 1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := executeMCPProcess("p1", ticketDataset(), mcpProcessDatasetArgs{Steps: []mcpProcessStep{tc.step}})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
	if _, err := executeMCPProcess("p1", ticketDataset(), mcpProcessDatasetArgs{}); err == nil {
		t.Fatal("expected error for empty steps")
	}
}

func TestMCPExprArithmeticRoundingAndNulls(t *testing.T) {
	cols := []engine.Column{{Field: "a", Label: "甲"}, {Field: "b", Label: "乙"}}
	resolve := func(name string) (string, bool) { return resolveDatasetColumn(cols, nil, name) }
	cases := []struct {
		expr string
		row  body
		want string
		null bool
	}{
		{"{甲} + {乙} * 2", body{"a": "1", "b": "3"}, "7", false},
		{"({甲} + {乙}) * 2", body{"a": "1", "b": "3"}, "8", false},
		{"-{甲} / 4", body{"a": "1", "b": "0"}, "-0.25", false},
		{"round(2 / 3 * 100, 2)", body{}, "66.67", false},
		{"round(-2.5)", body{}, "-3", false},
		{"abs({甲} - {乙})", body{"a": "1", "b": "3"}, "2", false},
		{"{甲} / {乙}", body{"a": "1", "b": "0"}, "", true},
		{"{甲} + 1", body{"a": nil}, "", true},
		{"hours_between({甲}, {乙})", body{"a": "2026-12-01 08:00:00", "b": "2026-12-01 20:30:00"}, "12.5", false},
		// null is the empty value; is_null / is_not_null test for it and are never empty.
		{"if({乙} == 0, null, {甲} / {乙})", body{"a": "1", "b": "0"}, "", true},
		{"if({乙} == 0, null, {甲} / {乙})", body{"a": "1", "b": "4"}, "0.25", false},
		{"is_null({甲} / {乙})", body{"a": "1", "b": "0"}, "1", false},
		{"is_null({甲})", body{"a": "2"}, "0", false},
		{"is_not_null({甲})", body{"a": nil}, "0", false},
		// 文字字段有内容就不为空，空文本为空；与筛选条件的 is_null 一致。
		{"is_not_null({甲})", body{"a": "收入-3%"}, "1", false},
		{"is_null({甲}) == 0", body{"a": "收入-3%"}, "1", false},
		{"is_null({甲})", body{"a": ""}, "1", false},
		{"if(is_not_null({甲}), {甲}, 0)", body{"a": "5"}, "5", false},
	}
	for _, tc := range cases {
		node, _, err := compileMCPExpr(tc.expr, resolve)
		if err != nil {
			t.Fatalf("%s: compile error %v", tc.expr, err)
		}
		v, ok := node.eval(tc.row)
		if tc.null {
			if ok {
				t.Fatalf("%s: want null, got %s", tc.expr, formatRatValue(v))
			}
			continue
		}
		if !ok || formatRatValue(v) != tc.want {
			t.Fatalf("%s: got %v (ok=%v), want %s", tc.expr, v, ok, tc.want)
		}
	}
}

// TestMCPExprIsNullHint checks that SQL-style 「is null」 is refused with the
// function form named, and that is_null takes exactly one argument.
func TestMCPExprIsNullHint(t *testing.T) {
	cols := []engine.Column{{Field: "a", Label: "甲"}}
	resolve := func(name string) (string, bool) { return resolveDatasetColumn(cols, nil, name) }
	if _, _, err := compileMCPExpr("{甲} is null", resolve); err == nil || !strings.Contains(err.Error(), "is_null({字段})") {
		t.Fatalf("want is_null hint, got %v", err)
	}
	if _, _, err := compileMCPExpr("is_null({甲}, 1)", resolve); err == nil {
		t.Fatal("is_null with two arguments must be refused")
	}
}

func TestRuleConfigHandlerProcessQueryAndCiteProcessedRows(t *testing.T) {
	job := &unitAnalysisJob{
		title:  "工单分析",
		design: "按区域看结案情况",
		logic:  []engine.AgentRule{{RuleID: "r1", Name: "只看结案", Enabled: true, Instruction: "只统计已结案工单"}},
		inputs: []conclusionDatasetInput{ticketDataset()},
		ids:    map[string]string{"tickets": "d1"},
	}
	h := newRuleConfigMCPHandler(job)
	ctx := context.Background()

	// get_unit_context numbers the logic cards so steps can cite them.
	ctxResult := h.call(ctx, "get_unit_context", json.RawMessage(`{}`))
	cards := ctxResult.StructuredContent.(body)["polishedRules"].(body)["logicCards"].([]body)
	if len(cards) == 0 || cards[0]["id"] != "L1" {
		t.Fatalf("logic cards lack ids: %+v", cards)
	}

	raw, _ := json.Marshal(mcpProcessDatasetArgs{
		Dataset: "d1",
		Name:    "已结案工单",
		Steps:   []mcpProcessStep{{Op: "filter", RuleRef: "L1", Conditions: []mcpDatasetFilter{{Field: "status", Op: "eq", Value: "closed"}}}},
		Limit:   intPtr(2),
	})
	res := h.processDataset(raw)
	if res.IsError {
		t.Fatalf("process_dataset failed: %+v", res.StructuredContent)
	}
	out := res.StructuredContent.(body)
	rows := out["rows"].([]body)
	if out["dataset"] != "p1" || out["rowCount"] != 4 || len(rows) != 2 || rows[1]["_row"] != 2 || !slices.Equal(rows[1]["_src"].([]int), []int{3}) {
		t.Fatalf("unexpected process response: %+v", out)
	}

	// query_dataset works on the processed dataset.
	q := h.call(ctx, "query_dataset", json.RawMessage(`{"dataset":"p1","groupBy":["region"],"metrics":[{"alias":"n","op":"count"}]}`))
	if q.IsError || q.StructuredContent.(body)["totalGroups"] != 3 {
		t.Fatalf("query on p1 failed: %+v", q.StructuredContent)
	}

	// Unknown dataset errors list the processed datasets too.
	bad := h.processDataset(json.RawMessage(`{"dataset":"p9","steps":[{"op":"limit","count":1}]}`))
	if !bad.IsError || !strings.Contains(bad.StructuredContent.(body)["error"].(string), "p1 (已结案工单)") {
		t.Fatalf("expected unknown dataset error listing p1, got %+v", bad.StructuredContent)
	}

	// Citing p1 row 2 resolves to source row 3 of d1.
	submit := h.call(ctx, "submit_unit_conclusion", json.RawMessage(`{
		"title":"结案情况","sections":[{"heading":"概况","layout":"bullets","items":["已结案 4 单"]}],
		"references":[{"dataset":"p1","row":2}]}`))
	if submit.IsError {
		t.Fatalf("submit failed: %+v", submit.StructuredContent)
	}
	returned := submit.StructuredContent.(body)["conclusion"].(*topicConclusionReport)
	if len(returned.ProcessedDatasets) != 0 {
		t.Fatal("conclusion returned to the agent must not carry processed datasets")
	}
	report := h.acceptedReport()
	if report == nil || len(report.Evidence) != 1 {
		t.Fatalf("unexpected accepted report: %+v", report)
	}
	ev := report.Evidence[0]
	if ev.ID != "p1.2" || ev.SourceDataset != "d1" || !slices.Equal(ev.SourceRows, []int{3}) || ev.SourceRowCount != 1 || ev.Data["region"] != "华南" {
		t.Fatalf("unexpected processed evidence: %+v", ev)
	}
	if len(report.ProcessedDatasets) != 1 {
		t.Fatalf("accepted report should keep 1 processed dataset, got %d", len(report.ProcessedDatasets))
	}
	summary := report.ProcessedDatasets[0]
	if summary.ID != "p1" || summary.RowCount != 4 || len(summary.Rows) != 4 || len(summary.Steps) != 1 || !slices.Equal(summary.RowSources[0], []int{1}) {
		t.Fatalf("unexpected processed summary: %+v", summary)
	}

	// The public conclusion payload never includes processed datasets.
	encoded, _ := json.Marshal(conclusionPayloadFromReport(report))
	if strings.Contains(string(encoded), "processedDatasets") {
		t.Fatalf("public payload leaked processed datasets: %s", encoded)
	}
}

// TestMCPExprTextLiterals: quoted text compares a field's category by == or
// != (ASCII or Chinese quotes); other uses are rejected at compile time.
func TestMCPExprTextLiterals(t *testing.T) {
	cols := []engine.Column{{Field: "flag", Label: "首亏判定"}, {Field: "v", Label: "利润"}}
	resolve := func(name string) (string, bool) { return resolveDatasetColumn(cols, nil, name) }
	row := body{"flag": "年内首次亏损", "v": "-981"}
	for expr, want := range map[string]bool{
		`{利润} < 0 and {首亏判定} == "年内首次亏损"`: true,
		`{首亏判定} != '年内首次亏损'`:              false,
		`"年内首次亏损" = {首亏判定}`:               true,
		`{首亏判定} == “增亏”`:                  false,
	} {
		node, _, err := compileMCPExpr(expr, resolve)
		if err != nil {
			t.Fatalf("%s: %v", expr, err)
		}
		if got := mcpExprHolds(node.eval(row)); got != want {
			t.Fatalf("%s = %v, want %v", expr, got, want)
		}
	}
	if node, _, _ := compileMCPExpr(`{首亏判定} == "x"`, resolve); mcpExprHolds(node.eval(body{"flag": nil})) {
		t.Fatal("null field must not equal text")
	}
	for _, bad := range []string{`{首亏判定} > "a"`, `"a" == "b"`, `{利润} + "a" == 1`, `{首亏判定} == "a`} {
		if _, _, err := compileMCPExpr(bad, resolve); err == nil {
			t.Fatalf("%s should not compile", bad)
		}
	}
}

// TestExprRewriteHints 确认超长与误写文字的表达式会附上可执行的改法，且字数变化能从错误中看出；
// 条件与取值的改法不同，其他错误不附加说明。
func TestExprRewriteHints(t *testing.T) {
	columns := []engine.Column{{Field: "v", Label: "利润"}}
	rows := []processedRow{{data: body{"v": "1"}, src: []int{1}}}
	long := "{利润}" + strings.Repeat(" + {利润}", mcpExprMaxLength/7+1)
	derive := func(expr string) string {
		_, _, _, err := processDerive(rows, columns, mcpProcessStep{Op: "derive", Field: "结果", Expr: expr})
		if err == nil {
			t.Fatalf("%.40s should be rejected", expr)
		}
		return err.Error()
	}
	for expr, want := range map[string][]string{
		long:                       {fmt.Sprintf("%d characters", len([]rune(long))), fmt.Sprintf("at most %d", mcpExprMaxLength), "拆成多个 derive 步骤", "cases"},
		`if({利润} > 0, "盈利", "亏损")`: {"by == or !=", "cases + default"},
	} {
		got := derive(expr)
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Fatalf("error %q should contain %q", got, w)
			}
		}
	}
	if got := derive("{成本} + 1"); strings.Contains(got, "改写") {
		t.Fatalf("unrelated error must stay as is: %s", got)
	}
	_, err := compileConditions(columns, rows, []mcpDatasetFilter{{Expr: long + " > 0"}})
	if err == nil || !strings.Contains(err.Error(), "match") || len([]rune(err.Error())) > 500 {
		t.Fatalf("condition hint: %v", err)
	}
}

// TestProcessedSummariesFullRows 确认只有预览任务保留加工结果的全部行：其他场景仍是前 100 行，
// 已被替换的结果集不展开，来源行号只保留前 100 行，超过单个结果集上限时标记截断。
func TestProcessedSummariesFullRows(t *testing.T) {
	build := func(id string, rows int, superseded string) *processedDataset {
		p := &processedDataset{ID: id, SupersededBy: superseded, Columns: []engine.Column{{Field: "n"}}}
		for i := range rows {
			p.Rows = append(p.Rows, body{"n": i})
			p.Lineage = append(p.Lineage, []int{i + 1})
		}
		return p
	}
	h := newRuleConfigMCPHandler(&unitAnalysisJob{})
	h.processed = []*processedDataset{build("p1", 250, "p2"), build("p2", 250, ""), build("p3", previewProcessedRowLimit+1, "")}
	for _, s := range h.processedSummaries() {
		if len(s.Rows) != processedSummaryRowLimit || !s.Truncated {
			t.Fatalf("%s: sample should keep %d rows, got %d", s.ID, processedSummaryRowLimit, len(s.Rows))
		}
	}
	h.job.fullRows = true
	for i, want := range []int{processedSummaryRowLimit, 250, previewProcessedRowLimit} {
		s := h.processedSummaries()[i]
		if len(s.Rows) != want || s.Truncated != (want < s.RowCount) || len(s.RowSources) != processedSummaryRowLimit {
			t.Fatalf("%s: got %d rows, truncated=%v, %d sources; want %d rows", s.ID, len(s.Rows), s.Truncated, len(s.RowSources), want)
		}
	}
}
