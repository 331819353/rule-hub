package platform

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"rulehub/internal/apiconnection"
	"rulehub/internal/engine"
)

func TestUnifiedAPIInputsAreScopedToDatasetAndKeepFieldFilters(t *testing.T) {
	topic := topicConfig{SearchParameters: []topicSearchParameter{
		{ParameterID: "amount", Name: "amount", Type: "decimal", Shape: "range", Bindings: []topicSearchBinding{
			{SectionCode: "main", DatasetID: "api", APIInput: "/paramCollection/range"},
		}},
		{ParameterID: "region", Name: "region", Type: "string", Bindings: []topicSearchBinding{
			{SectionCode: "main", DatasetID: "api", APIInput: "/region"},
			{SectionCode: "main", DatasetID: "api", FieldID: "region_id", Operator: "eq", Transform: "identity"},
		}},
	}}
	params, err := topic.normalizeSearch(nil, nil, map[string]any{"amount": map[string]any{"min": "0.000000000000000001"}, "region": "East"})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := topic.datasetSearch(engine.Config{}, "main", "api", params, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(cfg.APIInputValues["/paramCollection/range"])
	if err != nil || string(raw) != `{"min":0.000000000000000001}` || cfg.APIInputValues["/region"] != "East" ||
		len(cfg.SearchConditions) != 1 || cfg.SearchConditions[0].FieldID != "region_id" {
		t.Fatalf("resolved inputs %v and conditions %+v: %v", cfg.APIInputValues, cfg.SearchConditions, err)
	}
	for _, target := range [][2]string{{"main", "other"}, {"other", "api"}} {
		other, _, err := topic.datasetSearch(engine.Config{}, target[0], target[1], params, nil, nil)
		if err != nil || len(other.APIInputValues) != 0 || len(other.SearchConditions) != 0 {
			t.Fatalf("unbound dataset %v received inputs or filters", target)
		}
	}
}

func TestFetchAPIResultNamesDuplicateSortKeyAndUpstreamError(t *testing.T) {
	duplicated := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"rows":[{"id":1},{"id":1}]}`)
	}))
	defer duplicated.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"error":"行维度为空，请重新打开表单查询!"}`)
	}))
	defer upstream.Close()
	s := &Server{apiTester: apiconnection.NewTester(true)}
	table := engine.Table{SortKeyFieldIDs: []string{"id"}, Fields: []engine.Field{{ID: "id", ColumnName: "id", Type: "integer"}}}
	endpoint := apiconnection.ResultEndpoint{RecordsPath: "rows"}

	_, err := s.fetchAPIResult(context.Background(), table, nil, apiconnection.Config{BaseURL: duplicated.URL}, apiconnection.Credentials{}, endpoint)
	if p := asProblem(err); p.Status != 409 || !strings.Contains(p.Message, "第 2 条授权记录的排序键") {
		t.Fatalf("duplicate sort key diagnostic: %+v", p)
	}

	_, err = s.fetchAPIResult(context.Background(), table, nil, apiconnection.Config{BaseURL: upstream.URL}, apiconnection.Credentials{}, endpoint)
	if p := asProblem(err); p.Status != 409 || !strings.Contains(p.Message, "行维度为空") {
		t.Fatalf("upstream error diagnostic: %+v", p)
	}
}

func TestFetchAPIResultUsesDeclaredTypesAndOrganizationGrant(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `[
			{"id":1,"org":"allowed","amount":1.234125e3,"event":"2026-11-29T08:00:00+08:00"},
			{"id":2,"org":"allowed","amount":null,"event":"2026-11-30T00:00:00Z"},
			{"id":3,"org":"hidden","amount":{"ignored":true},"event":"unreadable"}
		]`)
	}))
	defer server.Close()
	tester := apiconnection.NewTester(true)
	s := &Server{apiTester: tester}
	table := engine.Table{OrganizationFieldID: "org", SortKeyFieldIDs: []string{"id"}, Fields: []engine.Field{
		{ID: "org", ColumnName: "org", Type: "string"},
		{ID: "id", ColumnName: "id", Type: "integer"},
		{ID: "amount", ColumnName: "amount", Type: "decimal", Nullable: true},
		{ID: "event", ColumnName: "event", Type: "timestamp"},
	}}
	settings := apiconnection.Config{BaseURL: server.URL}
	rows, err := s.fetchAPIResult(context.Background(), table, []string{"allowed"}, settings, apiconnection.Credentials{}, apiconnection.ResultEndpoint{})
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows %v, error %v", rows, err)
	}
	if rows[0]["amount"] != "1234.125" || rows[0]["event"] != "2026-11-29T00:00:00Z" || rows[1]["amount"] != nil {
		t.Fatalf("incorrect field normalization: %v", rows)
	}
}
