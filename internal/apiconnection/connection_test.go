package apiconnection

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestNormalizeAndValidateCredentials(t *testing.T) {
	cfg, err := Normalize(Config{
		BaseURL: " HTTPS://SERVICE.EXAMPLE:443/analytics ", AuthType: "standard", AuthPrefix: " Bearer ",
		RecordsPath: " $.data.items ", Options: Options{TestPath: "records"},
	})
	if err != nil || !reflect.DeepEqual(cfg, Config{
		BaseURL: "https://service.example/analytics", Method: http.MethodGet, AuthType: "standard", AuthHeader: "Authorization", AuthPrefix: "Bearer",
		RecordsPath: "$.data.items", Options: Options{TestPath: "/records"},
	}) {
		t.Fatalf("Normalize = %+v, %v", cfg, err)
	}
	if err := ValidateCredentials(cfg, Credentials{Token: "sample", Headers: map[string]string{"X-Client-ID": "client"}}); err != nil {
		t.Fatal(err)
	}
	for _, headers := range []map[string]string{
		{"authorization": "conflict"},
		{"Host": "bad"},
		{"X-Forwarded-Host": "bad"},
		{"X-HTTP-Method-Override": "POST"},
		{"X-Duplicate": "a", "x-duplicate": "b"},
		{"X-Invalid": "a\r\nb"},
	} {
		assertField(t, ValidateCredentials(cfg, Credentials{Token: "sample", Headers: headers}), "/headers")
	}
	assertField(t, ValidateCredentials(cfg, Credentials{Token: "sample\n"}), "/token")
	assertField(t, ValidateCredentials(cfg, Credentials{}), "/token")
}

func TestNormalizeQueryParams(t *testing.T) {
	got, err := normalizeQueryParams("?tag=%FF&tag=a%2Bb&name=华东&empty=")
	if err != nil || got != "empty=&name=%E5%8D%8E%E4%B8%9C&tag=%FF&tag=a%2Bb" {
		t.Fatalf("encoded fixed query = %q, err = %v", got, err)
	}
	if again, err := normalizeQueryParams(got); err != nil || again != got {
		t.Fatalf("stored query changed on re-use: %q, %v", again, err)
	}
	for _, raw := range []string{"q=x#fragment", "q=%xx", "q=" + strings.Repeat("界", 2000)} {
		_, err := normalizeQueryParams(raw)
		assertField(t, err, "/queryParams")
	}
}

func TestHaierIAMConfiguration(t *testing.T) {
	cfg := Config{BaseURL: "https://service.example", Method: http.MethodGet, AuthType: "haier_iam"}
	for _, input := range []Config{
		cfg,
		{BaseURL: cfg.BaseURL, AuthType: cfg.AuthType, AuthHeader: "X-IAM-Token", AuthPrefix: "Bearer"},
	} {
		normalized, err := Normalize(input)
		if err != nil || !reflect.DeepEqual(normalized, cfg) {
			t.Fatalf("Normalize = %+v, %v", normalized, err)
		}
	}
	if err := ValidateCredentials(cfg, Credentials{Headers: map[string]string{"X-Client-ID": "client"}}); err != nil {
		t.Fatal(err)
	}
	assertField(t, ValidateCredentials(cfg, Credentials{Token: "sample"}), "/token")
	assertField(t, ValidateCredentials(cfg, Credentials{Headers: map[string]string{"authorization": "Bearer sample"}}), "/headers")
}

func TestHaierIAMRequiresCurrentUserAuthorization(t *testing.T) {
	var contacted atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		contacted.Store(true)
	}))
	defer server.Close()
	tester := NewTester(true)
	cfg := Config{BaseURL: server.URL, AuthType: "haier_iam"}
	err := tester.Test(t.Context(), cfg, Credentials{})
	if !errors.Is(err, ErrUserAuthorizationUnavailable) {
		t.Errorf("Test = %v, want %v", err, ErrUserAuthorizationUnavailable)
	}
	assertField(t, tester.Test(t.Context(), cfg, Credentials{Token: "sample"}), "/token")
	if contacted.Load() {
		t.Error("Haier IAM attempted a request without delegated user authorization")
	}
}

func TestRejectUnsafeTargetsAndPaths(t *testing.T) {
	for _, value := range []string{
		"http://service.example", "https://user:pass@service.example", "https://service.example:0",
		"https://service.example/a?token=sample", "https://service.example/a#b", "https://service.example/a/%2e%2e/b",
	} {
		_, err := Normalize(Config{BaseURL: value})
		assertField(t, err, "/baseUrl")
	}
	for _, value := range []string{"//other.example/a", "https://other.example/a", "../a", "/?token=sample", "%252e%252e/a"} {
		_, err := Normalize(Config{BaseURL: "https://service.example", Options: Options{TestPath: value}})
		assertField(t, err, "/options/testPath")
	}
	_, err := Normalize(Config{BaseURL: "https://service.example", RecordsPath: "$.items[0]"})
	assertField(t, err, "/recordsPath")
}

func TestConfiguredRemoteAPI(t *testing.T) {
	// Route the chosen business name to a TLS fixture without external DNS.
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "example.com:8443" || r.URL.Path != "/v1/items" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `[{"id":1}]`)
	}))
	defer upstream.Close()
	tester := NewTester(false)
	transport := tester.client.Transport.(*http.Transport)
	transport.TLSClientConfig.RootCAs = upstream.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "example.com:8443" {
			return nil, errors.New("unexpected business address")
		}
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, upstream.Listener.Addr().String())
	}
	cfg := Config{BaseURL: "https://example.com:8443/v1", Options: Options{TestPath: "items"}, RecordsPath: "$"}
	if err := tester.Test(t.Context(), cfg, Credentials{}); err != nil {
		t.Fatal(err)
	}
	var ids []string
	err := tester.ReadResult(t.Context(), cfg, Credentials{}, ResultEndpoint{Path: "items"}, func(row map[string]json.RawMessage) error {
		ids = append(ids, string(row["id"]))
		return nil
	})
	if err != nil || len(ids) != 1 || ids[0] != "1" {
		t.Fatalf("result ids = %v, error = %v", ids, err)
	}
}

func TestPublicAPIRequiresHTTPS(t *testing.T) {
	tester := NewTester(false)
	assertField(t, tester.Test(t.Context(), Config{BaseURL: "http://localhost"}, Credentials{}), "/baseUrl")
}

func TestProbe(t *testing.T) {
	var redirected atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/records":
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer sample" || r.Header.Get("X-Client-ID") != "client" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, `{"data":{"items":[{"id":1}]}}`)
		case "/api/key":
			if r.Header.Get("X-API-Key") != "sample" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(w, `[]`)
		case "/api/redirect":
			http.Redirect(w, r, "/leak", http.StatusTemporaryRedirect)
		case "/api/large":
			_, _ = io.WriteString(w, `["`+strings.Repeat("a", maxResponseSize)+`"]`)
		case "/api/unavailable":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, "sample")
		case "/leak":
			redirected.Store(true)
		}
	}))
	defer server.Close()
	tester := NewTester(true)
	base := Config{BaseURL: server.URL + "/api"}
	standard := base
	standard.AuthType, standard.AuthPrefix = "standard", "Bearer"
	standard.RecordsPath, standard.Options.TestPath = "$.data.items", "/records"
	if err := tester.Test(context.Background(), standard, Credentials{Token: "sample", Headers: map[string]string{"X-Client-ID": "client"}}); err != nil {
		t.Fatal(err)
	}
	key := base
	key.AuthType, key.AuthHeader, key.RecordsPath, key.Options.TestPath = "standard", "X-API-Key", "$", "key"
	if err := tester.Test(context.Background(), key, Credentials{Token: "sample"}); err != nil {
		t.Fatal(err)
	}

	for _, item := range []struct {
		path, records string
		want          error
	}{
		{"key", "$", ErrResponseStatus},
		{"redirect", "", ErrResponseStatus},
		{"unavailable", "", ErrResponseStatus},
		{"large", "$", ErrResponseTooLarge},
		{"", "$", ErrResponseInvalid},
		{"", "", nil},
	} {
		cfg := base
		cfg.RecordsPath, cfg.Options.TestPath = item.records, item.path
		if err := tester.Test(context.Background(), cfg, Credentials{}); !errors.Is(err, item.want) {
			t.Errorf("Test(%s, %s) = %v, want %v", item.path, item.records, err, item.want)
		}
	}
	if redirected.Load() {
		t.Fatal("followed a redirect")
	}
}

func assertField(t *testing.T, err error, field string) {
	t.Helper()
	var validation *ValidationError
	if !errors.As(err, &validation) || validation.Field != field {
		t.Errorf("expected error for %s, got %v", field, err)
	}
}

// TestConnectionTestSendsFixedQuery 確認連接測試把 Base URL、測試路徑與固定查詢參數組合為同一個請求，
// 且 DescribeTestRequest 描述的端點與實際請求一致，只列參數名稱而不洩漏取值。
func TestConnectionTestSendsFixedQuery(t *testing.T) {
	var requested atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested.Store(r.URL.String())
		if r.URL.Query().Get("year") != "2026" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"rows":[]}`))
	}))
	defer server.Close()
	tester := NewTester(true)
	cfg := Config{BaseURL: server.URL + "/api/orders", RecordsPath: "rows", Options: Options{TestPath: "daily"}}
	credentials := Credentials{QueryParams: "year=2026&api_key=secret"}
	if err := tester.Test(context.Background(), cfg, credentials); err != nil {
		t.Fatalf("Test() = %v", err)
	}
	if got, want := requested.Load(), "/api/orders/daily?api_key=secret&year=2026"; got != want {
		t.Errorf("requested %v, want %s", got, want)
	}
	err := tester.Test(context.Background(), cfg, Credentials{QueryParams: "year=2025"})
	if code, ok := ResponseStatusCode(err); !ok || code != http.StatusBadRequest {
		t.Errorf("Test(year=2025) = %v, want HTTP 400", err)
	}
	description := tester.DescribeTestRequest(cfg, credentials)
	if want := "GET " + server.URL + "/api/orders/daily（带固定查询参数 api_key、year）"; description != want {
		t.Errorf("DescribeTestRequest() = %q, want %q", description, want)
	}
	if strings.Contains(description, "secret") {
		t.Error("description exposes a query value")
	}
	if got := tester.DescribeTestRequest(cfg, Credentials{}); !strings.HasSuffix(got, "（未带固定查询参数）") {
		t.Errorf("DescribeTestRequest(no query) = %q", got)
	}
}
