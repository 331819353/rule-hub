package apiconnection

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// readAll 以完整扫描读取记录，返回记录列表，便于断言字段取值。
func readAll(t *testing.T, tester *Tester, cfg Config, credentials Credentials, endpoint ResultEndpoint) []map[string]json.RawMessage {
	t.Helper()
	var rows []map[string]json.RawMessage
	err := tester.ScanResult(context.Background(), cfg, credentials, endpoint, func(row map[string]json.RawMessage) error {
		rows = append(rows, row)
		return nil
	})
	if err != nil {
		t.Fatalf("ScanResult: %v", err)
	}
	return rows
}

// field 读取记录中的字符串或数字字段，统一转成字符串比较。
func field(row map[string]json.RawMessage, name string) string {
	var text string
	if json.Unmarshal(row[name], &text) == nil {
		return text
	}
	return string(row[name])
}

// TestAuthenticationVariants 覆盖查询参数与 Cookie 中的 API Key、HTTP Basic，以及动态令牌的缓存与 401 重取。
func TestAuthenticationVariants(t *testing.T) {
	var tokenRequests, revoked atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ok := func() { _, _ = io.WriteString(w, `[{"id":1}]`) }
		switch r.URL.Path {
		case "/api/query":
			if r.URL.Query().Get("api_key") == "k1" && r.URL.Query().Get("region") == "east" {
				ok()
				return
			}
		case "/api/cookie":
			if c, err := r.Cookie("api_key"); err == nil && c.Value == "k1" {
				ok()
				return
			}
		case "/api/basic":
			if user, pass, found := r.BasicAuth(); found && user == "demo" && pass == "secret" {
				ok()
				return
			}
		case "/api/oauth/token":
			_ = r.ParseForm()
			if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" ||
				r.PostForm.Get("client_secret") != "s1" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"error":"invalid_client","error_description":"bad secret"}`)
				return
			}
			n := tokenRequests.Add(1)
			_, _ = io.WriteString(w, `{"access_token":"tok`+string(rune('0'+n))+`","expires_in":3600}`)
			return
		case "/api/login":
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "sess1", Path: "/"})
			_, _ = io.WriteString(w, `{"ok":true}`)
			return
		case "/api/secure":
			auth := r.Header.Get("Authorization")
			// 第一枚令牌在 revoked 置位后失效，验证 401 时会重取令牌。
			if auth == "Bearer tok2" || auth == "Bearer tok1" && revoked.Load() == 0 {
				ok()
				return
			}
		case "/api/session":
			if c, err := r.Cookie("session"); err == nil && c.Value == "sess1" {
				ok()
				return
			}
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	tester := NewTester(true)
	base := Config{BaseURL: server.URL + "/api", RecordsPath: "$"}

	query := base
	query.AuthType, query.AuthIn, query.AuthHeader, query.Options.ResultPath = "standard", "query", "api_key", "/query"
	if rows := readAll(t, tester, query, Credentials{Token: "k1", QueryParams: "region=east"}, query.ResultEndpoint()); len(rows) != 1 {
		t.Fatalf("query api key rows = %d", len(rows))
	}
	if _, err := NormalizeCredentials(query, Credentials{Token: "k1", QueryParams: "api_key=x"}); err == nil {
		t.Fatal("fixed query must not repeat the API key parameter")
	}

	cookie := base
	cookie.AuthType, cookie.AuthIn, cookie.AuthHeader, cookie.Options.ResultPath = "standard", "cookie", "api_key", "/cookie"
	if rows := readAll(t, tester, cookie, Credentials{Token: "k1"}, cookie.ResultEndpoint()); len(rows) != 1 {
		t.Fatalf("cookie api key rows = %d", len(rows))
	}

	basic := base
	basic.AuthType, basic.AuthUsername, basic.Options.ResultPath = "basic", "demo", "/basic"
	if rows := readAll(t, tester, basic, Credentials{Token: "secret"}, basic.ResultEndpoint()); len(rows) != 1 {
		t.Fatalf("basic rows = %d", len(rows))
	}
	if _, err := Normalize(Config{BaseURL: base.BaseURL, AuthType: "basic", AuthUsername: "a:b"}); err == nil {
		t.Fatal("basic username with colon must be rejected")
	}

	oauth := base
	oauth.AuthType, oauth.AuthPrefix, oauth.Options.ResultPath = "token", "Bearer", "/secure"
	oauth.TokenEndpoint = TokenEndpoint{URL: server.URL + "/api/oauth/token"}
	secret := Credentials{Token: "grant_type=client_credentials&client_id=c1&client_secret=s1"}
	for range 2 {
		readAll(t, tester, oauth, secret, oauth.ResultEndpoint())
	}
	if tokenRequests.Load() != 1 {
		t.Fatalf("token requests = %d, want cached token", tokenRequests.Load())
	}
	revoked.Store(1)
	readAll(t, tester, oauth, secret, oauth.ResultEndpoint())
	if tokenRequests.Load() != 2 {
		t.Fatalf("token requests after 401 = %d, want refresh", tokenRequests.Load())
	}
	err := tester.Test(context.Background(), oauth, Credentials{Token: "grant_type=client_credentials&client_secret=bad"})
	if err == nil || !strings.Contains(err.Error(), "bad secret") {
		t.Fatalf("token endpoint error = %v, want upstream description", err)
	}

	session := base
	session.AuthType, session.Options.ResultPath = "token", "/session"
	session.TokenEndpoint = TokenEndpoint{URL: server.URL + "/api/login", Format: "json", From: "cookie"}
	if rows := readAll(t, tester, session, Credentials{Token: `{"username":"alice"}`}, session.ResultEndpoint()); len(rows) != 1 {
		t.Fatalf("cookie session rows = %d", len(rows))
	}

	foreign := oauth
	foreign.TokenEndpoint.URL = "https://idp.example.com/token"
	restricted, err := NewRestrictedTester(true, base.BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restricted.Validate(foreign); err == nil {
		t.Fatal("token endpoint on another origin must be approved explicitly")
	}
}

// TestResponseFormats 覆盖 CSV、NDJSON、SSE、多条与单条 XML（含 SOAP 命名空间）的记录转换与位置识别。
func TestResponseFormats(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := map[string][2]string{
			"/api/csv":    {"text/csv", "\ufeffid,name,price\n1,Laptop,38900.0\n2,\"Mouse, wireless\",\n"},
			"/api/ndjson": {"application/x-ndjson", `{"line":1,"record":{"id":1}}` + "\n\n" + `{"line":2,"record":{"id":2}}` + "\n"},
			"/api/sse":    {"text/event-stream", "event: product\ndata: {\"id\":1}\n\ndata: {\"id\":2}\n\ndata: [DONE]\n\n"},
			"/api/xml":    {"application/xml", `<?xml version="1.0" encoding="utf-8"?><Products count="2"><Product id="1"><name>A</name></Product><Product id="2"><name>B</name></Product></Products>`},
			"/api/one":    {"text/xml", `<Products><Product id="7"><name>Only</name></Product></Products>`},
			"/api/soap":   {"text/xml; charset=utf-8", `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><m:GetProductResponse xmlns:m="urn:x"><Product><Id>1</Id><Name>A</Name></Product></m:GetProductResponse></soap:Body></soap:Envelope>`},
		}[r.URL.Path]
		w.Header().Set("Content-Type", body[0])
		_, _ = io.WriteString(w, body[1])
	}))
	defer server.Close()
	tester := NewTester(true)
	for _, item := range []struct {
		path, records, field, first string
		rows                        int
	}{
		{"/csv", "", "name", "Laptop", 2},
		{"/ndjson", "", "record.id", "1", 2},
		{"/sse", "", "id", "1", 2},
		{"/xml", "", "name", "A", 2},
		{"/one", "", "name", "Only", 1},
		{"/soap", "", "Name", "A", 1},
		{"/xml", "Products.Product", "id", "1", 2},
	} {
		cfg := Config{BaseURL: server.URL + "/api", RecordsPath: item.records}
		cfg.Options.ResultPath = item.path
		result, err := tester.DiscoverResult(context.Background(), cfg, Credentials{}, cfg.ResultEndpoint())
		if err != nil {
			t.Fatalf("%s discover: %v", item.path, err)
		}
		if result.RowCount != item.rows {
			t.Fatalf("%s rows = %d, want %d", item.path, result.RowCount, item.rows)
		}
		cfg.RecordsPath = result.RecordsPath
		rows := readAll(t, tester, cfg, Credentials{}, cfg.ResultEndpoint())
		if got := field(rows[0], item.field); got != item.first {
			t.Fatalf("%s %s = %q, want %q (records %s)", item.path, item.field, got, item.first, result.RecordsPath)
		}
		if err := tester.Test(context.Background(), cfg, Credentials{}); err != nil {
			t.Fatalf("%s test: %v", item.path, err)
		}
	}
	csv := Config{BaseURL: server.URL + "/api", RecordsPath: "$"}
	csv.Options.ResultPath = "/csv"
	rows := readAll(t, tester, csv, Credentials{}, csv.ResultEndpoint())
	if string(rows[1]["price"]) != "null" || field(rows[1], "name") != "Mouse, wireless" {
		t.Fatalf("csv quoting or empty cell = %s / %s", rows[1]["name"], rows[1]["price"])
	}
}

// TestPathParametersRequestBodiesAndRedirects 覆盖路径参数、表单与 XML 请求体、同源重定向和 problem+json 错误说明。
func TestPathParametersRequestBodiesAndRedirects(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/orgs/org-acme/members":
			if r.URL.Query().Has("org_id") || r.URL.Query().Get("role") != "admin" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, `{"members":[{"id":"mem-001"}]}`)
		case r.URL.Path == "/api/orgs/org-nova/members":
			_, _ = io.WriteString(w, `{"members":[{"id":"mem-101"},{"id":"mem-102"}]}`)
		case r.URL.Path == "/api/form":
			_ = r.ParseForm()
			if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.PostForm.Get("name") != "Alice" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, `[{"name":"Alice"}]`)
		case r.URL.Path == "/api/soap":
			data, _ := io.ReadAll(r.Body)
			if !strings.HasPrefix(r.Header.Get("Content-Type"), "text/xml") || !strings.Contains(string(data), "<ProductId>1</ProductId>") {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/xml")
			_, _ = io.WriteString(w, `<Envelope><Body><Product><Id>1</Id></Product></Body></Envelope>`)
		case r.URL.Path == "/api/redirect":
			http.Redirect(w, r, "/api/target", http.StatusFound)
		case r.URL.Path == "/api/target":
			_, _ = io.WriteString(w, `[{"id":1}]`)
		case r.URL.Path == "/api/problem":
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"type":"about:blank","title":"Quota Exceeded","status":409}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	tester := NewTester(true)
	base := Config{BaseURL: server.URL + "/api"}

	members := base
	members.Options.ResultPath, members.RecordsPath = "orgs/{org_id}/members", "members"
	normalized, err := Normalize(members)
	if err != nil || normalized.Options.ResultPath != "/orgs/{org_id}/members" {
		t.Fatalf("path template = %q, %v", normalized.Options.ResultPath, err)
	}
	fixed := Credentials{QueryParams: "org_id=org-acme&role=admin"}
	if rows := readAll(t, tester, members, fixed, members.ResultEndpoint()); field(rows[0], "id") != "mem-001" {
		t.Fatalf("default path parameter rows = %v", rows)
	}
	bound := members.ResultEndpoint()
	bound.InputValues = map[string]any{"/org_id": "org-nova"}
	if rows := readAll(t, tester, members, fixed, bound); len(rows) != 2 {
		t.Fatalf("bound path parameter rows = %d", len(rows))
	}
	if description := tester.DescribeTestRequest(members, fixed); !strings.Contains(description, "/orgs/org-acme/members") || strings.Contains(description, "org_id") {
		t.Fatalf("description = %q", description)
	}
	if _, err := NormalizeCredentials(members, Credentials{QueryParams: "role=admin"}); err == nil {
		t.Fatal("path parameter without default must be rejected")
	}
	if _, _, err := expandPathParameters("/orgs/{org_id}", "org_id=..%2Fadmin"); err == nil {
		t.Fatal("path parameter must not contain a slash")
	}

	form := base
	form.Method, form.BodyFormat, form.RecordsPath, form.Options.ResultPath = "POST", "form", "$", "/form"
	if rows := readAll(t, tester, form, Credentials{RequestBody: "name=Alice&tags=a&tags=b"}, form.ResultEndpoint()); len(rows) != 1 {
		t.Fatalf("form rows = %d", len(rows))
	}
	soap := base
	soap.Method, soap.BodyFormat, soap.Options.ResultPath = "POST", "xml", "/soap"
	envelope := `<?xml version="1.0"?><Envelope><Body><GetProduct><ProductId>1</ProductId></GetProduct></Body></Envelope>`
	result, err := tester.DiscoverResult(context.Background(), soap, Credentials{RequestBody: envelope}, soap.ResultEndpoint())
	if err != nil || result.RowCount != 1 || result.RecordsPath != "Envelope.Body.Product" {
		t.Fatalf("soap discover = %+v, %v", result, err)
	}
	if _, err := NormalizeCredentials(soap, Credentials{RequestBody: "<a><b></a>"}); err == nil {
		t.Fatal("malformed XML body must be rejected")
	}

	redirect := base
	redirect.RecordsPath, redirect.Options.ResultPath = "$", "/redirect"
	if rows := readAll(t, tester, redirect, Credentials{}, redirect.ResultEndpoint()); len(rows) != 1 {
		t.Fatalf("redirect rows = %d", len(rows))
	}

	problem := base
	problem.RecordsPath, problem.Options.ResultPath = "$", "/problem"
	err = tester.ScanResult(context.Background(), problem, Credentials{}, problem.ResultEndpoint(), func(map[string]json.RawMessage) error { return nil })
	if code, _ := ResponseStatusCode(err); code != http.StatusConflict || ResponseStatusMessage(err) != "Quota Exceeded" || !errors.Is(err, ErrResponseStatus) {
		t.Fatalf("problem detail = %v (%q)", err, ResponseStatusMessage(err))
	}
}

// TestSingleObjectRecord 验证记录路径指向单个对象时按一条记录读取，带错误说明的对象仍报错。
func TestSingleObjectRecord(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/member" {
			_, _ = io.WriteString(w, `{"id":"mem-001","profile":{"name":"Alice"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"error":"member not found"}`)
	}))
	defer server.Close()
	tester := NewTester(true)
	cfg := Config{BaseURL: server.URL + "/api", RecordsPath: "$"}
	cfg.Options.ResultPath = "/member"
	rows := readAll(t, tester, cfg, Credentials{}, cfg.ResultEndpoint())
	if len(rows) != 1 || field(rows[0], "profile.name") != "Alice" {
		t.Fatalf("single object rows = %v", rows)
	}
	if err := tester.Test(context.Background(), cfg, Credentials{}); err != nil {
		t.Fatal(err)
	}
	cfg.Options.ResultPath = "/missing"
	var responseError *ResponseError
	if err := tester.ScanResult(context.Background(), cfg, Credentials{}, cfg.ResultEndpoint(), func(map[string]json.RawMessage) error { return nil }); !errors.As(err, &responseError) {
		t.Fatalf("error object = %v, want ResponseError", err)
	}
}
