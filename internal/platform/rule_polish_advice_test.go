package platform

import (
	"encoding/json"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// Publishing needs one enabled rule with an instruction, logic or style; a
// disabled or blank rule does not count.
func TestPublishRequiresAnEnabledRule(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg  engine.Config
		want bool
	}{
		"none":     {engine.Config{Name: "空"}, false},
		"disabled": {engine.Config{AgentLogicRules: []engine.AgentRule{{RuleID: "a", Instruction: "复核差额"}}}, false},
		"blank":    {engine.Config{AgentStyleRules: []engine.AgentRule{{RuleID: "a", Enabled: true, Instruction: "  "}}}, false},
		"logic":    {engine.Config{AgentLogicRules: []engine.AgentRule{{RuleID: "a", Enabled: true, Instruction: "复核差额"}}}, true},
		"style":    {engine.Config{AgentStyleRules: []engine.AgentRule{{RuleID: "a", Enabled: true, Instruction: "差额标红"}}}, true},
	} {
		raw, _ := json.Marshal(tc.cfg)
		err := requireEnabledRule(raw)
		if (err == nil) != tc.want {
			t.Errorf("%s: err = %v, want pass %v", name, err, tc.want)
		}
		if err != nil && asProblem(err).Code != "INVALID_CONFIGURATION" {
			t.Errorf("%s: unexpected code %v", name, err)
		}
	}
}

// A blank design falls back to the default business-operations design; a
// user-defined design is used verbatim.
func TestDesignsDefaultToBusinessOperationsAnalysis(t *testing.T) {
	if unitDesignOrDefault(" \n") != defaultUnitDesign || topicDesignOrDefault("") != defaultTopicDesign {
		t.Fatal("blank designs must use the defaults")
	}
	if !strings.Contains(defaultUnitDesign, "经营") || !strings.Contains(defaultTopicDesign, "经营") {
		t.Fatal("the defaults must analyse business operations")
	}
	if unitDesignOrDefault("只看库存") != "只看库存" || topicDesignOrDefault("只看利润") != "只看利润" {
		t.Fatal("a user-defined design must be used as written")
	}
}
