package platform

import (
	"encoding/json"
	"fmt"
	"testing"

	"rulehub/internal/engine"
)

// sortFixture builds a plan over two numeric columns plus a text column.
func sortFixture(t *testing.T, instruction string) (*datasetExecutionPlan, error) {
	t.Helper()
	columns := []engine.Column{
		{FieldID: "actual", Field: "actual_value", Label: "实际值", Type: "decimal"},
		{FieldID: "plan", Field: "plan_value", Label: "预算值", Type: "decimal"},
		{FieldID: "region", Field: "region_name", Label: "区域", Type: "string"},
	}
	rule := engine.AgentRule{RuleID: "sort", Name: "排序", Enabled: true, Instruction: instruction}
	return compileDatasetPlan(engine.Config{AgentLogicRules: []engine.AgentRule{rule}}, "sales", columns, engine.Table{}, nil)
}

func TestSortInstructionCompilesToPlanStep(t *testing.T) {
	for _, tc := range []struct {
		instruction string
		field       string
		direction   string
	}{
		{"按实际值从小到大排序", "actual", "asc"},
		{"按实际值从大到小排序。", "actual", "desc"},
		{"按预算值降序排列", "plan", "desc"},
		{"按区域升序", "region", "asc"},
	} {
		plan, err := sortFixture(t, tc.instruction)
		if err != nil {
			t.Fatalf("%s: %v", tc.instruction, err)
		}
		if len(plan.Sort) != 1 || plan.Sort[0].FieldID != tc.field || plan.Sort[0].Direction != tc.direction {
			t.Fatalf("%s: unexpected sort plan %+v", tc.instruction, plan.Sort)
		}
		if len(plan.Gaps) != 0 {
			t.Fatalf("%s: sort recorded as a gap: %+v", tc.instruction, plan.Gaps)
		}
	}
}

// A multi-field ordering cannot be reproduced exactly, so it is recorded as a
// capability gap rather than silently reordering by a different field.
func TestUnsupportedSortShapeIsRecordedNotBlocked(t *testing.T) {
	plan, err := sortFixture(t, "按实际值，再按区域排序")
	if err != nil {
		t.Fatalf("blocked compilation: %v", err)
	}
	if len(plan.Sort) != 0 || !hasGapKind(plan.Gaps, gapKindSort) {
		t.Fatalf("sort gap not recorded: %+v", plan)
	}
}

// A sort field that does not resolve is reported and skipped, never fatal: the
// rule does not take effect but the dataset still answers.
func TestUnknownSortFieldIsRecordedNotBlocked(t *testing.T) {
	plan, err := sortFixture(t, "按缺失字段从小到大排序")
	if err != nil {
		t.Fatalf("unresolved field blocked compilation: %v", err)
	}
	if len(plan.Sort) != 0 || !hasGapKind(plan.Gaps, gapKindField) {
		t.Fatalf("field gap not recorded: %+v", plan)
	}
	if len(plan.Fields) == 0 {
		t.Fatalf("dataset columns not surfaced: %+v", plan)
	}
}

func hasGapKind(gaps []capabilityGap, kind string) bool {
	for _, gap := range gaps {
		if gap.Kind == kind {
			return true
		}
	}
	return false
}

// Rows must be reordered without changing their values or verdicts, and an
// equal sort key keeps the source order.
func TestSortReordersRowsKeepingValuesAndVerdicts(t *testing.T) {
	columns := []engine.Column{
		{FieldID: "actual", Field: "actual_value", Label: "实际值", Type: "decimal"},
		{FieldID: "region", Field: "region_name", Label: "区域", Type: "string"},
	}
	cfg := engine.Config{AgentLogicRules: []engine.AgentRule{
		{RuleID: "sort", Name: "排序", Enabled: true, Instruction: "按实际值从小到大排序"},
		{RuleID: "risk", Name: "风险", Enabled: true, Instruction: "当 实际值 小于 10 时，标记为 风险"},
	}}
	plan, err := compileDatasetPlan(cfg, "sales", columns, engine.Table{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rows := []engine.Row{
		{Data: map[string]any{"actual_value": json.Number("30.5"), "region_name": "东"}},
		{Data: map[string]any{"actual_value": json.Number("5"), "region_name": "北"}},
		{Data: map[string]any{"actual_value": json.Number("20"), "region_name": "南"}},
		{Data: map[string]any{"actual_value": json.Number("5"), "region_name": "西"}},
	}
	batch, err := plan.evaluateRows(engine.Result{Rows: rows}, outputData)
	if err != nil {
		t.Fatal(err)
	}
	// The sort field is projected into the output, so the emitted order is
	// observable without exposing columns the rules never referenced.
	var values []string
	for _, record := range batch.records {
		values = append(values, fmt.Sprint(record["data"].(body)["actual_value"]))
	}
	want := []string{"5", "5", "20", "30.5"}
	if len(values) != len(want) {
		t.Fatalf("unexpected rows: %v", values)
	}
	for i := range want {
		if values[i] != want[i] {
			t.Fatalf("ascending order broken: got %v want %v", values, want)
		}
	}
	// Sorting must not alter verdicts: the two rows below the threshold match.
	matched := 0
	for _, record := range batch.records {
		if len(record["decisions"].([]body)) == 0 {
			continue
		}
		if record["decisions"].([]body)[0]["status"] == "match" {
			matched++
		}
	}
	if matched != 2 {
		t.Fatalf("sorting changed verdicts: %+v", batch.records)
	}
}

func TestDescendingSortKeepsMissingValuesLast(t *testing.T) {
	steps := []sortStep{{FieldID: "actual", Alias: "actual_value", Type: "decimal", Direction: "desc"}}
	rows := []engine.Row{
		{Data: map[string]any{"actual_value": nil, "region_name": "缺"}},
		{Data: map[string]any{"actual_value": json.Number("7.25"), "region_name": "中"}},
		{Data: map[string]any{"actual_value": json.Number("99"), "region_name": "高"}},
	}
	sortRows(rows, steps)
	if rows[0].Data["region_name"] != "高" || rows[1].Data["region_name"] != "中" || rows[2].Data["region_name"] != "缺" {
		t.Fatalf("descending order with missing value wrong: %+v", rows)
	}
}

// Enabled rules that only produced gaps must not yield an empty plan: the
// preview would show no rows and no reason. The dataset columns stand in while
// the gaps explain which rules did not apply.
func TestGapOnlyPlanStillProjectsDatasetColumns(t *testing.T) {
	columns := []engine.Column{{FieldID: "actual", Field: "actual_value", Label: "实际值", Type: "decimal"}}
	cfg := engine.Config{AgentLogicRules: []engine.AgentRule{
		{RuleID: "add", Name: "加十万", Enabled: true, Instruction: "在保留记录的基础上把结果加十万"},
	}}
	plan, err := compileDatasetPlan(cfg, "sales", columns, engine.Table{}, nil)
	if err != nil {
		t.Fatalf("gap-only plan blocked compilation: %v", err)
	}
	if !hasGapKind(plan.Gaps, gapKindInstruction) {
		t.Fatalf("instruction gap not recorded: %+v", plan.Gaps)
	}
	if len(plan.Fields) != 1 || plan.Fields[0].Alias != "actual_value" {
		t.Fatalf("dataset columns not surfaced: %+v", plan.Fields)
	}
}

// Business wording must bind to the column that carries that meaning, so a rule
// written as "按实际值排序" runs instead of being skipped.
func TestSortFieldResolvesBusinessWording(t *testing.T) {
	columns := []engine.Column{
		{FieldID: "f0", Field: "drSj", Label: "drSj", Type: "decimal"},
		{FieldID: "f1", Field: "nlSj", Label: "nlSj", Type: "decimal"},
		{FieldID: "f2", Field: "nlMb", Label: "nlMb", Type: "decimal"},
		{FieldID: "f3", Field: "nlWcl", Label: "nlWcl", Type: "decimal"},
		{FieldID: "f4", Field: "ylSj", Label: "ylSj", Type: "decimal"},
	}
	for name, want := range map[string]string{"实际值": "nlSj", "目标值": "nlMb", "完成率": "nlWcl", "nlSj": "nlSj", "当日实际": "drSj"} {
		column, _, ok := resolveRuleField(name, columns)
		if !ok || column.Field != want {
			t.Fatalf("%s resolved to %q ok=%v, want %q", name, column.Field, ok, want)
		}
	}
}

// A rule naming a column the dataset does not expose keeps the answer alive:
// the rule is reported as not applied and the dataset's own columns are shown.
func TestUnresolvedFieldKeepsPreviewAnswerable(t *testing.T) {
	columns := []engine.Column{{FieldID: "actual", Field: "nlSj", Label: "nlSj", Type: "decimal"}}
	cfg := engine.Config{AgentLogicRules: []engine.AgentRule{
		{RuleID: "sort", Name: "排序", Enabled: true, Instruction: "按不存在的字段从小到大排序"},
	}}
	plan, err := compileDatasetPlan(cfg, "sales", columns, engine.Table{}, nil)
	if err != nil {
		t.Fatalf("unresolved field blocked compilation: %v", err)
	}
	if !hasGapKind(plan.Gaps, gapKindField) {
		t.Fatalf("field gap not recorded: %+v", plan.Gaps)
	}
	if len(plan.Fields) != 1 || plan.Fields[0].Alias != "nlSj" {
		t.Fatalf("dataset columns not surfaced: %+v", plan.Fields)
	}
}

// A sort-only rule still has to produce data and conclusions. Shipping data
// without conclusions, or an empty preview, is the failure this guards.
func TestSortOnlyRuleStillYieldsDataAndConclusions(t *testing.T) {
	columns := []engine.Column{
		{FieldID: "actual", Field: "nlSj", Label: "nlSj", Type: "decimal"},
		{FieldID: "key", Field: "key", Label: "key", Type: "string"},
	}
	cfg := engine.Config{AgentLogicRules: []engine.AgentRule{
		{RuleID: "sort", Name: "排序", Enabled: true, Instruction: "按实际值从小到大排序"},
	}}
	plan, err := compileDatasetPlan(cfg, "sales", columns, engine.Table{}, nil)
	if err != nil {
		t.Fatalf("sort rule blocked compilation: %v", err)
	}
	if len(plan.Sort) != 1 || plan.Sort[0].Alias != "nlSj" {
		t.Fatalf("sort rule did not take effect: %+v", plan.Sort)
	}
	result := engine.Result{Rows: []engine.Row{
		{Data: map[string]any{"key": "B", "nlSj": "20"}},
		{Data: map[string]any{"key": "A", "nlSj": "10"}},
	}}
	batch, err := plan.evaluateRows(result, outputRules)
	if err != nil {
		t.Fatalf("rows could not be evaluated: %v", err)
	}
	if len(batch.records) != 2 || len(batch.conclusions) != 2 {
		t.Fatalf("sort-only rule lost data or conclusions: records=%d conclusions=%d",
			len(batch.records), len(batch.conclusions))
	}
	if batch.records[0]["data"].(map[string]any)["nlSj"] != "10" {
		t.Fatalf("rows not sorted ascending: %+v", batch.records)
	}
}
