package platform

import (
	"context"
	"encoding/json"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"rulehub/internal/apiconnection"
)

// demoRequest 使用真实路由和已有监听地址的上下文，不开启测试端口或额外数据服务。
func demoRequest(s *Server, method, path, payload string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1:8080"+httpDemoPrefix+path, strings.NewReader(payload))
	r.Header.Set("Content-Type", "application/json")
	r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{Port: 8080}))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

// TestHTTPDemoScope 正式构建和未授权路径始终不可见。授权的本机接口在查库前拒绝错误请求。
func TestHTTPDemoScope(t *testing.T) {
	prefix := "http://127.0.0.1:8080" + httpDemoPrefix
	tester, err := apiconnection.NewRestrictedTester(true, prefix+"orders,"+prefix+"store-sales,"+prefix+"product-ranking")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{apiTester: tester}
	for _, tc := range []struct {
		method, path, payload string
		status                int
	}{
		{"HEAD", "stores", "", 404},
		{"HEAD", "orders", "", 204},
		{"HEAD", "orders/other", "", 404},
		{"GET", "orders?after=-1", "", 400},
		{"GET", "orders?size=101", "", 400},
		{"GET", "orders?status=a&status=b", "", 400},
		{"POST", "orders", "{}", 405},
		{"POST", "store-sales", `{"startDate":"2026-10-01","endDate":"2026-09-30"}`, 400},
		{"POST", "product-ranking", `{"limit":5}`, 401},
	} {
		want := tc.status
		if !fixtureLoginEnabled {
			want = 404
		}
		if got := demoRequest(s, tc.method, tc.path, tc.payload).Code; got != want {
			t.Fatalf("%s %s: got %d, want %d", tc.method, tc.path, got, want)
		}
	}
}

// TestHTTPDemoRead 仅在已显式装载演示表的共享库上执行。用独立 SQL 核对四种读法，不持久化测试对象。
func TestHTTPDemoRead(t *testing.T) {
	if !fixtureLoginEnabled || os.Getenv("RULEHUB_VERIFY_HTTP_DEMO") != "1" {
		t.Skip("requires the local demo tables and testlogin build")
	}
	db := testSharedPostgres(t, "")
	prefix := "http://127.0.0.1:8080" + httpDemoPrefix
	tester, err := apiconnection.NewRestrictedTester(true, prefix+"stores,"+prefix+"orders,"+prefix+"store-sales")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{apiTester: tester, store: store{db}}
	var stores, orders, completed int
	var total float64
	if err := db.QueryRow(t.Context(), `SELECT count(DISTINCT store_id), count(*),
		count(*) FILTER (WHERE status='已完成'), sum(quantity*unit_price) FILTER (WHERE status='已完成')
		FROM rulehub_http_demo_orders`).Scan(&stores, &orders, &completed, &total); err != nil {
		t.Fatal(err)
	}
	read := func(method, path, payload string, out any) {
		t.Helper()
		w := demoRequest(s, method, path, payload)
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), out) != nil {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
	}
	var list []body
	read("GET", "stores", "", &list)
	if len(list) != stores || stores < 2 {
		t.Fatal("incomplete store list")
	}
	var batch struct {
		Data struct{ Records []struct{ OrderID int } }
		Page struct{ Next *int }
	}
	count, cursor := 0, 0
	for {
		read("GET", "orders?size=12&after="+strconv.Itoa(cursor), "", &batch)
		for _, row := range batch.Data.Records {
			if row.OrderID <= cursor {
				t.Fatal("cursor ordering")
			}
			cursor = row.OrderID
			count++
		}
		if batch.Page.Next == nil {
			break
		}
		if *batch.Page.Next != cursor || len(batch.Data.Records) != 12 || count >= orders {
			t.Fatal("non-advancing cursor")
		}
	}
	if count != orders {
		t.Fatal("incomplete order scan")
	}
	var n int
	var amount float64
	for page := 1; page <= (stores+1)/2; page++ {
		var result struct {
			Result struct {
				Total int
				Items []struct {
					OrderCount int
					Sales      float64
				}
			}
		}
		read("POST", "store-sales?page="+strconv.Itoa(page)+"&size=2", `{"startDate":"2026-10-01","endDate":"2026-11-30"}`, &result)
		if result.Result.Total != stores {
			t.Fatal("inconsistent sales total")
		}
		for _, row := range result.Result.Items {
			n += row.OrderCount
			amount += row.Sales
		}
	}
	if n != completed || math.Abs(amount-total) > 0.001 {
		t.Fatalf("sales mismatch: %d, %.2f", n, amount)
	}
	// 只验证排行 SQL。鉴权在路由测试和本机已加密保存的连接上单独核对。
	rq := &request{w: httptest.NewRecorder(), r: httptest.NewRequest("POST", "/", strings.NewReader(`{"limit":5}`))}
	rq.r.Header.Set("Content-Type", "application/json")
	data, err := s.demoRanking(t.Context(), rq, nil)
	var ranking struct{ Rows []body }
	if err != nil || json.Unmarshal(data, &ranking) != nil || len(ranking.Rows) != 5 {
		t.Fatal("ranked products", err)
	}
	t.Logf("stores=%d orders=%d completed=%d sales=%.2f ranking=%d", stores, orders, n, amount, len(ranking.Rows))
}
