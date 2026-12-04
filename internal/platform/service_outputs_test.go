package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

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
		Contract: budgetPackageContract,
		Scripts: []publishedRuleScript{
			{packageSource: packageSource{DatasetID: "day"}, Grain: "day", FieldIDs: fields, RuleIDs: []string{"r-two", "r-one"}},
			{packageSource: packageSource{DatasetID: "copy"}, Grain: "day", FieldIDs: fields, RuleIDs: []string{"r-one"}},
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

func TestOutputSkillsUseTopicAndSectionDesign(t *testing.T) {
	design := serviceSkillDesign{TopicDesign: "完整报告请按预算差额排序", Units: []serviceUnitDesign{
		{SectionCode: "east", Version: 7, Design: "本单元以渠道作为首要维度"},
	}}
	pi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Design   serviceSkillDesign `json:"design"`
			Datasets []struct {
				Section string `json:"sectionCode"`
			} `json:"datasets"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil ||
			input.Design.TopicDesign != design.TopicDesign || !slices.Equal(input.Design.Units, design.Units) ||
			len(input.Datasets) != 1 || input.Datasets[0].Section != "east" {
			t.Errorf("Skill inputs lost their design or version context: %+v (%v)", input, err)
			http.Error(w, "unexpected input", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/internal/v1/rules/data-layout":
			_, _ = w.Write([]byte(`{"plans":[{"datasetId":"1","firstLevel":"channel","orderBy":"largestGap","views":["channels"]}]}`))
		case "/internal/v1/rules/conclusions":
			_, _ = w.Write([]byte(`{"evidenceIds":["1-2"]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer pi.Close()
	var s Server
	if err := s.ConfigurePiAgent(pi.URL, "test"); err != nil {
		t.Fatal(err)
	}
	makeDataset := func() body {
		return body{"name": "日报", "grain": "day", "views": []string{"overview"}, "conclusions": []body{},
			"groups": []dbconnection.BudgetAggregate{
				{Rows: 2, Gap: "-105"}, {Period: "2026-11-28", Rows: 2, Gap: "-105"},
				{Period: "2026-11-28", Channel: "甲", Rows: 1, Gap: "-5"},
				{Period: "2026-11-28", Channel: "乙", Rows: 1, Gap: "-100"},
			}}
	}
	sections := func(dataset body) []body { return []body{{"sectionCode": "east", "datasets": []body{dataset}}} }
	data := makeDataset()
	if err := s.applyBudgetDataSkill(context.Background(), design, budgetDataSkillID, sections(data)); err != nil {
		t.Fatal(err)
	}
	records := data["records"].([]body)
	if len(records) != 4 || records[0]["channel"] != "乙" || records[0]["budgetGap"] != "-1.00" ||
		records[1]["channel"] != "甲" || !slices.Equal(data["views"].([]string), []string{"channels"}) {
		t.Fatalf("expected all records in the designed order and with source values, got %+v", data)
	}
	conclusion := makeDataset()
	if err := s.applyBudgetConclusionSkill(context.Background(), design, budgetConclusionSkillID, sections(conclusion)); err != nil {
		t.Fatal(err)
	}
	findings := conclusion["conclusions"].([]body)
	if len(findings) != 2 || findings[1]["kind"] != "largestBudgetGap" || findings[1]["evidence"].(body)["channel"] != "乙" {
		t.Fatalf("expected the chosen evidence derived from verified groups, got %+v", findings)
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
	if err != nil || cfg.ConclusionSkill != budgetConclusionSkillID || cfg.Name != "华东结论" ||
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

func TestConclusionSelectionsRequireVerifiedEvidenceForEveryDataset(t *testing.T) {
	dataset := body{"name": "日报", "groups": []dbconnection.BudgetAggregate{},
		"conclusions": []body{{"kind": "budgetStatus", "evidence": dbconnection.BudgetAggregate{Rows: 3, Actual: "20613084", Gap: "-1798116"}}}}
	inputs := buildConclusionInputs([]body{{"datasets": []body{dataset}}}, serviceSkillDesign{})
	if selectPackageConclusions(inputs, []string{"1-2"}) ||
		selectPackageConclusions(inputs, []string{"1-1", "1-1"}) {
		t.Fatal("accepted invented or duplicate evidence")
	}
	if !selectPackageConclusions(inputs, []string{}) {
		t.Fatal("expected the verified total even without supplementary selections")
	}
	summary := dataset["conclusions"].([]body)[0]["summary"]
	if summary != "净收入为 206130.84，预算差额为 -17981.16，预算为零，达成率不适用。" || dataset["groups"] != nil {
		t.Fatalf("wrong conclusion values or leaked full dataset: %v", summary)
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
