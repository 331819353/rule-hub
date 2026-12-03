package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// TestExampleOrdersQuery 从 HTTP 入口核对返回的订单和总数，覆盖单值和清单混用、
// 重复键及最低金额边界，并确认无匹配时数据源仍能读到 JSON 数组。
func TestExampleOrdersQuery(t *testing.T) {
	all := []string{"O-101", "O-102", "O-103", "O-104", "O-105", "O-106"}
	for _, tc := range []struct {
		query string
		ids   []string
	}{
		{"", all},
		{"id=&minAmount=&category=&region=&status=", all},
		{"category=c", []string{"O-103", "O-106"}},
		{"id=O-103", []string{"O-103"}},
		{"minAmount=120", []string{"O-101", "O-103", "O-105"}},
		{"id=O-101&minAmount=120.00&category=a,b,c&region=east,west&status=open", []string{"O-101"}},
		{"category=a,b,c&status=open&minAmount=120.01", []string{"O-105"}},
		{"id=O-103&category=a,b", []string{}},
		{"category=a,b,c&region=east&status=open", []string{"O-101", "O-105"}},
		{"category=a%2C+b&category=b&region=east,west&status=closed,open", []string{"O-101", "O-102", "O-104", "O-105"}},
		{"category=c&region=west&status=closed", []string{}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+exampleOrdersPath+"?"+tc.query, nil)
			rec := httptest.NewRecorder()
			new(Server).ServeHTTP(rec, req)
			var result struct {
				RequestID string
				Total     int
				Rows      []struct{ ID string }
			}
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.Rows == nil {
				t.Fatalf("expected an order array, got %d %s", rec.Code, rec.Body)
			}
			var ids []string
			for _, row := range result.Rows {
				ids = append(ids, row.ID)
			}
			if !slices.Equal(ids, tc.ids) || result.Total != len(tc.ids) {
				t.Fatalf("got IDs %v and total %d, want %v", ids, result.Total, tc.ids)
			}
			if result.RequestID == "" || result.RequestID != rec.Header().Get("X-Request-ID") {
				t.Fatal("missing or inconsistent request ID")
			}
		})
	}
}

// TestExampleOrdersInvalidRequests 确认错误请求能定位字段，并检查 GET 方法和本地部署边界。
func TestExampleOrdersInvalidRequests(t *testing.T) {
	base := "http://127.0.0.1" + exampleOrdersPath
	for _, tc := range []struct {
		method, url, publicHost string
		status                  int
		field                   string
	}{
		{http.MethodGet, base + "?category=a,,c", "", 400, "category"},
		{http.MethodGet, base + "?id=O-101%2CO-102", "", 400, "id"},
		{http.MethodGet, base + "?id=O-101&id=O-101", "", 400, "id"},
		{http.MethodGet, base + "?minAmount=80,120", "", 400, "minAmount"},
		{http.MethodGet, base + "?minAmount=80&minAmount=120", "", 400, "minAmount"},
		{http.MethodGet, base + "?minAmount=abc", "", 400, "minAmount"},
		{http.MethodGet, base + "?region=east%ZZ", "", 400, "query"},
		{http.MethodGet, base + "?categories=a,b", "", 400, "categories"},
		{http.MethodGet, base + "?category=" + strings.Repeat("a,", maxSearchListItems-1) + "b&category=c", "", 400, "category"},
		{http.MethodPost, base, "", 405, ""},
		{http.MethodGet, "https://rules.example.org" + exampleOrdersPath, "rules.example.org", 404, ""},
	} {
		req := httptest.NewRequest(tc.method, tc.url, nil)
		rec := httptest.NewRecorder()
		s := &Server{publicHost: tc.publicHost}
		s.ServeHTTP(rec, req)
		var result struct{ Error problem }
		if rec.Code != tc.status || json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.Error.Code == "" || result.Error.Field != tc.field {
			t.Errorf("%s %s: got %d %s", tc.method, tc.url, rec.Code, rec.Body)
		}
		if tc.status == http.StatusMethodNotAllowed && rec.Header().Get("Allow") != http.MethodGet {
			t.Errorf("expected Allow: GET, got %q", rec.Header().Get("Allow"))
		}
	}
}
