package apiconnection

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 鉴权类型：
//   - none：不鉴权。
//   - standard：静态令牌或 API Key，按 AuthIn 放在请求头、查询参数或 Cookie 中。
//   - basic：HTTP Basic，用户名保存在连接配置中，密码作为凭据加密保存。
//   - token：动态令牌。先请求令牌接口（OAuth2 client_credentials、账号密码登录换 JWT、
//     Cookie 登录等），再把取得的令牌放进业务请求；令牌按有效期缓存，遇到 401 自动重取一次。
//   - haier_iam：沿用当前登录用户授权。
const (
	authInHeader = "header"
	authInQuery  = "query"
	authInCookie = "cookie"

	tokenFromBody   = "body"
	tokenFromCookie = "cookie"

	maxTokenRequestSize = 16 << 10
	maxTokenResponse    = 64 << 10
	defaultTokenTTL     = 10 * time.Minute
	maxTokenTTL         = 24 * time.Hour
	tokenExpirySkew     = 30 * time.Second
)

var (
	// ErrTokenUnavailable 表示令牌接口未返回可用令牌，不回显令牌接口响应。
	ErrTokenUnavailable = errors.New("API token endpoint did not return a usable token")
	cookieNamePattern   = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,128}$")
)

// TokenEndpoint 描述动态令牌的获取方式。令牌请求内容（client_secret、账号密码等）
// 属于凭据，保存在 Credentials.Token 中加密存储，不出现在本结构里。
type TokenEndpoint struct {
	// URL 为令牌接口的完整地址，须与 Base URL 同源，或本身已列入授权基址。
	URL string `json:"url,omitempty"`
	// Method 为 POST（默认）或 GET。GET 时令牌请求内容作为查询串发送。
	Method string `json:"method,omitempty"`
	// Format 为令牌请求内容的格式：form（默认，OAuth2 标准）或 json。
	Format string `json:"format,omitempty"`
	// From 指定令牌来源：body（默认，从 JSON 响应读取）或 cookie（转发登录返回的 Set-Cookie）。
	From string `json:"from,omitempty"`
	// Field 为 JSON 响应中令牌所在的点分路径，默认 access_token。
	Field string `json:"field,omitempty"`
	// ExpiresField 为有效秒数所在的点分路径，默认 expires_in；缺失时按 10 分钟缓存。
	ExpiresField string `json:"expiresField,omitempty"`
}

// normalizeAuth 规范化各鉴权类型专属的配置，清除不适用于当前类型的字段。
func normalizeAuth(cfg Config) (Config, error) {
	if cfg.AuthType != "standard" {
		cfg.AuthIn = ""
	}
	if cfg.AuthType != "basic" {
		cfg.AuthUsername = ""
	}
	if cfg.AuthType != "token" {
		cfg.TokenEndpoint = TokenEndpoint{}
	}
	switch cfg.AuthType {
	case "standard":
		cfg.AuthIn = strings.ToLower(strings.TrimSpace(cfg.AuthIn))
		if cfg.AuthIn == authInHeader {
			cfg.AuthIn = ""
		}
		switch cfg.AuthIn {
		case "":
			return normalizeAuthHeader(cfg)
		case authInQuery:
			cfg.AuthHeader = strings.TrimSpace(cfg.AuthHeader)
			if !cursorParameterName.MatchString(cfg.AuthHeader) {
				return Config{}, invalid("/authHeader", "请填写 API Key 所在的查询参数名，例如 api_key")
			}
		case authInCookie:
			cfg.AuthHeader = strings.TrimSpace(cfg.AuthHeader)
			if !cookieNamePattern.MatchString(cfg.AuthHeader) {
				return Config{}, invalid("/authHeader", "请填写 API Key 所在的 Cookie 名称，例如 api_key")
			}
		default:
			return Config{}, invalid("/authIn", "API Key 位置仅支持请求头、查询参数或 Cookie")
		}
		cfg.AuthPrefix = strings.TrimSpace(cfg.AuthPrefix)
		if !validHeaderValue(cfg.AuthPrefix, 128) || strings.ContainsAny(cfg.AuthPrefix, ";,") {
			return Config{}, invalid("/authPrefix", "鉴权前缀格式无效")
		}
	case "basic":
		cfg.AuthHeader, cfg.AuthPrefix = "", ""
		cfg.AuthUsername = strings.TrimSpace(cfg.AuthUsername)
		if cfg.AuthUsername == "" || strings.Contains(cfg.AuthUsername, ":") || !validHeaderValue(cfg.AuthUsername, 256) {
			return Config{}, invalid("/authUsername", "请填写用户名，不能包含冒号")
		}
	case "token":
		var err error
		if cfg.TokenEndpoint, err = normalizeTokenEndpoint(cfg.TokenEndpoint); err != nil {
			return Config{}, err
		}
		if cfg.TokenEndpoint.From == tokenFromCookie {
			cfg.AuthHeader, cfg.AuthPrefix = "", ""
			return cfg, nil
		}
		return normalizeAuthHeader(cfg)
	}
	return cfg, nil
}

// normalizeAuthHeader 校验放在请求头中的令牌名称与前缀，缺省使用 Authorization。
func normalizeAuthHeader(cfg Config) (Config, error) {
	cfg.AuthHeader = strings.TrimSpace(cfg.AuthHeader)
	if cfg.AuthHeader == "" {
		cfg.AuthHeader = "Authorization"
	}
	if !validHeaderName(cfg.AuthHeader) || strings.EqualFold(cfg.AuthHeader, "Cookie") {
		return Config{}, invalid("/authHeader", "请输入可用的鉴权请求头名称")
	}
	cfg.AuthHeader = http.CanonicalHeaderKey(cfg.AuthHeader)
	cfg.AuthPrefix = strings.TrimSpace(cfg.AuthPrefix)
	if !validHeaderValue(cfg.AuthPrefix, 128) {
		return Config{}, invalid("/authPrefix", "鉴权前缀格式无效")
	}
	return cfg, nil
}

// normalizeTokenEndpoint 校验令牌接口地址和取值方式。地址是否获授权在 Validate 中检查。
func normalizeTokenEndpoint(t TokenEndpoint) (TokenEndpoint, error) {
	address, err := parseBaseURL(strings.TrimSpace(t.URL))
	if err != nil {
		return TokenEndpoint{}, invalid("/tokenEndpoint/url", "请填写令牌接口的完整地址，例如 https://api.example.com/oauth/token")
	}
	t.URL = address.String()
	t.Method = strings.ToUpper(strings.TrimSpace(t.Method))
	if t.Method == "" {
		t.Method = http.MethodPost
	}
	if t.Method != http.MethodPost && t.Method != http.MethodGet {
		return TokenEndpoint{}, invalid("/tokenEndpoint/method", "令牌接口仅支持 GET 或 POST")
	}
	t.Format = strings.ToLower(strings.TrimSpace(t.Format))
	if t.Format == "" {
		t.Format = "form"
	}
	if t.Format != "form" && t.Format != "json" {
		return TokenEndpoint{}, invalid("/tokenEndpoint/format", "令牌请求内容仅支持表单或 JSON")
	}
	if t.Method == http.MethodGet && t.Format == "json" {
		return TokenEndpoint{}, invalid("/tokenEndpoint/format", "GET 令牌请求以查询串发送，请选择表单格式")
	}
	t.From = strings.ToLower(strings.TrimSpace(t.From))
	if t.From == "" {
		t.From = tokenFromBody
	}
	if t.From != tokenFromBody && t.From != tokenFromCookie {
		return TokenEndpoint{}, invalid("/tokenEndpoint/from", "令牌来源仅支持响应 JSON 或 Set-Cookie")
	}
	t.Field = strings.TrimSpace(t.Field)
	t.ExpiresField = strings.TrimSpace(t.ExpiresField)
	if t.From == tokenFromCookie {
		t.Field, t.ExpiresField = "", ""
		return t, nil
	}
	if t.Field == "" {
		t.Field = "access_token"
	}
	if t.ExpiresField == "" {
		t.ExpiresField = "expires_in"
	}
	if t.Field == "$" || !validRecordsPath(t.Field) {
		return TokenEndpoint{}, invalid("/tokenEndpoint/field", "令牌字段须为点分路径，例如 access_token 或 data.token")
	}
	if t.ExpiresField == "$" || !validRecordsPath(t.ExpiresField) {
		return TokenEndpoint{}, invalid("/tokenEndpoint/expiresField", "有效期字段须为点分路径，例如 expires_in")
	}
	return t, nil
}

// validateAuthCredentials 按鉴权类型检查凭据。token 类型的凭据是令牌请求内容。
func validateAuthCredentials(cfg Config, credentials Credentials) error {
	token := credentials.Token
	switch cfg.AuthType {
	case "none":
		if token != "" {
			return invalid("/token", "请先选择适用的鉴权类型")
		}
	case "haier_iam":
		if token != "" {
			return invalid("/token", "海尔 IAM 使用当前登录用户授权")
		}
	case "standard":
		if token == "" || strings.TrimSpace(token) != token || !validHeaderValue(token, 4096) ||
			cfg.AuthIn == authInCookie && strings.ContainsAny(token, ";, \"") {
			return invalid("/token", "请输入有效的令牌或 API Key")
		}
	case "basic":
		if token == "" || !validHeaderValue(token, 1024) {
			return invalid("/token", "请输入密码")
		}
	case "token":
		body := strings.TrimSpace(token)
		if body == "" || len(body) > maxTokenRequestSize {
			return invalid("/token", "请填写令牌请求内容，最多 16 KiB")
		}
		if cfg.TokenEndpoint.Format == "json" {
			if body[0] != '{' || !json.Valid([]byte(body)) {
				return invalid("/token", "令牌请求内容须为 JSON 对象，例如 {\"username\":\"…\",\"password\":\"…\"}")
			}
		} else if values, err := url.ParseQuery(body); err != nil || len(values) == 0 || values.Has("") {
			return invalid("/token", "令牌请求内容须为表单，例如 grant_type=client_credentials&client_id=…&client_secret=…")
		}
	}
	return nil
}

// tokenEndpointAllowed 要求令牌接口与 Base URL 同源，或本身就是已授权的基址，
// 避免令牌请求中的密钥被发往未经授权的主机。
func (p *Tester) tokenEndpointAllowed(cfg Config) bool {
	address, err := url.Parse(cfg.TokenEndpoint.URL)
	if err != nil {
		return false
	}
	base, err := url.Parse(cfg.BaseURL)
	if err != nil {
		return false
	}
	if address.Scheme == base.Scheme && address.Host == base.Host {
		return true
	}
	return p.approved == nil || p.approved[address.String()]
}

// cachedToken 是一次令牌请求的结果：请求头令牌或需转发的 Cookie。
type cachedToken struct {
	value   string
	cookies string
	expires time.Time
}

// tokenCache 按连接配置与凭据摘要缓存令牌，只存在于当前进程内存中。
type tokenCache struct {
	mu      sync.Mutex
	entries map[[32]byte]cachedToken
}

// tokenKey 以基址、令牌接口配置与令牌请求内容的摘要区分不同连接，不保存原文。
func tokenKey(cfg Config, credentials Credentials) [32]byte {
	endpoint, _ := json.Marshal(cfg.TokenEndpoint)
	return sha256.Sum256([]byte(cfg.BaseURL + "\x00" + string(endpoint) + "\x00" + credentials.Token))
}

// accessToken 返回仍在有效期内的缓存令牌，否则请求令牌接口。refresh 为 true 时丢弃缓存。
func (p *Tester) accessToken(ctx context.Context, cfg Config, credentials Credentials, refresh bool) (cachedToken, error) {
	key := tokenKey(cfg, credentials)
	p.tokens.mu.Lock()
	if p.tokens.entries == nil {
		p.tokens.entries = map[[32]byte]cachedToken{}
	}
	entry, ok := p.tokens.entries[key]
	if refresh {
		delete(p.tokens.entries, key)
		ok = false
	}
	p.tokens.mu.Unlock()
	if ok && time.Now().Before(entry.expires) {
		return entry, nil
	}
	entry, err := p.requestToken(ctx, cfg, credentials)
	if err != nil {
		return cachedToken{}, err
	}
	p.tokens.mu.Lock()
	p.tokens.entries[key] = entry
	p.tokens.mu.Unlock()
	return entry, nil
}

// requestToken 请求令牌接口。只跟随响应中的令牌字段或 Set-Cookie，不跟随重定向。
func (p *Tester) requestToken(ctx context.Context, cfg Config, credentials Credentials) (cachedToken, error) {
	endpoint := cfg.TokenEndpoint
	if !p.tokenEndpointAllowed(cfg) {
		return cachedToken{}, invalid("/tokenEndpoint/url", "令牌接口须与 Base URL 同源，或已列入授权基址")
	}
	target, err := url.Parse(endpoint.URL)
	if err != nil {
		return cachedToken{}, ErrConnectionFailed
	}
	content := strings.TrimSpace(credentials.Token)
	var body io.Reader
	if endpoint.Method == http.MethodGet {
		target.RawQuery = content
	} else {
		body = strings.NewReader(content)
	}
	req, err := http.NewRequestWithContext(ctx, endpoint.Method, target.String(), body)
	if err != nil {
		return cachedToken{}, ErrConnectionFailed
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		if endpoint.Format == "json" {
			req.Header.Set("Content-Type", "application/json")
		} else {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
	}
	resp, err := p.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return cachedToken{}, ctx.Err()
		}
		return cachedToken{}, ErrConnectionFailed
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponse+1))
	if err != nil || len(data) > maxTokenResponse {
		return cachedToken{}, ErrTokenUnavailable
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if message := apiErrorMessage(data); message != "" {
			return cachedToken{}, &ResponseError{Message: "令牌接口：" + message}
		}
		return cachedToken{}, &resultHTTPStatus{code: resp.StatusCode, retryAfter: resp.Header.Get("Retry-After")}
	}
	entry := cachedToken{expires: time.Now().Add(defaultTokenTTL)}
	if endpoint.From == tokenFromCookie {
		var pairs []string
		for _, cookie := range resp.Cookies() {
			if cookie.Value != "" && cookie.MaxAge >= 0 {
				pairs = append(pairs, cookie.Name+"="+cookie.Value)
			}
			if !cookie.Expires.IsZero() && cookie.Expires.Before(entry.expires) && cookie.Expires.After(time.Now()) {
				entry.expires = cookie.Expires
			}
		}
		if len(pairs) == 0 {
			return cachedToken{}, ErrTokenUnavailable
		}
		entry.cookies = strings.Join(pairs, "; ")
		return entry, nil
	}
	if !json.Valid(data) {
		return cachedToken{}, ErrTokenUnavailable
	}
	var token string
	if json.Unmarshal(resultPath(data, endpoint.Field), &token) != nil || token == "" || !validHeaderValue(token, 8192) {
		if message := apiErrorMessage(data); message != "" {
			return cachedToken{}, &ResponseError{Message: "令牌接口：" + message}
		}
		return cachedToken{}, ErrTokenUnavailable
	}
	entry.value = token
	if raw := bytes.TrimSpace(resultPath(data, endpoint.ExpiresField)); len(raw) > 0 {
		var seconds json.Number
		if json.Unmarshal(raw, &seconds) != nil {
			var text string
			if json.Unmarshal(raw, &text) == nil {
				seconds = json.Number(text)
			}
		}
		if n, err := strconv.ParseInt(seconds.String(), 10, 64); err == nil && n > 0 {
			ttl := min(time.Duration(n)*time.Second, maxTokenTTL)
			if ttl > 2*tokenExpirySkew {
				ttl -= tokenExpirySkew
			}
			entry.expires = time.Now().Add(ttl)
		}
	}
	return entry, nil
}

// applyAuth 把凭据或令牌写入业务请求。查询参数与 Cookie 方式只在发送时追加，不进入分页状态与请求描述。
func applyAuth(req *http.Request, cfg Config, credentials Credentials, token cachedToken) {
	addCookie := func(pair string) {
		if existing := req.Header.Get("Cookie"); existing != "" {
			pair = existing + "; " + pair
		}
		req.Header.Set("Cookie", pair)
	}
	withPrefix := func(value string) string {
		if cfg.AuthPrefix != "" {
			return cfg.AuthPrefix + " " + value
		}
		return value
	}
	switch cfg.AuthType {
	case "standard":
		switch cfg.AuthIn {
		case authInQuery:
			query := req.URL.Query()
			query.Set(cfg.AuthHeader, withPrefix(credentials.Token))
			req.URL.RawQuery = query.Encode()
		case authInCookie:
			addCookie(cfg.AuthHeader + "=" + withPrefix(credentials.Token))
		default:
			req.Header.Set(cfg.AuthHeader, withPrefix(credentials.Token))
		}
	case "basic":
		req.SetBasicAuth(cfg.AuthUsername, credentials.Token)
	case "token":
		if token.cookies != "" {
			addCookie(token.cookies)
		} else if token.value != "" {
			req.Header.Set(cfg.AuthHeader, withPrefix(token.value))
		}
	}
}
