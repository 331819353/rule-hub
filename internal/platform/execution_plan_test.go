package platform

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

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
		return compileDatasetPlan(engine.Config{AgentLogicRules: []engine.AgentRule{rule}}, "stock", columns, engine.Table{})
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

// Budget, attainment and attribution wording is no longer intercepted by a
// template: every such rule compiles without error and is left to the dataset
// script that Pi authors from the business design, rules and fields.
func TestBudgetWordingIsAuthoredByPi(t *testing.T) {
	columns := []engine.Column{{FieldID: "p", Field: "period", Type: "date"}, {FieldID: "c", Field: "channel", Type: "string"},
		{FieldID: "r", Field: "revenue", Type: "decimal"}, {FieldID: "b", Field: "budget", Type: "decimal"}}
	for _, instruction := range []string{
		"统计前剔除负收入的退货记录，再按渠道汇总",
		"比较净收入与预算收入，达成率使用汇总净收入除以汇总预算收入",
		"分析预算未达成的主要原因",
		"突出各期缺口最大的渠道，并按月展示达成率走势",
	} {
		rule := engine.AgentRule{RuleID: "r1", Name: "预算", Enabled: true, Instruction: instruction}
		style := engine.AgentRule{RuleID: "s1", Name: "颜色", Enabled: true, Instruction: "未达标的指标标红"}
		plan, err := compileDatasetPlan(engine.Config{AgentLogicRules: []engine.AgentRule{rule}, AgentStyleRules: []engine.AgentRule{style}}, "sales", columns, engine.Table{})
		if err != nil {
			t.Fatalf("%q blocked: %v", instruction, err)
		}
		if plan == nil || !plan.needsAnalysis() || plan.Contract == legacyBudgetPackageContract {
			t.Fatalf("%q is not left to the authored script: %+v", instruction, plan)
		}
		authored, err := authoredDatasetPlan("sales", plan, columns, engine.Table{})
		if err != nil || !authored.isAnalysis() {
			t.Fatalf("%q did not become an analysis plan: %+v %v", instruction, authored, err)
		}
	}
}

// In lenient mode every text rule the compiler cannot bind becomes a Pi gap,
// while a failing user acceptance example remains an error.
func TestLenientCompilerHandsUnboundRulesToPi(t *testing.T) {
	table := engine.Table{ID: "orders", Fields: []engine.Field{
		{ID: "id", Alias: "id", Type: "string"}, {ID: "amount", Alias: "amount", Type: "string"},
	}, SortKeyFieldIDs: []string{"id"}}
	columns := []engine.Column{{FieldID: "id", Field: "id", Type: "string"}, {FieldID: "amount", Field: "amount", Type: "string"}}
	cfg := engine.Config{Name: "orders", AgentLogicRules: []engine.AgentRule{
		// The interface sends amounts as text, so the native threshold cannot bind.
		{RuleID: "threshold", Name: "金额", Enabled: true, Instruction: "当 amount 大于 100 时，标记为 大额"},
		{RuleID: "having", Name: "组筛选", Enabled: true, Instruction: "只保留金额合计超过 10 万的组"},
	}}
	if _, err := compileDatasetPlan(cfg, "", columns, table); err == nil {
		t.Fatal("strict compilation must still report the unbound rule")
	}
	plan, err := compileLenientDatasetPlan(cfg, "", columns, table)
	if err != nil || !plan.needsAnalysis() {
		t.Fatalf("lenient compilation must hand the rules to Pi: %+v (%v)", plan, err)
	}
	handed := map[string]bool{}
	for _, gap := range plan.Gaps {
		if gap.Kind == gapKindInstruction {
			handed[gap.RuleID] = true
		}
	}
	if !handed["threshold"] || !handed["having"] {
		t.Fatalf("expected both rules as Pi gaps, got %+v", plan.Gaps)
	}
	numeric := []engine.Column{columns[0], {FieldID: "amount", Field: "amount", Type: "decimal"}}
	cfg.AgentLogicRules = []engine.AgentRule{{RuleID: "threshold", Name: "金额", Enabled: true, Instruction: "当 amount 大于 100 时，标记为 大额",
		TestCases: []engine.RuleTestCase{{Input: json.RawMessage(`"50"`), Expected: "match"}}}}
	if _, err := compileLenientDatasetPlan(cfg, "", numeric, table); err == nil {
		t.Fatal("a failing acceptance example must remain an error")
	}
}
