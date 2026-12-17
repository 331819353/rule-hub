package apiconnection

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"testing"
)

func TestReadResultFollowsConfiguredCursor(t *testing.T) {
	const cursor = "position=1&next=2"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/results" || r.Header.Get("Authorization") != "Bearer test-token" || r.Header.Get("X-Scope") != "example" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		query := r.URL.Query()
		if !slices.Equal(query["tag"], []string{"华东", "A&B+C"}) || !slices.Equal(query["empty"], []string{""}) || len(query["after"]) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch query.Get("after") {
		case "start":
			_, _ = io.WriteString(w, `{"data":{"entries":[{"id":1}]},"page":{"next":"`+cursor+`"}}`)
		case cursor:
			_, _ = io.WriteString(w, `{"data":{"entries":[{"id":2}]},"page":{"next":3}}`)
		case "3":
			_, _ = io.WriteString(w, `{"data":{"entries":[{"id":3}]},"page":{"next":null}}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	tester := NewTester(true)
	settings := Config{BaseURL: server.URL + "/v1", AuthType: "standard", AuthPrefix: "Bearer", RecordsPath: "data.entries", Options: Options{TestPath: "/results"}}
	credentials := Credentials{Token: "test-token", Headers: map[string]string{"X-Scope": "example"},
		QueryParams: url.Values{"tag": {"华东", "A&B+C"}, "empty": {""}, "after": {"start"}}.Encode()}
	if err := tester.Test(t.Context(), settings, credentials); err != nil {
		t.Fatalf("connection test with fixed parameters: %v", err)
	}
	endpoint := ResultEndpoint{Path: "/results", NextCursorPath: "page.next", CursorParameter: "after"}
	var ids []string
	err := tester.ReadResult(context.Background(), settings, credentials, endpoint, func(row map[string]json.RawMessage) error {
		ids = append(ids, string(row["id"]))
		return nil
	})
	if err != nil || !slices.Equal(ids, []string{"1", "2", "3"}) {
		t.Fatalf("rows %v, error %v", ids, err)
	}
}

func TestBoundQueryValuesReachEveryPageOfPreviewAndCompleteReads(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		var filters []struct{ Value, Name string }
		if query.Get("year") != "2030" || query.Get("report") != "sales" ||
			json.Unmarshal([]byte(query.Get("paramCollection")), &filters) != nil || len(filters) != 1 ||
			filters[0].Name != "region" || filters[0].Value != "A&B+沪" {
			http.Error(w, "unexpected report query", http.StatusBadRequest)
			return
		}
		switch query.Get("after") {
		case "bound-start":
			_, _ = io.WriteString(w, `{"rows":[{"id":1}],"next":"page2"}`)
		case "page2":
			_, _ = io.WriteString(w, `{"rows":[{"id":2}],"next":null}`)
		default:
			http.Error(w, "unexpected cursor", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	tester := NewTester(false)
	tester.client.Transport.(*http.Transport).TLSClientConfig.RootCAs = server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	settings := Config{BaseURL: server.URL, QueryInputs: []string{"/year", "/paramCollection/0/value"}}
	// The starting cursor is part of the saved query: business inputs may not set
	// paging parameters, only the declared positions /year and the nested region.
	fixed := Credentials{QueryParams: url.Values{"year": {"2026"}, "report": {"sales"}, "after": {"bound-start"},
		"paramCollection": {`[{"name":"region","value":"East"}]`}}.Encode()}
	endpoint := ResultEndpoint{RecordsPath: "rows", NextCursorPath: "next", CursorParameter: "after",
		InputValues: map[string]any{"/year": 2030, "/paramCollection/0/value": "A&B+沪"}}
	for _, complete := range []bool{false, true} {
		read := tester.ReadResult
		if complete {
			read = tester.ScanResult
		}
		var ids []string
		err := read(t.Context(), settings, fixed, endpoint, func(row map[string]json.RawMessage) error {
			ids = append(ids, string(row["id"]))
			return nil
		})
		if err != nil || !slices.Equal(ids, []string{"1", "2"}) {
			t.Fatalf("paginated API query (complete=%t) returned %v, %v", complete, ids, err)
		}
	}
}

func TestReadResultRejectsIncompletePaginatedResponses(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		want           error
	}{
		{"missing cursor", `{"data":[{"id":1}]}`, ErrInvalidPagination},
		{"repeated cursor", `{"data":[{"id":1}],"next":"cycle"}`, ErrInvalidPagination},
		{"invalid cursor", `{"data":[{"id":1}],"next":true}`, ErrInvalidPagination},
		{"invalid row", `{"data":[null],"next":null}`, ErrResponseInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.response)
			}))
			defer server.Close()
			tester := NewTester(true)
			endpoint := ResultEndpoint{RecordsPath: "data", NextCursorPath: "next", CursorParameter: "after"}
			err := tester.ReadResult(context.Background(), Config{BaseURL: server.URL}, Credentials{}, endpoint, func(map[string]json.RawMessage) error { return nil })
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestReadResultSurfacesUpstreamErrorMessage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"error":"行维度为空，请重新打开表单查询!"}`)
	}))
	defer server.Close()
	tester := NewTester(true)
	endpoint := ResultEndpoint{RecordsPath: "rows"}
	err := tester.ReadResult(context.Background(), Config{BaseURL: server.URL}, Credentials{}, endpoint, func(map[string]json.RawMessage) error { return nil })
	var responseError *ResponseError
	if !errors.As(err, &responseError) || responseError.Message != "行维度为空，请重新打开表单查询!" {
		t.Fatalf("got %v, want upstream error message", err)
	}
	if !errors.Is(err, ErrResponseInvalid) {
		t.Fatalf("ResponseError should match ErrResponseInvalid: %v", err)
	}
}

func TestCompleteCursorScanPassesInteractivePageBudget(t *testing.T) {
	const count = maxResultPages + 2
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("after"))
		next := strconv.Itoa(page + 1)
		if page+1 == count {
			next = "null"
		}
		fmt.Fprintf(w, `{"data":[{"id":%d}],"next":%s}`, page, next)
	}))
	defer server.Close()
	tester := NewTester(true)
	endpoint := ResultEndpoint{RecordsPath: "data", NextCursorPath: "next", CursorParameter: "after"}
	seen := 0
	err := tester.ScanResult(context.Background(), Config{BaseURL: server.URL}, Credentials{}, endpoint, func(row map[string]json.RawMessage) error {
		if string(row["id"]) != strconv.Itoa(seen) {
			t.Fatalf("expected %d, got %s", seen, row["id"])
		}
		seen++
		return nil
	})
	if err != nil || seen != count {
		t.Fatalf("read %d of %d pages: %v", seen, count, err)
	}
}

// A later page failure reports the pages delivered and unwraps to the page
// error; malformed pages and cursor faults are never partial scans.
func TestScanResultReportsPagesReadBeforeALaterPageFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("after") {
		case "":
			_, _ = io.WriteString(w, `{"data":[{"id":1}],"next":"2"}`)
		case "2":
			_, _ = io.WriteString(w, `{"data":[{"id":2}],"next":"3"}`)
		case "3":
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer server.Close()
	endpoint := ResultEndpoint{RecordsPath: "data", NextCursorPath: "next", CursorParameter: "after"}
	err := NewTester(true).ScanResult(context.Background(), Config{BaseURL: server.URL}, Credentials{}, endpoint, func(map[string]json.RawMessage) error { return nil })
	pages, ok := PartialScan(err)
	if code, _ := ResponseStatusCode(err); !ok || pages != 2 || code != http.StatusBadGateway || !errors.Is(err, ErrResponseStatus) {
		t.Fatalf("expected a partial scan after 2 pages with HTTP 502, got %v (%d pages)", err, pages)
	}
	// The second page carries an invalid cursor: a pagination fault, not a gap.
	faulty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("after") == "" {
			_, _ = io.WriteString(w, `{"data":[{"id":1}],"next":"2"}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"id":2}],"next":true}`)
	}))
	defer faulty.Close()
	err = NewTester(true).ScanResult(context.Background(), Config{BaseURL: faulty.URL}, Credentials{}, endpoint, func(map[string]json.RawMessage) error { return nil })
	if _, partial := PartialScan(err); partial || !errors.Is(err, ErrInvalidPagination) {
		t.Fatalf("a cursor fault is not a partial scan: %v", err)
	}
}
