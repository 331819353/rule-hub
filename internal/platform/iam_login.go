package platform

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"rulehub/internal/haieriam"
)

const (
	iamIssuer      = "haier-iam"
	iamLoginCookie = "rulehub_iam_login"
)

func iamLoginCookieName(state string) string {
	return iamLoginCookie + "_" + digest(state)[:32]
}

func (s *Server) ConfigureIAMAdministrator(account string) {
	s.iamAdmin = strings.TrimSpace(account)
}

func loginReturnPath(value string) (string, error) {
	if value == "" {
		return "/", nil
	}
	target, err := url.ParseRequestURI(value)
	if err != nil || len(value) > 1800 || target.IsAbs() || !strings.HasPrefix(value, "/") ||
		strings.HasPrefix(value, "//") || strings.HasPrefix(target.Path, "//") || strings.Contains(target.Path, "\\") {
		return "", invalid("登录返回地址须位于站内", "/returnTo")
	}
	return value, nil
}

func (s *Server) beginIAMLogin(rq *request) {
	if s.haierIAM == nil {
		rq.fail(issue(503, "IAM_LOGIN_UNAVAILABLE", "海尔 IAM 登录尚未配置", ""))
		return
	}
	callback := s.haierIAM.CallbackURL()
	// The proxy may strip the public prefix before forwarding the request.
	basePath := strings.TrimSuffix(callback.EscapedPath(), HaierCallbackPath)
	returnTo := rq.r.URL.Query().Get("returnTo")
	if returnTo == "" {
		returnTo = basePath + "/"
	}
	path, err := loginReturnPath(returnTo)
	if err != nil {
		rq.fail(err)
		return
	}
	rq.w.Header().Set("Cache-Control", "no-store")
	rq.w.Header().Set("Referrer-Policy", "no-referrer")
	if !strings.EqualFold(callback.Host, rq.r.Host) {
		origin := url.URL{Scheme: callback.Scheme, Host: callback.Host}
		target := origin.JoinPath(basePath, adminPath, "auth/login")
		target.RawQuery = url.Values{"returnTo": {path}}.Encode()
		http.Redirect(rq.w, rq.r, target.String(), http.StatusSeeOther)
		return
	}
	state, browser := "login."+randomToken(), randomToken()
	ctx := rq.r.Context()
	if _, err := s.store.db.Exec(ctx, `DELETE FROM rulehub_iam_login_states WHERE expires_at <= now()`); err != nil {
		rq.fail(err)
		return
	}
	if _, err := s.store.db.Exec(ctx, `INSERT INTO rulehub_iam_login_states (state_hash,browser_hash,return_path,expires_at)
		VALUES ($1,$2,$3,now()+interval '10 minutes')`, digest(state), digest(browser), path); err != nil {
		rq.fail(err)
		return
	}
	http.SetCookie(rq.w, &http.Cookie{Name: iamLoginCookieName(state), Value: browser, Path: callback.EscapedPath(), MaxAge: 600,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: callback.Scheme == "https"})
	http.Redirect(rq.w, rq.r, s.haierIAM.AuthorizationURL(state), http.StatusSeeOther)
}

func (s *Server) completeIAMLogin(rq *request) {
	rq.w.Header().Set("Cache-Control", "no-store")
	rq.w.Header().Set("Referrer-Policy", "no-referrer")
	if s.haierIAM == nil {
		rq.fail(issue(503, "IAM_LOGIN_UNAVAILABLE", "海尔 IAM 登录尚未配置", ""))
		return
	}
	query := rq.r.URL.Query()
	state := query.Get("state")
	if len(state) != len("login.")+43 {
		rq.fail(issue(400, "IAM_LOGIN_STATE_INVALID", "登录请求无效或已过期，请重新登录", ""))
		return
	}
	cookie, err := rq.r.Cookie(iamLoginCookieName(state))
	if errors.Is(err, http.ErrNoCookie) {
		// A login initiated before deployment still uses the shared cookie name.
		cookie, err = rq.r.Cookie(iamLoginCookie)
	}
	if err != nil {
		rq.fail(issue(400, "IAM_LOGIN_STATE_INVALID", "登录请求无效或已过期，请重新登录", ""))
		return
	}
	var returnTo string
	err = s.store.db.QueryRow(rq.r.Context(), `DELETE FROM rulehub_iam_login_states
		WHERE state_hash=$1 AND browser_hash=$2 AND expires_at>now() RETURNING return_path`,
		digest(state), digest(cookie.Value)).Scan(&returnTo)
	if errors.Is(err, pgx.ErrNoRows) {
		rq.fail(issue(400, "IAM_LOGIN_STATE_INVALID", "登录请求无效或已过期，请重新登录", ""))
		return
	}
	if err != nil {
		rq.fail(err)
		return
	}
	callback := s.haierIAM.CallbackURL()
	secure := callback.Scheme == "https"
	http.SetCookie(rq.w, &http.Cookie{Name: cookie.Name, Path: callback.EscapedPath(), MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: secure})
	if query.Get("error") != "" || query.Get("code") == "" {
		rq.fail(issue(401, "IAM_LOGIN_REJECTED", "海尔 IAM 登录未完成，请重新登录", ""))
		return
	}
	profile, err := s.haierIAM.Exchange(rq.r.Context(), query.Get("code"))
	if errors.Is(err, haieriam.ErrRejected) {
		rq.fail(issue(401, "IAM_LOGIN_REJECTED", "海尔 IAM 拒绝了此次登录", ""))
		return
	}
	if err != nil {
		rq.fail(issue(503, "IAM_LOGIN_UNAVAILABLE", "暂时无法核实海尔 IAM 账号，请稍后重试", ""))
		return
	}
	grants := make(map[string]grant, len(s.tables))
	for id, table := range s.tables {
		grants[id] = syntheticDataGrant(table, syntheticOrg(defaultContentScope))
	}
	secret, err := s.store.loginIAM(rq, profile, s.iamAdmin, grants)
	if err != nil {
		rq.fail(err)
		return
	}
	if prior, err := rq.r.Cookie(sessionCookie); err == nil {
		s.haierGrants.clear(digest(prior.Value))
	}
	s.haierGrants.put(digest(secret), profile)
	setAdminSessionCookie(rq.w, secret, secure)
	http.Redirect(rq.w, rq.r, returnTo, http.StatusSeeOther)
}

func ensureContentScope(ctx context.Context, tx pgx.Tx, grants map[string]grant) error {
	name := "本地项目"
	if len(grants) != 0 {
		name = "工单运营（本地合成）"
	}
	_, err := tx.Exec(ctx, `INSERT INTO rulehub_tenants (tenant_id,state)
		VALUES ($1,$2) ON CONFLICT DO NOTHING`, defaultContentScope,
		newTenant(defaultContentScope, name, "formal", localAdminUserID, grants))
	return err
}

func (s store) loginIAM(rq *request, profile haieriam.Grant, administrator string, grants map[string]grant) (string, error) {
	ctx := rq.r.Context()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if err := lockMembership(ctx, tx); err != nil {
		return "", err
	}
	if err := ensureContentScope(ctx, tx, grants); err != nil {
		return "", err
	}
	var user string
	var disabled bool
	err = tx.QueryRow(ctx, `SELECT user_id,disabled FROM rulehub_local_identities
		WHERE issuer=$1 AND subject=$2`, iamIssuer, profile.Account).Scan(&user, &disabled)
	if errors.Is(err, pgx.ErrNoRows) {
		user = "iam_" + digest(profile.Account)
		adminMatch := administrator != "" && profile.Account == administrator
		if adminMatch {
			tag, err := tx.Exec(ctx, `UPDATE rulehub_local_identities SET issuer=$1,subject=$2,display_name=$3
				WHERE user_id=$4 AND issuer='rulehub-local'`, iamIssuer, profile.Account, profile.DisplayName, localAdminUserID)
			if err != nil {
				return "", err
			}
			if tag.RowsAffected() != 0 {
				user = localAdminUserID
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO rulehub_local_identities
			(issuer,subject,user_id,temporary_tenant_id,default_tenant_id,platform_admin,display_name)
			VALUES ($1,$2,$3,$4,$4,$5,$6) ON CONFLICT (user_id) DO NOTHING`,
			iamIssuer, profile.Account, user, defaultContentScope, adminMatch, profile.DisplayName)
	}
	if err != nil {
		return "", err
	}
	if disabled {
		return "", denied()
	}
	if _, err := tx.Exec(ctx, `UPDATE rulehub_local_identities SET display_name=$2 WHERE user_id=$1
		AND display_name IS DISTINCT FROM $2`, user, profile.DisplayName); err != nil {
		return "", err
	}
	if prior, err := rq.r.Cookie(sessionCookie); err == nil {
		if _, err := tx.Exec(ctx, `DELETE FROM rulehub_sessions WHERE digest=$1`, digest(prior.Value)); err != nil {
			return "", err
		}
	}
	secret := randomToken()
	if _, err := tx.Exec(ctx, `INSERT INTO rulehub_sessions (digest,user_id,active_tenant_id,csrf,expires_at,login_issuer)
		VALUES ($1,$2,$3,$4,$5,$6)`, digest(secret), user, defaultContentScope, randomToken(),
		time.Now().Add(sessionLifetime), iamIssuer); err != nil {
		return "", err
	}
	return secret, tx.Commit(ctx)
}
