package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"rulehub/internal/apiconnection"
	"rulehub/internal/engine"
)

// pagedOrders serves two rows per page on three pages and answers failPage
// (1-based) with failStatus; failPage 0 never fails.
func pagedOrders(t *testing.T, failPage, failStatus int) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := 1
		if after := r.URL.Query().Get("after"); after != "" {
			fmt.Sscan(after, &page)
		}
		if page == failPage {
			// A long Retry-After stops the reader's retries immediately.
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(failStatus)
			return
		}
		next := any(fmt.Sprint(page + 1))
		if page == 3 {
			next = nil
		}
		_ = json.NewEncoder(w).Encode(body{"rows": []body{{"id": page*10 + 1}, {"id": page*10 + 2}}, "next": next})
	}))
	t.Cleanup(server.Close)
	return server
}

// scanPaged reads the whole paged result through the platform reader and, like
// walkDataset, lets acceptPartialScan decide what a page failure means.
func scanPaged(t *testing.T, server *httptest.Server, partial *partialRead) (int, error) {
	t.Helper()
	s := &Server{apiTester: apiconnection.NewTester(true)}
	table := engine.Table{Fields: []engine.Field{{ID: "id", ColumnName: "id", Type: "integer"}}}
	endpoint := apiconnection.ResultEndpoint{RecordsPath: "rows", NextCursorPath: "next", CursorParameter: "after"}
	rows := 0
	err := s.scanAPIResult(context.Background(), table, nil, apiconnection.Config{BaseURL: server.URL}, apiconnection.Credentials{}, endpoint, true,
		func(engine.RawRow) error { rows++; return nil })
	return rows, acceptPartialScan(context.Background(), err, rows, partial)
}

// The conclusion output keeps the pages read before a later page fails and
// records how far the read got and why it stopped.
func TestPartialScanKeepsPagesReadBeforeALaterFailure(t *testing.T) {
	var partial partialRead
	rows, err := scanPaged(t, pagedOrders(t, 3, http.StatusServiceUnavailable), &partial)
	if err != nil || rows != 4 {
		t.Fatalf("expected the 4 rows of pages 1-2, got %d: %v", rows, err)
	}
	if partial.PagesRead != 2 || partial.Rows != 4 || partial.Code != "SOURCE_UNAVAILABLE" || !strings.Contains(partial.Message, "HTTP 503") {
		t.Fatalf("unexpected partial record: %+v", partial)
	}
	note := datasetPartial{Name: "订单接口", partialRead: partial}.note()
	if !strings.Contains(note, "前 2 页（4 条记录），第 3 页读取失败") || !strings.Contains(note, "仅基于已读取的部分") {
		t.Fatalf("unexpected note: %s", note)
	}
}

// Data and rule outputs pass no partial record and still fail as a whole, with
// the same classification as before.
func TestCompleteReadStillFailsOnALaterPage(t *testing.T) {
	_, err := scanPaged(t, pagedOrders(t, 2, http.StatusBadRequest), nil)
	if p := asProblem(resultSourceError(context.Background(), err)); p.Code != "SOURCE_REJECTED" {
		t.Fatalf("a complete read must fail with the page's reason, got %v", err)
	}
}

// A failing first page leaves nothing to keep, and a full read records nothing.
func TestPartialScanNeedsAnEarlierPage(t *testing.T) {
	var partial partialRead
	if _, err := scanPaged(t, pagedOrders(t, 1, http.StatusInternalServerError), &partial); err == nil || partial.PagesRead != 0 {
		t.Fatalf("a first-page failure is not partial data: %v %+v", err, partial)
	}
	if _, ok := apiconnection.PartialScan(errors.New("other")); ok {
		t.Fatal("only page failures are partial scans")
	}
	rows, err := scanPaged(t, pagedOrders(t, 0, 0), &partial)
	if err != nil || rows != 6 || partial.PagesRead != 0 {
		t.Fatalf("a complete read must not be partial: %d %v %+v", rows, err, partial)
	}
}
