package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"rulehub/internal/engine"
)

// TestMultiDatasetPolishSurvivesSave 适用于多个数据集的规则按数据集分别复核，核对项合计可超过单个数据集的上限；
// 复核后的结果必须能原样保存，不能在保存草稿时被当作失效内容去掉。
func TestMultiDatasetPolishSurvivesSave(t *testing.T) {
	const perDataset = 4
	logic := []engine.AgentRule{{RuleID: "r1", Name: "首次拐点", Type: "anomaly", Enabled: true, Instruction: "只统计状态为 1 至 4 的记录"}}
	card := engine.RuleCard{Title: "首次拐点", Instruction: logic[0].Instruction, SourceRuleIDs: []string{"r1"}, Category: engine.CardFilter}
	fields := map[string]optimizationDataset{}
	datasets := []body{}
	ids := []string{"d1", "d2", "d3"}
	for _, id := range ids {
		fields[id] = optimizationDataset{Name: id, Fields: []optimizationField{{Field: "amount", Type: "decimal"}}}
		datasets = append(datasets, body{"datasetId": id, "tableId": "table_" + id, "name": id})
		for i := range perDataset {
			card.Assertions = append(card.Assertions, engine.RuleAssertion{Kind: engine.AssertionRowsMatch, DatasetID: id,
				Description: fmt.Sprintf("金额大于 %d", i+1), Conditions: []engine.AssertionCondition{{Field: "amount", Op: "gt", Value: float64(i + 1)}}})
		}
	}
	result := engine.RuleOptimization{LogicCards: []engine.RuleCard{card}, StyleCards: []engine.RuleCard{}, Changes: []string{}, Conflicts: []engine.RuleConflict{},
		DraftFingerprint: ruleDrafts{Logic: logic}.fingerprint(), SourceLogicRules: logic}
	qualifyRuleAssertions(context.Background(), &result, fields, nil, nil, nil)
	if got := len(result.LogicCards[0].Assertions); got != perDataset*len(ids) {
		t.Fatalf("admitted %d assertions", got)
	}
	raw, err := json.Marshal(body{"name": "趋势判断", "datasets": datasets, "agentLogicRules": logic, "ruleOptimization": result})
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]json.RawMessage
	if err := json.Unmarshal(dropStaleRuleOptimization("scenes", raw), &saved); err != nil || saved["ruleOptimization"] == nil {
		t.Fatalf("saving removed the polish result: %v", err)
	}
	// 单个数据集仍受上限约束。
	over := result
	over.LogicCards = []engine.RuleCard{card}
	over.LogicCards[0].Assertions = nil
	for range engine.MaxCardAssertions + 1 {
		over.LogicCards[0].Assertions = append(over.LogicCards[0].Assertions, card.Assertions[0])
	}
	if currentRuleOptimization(over, logic, nil, ids) {
		t.Fatal("one dataset must stay within the assertion limit")
	}
}
