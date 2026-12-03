package apiconnection

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func discoveryServer(t *testing.T) (*httptest.Server, Config) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("page") {
		case "2":
			_, _ = w.Write([]byte(`{"data":{"list":[{"id":3,"amount":30,"note":"c"}]}}`))
		default:
			_, _ = w.Write([]byte(`{"data":{"list":[
				{"id":1,"amount":10.5,"note":"a","flag":true},
				{"id":2,"amount":20,"note":null,"flag":false}
			]}}`))
		}
	}))
	t.Cleanup(server.Close)
	cfg := Config{BaseURL: server.URL, AuthType: "none", RecordsPath: ""}
	return server, cfg
}

func TestDiscoverResultFindsNestedListAndTypes(t *testing.T) {
	_, cfg := discoveryServer(t)
	tester := NewTester(true)
	found, err := tester.DiscoverResult(context.Background(), cfg, Credentials{}, ResultEndpoint{})
	if err != nil {
		t.Fatalf("discover failed: %v", err)
	}
	if found.RecordsPath != "$.data.list" {
		t.Fatalf("expected nested list discovery, got %q", found.RecordsPath)
	}
	types := map[string]string{}
	for _, column := range found.Columns {
		types[column.Name] = column.Type
	}
	if types["id"] != "integer" || types["amount"] != "decimal" || types["note"] != "string" || types["flag"] != "boolean" {
		t.Fatalf("unexpected inferred types: %#v", types)
	}
}

func TestDiscoverResultChoosesUniqueSortKey(t *testing.T) {
	_, cfg := discoveryServer(t)
	found, err := NewTester(true).DiscoverResult(context.Background(), cfg, Credentials{}, ResultEndpoint{})
	if err != nil {
		t.Fatalf("discover failed: %v", err)
	}
	if len(found.SortKey) != 1 || found.SortKey[0] != "id" {
		t.Fatalf("expected id as sort key, got %#v", found.SortKey)
	}
	if found.RowCount != 2 {
		t.Fatalf("expected sampled rows, got %d", found.RowCount)
	}
}

func TestDiscoverResultKeepsExplicitRecordsPath(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"rows":[{"code":"a"},{"code":"b"}]}`))
	}))
	defer server.Close()
	cfg := Config{BaseURL: server.URL, AuthType: "none"}
	found, err := NewTester(true).DiscoverResult(context.Background(), cfg, Credentials{}, ResultEndpoint{RecordsPath: "$.rows"})
	if err != nil {
		t.Fatalf("discover failed: %v", err)
	}
	if found.RecordsPath != "$.rows" || len(found.Columns) != 1 || found.Columns[0].Name != "code" {
		t.Fatalf("unexpected discovery: %#v", found)
	}
}

func TestInferColumnsMarksNullableAndSkipsNestedValues(t *testing.T) {
	raw := func(text string) map[string]json.RawMessage {
		row := map[string]json.RawMessage{}
		if err := json.Unmarshal([]byte(text), &row); err != nil {
			t.Fatalf("bad sample: %v", err)
		}
		return row
	}
	columns := inferColumns([]map[string]json.RawMessage{
		raw(`{"amount":1,"note":null,"nested":{"a":1},"mixed":5}`),
		raw(`{"amount":2,"note":"x","nested":null,"mixed":"text"}`),
	})
	byName := map[string]DiscoveredColumn{}
	for _, column := range columns {
		byName[column.Name] = column
	}
	if _, ok := byName["nested"]; ok {
		t.Fatalf("nested objects must not become columns")
	}
	if !byName["note"].Nullable {
		t.Fatalf("null value must mark the column nullable")
	}
	if byName["mixed"].Type != "string" {
		t.Fatalf("mixed shapes must degrade to text, got %q", byName["mixed"].Type)
	}
}

func TestChooseSortKeyCombinesFieldsWhenNoneIsUnique(t *testing.T) {
	rows := []map[string]json.RawMessage{
		{"org": json.RawMessage(`"a"`), "period": json.RawMessage(`"1"`)},
		{"org": json.RawMessage(`"a"`), "period": json.RawMessage(`"2"`)},
		{"org": json.RawMessage(`"b"`), "period": json.RawMessage(`"1"`)},
		{"org": json.RawMessage(`"b"`), "period": json.RawMessage(`"2"`)},
	}
	columns := []DiscoveredColumn{{Name: "org", Type: "string"}, {Name: "period", Type: "string"}}
	keys, reason := chooseSortKey(rows, columns, []string{"org", "period"})
	if len(keys) != 2 {
		t.Fatalf("expected a two-field key, got %#v", keys)
	}
	if reason == "" {
		t.Fatalf("fallback must explain the choice")
	}
}

func TestInferColumnsMarksFieldsMissingFromRowsNullable(t *testing.T) {
	rows := []map[string]json.RawMessage{
		{"id": json.RawMessage(`1`), "state": json.RawMessage(`"on"`)},
		{"id": json.RawMessage(`2`)},
	}
	columns := inferColumns(rows)
	byName := map[string]DiscoveredColumn{}
	for _, column := range columns {
		byName[column.Name] = column
	}
	if !byName["state"].Nullable {
		t.Fatalf("a field missing from a row must be nullable")
	}
	if byName["id"].Nullable {
		t.Fatalf("a field present in every row must not be forced nullable")
	}
}

func TestChooseSortKeyCombinesWhenIdentifierRepeatsAcrossPages(t *testing.T) {
	rows := []map[string]json.RawMessage{
		{"key": json.RawMessage(`"BU1"`), "name": json.RawMessage(`"a"`)},
		{"key": json.RawMessage(`"BU1"`), "name": json.RawMessage(`"b"`)},
		{"key": json.RawMessage(`"BU2"`), "name": json.RawMessage(`"a"`)},
	}
	columns := []DiscoveredColumn{{Name: "key", Type: "string"}, {Name: "name", Type: "string"}}
	keys, reason := chooseSortKey(rows, columns, []string{"key", "name"})
	if len(keys) != 2 || keys[0] != "key" || keys[1] != "name" {
		t.Fatalf("expected key+name pair, got %#v", keys)
	}
	if reason == "" {
		t.Fatalf("combination must be explained")
	}
}

func TestChooseSortKeyPrefersIdentifierOverUniqueMeasure(t *testing.T) {
	rows := []map[string]json.RawMessage{
		{"amount": json.RawMessage(`10`), "productCode": json.RawMessage(`"p1"`)},
		{"amount": json.RawMessage(`20`), "productCode": json.RawMessage(`"p2"`)},
	}
	columns := []DiscoveredColumn{{Name: "amount", Type: "integer"}, {Name: "productCode", Type: "string"}}
	keys, _ := chooseSortKey(rows, columns, []string{"amount", "productCode"})
	if len(keys) != 1 || keys[0] != "productCode" {
		t.Fatalf("expected identifier field, got %#v", keys)
	}
}
