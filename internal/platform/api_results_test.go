package platform

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"rulehub/internal/apiconnection"
	"rulehub/internal/engine"
)

func TestFetchAPIResultUsesDeclaredTypesAndOrganizationGrant(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `[
			{"id":1,"org":"allowed","amount":1.234125e3,"event":"2026-11-29T08:00:00+08:00"},
			{"id":2,"org":"allowed","amount":null,"event":"2026-11-30T00:00:00Z"},
			{"id":3,"org":"hidden","amount":{"ignored":true},"event":"unreadable"}
		]`)
	}))
	defer server.Close()
	tester, err := apiconnection.NewTester(server.URL)
	if err != nil {
		t.Fatal(err)
	}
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
