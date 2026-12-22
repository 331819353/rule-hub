package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/apiconnection"
)

func (p sourceInput) apiFieldsProvided() bool {
	return p.BaseURL != nil || p.Method != nil || p.RequestBody != nil || p.AuthType != nil || p.AuthHeader != nil || p.AuthPrefix != nil ||
		p.Token != nil || p.RecordsPath != nil || p.Headers != nil || p.QueryParams != nil || p.QueryInputs != nil || p.QueryInputFormats != nil || p.Options != nil ||
		p.AuthIn != nil || p.AuthUsername != nil || p.TokenEndpoint != nil || p.BodyFormat != nil
}

func (p sourceInput) apiSettings(settings apiconnection.Config) (apiconnection.Config, *string, error) {
	if p.databaseFieldsProvided() {
		return settings, nil, invalid("接口数据源使用接口连接配置", "/connectorType")
	}
	if settings.AuthType == "haier_iam" {
		settings.AuthHeader, settings.AuthPrefix = "", ""
	}
	previousURL := settings.BaseURL
	settings.BaseURL = fieldValue(p.BaseURL, settings.BaseURL)
	settings.Method = fieldValue(p.Method, settings.Method)
	// Keep query values in encrypted storage even when supplied as part of a full URL.
	rawQuery := p.QueryParams
	if base, query, found := strings.Cut(settings.BaseURL, "?"); found {
		if strings.ContainsRune(settings.BaseURL, '#') {
			return settings, nil, invalid("Base URL 不能包含 URL 片段", "/baseUrl")
		}
		if rawQuery != nil {
			return settings, nil, invalid("请在完整 URL 或固定查询参数中填写一次参数", "/queryParams")
		}
		settings.BaseURL, rawQuery = base, &query
	}
	settings.AuthType = fieldValue(p.AuthType, settings.AuthType)
	settings.QueryInputs = fieldValue(p.QueryInputs, settings.QueryInputs)
	if settings.BaseURL != previousURL || strings.TrimSpace(settings.AuthType) == "haier_iam" {
		settings.QueryInputFormats = nil
	}
	settings.QueryInputFormats = fieldValue(p.QueryInputFormats, settings.QueryInputFormats)
	if strings.TrimSpace(settings.AuthType) == "haier_iam" {
		if p.QueryInputs == nil {
			settings.QueryInputs = nil
		}
		switch {
		case strings.TrimSpace(fieldValue(p.AuthHeader, "")) != "":
			return settings, nil, invalid("海尔 IAM 鉴权请求头由用户授权接入处理", "/authHeader")
		case strings.TrimSpace(fieldValue(p.AuthPrefix, "")) != "":
			return settings, nil, invalid("海尔 IAM 鉴权前缀由用户授权接入处理", "/authPrefix")
		}
	}
	settings.AuthHeader = fieldValue(p.AuthHeader, settings.AuthHeader)
	settings.AuthPrefix = fieldValue(p.AuthPrefix, settings.AuthPrefix)
	settings.AuthIn = fieldValue(p.AuthIn, settings.AuthIn)
	settings.AuthUsername = fieldValue(p.AuthUsername, settings.AuthUsername)
	settings.TokenEndpoint = fieldValue(p.TokenEndpoint, settings.TokenEndpoint)
	settings.BodyFormat = fieldValue(p.BodyFormat, settings.BodyFormat)
	settings.RecordsPath = fieldValue(p.RecordsPath, settings.RecordsPath)
	settings.Options = fieldValue(p.Options, settings.Options)
	settings, err := apiconnection.Normalize(settings)
	return settings, rawQuery, apiValidationProblem(err)
}

func apiValidationProblem(err error) error {
	var validation *apiconnection.ValidationError
	if errors.As(err, &validation) {
		return invalid(validation.Message, validation.Field)
	}
	return err
}

func (s *Server) putAPICredentials(rq *request, registration *sourceRegistration, credentials apiconnection.Credentials) error {
	secret, err := json.Marshal(credentials)
	if err != nil {
		return err
	}
	if err := s.credentials.put(rq.r.Context(), rq.tx, rq.tenant.ID, registration.ID, string(secret)); err != nil {
		return err
	}
	registration.TokenConfigured = credentials.Token != ""
	registration.HeadersConfigured = len(credentials.Headers) > 0
	registration.QueryParamsConfigured = credentials.QueryParams != ""
	registration.RequestBodyConfigured = credentials.RequestBody != ""
	return nil
}

func (s *Server) getAPICredentials(rq *request, id string) (apiconnection.Credentials, error) {
	var credentials apiconnection.Credentials
	secret, err := s.credentials.get(rq.r.Context(), rq.tx, rq.tenant.ID, id)
	if err != nil || json.Unmarshal([]byte(secret), &credentials) != nil {
		return apiconnection.Credentials{}, issue(409, "CONFIGURATION_UNAVAILABLE", "已保存的接口凭据不可用，请重新填写此连接使用的鉴权、公共请求头、固定查询参数和请求体", "")
	}
	return credentials, nil
}

// testAPIBaseURL 只接受基址，沿用新增连接的权限和 CSRF 校验。结果不覆盖数据源的业务测试记录。
func (s *Server) testAPIBaseURL(rq *request) (any, int, error) {
	if err := sourceWritePermission(rq); err != nil {
		return nil, 0, err
	}
	var input struct {
		BaseURL string `json:"baseUrl"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	check, err := s.apiTester.CheckBaseURL(rq.r.Context(), input.BaseURL)
	return check, http.StatusOK, apiValidationProblem(err)
}

// requireAPIBaseURL 在持久化新地址前验证服务器可达，避免跳过表单测试后保存无法连接的地址。
// IAM 有独立的固定账号接口和用户授权流程，无需对它另外发起匿名请求。
func (s *Server) requireAPIBaseURL(rq *request, settings apiconnection.Config) error {
	if settings.AuthType == "haier_iam" {
		return nil
	}
	check, err := s.apiTester.CheckBaseURL(rq.r.Context(), settings.BaseURL)
	if err != nil {
		return apiValidationProblem(err)
	}
	if !check.Reachable {
		return issue(http.StatusServiceUnavailable, "SOURCE_UNAVAILABLE", check.Message, "/baseUrl")
	}
	return nil
}

// resolveAPICredentials 供草稿试连和实际保存共用。只在同一基址复用缺省字段，切回 GET 会移除原正文。
func (s *Server) resolveAPICredentials(rq *request, registration sourceRegistration, settings apiconnection.Config, input sourceInput, query *string) (apiconnection.Credentials, bool, error) {
	previous := *registration.API
	sameTarget := settings.BaseURL == previous.BaseURL
	// 只有鉴权类型不变时沿用已保存的令牌、密码或令牌请求内容；动态令牌还要求令牌接口不变，
	// 以免已保存的密钥被发往新的地址。
	keepToken := sameTarget && previous.AuthType == settings.AuthType && input.Token == nil && registration.TokenConfigured &&
		(settings.AuthType == "standard" || settings.AuthType == "basic" ||
			settings.AuthType == "token" && previous.TokenEndpoint.URL == settings.TokenEndpoint.URL && previous.TokenEndpoint.Format == settings.TokenEndpoint.Format)
	keepHeaders := sameTarget && input.Headers == nil && registration.HeadersConfigured
	keepQuery := sameTarget && settings.AuthType != "haier_iam" && query == nil && registration.QueryParamsConfigured
	keepBody := sameTarget && previous.RequestMethod() == http.MethodPost && settings.Method == http.MethodPost &&
		input.RequestBody == nil && registration.RequestBodyConfigured
	var credentials apiconnection.Credentials
	var err error
	if keepToken || keepHeaders || keepQuery || keepBody {
		credentials, err = s.getAPICredentials(rq, registration.ID)
		if err != nil {
			return apiconnection.Credentials{}, false, err
		}
	}
	if !keepToken {
		credentials.Token = fieldValue(input.Token, "")
	}
	if !keepHeaders {
		credentials.Headers = fieldValue(input.Headers, nil)
	}
	if !keepQuery {
		credentials.QueryParams = fieldValue(query, "")
	}
	if !keepBody {
		credentials.RequestBody = fieldValue(input.RequestBody, "")
	}
	var retained []string
	if sameTarget && query == nil {
		retained = previous.QueryInputs
	}
	credentials, err = apiconnection.NormalizeSourceCredentials(settings, credentials, retained)
	if err != nil {
		return apiconnection.Credentials{}, false, apiValidationProblem(err)
	}
	credentialsChanged := input.RequestBody != nil || (registration.RequestBodyConfigured && !keepBody) ||
		input.Token != nil || input.Headers != nil || query != nil ||
		(registration.TokenConfigured && !keepToken) || (registration.HeadersConfigured && !keepHeaders) || (registration.QueryParamsConfigured && !keepQuery)
	return credentials, credentialsChanged, nil
}

// editAPIConnection 先校验变更，再更新凭据和登记，避免无效的新地址覆盖原有可用连接。
func (s *Server) editAPIConnection(rq *request, registration *sourceRegistration, input sourceInput) (bool, error) {
	previous := *registration.API
	settings, query, err := input.apiSettings(previous)
	if err != nil {
		return false, err
	}
	if _, err = s.apiTester.Validate(settings); err != nil {
		return false, apiValidationProblem(err)
	}
	sameTarget := settings.BaseURL == previous.BaseURL
	if !sameTarget && input.QueryInputs == nil {
		settings.QueryInputs = nil
	}
	if !sameTarget {
		for _, id := range s.sourceRegisteredTableIDs(rq.tenant, registration.ID) {
			rq.detachUnusedAPIBases(id)
		}
	}
	if (!sameTarget || settings.AuthType == "haier_iam") && s.sourceReferencedByScenes(rq.tenant, registration.ID) {
		return false, issue(409, "DEPENDENCY_CONFLICT", "此接口已被分析单元引用。更换 Base URL 或改用浏览器用户授权时请新建连接", "/baseUrl")
	}
	credentials, credentialsChanged, err := s.resolveAPICredentials(rq, *registration, settings, input, query)
	if err != nil {
		return false, err
	}
	if !sameTarget {
		if !registration.Disabled {
			if err := s.requireAPIBaseURL(rq, settings); err != nil {
				return false, err
			}
		}
		for _, tableID := range s.sourceRegisteredTableIDs(rq.tenant, registration.ID) {
			delete(rq.tenant.ResultRegistrations, tableID)
		}
	}
	if credentialsChanged {
		if err := s.putAPICredentials(rq, registration, credentials); err != nil {
			return false, err
		}
	}
	registration.API = &settings
	return !reflect.DeepEqual(settings, previous) || credentialsChanged, nil
}

func (s *Server) checkAPIConnection(rq *request, settings apiconnection.Config, credentials apiconnection.Credentials) (sourceCheck, error) {
	if _, err := s.apiTester.Validate(settings); err != nil {
		return sourceCheck{}, apiValidationProblem(err)
	}
	if settings.AuthType == "haier_iam" {
		return s.checkHaierConnection(rq, settings)
	}
	// 记录本次实际请求的端点与固定查询参数名称，测试成功或失败时都返回给前端展示。
	check := sourceCheck{Status: "passed", TestedAt: time.Now().UTC(), Request: s.apiTester.DescribeTestRequest(settings, credentials)}
	started := time.Now()
	err := s.apiTester.Test(rq.r.Context(), settings, credentials)
	elapsed := time.Since(started)
	var validation *apiconnection.ValidationError
	var responseError *apiconnection.ResponseError
	switch {
	case err == nil:
		return check, nil
	case errors.Is(err, apiconnection.ErrUserAuthorizationUnavailable):
		return sourceCheck{}, issue(503, "IAM_USER_AUTHORIZATION_UNAVAILABLE", "当前环境尚未接入海尔 IAM 用户授权，暂时无法测试此接口连接", "/authType")
	case errors.As(err, &validation):
		return sourceCheck{}, apiValidationProblem(err)
	case errors.As(err, &responseError):
		check.Status, check.Message = "failed", "接口返回错误："+responseError.Message
	case errors.Is(err, context.DeadlineExceeded):
		check.Status, check.Message = "failed", "接口在 "+elapsed.Round(100*time.Millisecond).String()+
			" 内没有返回，已停止等待；请确认接口数据量或调大超时"
	case errors.Is(err, apiconnection.ErrResponseTooLarge):
		check.Status, check.Message = "failed", "接口响应超过 1 MiB，请使用返回数据量更小的测试路径"
	case errors.Is(err, apiconnection.ErrResponseInvalid):
		check.Status, check.Message = "failed", cmp.Or(apiconnection.FailureReason(err), "指定记录路径未返回 JSON 数组")+"，请核对接口响应和记录路径"
	default:
		// 上游已应答但状态码非 2xx 时带出状态码，便于区分是参数被拒（4xx）还是服务故障（5xx）。
		if code, ok := apiconnection.ResponseStatusCode(err); ok {
			check.Status, check.Message = "failed", "接口返回 HTTP "+strconv.Itoa(code)+"，请核对请求方式、接口路径、查询参数、请求体和鉴权配置"
			if message := apiconnection.ResponseStatusMessage(err); message != "" {
				check.Message += "。上游说明：" + message
			}
		} else if errors.Is(err, apiconnection.ErrTokenUnavailable) {
			check.Status, check.Message = "failed", "令牌接口未返回可用令牌，请核对令牌请求内容、令牌字段或登录返回的 Cookie"
		} else {
			check.Status, check.Message = "failed", "无法连接接口，请核对接口地址与网络"
		}
	}
	return check, nil
}

// apiQueryInputs lists the request parameters a unified parameter may bind for this
// connection, including JSON children. Names come from the live fixed query.
func (s *Server) apiQueryInputs(rq *request, source sourceRegistration) []string {
	if source.API == nil {
		return nil
	}
	credentials, err := s.getAPICredentials(rq, source.ID)
	if err != nil {
		return nil
	}
	paths := source.API.SelectableQueryInputs(credentials.QueryParams)
	endpoint := source.API.ResultEndpoint()
	return slices.DeleteFunc(paths, func(path string) bool { return !endpoint.BusinessInput(path) })
}

// apiQueryInputScope returns the writable positions and the fixed query for validation.
func (s *Server) apiQueryInputScope(rq *request, source sourceRegistration) ([]string, string) {
	if source.API == nil {
		return nil, ""
	}
	credentials, err := s.getAPICredentials(rq, source.ID)
	if err != nil {
		return nil, ""
	}
	return source.API.SelectableQueryInputs(credentials.QueryParams), credentials.QueryParams
}

// queryInputScope caches the writable API request parameters for one source.
func (rq *request) queryInputScope(s *Server, sourceID string) []string {
	if scope, ok := rq.apiInputScopes[sourceID]; ok {
		return scope
	}
	source, exists := rq.tenant.Sources[sourceID]
	if rq.r == nil || rq.tx == nil {
		return nil
	}
	if !exists || source.API == nil {
		return nil
	}
	scope := s.apiQueryInputs(rq, source)
	if rq.apiInputScopes == nil {
		rq.apiInputScopes = map[string][]string{}
	}
	rq.apiInputScopes[sourceID] = scope
	return scope
}
