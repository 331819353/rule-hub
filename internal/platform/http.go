package platform

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"rulehub/internal/apiconnection"
	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
	"rulehub/internal/haieriam"
)

const adminPath = "/api/v1/admin"
const sessionCookie = "rulehub_local_session"

type SampleSource interface {
	Rows(context.Context, string, []string) ([]engine.RawRow, error)
	Check(context.Context, string) error
	ConnectionConfig(string) (dbconnection.Config, bool)
}

type Server struct {
	store       store
	source      SampleSource
	tables      map[string]engine.Table
	cursorKey   []byte
	prober      *dbconnection.Prober
	apiTester   *apiconnection.Tester
	credentials connectionCredentials
	assistant   localAssistant
	haierIAM    *haieriam.Client
	haierGrants haierSessions
	sceneSearch *sceneSearch
}

func (s *Server) ConfigureSceneSearch(endpoint, model, apiKey string) error {
	search, err := newSceneSearch(endpoint, model, apiKey)
	if err != nil {
		return err
	}
	s.sceneSearch = search
	return nil
}

func New(ctx context.Context, db *pgxpool.Pool, source SampleSource, prober *dbconnection.Prober, apiTester *apiconnection.Tester, connectionKey []byte, haierIAM *haieriam.Client) (*Server, error) {
	credentials, err := newConnectionCredentials(connectionKey)
	if err != nil {
		return nil, err
	}
	s := &Server{store: store{db}, source: source, tables: make(map[string]engine.Table), prober: prober, apiTester: apiTester, credentials: credentials, haierIAM: haierIAM}
	for _, table := range engine.FixtureTables() {
		s.tables[table.ID] = table
	}
	if err := s.store.migrate(ctx); err != nil {
		return nil, err
	}
	key, err := s.store.cursorKey(ctx)
	if err != nil {
		return nil, err
	}
	s.cursorKey = key
	return s, nil
}

type problem struct {
	Status      int            `json:"-"`
	Code        string         `json:"code"`
	Message     string         `json:"message"`
	Field       string         `json:"field,omitempty"`
	Issues      []engine.Issue `json:"issues,omitempty"`
	Details     body           `json:"details,omitempty"`
	SectionCode string         `json:"sectionCode,omitempty"`
}

func (e *problem) Error() string { return e.Code + ": " + e.Message }

type body = map[string]any

func issue(status int, code, message, field string) *problem {
	return &problem{Status: status, Code: code, Message: message, Field: field}
}
func invalid(message, field string) *problem { return issue(400, "INVALID_REQUEST", message, field) }
func missing() *problem {
	return issue(404, "RESOURCE_NOT_FOUND", "资源不存在或不可访问", "")
}
func denied() *problem { return issue(403, "FORBIDDEN", "当前授权不允许此操作", "") }

func asProblem(err error) *problem {
	var p *problem
	if errors.As(err, &p) {
		return p
	}
	var execution *engine.Error
	if errors.As(err, &execution) {
		status := map[string]int{"INVALID_PARAMETERS": 400, "INVALID_CURSOR": 400, "FORBIDDEN": 403, "INVALID_CONFIGURATION": 422, "CONFIGURATION_UNAVAILABLE": 409, "SOURCE_TIMEOUT": 504, "SOURCE_UNAVAILABLE": 503}[execution.Code]
		if status == 0 {
			status = 422
		}
		return &problem{Status: status, Code: execution.Code, Message: execution.Message, Field: execution.Field, Issues: execution.Issues}
	}
	slog.Error("platform operation failed", "error", err)
	return issue(500, "INTERNAL_ERROR", "暂时无法完成操作", "")
}

func respond(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

type request struct {
	w             http.ResponseWriter
	r             *http.Request
	id            string
	account       session
	tenant        *tenantState
	tx            pgx.Tx
	sessionDigest string
}

func (rq *request) decode(dst any) error {
	if media := strings.TrimSpace(strings.Split(rq.r.Header.Get("Content-Type"), ";")[0]); media != "application/json" {
		return invalid("请求须使用 JSON", "")
	}
	decoder := json.NewDecoder(http.MaxBytesReader(rq.w, rq.r.Body, 1<<20))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return invalid("请求 JSON 格式或字段无效", "")
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return invalid("请求只能包含一个 JSON 对象", "")
	}
	return nil
}

func (rq *request) fail(err error) {
	p := asProblem(err)
	respond(rq.w, p.Status, body{"requestId": rq.id, "error": p})
}

func (rq *request) admin() bool { return memberRole(rq.tenant, rq.account.user) == "tenant_admin" }
func (rq *request) audit(action, object string) {
	rq.tenant.Audit = append(rq.tenant.Audit, auditEntry{RequestID: rq.id, Actor: rq.account.user, Action: action, Object: object, At: time.Now().UTC()})
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rq := &request{w: w, r: r, id: "req-" + randomToken()[:16]}
	w.Header().Set("X-Request-ID", rq.id)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if !localAddress(r.Host) {
		rq.fail(denied())
		return
	}
	if r.URL.Path == "/healthz" {
		if err := s.store.db.Ping(r.Context()); err != nil {
			rq.fail(issue(503, "SOURCE_UNAVAILABLE", "平台库不可用", ""))
			return
		}
		respond(w, 200, body{"status": "ready"})
		return
	}
	if r.URL.Path == adminPath+"/auth/login" && r.Method == http.MethodGet {
		s.login(rq)
		return
	}
	if r.Method == http.MethodGet {
		switch r.URL.Path {
		case adminPath + "/auth/haier/start":
			s.beginHaierAuthorization(rq)
			return
		case HaierCallbackPath:
			s.completeHaierAuthorization(rq)
			return
		case adminPath + "/auth/haier/complete":
			s.haierAuthorizationDone(rq)
			return
		}
	}
	if strings.HasPrefix(r.URL.Path, adminPath+"/") {
		data, status, err := s.adminRequest(rq)
		if err != nil {
			rq.fail(err)
			return
		}
		if events, ok := data.(assistantEvents); ok {
			writeAssistantEvents(w, events)
			return
		}
		respond(w, status, body{"requestId": rq.id, "data": data})
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/v1/rule-services/") || strings.HasPrefix(r.URL.Path, "/api/v1/data-services/") {
		data, err := s.external(rq)
		if err != nil {
			rq.fail(err)
			return
		}
		data["requestId"] = rq.id
		respond(w, 200, data)
		return
	}
	rq.fail(missing())
}

func localAddress(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = strings.Trim(addr, "[]")
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) login(rq *request) {
	account := rq.r.URL.Query().Get("account")
	if account == "" {
		account = "primary"
	}
	if account != "primary" && account != "secondary" {
		rq.fail(invalid("本地样例身份无效", "/account"))
		return
	}
	returnTo := rq.r.URL.Query().Get("returnTo")
	if returnTo == "" {
		returnTo = "/"
	}
	target, err := url.ParseRequestURI(returnTo)
	if err != nil || target.IsAbs() || !strings.HasPrefix(returnTo, "/") || strings.HasPrefix(returnTo, "//") ||
		strings.HasPrefix(target.Path, "//") || strings.Contains(target.Path, "\\") || strings.Contains(returnTo, "\\") {
		rq.fail(invalid("登录返回地址须位于站内", "/returnTo"))
		return
	}
	grants := make(map[string]grant, len(s.tables))
	for id, table := range s.tables {
		grants[id] = syntheticDataGrant(table, syntheticOrg("tenant_support_a"))
	}
	_, secret, err := s.store.login(rq.r.Context(), account, grants)
	if err != nil {
		rq.fail(err)
		return
	}
	http.SetCookie(rq.w, &http.Cookie{Name: sessionCookie, Value: secret, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: rq.r.TLS != nil, MaxAge: 43200})
	rq.w.Header().Set("Cache-Control", "no-store")
	http.Redirect(rq.w, rq.r, returnTo, http.StatusSeeOther)
}

func (s *Server) adminRequest(rq *request) (any, int, error) {
	cookie, err := rq.r.Cookie(sessionCookie)
	if err != nil {
		return nil, 0, issue(401, "UNAUTHENTICATED", "请登录本地工作区", "")
	}
	account, err := s.store.session(rq.r.Context(), cookie.Value)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, issue(401, "UNAUTHENTICATED", "会话已失效", "")
	}
	if err != nil {
		return nil, 0, err
	}
	rq.account = account
	rq.sessionDigest = digest(cookie.Value)
	write := rq.r.Method != http.MethodGet
	if write {
		origin, err := url.Parse(rq.r.Header.Get("Origin"))
		scheme := "http"
		if rq.r.TLS != nil {
			scheme = "https"
		}
		if err != nil || origin.Scheme != scheme || !strings.EqualFold(origin.Host, rq.r.Host) ||
			subtle.ConstantTimeCompare([]byte(rq.r.Header.Get("X-CSRF-Token")), []byte(account.csrf)) != 1 {
			return nil, 0, denied()
		}
	}
	path := strings.TrimPrefix(rq.r.URL.Path, adminPath)
	ctx := rq.r.Context()
	switch path {
	case "/session":
		if write {
			break
		}
		value, err := s.sessionView(ctx, account)
		if value != nil {
			value["haierIAMConfigured"] = s.haierIAM != nil
		}
		return value, 200, err
	case "/session/tenant":
		if rq.r.Method != http.MethodPost {
			break
		}
		var input struct {
			TenantID string `json:"tenantId"`
		}
		if err := rq.decode(&input); err != nil {
			return nil, 0, err
		}
		state, err := s.store.load(ctx, s.store.db, input.TenantID, false)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && (memberRole(state, account.user) == "" || state.Status == "frozen")) {
			return nil, 0, missing()
		}
		if err != nil {
			return nil, 0, err
		}
		_, err = s.store.db.Exec(ctx, "UPDATE rulehub_sessions SET active_tenant_id=$1 WHERE digest=$2", input.TenantID, digest(cookie.Value))
		return body{"tenantId": state.ID, "role": memberRole(state, account.user), "capabilities": capabilities(state, account.user)}, 200, err
	case "/auth/logout":
		if rq.r.Method != http.MethodPost {
			break
		}
		_, err := s.store.db.Exec(ctx, "DELETE FROM rulehub_sessions WHERE digest=$1", rq.sessionDigest)
		if err != nil {
			return nil, 0, err
		}
		s.haierGrants.clear(rq.sessionDigest)
		http.SetCookie(rq.w, &http.Cookie{Name: sessionCookie, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: -1, Secure: rq.r.TLS != nil})
		return body{"loggedOut": true}, 200, nil
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) > 0 && isPlatformPath(parts) {
		return s.platformRequest(rq, parts)
	}
	if len(parts) < 2 || parts[0] != "tenants" {
		return nil, 0, missing()
	}
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	if write && len(parts) >= 3 && parts[2] == "members" {
		if err := lockMembership(ctx, tx); err != nil {
			return nil, 0, err
		}
	}
	tenant, err := s.store.load(ctx, tx, parts[1], write)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && memberRole(tenant, account.user) == "") {
		return nil, 0, missing()
	}
	if err != nil {
		return nil, 0, err
	}
	if tenant.Status == "frozen" {
		return nil, 0, denied()
	}
	rq.tx, rq.tenant = tx, tenant
	if len(parts) == 2 && !write {
		return body{"tenantId": tenant.ID, "name": tenant.Name, "status": tenant.Status, "capabilities": capabilities(tenant, account.user)}, 200, nil
	}
	if len(parts) < 3 {
		return nil, 0, missing()
	}
	data, status, err := s.tenantRequest(rq, parts[2:])
	if err != nil {
		return nil, 0, err
	}
	if write && rq.r.Method != http.MethodHead {
		if err := s.store.save(ctx, tx, tenant); err != nil {
			return nil, 0, err
		}
	}
	return data, status, tx.Commit(ctx)
}

func (s *Server) sessionView(ctx context.Context, a session) (body, error) {
	rows, err := s.store.db.Query(ctx, "SELECT state FROM rulehub_tenants WHERE state->'members' ? $1 ORDER BY tenant_id", a.user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tenants := []body{}
	var current any
	caps := []string{}
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var t tenantState
		if err := json.Unmarshal(data, &t); err != nil {
			return nil, err
		}
		if t.Status == "frozen" || memberRole(&t, a.user) == "" {
			continue
		}
		tenants = append(tenants, body{"tenantId": t.ID, "name": t.Name, "role": memberRole(&t, a.user), "status": t.Status})
		if t.ID == a.tenant {
			current = t.ID
			caps = capabilities(&t, a.user)
		}
	}
	name := "本地工单管理员"
	if a.user == "user_support_b" {
		name = "本地隔离样例用户"
	}
	var platformRole any
	if isPlatformAdmin(a.user) {
		platformRole = "platform_admin"
		caps = append(caps, platformCapabilities...)
	}
	return body{"user": body{"userId": a.user, "name": name, "displayName": name, "platformRole": platformRole}, "tenantId": current, "tenants": tenants, "csrfToken": a.csrf, "capabilities": caps}, rows.Err()
}

func capabilities(t *tenantState, user string) []string {
	result := []string{"source.read", "scene.read", "scene.create", "topic.read", "topic.create"}
	if memberRole(t, user) == "tenant_admin" {
		result = append(result, "source.test", "member.read", "member.edit", "member.remove", "member.grant", "audit.read")
		for _, item := range []string{"scene", "topic"} {
			for _, op := range []string{"edit", "preview", "publish", "restore", "retire", "delete", "grant"} {
				result = append(result, item+"."+op)
			}
		}
		if t.Status == "formal" {
			result = append(result, "source.create", "source.edit", "source.delete", "member.invite", "callLog.read", "resultTable.manage")
			for _, item := range []string{"ruleService", "dataService"} {
				for _, op := range []string{"read", "create", "edit", "publish", "restore", "retire", "enable", "disable", "delete"} {
					result = append(result, item+"."+op)
				}
			}
			result = append(result, "caller.read", "caller.create", "caller.edit", "caller.delete", "caller.grant", "caller.issueToken", "caller.revokeToken")
		}
	}
	return result
}

func (s *Server) tenantRequest(rq *request, parts []string) (any, int, error) {
	switch parts[0] {
	case "sources":
		return s.sources(rq, parts)
	case "result-tables":
		if len(parts) == 1 && rq.r.Method == http.MethodGet {
			return s.resultTables(rq), http.StatusOK, nil
		}
		if len(parts) == 3 && parts[2] == "values" && rq.r.Method == http.MethodGet {
			return s.sceneFieldValues(rq, parts[1])
		}
	case "result-table-registrations":
		return s.managedResults(rq, parts)
	case "scenes", "topics", "rule-services", "data-services":
		return s.resources(rq, parts)
	case "callers":
		return s.callers(rq, parts)
	case "members":
		return s.members(rq, parts)
	case "invitations":
		return s.invitations(rq, parts)
	case "assistant":
		return s.assistantRequest(rq, parts[1:])
	case "versions":
		if len(parts) == 1 {
			return s.allVersions(rq)
		}
	case "call-logs":
		if len(parts) == 1 {
			return s.callLogs(rq)
		}
	case "audit-logs":
		if rq.r.Method == http.MethodGet && rq.admin() && len(parts) == 1 {
			return auditLogs(rq)
		}
	}
	return nil, 0, missing()
}

func listing(items any) body { return body{"items": items, "nextCursor": nil} }

var codePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

func positive(value string) (int, bool) {
	number, err := strconv.Atoi(value)
	return number, err == nil && number > 0
}
func includes[T comparable](items []T, value T) bool {
	for _, item := range items {
		if item == value {
			return true
		}
	}
	return false
}
