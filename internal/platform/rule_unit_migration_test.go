package platform

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"rulehub/internal/engine"
)

// TestRuleConfigurationsMergeIntoUnits 验证旧“规则配置”迁移到分析单元：规则版本追加为单元版本，
// 当前版本与草稿并入单元，主题章节、自动绑定与发布清单改引用单元版本且摘要仍然有效。
func TestRuleConfigurationsMergeIntoUnits(t *testing.T) {
	one := 1
	unitV1 := json.RawMessage(`{"name":"单元","datasets":[{"datasetId":"ds","tableId":"sales"}]}`)
	unit := &object{Code: "unit", CurrentVersion: &one, DraftRevision: 4, Config: unitV1, Versions: map[int]*version{1: {Version: 1, Config: unitV1}}}
	fixed := json.RawMessage(`{"name":"单元","datasets":[{"datasetId":"ds","tableId":"sales"}],"analysisUnitCode":"unit","analysisUnitVersion":1,
		"agentLogicRules":[{"ruleId":"a","enabled":true,"instruction":"金额合计"}]}`)
	following := json.RawMessage(`{"name":"旧底稿","analysisUnitCode":"unit","analysisUnitVersion":1,"analysisUnitFollowCurrent":true,
		"agentLogicRules":[{"ruleId":"a","enabled":true,"instruction":"金额按区域合计"}]}`)
	draft := json.RawMessage(`{"name":"单元","analysisUnitCode":"unit","agentLogicRules":[{"ruleId":"a","enabled":true,"instruction":"草稿规则"}]}`)
	two := 2
	pkg := json.RawMessage(`{"verification":"tested"}`)
	ruleA := &object{Code: "rule_a", CurrentVersion: &two, Config: draft, Versions: map[int]*version{
		1: {Version: 1, Config: fixed, RuleReview: &ruleReview{UnitVersion: 1}},
		2: {Version: 2, Config: following, RulePackage: pkg},
	}}
	deletedAt := time.Now()
	ruleOld := &object{Code: "rule_old", DeletedAt: &deletedAt, Config: fixed, Versions: map[int]*version{1: {Version: 1, Config: fixed}}}
	ruleGone := &object{Code: "rule_gone", Config: json.RawMessage(`{"analysisUnitCode":"missing"}`), Versions: map[int]*version{}}

	topicV1 := json.RawMessage(`{"name":"主题","sections":[
		{"sectionCode":"s1","title":"一","sceneCode":"unit","sceneVersion":1,"followCurrent":true,"boundRule":{"code":"rule_a","version":1}},
		{"sectionCode":"s2","title":"二","sceneCode":"rule_gone","sceneVersion":3,"ruleConfiguration":true}]}`)
	resolvedV2, _ := withLegacyRuleFields(unitV1, following)
	topic := &object{Code: "t", Config: json.RawMessage(`{"name":"主题","sections":[{"sectionCode":"s1","title":"一","sceneCode":"rule_a","sceneVersion":0,"ruleConfiguration":true,"followCurrent":true}]}`),
		Versions: map[int]*version{1: {Version: 1, Config: topicV1, Manifest: &releaseManifest{
			Current:      map[string]int{"rule-configurations/rule_a": 2},
			Dependencies: []releaseDependency{dependencyAt(reference{legacyRuleConfigurations, "rule_a", 2}, &version{Config: resolvedV2, RulePackage: pkg})},
		}}}}
	service := &object{Code: "t", Versions: map[int]*version{1: {Version: 1, Manifest: &releaseManifest{
		Dependencies: []releaseDependency{{reference: reference{"topics", "t", 1}, ConfigDigest: jsonDigest(topicV1)}},
	}}}}
	tenant := &tenantState{Resources: map[string]map[string]*object{
		"scenes":                 {"unit": unit},
		legacyRuleConfigurations: {"rule_a": ruleA, "rule_old": ruleOld, "rule_gone": ruleGone},
		"topics":                 {"t": topic},
		"conclusion-services":    {"t": service},
	}}

	mapping, err := mergeRuleConfigurationsIntoUnits(tenant)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tenant.Resources[legacyRuleConfigurations]; ok {
		t.Fatal("the legacy resource type must be removed")
	}
	if mapping.unitOf["rule_a"] != "unit" || mapping.versions[legacyRuleKey{"rule_a", 1}] != 2 || mapping.versions[legacyRuleKey{"rule_a", 2}] != 3 ||
		mapping.versions[legacyRuleKey{"rule_old", 1}] != 4 {
		t.Fatalf("unexpected version mapping: %+v", mapping)
	}
	if *unit.CurrentVersion != 3 || unit.Versions[3].RulePackage == nil || unit.Versions[2].RuleReview == nil || !unit.Versions[4].Retired || unit.Versions[3].Retired {
		t.Fatalf("rule releases must become unit releases: current %d, %+v", *unit.CurrentVersion, unit.Versions)
	}
	if jsonDigest(unit.Versions[3].Config) != jsonDigest(resolvedV2) {
		t.Fatalf("a following rule release must keep the configuration it ran with: %s", unit.Versions[3].Config)
	}
	cfg, err := engine.DecodeConfig(unit.Config)
	if err != nil || unit.DraftRevision != 5 || len(cfg.AgentLogicRules) != 1 || cfg.AgentLogicRules[0].Instruction != "草稿规则" || len(cfg.Datasets) != 1 {
		t.Fatalf("the rule draft must join the unit draft: %s (%v)", unit.Config, err)
	}

	draftTopic, _ := configDecode[topicConfig](topic.Config)
	if s := draftTopic.Sections[0]; s.Scene != "unit" || s.Version != 0 || !s.FollowCurrent || strings.Contains(string(topic.Config), "ruleConfiguration") {
		t.Fatalf("draft section must follow the unit: %s", topic.Config)
	}
	released := topic.Versions[1]
	published, _ := configDecode[topicConfig](released.Config)
	if s := published.Sections[0]; s.Scene != "unit" || s.Version != 2 || s.FollowCurrent || strings.Contains(string(released.Config), "boundRule") {
		t.Fatalf("an automatic binding must pin the migrated unit release: %s", released.Config)
	}
	if s := published.Sections[1]; s.Scene != removedRulePrefix+"rule_gone" || s.reference().snapshot(tenant) != nil {
		t.Fatalf("an unmigratable reference must stay unavailable: %+v", s)
	}
	manifest := released.Manifest
	if manifest.Current["scenes/unit"] != 3 || len(manifest.Current) != 1 {
		t.Fatalf("followed rule pins must move to the unit: %+v", manifest.Current)
	}
	dep := manifest.Dependencies[0]
	if dep.reference != (reference{"scenes", "unit", 3}) || dependencyAt(dep.reference, unit.Versions[3]) != dep {
		t.Fatalf("the manifest must still verify against the migrated release: %+v", dep)
	}
	if got := service.Versions[1].Manifest.Dependencies[0].ConfigDigest; got != jsonDigest(released.Config) {
		t.Fatal("service manifests must follow the rewritten topic release")
	}
}
