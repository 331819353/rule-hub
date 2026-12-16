package apiconnection

import (
	"encoding/json"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestFixedQueryStructureReturnsOnlySelectableNamesAndPositions(t *testing.T) {
	query := url.Values{
		"paramCollection": {`[{"code/key":"private","amount":1e500,"flag":true,"":{"~value":false},"bad\nkey":123},null,[]]`},
		"tag":             {`{"hidden":"one"}`, "two"}, "year": {"2026"}, "empty": {""}, "bad\nkey": {"value"},
	}
	got, err := FixedQueryStructure(query.Encode())
	want := map[string]any{
		"paramCollection": []any{map[string]any{"code/key": nil, "amount": nil, "flag": nil, "": map[string]any{"~value": nil}}, nil, []any{}},
		"tag":             nil, "year": nil, "empty": nil,
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("structure = %#v, err = %v", got, err)
	}
}

func TestSelectedInputsMustComeFromFixedQuery(t *testing.T) {
	fixed := Credentials{QueryParams: url.Values{"year": {""}, "p": {`[{"value":false}]`}, "tag": {"a", "b"}}.Encode()}
	cfg := Config{BaseURL: "https://reports.example", QueryInputs: []string{"/year", "/p/0/value", "/tag"}}
	if _, err := NormalizeSourceCredentials(cfg, fixed, nil); err != nil {
		t.Fatal(err)
	}
	cfg.QueryInputs = []string{"/optional"}
	_, err := NormalizeSourceCredentials(cfg, fixed, nil)
	assertField(t, err, "/queryInputs")
	if _, err = NormalizeSourceCredentials(cfg, fixed, []string{"/optional"}); err != nil {
		t.Fatalf("retaining a saved legacy binding: %v", err)
	}
	for _, path := range []string{"/other", "/p/1/value", "/tag/0"} {
		cfg.QueryInputs = []string{path}
		_, err = NormalizeSourceCredentials(cfg, fixed, []string{"/optional"})
		assertField(t, err, "/queryInputs")
	}
}

func TestResolveQueryInputsUpdatesOnlyBoundLocations(t *testing.T) {
	const doc = `[{"region/code":"base","~amount":0,"keep":1234567890123456789012},{"value":"fixed"}]`
	fixed := url.Values{"paramCollection": {doc}, "tag": {"old", "other"}, "fixed": {"", "A+B"}}.Encode()
	paths := []string{"/tag", "/optional", "/paramCollection/0/region~1code", "/paramCollection/0/~0amount"}
	inputs := map[string]any{"/tag": []any{"A&B+C", "沪"}, "/optional": false,
		"/paramCollection/0/region~1code": []any{"京", nil}, "/paramCollection/0/~0amount": json.Number("0.100000000000000001")}
	got, err := resolveQueryInputs(paths, fixed, inputs)
	if err != nil {
		t.Fatal(err)
	}
	query, err := url.ParseQuery(got)
	if err != nil || !slices.Equal(query["tag"], []string{"A&B+C", "沪"}) || query.Get("optional") != "false" || !slices.Equal(query["fixed"], []string{"", "A+B"}) {
		t.Fatalf("unexpected top-level values %v, %v", query, err)
	}
	var objects []map[string]json.RawMessage
	if json.Unmarshal([]byte(query.Get("paramCollection")), &objects) != nil || len(objects) != 2 ||
		string(objects[0]["region/code"]) != `["京",null]` || string(objects[0]["~amount"]) != "0.100000000000000001" ||
		string(objects[0]["keep"]) != "1234567890123456789012" || string(objects[1]["value"]) != `"fixed"` {
		t.Fatalf("unexpected nested values %s", query.Get("paramCollection"))
	}
	if defaults, err := resolveQueryInputs(paths, fixed, nil); err != nil || defaults != fixed {
		t.Fatalf("defaults changed on next request: %q, %v", defaults, err)
	}
	_, err = resolveQueryInputs(paths, fixed, map[string]any{"/fixed": "unbound"})
	assertField(t, err, "/queryInputs")
	_, err = resolveQueryInputs(paths, fixed, map[string]any{"/tag": strings.Repeat("界", 2000)})
	assertField(t, err, "/params")
}

func TestQueryInputsValidateDeclarationsAndTemplates(t *testing.T) {
	cfg := Config{BaseURL: "https://reports.example"}
	for _, paths := range [][]string{{""}, {"/"}, {"year"}, {"//year"}, {"/bad~2"}, {"/a", "/a"}, {"/a/b", "/aa", "/a"}} {
		cfg.QueryInputs = paths
		_, err := Normalize(cfg)
		assertField(t, err, "/queryInputs")
	}
	cfg.QueryInputs = []string{"/p/0/value"}
	for _, values := range [][]string{nil, {"[]"}, {"{}"}, {"not JSON"}, {`[{"value":1}]`, `[{"value":2}]`}, {`[{"other":1}]`}} {
		_, err := NormalizeCredentials(cfg, Credentials{QueryParams: url.Values{"p": values}.Encode()})
		assertField(t, err, "/queryInputs")
	}
	cfg.AuthType = "haier_iam"
	_, err := Normalize(cfg)
	assertField(t, err, "/queryInputs")
}

func TestFixedParametersAreBindableWithoutDeclaration(t *testing.T) {
	fixed := url.Values{"jspCode": {"bcb4"}, "createDate": {"2026-04-06"}, "paramCollection": {"A03032,R0101"},
		"page": {"2"}, "cursor": {"abc"}}.Encode()
	cfg := Config{BaseURL: "https://reports.example"}
	if got, want := cfg.SelectableQueryInputs(fixed), []string{"/createDate", "/cursor", "/jspCode", "/page", "/paramCollection"}; !slices.Equal(got, want) {
		t.Fatalf("selectable = %v, want %v", got, want)
	}
	credentials := Credentials{QueryParams: fixed}
	updated, err := NormalizeCredentials(cfg, Credentials{QueryParams: fixed})
	if err != nil || updated.QueryParams != credentials.QueryParams {
		t.Fatalf("fixed defaults changed: %q, %v", updated.QueryParams, err)
	}
	resolved, err := normalizeCredentials(cfg, Credentials{QueryParams: fixed}, map[string]any{"/createDate": "2026-05-01"})
	if err != nil {
		t.Fatal(err)
	}
	query, _ := url.ParseQuery(resolved.QueryParams)
	if query.Get("createDate") != "2026-05-01" || query.Get("paramCollection") != "A03032,R0101" || query.Get("page") != "2" {
		t.Fatalf("unexpected query %s", resolved.QueryParams)
	}
}

// Ordinary query names and escaped JSON paths stay bindable with a narrow legacy declaration.
func TestConfiguredQueryNamesAndNestedPathsRemainUsable(t *testing.T) {
	fixed := url.Values{"jspCode": {"bcb4"}, "size": {"2"}, "page": {"1"}, "query": {`[{"region/code":{"~value":"old"}}]`}}.Encode()
	cfg := Config{QueryInputs: []string{"/size"}}
	want := []string{"/jspCode", "/page", "/query", "/query/0", "/query/0/region~1code", "/query/0/region~1code/~0value", "/size"}
	if got := cfg.SelectableQueryInputs(fixed); !slices.Equal(got, want) {
		t.Fatalf("selectable paths = %v, want %v", got, want)
	}
	for _, path := range want {
		if err := cfg.ValidateQueryInput(fixed, path); err != nil {
			t.Fatalf("listed path %s rejected: %v", path, err)
		}
	}
	resolved, err := normalizeCredentials(cfg, Credentials{QueryParams: fixed}, map[string]any{
		"/jspCode": "report", "/page": "5", "/size": 20, "/query/0/region~1code/~0value": "new",
	})
	if err != nil {
		t.Fatal(err)
	}
	query, err := url.ParseQuery(resolved.QueryParams)
	if err != nil || query.Get("jspCode") != "report" || query.Get("page") != "5" || query.Get("size") != "20" ||
		query.Get("query") != `[{"region/code":{"~value":"new"}}]` {
		t.Fatalf("upstream query = %v, error = %v", query, err)
	}
}

func TestDeclaredInputsNoLongerNarrowTheWritableSet(t *testing.T) {
	fixed := url.Values{"year": {"2026"}, "region": {"north"}, "p": {`[{"value":false}]`}}.Encode()
	cfg := Config{BaseURL: "https://reports.example", QueryInputs: []string{"/year"}}
	// The console lists every fixed parameter and the author decides what to bind, so a
	// saved declaration must not hide the remaining positions.
	if got, want := cfg.SelectableQueryInputs(fixed), []string{"/p", "/p/0", "/p/0/value", "/region", "/year"}; !slices.Equal(got, want) {
		t.Fatalf("selectable = %v, want %v", got, want)
	}
	if _, err := normalizeCredentials(cfg, Credentials{QueryParams: fixed}, map[string]any{"/region": "south"}); err != nil {
		t.Fatal(err)
	}
	cfg.QueryInputs = []string{"/p/0/value"}
	if _, err := normalizeCredentials(cfg, Credentials{QueryParams: fixed}, map[string]any{"/p/0/value": "on"}); err != nil {
		t.Fatal(err)
	}
}

func TestBindingsMustStayInsideTheFixedQuery(t *testing.T) {
	fixed := url.Values{"year": {"2026"}, "p": {`[{"value":false}]`}, "tag": {"a", "b"}}.Encode()
	cfg := Config{BaseURL: "https://reports.example"}
	for _, path := range []string{"/year", "/p/0/value", "/tag"} {
		if !cfg.PermitsBindSource(fixed, path) {
			t.Fatalf("%s must be bindable", path)
		}
		if err := cfg.ValidateQueryInput(fixed, path); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	for _, path := range []string{"/other", "/p/1/value", "/tag/0"} {
		if cfg.PermitsBindSource(fixed, path) {
			t.Fatalf("%s must stay outside the fixed query", path)
		}
		_, err := normalizeCredentials(cfg, Credentials{QueryParams: fixed}, map[string]any{path: "x"})
		assertField(t, err, "/apiInput")
	}
}

// TestQueryInputsCannotOverridePaging 验证实际提交的路径，即使旧配置未列 QueryInputs，也不能覆盖真实的分页键与认证字段。
func TestQueryInputsCannotOverridePaging(t *testing.T) {
	for _, pg := range []Pagination{{}, {Mode: "page", Size: 20, SizeKey: "pageSize", Total: "count"}, {Mode: "keyset", Key: "id", Size: 20, SizeKey: "pageSize", Total: "count"}} {
		ep := ResultEndpoint{Pagination: pg, CursorParameter: "position", RecordsPath: "rows"}
		if pg.Mode == "" {
			ep.NextCursorPath = "next"
		}
		if _, err := NormalizeResultEndpoint(Config{}, ep); err != nil {
			t.Fatal(err)
		}
		paths := []string{"/position", "/position/n", "/api_key", "/client-secret", "/auth/token", "/Authorization", "/password", "/data/access_token"}
		if pg.Mode != "" {
			paths = append(paths, "/pageSize")
		}
		for _, path := range paths {
			ep.InputValues = map[string]any{path: "1"}
			if _, err := NormalizeResultEndpoint(Config{}, ep); err == nil {
				t.Errorf("accepted %s", path)
			}
		}
	}
	if _, e := bindablePaths(Config{}, "x=%7B%22y%22%3A1%7D", map[string]any{"/x": "1", "/x/y": "2"}); e == nil {
		t.Fatal("overlapping inputs")
	}
}
