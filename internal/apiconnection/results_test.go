package apiconnection

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestReadResultFollowsConfiguredCursor(t *testing.T) {
	const cursor = "position=1&next=2"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/results" || r.Header.Get("Authorization") != "Bearer test-token" || r.Header.Get("X-Scope") != "example" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Query().Get("after") {
		case "":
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
	tester, err := NewTester(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	settings := Config{BaseURL: server.URL + "/v1", AuthType: "standard", AuthPrefix: "Bearer", RecordsPath: "data.entries"}
	credentials := Credentials{Token: "test-token", Headers: map[string]string{"X-Scope": "example"}}
	endpoint := ResultEndpoint{Path: "/results", NextCursorPath: "page.next", CursorParameter: "after"}
	var ids []string
	err = tester.ReadResult(context.Background(), settings, credentials, endpoint, func(row map[string]json.RawMessage) error {
		ids = append(ids, string(row["id"]))
		return nil
	})
	if err != nil || !slices.Equal(ids, []string{"1", "2", "3"}) {
		t.Fatalf("rows %v, error %v", ids, err)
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
			tester, err := NewTester(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			endpoint := ResultEndpoint{RecordsPath: "data", NextCursorPath: "next", CursorParameter: "after"}
			err = tester.ReadResult(context.Background(), Config{BaseURL: server.URL}, Credentials{}, endpoint, func(map[string]json.RawMessage) error { return nil })
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}
