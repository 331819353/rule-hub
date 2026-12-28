package apiconnection

import (
	"errors"
	"net/url"
	"testing"
)

// TestAPIAddressUnrestricted 防止部署白名单被重新加入：任意 HTTPS 基址和不同源的令牌接口都应通过校验。
// 协议要求与请求路径核对仍须保留。测试不发起请求。
func TestAPIAddressUnrestricted(t *testing.T) {
	// 旧部署留下的变量不再有任何作用。
	t.Setenv("RULEHUB_HTTP_API_BASES", "https://only.example.invalid")
	p := NewTester(false)
	for _, base := range []string{"https://api.example.invalid/v1", "https://api.example.invalid:8443", "https://10.0.0.8/reports"} {
		cfg, err := p.Validate(Config{BaseURL: base, RecordsPath: "$"})
		if err != nil {
			t.Fatal(base, err)
		}
		inside, _ := url.Parse(cfg.BaseURL + "/rows")
		if err := p.checkTarget(cfg, inside); err != nil {
			t.Fatal(base, err)
		}
		// 上游返回的地址不能把凭据带往其他主机。
		outside, _ := url.Parse("https://other.example.invalid/rows")
		if err := p.checkTarget(cfg, outside); err == nil {
			t.Fatal("request escaped the base URL")
		}
	}
	token := Config{BaseURL: "https://api.example.invalid/v1", AuthType: "token",
		TokenEndpoint: TokenEndpoint{URL: "https://idp.example.invalid/token", Format: "form"}}
	if _, err := p.Validate(token); err != nil {
		t.Fatal("token endpoint on another origin rejected", err)
	}
	var validation *ValidationError
	if _, err := p.Validate(Config{BaseURL: "http://127.0.0.1/v1"}); !errors.As(err, &validation) || validation.Field != "/baseUrl" {
		t.Fatal("HTTP accepted outside local mode", err)
	}
	token.TokenEndpoint.URL = "http://127.0.0.1/token"
	if _, err := p.Validate(token); !errors.As(err, &validation) || validation.Field != "/tokenEndpoint/url" {
		t.Fatal("HTTP token endpoint accepted outside local mode", err)
	}
}
