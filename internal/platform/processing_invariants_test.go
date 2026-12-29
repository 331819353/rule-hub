package platform

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// invariantCodes runs the invariants on one process_dataset call over src and
// returns the failure and warning codes.
func invariantCodes(t *testing.T, src conclusionDatasetInput, steps ...mcpProcessStep) (fails, warns []string) {
	t.Helper()
	p, err := executeMCPProcess("p1", src, mcpProcessDatasetArgs{Dataset: src.ID, Steps: steps})
	if err != nil {
		t.Fatalf("process: %v", err)
	}
	var report verificationReport
	checkProcessingInvariants(p, src, &report)
	for _, f := range report.Failures {
		fails = append(fails, f.Code)
	}
	for _, w := range report.Warnings {
		warns = append(warns, w.Code)
	}
	return fails, warns
}

// hierarchyInput is a profit table with a node/parent hierarchy:
// 制冷 (BU0102) has 冰箱 and 冷柜 below it.
func hierarchyInput() conclusionDatasetInput {
	n := func(s string) json.Number { return json.Number(s) }
	return conclusionDatasetInput{ID: "d1", Name: "产业利润", Columns: []engine.Column{
		{Field: "ENTITY", Label: "产业", Type: "string"}, {Field: "ENTITY_NAME", Label: "产业名称", Type: "string"},
		{Field: "PARENT_ENTITY", Label: "父产业", Type: "string"}, {Field: "YLSJ", Label: "当月利润(万元)", Type: "decimal"},
		{Field: "YLWCL", Label: "月累计完成率", Type: "decimal"}, {Field: "SR", Label: "收入(元)", Type: "decimal"},
	}, Rows: []body{
		{"ENTITY": "BU0102", "ENTITY_NAME": "制冷", "PARENT_ENTITY": "BU01", "YLSJ": n("100"), "YLWCL": n("90"), "SR": n("1000")},
		{"ENTITY": "BU010201", "ENTITY_NAME": "冰箱", "PARENT_ENTITY": "BU0102", "YLSJ": n("60"), "YLWCL": n("95"), "SR": n("600")},
		{"ENTITY": "BU010202", "ENTITY_NAME": "冷柜", "PARENT_ENTITY": "BU0102", "YLSJ": n("40"), "YLWCL": n("80"), "SR": n("400")},
	}}
}

func TestInvariantHierarchyDoubleCount(t *testing.T) {
	sum := mcpProcessStep{Op: "aggregate", RuleRef: "L1", Metrics: []mcpDatasetMetric{{Alias: "利润合计", Op: "sum", Field: "YLSJ"}}}
	// Summing the industry with its own product lines counts 100 twice.
	if fails, _ := invariantCodes(t, hierarchyInput(), sum); len(fails) != 1 || fails[0] != invariantHierarchy {
		t.Fatalf("fails = %v", fails)
	}
	// One level only is fine.
	leaves := mcpProcessStep{Op: "filter", Conditions: []mcpDatasetFilter{{Field: "PARENT_ENTITY", Op: "eq", Value: "BU0102"}}}
	if fails, _ := invariantCodes(t, hierarchyInput(), leaves, sum); len(fails) != 0 {
		t.Fatalf("one level flagged: %v", fails)
	}
	// Grouping by the node keeps one row per group: nothing is combined.
	byNode := sum
	byNode.GroupBy = []string{"ENTITY"}
	if fails, _ := invariantCodes(t, hierarchyInput(), byNode); len(fails) != 0 {
		t.Fatalf("per-node groups flagged: %v", fails)
	}
	// max over the levels does not double count.
	if fails, _ := invariantCodes(t, hierarchyInput(), mcpProcessStep{Op: "aggregate", Metrics: []mcpDatasetMetric{{Alias: "最高", Op: "max", Field: "YLSJ"}}}); len(fails) != 0 {
		t.Fatalf("max flagged: %v", fails)
	}
}

// TestInvariantSeparatedMetrics 上级与下级分别计入不同的项时不算重复；同一次汇总中真正把两者相加的项仍要指出。
func TestInvariantSeparatedMetrics(t *testing.T) {
	split := []mcpProcessStep{
		{Op: "derive", Field: "构成", Cases: []mcpDeriveCase{{When: []mcpDatasetFilter{{Field: "ENTITY", Op: "eq", Value: "BU0102"}}, Value: "上级"}}, Default: "下级"},
		{Op: "derive", Field: "上级利润", Expr: `if({构成} == "上级", {YLSJ}, 0)`},
		{Op: "derive", Field: "下级利润", Expr: `if({构成} == "下级", {YLSJ}, 0)`},
	}
	metrics := []mcpDatasetMetric{{Alias: "上级合计", Op: "sum", Field: "上级利润"}, {Alias: "下级合计", Op: "sum", Field: "下级利润"}}
	if fails, _ := invariantCodes(t, hierarchyInput(), append(slices.Clone(split), mcpProcessStep{Op: "aggregate", Metrics: metrics})...); len(fails) != 0 {
		t.Fatalf("分别汇总不算重复：%v", fails)
	}
	whole := append(slices.Clone(metrics), mcpDatasetMetric{Alias: "整体合计", Op: "sum", Field: "YLSJ"})
	p, err := executeMCPProcess("p1", hierarchyInput(), mcpProcessDatasetArgs{Dataset: "d1", Steps: append(slices.Clone(split), mcpProcessStep{Op: "aggregate", Metrics: whole})})
	if err != nil {
		t.Fatal(err)
	}
	var report verificationReport
	checkProcessingInvariants(p, hierarchyInput(), &report)
	if len(report.Failures) != 1 || report.Failures[0].Code != invariantHierarchy || !strings.Contains(report.Failures[0].Message, "整体合计") {
		t.Fatalf("真正重复的项须指明：%+v", report.Failures)
	}
}

func TestInvariantTotalRowMixed(t *testing.T) {
	n := func(s string) json.Number { return json.Number(s) }
	src := conclusionDatasetInput{ID: "d1", Columns: []engine.Column{{Field: "区域", Type: "string"}, {Field: "金额", Type: "decimal"}}, Rows: []body{
		{"区域": "华东", "金额": n("10")}, {"区域": "华北", "金额": n("20")}, {"区域": "全国合计", "金额": n("30")},
	}}
	sum := mcpProcessStep{Op: "aggregate", Metrics: []mcpDatasetMetric{{Alias: "合计", Op: "sum", Field: "金额"}}}
	if fails, _ := invariantCodes(t, src, sum); len(fails) != 1 || fails[0] != invariantTotalRow {
		t.Fatalf("fails = %v", fails)
	}
	exclude := mcpProcessStep{Op: "filter", Conditions: []mcpDatasetFilter{{Field: "区域", Op: "ne", Value: "全国合计"}}}
	if fails, _ := invariantCodes(t, src, exclude, sum); len(fails) != 0 {
		t.Fatalf("details only flagged: %v", fails)
	}
}

func TestInvariantRatesUnitsAndTopN(t *testing.T) {
	leaves := mcpProcessStep{Op: "filter", Conditions: []mcpDatasetFilter{{Field: "PARENT_ENTITY", Op: "eq", Value: "BU0102"}}}
	agg := func(op string) mcpProcessStep {
		return mcpProcessStep{Op: "aggregate", RuleRef: "L2", Metrics: []mcpDatasetMetric{{Alias: "完成率", Op: op, Field: "YLWCL"}}}
	}
	if fails, _ := invariantCodes(t, hierarchyInput(), leaves, agg("sum")); len(fails) != 1 || fails[0] != invariantRateSummed {
		t.Fatalf("sum of rates: %v", fails)
	}
	if fails, warns := invariantCodes(t, hierarchyInput(), leaves, agg("avg")); len(fails) != 0 || len(warns) != 1 || warns[0] != invariantRateAvg {
		t.Fatalf("avg of rates: %v %v", fails, warns)
	}

	// 万元 minus 元 is a unit error; a quotient of the two is not checked.
	if fails, _ := invariantCodes(t, hierarchyInput(), mcpProcessStep{Op: "derive", Field: "差", Expr: "{YLSJ} - {SR}"}); len(fails) != 1 || fails[0] != invariantUnitMixed {
		t.Fatalf("mixed units: %v", fails)
	}
	if fails, _ := invariantCodes(t, hierarchyInput(), mcpProcessStep{Op: "derive", Field: "比", Expr: "{YLSJ} / {SR}"}); len(fails) != 0 {
		t.Fatalf("quotient flagged: %v", fails)
	}

	// Top-N needs a sort first.
	top := mcpProcessStep{Op: "limit", Count: 1}
	if _, warns := invariantCodes(t, hierarchyInput(), top); strings.Join(warns, ",") != invariantLimitSort {
		t.Fatalf("unsorted limit: %v", warns)
	}
	sorted := mcpProcessStep{Op: "sort", OrderBy: []mcpDatasetOrder{{Field: "YLSJ", Direction: "desc"}}}
	if _, warns := invariantCodes(t, hierarchyInput(), sorted, top); len(warns) != 0 {
		t.Fatalf("sorted limit warned: %v", warns)
	}
}

// TestConstantShares 重现线上错误：占比以自身为分母，每行都是 100%。写法明确时拒绝，其他写法给出提示，正确的占比通过。
func TestConstantShares(t *testing.T) {
	const sum = `{"op":"aggregate","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"收入"}]}`
	run := func(steps string) (bool, []string) {
		h := chainHandler(t)
		if h.processDataset(json.RawMessage(`{"dataset":"d1","steps":[` + steps + `]}`)).IsError {
			return false, nil
		}
		return true, issueCodes(h.runVerification().Warnings)
	}
	if ok, _ := run(`{"op":"aggregate","groupBy":["区域"],"metrics":[{"op":"ratio_of_sums","field":"收入","denominator":"收入","scale":100,"alias":"占比"}]}`); ok {
		t.Fatal("分子分母相同的比率没有被拒绝")
	}
	if ok, warned := run(sum + `,{"op":"derive","field":"占比","expr":"{收入} / {收入} * 100"}`); !ok || !slices.Contains(warned, invariantShareFull+":") {
		t.Fatalf("恒为 100%% 的占比没有提示：%v", warned)
	}
	if ok, warned := run(sum + `,{"op":"window","windows":[{"alias":"占比","fn":"share","field":"收入"}]}`); !ok || slices.Contains(warned, invariantShareFull+":") {
		t.Fatalf("正确的占比被误报：%v", warned)
	}
}
