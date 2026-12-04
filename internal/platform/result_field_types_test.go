package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"rulehub/internal/apiconnection"
	"rulehub/internal/engine"
)

// fieldTypeRequest builds a PATCH request carrying body for the handler.
func fieldTypeRequest(t *testing.T, tenant *tenantState, payload string) *request {
	t.Helper()
	r := httptest.NewRequest(http.MethodPatch, "/", strings.NewReader(payload))
	r.Header.Set("Content-Type", "application/json")
	return &request{r: r, w: httptest.NewRecorder(), tenant: tenant}
}

// Requests are checked before the interface is read: database tables, stale
// revisions, unknown or repeated fields, unsupported types and a non-text
// organization field are all refused without touching the registration.
func TestFieldTypeUpdateRejectsInvalidRequests(t *testing.T) {
	table := engine.Table{ID: "tbl_orders", SourceID: "src_api", MetadataRevision: 2, OrganizationFieldID: "org", Fields: []engine.Field{
		{ID: "amount", ColumnName: "amount", Type: "string"}, {ID: "org", ColumnName: "org", Type: "string"}}}
	api := resultRegistration{Table: table, API: &apiconnection.ResultEndpoint{}}
	tenant := &tenantState{ResultRegistrations: map[string]resultRegistration{table.ID: api}}
	for _, tc := range []struct {
		name, payload string
		entry         resultRegistration
		code          string
	}{
		{"database table", `{"metadataRevision":2,"fields":[{"fieldId":"amount","type":"decimal"}]}`, resultRegistration{Table: table}, "INVALID_CONFIGURATION"},
		{"stale revision", `{"metadataRevision":1,"fields":[{"fieldId":"amount","type":"decimal"}]}`, api, "VERSION_CONFLICT"},
		{"no change", `{"metadataRevision":2,"fields":[]}`, api, "INVALID_REQUEST"},
		{"unknown field", `{"metadataRevision":2,"fields":[{"fieldId":"gone","type":"decimal"}]}`, api, "INVALID_REQUEST"},
		{"repeated field", `{"metadataRevision":2,"fields":[{"fieldId":"amount","type":"decimal"},{"fieldId":"amount","type":"integer"}]}`, api, "INVALID_REQUEST"},
		{"bad type", `{"metadataRevision":2,"fields":[{"fieldId":"amount","type":"money"}]}`, api, "INVALID_REQUEST"},
		{"organization", `{"metadataRevision":2,"fields":[{"fieldId":"org","type":"integer"}]}`, api, "INVALID_CONFIGURATION"},
	} {
		_, _, err := (&Server{}).updateResultFieldTypes(fieldTypeRequest(t, tenant, tc.payload), tc.entry)
		if got := asProblem(err).Code; got != tc.code {
			t.Errorf("%s: got %s (%v), want %s", tc.name, got, err, tc.code)
		}
	}
	if tenant.ResultRegistrations[table.ID].Table.MetadataRevision != 2 {
		t.Fatal("a refused request must not change the registration")
	}
}

// When live values do not read under the new type, the administrator is told
// which field and record failed, while ordinary readers still see no column.
func TestFieldTypeValidationNamesTheFailingField(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(body{"rows": []body{{"id": 1, "region": "east"}}})
	}))
	defer server.Close()
	table := engine.Table{Fields: []engine.Field{{ID: "id", ColumnName: "id", Type: "integer"}, {ID: "region", ColumnName: "region", Type: "integer"}},
		SortKeyFieldIDs: []string{"id"}}
	s := &Server{apiTester: apiconnection.NewTester(true)}
	err := s.validateAPIResult(context.Background(), table, nil, apiconnection.Config{BaseURL: server.URL}, apiconnection.Credentials{},
		apiconnection.ResultEndpoint{RecordsPath: "rows"})
	if strings.Contains(asProblem(err).Message, "region") {
		t.Fatalf("the general reader message must not name the column: %v", err)
	}
	// The update path reads the raw row error before any problem mapping.
	reason := s.checkAPIResultRows(context.Background(), table, nil, apiconnection.Config{BaseURL: server.URL}, apiconnection.Credentials{},
		apiconnection.ResultEndpoint{RecordsPath: "rows"})
	p := asProblem(fieldTypeValidationError(context.Background(), table, reason))
	if p.Code != "INVALID_CONFIGURATION" || !strings.Contains(p.Message, "「region」") || !strings.Contains(p.Message, "「整数」") || !strings.Contains(p.Message, "第 1 条") {
		t.Fatalf("unexpected administrator message: %s %q", p.Code, p.Message)
	}
}
