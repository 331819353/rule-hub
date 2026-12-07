package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

// authoredScript builds a published Pi dataset script over the sales fixture fields.
func authoredScript(dataset string, fields, rules []string) publishedRuleScript {
	aliases := map[string]planField{"actual": {"actual", "actual", "decimal"}, "budget": {"budget", "budget", "decimal"},
		"channel": {"channel", "channel", "string"}, "period": {"period", "date", "date"}}
	plan := &datasetExecutionPlan{DatasetID: dataset, Contract: analysisContract}
	for _, id := range fields {
		plan.Fields = append(plan.Fields, aliases[id])
	}
	return publishedRuleScript{packageSource: packageSource{DatasetID: dataset, Source: "({rows}) => ({records: rows})"},
		SHA256: scriptDigest("({rows}) => ({records: rows})"), Grain: "dataset", FieldIDs: fields, RuleIDs: rules,
		Plan: plan, PlanSHA256: jsonFingerprint(plan)}
}

func TestTopicOutputsDeriveServiceScopeFromPackages(t *testing.T) {
	table := engine.Table{ID: "sales", SourceID: "src", Fields: []engine.Field{
		{ID: "period", Alias: "date", ColumnName: "STAT_DATE", Type: "date"},
		{ID: "channel", Alias: "channel", ColumnName: "CHANNEL_NAME", Type: "string"},
		{ID: "actual", Alias: "actual", ColumnName: "NET_REVENUE", Type: "decimal"},
		{ID: "budget", Alias: "budget", ColumnName: "BUDGET_REVENUE", Type: "decimal"},
	}}
	fields := []string{"actual", "budget", "channel", "period"}
	unit := &version{Version: 1, Config: json.RawMessage(`{
		"name":"Sales","datasets":[{"datasetId":"day","sourceId":"src","tableId":"sales"},
			{"datasetId":"copy","sourceId":"src","tableId":"sales"}],
		"agentLogicRules":[{"ruleId":"r-one"},{"ruleId":"r-two"},{"ruleId":"r-explicit"}]
	}`), RulePackage: &publishedRulePackage{
		Contract: plannedPackageContract,
		Scripts: []publishedRuleScript{
			authoredScript("day", fields, []string{"r-two", "r-one"}),
			authoredScript("copy", fields, []string{"r-one"}),
		},
	}}
	tenant := &tenantState{
		Status: "formal", Members: map[string]string{"admin": "tenant_admin"},
		Resources:           map[string]map[string]*object{"scenes": {"sales": {Code: "sales", Versions: map[int]*version{1: unit}}}},
		Sources:             map[string]sourceRegistration{"src": {Connection: &dbconnection.Config{ConnectorType: "oracle"}}},
		ResultRegistrations: map[string]resultRegistration{"sales": {Table: table}},
	}
	rq := &request{tenant: tenant, account: session{user: "admin"}}
	var server Server
	prepare := func(settings topicOutputs) (*version, map[string]json.RawMessage) {
		t.Helper()
		raw, err := json.Marshal(topicConfig{Name: "Summary", Outputs: &settings,
			Sections: []section{{Code: "one", Title: "Sales", Scene: "sales", Version: 1}},
		})
		if err != nil {
			t.Fatal(err)
		}
		release := &version{Version: 1, Config: raw}
		outputs, err := server.prepareTopicOutputs(rq, "summary", release)
		if err != nil {
			t.Fatal(err)
		}
		return release, outputs
	}
	release, outputs := prepare(topicOutputs{Rules: true, Conclusions: true, Data: true})
	if len(outputs) != 2 || outputs["data-services"] != nil {
		t.Fatalf("expected only rule and conclusion services, got %v", outputs)
	}
	rules, err := configDecode[serviceConfig](outputs["rule-services"])
	if err != nil || len(rules.Scenes) != 1 || !slices.Equal(rules.Scenes[0].Public, []string{"r-one", "r-two"}) {
		t.Fatalf("expected only unique package dependencies, got %+v (%v)", rules, err)
	}
	conclusions, err := configDecode[serviceConfig](outputs["conclusion-services"])
	if err != nil || len(conclusions.Sections) != 1 || len(conclusions.Sections[0].Datasets) != 2 {
		t.Fatalf("expected both package datasets for the conclusion, got %+v (%v)", conclusions, err)
	}
	for _, dataset := range conclusions.Sections[0].Datasets {
		if !slices.Equal(dataset.Fields, fields) {
			t.Fatalf("expected package fields for the conclusion, got %+v", dataset)
		}
	}
	topic := &object{Code: "summary", CurrentVersion: &release.Version, Config: json.RawMessage(`{"name":"Unpublished"}`),
		Versions: map[int]*version{release.Version: release}}
	tenant.Resources["topics"] = map[string]*object{topic.Code: topic}
	previous := &version{Version: 1}
	retired := &object{Code: topic.Code, ManagedTopic: topic.Code, CurrentVersion: &previous.Version, Versions: map[int]*version{1: previous}}
	tenant.Resources["data-services"] = map[string]*object{topic.Code: retired}
	applyTopicOutputs(tenant, topic.Code, release, outputs)
	if retired.CurrentVersion != nil || retired.Versions[1] != previous {
		t.Fatal("managed data output remained active or lost history")
	}
	doc, err := server.buildTopicAPIDocument(tenant, topic)
	if err != nil || doc.Name != "Summary" || len(doc.Operations) != 3 || doc.Operations[1].Sections[0].Code != "one" ||
		doc.Operations[2].Path != "/api/v1/topics/summary/conclusions" ||
		len(doc.Operations[2].Sections[0].Datasets) != 2 {
		t.Fatalf("document must describe the published output contracts: %+v (%v)", doc, err)
	}
	explicit := []string{"r-one", "r-two", "r-explicit"}
	_, outputs = prepare(topicOutputs{Rules: true, RuleSections: []topicRuleOutput{{SectionCode: "one", RuleIDs: explicit}}})
	rules, err = configDecode[serviceConfig](outputs["rule-services"])
	if len(outputs) != 1 || err != nil || len(rules.Scenes) != 1 || !slices.Equal(rules.Scenes[0].Public, explicit) {
		t.Fatalf("expected the explicit rule scope, got %+v (%v)", rules, err)
	}
}

func TestSplitOutputServicesKeepsSubscriptionsIndependent(t *testing.T) {
	raw := json.RawMessage(`{"name":"华东数据与结论","topicCode":"budget","topicVersion":1,"sections":[{"sectionCode":"east","datasets":[{"datasetId":"day","publicFieldIds":["amount"]}]}]}`)
	n := 1
	data := &object{Code: "sample", Config: raw, CurrentVersion: &n, Versions: map[int]*version{1: {Version: 1, Config: raw}}}
	legacy := &caller{Services: map[string][]int{"dataService/sample": {1}}}
	dataOnly := &caller{Services: map[string][]int{"dataService/sample": nil}, Outputs: map[string][]serviceOutput{"dataService/sample": {outputData}}}
	tenant := &tenantState{Resources: map[string]map[string]*object{"data-services": {"sample": data}}, Callers: map[string]*caller{"legacy": legacy, "data": dataOnly}}
	if err := splitOutputServices(tenant); err != nil {
		t.Fatal(err)
	}
	conclusion := tenant.Resources["conclusion-services"]["sample"]
	cfg, err := configDecode[serviceConfig](conclusion.Config)
	if err != nil || cfg.ConclusionSkill != processedConclusionsSkillID || cfg.Name != "华东结论" ||
		nameOf(data.Config) != "华东数据" || string(data.Versions[1].Config) != string(raw) {
		t.Fatalf("service split produced an invalid draft, version or Skill binding: %v", err)
	}
	if !slices.Equal(legacy.Services["conclusionService/sample"], []int{1}) {
		t.Fatal("combined subscriber's existing scope was lost")
	}
	if _, granted := dataOnly.Services["conclusionService/sample"]; granted {
		t.Fatal("data-only grant leaked into conclusions")
	}
	if requireResultOutput(tenant, legacy, "sample", 1, "") != nil {
		t.Fatal("existing combined grant was rejected")
	}
	delete(legacy.Services, "conclusionService/sample")
	if requireResultOutput(tenant, legacy, "sample", 1, "") == nil {
		t.Fatal("combined route allowed reading conclusions after revocation")
	}
	if err := splitOutputServices(tenant); err != nil || legacy.Services["conclusionService/sample"] != nil {
		t.Fatal("repeated migration recreated a revoked subscription")
	}
}

// Retired data routes reject both legacy and topic-based callers before querying sources.
func TestDataOutputRoutesAreUnavailable(t *testing.T) {
	for _, path := range []string{"/api/v1/data-services/stock/topics/stock/data", "/api/v1/topics/stock/data", "/api/v1/topics/stock/data/parameters"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "http://localhost"+path, nil)
		r.Header.Set("X-API-Key", "rh_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
		new(Server).ServeHTTP(w, r)
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s: expected 404, got %d", path, w.Code)
		}
	}
}

// A rule configuration that follows its analysis unit keeps the package it
// published when the unit later drops or retypes a field. Publishing a topic
// with conclusion outputs must then name the unit, dataset and fields and ask
// for a new rule release, instead of the generic public-column error.
func TestTopicConclusionOutputsNameStaleRulePackageFields(t *testing.T) {
	table := engine.Table{ID: "sales", SourceID: "src", Fields: []engine.Field{
		{ID: "period", Alias: "date", ColumnName: "STAT_DATE", Type: "date"},
		{ID: "channel", Alias: "channel", ColumnName: "CHANNEL_NAME", Type: "integer"},
		{ID: "actual", Alias: "actual", ColumnName: "NET_REVENUE", Type: "decimal"},
	}}
	unit := &version{Version: 1, Config: json.RawMessage(`{
		"name":"Sales","datasets":[{"datasetId":"day","name":"日销售","sourceId":"src","tableId":"sales"}],
		"agentLogicRules":[{"ruleId":"r-one"}]
	}`), RulePackage: &publishedRulePackage{Contract: plannedPackageContract, Scripts: []publishedRuleScript{
		authoredScript("day", []string{"actual", "budget", "channel", "period"}, []string{"r-one"}),
	}}}
	tenant := &tenantState{
		Status: "formal", Members: map[string]string{"admin": "tenant_admin"},
		Resources:           map[string]map[string]*object{"scenes": {"sales": {Code: "sales", Versions: map[int]*version{1: unit}}}},
		Sources:             map[string]sourceRegistration{"src": {Connection: &dbconnection.Config{ConnectorType: "oracle"}}},
		ResultRegistrations: map[string]resultRegistration{"sales": {Table: table}},
	}
	raw, err := json.Marshal(topicConfig{Name: "Summary", Outputs: &topicOutputs{Conclusions: true},
		Sections: []section{{Code: "one", Title: "销售单元", Scene: "sales", Version: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	var server Server
	_, err = server.prepareTopicOutputs(&request{tenant: tenant, account: session{user: "admin"}}, "summary", &version{Version: 1, Config: raw})
	p := asProblem(err)
	if err == nil || p.Code != "RULE_PACKAGE_SCHEMA_CHANGED" || p.Details["sectionCode"] != "one" {
		t.Fatalf("a stale package must be reported against its unit: %+v", p)
	}
	for _, want := range []string{"销售单元", "日销售", "budget", "channel（文本→整数）", "重新发布"} {
		if !strings.Contains(p.Message, want) {
			t.Fatalf("message must mention %q: %s", want, p.Message)
		}
	}
}
