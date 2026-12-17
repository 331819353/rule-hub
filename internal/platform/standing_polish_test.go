package platform

import (
	"testing"

	"rulehub/internal/engine"
)

// TestStandingPolishSurvivesDraftEdits 润色一经生成即持续生效：之后修改、增删草稿不会让它失效，
// 执行的仍是润色卡片；没有记录来源草稿的旧结果在草稿变化后按原规则回退到草稿。
func TestStandingPolishSurvivesDraftEdits(t *testing.T) {
	original := []engine.AgentRule{{RuleID: "r1", Enabled: true, Instruction: "按区域汇总销售额"}}
	polished := draftRuleOptimization(ruleDrafts{Logic: original})
	polished.LogicCards[0].Instruction = "按区域汇总销售额，降序排列"
	polished.SourceLogicRules = original

	if got, ok := standingPolish(&polished, original, nil, nil); !ok || got.LogicCards[0].Instruction != "按区域汇总销售额，降序排列" {
		t.Fatal("polish not used for its own drafts", ok)
	}
	edited := []engine.AgentRule{{RuleID: "r1", Enabled: true, Instruction: "按门店汇总"}, {RuleID: "r2", Enabled: true, Instruction: "新增规则"}}
	got, ok := standingPolish(&polished, edited, nil, nil)
	if !ok || len(got.LogicCards) != 1 || got.LogicCards[0].Instruction != "按区域汇总销售额，降序排列" {
		t.Fatalf("polish dropped after draft edits: %v %+v", ok, got.LogicCards)
	}
	legacy := polished
	legacy.SourceLogicRules = nil
	if _, ok := standingPolish(&legacy, edited, nil, nil); ok {
		t.Fatal("legacy polish without source drafts should not survive edits")
	}
	if _, ok := standingPolish(nil, edited, nil, nil); ok {
		t.Fatal("nil polish accepted")
	}
}
