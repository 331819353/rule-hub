package platform

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// scopeMergeHandler 构造「规则只适用于 d1，却有人把它做到 d7 上」的场景：实际趋势与同比趋势两个数据集。
func scopeMergeHandler(t *testing.T) *ruleConfigMCPHandler {
	t.Helper()
	column := func(name, kind string) engine.Column { return engine.Column{Field: name, Label: name, Type: kind} }
	rows := []body{
		{"name": "国内", "entity_name": "Haier-冰洗", "v": "1"},
		{"name": "GEA-制冷", "entity_name": "GEA", "v": "-2"},
	}
	cols := []engine.Column{column("name", "string"), column("entity_name", "string"), column("v", "decimal")}
	inputs := []conclusionDatasetInput{
		{ID: "d1", Name: "产业收入实际趋势", Dataset: "x1", Columns: cols, Rows: rows},
		{ID: "d7", Name: "产业收入同比趋势", Dataset: "x7", Columns: cols, Rows: rows},
	}
	opt := &engine.RuleOptimization{LogicCards: []engine.RuleCard{{
		Title: "收入连续负增长判定", Category: engine.CardCalculation, Instruction: "以同比口径判断各月是否连续负增长",
		RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"x1"}},
		Assertions: []engine.RuleAssertion{
			{ID: "a1", Kind: engine.AssertionRowsMatch, Description: "只含白名单标准对象行",
				Conditions: []engine.AssertionCondition{{Field: "name", Op: "in", Value: []any{"国内", "海尔海外", "GEA", "FPA", "CANDY"}}}},
			{ID: "a2", Kind: engine.AssertionRowsExclude, Description: "组织树子段行不参与判定",
				Conditions: []engine.AssertionCondition{{Field: "entity_name", Op: "starts_with", Value: "Haier-"}}},
		},
	}}}
	return newRuleConfigMCPHandler(&unitAnalysisJob{
		ids:          map[string]string{"x1": "d1", "x7": "d7"},
		inputs:       inputs,
		optimization: opt,
	})
}

// processMerge 在指定数据集上按规则 L1 加工一次。
func (h *ruleConfigMCPHandler) processMerge(t *testing.T, ds string) {
	t.Helper()
	call := `{"dataset":"` + ds + `","steps":[{"op":"derive","ruleRef":"L1","field":"rate","expr":"{v} * 1"}]}`
	if r := h.processDataset(json.RawMessage(call)); r.IsError {
		t.Fatalf("%+v", r.Content)
	}
}

// TestVerificationMergesRepeatedScopeFailures 同一规则在多个数据集上挂错只报一条：否则 40 条上限会被同一原因占满，
// 真正待修正的断言失败看不到。
func TestVerificationMergesRepeatedScopeFailures(t *testing.T) {
	h := scopeMergeHandler(t)
	for _, ds := range []string{"d1", "d7", "d7"} {
		h.processMerge(t, ds)
	}
	v := h.runVerification()
	var scope []verificationIssue
	for _, f := range v.Failures {
		if f.Code == "RULE_REF_SCOPE" {
			scope = append(scope, f)
		}
	}
	if len(scope) != 1 {
		t.Fatalf("同一规则的挂错未合并：%+v", v.Failures)
	}
	if !strings.Contains(scope[0].Message, "同类问题共") || !strings.Contains(scope[0].Message, "该规则只适用于数据集 d1") {
		t.Fatalf("合并后的说明不完整：%s", scope[0].Message)
	}
	// 断言失败仍然逐条可见，且指出口径不同这类可执行改法。
	if !slices.Contains(issueCodes(v.Failures), "ASSERTION_FAILED:L1") {
		t.Fatalf("断言失败被挤掉：%+v", issueCodes(v.Failures))
	}
	if !strings.Contains(scope[0].Message, "同比口径") {
		t.Fatalf("挂错说明未指出口径不同：%s", scope[0].Message)
	}
}

// TestUnsatisfiableAssertionNotBlamedOnProcessing 断言条件在源数据里一行都不成立时，只作为断言写错的提示，
// 不再算作加工失败：否则链路永远无法交付。条件取值存在时仍逐行核对。
func TestUnsatisfiableAssertionNotBlamedOnProcessing(t *testing.T) {
	h := scopeMergeHandler(t)
	// 「参与判定的每一行都是白名单标准对象行」，但白名单写的是组织树名称（entity_name 从不是这几个值）。
	h.job.optimization.LogicCards[0].Assertions = []engine.RuleAssertion{{
		ID: "a3", Kind: engine.AssertionRowsMatch, Description: "只含白名单标准对象行",
		Conditions: []engine.AssertionCondition{{Field: "entity_name", Op: "in", Value: []any{"国内", "海尔海外"}}},
	}}
	h.processMerge(t, "d1")
	v := h.runVerification()
	for _, f := range v.Failures {
		if f.Code == "ASSERTION_FAILED" {
			t.Fatalf("写错的断言仍被算作加工失败：%+v", f)
		}
	}
	if !slices.Contains(issueCodes(v.Warnings), "ASSERTION_UNSATISFIABLE:L1") {
		t.Fatalf("写错的断言没有提示：%+v", issueCodes(v.Warnings))
	}
	for _, w := range v.Warnings {
		if w.Code == "ASSERTION_UNSATISFIABLE" && !strings.Contains(w.Message, "entity_name in 国内") {
			t.Fatalf("提示未写出写错的条件：%s", w.Message)
		}
	}

	// 条件取值存在时仍要逐行核对：Haier- 前缀行必须被拦住。
	h2 := scopeMergeHandler(t)
	h2.job.optimization.LogicCards[0].Assertions = []engine.RuleAssertion{{
		ID: "a4", Kind: engine.AssertionRowsExclude, Description: "组织树子段行不参与判定",
		Conditions: []engine.AssertionCondition{{Field: "entity_name", Op: "starts_with", Value: "Haier-"}},
	}}
	h2.processMerge(t, "d1")
	if v := h2.runVerification(); !slices.Contains(issueCodes(v.Failures), "ASSERTION_FAILED:L1") {
		t.Fatalf("源数据里存在的排除条件未被核对：%+v", v.Failures)
	}
}
