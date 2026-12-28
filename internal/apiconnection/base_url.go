package apiconnection

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"syscall"
	"time"
)

// BaseURLCheck 只描述基址的 HTTP 可达性，不能代替携带鉴权、参数与记录路径的连接测试。
type BaseURLCheck struct {
	Reachable  bool   `json:"reachable"`
	HTTPStatus int    `json:"httpStatus,omitempty"`
	ElapsedMS  int64  `json:"elapsedMs"`
	Message    string `json:"message,omitempty"`
}

// CheckBaseURL 先校验地址格式与协议，再用相同的网络和 TLS 策略向基址发送一次 HEAD。
// 探测不携带凭据、查询串或业务正文，也不跟随重定向。任何 HTTP 应答都能证明服务器可达。
func (p *Tester) CheckBaseURL(ctx context.Context, baseURL string) (BaseURLCheck, error) {
	cfg, err := p.Validate(Config{BaseURL: baseURL})
	if err != nil {
		return BaseURLCheck{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, cfg.BaseURL, nil)
	if err != nil {
		return BaseURLCheck{}, invalid("/baseUrl", "无法构造基址验证请求")
	}
	started := time.Now()
	response, err := p.client.Do(req)
	check := BaseURLCheck{ElapsedMS: time.Since(started).Milliseconds()}
	if err != nil {
		check.Message = baseURLFailure(err)
		return check, nil
	}
	response.Body.Close()
	check.Reachable, check.HTTPStatus = true, response.StatusCode
	switch response.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		check.Message = "匿名请求需要授权，请用「测试连接」核对凭据。"
	case http.StatusNotFound:
		check.Message = "基址路径不存在，请核对地址或测试完整取数路径。"
	case http.StatusMethodNotAllowed, http.StatusNotImplemented:
		check.Message = "基址不支持 HEAD，请用所选请求方式测试连接。"
	default:
		switch response.StatusCode / 100 {
		case 2:
			check.Message = "请通过「测试连接」确认业务请求。"
		case 3:
			check.Message = "基址返回重定向，未跟随跳转。请确认最终地址。"
		case 5:
			check.Message = "上游服务发生错误，请检查服务状态。"
		default:
			check.Message = "上游未接受探测请求，请核对地址并测试连接。"
		}
	}
	return check, nil
}

// baseURLFailure 仅返回可操作的错误分类，避免透出底层连接地址、证书细节或系统错误。
func baseURLFailure(err error) string {
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var network net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return "基址验证超时，请检查网络与上游服务状态。"
	case errors.As(err, &dns):
		return "无法解析基址域名，请检查域名和 DNS 配置。"
	case errors.As(err, &cert):
		return "基址的 TLS 证书验证失败，请检查证书和域名。"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "基址拒绝连接，请检查端口和上游服务状态。"
	default:
		return "无法连接基址，请检查地址、网络与 HTTPS 配置。"
	}
}
