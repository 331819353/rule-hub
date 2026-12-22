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
	"rulehub/internal/dbconnection"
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

func TestFetchAPIResultKeepsRepeatedBusinessSortKeyAndNamesUpstreamError(t *testing.T) {
	duplicated := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"rows":[{"id":1,"name":"a"},{"id":1,"name":"b"},{"id":1,"name":"a"}]}`)
	}))
	defer duplicated.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"error":"行维度为空，请重新打开表单查询!"}`)
	}))
	defer upstream.Close()
	s := &Server{apiTester: apiconnection.NewTester(true)}
	table := engine.Table{SortKeyFieldIDs: []string{"id"}, Fields: []engine.Field{
		{ID: "id", ColumnName: "id", Type: "integer"},
		{ID: "name", ColumnName: "name", Type: "string"},
	}}
	endpoint := apiconnection.ResultEndpoint{RecordsPath: "rows"}

	rows, err := s.fetchAPIResult(context.Background(), table, nil, apiconnection.Config{BaseURL: duplicated.URL}, apiconnection.Credentials{}, endpoint)
	if err != nil {
		t.Fatalf("repeated business key must stay readable: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("expected all three rows, got %d", len(rows))
	}
	identities := map[string]bool{}
	for _, row := range rows {
		identity, ok := row[apiRowKeyFieldID].(string)
		if !ok || identity == "" {
			t.Fatalf("row identity missing: %#v", row)
		}
		identities[identity] = true
	}
	// The two identical rows share a hash, the different row gets its own.
	if len(identities) != 2 {
		t.Fatalf("expected two content identities, got %d", len(identities))
	}

	_, err = s.fetchAPIResult(context.Background(), table, nil, apiconnection.Config{BaseURL: upstream.URL}, apiconnection.Credentials{}, endpoint)
	if p := asProblem(err); p.Status != 409 || !strings.Contains(p.Message, "行维度为空") {
		t.Fatalf("upstream error diagnostic: %+v", p)
	}
}

func TestAPIRowIdentityIsDeterministicAndContentSpecific(t *testing.T) {
	table := engine.Table{Fields: []engine.Field{
		{ID: "a", ColumnName: "a", Type: "string"},
		{ID: "b", ColumnName: "b", Type: "integer"},
	}}
	first := apiRowIdentity(table, engine.RawRow{"a": "x", "b": int64(1)})
	again := apiRowIdentity(table, engine.RawRow{"a": "x", "b": int64(1)})
	other := apiRowIdentity(table, engine.RawRow{"a": "x", "b": int64(2)})
	if first != again {
		t.Fatalf("identity is not deterministic: %q != %q", first, again)
	}
	if first == other {
		t.Fatalf("different content produced the same identity")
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

// Registered fields are never required: a record may return null for a field the
// registration declared as never null, or omit it entirely, and a record without
// an organization value belongs to no authorized scope.
func TestFetchAPIResultAcceptsNullAndMissingFields(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"rows":[
			{"id":1,"org":"allowed","amount":10,"event":"2026-11-29T08:00:00+08:00"},
			{"id":2,"org":"allowed","amount":null,"event":null},
			{"id":3,"org":"allowed"},
			{"id":4,"org":null,"amount":1,"event":"2026-11-30T00:00:00Z"}
		]}`)
	}))
	defer server.Close()
	s := &Server{apiTester: apiconnection.NewTester(true)}
	table := engine.Table{OrganizationFieldID: "org", SortKeyFieldIDs: []string{"id"}, Fields: []engine.Field{
		{ID: "org", ColumnName: "org", Type: "string"},
		{ID: "id", ColumnName: "id", Type: "integer"},
		{ID: "amount", ColumnName: "amount", Type: "decimal"},
		{ID: "event", ColumnName: "event", Type: "timestamp"},
	}}
	rows, err := s.fetchAPIResult(context.Background(), table, []string{"allowed"}, apiconnection.Config{BaseURL: server.URL},
		apiconnection.Credentials{}, apiconnection.ResultEndpoint{RecordsPath: "$.rows"})
	if err != nil || len(rows) != 3 {
		t.Fatalf("rows %v, error %v", rows, err)
	}
	if rows[0]["amount"] != "10" || rows[1]["amount"] != nil || rows[1]["event"] != nil ||
		rows[2]["amount"] != nil || rows[2]["event"] != nil {
		t.Fatalf("null and missing values must both read as null: %v", rows)
	}
}

// 必返字段只约束非空列：树形接口在根节点省略 _parentId 这类可空键，缺键与 null 同义。
func TestRequiredFieldsTolerateOmittedNullableColumns(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `[{"entity":"BU0600","level_no":"1"},{"entity":"BU0918","level_no":"2","_parentId":"BU0600"}]`)
	}))
	defer server.Close()
	table := engine.Table{Fields: []engine.Field{
		{ID: "entity", ColumnName: "entity", Type: "string"},
		{ID: "level_no", ColumnName: "level_no", Type: "string", Nullable: true},
		{ID: "parent", ColumnName: "_parentId", Type: "string", Nullable: true},
	}}
	budget := &apiconnection.ScanBudget{RequiredFields: map[string]bool{"entity": true, "parent": true}}
	s := &Server{apiTester: apiconnection.NewTester(true)}
	rows, err := s.fetchAPIResult(context.Background(), table, nil, apiconnection.Config{BaseURL: server.URL},
		apiconnection.Credentials{}, apiconnection.ResultEndpoint{Budget: budget})
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows %v, error %v", rows, err)
	}
	if rows[0]["parent"] != nil || rows[1]["parent"] != "BU0600" {
		t.Fatalf("omitted nullable key must read as null: %v", rows)
	}
	broken := engine.Table{Fields: []engine.Field{{ID: "amount", ColumnName: "amount", Type: "decimal"}}}
	budget.RequiredFields["amount"] = true
	if _, err := s.fetchAPIResult(context.Background(), broken, nil, apiconnection.Config{BaseURL: server.URL},
		apiconnection.Credentials{}, apiconnection.ResultEndpoint{Budget: budget}); err == nil {
		t.Fatal("a missing non-nullable required column must still fail")
	}
}

// 过滤列在个别记录缺键时按空值处理，在全部授权记录中都缺失时报错；未用于过滤的列、显式 null 与空结果不受影响。
func TestFilterColumnAbsentFromEveryRecordFails(t *testing.T) {
	response := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, response) }))
	defer server.Close()
	table := engine.Table{ID: "tbl", OrganizationFieldID: "org", Fields: []engine.Field{
		{ID: "org", ColumnName: "org", Type: "string"},
		{ID: "parent", ColumnName: "_parentId", Type: "string", Nullable: true},
	}}
	s := &Server{apiTester: apiconnection.NewTester(true)}
	for _, test := range []struct {
		name, response string
		filters        []string
		fails          bool
	}{
		{"root omits the key", `[{"org":"A"},{"org":"A","_parentId":"1"}]`, []string{"parent"}, false},
		{"explicit null", `[{"org":"A","_parentId":null}]`, []string{"parent"}, false},
		{"renamed upstream", `[{"org":"A","parent_id":"1"},{"org":"A"}]`, []string{"parent"}, true},
		{"only present for another organization", `[{"org":"A"},{"org":"B","_parentId":"1"}]`, []string{"parent"}, true},
		{"not filtered", `[{"org":"A"}]`, nil, false},
		{"no authorized rows", `[{"org":"B"}]`, []string{"parent"}, false},
	} {
		response = test.response
		presence := trackFilterFields(table, test.filters)
		err := s.scanAPIResult(context.Background(), table, []string{"A"}, apiconnection.Config{BaseURL: server.URL}, apiconnection.Credentials{},
			apiconnection.ResultEndpoint{Presence: presence}, true, func(engine.RawRow) error { return nil })
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		absent := absentFilterColumn(presence)
		if (absent != nil) != test.fails {
			t.Fatalf("%s: %v", test.name, absent)
		}
		if absent == nil {
			continue
		}
		mapped := resultSourceError(context.Background(), absent)
		if p := asProblem(mapped); p.Status != 409 || p.Code != "CONFIGURATION_UNAVAILABLE" || strings.Contains(p.Message, "_parentId") {
			t.Fatalf("the general message must not disclose the column: %+v", p)
		}
		if p := asProblem(namedMismatch(&request{apiKeyID: "key"}, table, absent, mapped)); strings.Contains(p.Message, "_parentId") {
			t.Fatal("API callers must not see the column name")
		}
	}
}

// Registration no longer requires a non-null sort key or organization column.
func TestAPIResultDescriptionAcceptsNullableSortKey(t *testing.T) {
	input := apiResultInput{
		Columns: []dbconnection.ResultColumn{
			{Name: "key", Type: "string", Nullable: true},
			{Name: "amount", Type: "decimal", Nullable: true},
		},
		SortKey: []string{"key"},
	}
	relation, err := apiResultDescription(input, apiconnection.ResultEndpoint{RecordsPath: "$.rows"})
	if err != nil || len(relation.SortKey) != 1 || relation.SortKey[0] != "key" {
		t.Fatalf("a nullable sort key must be accepted: %+v, err %v", relation, err)
	}
	duplicate := input
	duplicate.SortKey = []string{"key", "key"}
	if _, err := apiResultDescription(duplicate, apiconnection.ResultEndpoint{RecordsPath: "$.rows"}); err == nil {
		t.Fatal("a repeated sort key column must still be refused")
	}
	unregistered := input
	unregistered.SortKey = []string{"missing"}
	if _, err := apiResultDescription(unregistered, apiconnection.ResultEndpoint{RecordsPath: "$.rows"}); err == nil {
		t.Fatal("a sort key outside the registration must still be refused")
	}
}

func TestAPIResultReadTableKeepsRepeatedBusinessKeys(t *testing.T) {
	table := apiResultReadTable(engine.Table{SortKeyFieldIDs: []string{"id"}, Fields: []engine.Field{
		{ID: "id", ColumnName: "id", Type: "integer"},
		{ID: "name", ColumnName: "name", Type: "string"},
	}})
	if !table.NonUniqueSortKey || len(table.SortKeyFieldIDs) != 2 || table.SortKeyFieldIDs[1] != apiRowKeyFieldID {
		t.Fatalf("read table contract: nonUnique=%v keys=%v", table.NonUniqueSortKey, table.SortKeyFieldIDs)
	}
	rows := make([]engine.RawRow, 0, 3)
	for _, name := range []string{"a", "b", "a"} {
		row := engine.RawRow{"id": int64(1), "name": name}
		row[apiRowKeyFieldID] = apiRowIdentity(table, row)
		rows = append(rows, row)
	}
	got := []string{}
	err := engine.WalkSourceRows(context.Background(), table, nil, false, func(yield func(engine.RawRow) error) error {
		for _, row := range rows {
			if err := yield(row); err != nil {
				return err
			}
		}
		return nil
	}, func(row engine.RawRow) error {
		got = append(got, row["name"].(string))
		return nil
	})
	if err != nil {
		t.Fatalf("repeated business key must not fail the read: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("expected all three rows, got %v", got)
	}
}
