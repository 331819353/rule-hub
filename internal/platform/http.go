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
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/singleflight"

	"rulehub/internal/apiconnection"
	"rulehub/internal/datafusion"
	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
	"rulehub/internal/haieriam"
)

const adminPath = "/api/v1/admin"
const sessionCookie = "rulehub_local_session"
const adminJSONLimit = 1 << 20

type SampleSource interface {
	Rows(context.Context, string, []string) ([]engine.RawRow, error)
	Check(context.Context, string) error
	ConnectionConfig(string) (dbconnection.Config, bool)
}

type Server struct {
	tasks                                      studioTasks
	tasksInFlight                              taskDrain
	agentRuns                                  agentRuns
	publicHost                                 string
	trustedProxies                             []netip.Prefix
	agentRequestsPerMinute, agentMaxConcurrent int
	// numberCheck is the conclusion number check mode; empty means enforce.
	numberCheck string
	// recompute is the independent recompute mode (RULEHUB_RECOMPUTE).
	recompute    string
	store        store
	source       SampleSource
	tables       map[string]engine.Table
	cursorKey    []byte
	apiTester    *apiconnection.Tester
	credentials  connectionCredentials
	rulePolisher *rulePolisher
	// deerflow 是 DeerFlow 智能体服务，与 pi 同契约；已迁移的技能经由它执行。
	deerflow             *agentClient
	mcp                  mcpRegistry
	mcpKeepaliveInterval time.Duration
	internalURL          string
	haierIAM             *haieriam.Client
	iamAdmin             string
	haierGrants          haierSessions
	sceneSearch          *sceneSearch
	operatorVectors      *operatorVectors
	dailyCache           *redis.Client
	// comments 缓存来源表的字段注释，供图形卡片显示中文名称。
	comments     commentCache
	tokenLimiter authTokenLimiter
	// mcpIdentities 短时记住 Haier token 的核对结果，见 mcp_public.go。
	mcpIdentities mcpIdentityCache
	// reads 限制单元预览并行读取数据集时多占的平台连接。
	reads readSlots
	// outputPlanning 合并同一内容的并发规划，outputPlanFailures 记录最近失败的时间，见 output_plan.go。
	outputPlanning     singleflight.Group
	outputPlanFailures sync.Map
}

func (s *Server) ConfigureSceneSearch(endpoint, model, apiKey string) error {
	search, err := newSceneSearch(endpoint, model, apiKey)
	if err != nil {
		return err
	}
	s.sceneSearch = search
	return nil
}

func New(ctx context.Context, db *pgxpool.Pool, apiTester *apiconnection.Tester, connectionKey []byte, haierIAM *haieriam.Client, dailyCache *redis.Client) (*Server, error) {
	credentials, err := newConnectionCredentials(connectionKey)
	if err != nil {
		return nil, err
	}
	s := &Server{store: store{db}, tables: make(map[string]engine.Table), apiTester: apiTester, credentials: credentials, haierIAM: haierIAM, dailyCache: dailyCache}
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
	// cause 是未归类的原始错误，可能含内部信息，只写入服务日志，不返回给调用方。
	cause error
}

func (e *problem) Error() string { return e.Code + ": " + e.Message }

type body = map[string]any

func issue(status int, code, message, field string) *problem {
	p := &problem{Status: status, Code: code, Message: message, Field: field}
	if strings.HasPrefix(code, "PI_") || code == "INVALID_PI_OUTPUT" || code == "CALCULATION_MISMATCH" {
		p.Details = body{"responsibility": "platform"}
	}
	return p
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
	// 浏览器切换页面会取消未完成的读取，不是平台故障，不按错误记录，避免掩盖真正的问题。
	if errors.Is(err, context.Canceled) {
		slog.Debug("request canceled by client")
		return issue(499, "REQUEST_CANCELED", "请求已取消", "")
	}
	slog.Error("platform operation failed", "error", err)
	if errors.Is(err, context.DeadlineExceeded) {
		p := issue(504, "OPERATION_TIMEOUT", "处理超时", "")
		p.cause = err
		return p
	}
	p = issue(500, "INTERNAL_ERROR", "暂时无法完成操作", "")
	p.cause = err
	return p
}

// logFailure 按请求 ID 记录返回给页面或调用方的服务端失败，凭页面显示的请求 ID 即可查到同一次失败的原因。
// 4xx 由请求内容引起，原因已完整返回，不重复记录。
func logFailure(requestID string, p *problem) {
	if p.Status < 500 {
		return
	}
	slog.Error("request failed", "requestId", requestID, "code", p.Code, "message", p.Message, "details", p.Details, "error", p.cause)
}

func respond(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

type request struct {
	task                   *studioTask
	status                 int
	agentJob               *agentJob
	w                      http.ResponseWriter
	r                      *http.Request
	id                     string
	account                session
	tenant                 *tenantState
	tx                     pgx.Tx
	sessionDigest          string
	ownerMode              bool
	apiKeyID, apiTopicCode string
	apiTokenVersion        int
	agentBodyDigest        string
	previewStream          *previewStream
	// detached 表示请求已在后台任务中执行（见 agent_runs.go）；responded 表示响应已由任务转发写出。
	detached, responded bool
	sseStarted          bool
	rawResponse         bool
	executionRecorded   bool
	// stage 是对外调用当前所处的阶段，失败时随原因写入调用日志。
	stage string
	// degraded 记录本次改用备用结论的情况，随调用日志保存。
	degraded *degradation
	// executionID 与 executionExpires 是本次保存的执行记录；resultRows 是随它保存、供翻页读取的完整数据。
	executionID      string
	executionExpires time.Time
	resultRows       []resultDataset
	// apiInputScopes caches writable API request parameters per source for one request.
	apiInputScopes map[string][]string
	// haierAccount 是对外 MCP 调用人的 Haier 账号，随调用日志保存；其他调用为空。
	haierAccount string
}

func (rq *request) decode(dst any) error {
	if media := strings.TrimSpace(strings.Split(rq.r.Header.Get("Content-Type"), ";")[0]); media != "application/json" {
		return invalid("请求须使用 JSON", "")
	}
	if err := decodeAdminJSON(http.MaxBytesReader(rq.w, rq.r.Body, adminJSONLimit), dst); err != nil {
		return err
	}
	if rq.apiKeyID != "" {
		rq.agentBodyDigest = jsonFingerprint(dst)
	}
	return nil
}

func decodeAdminJSON(reader io.Reader, dst any) error {
	decoder := json.NewDecoder(reader)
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
	logFailure(rq.id, p)
	if p.Status == http.StatusTooManyRequests {
		rq.w.Header().Set("Retry-After", "60")
	}
	respond(rq.w, p.Status, body{"requestId": rq.id, "error": p})
}

func (rq *request) admin() bool {
	if rq.ownerMode {
		return rq.account.platformAdmin
	}
	return memberRole(rq.tenant, rq.account.user) == "tenant_admin"
}
func (rq *request) audit(action, object string) {
	rq.tenant.pendingAudit = append(rq.tenant.pendingAudit, auditEntry{RequestID: rq.id, Actor: rq.account.user, Action: action, Object: object, At: time.Now().UTC()})
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := "req-" + randomToken()[:16]
	r = r.WithContext(context.WithValue(r.Context(), piRequestIDKey{}, id))
	rq := &request{w: w, r: r, id: id}
	w.Header().Set("X-Request-ID", rq.id)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// 健康检查只报告平台库连通性，不读取任何业务数据；容器编排按 127.0.0.1 探测，
	// 因此不套用对外入口的 Host 校验（见 acceptsHost），其余路径仍须匹配 RULEHUB_PUBLIC_ORIGIN。
	if !s.acceptsHost(r) {
		rq.fail(denied())
		return
	}
	if r.URL.Path == "/healthz" {
		if err := s.store.db.Ping(r.Context()); err != nil {
			rq.fail(issue(503, "SOURCE_UNAVAILABLE", "平台库不可用", ""))
			return
		}
		if err := datafusion.Probe(r.Context()); err != nil {
			rq.fail(issue(503, "DATAFUSION_UNAVAILABLE", "算子计算服务不可用", ""))
			return
		}
		respond(w, 200, body{"status": "ready", "datafusion": "ready"})
		return
	}
	if r.URL.Path == authTokenPath {
		if r.Method != http.MethodPost {
			rq.fail(issue(http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "请使用 POST 调用换票接口", ""))
			return
		}
		data, err := s.exchangeAuthToken(rq)
		if err != nil {
			rq.fail(err)
			return
		}
		respond(w, http.StatusOK, data)
		return
	}
	if r.URL.Path == mcpPublicPath {
		s.servePublicMCP(w, r)
		return
	}
	if r.URL.Path == mcpRuleConfigPath {
		s.serveMCP(w, r, mcpRuleConfigDomain)
		return
	}
	if r.URL.Path == mcpAnalysisTopicPath {
		s.serveMCP(w, r, mcpAnalysisDomain)
		return
	}
	if r.URL.Path == mcpRulePolishPath {
		s.serveMCP(w, r, mcpRulePolishDomain)
		return
	}
	if r.URL.Path == mcpRuleReviewPath {
		s.serveMCP(w, r, mcpRuleReviewDomain)
		return
	}
	if r.URL.Path == mcpOutputPlanPath {
		s.serveMCP(w, r, mcpOutputPlanDomain)
		return
	}
	if r.URL.Path == mcpProcessingPlanPath {
		s.serveMCP(w, r, mcpProcessingPlanDomain)
		return
	}
	if r.URL.Path == mcpChainRecomputePath {
		s.serveMCP(w, r, mcpChainRecomputeDomain)
		return
	}
	if r.URL.Path == mcpClaimCheckPath {
		s.serveMCP(w, r, mcpClaimCheckDomain)
		return
	}
	if r.URL.Path == mcpRevisionPath {
		s.serveMCP(w, r, mcpRevisionDomain)
		return
	}
	if r.URL.Path == mcpComposePath {
		s.serveMCP(w, r, mcpComposeDomain)
		return
	}
	if r.URL.Path == mcpScriptAuthorPath {
		s.serveMCP(w, r, mcpScriptAuthorDomain)
		return
	}
	if isAgentTask(r) {
		if !s.tasksInFlight.begin() {
			rq.fail(errServiceUpdating())
			return
		}
		defer s.tasksInFlight.end()
	}
	// 本机演示只在测试登录构建中接入固定的数据库查询接口，不恢复旧的内置样例。
	if fixtureLoginEnabled && strings.HasPrefix(r.URL.Path, httpDemoPrefix) {
		s.serveHTTPDemo(rq)
		return
	}
	// 旧数值重算及示例数据入口不再提供运行服务。
	if r.URL.Path == mcpRecomputePath || r.URL.Path == mcpArbitrationPath || r.URL.Path == exampleOrdersPath {
		rq.fail(missing())
		return
	}
	if r.URL.Path == adminPath+"/auth/login" && r.Method == http.MethodGet {
		if s.usesLocalLogin() {
			s.fixtureLogin(rq)
		} else {
			s.beginIAMLogin(rq)
		}
		return
	}
	if r.Method == http.MethodGet {
		switch r.URL.Path {
		case adminPath + "/auth/haier/start":
			s.beginHaierAuthorization(rq)
			return
		case HaierCallbackPath:
			if strings.HasPrefix(r.URL.Query().Get("state"), "login.") {
				s.completeIAMLogin(rq)
			} else {
				s.completeHaierAuthorization(rq)
			}
			return
		case adminPath + "/auth/haier/complete":
			s.haierAuthorizationDone(rq)
			return
		}
	}
	if strings.HasPrefix(r.URL.Path, adminPath+"/") {
		data, status, err := s.adminRequest(rq)
		s.finishAdmin(rq, data, status, err)
		return
	}
	if strings.HasPrefix(r.URL.Path, topicAPIDocAPI+"/") {
		data, err := s.sharedTopicAPIDoc(rq)
		if err != nil {
			rq.fail(err)
			return
		}
		respond(w, http.StatusOK, data)
		return
	}
	if _, _, external := parseSubjectPath(r.URL.Path); external {
		data, err := s.externalTopic(rq)
		if rq.sseStarted {
			return
		}
		if err != nil {
			rq.fail(err)
			return
		}
		status := http.StatusOK
		if rq.status != 0 {
			status = rq.status
		}
		if rq.rawResponse {
			respond(w, status, data)
			return
		}
		if _, isSpec := data["openapi"]; isSpec {
			data["x-request-id"] = rq.id
		} else {
			data["requestId"] = rq.id
		}
		respond(w, status, data)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/v1/conclusion-services/") {
		data, err := s.external(rq)
		if rq.sseStarted {
			return
		}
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

// finishAdmin 写出管理接口的结果：已开始的进度流以结束帧收尾，其余返回普通 JSON。
func (s *Server) finishAdmin(rq *request, data any, status int, err error) {
	if rq.responded {
		return
	}
	if stream := rq.previewStream; stream != nil && stream.started {
		stream.finish(data, err)
		return
	}
	if err != nil {
		rq.fail(err)
		return
	}
	if attachment, ok := data.(topicAttachmentDownload); ok {
		attachment.write(rq.w)
		return
	}
	respond(rq.w, status, body{"requestId": rq.id, "data": data})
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

// usesLocalLogin 让登录指引和实际跳转使用同一条件，配置企业 IAM 后即使是测试构建也只走 IAM。
func (s *Server) usesLocalLogin() bool {
	return fixtureLoginEnabled && s.haierIAM == nil
}

// signInRequired 仅向未登录的会话探测说明本机入口，不公开账号资料或改变授权判断。
func (s *Server) signInRequired(r *http.Request, message string) *problem {
	p := issue(http.StatusUnauthorized, "UNAUTHENTICATED", message, "")
	if r.Method == http.MethodGet && r.URL.Path == adminPath+"/session" && s.usesLocalLogin() {
		p.Details = body{"localLogin": true}
	}
	return p
}

func (s *Server) fixtureLogin(rq *request) {
	account := rq.r.URL.Query().Get("account")
	if account == "" {
		account = "primary"
	}
	if account != "primary" && account != "secondary" {
		rq.fail(invalid("本地样例身份无效", "/account"))
		return
	}
	returnTo, err := loginReturnPath(rq.r.URL.Query().Get("returnTo"))
	if err != nil {
		rq.fail(err)
		return
	}
	_, secret, err := s.store.login(rq.r.Context(), account, map[string]grant{})
	if err != nil {
		rq.fail(err)
		return
	}
	setAdminSessionCookie(rq.w, secret, rq.r.TLS != nil)
	rq.w.Header().Set("Cache-Control", "no-store")
	http.Redirect(rq.w, rq.r, returnTo, http.StatusSeeOther)
}

func setAdminSessionCookie(w http.ResponseWriter, secret string, secure bool) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: secret, Path: "/", MaxAge: int(sessionLifetime / time.Second),
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: secure})
}

func (s *Server) secureAdminSession(r *http.Request, issuer string) bool {
	return s.publicRequest(r) || r.TLS != nil || issuer == iamIssuer && s.haierIAM != nil && s.haierIAM.CallbackURL().Scheme == "https"
}

func (s *Server) adminRequest(rq *request) (any, int, error) {
	cookie, err := rq.r.Cookie(sessionCookie)
	if err != nil {
		return nil, 0, s.signInRequired(rq.r, "请先登录")
	}
	account, err := s.store.session(rq.r.Context(), cookie.Value)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, s.signInRequired(rq.r, "会话已失效")
	}
	if err != nil {
		return nil, 0, err
	}
	rq.account = account
	rq.ownerMode = true
	rq.sessionDigest = digest(cookie.Value)
	write := rq.r.Method != http.MethodGet
	if write {
		origin, err := url.Parse(rq.r.Header.Get("Origin"))
		scheme := "http"
		if rq.r.TLS != nil || s.publicRequest(rq.r) {
			scheme = "https"
		}
		if err != nil || origin.Scheme != scheme || !strings.EqualFold(origin.Host, rq.r.Host) ||
			subtle.ConstantTimeCompare([]byte(rq.r.Header.Get("X-CSRF-Token")), []byte(account.csrf)) != 1 {
			return nil, 0, denied()
		}
	}
	path := strings.TrimPrefix(rq.r.URL.Path, adminPath)
	ctx := rq.r.Context()
	if path != "/auth/logout" {
		renewed, err := s.store.renewSession(ctx, rq.sessionDigest, account.expiresAt)
		if err != nil && ctx.Err() == nil {
			slog.Warn("admin session renewal failed", "request_id", rq.id, "error", err)
		}
		if renewed {
			setAdminSessionCookie(rq.w, cookie.Value, s.secureAdminSession(rq.r, account.issuer))
		}
	}
	switch path {
	case "/session":
		if write {
			break
		}
		value := s.sessionView(account)
		value["haierIAMConfigured"] = s.haierIAM != nil
		return value, 200, nil
	case "/auth/logout":
		if rq.r.Method != http.MethodPost {
			break
		}
		_, err := s.store.db.Exec(ctx, "DELETE FROM rulehub_sessions WHERE digest=$1", rq.sessionDigest)
		if err != nil {
			return nil, 0, err
		}
		s.haierGrants.clear(rq.sessionDigest)
		http.SetCookie(rq.w, &http.Cookie{Name: sessionCookie, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: -1, Secure: s.secureAdminSession(rq.r, account.issuer)})
		return body{"loggedOut": true}, 200, nil
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 2 && parts[0] == "catalog" && !write {
		return s.contentCatalog(rq, parts[1])
	}
	if parts[0] == "api-keys" {
		return s.apiKeys(rq, parts)
	}
	if parts[0] == "users" {
		if !rq.admin() {
			return nil, 0, denied()
		}
		return s.platformUsers(rq, parts)
	}
	if len(parts) < 3 || (parts[0] != "tenants" && parts[0] != "records") {
		return nil, 0, missing()
	}
	if runPath, attach, ok := agentRunPath(parts); ok && !rq.detached {
		if attach {
			return s.resumeAgentRun(rq, parts, runPath)
		}
		if rq.r.Method == http.MethodPost && rq.r.Header.Get("Accept") == previewStreamType {
			return nil, 0, s.startAgentRun(rq, runPath)
		}
	}
	scenePreview := rq.r.Method == http.MethodPost && len(parts) == 5 && (parts[2] == "scenes") &&
		(parts[4] == "rule-optimization" || parts[4] == "rule-conclusion-preview")
	// 编写算子由智能体完成，读取所需信息后即结束事务，不在运行期间占用连接。
	scriptDesign := rq.r.Method == http.MethodPost && len(parts) == 4 && parts[2] == "studio" && parts[3] == "script-design"
	scenePreviewHistory := rq.r.Method == http.MethodGet && len(parts) == 5 && (parts[2] == "scenes") &&
		parts[4] == "rule-conclusion-preview"
	topicPreview := rq.r.Method == http.MethodPost && (len(parts) == 4 || len(parts) == 5) && parts[2] == "topics" && parts[len(parts)-1] == "effect-preview"
	topicPreviewHistory := rq.r.Method == http.MethodGet && len(parts) == 5 && parts[2] == "topics" && parts[4] == "effect-preview"
	ruleAction := rq.r.Method == http.MethodPost && len(parts) == 5 && parts[2] == "scenes" && strings.HasPrefix(parts[4], "rule-")
	registryWrite := ruleAction && (parts[4] == "rule-register" || parts[4] == "rule-retire")
	ruleTrial := registryWrite || ruleAction && (parts[4] == "rule-trial" || parts[4] == "rule-compile" || parts[4] == "rule-verify" || parts[4] == "rule-adjust")
	rulePreflight := ruleTrial || rq.r.Method == http.MethodPost && len(parts) == 5 && parts[2] == "scenes" && parts[4] == "validate"
	// 编排建议和语法验证只读取当前目录，不占用租户写锁。
	studioRead := len(parts) == 4 && parts[2] == "studio" && (parts[3] == "check" || parts[3] == "start" || parts[3] == "status" || parts[3] == "cancel" || parts[3] == "script-test")
	// 匿名基址探测不更新最近测试或目录。网络等待期间无需占用租户写锁。
	baseProbe := len(parts) == 4 && parts[2] == "sources" && parts[3] == "test-base-url" && rq.r.Method == http.MethodPost
	// 结构化规则的链路映射只读取配置与结果表登记。
	ruleMapping := rq.r.Method == http.MethodPost && len(parts) == 4 && parts[2] == "structured-rules" && parts[3] == "mapping"
	writesState := write && !scriptDesign && !baseProbe && !studioRead && !scenePreview && !topicPreview && !rulePreflight && !ruleMapping && !(len(parts) == 4 && parts[2] == "datasets" && (parts[3] == "preview" || parts[3] == "sql-draft") && rq.r.Method == http.MethodPost)
	txOptions := pgx.TxOptions{}
	if baseProbe || rulePreflight && !registryWrite || scenePreviewHistory || topicPreviewHistory {
		txOptions.AccessMode = pgx.ReadOnly
	}
	tx, err := s.store.db.BeginTx(ctx, txOptions)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	tenant, err := s.store.load(ctx, tx, parts[1], writesState || registryWrite)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !rq.canOpenScope(tenant)) {
		return nil, 0, missing()
	}
	if err != nil {
		return nil, 0, err
	}
	rq.tx, rq.tenant = tx, tenant
	if ruleTrial {
		if parts[4] != "rule-trial" {
			return s.compileRequest(rq, parts[3], parts[4])
		}
		return s.oracleRuleTrial(rq, parts[3])
	}
	if scriptDesign {
		return s.designScript(rq)
	}
	if scenePreview {
		return s.sceneAgentRequest(rq, parts[2], parts[3], parts[4])
	}
	if scenePreviewHistory {
		return s.getRulePreviewHistory(rq, parts[2], parts[3])
	}
	if topicPreview {
		code := ""
		if len(parts) == 5 {
			code = parts[3]
		}
		return s.topicEffectPreview(rq, code)
	}
	if topicPreviewHistory {
		return s.getTopicPreviewHistory(rq, parts[3])
	}
	data, status, err := s.tenantRequest(rq, parts[2:])
	if err != nil {
		return nil, 0, err
	}
	if writesState && rq.r.Method != http.MethodHead {
		if err := s.store.save(ctx, rq.tx, rq.tenant); err != nil {
			return nil, 0, err
		}
	}
	return data, status, rq.tx.Commit(ctx)
}

func (s *Server) sessionView(a session) body {
	name, role := a.displayName, "user"
	if name == "" {
		name = a.subject
	}
	if a.issuer == "rulehub-local" {
		name = "本地用户"
		if a.platformAdmin {
			name = "本地管理员"
		}
	}
	if a.platformAdmin {
		role = "admin"
	}
	return body{"user": body{"userId": a.user, "name": name, "displayName": name, "role": role, "account": a.subject},
		"contentScope": defaultContentScope, "csrfToken": a.csrf,
		"capabilities": accountCapabilities(a.platformAdmin)}
}

func (s *Server) tenantRequest(rq *request, parts []string) (any, int, error) {
	switch parts[0] {
	case "datasets":
		return s.assetRequest(rq, parts)
	case "studio":
		return s.studioRequest(rq, parts)
	case "owners":
		return s.transferContent(rq, parts)
	case "structured-rules":
		if len(parts) == 2 && parts[1] == "mapping" && rq.r.Method == http.MethodPost {
			return s.structuredRuleMapping(rq)
		}
	case "release-state":
		if len(parts) == 1 && rq.r.Method == http.MethodGet {
			return body{"revision": rq.tenant.ReleaseRevision}, 200, nil
		}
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
	case "parameter-assets":
		return s.parameterAssets(rq, parts)
	case "scenes", "topics", "conclusion-services":
		return s.resources(rq, parts)
	case "callers":
		return s.callers(rq, parts)
	case "chains":
		if len(parts) != 1 || rq.r.Method != http.MethodGet {
			return nil, 0, missing()
		}
		return s.chainCatalog(rq), 200, nil
	case "chain-runs":
		if len(parts) == 1 && rq.r.Method == http.MethodGet {
			return s.chainRuns(rq)
		}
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
