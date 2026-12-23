package platform

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// scopedDatasetsHandler 构造两个数据集：第一条规则只适用于利润，第二条规则与样式规则适用于全部。
func scopedDatasetsHandler() *ruleConfigMCPHandler {
	cols := []engine.Column{{Field: "月份", Label: "月份", Type: "string"}, {Field: "金额", Label: "金额", Type: "decimal"}}
	rows := []body{{"月份": "2026-01", "金额": "10"}}
	opt := &engine.RuleOptimization{
		LogicCards: []engine.RuleCard{
			{Title: "利润完成率", Instruction: "计算利润完成率", RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"b"}}},
			{Title: "逐月汇总", Instruction: "逐月汇总金额"},
		},
		StyleCards: []engine.RuleCard{{Title: "标红", Instruction: "下降标红"}},
	}
	return newRuleConfigMCPHandler(&unitAnalysisJob{
		ids: map[string]string{"a": "d1", "b": "d2"},
		inputs: []conclusionDatasetInput{
			{ID: "d1", Name: "产业收入实际趋势", Dataset: "a", Columns: cols, Rows: rows},
			{ID: "d2", Name: "产业利润完成率趋势", Dataset: "b", Columns: cols, Rows: rows},
		},
		optimization: opt, orchestrating: true,
	})
}

// TestDatasetRulesListEveryDataset: 对照表给出实际名称与适用规则；分组阶段只列本组规则。
func TestDatasetRulesListEveryDataset(t *testing.T) {
	h := scopedDatasetsHandler()
	if got, want := fmt.Sprint(h.datasetRules()), "[map[id:d1 name:产业收入实际趋势 rules:[L2 S1]] map[id:d2 name:产业利润完成率趋势 rules:[L1 L2 S1]]]"; got != want {
		t.Fatalf("dataset rules = %s, want %s", got, want)
	}
	group := h.groupView(unitGroupPlan{Group: 1, Cards: []string{"L1"}})
	if got, want := fmt.Sprint(group.datasetRules()), "[map[id:d1 name:产业收入实际趋势 rules:[]] map[id:d2 name:产业利润完成率趋势 rules:[L1]]]"; got != want {
		t.Fatalf("group dataset rules = %s, want %s", got, want)
	}
	result := h.getUnitContext()
	raw, _ := json.Marshal(result)
	if text := string(raw); !strings.Contains(text, "datasetRulesNotice") {
		t.Fatalf("unit context has no dataset rules: %s", text)
	}
}

// TestAssertionOnWrongDatasetNamesTheRightOnes: 规则挂错数据集时，报错直接给出可用的数据集。
func TestAssertionOnWrongDatasetNamesTheRightOnes(t *testing.T) {
	h := scopedDatasetsHandler()
	result := h.declareAssertions(json.RawMessage(`{"ruleRef":"L1","assertions":[{"id":"x1","kind":"covers","datasetId":"d1","description":"每个月份都纳入"}]}`))
	raw, _ := json.Marshal(result)
	if text := string(raw); !result.IsError || !strings.Contains(text, "d2（产业利润完成率趋势）") {
		t.Fatalf("wrong dataset error = %s", text)
	}
}
