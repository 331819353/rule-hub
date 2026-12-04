package platform

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"rulehub/internal/apiconnection"
	"rulehub/internal/engine"
)

// Each upstream status class gets its own code and an actionable message
// instead of the generic connection failure.
func TestUpstreamStatusesMapToDistinctReasons(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		phrase string
	}{
		{400, "SOURCE_REJECTED", "请求参数"},
		{422, "SOURCE_REJECTED", "请求参数"},
		{401, "SOURCE_UNAVAILABLE", "访问凭证"},
		{404, "SOURCE_UNAVAILABLE", "地址不存在"},
		{429, "SOURCE_RATE_LIMITED", "限流"},
		{500, "SOURCE_UNAVAILABLE", "服务端出错"},
		{503, "SOURCE_UNAVAILABLE", "服务端出错"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// A long Retry-After stops the reader's retries immediately.
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(tc.status)
		}))
		cfg := apiconnection.Config{BaseURL: server.URL, AuthType: "none", RecordsPath: "$"}
		err := apiconnection.NewTester(true).ReadResult(context.Background(), cfg, apiconnection.Credentials{}, apiconnection.ResultEndpoint{RecordsPath: "$"},
			func(map[string]json.RawMessage) error { return nil })
		server.Close()
		p := asProblem(resultSourceError(context.Background(), err))
		if p.Code != tc.code || !strings.Contains(p.Message, tc.phrase) || !strings.Contains(p.Message, "HTTP") {
			t.Errorf("HTTP %d: got %s %q, want %s containing %q", tc.status, p.Code, p.Message, tc.code, tc.phrase)
		}
		if !degradableDatasetError(context.Background(), resultSourceError(context.Background(), err)) {
			t.Errorf("HTTP %d: an upstream failure must stay confined to its dataset", tc.status)
		}
	}
	if p := asProblem(resultSourceError(context.Background(), errors.New("boom"))); p.Code != "SOURCE_UNAVAILABLE" {
		t.Fatalf("other failures keep the generic code, got %s", p.Code)
	}
}

// Flattened names become camel-case aliases without colliding with plain names.
func TestDiscoveredAliasesAvoidDotsAndCollisions(t *testing.T) {
	aliases := discoveredAliases([]apiconnection.DiscoveredColumn{{Name: "customer.region"}, {Name: "customerRegion"}, {Name: "id"}})
	if aliases["id"] != "id" || aliases["customerRegion"] != "customerRegion" || aliases["customer.region"] != "customerRegion2" {
		t.Fatalf("unexpected aliases: %#v", aliases)
	}
}

// Registration notes name excluded fields, flattened fields and sampled fields.
func TestDiscoveryNotesExplainRegistration(t *testing.T) {
	notes := discoveryNotes(apiconnection.DiscoveredResult{
		Columns:  []apiconnection.DiscoveredColumn{{Name: "customer.region", SampleValues: []string{"east"}}, {Name: "amount"}},
		Excluded: []apiconnection.ExcludedField{{Name: "tags", Reason: "数组字段每行有多个值，暂不支持登记"}},
	})
	text := strings.Join(notes, "\n")
	if len(notes) != 3 || !strings.Contains(text, "tags（数组") || !strings.Contains(text, "展开一层登记：customer.region") || !strings.Contains(text, "业务名称") {
		t.Fatalf("unexpected notes: %#v", notes)
	}
	if discoveryNotes(apiconnection.DiscoveredResult{Columns: []apiconnection.DiscoveredColumn{{Name: "amount"}}}) != nil {
		t.Fatal("a plain result needs no notes")
	}
}

// Every textual form discovery types as a number or date must be accepted by
// the reader for that type, or a registered field would fail on first read.
func TestReaderAcceptsTextValuesDiscoveryTypes(t *testing.T) {
	for _, tc := range []struct{ kind, raw string }{
		{"integer", `"12"`}, {"integer", `"-7"`}, {"integer", `"0"`}, {"integer", `"20260131"`},
		{"decimal", `"3.50"`}, {"decimal", `"-0.25"`}, {"decimal", `"4"`},
		{"date", `"2026-01-31"`},
		{"timestamp", `"2026-01-31T08:00:00+08:00"`}, {"timestamp", `"2026-01-31 08:00:00"`},
		{"timestamp", `"2026-01-31T08:00:00"`}, {"timestamp", `"2026/01/31 08:00:00"`}, {"timestamp", `"2026-01-31 08:00"`},
	} {
		if _, ok := apiFieldValue(json.RawMessage(tc.raw), engine.Field{Type: tc.kind}); !ok {
			t.Errorf("%s %s was not accepted by the reader", tc.kind, tc.raw)
		}
	}
}
