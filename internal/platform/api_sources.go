package platform

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"time"

	"rulehub/internal/apiconnection"
)

func (p sourceInput) apiFieldsProvided() bool {
	return p.BaseURL != nil || p.AuthType != nil || p.AuthHeader != nil || p.AuthPrefix != nil ||
		p.Token != nil || p.RecordsPath != nil || p.Headers != nil || p.QueryParams != nil || p.QueryInputs != nil || p.Options != nil
}

func (p sourceInput) apiSettings(settings apiconnection.Config) (apiconnection.Config, *string, error) {
	if p.databaseFieldsProvided() {
		return settings, nil, invalid("接口数据源使用接口连接配置", "/connectorType")
	}
	if settings.AuthType == "haier_iam" {
		settings.AuthHeader, settings.AuthPrefix = "", ""
	}
	settings.BaseURL = fieldValue(p.BaseURL, settings.BaseURL)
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
	return nil
}

func (s *Server) getAPICredentials(rq *request, id string) (apiconnection.Credentials, error) {
	var credentials apiconnection.Credentials
	secret, err := s.credentials.get(rq.r.Context(), rq.tx, rq.tenant.ID, id)
	if err != nil || json.Unmarshal([]byte(secret), &credentials) != nil {
		return apiconnection.Credentials{}, issue(409, "CONFIGURATION_UNAVAILABLE", "已保存的接口凭据不可用，请重新填写此连接使用的鉴权、公共请求头和固定查询参数", "")
	}
	return credentials, nil
}

func (s *Server) editAPIConnection(rq *request, registration *sourceRegistration, input sourceInput) (bool, error) {
	previous := *registration.API
	settings, query, err := input.apiSettings(previous)
	if err != nil {
		return false, err
	}
	sameTarget := settings.BaseURL == previous.BaseURL
	if !sameTarget && input.QueryInputs == nil {
		settings.QueryInputs = nil
	}
	if (!sameTarget || settings.AuthType == "haier_iam") && s.sourceHasRegisteredTables(rq.tenant, registration.ID) {
		return false, issue(409, "DEPENDENCY_CONFLICT", "此连接已登记接口结果。更换 Base URL 或改用浏览器用户授权时请新建连接", "/baseUrl")
	}
	if !slices.Equal(settings.QueryInputs, previous.QueryInputs) {
		for _, result := range rq.tenant.ResultRegistrations {
			if result.Table.SourceID == registration.ID && result.API != nil && settings.ControlsQueryKey(result.API.CursorParameter) {
				return false, invalid("可控入参与此数据源已登记的分页游标冲突", "/queryInputs")
			}
		}
	}
	keepToken := sameTarget && previous.AuthType == "standard" && settings.AuthType == "standard" && input.Token == nil && registration.TokenConfigured
	keepHeaders := sameTarget && input.Headers == nil && registration.HeadersConfigured
	keepQuery := sameTarget && settings.AuthType != "haier_iam" && query == nil && registration.QueryParamsConfigured
	var credentials apiconnection.Credentials
	if keepToken || keepHeaders || keepQuery {
		credentials, err = s.getAPICredentials(rq, registration.ID)
		if err != nil {
			return false, err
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
	var retained []string
	if sameTarget && query == nil {
		retained = previous.QueryInputs
	}
	credentials, err = apiconnection.NormalizeSourceCredentials(settings, credentials, retained)
	if err != nil {
		return false, apiValidationProblem(err)
	}
	credentialsChanged := input.Token != nil || input.Headers != nil || query != nil ||
		(registration.TokenConfigured && !keepToken) || (registration.HeadersConfigured && !keepHeaders) || (registration.QueryParamsConfigured && !keepQuery)
	if credentialsChanged {
		if err := s.putAPICredentials(rq, registration, credentials); err != nil {
			return false, err
		}
	}
	registration.API = &settings
	return !reflect.DeepEqual(settings, previous) || credentialsChanged, nil
}

func (s *Server) checkAPIConnection(rq *request, settings apiconnection.Config, credentials apiconnection.Credentials) (sourceCheck, error) {
	if settings.AuthType == "haier_iam" {
		return s.checkHaierConnection(rq, settings)
	}
	check := sourceCheck{Status: "passed", TestedAt: time.Now().UTC()}
	err := s.apiTester.Test(rq.r.Context(), settings, credentials)
	var validation *apiconnection.ValidationError
	switch {
	case err == nil:
		return check, nil
	case errors.Is(err, apiconnection.ErrUserAuthorizationUnavailable):
		return sourceCheck{}, issue(503, "IAM_USER_AUTHORIZATION_UNAVAILABLE", "当前环境尚未接入海尔 IAM 用户授权，暂时无法测试此接口连接", "/authType")
	case errors.As(err, &validation):
		return sourceCheck{}, apiValidationProblem(err)
	case errors.Is(err, context.DeadlineExceeded):
		check.Status, check.Message = "failed", "接口连接测试超时"
	case errors.Is(err, apiconnection.ErrResponseTooLarge):
		check.Status, check.Message = "failed", "接口响应超过 1 MiB，请使用返回数据量更小的测试路径"
	case errors.Is(err, apiconnection.ErrResponseInvalid):
		check.Status, check.Message = "failed", "指定记录路径未返回 JSON 数组，请核对接口响应和记录路径"
	default:
		check.Status, check.Message = "failed", "接口测试请求失败，请核对接口地址、测试路径及鉴权配置"
	}
	return check, nil
}
