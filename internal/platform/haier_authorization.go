package platform

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"rulehub/internal/apiconnection"
	"rulehub/internal/haieriam"
)

const HaierCallbackPath = "/idp/callback"

func (s *Server) haierSession(rq *request) (string, error) {
	cookie, err := rq.r.Cookie(sessionCookie)
	if err != nil {
		return "", issue(401, "UNAUTHENTICATED", "请先登录本地工作区", "")
	}
	if _, err := s.store.session(rq.r.Context(), cookie.Value); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", issue(401, "UNAUTHENTICATED", "会话已失效，请重新登录后发起海尔 IAM 授权", "")
		}
		return "", err
	}
	return digest(cookie.Value), nil
}

func haierUnavailable() *problem {
	return issue(503, "IAM_USER_AUTHORIZATION_UNAVAILABLE", "当前环境尚未接入海尔 IAM 用户授权，暂时无法测试此接口连接", "/authType")
}

func (s *Server) beginHaierAuthorization(rq *request) {
	if s.haierIAM == nil {
		rq.fail(haierUnavailable())
		return
	}
	digest, err := s.haierSession(rq)
	if err != nil {
		rq.fail(err)
		return
	}
	state := s.haierGrants.begin(digest)
	if state == "" {
		rq.fail(issue(503, "IAM_USER_AUTHORIZATION_UNAVAILABLE", "当前授权请求过多，请稍后重试", ""))
		return
	}
	rq.w.Header().Set("Cache-Control", "no-store")
	rq.w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(rq.w, rq.r, s.haierIAM.AuthorizationURL(state), http.StatusSeeOther)
}

func (s *Server) completeHaierAuthorization(rq *request) {
	rq.w.Header().Set("Referrer-Policy", "no-referrer")
	if s.haierIAM == nil {
		rq.fail(haierUnavailable())
		return
	}
	digest, err := s.haierSession(rq)
	if err != nil {
		rq.fail(err)
		return
	}
	query := rq.r.URL.Query()
	if !s.haierGrants.consume(digest, query.Get("state")) {
		rq.fail(issue(400, "IAM_AUTHORIZATION_STATE_INVALID", "海尔 IAM 授权请求无效或已过期，请从数据源页面重新发起", ""))
		return
	}
	code := query.Get("code")
	if code == "" || query.Get("error") != "" {
		rq.fail(issue(400, "IAM_AUTHORIZATION_NOT_COMPLETED", "海尔 IAM 未返回授权码，请从数据源页面重新发起授权", ""))
		return
	}
	grant, err := s.haierIAM.Exchange(rq.r.Context(), code)
	if errors.Is(err, haieriam.ErrRejected) {
		rq.fail(issue(401, "IAM_AUTHORIZATION_REJECTED", "海尔 IAM 拒绝了授权，请核对应用和回调配置后重新授权", ""))
		return
	}
	if err != nil {
		rq.fail(issue(503, "IAM_USER_AUTHORIZATION_UNAVAILABLE", "暂时无法完成海尔 IAM 授权，请稍后重试", ""))
		return
	}
	if _, err := s.haierSession(rq); err != nil {
		rq.fail(err)
		return
	}
	if !s.haierGrants.put(digest, grant) {
		rq.fail(issue(503, "IAM_USER_AUTHORIZATION_UNAVAILABLE", "暂时无法保留海尔 IAM 授权，请重新发起", ""))
		return
	}
	rq.w.Header().Set("Cache-Control", "no-store")
	http.Redirect(rq.w, rq.r, adminPath+"/auth/haier/complete", http.StatusSeeOther)
}

func (s *Server) haierAuthorizationDone(rq *request) {
	digest, err := s.haierSession(rq)
	if err != nil {
		rq.fail(err)
		return
	}
	if _, ok := s.haierGrants.get(digest); !ok {
		rq.fail(issue(401, "IAM_USER_AUTHORIZATION_REQUIRED", "海尔 IAM 授权已过期，请重新发起", ""))
		return
	}
	rq.w.Header().Set("Cache-Control", "no-store")
	rq.w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = fmt.Fprintln(rq.w, "海尔 IAM 授权已完成。请关闭此页，回到数据源页面点击「测试连接」。")
}

func (s *Server) checkHaierConnection(rq *request, settings apiconnection.Config) (sourceCheck, error) {
	if s.haierIAM == nil {
		return sourceCheck{}, haierUnavailable()
	}
	target := settings.BaseURL
	if settings.Options.TestPath != "" {
		target = strings.TrimSuffix(target, "/") + settings.Options.TestPath
	}
	if target != s.haierIAM.AccountURL() {
		return sourceCheck{}, issue(403, "IAM_TARGET_NOT_APPROVED", "当前海尔 IAM 验证只开放账号信息接口，业务 API 须先确认用户授权契约", "/baseUrl")
	}
	if settings.RecordsPath != "" {
		return sourceCheck{}, invalid("测试海尔 IAM 账号信息接口时请留空记录路径", "/recordsPath")
	}
	grant, ok := s.haierGrants.get(rq.sessionDigest)
	if !ok {
		return sourceCheck{}, issue(401, "IAM_USER_AUTHORIZATION_REQUIRED", "请完成海尔 IAM 用户授权后重试", "/authType")
	}
	err := s.haierIAM.Verify(rq.r.Context(), grant)
	if errors.Is(err, haieriam.ErrRejected) {
		s.haierGrants.reject(rq.sessionDigest, grant)
		return sourceCheck{}, issue(401, "IAM_USER_AUTHORIZATION_REQUIRED", "海尔 IAM 授权已失效，请重新授权后重试", "/authType")
	}
	check := sourceCheck{Status: "passed", TestedAt: time.Now().UTC()}
	if err != nil {
		check.Status, check.Message = "failed", "未能访问海尔 IAM 账号信息接口，请稍后重试"
	}
	return check, nil
}
