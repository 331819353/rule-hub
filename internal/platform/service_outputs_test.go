package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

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

// TestRetiredServiceRoutes 确认旧的按服务编码的数据、规则接口仍为 404；主题下的数据与图表接口存在，缺少有效票据时返回 401。
func TestRetiredServiceRoutes(t *testing.T) {
	for _, path := range []string{
		"/api/v1/data-services/stock/topics/stock/data",
		"/api/v1/rule-services/stock/scenes",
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
	for _, path := range []string{"/api/v1/topics/stock/data", "/api/v1/topics/stock/charts"} {
		w := httptest.NewRecorder()
		new(Server).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "http://localhost"+path, nil))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s: expected 401, got %d", path, w.Code)
		}
	}
}
