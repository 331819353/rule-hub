package platform

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// groupFixture provides visible dataset fields and compiles actual editor text
// through the same entry point used by draft preview and publication.
func groupFixture(t *testing.T, instructions ...string) (*datasetExecutionPlan, []engine.Column) {
	t.Helper()
	columns := []engine.Column{{FieldID: "category", Field: "category", Label: "category", Type: "string"},
		{FieldID: "amt", Field: "amount", Label: "金额", Type: "decimal"}, {FieldID: "id", Field: "id", Type: "integer"},
		{FieldID: "region", Field: "region", Type: "string"}}
	table := engine.Table{SortKeyFieldIDs: []string{"id"}}
	for _, col := range columns {
		table.Fields = append(table.Fields, engine.Field{ID: col.FieldID, Alias: col.Field, Type: col.Type})
	}
	cfg := engine.Config{Datasets: []engine.Dataset{{DatasetID: "orders"}}}
	for _, text := range instructions {
		cfg.AgentLogicRules = append(cfg.AgentLogicRules, engine.AgentRule{RuleID: text, Name: text, Enabled: true, Instruction: text})
	}
	plan, err := compileDatasetPlan(cfg, "orders", columns, table, nil)
	if err != nil {
		t.Fatal(err)
	}
	return plan, columns
}

// Verify the reported same-category example, including field grants, release
// serialization and both the tabular preview and its written conclusion.
func TestGroupPreviewCollapsesSameCategory(t *testing.T) {
	plan, columns := groupFixture(t, "按種類分組，統計各個分組的所有指標情況")
	if plan.Contract != groupPlanContract || len(plan.Gaps) != 0 || !slices.Equal(plan.fieldIDs(), []string{"amt", "category"}) ||
		!slices.Equal(plan.PhysicalInputs, plan.fieldIDs()) {
		t.Fatal(plan)
	}
	wire, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	var released datasetExecutionPlan
	if err := json.Unmarshal(wire, &released); err != nil || jsonFingerprint(plan) != jsonFingerprint(&released) {
		t.Fatal(err, string(wire))
	}
	source := engine.Result{Columns: columns, Truncated: true, Rows: []engine.Row{
		{Data: body{"category": "a", "amount": int64(120), "region": "east", "id": int64(1)}},
		{Data: body{"category": "a", "amount": int64(90), "region": "west", "id": int64(2)}},
	}}
	sample := effectSample{Result: source}
	if err := sample.applyPlan(&released); err != nil {
		t.Fatal(err)
	}
	want := body{"category": "a", "row_count": 2, "amount_sum": "210"}
	if len(sample.Rows) != 1 || !reflect.DeepEqual(sample.Rows[0].Data, want) || *sample.groupResult != (groupCounts{2, 2, 1}) ||
		!sample.Truncated || !strings.Contains(sample.plannedPreview.HTML, "金额 合计：210") {
		t.Fatal(sample.Rows, sample.groupResult, sample.plannedPreview)
	}
	deniedSample := effectSample{Result: source, access: grant{Readable: []string{"category"}}}
	if err := deniedSample.applyPlan(plan); err == nil {
		t.Fatal("aggregation bypassed the measure's field grant")
	}
	stored := publishedRuleScript{Plan: &released, PlanSHA256: jsonFingerprint(plan), FieldIDs: plan.fieldIDs(), Grain: "group"}
	if err := checkPackageFields(nil, registeredTable{}, columns, &stored); err != nil {
		t.Fatal(err)
	}
}

// Compare independent data and conclusion calls, including a group split
// across source pages, filtering before reduction, and distinct null/empty keys.
func TestGroupOutputCombinesAllPages(t *testing.T) {
	plan, columns := groupFixture(t, "按 category、region 分组，统计记录数、金额总和、金额平均值、金额最小值、金额最大值",
		"当 amount 小于 0 时，剔除该行")
	row := func(region any, value any) engine.Row {
		return engine.Row{Data: body{"category": "a", "region": region, "amount": value}}
	}
	pages := []engine.Result{
		{Columns: columns, Rows: []engine.Row{row("east", "0.1"), row(nil, nil), row("east", "-80")}},
		{Columns: columns, Rows: []engine.Row{row("east", "0.2"), row("east", nil), row("", "3.50")}},
	}
	scan := func(visit func(engine.Result) error) error {
		for _, page := range pages {
			if err := visit(page); err != nil {
				return err
			}
		}
		return nil
	}
	script := publishedRuleScript{Plan: plan, PlanSHA256: jsonFingerprint(plan)}
	data, count, err := script.completeGroupOutput(scan, "orders", outputData)
	if err != nil || count != 6 || data["resultRowCount"] != 3 || data["keptRowCount"] != 5 || data["droppedRowCount"] != 1 || data["conclusions"] != nil {
		t.Fatal(data, count, err)
	}
	conclusions, _, err := script.completeGroupOutput(scan, "orders", outputConclusions)
	if err != nil || conclusions["records"] != nil {
		t.Fatal(conclusions, err)
	}
	records := data["records"].([]body)
	for i, record := range records {
		if !reflect.DeepEqual(record["data"], conclusions["conclusions"].([]body)[i]["evidence"]) {
			t.Fatal("group evidence differs from the data response")
		}
	}
	east := records[1]["data"].(body)
	if east["region"] != "east" || east["row_count"] != 3 || east["amount_sum"] != "0.3" || east["amount_avg"] != "0.15" ||
		east["amount_min"] != "0.1" || east["amount_max"] != "0.2" {
		t.Fatal(east)
	}
	if records[0]["data"].(body)["region"] != "" || records[2]["data"].(body)["region"] != nil || records[2]["data"].(body)["amount_sum"] != nil {
		t.Fatal(records)
	}
	empty, n, err := script.completeGroupOutput(func(visit func(engine.Result) error) error { return visit(engine.Result{}) }, "empty", outputData)
	if err != nil || n != 0 || len(empty["records"].([]body)) != 0 || empty["verification"] != "no_data" {
		t.Fatal(empty, err)
	}
}

// Invalid or ambiguous grouping must not silently fall through to a row
// preview. A candidate limited to another dataset must not group this dataset.
func TestGroupScopeAndInvalidFields(t *testing.T) {
	cols := []engine.Column{{FieldID: "cat", Field: "category", Label: "类别", Type: "string"}}
	rule := engine.AgentRule{RuleID: "g", Enabled: true}
	cfg := engine.Config{Datasets: []engine.Dataset{{DatasetID: "first"}, {DatasetID: "second"}}}
	for _, text := range []string{"按缺失分组，统计记录数", "按类别分组，统计类别最大值", "按类别分组，统计金额总和并删掉小于十的分组"} {
		rule.Instruction = text
		cfg.AgentLogicRules = []engine.AgentRule{rule}
		if _, err := compileDatasetPlan(cfg, "first", cols, engine.Table{}, nil); err == nil || asProblem(err).Details["reason"] != "INVALID_GROUP_RULE" {
			t.Fatalf("expected a concrete grouping diagnostic for %s, got %v", text, err)
		}
	}
	rule.Instruction = "按类别分组，统计记录数"
	cfg.AgentLogicRules = []engine.AgentRule{rule}
	cfg.RuleOptimization = &engine.RuleOptimization{LogicCards: []engine.RuleCard{{SourceRuleIDs: []string{"g"}, RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"first"}}}}}
	if plan, err := compileDatasetPlan(cfg, "second", cols, engine.Table{}, nil); err != nil || plan != nil {
		t.Fatal(plan, err)
	}
}

// A saved broad draft may already have a card specifying additional statistics.
// Verify multilingual field binding, shared-field metric lists and excluded
// operations using the same wording as a stored configuration.
func TestGroupUsesMetricsNamedByItsPolishedCard(t *testing.T) {
	inputs := []engine.Column{{FieldID: "cat", Field: "category", Type: "string"}, {FieldID: "amt", Field: "amount", Type: "integer"},
		{FieldID: "qty", Field: "qty", Label: "件数", Type: "integer"}}
	rule := engine.AgentRule{RuleID: "g", Instruction: "按種類分組，統計各個分組的所有指標情況", Enabled: true}
	cfg := engine.Config{AgentLogicRules: []engine.AgentRule{rule}, Datasets: []engine.Dataset{{DatasetID: "orders"}}}
	opt := &engine.RuleOptimization{LogicCards: []engine.RuleCard{{SourceRuleIDs: []string{"g"},
		Instruction: "按種類對全部資料分組，逐一分組統計記錄數，以及金額指標的合計與平均值；地區、狀態等非數值欄位不參與數值匯總，只作為分組或呈現維度。另統計件数最大值，不计算最小值。"}}}
	cfg.RuleOptimization = opt
	plan, err := compileDatasetPlan(cfg, "orders", inputs, engine.Table{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	source := engine.Result{Columns: inputs, Rows: []engine.Row{
		{Data: body{"category": "a", "amount": 120, "qty": 3}}, {Data: body{"category": "a", "amount": 90, "qty": 2}},
	}}
	sample := effectSample{Result: source}
	if err := sample.applyPlan(plan); err != nil {
		t.Fatal(err)
	}
	if len(sample.Rows) != 1 || !reflect.DeepEqual(sample.Rows[0].Data, body{"category": "a", "row_count": 2, "amount_sum": "210", "amount_avg": "105", "qty_max": "3"}) {
		t.Fatal(sample.Rows)
	}
	cfg.AgentLogicRules[0].Instruction = "按種類分組，統計金額總和與最小值"
	plan, err = compileDatasetPlan(cfg, "orders", inputs, engine.Table{}, nil)
	if err != nil || len(plan.Group.Metrics) != 2 || plan.Group.Metrics[1].Op != "min" {
		t.Fatal("an explicit draft metric must take priority over a card", plan, err)
	}
}

// TestInferredBusinessStatistics executes original business wording through a
// serialized plan. Repeat buyers count once, and restricted columns cannot bind.
func TestInferredBusinessStatistics(t *testing.T) {
	cols := []engine.Column{{FieldID: "cat", Field: "dept", Type: "string"}, {FieldID: "paid", Field: "netPaid", Type: "decimal"},
		{FieldID: "buyer", Field: "buyerKey", Type: "string"}, {FieldID: "gross", Field: "ordered", Type: "decimal"}}
	card := engine.RuleCard{SourceRuleIDs: []string{"sales"}, FieldBindings: []engine.RuleFieldBinding{
		{DatasetID: "shop", Term: "商品類別", FieldID: "cat"},
		{DatasetID: "shop", Term: "成交額", FieldID: "paid", Aggregation: "sum"},
		{DatasetID: "shop", Term: "購買人數", FieldID: "buyer", Aggregation: "distinct"},
		{DatasetID: "shop", Term: "交易筆數", Aggregation: "rows"},
		{DatasetID: "other", Term: "成交額", FieldID: "gross", Aggregation: "sum"},
	}}
	cfg := engine.Config{Datasets: []engine.Dataset{{DatasetID: "shop"}, {DatasetID: "other"}},
		AgentLogicRules:  []engine.AgentRule{{RuleID: "sales", Name: "成交表现", Enabled: true, Instruction: "按商品類別統計成交額和購買人數"}},
		RuleOptimization: &engine.RuleOptimization{LogicCards: []engine.RuleCard{card}}}
	compile := func(dataset string, columns []engine.Column) (*datasetExecutionPlan, error) {
		return compileDatasetPlan(cfg, dataset, columns, engine.Table{}, nil)
	}
	p, err := compile("shop", cols)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var frozen datasetExecutionPlan
	if err := json.Unmarshal(raw, &frozen); err != nil {
		t.Fatal(err)
	}
	sample := effectSample{Result: engine.Result{Columns: cols, Rows: []engine.Row{
		{Data: body{"dept": "食品", "netPaid": 120, "buyerKey": "甲", "ordered": 150}},
		{Data: body{"dept": "食品", "netPaid": 75, "buyerKey": "甲", "ordered": 90}},
	}}}
	if err := sample.applyPlan(&frozen); err != nil || len(sample.Rows) != 1 ||
		!reflect.DeepEqual(sample.Rows[0].Data, body{"dept": "食品", "row_count": 2, "netPaid_sum": "195", "buyerKey_distinct": 1}) {
		t.Fatalf("unexpected business statistics: %+v, %v", sample.Rows, err)
	}
	if sample.Columns[0].Label != "商品類別" || sample.Columns[2].Label != "成交額 合计" ||
		sample.Columns[3].Label != "購買人數 去重计数" {
		t.Fatal("technical aliases reached the business preview", sample.Columns)
	}
	if _, err := compile("shop", cols[:1]); err == nil {
		t.Fatal("removed measure still resolved")
	}
	if _, err := compile("other", cols); err == nil {
		t.Fatal("another dataset used the shop's dimension or buyer")
	}
	// The design can define 金额 as net paid even when a different column is
	// named amount. An explicitly named source alias keeps its original meaning.
	candidates := append(slices.Clone(cols), engine.Column{FieldID: "list", Field: "amount", Type: "decimal"})
	defined := groupFieldBindings{"金额": {Term: "金额", FieldID: "paid"}, "amount": {Term: "amount", FieldID: "paid"}}
	if got, ok := defined.resolve("金额", candidates); !ok || got.ID != "paid" {
		t.Fatal("hard-coded synonym displaced the unit's definition", got)
	}
	if _, ok := defined.resolve("amount", candidates); ok {
		t.Fatal("model redirected an explicit alias")
	}
	if got := implicitMetricTerms(cfg.AgentLogicRules)["sales"]; !slices.Equal(got, []string{"成交额", "購買人数"}) {
		t.Fatalf("wrong implicit metrics sent to the agent: %v", got)
	}
	cfg.AgentLogicRules[0].Instruction = "統計各商品類別的成交額"
	p, err = compile("shop", cols)
	if err != nil || len(p.Group.Keys) != 1 || p.Group.Keys[0].ID != "cat" || p.Group.Metrics[0].ID != "paid" {
		t.Fatal("grouping implied by 各…的… was lost", p, err)
	}
	if hints := implicitMetricTerms([]engine.AgentRule{{RuleID: "budget", Instruction: "统计前剔除负收入的退货记录，再按渠道汇总"}}); len(hints) != 0 {
		t.Fatal("a budget operation was misclassified as a metric", hints)
	}
	cfg.AgentLogicRules[0].Instruction = "統計交易筆數"
	p, err = compile("shop", cols)
	if err != nil || p.Group == nil || len(p.Group.Keys) != 0 || len(p.Group.Metrics) != 0 {
		t.Fatal("business row count did not use the built-in count", p, err)
	}
	cfg.AgentLogicRules[0].Instruction = "統計成交額平均值"
	p, err = compile("shop", cols)
	if err != nil || len(p.Group.Keys) != 0 || len(p.Group.Metrics) != 1 || p.Group.Metrics[0].Op != "avg" || p.Group.Metrics[0].ID != "paid" {
		t.Fatal("explicit operation did not take precedence", p, err)
	}
}
