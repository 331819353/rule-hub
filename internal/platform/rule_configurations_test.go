package platform

import (
	"encoding/json"
	"testing"

	"rulehub/internal/engine"
)

func TestSplitRuleConfigurationsPreservesTopicBindingsAndCardKeys(t *testing.T) {
	unitConfig := json.RawMessage(`{"name":"经营分析","analysisMarkdown":"经营指标","agentLogicRules":[{"ruleId":"revenue","enabled":true,"instruction":"比较收入"}]}`)
	first, second := 1, 2
	unit := &object{Code: "business", Config: unitConfig, CurrentVersion: &second, Versions: map[int]*version{
		1: {Version: 1, Config: unitConfig}, 2: {Version: 2, Config: unitConfig},
	}}
	topicConfig := json.RawMessage(`{"name":"经营主题","sections":[{"sectionCode":"business","title":"经营指标","sceneCode":"business","sceneVersion":1}]}`)
	topic := &object{Code: "operations", Config: topicConfig, Versions: map[int]*version{1: {Version: 1, Config: topicConfig}}}
	tenant := &tenantState{Resources: map[string]map[string]*object{
		"scenes": {unit.Code: unit}, "topics": {topic.Code: topic},
	}}
	if err := splitRuleConfigurations(tenant); err != nil {
		t.Fatal(err)
	}
	rules := tenant.Resources[ruleConfigurations][unit.Code]
	if rules == nil || *rules.CurrentVersion != 2 || unitReference(rules.Versions[1].Config) != (reference{"scenes", "business", 1}) {
		t.Fatalf("legacy release was not copied with its unit binding: %+v", rules)
	}
	refs := references("topics", topic.Versions[1].Config)
	if len(refs) != 1 || refs[0] != (reference{ruleConfigurations, "business", 1}) {
		t.Fatalf("legacy topic must keep the original rule snapshot: %v", refs)
	}
	before, err := engine.DecodeConfig(unit.Versions[1].Config)
	if err != nil {
		t.Fatal(err)
	}
	after, err := engine.DecodeConfig(rules.Versions[1].Config)
	if err != nil {
		t.Fatal(err)
	}
	if effectCardConfig(before, before.AnalysisMarkdown) != effectCardConfig(after, after.AnalysisMarkdown) {
		t.Fatal("the existing effect card key must be valid after the split")
	}

	unit.CurrentVersion = &first
	if err := splitRuleConfigurations(tenant); err != nil {
		t.Fatal(err)
	}
	if *tenant.Resources[ruleConfigurations][unit.Code].CurrentVersion != 2 {
		t.Fatal("rerunning the migration must preserve the independent rule pointer")
	}
}
