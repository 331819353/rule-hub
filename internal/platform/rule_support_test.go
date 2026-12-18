package platform

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// budgetDatasets returns two small sbase-style datasets: d1 revenue and d2
// profit, keyed by ENTITY with PARENT_ENTITY forming the industry tree.
func budgetDatasets() []conclusionDatasetInput {
	cols := func(metric string) []engine.Column {
		return []engine.Column{
			{Field: "ENTITY", Label: "产业", Type: "string"},
			{Field: "ENTITY_NAME", Label: "产业名称", Type: "string"},
			{Field: "PARENT_ENTITY", Label: "父产业", Type: "string"},
			{Field: metric, Label: metric, Type: "decimal"},
		}
	}
	return []conclusionDatasetInput{
		{ID: "d1", Dataset: "rev", Name: "全球收入-国内", Columns: cols("YL_SJ"), Rows: []body{
			{"ENTITY": "BU01", "ENTITY_NAME": "智家国内", "PARENT_ENTITY": nil, "YL_SJ": json.Number("1000")},
			{"ENTITY": "BU0102", "ENTITY_NAME": "制冷", "PARENT_ENTITY": "BU01", "YL_SJ": json.Number("600")},
			{"ENTITY": "BU0103", "ENTITY_NAME": "洗涤", "PARENT_ENTITY": "BU01", "YL_SJ": json.Number("400")},
		}},
		{ID: "d2", Dataset: "profit", Name: "全球利润-国内", Columns: cols("PROFIT"), Rows: []body{
			{"ENTITY": "BU0103", "ENTITY_NAME": "洗涤", "PARENT_ENTITY": "BU01", "PROFIT": json.Number("-30")},
			{"ENTITY": "BU0102", "ENTITY_NAME": "制冷", "PARENT_ENTITY": "BU01", "PROFIT": json.Number("45")},
		}},
	}
}

// TestExprComparisonsLogicAndRanges covers comparisons, and/or/not, if,
// min/max and range_min/range_max, including empty ranges and nulls.
func TestExprComparisonsLogicAndRanges(t *testing.T) {
	cols := []engine.Column{{Field: "a", Label: "甲"}, {Field: "b", Label: "乙"}, {Field: "c", Label: "丙"}}
	resolve := func(name string) (string, bool) { return resolveDatasetColumn(cols, nil, name) }
	row := body{"a": "-5980", "b": "-5761", "c": "-5000"}
	cases := []struct {
		expr string
		row  body
		want string
		null bool
	}{
		{"abs({甲}) > abs({乙})", row, "1", false},
		{"{甲} >= {乙}", row, "0", false},
		{"{甲} = -5980", row, "1", false},
		{"{甲} <> {乙}", row, "1", false},
		{"{甲} < 0 and {丙} < 0 and abs({甲}) > abs({丙})", row, "1", false},
		{"{甲} > 0 or {乙} > 0", row, "0", false},
		{"not ({甲} > 0)", row, "1", false},
		{"{甲} > 0 or {丙} > 0 or {乙} < 0", row, "1", false},
		{"if({甲} < {丙}, {丙} - {甲}, 0)", row, "980", false},
		{"min({甲}, {乙}, {丙})", row, "-5980", false},
		{"max({甲}, {乙}, {丙})", row, "-5000", false},
		{"range_min(1, 2, {甲}, {乙}, {丙})", row, "-5980", false},
		{"range_max(2, 3, {甲}, {乙}, {丙})", row, "-5000", false},
		// An empty range (the first month) has no minimum: null, so a
		// condition built on it does not hold.
		{"range_min(1, 0, {甲}, {乙}, {丙})", row, "", true},
		{"range_min(1, 2, {甲}, {乙}, {丙}) >= 0", body{"a": "3", "b": nil, "c": "1"}, "", true},
		// A null on either side of and/or counts as false.
		{"{乙} > 0 or {甲} > 0", body{"a": "1", "b": nil}, "1", false},
		{"{乙} > 0 and {甲} > 0", body{"a": "1", "b": nil}, "0", false},
		// Comparison binds looser than arithmetic.
		{"{甲} - {乙} * 2 > 0", body{"a": "5", "b": "2"}, "1", false},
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
	for _, bad := range []string{"range_min(1, 2)", "if({甲} > 0, 1)", "{甲} >", "{甲} > 0 and"} {
		if _, _, err := compileMCPExpr(bad, resolve); err == nil {
			t.Fatalf("%s: expected a compile error", bad)
		}
	}
}

// TestExprConditionsInFilterCasesAndQuery checks {"expr": …} conditions in
// filter steps, derive cases and query_dataset filters.
func TestExprConditionsInFilterCasesAndQuery(t *testing.T) {
	p, err := executeMCPProcess("p1", ticketDataset(), mcpProcessDatasetArgs{Steps: []mcpProcessStep{
		{Op: "filter", Conditions: []mcpDatasetFilter{{Expr: "{金额} >= {目标}"}}},
		{Op: "derive", Field: "档位", Cases: []mcpDeriveCase{
			{When: []mcpDatasetFilter{{Expr: "{目标} == 0"}}, Value: "无目标"},
			{When: []mcpDatasetFilter{{Field: "region", Op: "eq", Value: "华东"}, {Expr: "{金额} / {目标} >= 1.2"}}, Value: "超额"},
		}, Default: "达标"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, r := range p.Rows {
		got = append(got, r["region"].(string)+":"+r["档位"].(string))
	}
	if !slices.Equal(got, []string{"华东:超额", "华南:无目标"}) {
		t.Fatalf("unexpected rows %v", got)
	}
	if p.Steps[0].Detail["conditions"].([]body)[0]["expr"] != "{金额} >= {目标}" {
		t.Fatalf("filter log lacks the expression: %+v", p.Steps[0].Detail)
	}

	res, err := executeMCPDatasetQuery(ticketDataset(), mcpQueryDatasetArgs{Filters: []mcpDatasetFilter{{Expr: "{金额} < {目标}"}}})
	if err != nil {
		t.Fatal(err)
	}
	if n := res["matchedRows"]; n != 3 {
		t.Fatalf("query expr filter matched %v rows, want 3: %+v", n, res)
	}

	_, err = executeMCPProcess("p1", ticketDataset(), mcpProcessDatasetArgs{Steps: []mcpProcessStep{
		{Op: "filter", Conditions: []mcpDatasetFilter{{Field: "region", Expr: "{金额} > 0"}}},
	}})
	if err == nil || !strings.Contains(err.Error(), "either field") {
		t.Fatalf("expected an either-or error, got %v", err)
	}
}

// TestProcessJoinTracksBothSources joins revenue with profit and checks the
// values, lineage of both datasets through a later aggregate, the response
// markers, the summary and evidence grounding.
func TestProcessJoinTracksBothSources(t *testing.T) {
	inputs := budgetDatasets()
	job := &unitAnalysisJob{title: "收入利润", design: "合并收入与利润", inputs: inputs, ids: map[string]string{"rev": "d1", "profit": "d2"}}
	h := newRuleConfigMCPHandler(job)
	ctx := context.Background()

	res := h.call(ctx, "process_dataset", json.RawMessage(`{"dataset":"d1","name":"收入利润","steps":[
		{"op":"filter","conditions":[{"field":"PARENT_ENTITY","op":"eq","value":"BU01"}]},
		{"op":"join","with":"d2","on":[{"left":"ENTITY"}],"fields":["PROFIT"],"prefix":"利润_"}]}`))
	if res.IsError {
		t.Fatalf("join failed: %+v", res.StructuredContent)
	}
	out := res.StructuredContent.(body)
	rows := out["rows"].([]body)
	if len(rows) != 2 || rows[0]["利润_PROFIT"] != "45" || rows[1]["利润_PROFIT"] != "-30" {
		t.Fatalf("unexpected joined rows: %+v", rows)
	}
	if j := rows[0]["_joinedSrc"].(body); !slices.Equal(j["d2"].([]int), []int{2}) || !slices.Equal(rows[0]["_src"].([]int), []int{2}) {
		t.Fatalf("lineage of row 1: src %v joined %v", rows[0]["_src"], rows[0]["_joinedSrc"])
	}
	detail := out["steps"].([]processedStepLog)[1].Detail
	if detail["matchedRows"] != 2 || detail["source"] != "d2" {
		t.Fatalf("join log: %+v", detail)
	}

	// Aggregating keeps both lineages.
	agg := h.call(ctx, "process_dataset", json.RawMessage(`{"dataset":"p1","steps":[
		{"op":"aggregate","metrics":[{"alias":"利润合计","op":"sum","field":"利润_PROFIT"}]}]}`))
	if agg.IsError {
		t.Fatalf("aggregate failed: %+v", agg.StructuredContent)
	}
	p2 := h.processed[1]
	if !slices.Equal(p2.Lineage[0], []int{2, 3}) || !slices.Equal(p2.JoinedLineage[0]["d2"], []int{1, 2}) || p2.JoinedNames["d2"] != "全球利润-国内" {
		t.Fatalf("aggregate lineage: src %v joined %v names %v", p2.Lineage, p2.JoinedLineage, p2.JoinedNames)
	}
	if s := p2.summary(processedSummaryRowLimit); len(s.RowJoinedSources) != 1 || s.JoinedNames["d2"] == "" {
		t.Fatalf("summary lacks joined sources: %+v", s)
	}

	// Evidence cites p1 row 1 and traces to both datasets.
	submit := h.call(ctx, "submit_unit_conclusion", json.RawMessage(`{"title":"收入利润","sections":[{"heading":"概况","layout":"bullets","items":["制冷收入 600，利润 45"]}],"references":[{"dataset":"p1","row":1}]}`))
	if submit.IsError {
		t.Fatalf("submit failed: %+v", submit.StructuredContent)
	}
	report := h.acceptedReport()
	if report == nil || len(report.Evidence) != 1 {
		t.Fatalf("unexpected report: %+v", report)
	}
	ev := report.Evidence[0]
	if ev.SourceDataset != "d1" || !slices.Equal(ev.SourceRows, []int{2}) || !slices.Equal(ev.JoinedSources["d2"], []int{2}) {
		t.Fatalf("evidence lineage: %+v", ev)
	}
}

// TestProcessJoinSelfParentAndErrors joins a dataset to itself to bring the
// parent node's name (the tree the agent works out from ENTITY and
// PARENT_ENTITY), and checks inner joins and the error cases.
func TestProcessJoinSelfParentAndErrors(t *testing.T) {
	inputs := budgetDatasets()
	resolve := func(sel string) (conclusionDatasetInput, bool) {
		for _, in := range inputs {
			if in.ID == sel {
				return in, true
			}
		}
		return conclusionDatasetInput{}, false
	}
	p, err := executeMCPProcessWith("p1", inputs[0], mcpProcessDatasetArgs{Steps: []mcpProcessStep{
		{Op: "join", With: "d1", On: []mcpJoinKey{{Left: "PARENT_ENTITY", Right: "ENTITY"}}, Fields: []string{"ENTITY_NAME"}, Prefix: "父_", How: "inner"},
	}}, resolve)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Rows) != 2 || p.Rows[0]["父_ENTITY_NAME"] != "智家国内" {
		t.Fatalf("self join rows: %+v", p.Rows)
	}
	// Same-source rows join the row's own lineage; nothing is "joined".
	if !slices.Equal(p.Lineage[0], []int{1, 2}) || p.JoinedLineage != nil {
		t.Fatalf("self join lineage: %v %v", p.Lineage, p.JoinedLineage)
	}
	if i := slices.IndexFunc(p.Columns, func(c engine.Column) bool { return c.Field == "父_ENTITY_NAME" }); i < 0 || p.Columns[i].Label != "父_产业名称" {
		t.Fatalf("joined column: %+v", p.Columns)
	}

	errorCases := []struct {
		name string
		step mcpProcessStep
		want string
	}{
		{"repeated key", mcpProcessStep{Op: "join", With: "d1", On: []mcpJoinKey{{Left: "ENTITY", Right: "PARENT_ENTITY"}}, Prefix: "x_"}, "aggregate or filter"},
		{"name clash", mcpProcessStep{Op: "join", With: "d2", On: []mcpJoinKey{{Left: "ENTITY"}}, Fields: []string{"ENTITY_NAME"}}, "set prefix"},
		{"unknown dataset", mcpProcessStep{Op: "join", With: "d9", On: []mcpJoinKey{{Left: "ENTITY"}}}, "unknown dataset"},
		{"unknown key", mcpProcessStep{Op: "join", With: "d2", On: []mcpJoinKey{{Left: "NOPE"}}}, "unknown key"},
		{"bad how", mcpProcessStep{Op: "join", With: "d2", On: []mcpJoinKey{{Left: "ENTITY"}}, How: "outer"}, "how must"},
	}
	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := executeMCPProcessWith("p1", inputs[0], mcpProcessDatasetArgs{Steps: []mcpProcessStep{tc.step}}, resolve)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
	if _, err := executeMCPProcess("p1", inputs[0], mcpProcessDatasetArgs{Steps: []mcpProcessStep{{Op: "join", With: "d2", On: []mcpJoinKey{{Left: "ENTITY"}}}}}); err == nil {
		t.Fatal("join without a resolver must fail")
	}

	// A left join keeps unmatched rows with empty fields.
	left, err := executeMCPProcessWith("p1", inputs[0], mcpProcessDatasetArgs{Steps: []mcpProcessStep{
		{Op: "join", With: "d2", On: []mcpJoinKey{{Left: "ENTITY"}}, Fields: []string{"PROFIT"}},
	}}, resolve)
	if err != nil || len(left.Rows) != 3 || left.Rows[0]["PROFIT"] != nil || left.JoinedLineage[0] != nil {
		t.Fatalf("left join: %v %+v", err, left)
	}
}

// TestUnitParametersResolveAndSubstitute covers resolving parameter values
// (input over default), get_unit_context, {param:…} in conditions,
// expressions and compute, and the error messages.
func TestUnitParametersResolveAndSubstitute(t *testing.T) {
	assets := map[string]parameterAsset{
		"p_month": {ID: "p_month", Code: "month", Name: "分析月份", Type: "string", Default: json.RawMessage(`"2026-11"`)},
		"p_bu":    {ID: "p_bu", Code: "industry", Name: "产业编码", Type: "string", Default: json.RawMessage(`"BU0102"`)},
		"p_rate":  {ID: "p_rate", Code: "line", Name: "完成率阈值", Type: "decimal", Default: json.RawMessage(`80`)},
		"p_other": {ID: "p_other", Code: "unused", Name: "未绑定"},
	}
	cfg := engine.Config{UnifiedParameterBindings: []engine.UnifiedParameterBinding{
		{ParameterID: "p_month"}, {ParameterID: "p_bu"}, {ParameterID: "p_rate"}, {ParameterID: "p_bu"},
	}}
	params := resolveUnitParameters(cfg, assets, map[string]any{"industry": "BU0103"})
	byCode := map[string]unitParameter{}
	for _, p := range params {
		byCode[p.Code] = p
	}
	if len(params) != 3 || byCode["industry"].Value != "BU0103" || byCode["industry"].Source != "input" ||
		byCode["month"].Value != "2026-11" || byCode["month"].Source != "default" || byCode["line"].Value != json.Number("80") {
		t.Fatalf("unexpected parameters: %+v", params)
	}
	if !slices.IsSortedFunc(params, func(a, b unitParameter) int { return strings.Compare(a.Code, b.Code) }) {
		t.Fatal("parameters should be sorted by code")
	}

	job := &unitAnalysisJob{title: "收入", design: "按产业看收入", inputs: budgetDatasets()[:1], ids: map[string]string{"rev": "d1"}, params: params}
	h := newRuleConfigMCPHandler(job)
	ctx := context.Background()
	unitCtx := h.call(ctx, "get_unit_context", json.RawMessage(`{}`)).StructuredContent.(body)
	if got := unitCtx["parameters"].([]unitParameter); len(got) != 3 || unitCtx["parameterNotice"] == nil {
		t.Fatalf("context parameters: %+v", unitCtx["parameters"])
	}

	res := h.call(ctx, "process_dataset", json.RawMessage(`{"dataset":"d1","steps":[
		{"op":"filter","conditions":[{"field":"ENTITY","op":"eq","value":"{param:industry}"}]},
		{"op":"derive","field":"月份","expr":"{param:month.month} + 0"},
		{"op":"derive","field":"高于阈值","cases":[{"when":[{"expr":"{YL_SJ} / 10 > {param:line}"}],"value":"是"}],"default":"否"}]}`))
	if res.IsError {
		t.Fatalf("process with params failed: %+v", res.StructuredContent)
	}
	rows := res.StructuredContent.(body)["rows"].([]body)
	if len(rows) != 1 || rows[0]["ENTITY"] != "BU0103" || rows[0]["月份"] != "11" || rows[0]["高于阈值"] != "否" {
		t.Fatalf("unexpected rows: %+v", rows)
	}

	q := h.call(ctx, "query_dataset", json.RawMessage(`{"dataset":"d1","filters":[{"field":"ENTITY","op":"in","value":["{param:industry}","BU01"]}]}`))
	if q.IsError || q.StructuredContent.(body)["matchedRows"] != 2 {
		t.Fatalf("query with params: %+v", q.StructuredContent)
	}

	// compute may use parameters: they are registered in the number ledger.
	c := h.call(ctx, "compute", json.RawMessage(`{"items":[{"label":"阈值的一半","expr":"{param:line} / 2"}]}`))
	if c.IsError || c.StructuredContent.(body)["results"].([]body)[0]["value"] != "40" {
		t.Fatalf("compute with params: %+v", c.StructuredContent)
	}

	failures := map[string]string{
		`{"dataset":"d1","steps":[{"op":"filter","conditions":[{"field":"ENTITY","op":"eq","value":"{param:nope}"}]}]}`: "available: industry, line, month",
		`{"dataset":"d1","steps":[{"op":"derive","field":"x","expr":"{param:industry} + 1"}]}`:                          "is not a number",
		`{"dataset":"d1","steps":[{"op":"derive","field":"x","expr":"{param:industry.month}"}]}`:                        "is not a date",
	}
	for raw, want := range failures {
		r := h.call(ctx, "process_dataset", json.RawMessage(raw))
		if !r.IsError || !strings.Contains(r.StructuredContent.(body)["error"].(string), want) {
			t.Fatalf("%s: want error containing %q, got %+v", raw, want, r.StructuredContent)
		}
	}
}

// TestParamsInNumberLedger checks that parameter values and date parts trace.
func TestParamsInNumberLedger(t *testing.T) {
	l := &numberLedger{}
	addParamsToLedger(l, []unitParameter{
		{Code: "month", Name: "分析月份", Value: "2026-11"},
		{Code: "line", Name: "阈值", Value: json.Number("80")},
		{Code: "industry", Name: "产业", Value: "BU0102"},
	})
	l.seal()
	labels := map[string]bool{}
	for _, e := range l.entries {
		labels[e.label] = true
	}
	want := []string{"参数 month（分析月份）年", "参数 month（分析月份）月", "参数 line（阈值）"}
	for _, w := range want {
		if !labels[w] {
			t.Fatalf("ledger lacks %q: %v", w, slices.Sorted(maps.Keys(labels)))
		}
	}
}
