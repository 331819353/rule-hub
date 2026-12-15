package apiconnection

import (
	"context"
	"errors"
	"testing"
)

// TestRestrictedAPI 不启动 HTTP 服务。空名单下必须在构造请求前拒绝测试和读取。
func TestRestrictedAPI(t *testing.T) {
	cfg := Config{BaseURL: "https://api.example.invalid/v1", AuthType: "none", RecordsPath: "$"}
	p, err := NewRestrictedTester(true, "")
	if err != nil || p.HasEndpoints() {
		t.Fatal("unexpected API permission")
	}
	p.client = nil
	var validation *ValidationError
	if err = p.Test(context.Background(), cfg, Credentials{}); !errors.As(err, &validation) || validation.Field != "/baseUrl" {
		t.Fatal(err)
	}
	p, err = NewRestrictedTester(true, "https://api.example.invalid:443/v1")
	if err != nil || !p.HasEndpoints() {
		t.Fatal(err)
	}
	if _, err = p.Validate(cfg); err != nil {
		t.Fatal(err)
	}
	cfg.BaseURL = "https://api.example.invalid/v2"
	if _, err = p.Validate(cfg); err == nil {
		t.Fatal("unauthorized path")
	}
	if _, err = NewRestrictedTester(true, "https://api.example.invalid?key=value"); err == nil {
		t.Fatal("unexpected query")
	}
}
