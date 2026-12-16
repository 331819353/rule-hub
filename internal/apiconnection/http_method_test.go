package apiconnection

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
)

// TestSourceAPIHTTPMethods 校验旧连接默认 GET、大小写兼容、正文形状与鉴权限制，不请求外部服务。
func TestSourceAPIHTTPMethods(t *testing.T) {
	const base = "https://reports.example.invalid/api"
	for input, want := range map[string]string{"": "GET", " get ": "GET", "PoSt": "POST"} {
		cfg, err := Normalize(Config{BaseURL: base, Method: input})
		if err != nil || cfg.Method != want {
			t.Fatalf("method %q => %q, %v", input, cfg.Method, err)
		}
	}
	for _, cfg := range []Config{{BaseURL: base, Method: "PUT"}, {BaseURL: base, Method: "POST", AuthType: "haier_iam"}} {
		_, err := Normalize(cfg)
		assertField(t, err, "/method")
	}
	assertField(t, ValidateCredentials(Config{BaseURL: base}, Credentials{RequestBody: "{}"}), "/requestBody")
	cfg := Config{BaseURL: base, Method: "POST"}
	for _, body := range []string{"{", "null", "true", "[]{}", "[" + strings.Repeat(" ", 65536) + "]"} {
		assertField(t, ValidateCredentials(cfg, Credentials{RequestBody: body}), "/requestBody")
	}
	assertField(t, ValidateCredentials(cfg, Credentials{RequestBody: "[]", Headers: map[string]string{"content-type": "text/plain"}}), "/headers")
	for _, value := range []string{"", "[]", `{"id":9223372036854775807}`} {
		credentials, err := NormalizeCredentials(cfg, Credentials{RequestBody: value})
		if err != nil || credentials.RequestBody != value {
			t.Fatal("POST payload changed")
		}
	}
}

// TestSourceAPISend 验证测试与正式读共用方法、请求体和查询参数，且失败的 POST 不会自动重放。
func TestSourceAPISend(t *testing.T) {
	const base = "https://reports.example.invalid/api"
	tester, err := NewRestrictedTester(false, base)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{BaseURL: base, Method: "post", AuthType: "standard", AuthPrefix: "Bearer", Options: Options{ResultPath: "orders"}}
	cred := Credentials{RequestBody: `{"amount":12345678901234567890}`, QueryParams: "region=private", Token: "sample"}
	if desc := tester.DescribeTestRequest(cfg, cred); desc != "POST "+base+"/orders（含 JSON 请求体）（带固定查询参数 region）" {
		t.Fatal("incorrect or unredacted request description")
	}
	calls := 0
	tester.client.Transport = apiTestTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Authorization") != "Bearer sample" ||
			r.URL.Path != "/api/orders" || r.URL.Query().Get("region") != "private" || r.Body == nil {
			t.Fatal("incomplete POST request")
		}
		data, err := io.ReadAll(r.Body)
		if err != nil || string(data) != cred.RequestBody {
			t.Fatal("wrong request body")
		}
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody}, nil
	})
	for _, call := range []func() error{
		func() error { return tester.Test(t.Context(), cfg, cred) },
		func() error {
			_, err := tester.DiscoverResult(t.Context(), cfg, cred, cfg.ResultEndpoint())
			return err
		},
		func() error { return tester.ScanResult(t.Context(), cfg, cred, cfg.ResultEndpoint(), nil) },
	} {
		calls = 0
		if status, ok := ResponseStatusCode(call()); !ok || status != 503 || calls != 1 {
			t.Fatal("POST was retried or the failure was masked")
		}
	}
}

// TestSourceAPIBaseURL 区分经授权的 HTTP 应答和网络失败，不转发业务信息或跟随重定向。
func TestSourceAPIBaseURL(t *testing.T) {
	const base = "https://reports.example.invalid/v1"
	tester, err := NewRestrictedTester(false, base)
	if err != nil {
		t.Fatal(err)
	}
	calls, status := 0, 0
	var transportErr error
	tester.client.Transport = apiTestTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != base || r.Method != "HEAD" || r.Body != nil || r.Header.Get("Authorization") != "" {
			t.Fatal("probe left the base URL or sent business inputs")
		}
		if _, ok := r.Context().Deadline(); !ok {
			t.Fatal("probe needs a deadline")
		}
		if transportErr != nil {
			return nil, transportErr
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Location": {"https://other.example.invalid/"}}, Body: http.NoBody}, nil
	})
	for _, input := range []string{base + "?key=value", base + "/other", "http://reports.example.invalid/v1", ""} {
		_, err := tester.CheckBaseURL(t.Context(), input)
		assertField(t, err, "/baseUrl")
	}
	if calls != 0 {
		t.Fatal("unapproved destination contacted")
	}
	for _, status = range []int{204, 302, 401, 403, 404, 405, 503} {
		calls = 0
		check, err := tester.CheckBaseURL(t.Context(), base)
		if err != nil || !check.Reachable || check.HTTPStatus != status || calls != 1 || check.Message == "" {
			t.Fatalf("HTTP %d response was misclassified: %+v, %v", status, check, err)
		}
	}
	for _, transportErr = range []error{context.DeadlineExceeded, &net.DNSError{Name: "private"}, errors.New("private")} {
		check, err := tester.CheckBaseURL(t.Context(), base)
		if err != nil || check.Reachable || check.HTTPStatus != 0 || check.Message == "" || strings.Contains(check.Message, "private") {
			t.Fatalf("unexpected failure details: %+v", check)
		}
	}
}
