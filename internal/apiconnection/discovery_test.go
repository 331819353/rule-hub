package apiconnection

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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
	columns, _ := inferColumns([]map[string]json.RawMessage{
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
	columns, _ := inferColumns(rows)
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

// Numbers and dates sent as quoted text are typed by their content, while
// codes, padded numbers, ambiguous digit dates and mixed values stay text.
func TestInferColumnsTypesNumbersAndDatesSentAsText(t *testing.T) {
	rows := []map[string]json.RawMessage{
		{"qty": json.RawMessage(`"12"`), "price": json.RawMessage(`"3.50"`), "day": json.RawMessage(`"2026-01-31"`),
			"at": json.RawMessage(`"2026-01-31T08:00:00+08:00"`), "local": json.RawMessage(`"2026-01-31 08:00:00"`),
			"orderNo": json.RawMessage(`"123"`), "zip": json.RawMessage(`"00123"`), "compact": json.RawMessage(`"20260131"`),
			"mixed": json.RawMessage(`"7"`), "huge": json.RawMessage(`"12345678901234567890"`), "spaced": json.RawMessage(`" 5"`)},
		{"qty": json.RawMessage(`8`), "price": json.RawMessage(`"4"`), "day": json.RawMessage(`"2026-02-01"`),
			"at": json.RawMessage(`"2026-02-01T00:00:00Z"`), "local": json.RawMessage(`"2026-02-01 09:30:00"`),
			"orderNo": json.RawMessage(`"124"`), "zip": json.RawMessage(`"00124"`), "compact": json.RawMessage(`"20260201"`),
			"mixed": json.RawMessage(`"n/a"`), "huge": json.RawMessage(`"1"`), "spaced": json.RawMessage(`"6"`)},
	}
	columns, _ := inferColumns(rows)
	types := map[string]string{}
	for _, column := range columns {
		types[column.Name] = column.Type
	}
	want := map[string]string{"qty": "integer", "price": "decimal", "day": "date", "at": "timestamp", "local": "timestamp",
		"orderNo": "string", "zip": "string", "compact": "integer", "mixed": "string", "huge": "string", "spaced": "string"}
	for name, kind := range want {
		if types[name] != kind {
			t.Errorf("%s: type %q, want %q", name, types[name], kind)
		}
	}
}

// One level of nesting is flattened into dotted fields; arrays and deeper
// objects are reported with a reason instead of silently dropped.
func TestFlattenedRecordsExposeOneLevelAndReportTheRest(t *testing.T) {
	row := func(text string) map[string]json.RawMessage {
		record := map[string]json.RawMessage{}
		if err := json.Unmarshal([]byte(text), &record); err != nil {
			t.Fatalf("bad sample: %v", err)
		}
		flattenRecord(record)
		return record
	}
	rows := []map[string]json.RawMessage{
		row(`{"id":1,"customer":{"region":"east","geo":{"lat":1}},"tags":["a"],"customer.level":"literal"}`),
		row(`{"id":2,"customer":{"region":"west","level":"nested"},"tags":[]}`),
	}
	if string(rows[1]["customer.level"]) != `"nested"` || string(rows[0]["customer.level"]) != `"literal"` {
		t.Fatalf("a literal dotted key must win over a flattened member: %s / %s", rows[0]["customer.level"], rows[1]["customer.level"])
	}
	if _, deeper := rows[0]["customer.geo.lat"]; deeper {
		t.Fatal("only one level may be flattened")
	}
	columns, excluded := inferColumns(rows)
	names := map[string]DiscoveredColumn{}
	for _, column := range columns {
		names[column.Name] = column
	}
	if names["customer.region"].Type != "string" || names["customer.region"].Nullable {
		t.Fatalf("flattened member must be registered: %#v", names)
	}
	if _, ok := names["customer"]; ok {
		t.Fatal("the parent object must not become a column")
	}
	reasons := map[string]string{}
	for _, field := range excluded {
		reasons[field.Name] = field.Reason
	}
	if reasons["tags"] == "" || reasons["customer.geo"] == "" || reasons["customer"] != "" || len(reasons) != 2 {
		t.Fatalf("unexpected exclusions: %#v", reasons)
	}
}

// Only repeated, short, low-cardinality text values are kept as samples;
// identifiers, the sort key and free text are not.
func TestCollectSampleValuesKeepsOnlyCategories(t *testing.T) {
	var rows []map[string]json.RawMessage
	for i, region := range []string{"east", "west", "east", "west", "east", "north"} {
		rows = append(rows, map[string]json.RawMessage{
			"region":   json.RawMessage(`"` + region + `"`),
			"name":     json.RawMessage(`"customer ` + string(rune('a'+i)) + `"`),
			"typeCode": json.RawMessage(`"T1"`),
			"label":    json.RawMessage(`"x"`),
		})
	}
	columns := []DiscoveredColumn{{Name: "region", Type: "string"}, {Name: "name", Type: "string"},
		{Name: "typeCode", Type: "string"}, {Name: "label", Type: "string"}}
	collectSampleValues(rows, columns, []string{"label"})
	got := map[string][]string{}
	for _, column := range columns {
		got[column.Name] = column.SampleValues
	}
	if len(got["region"]) != 3 || got["region"][0] != "east" {
		t.Fatalf("region samples: %#v", got["region"])
	}
	if got["name"] != nil || got["typeCode"] != nil || got["label"] != nil {
		t.Fatalf("free text, identifiers and the sort key must not be sampled: %#v", got)
	}
}

// Registered fields are never required, so a nullable column is still usable as
// a sort key: nulls take part in the identity and sort after every value.
func TestChooseSortKeyAcceptsNullableColumn(t *testing.T) {
	rows := []map[string]json.RawMessage{
		{"note": json.RawMessage(`null`)},
		{"note": json.RawMessage(`"a"`)},
	}
	columns := []DiscoveredColumn{{Name: "note", Type: "string", Nullable: true}}
	keys, reason := chooseSortKey(rows, columns, []string{"note"})
	if len(keys) != 1 || keys[0] != "note" || reason == "" {
		t.Fatalf("a nullable unique column must be usable: %#v (%s)", keys, reason)
	}
	// Two rows sharing the same null value are not unique, so the column is no
	// longer presented as a stable key and falls back to the advisory choice.
	repeated := append(rows, map[string]json.RawMessage{"note": json.RawMessage(`null`)})
	if keys, reason := chooseSortKey(repeated, columns, []string{"note"}); strings.Contains(reason, "每行都不同") {
		t.Fatalf("repeated null key values must not count as unique: %#v (%s)", keys, reason)
	}
}
