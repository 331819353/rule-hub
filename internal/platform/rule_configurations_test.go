package platform

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"testing"

	"rulehub/internal/engine"
)

// A rule can be drafted before the unit publishes its new scope. Exercise the
// initial form, reload of an older unbound draft, save, and explicit version switch.
func TestRuleDraftUsesUnitDatasetInstances(t *testing.T) {
	released := json.RawMessage(`{"name":"收入","datasets":[{"datasetId":"total","name":"全球收入","sourceId":"src","tableId":"revenue"}]}`)
	draft := json.RawMessage(`{"name":"收入","datasets":[
		{"datasetId":"total","name":"整體","sourceId":"src","tableId":"revenue"},
		{"datasetId":"domestic","name":"國內","sourceId":"src","tableId":"revenue","filter":{"fieldId":"area","operator":"eq","value":"local"}},
		{"datasetId":"overseas","name":"海外","sourceId":"src","tableId":"revenue","filter":{"fieldId":"area","operator":"eq","value":"abroad"}}]}`)
	number := 1
	unit := &object{Code: "income", Config: draft, DraftRevision: 2, CurrentVersion: &number, Versions: map[int]*version{1: {Version: 1, Config: released, SourceDraftRevision: 1}}}
	rq := &request{r: httptest.NewRequest("GET", "/rule-configurations/income", nil), account: session{user: "admin"},
		tenant: &tenantState{Members: map[string]string{"admin": "tenant_admin"}, MemberGrants: map[string]map[string]grant{
			"admin": {"revenue": {Usable: []string{"area"}}}}, Resources: map[string]map[string]*object{"scenes": {unit.Code: unit}}}}
	s := &Server{tables: map[string]engine.Table{"revenue": {ID: "revenue", SourceID: "src", Fields: []engine.Field{{ID: "area"}}}}}
	// Compare the actual instance lists independently of how a release is selected.
	datasets := func(raw json.RawMessage) []engine.Dataset {
		t.Helper()
		cfg, err := engine.DecodeConfig(raw)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Datasets
	}
	form, err := s.ruleConfigurationResource(rq, unit.Code, []string{ruleConfigurations, unit.Code})
	if err != nil || !ruleUnitBinding(form.Config).UseDraft || !reflect.DeepEqual(datasets(form.Config), datasets(draft)) {
		t.Fatalf("new rule should use the three saved unit datasets: %+v, %v", form, err)
	}

	// Pre-existing zero-version drafts only stored a copy of the old unit scope.
	legacy := json.RawMessage(`{"analysisUnitCode":"income","analysisUnitVersion":0,"name":"收入",
		"datasets":[{"datasetId":"total","name":"全球收入","sourceId":"src","tableId":"revenue"}],
		"agentLogicRules":[{"ruleId":"local","datasetIds":["domestic"],"excludedDatasetIds":["overseas"]}]}`)
	current, err := effectiveRuleConfig(rq.tenant, legacy)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := s.prepareRuleConfiguration(rq, unit.Code, current)
	if err != nil {
		t.Fatal(err)
	}
	got, err := engine.DecodeConfig(saved)
	want, _ := engine.DecodeConfig(draft)
	if err != nil || !reflect.DeepEqual(got.Datasets, want.Datasets) || len(got.AgentLogicRules) != 1 ||
		!got.AgentLogicRules[0].AppliesToDataset("domestic") || got.AgentLogicRules[0].AppliesToDataset("overseas") {
		t.Fatalf("draft lost aliases, filters, or rule scope: %s, %v", saved, err)
	}
	if err := s.validate(rq, ruleConfigurations, saved); err == nil || asProblem(err).Field != "/config/analysisUnitVersion" {
		t.Fatalf("publishing should require a released unit: %v", err)
	}

	for _, binding := range []string{`{}`, `{"analysisUnitVersion":1}`, `{"analysisUnitFollowCurrent":true}`,
		`{"analysisUnitVersion":1,"analysisUnitUseDraft":true}`, `{"analysisUnitFollowCurrent":true,"analysisUnitUseDraft":true}`} {
		cfg, err := s.prepareRuleConfiguration(rq, unit.Code, json.RawMessage(binding))
		if err != nil || !reflect.DeepEqual(datasets(cfg), datasets(released)) || ruleUnitBinding(cfg).UseDraft || ruleUnitBinding(cfg).Version != 1 {
			t.Fatalf("release binding %s must use the published scope: %s, %v", binding, cfg, err)
		}
	}
	unit.Versions[2] = &version{Version: 2, Config: draft, SourceDraftRevision: 2}
	number = 2
	form, err = s.ruleConfigurationResource(rq, unit.Code, []string{ruleConfigurations, unit.Code})
	if err != nil || ruleUnitBinding(form.Config).Version != 2 || !reflect.DeepEqual(datasets(form.Config), datasets(draft)) {
		t.Fatalf("matching current release should be usable immediately: %+v, %v", form, err)
	}
}

// Legacy receipts prove which revision was published even when a version switch
// made its predecessor nonconsecutive. A matching dataset list alone proves nothing.
func TestPublishedUnitDraftRequiresRevisionEvidence(t *testing.T) {
	release := &version{Version: 4, ChangeNote: "issued after switching to v1"}
	first := 1
	unit := &object{DraftRevision: 6, Versions: map[int]*version{1: {Version: 1}, 4: release}}
	if publishedUnitDraft(unit, release) {
		t.Fatal("a legacy release without a receipt cannot certify the current draft")
	}
	// Use the original request shape to catch changes to stored fingerprint compatibility.
	hash := fingerprint(struct {
		Revision int
		Version  *int
		Note     string
	}{6, &first, release.ChangeNote})
	unit.Publications = map[string]publication{"actor:key": {Version: 4, Fingerprint: hash}}
	if !publishedUnitDraft(unit, release) {
		t.Fatal("expected the historical receipt to identify the released revision")
	}
	unit.DraftRevision++
	if publishedUnitDraft(unit, release) {
		t.Fatal("a subsequent save cannot reuse an earlier revision's receipt")
	}
	release.SourceDraftRevision = unit.DraftRevision
	if !publishedUnitDraft(unit, release) {
		t.Fatal("expected the release to certify its recorded source revision")
	}
	release.Retired = true
	if publishedUnitDraft(unit, release) {
		t.Fatal("a retired unit release cannot be bound")
	}
}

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
	if before.AnalysisMarkdown != after.AnalysisMarkdown || len(before.Datasets) != len(after.Datasets) {
		t.Fatal("the split rule release must retain the unit design and datasets")
	}

	unit.CurrentVersion = &first
	if err := splitRuleConfigurations(tenant); err != nil {
		t.Fatal(err)
	}
	if *tenant.Resources[ruleConfigurations][unit.Code].CurrentVersion != 2 {
		t.Fatal("rerunning the migration must preserve the independent rule pointer")
	}
}

// A preview always runs on the analysis unit's latest saved draft, even when
// the rules are bound to an older release, while a release keeps the bound
// unit version. A topic preview with useDrafts follows the same drafts.
func TestPreviewsFollowTheLatestUnitDraft(t *testing.T) {
	released := json.RawMessage(`{"name":"收入","analysisMarkdown":"","datasets":[{"datasetId":"total","name":"全球收入","sourceId":"src","tableId":"revenue"}]}`)
	draft := json.RawMessage(`{"name":"收入","analysisMarkdown":"先比较各区域收入，再找出最低的区域","datasets":[
		{"datasetId":"total","name":"全球收入","sourceId":"src","tableId":"revenue"},
		{"datasetId":"domestic","name":"國內","sourceId":"src","tableId":"revenue"}]}`)
	number := 1
	unit := &object{Code: "income", Config: draft, DraftRevision: 3, CurrentVersion: &number, Versions: map[int]*version{1: {Version: 1, Config: released, SourceDraftRevision: 1}}}
	rules := json.RawMessage(`{"analysisUnitCode":"income","analysisUnitVersion":1,"name":"收入","analysisMarkdown":"",
		"datasets":[{"datasetId":"total","name":"全球收入","sourceId":"src","tableId":"revenue"}],
		"agentLogicRules":[{"ruleId":"r1","name":"分组","instruction":"按区域分组统计收入","enabled":true}]}`)
	ruleNumber := 1
	ruleObj := &object{Code: "income", Config: rules, DraftRevision: 2, CurrentVersion: &ruleNumber,
		Versions: map[int]*version{1: {Version: 1, Config: rules}}}
	tenant := &tenantState{Members: map[string]string{"admin": "tenant_admin"}, MemberGrants: map[string]map[string]grant{
		"admin": {"revenue": {Usable: []string{"area"}}}},
		Resources: map[string]map[string]*object{"scenes": {unit.Code: unit}, ruleConfigurations: {ruleObj.Code: ruleObj}}}
	rq := &request{r: httptest.NewRequest("POST", "/rule-configurations/income/rule-conclusion-preview", nil), account: session{user: "admin"}, tenant: tenant}
	s := &Server{tables: map[string]engine.Table{"revenue": {ID: "revenue", SourceID: "src", Fields: []engine.Field{{ID: "area"}}}}}

	preview, err := s.previewAgentScene(rq, ruleConfigurations, ruleObj.Code, 2)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := engine.DecodeConfig(preview.Config)
	if err != nil || rulePreviewAnalysis(cfg, preview.Config) != "先比较各区域收入，再找出最低的区域" || len(cfg.Datasets) != 2 ||
		len(cfg.AgentLogicRules) != 1 || cfg.AgentLogicRules[0].Instruction != "按区域分组统计收入" {
		t.Fatalf("a preview must use the unit draft's design and datasets with the rule draft: %s, %v", preview.Config, err)
	}
	release, err := s.agentScene(rq, ruleConfigurations, ruleObj.Code, 2)
	if err != nil {
		t.Fatal(err)
	}
	if pinned, _ := engine.DecodeConfig(release.Config); len(pinned.Datasets) != 1 || ruleUnitBinding(release.Config).Version != 1 {
		t.Fatalf("a release must keep the bound unit version: %s", release.Config)
	}

	unitSection := section{Code: "s1", Title: "收入", Scene: "income", Version: 1, RuleConfiguration: true}
	v, topicCfg, err := s.topicEffectUnit(rq, unitSection, true)
	if err != nil || v.RulePackage != nil || len(topicCfg.Datasets) != 2 || rulePreviewAnalysis(topicCfg, v.Config) == "" {
		t.Fatalf("a draft topic preview must use the latest drafts: %+v, %v", v, err)
	}
	if v, topicCfg, err = s.topicEffectUnit(rq, unitSection, false); err != nil || len(topicCfg.Datasets) != 1 || v.Version != 1 {
		t.Fatalf("the default topic preview keeps the bound release: %+v, %v", v, err)
	}
}

func TestIndependentRuleConfigurationWithCustomMetaDecodesAndValidates(t *testing.T) {
	unitCfg := json.RawMessage(`{"name":"工单分析单元","description":"单元说明","datasets":[{"datasetId":"ds1","name":"工单明细","sourceId":"src","tableId":"tickets"}]}`)
	number := 1
	unit := &object{Code: "e2e_ticket_ops_unit", Config: unitCfg, DraftRevision: 1, CurrentVersion: &number,
		Versions: map[int]*version{1: {Version: 1, Config: unitCfg, SourceDraftRevision: 1}}}
	tenant := &tenantState{
		Members:      map[string]string{"admin": "tenant_admin"},
		MemberGrants: map[string]map[string]grant{"admin": {"tickets": {Usable: []string{"status"}, Readable: []string{"status"}}}},
		Resources:    map[string]map[string]*object{"scenes": {unit.Code: unit}, ruleConfigurations: {}},
	}
	rq := &request{r: httptest.NewRequest("POST", "/rule-configurations", nil), account: session{user: "admin"}, tenant: tenant}
	s := &Server{tables: map[string]engine.Table{"tickets": {ID: "tickets", SourceID: "src", Fields: []engine.Field{{ID: "status", ColumnName: "status", Type: "string"}}}}}

	input := json.RawMessage(`{"analysisUnitCode":"e2e_ticket_ops_unit","name":"工单运营统计方案","ruleName":"工单运营统计方案","description":"验证说明","ruleDescription":"验证说明","agentLogicRules":[{"ruleId":"r1","name":"统计","type":"aggregation","enabled":true,"instruction":"按 status 分组统计行数"}],"agentStyleRules":[]}`)
	prepared, err := s.prepareRuleConfiguration(rq, "e2e_ticket_ops_rules", input)
	if err != nil {
		t.Fatalf("prepareRuleConfiguration failed: %v", err)
	}
	if err := s.configShape(ruleConfigurations, prepared); err != nil {
		t.Fatalf("configShape rejected ruleName/ruleDescription: %v", err)
	}
	decoded, err := engine.DecodeConfig(prepared)
	if err != nil {
		t.Fatalf("DecodeConfig failed: %v", err)
	}
	if decoded.Name != "工单运营统计方案" || decoded.RuleName != "工单运营统计方案" || decoded.RuleDescription != "验证说明" || decoded.AnalysisUnitCode != "e2e_ticket_ops_unit" {
		t.Fatalf("unexpected decoded rule config metadata: %+v", decoded)
	}
	if err := s.validate(rq, ruleConfigurations, prepared); err != nil {
		t.Fatalf("validate failed on valid 1:N rule configuration: %v", err)
	}
}
