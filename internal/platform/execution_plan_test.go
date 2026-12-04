package platform

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

func TestCompleteRowsDiscardEarlierBatchesOnLateFailure(t *testing.T) {
	script := publishedRuleScript{Plan: &datasetExecutionPlan{DatasetID: "stock", Contract: rowPlanContract}}
	interrupted := errors.New("last page unavailable")
	scan := func(visit func(engine.Result) error) error {
		for range 5 {
			if err := visit(engine.Result{Rows: make([]engine.Row, 256), Examined: 256}); err != nil {
				return err
			}
		}
		return interrupted
	}
	for _, kind := range []serviceOutput{outputData, outputConclusions} {
		got, count, err := script.completeRowOutput(scan, "stock", kind)
		if !errors.Is(err, interrupted) || got != nil || count != 0 {
			t.Fatalf("partial %s escaped, count=%d err=%v", kind, count, err)
		}
	}
}

func TestPublishedPlanValidatesEntireRuleAndBusinessCases(t *testing.T) {
	rule := engine.AgentRule{RuleID: "risk", Name: "库存风险", Enabled: true, Instruction: "当 可售天数 小于 7 时，标记为 库存风险"}
	columns := []engine.Column{{FieldID: "days", Field: "available_days", Label: "可售天数", Type: "decimal"}}
	compile := func(rule engine.AgentRule) (*datasetExecutionPlan, error) {
		return compileDatasetPlan(engine.Config{AgentLogicRules: []engine.AgentRule{rule}}, "stock", columns, engine.Table{}, nil)
	}
	plan, err := compile(rule)
	if err != nil || len(plan.Steps) != 1 || len(plan.Steps[0].TestCases) != 4 {
		t.Fatalf("missing compiled fixtures: %v %v", plan, err)
	}
	rows := engine.Result{Rows: []engine.Row{{Data: map[string]any{"available_days": "6.99999999999999999999"}}, {Data: map[string]any{"available_days": "7"}}, {Data: map[string]any{"available_days": nil}}}}
	data, err := plan.rowOutput(rows, "库存", fingerprint(plan), outputData)
	if err != nil {
		t.Fatal(err)
	}
	conclusions, err := plan.rowOutput(rows, "库存", fingerprint(plan), outputConclusions)
	if err != nil {
		t.Fatal(err)
	}
	for i, status := range []string{"match", "no_match", "unknown"} {
		record := data["records"].([]body)[i]
		conclusion := conclusions["conclusions"].([]body)[i]
		if record["decisions"].([]body)[0]["status"] != status || fingerprint(record["decisions"]) != fingerprint(conclusion["decisions"]) {
			t.Fatalf("unexpected decision: %+v", record)
		}
	}
	// A clause this executor cannot compile is recorded as a capability gap
	// instead of blocking the release; the rule is retained but not evaluated.
	for _, suffix := range []string{"，并对外发邮件", "；否则记录为高库存"} {
		modified := rule
		modified.Instruction += suffix
		plan, err := compile(modified)
		if err != nil {
			t.Fatalf("%s blocked compilation: %v", suffix, err)
		}
		if len(plan.Gaps) == 0 {
			t.Fatalf("%s did not record a capability gap", suffix)
		}
	}
	for _, bad := range []engine.RuleTestCase{{Input: json.RawMessage("7"), Expected: "match"}, {Input: json.RawMessage(`"invalid"`), Expected: "invalid"}, {Expected: "unknown"}} {
		modified := rule
		modified.TestCases = []engine.RuleTestCase{bad}
		if _, err := compile(modified); err == nil {
			t.Fatalf("bad business fixture accepted: %+v", bad)
		}
	}
	pkg, err := new(Server).generatePublishedPackage(context.Background(), []packageReleaseInput{{spec: publishedRuleScript{packageSource: packageSource{DatasetID: "stock"}, Plan: plan}}})
	if err == nil || pkg != nil {
		t.Fatal("a compiled row plan cannot be published without a Pi script", err)
	}
}

func TestPlannedBudgetUsesEligibleKeysAndAmounts(t *testing.T) {
	rule := engine.AgentRule{RuleID: "refunds", Name: "剔除退货", Enabled: true, Instruction: "统计前剔除负收入的退货记录，再按渠道汇总。"}
	profile := &budgetProfile{actual: "revenue", channel: "channel", period: "period", budget: "budget"}
	columns := []engine.Column{{FieldID: "r", Field: "revenue", Type: "decimal"}, {FieldID: "p", Field: "period", Type: "date"}, {FieldID: "c", Field: "channel", Type: "string"}, {FieldID: "b", Field: "budget", Type: "decimal"}}
	plan, err := compileDatasetPlan(engine.Config{AgentLogicRules: []engine.AgentRule{rule}}, "sales", columns, engine.Table{}, profile)
	if err != nil {
		t.Fatal(err)
	}
	var rows []engine.Row
	for i, money := range []string{"100", "-20"} {
		rows = append(rows, engine.Row{SourceKey: []any{i + 1}, Data: map[string]any{"revenue": money, "period": "2026-11-01", "channel": "A", "budget": "200"}})
	}
	filtered, err := plan.filterBudgetRows(rows)
	if err != nil {
		t.Fatal(err)
	}
	input, keys, err := budgetScriptInput(effectSample{Result: engine.Result{Rows: filtered}, budget: profile}, "sales")
	if err != nil {
		t.Fatal(err)
	}
	groups := referenceBudgetFixture(input.Rows)
	if len(keys) != 1 || keys[0][0] != 1 || groups[0].Rows != 1 || groups[0].Actual != "10000" {
		t.Fatalf("refund still contributes to recomputation: %+v %+v", keys, groups)
	}
	if !slices.Equal(plan.fieldIDs(), []string{"b", "c", "p", "r"}) {
		t.Fatal(plan.fieldIDs())
	}
}

func TestNativePlanPreservesExactNumbersWhenReadingARelease(t *testing.T) {
	var release publishedRulePackage
	raw := `{"contract":"dataset-plans-v1","scripts":[{"plan":{"structured":{"logicRules":[{"condition":{"fieldId":"value","operator":"eq","value":9007199254740993},"action":{"type":"setField","value":9007199254740995}}]}}}]}`
	if err := json.Unmarshal([]byte(raw), &release); err != nil {
		t.Fatal(err)
	}
	rule := release.Scripts[0].Plan.Native.Logic[0]
	if rule.Condition.Value != json.Number("9007199254740993") || rule.Action.Value != json.Number("9007199254740995") {
		t.Fatalf("rounded native operands: %#v", rule)
	}
}

func TestStructuredRulesOnOracleBudgetFieldsKeepRowSemantics(t *testing.T) {
	table := engine.Table{ID: "sales", SourceID: "ora", SortKeyFieldIDs: []string{"period"}, Fields: []engine.Field{
		{ID: "period", ColumnName: "STAT_DATE", Type: "date"},
		{ID: "channel", ColumnName: "CHANNEL_NAME", Type: "string"},
		{ID: "actual", ColumnName: "NET_REVENUE", Type: "decimal"},
		{ID: "budget", ColumnName: "BUDGET_REVENUE", Type: "decimal"},
	}}
	var columns []engine.Column
	for _, f := range table.Fields {
		columns = append(columns, engine.Column{FieldID: f.ID, Field: f.ID, Type: f.Type})
	}
	rq := &request{tenant: &tenantState{Sources: map[string]sourceRegistration{"ora": {Connection: &dbconnection.Config{ConnectorType: "oracle"}}}}}
	profile := effectBudgetProfile(rq, registeredTable{Table: table, Registration: &resultRegistration{Table: table}}, columns)
	if profile == nil {
		t.Fatal("expected the Oracle channel budget profile")
	}
	compile := func(cfg engine.Config) (*datasetExecutionPlan, error) {
		return compileDatasetPlan(cfg, "", columns, table, profile)
	}
	legacy, err := compile(engine.Config{})
	if err != nil || legacy == nil || legacy.Contract != budgetPackageContract {
		t.Fatalf("default budget template: %+v, %v", legacy, err)
	}
	style := engine.Rule{RuleID: "warn", Enabled: true, Condition: engine.Condition{FieldID: "actual", Operator: "lt", Value: "0"},
		Action: engine.Action{Type: "setCellStyle", FieldID: "actual"}}
	plan, err := compile(engine.Config{StyleRules: []engine.Rule{style}})
	if err != nil || plan == nil || plan.Contract != rowPlanContract {
		t.Fatalf("expected a row plan: %+v, %v", plan, err)
	}
	result, err := plan.rowOutput(engine.Result{Rows: []engine.Row{{Data: map[string]any{"actual": "-2.50"}, Hits: []engine.Hit{{RuleID: "warn"}}}}},
		"sales", fingerprint(plan), outputConclusions)
	if err != nil {
		t.Fatal(err)
	}
	verdict := result["conclusions"].([]body)[0]["decisions"].([]body)[0]
	if verdict["ruleId"] != "warn" || verdict["status"] != "match" {
		t.Fatalf("structured verdict missing from row: %+v", verdict)
	}
	explicit := []engine.AgentRule{{RuleID: "budget", Name: "预算", Enabled: true, Instruction: "剔除负收入后按渠道汇总"}}
	for _, cfg := range []engine.Config{
		{AgentLogicRules: explicit, StyleRules: []engine.Rule{style}},
		{AgentLogicRules: explicit, LogicRules: []engine.Rule{{RuleID: "class", Enabled: true, Action: engine.Action{Type: "classify"}}}},
		{AgentLogicRules: explicit, DerivedFields: []engine.DerivedField{{FieldID: "out"}}},
	} {
		// The budget contract cannot carry this row output. The gap is recorded
		// and the plan degrades to per-row semantics rather than blocking.
		plan, err := compile(cfg)
		if err != nil {
			t.Fatalf("aggregate blocked by row output: %v", err)
		}
		if len(plan.Gaps) == 0 || plan.Contract != rowPlanContract {
			t.Fatalf("aggregate did not record and degrade: %+v", plan)
		}
	}
	preFilter := style
	preFilter.Action = engine.Action{Type: "dropRow"}
	compatible, err := compile(engine.Config{AgentLogicRules: explicit, LogicRules: []engine.Rule{preFilter}})
	if err != nil || compatible.Contract != budgetPackageContract || len(compatible.Native.Logic) != 1 {
		t.Fatalf("budget with a native input filter: %+v, %v", compatible, err)
	}
}
