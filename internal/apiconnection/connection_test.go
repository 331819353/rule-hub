package apiconnection

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestNormalizeAndValidateCredentials(t *testing.T) {
	cfg, err := Normalize(Config{
		BaseURL: " HTTPS://SERVICE.EXAMPLE:443/analytics ", AuthType: "standard", AuthPrefix: " Bearer ",
		RecordsPath: " $.data.items ", Options: Options{TestPath: "records"},
	})
	if err != nil || cfg != (Config{
		BaseURL: "https://service.example/analytics", AuthType: "standard", AuthHeader: "Authorization", AuthPrefix: "Bearer",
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

func TestHaierIAMConfiguration(t *testing.T) {
	cfg := Config{BaseURL: "https://service.example", AuthType: "haier_iam"}
	for _, input := range []Config{
		cfg,
		{BaseURL: cfg.BaseURL, AuthType: cfg.AuthType, AuthHeader: "X-IAM-Token", AuthPrefix: "Bearer"},
	} {
		normalized, err := Normalize(input)
		if err != nil || normalized != cfg {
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
	for _, origins := range []string{server.URL, ""} {
		tester, err := NewTester(origins)
		if err != nil {
			t.Fatal(err)
		}
		cfg := Config{BaseURL: server.URL, AuthType: "haier_iam"}
		err = tester.Test(context.Background(), cfg, Credentials{})
		if !errors.Is(err, ErrUserAuthorizationUnavailable) {
			t.Errorf("Test = %v, want %v", err, ErrUserAuthorizationUnavailable)
		}
		assertField(t, tester.Test(context.Background(), cfg, Credentials{Token: "sample"}), "/token")
	}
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

	tester, err := NewTester("https://service.example, http://localhost:1234/")
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"https://service.example:443/a", "http://localhost:1234/a"} {
		if _, err := tester.Validate(Config{BaseURL: value}); err != nil {
			t.Errorf("unexpected rejection of %s: %v", value, err)
		}
	}
	for _, value := range []string{"https://service.example:444/a", "http://127.0.0.1:1234", "https://localhost:1234/a"} {
		if _, err := tester.Validate(Config{BaseURL: value}); !errors.Is(err, ErrTargetNotApproved) {
			t.Errorf("Validate(%s) = %v", value, err)
		}
	}
	if _, err := NewTester("https://service.example/path"); err == nil {
		t.Error("allowed origin accepted with a path")
	}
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
	tester, err := NewTester(server.URL)
	if err != nil {
		t.Fatal(err)
	}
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
