package platform

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// pagesOf creates independently delivered scan pages, as service connectors do.
func pagesOf(pages ...[]engine.Row) datasetScan {
	return func(visit func(engine.Result) error) error {
		for _, rows := range pages {
			if err := visit(engine.Result{Rows: rows, Examined: len(rows)}); err != nil {
				return err
			}
		}
		return nil
	}
}

// rowEvidence decodes the actual published output representation, including the
// separate wire projections for records and conclusions.
func rowEvidence(t *testing.T, script publishedRuleScript, scan datasetScan, kind serviceOutput) (body, []body) {
	t.Helper()
	result, _, err := script.completeRowOutput(scan, "orders", kind)
	if err != nil {
		t.Fatal(err)
	}
	list, field := "records", "data"
	if kind == outputConclusions {
		list, field = "conclusions", "evidence"
	}
	var wire []map[string]json.RawMessage
	if err := json.Unmarshal(result[list].(json.RawMessage), &wire); err != nil {
		t.Fatal(err)
	}
	rows := make([]body, len(wire))
	for i, row := range wire {
		if err := json.Unmarshal(row[field], &rows[i]); err != nil {
			t.Fatal(err)
		}
	}
	return result, rows
}

// The largest and two tied rows are on a later page. Numeric, secondary and
// null placement must agree across published data and conclusion endpoints.
func TestGlobalOrderingAndLimitOnBothOutputs(t *testing.T) {
	plan, _ := groupFixture(t, "按金額從大到小排序，再按區域升序，只取前 3 條")
	if len(plan.Sort) != 2 || len(plan.Gaps) != 0 || plan.Limit != 3 {
		t.Fatal(plan)
	}
	var first []engine.Row
	for i := 1; i <= 256; i++ {
		first = append(first, engine.Row{Data: body{"id": i, "amount": i, "region": "b"}})
	}
	later := []engine.Row{{Data: body{"id": 257, "amount": 1000, "region": "b"}}, {Data: body{"id": 258, "amount": nil, "region": "a"}}, {Data: body{"id": 259, "amount": 1000, "region": "a"}}}
	scan := pagesOf(first, later)
	for _, kind := range []serviceOutput{outputData, outputConclusions} {
		result, rows := rowEvidence(t, publishedRuleScript{Plan: plan}, scan, kind)
		if result["sourceRowCount"] != 259 || result["resultRowCount"] != 3 || result["droppedRowCount"] != 0 || len(rows) != 3 || rows[0]["id"] != 259.0 || rows[1]["id"] != 257.0 || rows[2]["id"] != 256.0 {
			t.Fatalf("global %s: %v %v", kind, result["sourceRowCount"], rows)
		}
	}
	for _, text := range []string{"按金额降序再按区域升序取前3条", "按金额降序排序後只保留前 3 條"} {
		compact, _ := groupFixture(t, text)
		if len(compact.Gaps) != 0 || compact.Limit != 3 || compact.Sort[0].Direction != "desc" {
			t.Fatal(text, compact)
		}
	}
	invalid, _ := groupFixture(t, "按金额降序，再按不存在升序，只取前 2 条")
	if len(invalid.Sort) != 0 || invalid.Limit != 0 || len(invalid.Gaps) != 1 {
		t.Fatal(invalid)
	}
}

// Offset-equivalent times tie, fractional seconds follow the whole second, and
// unranked custom states have a reproducible order before the final null values.
func TestTimeAndExplicitRankOrdering(t *testing.T) {
	p, _ := groupFixture(t, "按区域自訂順序 [優先、中、低] 排序")
	if len(p.Gaps) != 0 {
		t.Fatal(p.Gaps)
	}
	raw := []engine.Row{}
	for _, v := range []any{nil, "z", "低", "優先", "a", "中"} {
		raw = append(raw, engine.Row{Data: body{"region": v}})
	}
	_, rows := rowEvidence(t, publishedRuleScript{Plan: p}, pagesOf(raw), outputData)
	for i, want := range []any{"優先", "中", "低", "a", "z", nil} {
		if rows[i]["region"] != want {
			t.Fatal(rows)
		}
	}
	times := []engine.Row{}
	for i, v := range []any{"2026-01-01T00:00:00.010Z", nil, "2026-01-01T08:00:00+08:00", "2026-01-01T00:00:00Z"} {
		times = append(times, engine.Row{Data: body{"t": v, "i": i}})
	}
	sortRows(times, []sortStep{{Alias: "t", Type: "timestamp", Direction: "desc"}})
	for i, want := range []int{0, 2, 3, 1} {
		if times[i].Data["i"] != want {
			t.Fatal(times)
		}
	}
}

// The compiled row plan exposes formulas and their real dependencies, partitions
// before ranking, handles zero and null, and never resets windows between pages.
func TestNamedCalculationsAndPartitionWindows(t *testing.T) {
	p, columns := groupFixture(t, "銷售額 = 金額 × id", "ratio = 銷售額 / amount", "pct = SHARE(銷售額, region)", "rolling = MOVING_AVG(amount, 2, id, region)", "按 id 升序")
	if len(p.Gaps) != 0 || !slices.Equal(p.PhysicalInputs, []string{"amt", "id", "region"}) {
		t.Fatal(p)
	}
	data := func(id int, a any, r string) engine.Row {
		return engine.Row{Data: body{"id": id, "amount": a, "region": r}}
	}
	scan := pagesOf([]engine.Row{data(2, "8", "a"), data(5, nil, "b")}, []engine.Row{data(1, "4", "a"), data(3, "0", "a"), data(4, "2", "b")})
	for _, kind := range []serviceOutput{outputData, outputConclusions} {
		_, rows := rowEvidence(t, publishedRuleScript{Plan: p}, scan, kind)
		for i, want := range [][]any{{"4", "1", "0.2", "4"}, {"16", "2", "0.8", "6"}, {"0", nil, "0", "4"}, {"8", "4", "1", "2"}, {nil, nil, nil, "2"}} {
			got := []any{rows[i]["銷售額"], rows[i]["ratio"], rows[i]["pct"], rows[i]["rolling"]}
			if !reflect.DeepEqual(want, got) {
				t.Fatal(i, want, got)
			}
		}
	}
	sample := effectSample{Result: engine.Result{Columns: columns, Rows: []engine.Row{data(1, "4", "a")}}, access: grant{Readable: []string{"id", "amt"}}}
	if err := sample.applyPlan(p); err == nil {
		t.Fatal("window partition field must be authorized")
	}
	for _, bad := range []string{"ratio = amount / missing", "ratio = ratio + amount", "ratio = MOVING_AVG(amount,0,id)"} {
		cfg := engine.Config{AgentLogicRules: []engine.AgentRule{{Instruction: bad, Enabled: true}}}
		if _, err := compileDatasetPlan(cfg, "orders", columns, engine.Table{}, nil); err == nil || asProblem(err).Details["reason"] != "INVALID_CALCULATION_RULE" {
			t.Fatal(bad, err)
		}
	}
}

// A global grand total, independent sets, group aliases and HAVING all work on
// finalized statistics. The detail group with a null key remains distinguishable.
func TestGroupLevelsAdvancedAggregatesAndHaving(t *testing.T) {
	p, _ := groupFixture(t, "按 region、category 分组，统计 SUM(amount)、AVG(amount)、MEDIAN(amount)、COUNT_DISTINCT(amount)、COUNT(amount)、WEIGHTED_AVG(amount,id)，含各级小计和总计", "分组后 pct = SHARE(amount_sum, grouping_level)")
	if len(p.Gaps) != 0 || len(p.Group.Sets) != 3 {
		t.Fatal(p)
	}
	order := func(cat, a, w any) engine.Row {
		return engine.Row{Data: body{"region": "r", "category": cat, "amount": a, "id": w}}
	}
	scan := pagesOf([]engine.Row{order(nil, "2", 1), order("A", "6", 3)}, []engine.Row{order("A", "6.00", nil), order("A", nil, 20), order(nil, "10", 0)})
	result, n, err := (publishedRuleScript{Plan: p}).completeGroupOutput(scan, "test", outputData)
	if err != nil || n != 5 || result["resultRowCount"] != 4 {
		t.Fatal(result, n, err)
	}
	totals := 0
	for _, r := range result["records"].([]body) {
		d := r["data"].(body)
		level := d["grouping_level"].([]string)
		if len(level) < 2 {
			totals++
			if d["pct"] != "1" {
				t.Fatal("subtotal must use its own level denominator", d)
			}
			if d["row_count"] != 5 || d["amount_sum"] != "24" || d["amount_avg"] != "6" || d["amount_median"] != "6" || d["amount_count"] != int64(4) || d["amount_distinct"] != 3 || d["amount_weighted_avg_id"] != "5" {
				t.Fatal(d)
			}
		} else if d["pct"] != "0.5" || d["category"] == nil && d["amount_median"] != "6" {
			t.Fatal(d)
		}
	}
	if totals != 2 {
		t.Fatal(result)
	}
	grant, _ := groupFixture(t, "統計整張表的 COUNT_DISTINCT(category)、MEDIAN(amount)、WEIGHTED_AVG(amount,id)")
	empty, _, err := (publishedRuleScript{Plan: grant}).completeGroupOutput(pagesOf(), "empty", outputData)
	if err != nil || empty["resultRowCount"] != 1 {
		t.Fatal(empty, err)
	}
	d := empty["records"].([]body)[0]["data"].(body)
	if d["row_count"] != 0 || d["category_distinct"] != 0 || d["amount_median"] != nil || d["amount_weighted_avg_id"] != nil {
		t.Fatal(d)
	}
	p, _ = groupFixture(t, "按金額平均降序，再按记录数降序，只取前 1 組", "按种类分组，统计金额合计和平均值", "只保留金額合計超過 10 的組", "分組後 比例 = SHARE(amount_sum)")
	if len(p.Gaps) != 0 {
		t.Fatal(p.Gaps)
	}
	result, _, err = (publishedRuleScript{Plan: p}).completeGroupOutput(scan, "rank", outputData)
	if err != nil || result["resultRowCount"] != 1 {
		t.Fatal(result, err)
	}
	d = result["records"].([]body)[0]["data"].(body)
	if d["category"] != "A" || d["比例"] != "0.5" {
		t.Fatal(d)
	}
	p, _ = groupFixture(t, "按地区分组，统计金额合计", "按种类分组，统计金额平均值")
	if all, _ := groupFixture(t, "跨数据集按种类分组，统计金额合计", "跨数据集按地区分组，统计金额平均"); len(all.Group.Sets) != 2 || all.acrossRule() == "" {
		t.Fatal(all)
	}
	if len(p.Group.Sets) != 2 || len(p.Group.Sets[0].Metrics) != 1 || len(p.Group.Sets[1].Metrics) != 1 {
		t.Fatal(p.Group)
	}
}

// Cross-dataset median, distinct counts and HAVING require a union of rows even
// when field IDs differ. Missing field grants must fail the whole combined preview.
func TestExplicitCrossDatasetPreviewAndFinalization(t *testing.T) {
	instruction := "跨資料集按种类分组，统计金额合计、MEDIAN(amount)、COUNT_DISTINCT(amount)，只保留金额合计大于 10 的组"
	_, cols := groupFixture(t, instruction)
	cfg := engine.Config{Datasets: []engine.Dataset{{DatasetID: "a"}, {DatasetID: "b"}}, AgentLogicRules: []engine.AgentRule{{RuleID: "cross", Enabled: true, Instruction: instruction}}}
	peerCols := slices.Clone(cols)
	for i := range peerCols {
		peerCols[i].FieldID = "peer_" + peerCols[i].FieldID
	}
	tableFor := func(id string, cols []engine.Column) engine.Table {
		table := engine.Table{ID: id}
		for _, col := range cols {
			table.Fields = append(table.Fields, engine.Field{ID: col.FieldID, Alias: col.Field, Type: col.Type})
		}
		return table
	}
	spec := func(id string, columns []engine.Column) *datasetExecutionPlan {
		p, err := compileDatasetPlan(cfg, id, columns, tableFor(id, columns), nil)
		if err != nil || p.acrossRule() != "cross" {
			t.Fatal(p, err)
		}
		return p
	}
	a, b := spec("a", cols), spec("b", peerCols)
	src := func(id string, columns []engine.Column, values ...string) effectSample {
		s := effectSample{name: id, scope: id, table: tableFor(id, columns), Result: engine.Result{Columns: columns}}
		for _, v := range values {
			s.Rows = append(s.Rows, engine.Row{Data: body{"category": "X", "amount": v}})
		}
		return s
	}
	first, second := src("a", cols, "1", "2"), src("b", peerCols, "2.00", "6")
	var server Server
	read := func(id string) (effectSample, error) {
		if id != "b" {
			return effectSample{}, fmt.Errorf("unexpected source %s", id)
		}
		return second, nil
	}
	preview := first
	if err := server.combinedPreview(cfg, "a", &preview, a, nil, read); err != nil {
		t.Fatal(err)
	}
	if len(preview.Rows) != 1 || len(preview.peers) != 1 || preview.cardScope() == first.scope {
		t.Fatal(preview)
	}
	var merged combinedGroup
	for _, s := range []struct {
		id     string
		p      *datasetExecutionPlan
		sample effectSample
	}{{"a", a, first}, {"b", b, second}} {
		if err := merged.include(s.p, s.sample.Columns, s.id, s.id, s.id); err != nil {
			t.Fatal(err)
		}
		if err := s.p.scanDecisions(pagesOf(s.sample.Rows), outputData, merged.data.addBatch); err != nil {
			t.Fatal(err)
		}
	}
	result := merged.output("b", outputConclusions)
	d := result["conclusions"].([]body)[0]["evidence"].(body)
	if !reflect.DeepEqual(preview.Rows[0].Data, map[string]any(d)) || result["datasetId"] != "b" || !slices.Equal(result["sourceDatasetIds"].([]string), []string{"a", "b"}) || d["amount_median"] != "2" || d["amount_sum"] != "11" || d["amount_distinct"] != 3 {
		t.Fatal(result, preview.Rows)
	}
	second.access.Readable = []string{"peer_category"}
	deniedPreview := first
	if err := server.combinedPreview(cfg, "a", &deniedPreview, a, nil, read); err == nil {
		t.Fatal("preview exposed subtotal with missing peer grant")
	}
	incompatible := *b
	group := *b.Group
	incompatible.Group = &group
	group.Metrics = slices.Clone(group.Metrics)
	group.Metrics[0].Type = "integer"
	if err := merged.include(&incompatible, nil, "c", "c", "c"); err == nil || !strings.Contains(err.Error(), "跨数据集") {
		t.Fatal(err)
	}
}
