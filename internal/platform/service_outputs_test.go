package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

func TestTopicOutputsPublishConclusionsOnlyWithoutRulePackage(t *testing.T) {
	table := engine.Table{ID: "sales", SourceID: "src", Fields: []engine.Field{
		{ID: "period", Alias: "date", ColumnName: "STAT_DATE", Type: "date"},
		{ID: "channel", Alias: "channel", ColumnName: "CHANNEL_NAME", Type: "string"},
		{ID: "actual", Alias: "actual", ColumnName: "NET_REVENUE", Type: "decimal"},
		{ID: "budget", Alias: "budget", ColumnName: "BUDGET_REVENUE", Type: "decimal"},
	}}
	unit := &version{Version: 1, Config: json.RawMessage(`{
		"name":"Sales","datasets":[{"datasetId":"day","sourceId":"src","tableId":"sales"},
			{"datasetId":"copy","sourceId":"src","tableId":"sales"}],
		"agentLogicRules":[{"ruleId":"r-one","enabled":true,"instruction":"按渠道汇总收入"}]
	}`)}
	tenant := &tenantState{
		Status: "formal", Members: map[string]string{"admin": "tenant_admin"},
		Resources:           map[string]map[string]*object{"scenes": {"sales": {Code: "sales", Versions: map[int]*version{1: unit}}}},
		Sources:             map[string]sourceRegistration{"src": {Connection: &dbconnection.Config{ConnectorType: "oracle"}}},
		ResultRegistrations: map[string]resultRegistration{"sales": {Table: table}},
	}
	rq := &request{tenant: tenant, account: session{user: "admin"}}
	var server Server
	raw, err := json.Marshal(topicConfig{
		Name:     "Summary",
		Outputs:  &topicOutputs{Rules: true, Conclusions: true, Data: true},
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
	if len(outputs) != 1 || outputs["conclusion-services"] == nil || outputs["rule-services"] != nil || outputs["data-services"] != nil {
		t.Fatalf("expected only conclusion-services output, got %v", outputs)
	}
	conclusions, err := configDecode[serviceConfig](outputs["conclusion-services"])
	if err != nil || len(conclusions.Sections) != 1 || len(conclusions.Sections[0].Datasets) != 2 {
		t.Fatalf("expected both datasets for the conclusion service, got %+v (%v)", conclusions, err)
	}
	topic := &object{Code: "summary", CurrentVersion: &release.Version, Config: json.RawMessage(`{"name":"Unpublished"}`),
		Versions: map[int]*version{release.Version: release}}
	tenant.Resources["topics"] = map[string]*object{topic.Code: topic}
	// 同一份主题只允许所有者预检。预演不得改变正式版本或借请求者身份授权。
	t.Run("owner preflight", func(t *testing.T) {
		member := &request{tenant: tenant, ownerMode: true, account: session{user: "author"}}
		topic.OwnerID = member.account.user
		tenant.Resources["scenes"]["sales"].OwnerID = member.account.user
		candidate := &version{Version: 2, Config: raw}
		if result, err := server.prepareTopicOutputs(member, topic.Code, candidate); err != nil || result["conclusion-services"] == nil {
			t.Fatalf("owner could not validate the next release: %v", err)
		}
		member.account.user = "other"
		if _, err := server.prepareTopicOutputs(member, topic.Code, &version{Version: 2, Config: raw}); err == nil {
			t.Fatal("unrelated member could validate the release")
		}
		if *topic.CurrentVersion != 1 || topic.Versions[2] != nil || topic.OwnerID != "author" {
			t.Fatal("preflight changed the original topic")
		}
	})
	previous := &version{Version: 1}
	retiredData := &object{Code: topic.Code, ManagedTopic: topic.Code, CurrentVersion: &previous.Version, Versions: map[int]*version{1: previous}}
	retiredRules := &object{Code: topic.Code, ManagedTopic: topic.Code, CurrentVersion: &previous.Version, Versions: map[int]*version{1: previous}}
	tenant.Resources["data-services"] = map[string]*object{topic.Code: retiredData}
	tenant.Resources["rule-services"] = map[string]*object{topic.Code: retiredRules}
	applyTopicOutputs(tenant, topic.Code, release, outputs)
	if retiredData.CurrentVersion != nil || retiredRules.CurrentVersion != nil {
		t.Fatal("legacy managed data/rule outputs remained active")
	}
	doc, err := server.buildTopicAPIDocument(tenant, topic)
	if err != nil || doc.Name != "Summary" || len(doc.Operations) != 1 ||
		doc.Operations[0].Path != "/api/v1/topics/summary/conclusions" ||
		len(doc.Operations[0].Sections) != 1 || len(doc.Operations[0].Sections[0].Datasets) != 2 {
		t.Fatalf("document must describe conclusion-only contract: %+v (%v)", doc, err)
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
	if err != nil || cfg.Name != "华东结论" || nameOf(data.Config) != "华东数据" || string(data.Versions[1].Config) != string(raw) {
		t.Fatalf("service split produced an invalid draft or version: %+v (%v)", cfg, err)
	}
	if !slices.Equal(legacy.Services["conclusionService/sample"], []int{1}) {
		t.Fatal("combined subscriber's existing scope was lost")
	}
	if _, granted := dataOnly.Services["conclusionService/sample"]; granted {
		t.Fatal("data-only grant leaked into conclusions")
	}
	if requireResultOutput(tenant, legacy, "sample", 1, outputConclusions) != nil {
		t.Fatal("conclusion grant was rejected")
	}
	if requireResultOutput(tenant, legacy, "sample", 1, outputData) == nil {
		t.Fatal("non-conclusion output should be rejected")
	}
}

// Retired data and rule external routes return 404 before querying sources.
func TestRetiredDataAndRuleOutputRoutesAreUnavailable(t *testing.T) {
	for _, path := range []string{
		"/api/v1/data-services/stock/topics/stock/data",
		"/api/v1/rule-services/stock/scenes",
		"/api/v1/topics/stock/data",
		"/api/v1/topics/stock/data/parameters",
		"/api/v1/topics/stock/rules",
		"/api/v1/topics/stock/rules/main",
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "http://localhost"+path, nil)
		r.Header.Set("X-API-Key", "rh_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
		new(Server).ServeHTTP(w, r)
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s: expected 404, got %d", path, w.Code)
		}
	}
}
