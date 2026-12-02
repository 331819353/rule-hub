package apiconnection

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"
)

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
	for _, paths := range [][]string{{""}, {"year"}, {"//year"}, {"/bad~2"}, {"/a", "/a"}, {"/a/b", "/aa", "/a"}} {
		cfg.QueryInputs = paths
		_, err := Normalize(cfg)
		assertField(t, err, "/queryInputs")
	}
	cfg.QueryInputs = []string{"/p/0/value"}
	for _, values := range [][]string{nil, {"[]"}, {"{}"}, {"not JSON"}, {`[{"value":1}]`, `[{"value":2}]`}, {`[{"other":1}]`}} {
		_, err := NormalizeCredentials(cfg, Credentials{QueryParams: url.Values{"p": values}.Encode()})
		assertField(t, err, "/queryInputs")
	}
	endpoint := ResultEndpoint{RecordsPath: "rows", NextCursorPath: "next", CursorParameter: "p"}
	_, err := NormalizeResultEndpoint(cfg, endpoint)
	assertField(t, err, "/api/cursorParameter")
	cfg.AuthType = "haier_iam"
	_, err = Normalize(cfg)
	assertField(t, err, "/queryInputs")
}
