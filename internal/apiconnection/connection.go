package apiconnection

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

const (
	// dialTimeout bounds only the TCP/TLS handshake, so an unreachable host
	// fails fast without waiting on business logic.
	dialTimeout = 5 * time.Second
	// responseTimeout bounds the whole request. Business interfaces in this
	// deployment compute aggregates server-side and answer in 1-15 seconds, so a
	// handshake-sized budget made healthy interfaces look unreachable.
	responseTimeout = 60 * time.Second
	maxResponseSize = 1 << 20
)

var (
	ErrConnectionFailed             = errors.New("API connection failed")
	ErrResponseStatus               = errors.New("API returned an unsuccessful status")
	ErrResponseInvalid              = errors.New("API response does not contain the configured record array")
	ErrResponseTooLarge             = errors.New("API response exceeds the connection test size limit")
	ErrUserAuthorizationUnavailable = errors.New("current-user Haier IAM authorization is unavailable")
)

// resultHTTPStatus retains retry information without exposing the endpoint or credentials.
type resultHTTPStatus struct {
	code       int
	retryAfter string
}

// Error and Unwrap preserve the public error classification used by connection tests.
func (e *resultHTTPStatus) Error() string { return ErrResponseStatus.Error() }
func (e *resultHTTPStatus) Unwrap() error { return ErrResponseStatus }

// ResponseStatusCode reports the HTTP status an interface answered a result
// read with, so callers can tell a rejected request, a rate limit and a server
// fault apart. It reports false for every other failure.
func ResponseStatusCode(err error) (int, bool) {
	var status *resultHTTPStatus
	if errors.As(err, &status) {
		return status.code, true
	}
	return 0, false
}

// ResponseError carries the upstream service's error description when a JSON
// response does not contain the configured record array.
type ResponseError struct {
	Message string
}

// Error and Unwrap keep ResponseError compatible with ErrResponseInvalid checks.
func (e *ResponseError) Error() string { return "API response error: " + e.Message }
func (e *ResponseError) Unwrap() error { return ErrResponseInvalid }

type Config struct {
	BaseURL     string   `json:"baseUrl"`
	Method      string   `json:"method,omitempty"`
	AuthType    string   `json:"authType"`
	AuthHeader  string   `json:"authHeader,omitempty"`
	AuthPrefix  string   `json:"authPrefix,omitempty"`
	RecordsPath string   `json:"recordsPath,omitempty"`
	QueryInputs []string `json:"queryInputs,omitempty"`
	Options     Options  `json:"options,omitzero"`
}

type Options struct {
	Pagination      Pagination `json:"pagination,omitzero"`
	TestPath        string     `json:"testPath,omitempty"`
	ResultPath      string     `json:"resultPath,omitempty"`
	NextCursorPath  string     `json:"nextCursorPath,omitempty"`
	CursorParameter string     `json:"cursorParameter,omitempty"`
}

type Credentials struct {
	Token       string            `json:"token,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	QueryParams string            `json:"queryParams,omitempty"`
	RequestBody string            `json:"requestBody,omitempty"`
}

type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

func invalid(field, message string) error {
	return &ValidationError{Field: field, Message: message}
}

// RequestMethod 为尚未保存过请求方式的旧连接提供 GET 默认值，详情和实际调用共用。
func (cfg Config) RequestMethod() string {
	if cfg.Method == "" {
		return http.MethodGet
	}
	return cfg.Method
}

// Normalize 规范化基址、请求方式、鉴权及分页配置。只允许查询型接口，IAM 仍使用账号信息 GET。
func Normalize(cfg Config) (Config, error) {
	base, err := parseBaseURL(strings.TrimSpace(cfg.BaseURL))
	if err != nil {
		return Config{}, err
	}
	cfg.BaseURL = base.String()
	cfg.Method = strings.ToUpper(strings.TrimSpace(cfg.Method))
	cfg.Method = cfg.RequestMethod()
	if cfg.Method != http.MethodGet && cfg.Method != http.MethodPost {
		return Config{}, invalid("/method", "请求方式仅支持 GET 或 POST")
	}
	cfg.Options.TestPath, err = normalizeTestPath(cfg.Options.TestPath)
	if err != nil {
		return Config{}, err
	}
	cfg.RecordsPath = strings.TrimSpace(cfg.RecordsPath)
	if !validRecordsPath(cfg.RecordsPath) {
		return Config{}, invalid("/recordsPath", "记录路径须使用点分隔的字段名，根数组使用 $")
	}
	cfg.AuthType = strings.TrimSpace(cfg.AuthType)
	switch cfg.AuthType {
	case "", "none":
		cfg.AuthType, cfg.AuthHeader, cfg.AuthPrefix = "none", "", ""
	case "haier_iam":
		if cfg.Method != http.MethodGet {
			return Config{}, invalid("/method", "海尔 IAM 账号信息接口仅支持 GET")
		}
		cfg.AuthHeader, cfg.AuthPrefix = "", ""
	case "standard":
		cfg.AuthHeader = strings.TrimSpace(cfg.AuthHeader)
		if cfg.AuthHeader == "" {
			cfg.AuthHeader = "Authorization"
		}
		if !validHeaderName(cfg.AuthHeader) {
			return Config{}, invalid("/authHeader", "请输入可用的鉴权请求头名称")
		}
		cfg.AuthHeader = http.CanonicalHeaderKey(cfg.AuthHeader)
		cfg.AuthPrefix = strings.TrimSpace(cfg.AuthPrefix)
		if !validHeaderValue(cfg.AuthPrefix, 128) {
			return Config{}, invalid("/authPrefix", "鉴权前缀格式无效")
		}
	default:
		return Config{}, invalid("/authType", "请选择支持的鉴权类型")
	}
	// 自动登记和读取共用同一套路径与游标校验。留空的记录路径在首个响应中识别。
	if cfg.AuthType == "haier_iam" && (cfg.Options.Pagination != (Pagination{}) || cfg.Options.ResultPath != "" || cfg.Options.NextCursorPath != "" || cfg.Options.CursorParameter != "") {
		return Config{}, invalid("/options", "海尔 IAM 仅支持当前用户测试连接，不能配置后台取数或分页")
	}
	endpoint, err := normalizeResultEndpoint(cfg, cfg.ResultEndpoint(), true)
	if err != nil {
		var validation *ValidationError
		if errors.As(err, &validation) {
			field := strings.Replace(validation.Field, "/api/", "/options/", 1)
			if field == "/options/path" {
				field = "/options/resultPath"
			}
			return Config{}, invalid(field, validation.Message)
		}
		return Config{}, err
	}
	cfg.Options.ResultPath = endpoint.Path
	cfg.Options.NextCursorPath = endpoint.NextCursorPath
	cfg.Options.CursorParameter = endpoint.CursorParameter
	if err := validateQueryInputs(cfg); err != nil {
		return Config{}, err
	}
	if len(cfg.QueryInputs) == 0 {
		cfg.QueryInputs = nil
	}
	return cfg, nil
}

func ValidateCredentials(cfg Config, credentials Credentials) error {
	_, err := NormalizeCredentials(cfg, credentials)
	return err
}

func NormalizeCredentials(cfg Config, credentials Credentials) (Credentials, error) {
	return normalizeCredentials(cfg, credentials, nil)
}

func normalizeCredentials(cfg Config, credentials Credentials, inputs map[string]any) (Credentials, error) {
	// 保留原始 JSON 的数字精度和字段顺序。请求体只进入加密凭据，不进入连接摘要。
	credentials.RequestBody = strings.TrimSpace(credentials.RequestBody)
	if body := credentials.RequestBody; body != "" {
		if cfg.Method != http.MethodPost || cfg.AuthType == "haier_iam" {
			return Credentials{}, invalid("/requestBody", "只有 POST 请求可以配置请求体")
		}
		if len(body) > 64<<10 {
			return Credentials{}, invalid("/requestBody", "JSON 请求体不能超过 64 KiB")
		}
		if (body[0] != '{' && body[0] != '[') || !json.Valid([]byte(body)) {
			return Credentials{}, invalid("/requestBody", "请求体须为有效的 JSON 对象或数组")
		}
		if strings.EqualFold(cfg.AuthHeader, "Content-Type") {
			return Credentials{}, invalid("/authHeader", "JSON 请求体的 Content-Type 不能用作鉴权请求头")
		}
	}
	query, err := normalizeQueryParams(credentials.QueryParams)
	if err != nil {
		return Credentials{}, err
	}
	paths, err := bindablePaths(cfg, query, inputs)
	if err != nil {
		return Credentials{}, err
	}
	credentials.QueryParams, err = resolveQueryInputs(paths, query, inputs)
	if err != nil {
		return Credentials{}, err
	}
	token := credentials.Token
	switch {
	case cfg.AuthType == "none" && token != "":
		return Credentials{}, invalid("/token", "请先选择适用的鉴权类型")
	case cfg.AuthType == "haier_iam" && token != "":
		return Credentials{}, invalid("/token", "海尔 IAM 使用当前登录用户授权")
	case cfg.AuthType == "haier_iam" && credentials.QueryParams != "":
		return Credentials{}, invalid("/queryParams", "海尔 IAM 账号信息接口使用固定地址，请清空查询参数")
	case cfg.AuthType == "standard" && (token == "" || strings.TrimSpace(token) != token || !validHeaderValue(token, 4096)):
		return Credentials{}, invalid("/token", "请输入有效的令牌或 API Key")
	}
	if len(credentials.Headers) > 32 {
		return Credentials{}, invalid("/headers", "公共请求头最多可配置 32 项")
	}
	names := map[string]bool{}
	totalSize := 0
	for name, value := range credentials.Headers {
		canonical := http.CanonicalHeaderKey(name)
		if !validHeaderName(name) || !validHeaderValue(value, 4096) || names[canonical] || canonical == cfg.AuthHeader {
			return Credentials{}, invalid("/headers", "公共请求头格式无效、名称重复或与鉴权请求头冲突")
		}
		if cfg.AuthType == "haier_iam" && canonical == "Authorization" {
			return Credentials{}, invalid("/headers", "海尔 IAM 的 Authorization 请求头由当前登录用户授权提供")
		}
		if credentials.RequestBody != "" && canonical == "Content-Type" {
			media, _, err := mime.ParseMediaType(value)
			if err != nil || media != "application/json" && !strings.HasSuffix(media, "+json") {
				return Credentials{}, invalid("/headers", "JSON 请求体请使用 application/json 或省略 Content-Type")
			}
		}
		names[canonical] = true
		totalSize += len(name) + len(value)
	}
	if totalSize > 16<<10 {
		return Credentials{}, invalid("/headers", "公共请求头的总大小不可超过 16 KiB")
	}
	return credentials, nil
}

// Keep query values URL-encoded for storage and transport.
func normalizeQueryParams(raw string) (string, error) {
	raw = strings.TrimPrefix(strings.TrimSpace(raw), "?")
	const maxSize = 16 << 10
	if len(raw) > maxSize {
		return "", invalid("/queryParams", "固定查询参数最多可配置 16 KiB")
	}
	values, err := url.ParseQuery(raw)
	if err != nil || values.Has("") || strings.ContainsRune(raw, '#') || strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return "", invalid("/queryParams", "请填写有效的查询参数，如 region=east&year=2026")
	}
	query := values.Encode()
	if len(query) > maxSize {
		return "", invalid("/queryParams", "固定查询参数编码后不能超过 16 KiB")
	}
	return query, nil
}

func validHeaderName(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	for _, char := range name {
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", char) {
			continue
		}
		return false
	}
	name = strings.ToLower(name)
	switch name {
	case "host", "connection", "content-length", "expect", "forwarded", "keep-alive", "te", "trailer", "transfer-encoding", "upgrade",
		"x-http-method", "x-http-method-override", "x-method-override", "x-original-host", "x-original-method", "x-original-uri",
		"x-original-url", "x-rewrite-uri", "x-rewrite-url":
		return false
	}
	return !strings.HasPrefix(name, "proxy-") && !strings.HasPrefix(name, "x-forwarded-")
}

func validHeaderValue(value string, limit int) bool {
	return len(value) <= limit && strings.IndexFunc(value, unicode.IsControl) < 0
}

func parseBaseURL(value string) (*url.URL, error) {
	invalidURL := invalid("/baseUrl", "请输入有效的 Base URL，凭据请在鉴权配置中填写，地址不能包含 URL 片段")
	if len(value) > 2048 || strings.ContainsAny(value, "?#") {
		return nil, invalidURL
	}
	endpoint, err := url.Parse(value)
	if err != nil || endpoint.Host == "" || endpoint.User != nil || (endpoint.Scheme != "https" && endpoint.Scheme != "http") ||
		strings.HasSuffix(endpoint.Host, ":") || !validURLPath(endpoint.Path) {
		return nil, invalidURL
	}
	host := normalizedHost(endpoint.Hostname())
	if host == "" {
		return nil, invalidURL
	}
	port := endpoint.Port()
	if port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return nil, invalidURL
		}
		port = strconv.Itoa(number)
	}
	if endpoint.Scheme == "http" && !isLoopback(host) {
		return nil, invalid("/baseUrl", "非环回地址的 API 连接须使用 HTTPS")
	}
	if endpoint.Scheme == "https" && port == "443" || endpoint.Scheme == "http" && port == "80" {
		port = ""
	}
	endpoint.Host = host
	if port != "" {
		endpoint.Host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		endpoint.Host = "[" + host + "]"
	}
	endpoint.RawPath = ""
	return endpoint, nil
}

func normalizedHost(host string) string {
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() == "" {
			return addr.Unmap().String()
		}
		return ""
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if len(host) > 253 {
		return ""
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return ""
		}
		for _, char := range label {
			if char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || char == '-' {
				continue
			}
			return ""
		}
	}
	return host
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

func normalizeTestPath(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	u, err := url.Parse(value)
	if err != nil || len(value) > 1024 || strings.ContainsAny(value, "?#") || u.IsAbs() || u.Host != "" || !validURLPath(u.Path) {
		return "", invalid("/options/testPath", "测试路径须为 Base URL 下的相对路径，查询串请填入固定查询参数")
	}
	u.Path = "/" + strings.TrimPrefix(u.Path, "/")
	u.RawPath = ""
	return u.EscapedPath(), nil
}

func validURLPath(path string) bool {
	if strings.ContainsAny(path, "\\%?#") || strings.Contains(path, "//") || strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return false
	}
	for part := range strings.SplitSeq(path, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

func validRecordsPath(path string) bool {
	if path == "" || path == "$" {
		return true
	}
	if len(path) > 256 || strings.Count(path, ".") > 16 {
		return false
	}
	for part := range strings.SplitSeq(strings.TrimPrefix(path, "$."), ".") {
		if part == "" || strings.ContainsAny(part, "$[]") || strings.IndexFunc(part, unicode.IsControl) >= 0 {
			return false
		}
	}
	return true
}

// NewRestrictedTester 保留 HTTP API 完整连接能力，只有部署端明确指定的基址可以发出请求。
// 空名单不授权任何端点，错误配置直接阻止启动，不接受通配模式。
func NewRestrictedTester(localMode bool, bases string) (*Tester, error) {
	p := NewTester(localMode)
	p.approved = make(map[string]bool)
	for _, entry := range strings.Split(bases, ",") {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		base, err := parseBaseURL(strings.TrimSpace(entry))
		if err != nil || strings.Contains(base.Host, "*") {
			return nil, errors.New("invalid RULEHUB_HTTP_API_BASES")
		}
		p.approved[base.String()] = true
	}
	return p, nil
}

// HasEndpoints 仅暴露是否存在可用基址，避免把地址或凭据交给无关用户。
func (p *Tester) HasEndpoints() bool { return p != nil && (p.approved == nil || len(p.approved) > 0) }

type Tester struct {
	approved  map[string]bool
	client    *http.Client
	localMode bool
}

func NewTester(localMode bool) *Tester {
	localDialer := net.Dialer{Timeout: dialTimeout}
	// Check the address chosen by DNS at dial time. Business services may
	// use private network addresses, but never link-local or unspecified ones.
	remoteDialer := net.Dialer{Timeout: dialTimeout, Control: func(_, address string, _ syscall.RawConn) error {
		endpoint, err := netip.ParseAddrPort(address)
		if err != nil || !endpoint.Addr().Unmap().IsGlobalUnicast() {
			return ErrConnectionFailed
		}
		return nil
	}}
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(address)
				if err != nil {
					return nil, err
				}
				if !isLoopback(host) {
					return remoteDialer.DialContext(ctx, network, address)
				}
				if host != "localhost" {
					return localDialer.DialContext(ctx, network, address)
				}
				conn, err := localDialer.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
				if err == nil || ctx.Err() != nil {
					return conn, err
				}
				return localDialer.DialContext(ctx, network, net.JoinHostPort("::1", port))
			},
			TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
			ForceAttemptHTTP2:      true,
			DisableKeepAlives:      true,
			MaxResponseHeaderBytes: 64 << 10,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &Tester{client: client, localMode: localMode}
}

func (p *Tester) Validate(cfg Config) (Config, error) {
	cfg, err := Normalize(cfg)
	if err != nil {
		return Config{}, err
	}
	if p == nil || p.approved != nil && !p.approved[cfg.BaseURL] {
		return Config{}, invalid("/baseUrl", "此 HTTP API 基址尚未授权，未发出请求。请联系管理员开通。")
	}
	if !p.localMode && cfg.AuthType != "haier_iam" && strings.HasPrefix(cfg.BaseURL, "http://") {
		return Config{}, invalid("/baseUrl", "企业入口下的 API 连接须使用 HTTPS")
	}
	return cfg, nil
}

// testPath 允许单独指定探测请求。没有测试路径时，与自动登记使用同一个取数端点。
func (cfg Config) testPath() string {
	if cfg.Options.TestPath != "" {
		return cfg.Options.TestPath
	}
	return cfg.Options.ResultPath
}

func endpointURL(baseURL, relativePath, query string) (*url.URL, error) {
	target, err := url.Parse(baseURL)
	if err != nil {
		return nil, err
	}
	if relativePath != "" {
		path, err := url.PathUnescape(relativePath)
		if err != nil {
			return nil, err
		}
		target.Path = strings.TrimSuffix(target.Path, "/") + path
		target.RawPath = ""
	}
	target.RawQuery = query
	return target, nil
}

// DescribeTestRequest 说明连接测试实际发出的请求，让用户确认 Base URL、测试路径与
// 固定查询参数确已组合进同一个请求。实现上沿用 Test 的规范化与 endpointURL，
// 保证描述与真实请求一致；只列出查询参数名称而不列出取值，因为固定查询参数存放于
// 加密凭据中，可能含有 API Key 等敏感值。配置无效时返回空字符串，由校验错误另行提示。
func (p *Tester) DescribeTestRequest(cfg Config, credentials Credentials) string {
	cfg, err := p.Validate(cfg)
	if err != nil || cfg.AuthType == "haier_iam" {
		return ""
	}
	credentials, err = NormalizeCredentials(cfg, credentials)
	if err != nil {
		return ""
	}
	target, err := endpointURL(cfg.BaseURL, cfg.testPath(), "")
	if err != nil {
		return ""
	}
	description := cfg.Method + " " + target.String()
	if credentials.RequestBody != "" {
		description += "（含 JSON 请求体）"
	}
	query, _ := url.ParseQuery(credentials.QueryParams) // 已在 NormalizeCredentials 中校验。
	if len(query) == 0 {
		return description + "（未带固定查询参数）"
	}
	names := make([]string, 0, len(query))
	for name := range query {
		names = append(names, name)
	}
	slices.Sort(names)
	return description + "（带固定查询参数 " + strings.Join(names, "、") + "）"
}

func (p *Tester) Test(ctx context.Context, cfg Config, credentials Credentials) error {
	cfg, err := p.Validate(cfg)
	if err != nil {
		return err
	}
	credentials, err = NormalizeCredentials(cfg, credentials)
	if err != nil {
		return err
	}
	if cfg.AuthType == "haier_iam" {
		return ErrUserAuthorizationUnavailable
	}
	target, err := endpointURL(cfg.BaseURL, cfg.testPath(), credentials.QueryParams)
	if err != nil {
		return err
	}
	limit := int64(maxResponseSize)
	// 业务地址试连使用与正式读取相同的起始位置和单页限额。独立探测地址维持原有配置。
	if cfg.Options.TestPath == "" {
		var state pageState
		if err = state.setup(cfg.ResultEndpoint(), target); err != nil {
			return err
		}
		if cfg.Options.Pagination != (Pagination{}) || cfg.Options.NextCursorPath != "" {
			limit = maxResultBytes
		}
	}
	ctx, cancel := context.WithTimeout(ctx, responseTimeout)
	defer cancel()
	resp, err := p.send(ctx, cfg, credentials, target)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if cfg.RecordsPath != "" {
		data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if int64(len(data)) > limit {
			return ErrResponseTooLarge
		}
		if err != nil || !hasRecordArray(data, cfg.RecordsPath) {
			if err == nil {
				if message := apiErrorMessage(data); message != "" {
					return &ResponseError{Message: message}
				}
			}
			return ErrResponseInvalid
		}
	}
	return nil
}

// send 统一构造测试、同步和取数请求。每页使用新的正文读取器，分页与统一参数仍通过 URL 传递。
func (p *Tester) send(ctx context.Context, cfg Config, credentials Credentials, target *url.URL) (*http.Response, error) {
	// 发送前再次校验基址及相对路径，覆盖连接测试、接口发现、分页与正式查询。
	if p == nil || p.approved != nil {
		checked, err := p.Validate(cfg)
		if err != nil {
			return nil, err
		}
		base, err := url.Parse(checked.BaseURL)
		if err != nil || target == nil || target.User != nil || target.Scheme != base.Scheme || target.Host != base.Host || !validURLPath(target.Path) ||
			target.Path != base.Path && !strings.HasPrefix(target.Path, strings.TrimSuffix(base.Path, "/")+"/") {
			return nil, ErrConnectionFailed
		}
	}
	var body io.Reader
	if cfg.Method == http.MethodPost && credentials.RequestBody != "" {
		body = strings.NewReader(credentials.RequestBody)
	}
	req, err := http.NewRequestWithContext(ctx, cfg.Method, target.String(), body)
	if err != nil {
		return nil, ErrConnectionFailed
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for name, value := range credentials.Headers {
		req.Header.Set(name, value)
	}
	if credentials.Token != "" {
		value := credentials.Token
		if cfg.AuthPrefix != "" {
			value = cfg.AuthPrefix + " " + value
		}
		req.Header.Set(cfg.AuthHeader, value)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrConnectionFailed
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		resp.Body.Close()
		return nil, &resultHTTPStatus{code: resp.StatusCode, retryAfter: resp.Header.Get("Retry-After")}
	}
	return resp, nil
}

func hasRecordArray(data []byte, path string) bool {
	if !json.Valid(data) {
		return false
	}
	value := resultPath(data, path)
	return bytes.HasPrefix(bytes.TrimSpace(value), []byte("["))
}

func resultPath(data json.RawMessage, path string) json.RawMessage {
	if path != "$" {
		for part := range strings.SplitSeq(strings.TrimPrefix(path, "$."), ".") {
			var object map[string]json.RawMessage
			if err := json.Unmarshal(data, &object); err != nil {
				return nil
			}
			data = object[part]
		}
	}
	return data
}
