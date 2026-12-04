package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const topicAPI = "/api/v1/topics"

type apiKey struct {
	ID         string                `json:"keyId"`
	Name       string                `json:"name"`
	Prefix     string                `json:"prefix"`
	Topics     map[string]string     `json:"topics"`
	CreatedAt  time.Time             `json:"createdAt"`
	RevokedAt  *time.Time            `json:"revokedAt,omitempty"`
	ExpiresAt  *time.Time            `json:"expiresAt,omitempty"`
	Bindings   map[string]keyBinding `json:"bindings,omitempty"`
	Credential string                `json:"apiKey,omitempty"`
}

const apiKeyColumns = "key_id,label,key_prefix,topic_scopes,created_at,revoked_at,expires_at,bindings"

func scanAPIKey(row pgx.Row) (apiKey, error) {
	var key apiKey
	err := row.Scan(&key.ID, &key.Name, &key.Prefix, &key.Topics, &key.CreatedAt, &key.RevokedAt, &key.ExpiresAt, &key.Bindings)
	return key, err
}

func (s *Server) apiKeys(rq *request, parts []string) (any, int, error) {
	if !rq.admin() {
		return nil, 0, denied()
	}
	ctx, method := rq.r.Context(), rq.r.Method
	if len(parts) == 1 && method == http.MethodGet {
		rows, err := s.store.db.Query(ctx, "SELECT "+apiKeyColumns+" FROM rulehub_api_keys ORDER BY created_at DESC, key_id DESC")
		if err != nil {
			return nil, 0, err
		}
		keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (apiKey, error) { return scanAPIKey(row) })
		if err != nil {
			return nil, 0, err
		}
		return listing(keys), http.StatusOK, nil
	}
	if len(parts) == 1 && method == http.MethodPost {
		return s.createAPIKey(rq)
	}
	if len(parts) == 2 && parts[1] == "metrics" && method == http.MethodGet {
		return s.apiKeyMetrics(rq, "")
	}
	if len(parts) == 2 && parts[1] == "logs" && method == http.MethodGet {
		return s.apiKeyLogs(rq, "")
	}
	if len(parts) == 2 && method == http.MethodDelete {
		key, err := scanAPIKey(s.store.db.QueryRow(ctx, `UPDATE rulehub_api_keys SET revoked_at=COALESCE(revoked_at,now())
			WHERE key_id=$1 RETURNING `+apiKeyColumns, parts[1]))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, 0, missing()
		}
		return key, http.StatusOK, err
	}
	if len(parts) == 3 && (parts[2] == "metrics" || parts[2] == "logs") && method == http.MethodGet {
		var exists bool
		if err := s.store.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM rulehub_api_keys WHERE key_id=$1)`, parts[1]).Scan(&exists); err != nil {
			return nil, 0, err
		}
		if !exists {
			return nil, 0, missing()
		}
		if parts[2] == "metrics" {
			return s.apiKeyMetrics(rq, parts[1])
		}
		return s.apiKeyLogs(rq, parts[1])
	}
	return nil, 0, missing()
}

func (s *Server) createAPIKey(rq *request) (any, int, error) {
	var input struct {
		Name      string            `json:"name"`
		ExpiresAt *time.Time        `json:"expiresAt"`
		Topics    []keyTopicRequest `json:"topics"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	name := strings.TrimSpace(input.Name)
	if name == "" || utf8.RuneCountInString(name) > 100 || strings.ContainsFunc(name, unicode.IsControl) {
		return nil, 0, invalid("名称须为 1 至 100 个字符", "/name")
	}
	if len(input.Topics) < 1 || len(input.Topics) > 100 {
		return nil, 0, invalid("请选择 1 至 100 个已发布的分析主题", "/topics")
	}
	now := time.Now().UTC()
	expiry := now.Add(30 * 24 * time.Hour)
	if input.ExpiresAt != nil {
		expiry = input.ExpiresAt.UTC()
		if !expiry.After(now) || expiry.After(now.Add(90*24*time.Hour)) {
			return nil, 0, invalid("过期时间须在签发后 90 天以内", "/expiresAt")
		}
	}
	ctx := rq.r.Context()
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	topics := make(map[string]string, len(input.Topics))
	bindings := map[string]keyBinding{}
	scopes := map[string]*tenantState{}
	// Acquire tenant write locks in a consistent order when one key spans scopes.
	slices.SortFunc(input.Topics, func(a, b keyTopicRequest) int { return strings.Compare(a.Scope, b.Scope) })
	for _, entry := range input.Topics {
		if !codePattern.MatchString(entry.Scope) || !codePattern.MatchString(entry.Code) || topics[entry.Code] != "" {
			return nil, 0, invalid("主题编码须有效且在同一个 API Key 中唯一", "/topics")
		}
		scope := scopes[entry.Scope]
		if scope == nil {
			scope, err = s.store.load(ctx, tx, entry.Scope, true)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, 0, missing()
			}
			if err != nil {
				return nil, 0, err
			}
			scopes[entry.Scope] = scope
		}
		topic := scope.Resources["topics"][entry.Code]
		if !topicHasAPIOutput(scope, topic) {
			return nil, 0, issue(422, "TOPIC_OUTPUT_UNAVAILABLE", "请为所选主题发布至少一种对外输出", "/topics")
		}
		binding, err := provisionKeyCaller(rq, scope, topic, entry, name)
		if err != nil {
			return nil, 0, err
		}
		bindings[entry.Code] = binding
		topics[entry.Code] = entry.Scope
	}
	for _, scope := range scopes {
		if err := s.store.save(ctx, tx, scope); err != nil {
			return nil, 0, err
		}
	}
	secret := "rh_" + randomToken()
	keyID := "key_" + randomToken()[:16]
	key, err := scanAPIKey(tx.QueryRow(ctx, `INSERT INTO rulehub_api_keys (key_id,secret_digest,key_prefix,label,topic_scopes,created_by,expires_at,bindings)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING `+apiKeyColumns, keyID, digest(secret), secret[:11], name, topics, rq.account.user, expiry, bindings))
	if err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	key.Credential = secret
	rq.w.Header().Set("Cache-Control", "no-store")
	return key, http.StatusCreated, nil
}

func topicHasAPIOutput(scope *tenantState, topic *object) bool {
	return len(topicServiceBindings(scope, topic)) > 0
}

func currentTopicService(t *tenantState, topic *object, kind string) (*object, *version, serviceConfig) {
	var empty serviceConfig
	topicVersion := (reference{"topics", topic.Code, 0}).storedSnapshot(t)
	if topicVersion == nil {
		return nil, nil, empty
	}
	match := func(service *object) (*version, serviceConfig) {
		if service == nil || service.Disabled || service.ManagedTopic != "" && service.ManagedTopic != topic.Code ||
			kind == "rule-services" && service.ManagedTopic != topic.Code {
			return nil, empty
		}
		release := (reference{kind, service.Code, 0}).storedSnapshot(t)
		if release == nil {
			return nil, empty
		}
		cfg, err := configDecode[serviceConfig](release.Config)
		if err != nil || cfg.Topic != topic.Code {
			return nil, empty
		}
		binding := cfg.publishedTopic(t, release)
		if binding == nil || binding.Version != topicVersion.Version {
			return nil, empty
		}
		return release, cfg
	}
	items := t.Resources[kind]
	if release, cfg := match(items[topic.Code]); release != nil {
		return items[topic.Code], release, cfg
	}
	var selected *object
	var release *version
	var config serviceConfig
	for code, item := range items {
		if code == topic.Code {
			continue
		}
		if candidate, cfg := match(item); candidate != nil {
			if selected != nil {
				return nil, nil, empty
			}
			selected, release, config = item, candidate, cfg
		}
	}
	return selected, release, config
}

func (s *Server) topicKeyAccess(rq *request, t *tenantState, keyID, tokenDigest, topicCode, kind string, version int) (*caller, *object, *version, serviceConfig, error) {
	key, err := scanAPIKey(rq.tx.QueryRow(rq.r.Context(), "SELECT "+apiKeyColumns+" FROM rulehub_api_keys WHERE key_id=$1 AND secret_digest=$2", keyID, tokenDigest))
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !key.active(time.Now()) {
		return nil, nil, nil, serviceConfig{}, invalidAPIKey()
	}
	if err != nil {
		return nil, nil, nil, serviceConfig{}, err
	}
	return key.access(rq, t, topicCode, kind, version)
}

func invalidAPIKey() *problem {
	return issue(401, "INVALID_API_KEY", "API Key 无效、已过期或已撤销", "")
}

func (k apiKey) active(now time.Time) bool {
	return k.RevokedAt == nil && (k.ExpiresAt == nil || now.Before(*k.ExpiresAt))
}

// Inspect only the cursor for dispatch. The selected handler validates the complete
// request, including the cursor's caller, service, expiry and parameters.
func (s *Server) topicReadVersion(rq *request, kind string) (int, error) {
	query := rq.r.URL.Query()
	if values, found := query["serviceVersion"]; found {
		if len(values) != 1 {
			return 0, invalid("请指定一个服务版本", "/serviceVersion")
		}
		if values[0] != "latest" {
			if v, ok := positive(values[0]); ok {
				return v, nil
			}
			return 0, invalid("服务版本须为正整数或 latest", "/serviceVersion")
		}
	}
	cursor := query.Get("cursor")
	if kind == "data-services" && rq.r.Method == http.MethodPost {
		data, err := io.ReadAll(http.MaxBytesReader(rq.w, rq.r.Body, adminJSONLimit))
		if err != nil {
			return 0, invalid("查询请求过大或无法读取", "")
		}
		rq.r.Body = io.NopCloser(bytes.NewReader(data))
		var request struct {
			Page struct {
				Cursor string `json:"cursor"`
			} `json:"page"`
		}
		if json.Unmarshal(data, &request) == nil {
			cursor = request.Page.Cursor
		}
	}
	if cursor == "" {
		return 0, nil
	}
	state, err := s.parseCursor(cursor)
	return state.Version, err
}

func (s *Server) externalTopic(rq *request) (result body, resultErr error) {
	auth := strings.Fields(rq.r.Header.Get("Authorization"))
	credential := rq.r.Header.Get("X-API-Key")
	const keyLength = len("rh_") + 43
	if credential == "" && len(auth) == 2 && strings.EqualFold(auth[0], "Bearer") {
		credential = auth[1]
	}
	noKey := invalidAPIKey()
	if len(credential) != keyLength || !strings.HasPrefix(credential, "rh_") {
		return nil, noKey
	}
	return s.externalTopicDigest(rq, digest(credential))
}

// The worker resolves the original Key server-side for each attempt. External
// requests can enter this path only after presenting the full credential.
func (s *Server) externalTopicDigest(rq *request, tokenDigest string) (result body, resultErr error) {
	noKey := invalidAPIKey()
	start := time.Now().UTC()
	path := strings.TrimPrefix(rq.r.URL.Path, topicAPI)
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	topicCode := ""
	if codePattern.MatchString(parts[0]) {
		topicCode = parts[0]
	}
	operation := "unknown"
	if len(parts) >= 2 && slices.Contains([]string{"rules", "data", "conclusions"}, parts[1]) {
		operation = parts[1]
		if len(parts) == 3 && parts[2] == "parameters" && operation != "rules" {
			operation += "/parameters"
		} else if len(parts) == 3 && operation == "rules" && codePattern.MatchString(parts[2]) {
			operation += "/" + parts[2]
		}
	}

	ctx := rq.r.Context()
	key, err := scanAPIKey(s.store.db.QueryRow(ctx, "SELECT "+apiKeyColumns+" FROM rulehub_api_keys WHERE secret_digest=$1", tokenDigest))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, noKey
	}
	if err != nil {
		return nil, err
	}
	keyID := key.ID
	if rq.agentJob == nil {
		defer func() { s.logAPIKeyCall(rq, keyID, topicCode, operation, start, result, resultErr) }()
	}
	if !key.active(time.Now()) {
		return nil, noKey
	}
	discovery := rq.r.Method == http.MethodGet && (path == "" || path == "/")
	if !discovery && topicCode == "" {
		return nil, invalid("请在接口路径中指定分析主题编码", "/topicCode")
	}
	scope := key.Topics[topicCode]
	if !discovery && scope == "" {
		return nil, denied()
	}
	releaseQuota, err := s.acquireAgentQuota(ctx, keyID, rq.agentJob == nil)
	if err != nil {
		return nil, err
	}
	defer releaseQuota()
	if discovery {
		operation = "discovery"
		return s.discoverKeyTopics(rq, key)
	}

	if len(parts) == 3 && parts[1] == "jobs" && rq.r.Method == http.MethodGet {
		operation = "jobs"
		return s.agentJobStatus(rq, key, scope, topicCode, parts[2])
	}
	if len(parts) == 3 && parts[1] == "executions" && rq.r.Method == http.MethodGet && strings.HasPrefix(parts[2], "run_") && codePattern.MatchString(parts[2]) {
		operation = "executions"
		return s.getAgentExecution(rq, keyID, scope, topicCode, parts[2], tokenDigest)
	}
	if len(parts) < 2 || len(parts) > 3 {
		return nil, missing()
	}
	kind := map[string]string{"rules": "rule-services", "data": "data-services", "conclusions": "conclusion-services"}[parts[1]]
	contract := len(parts) == 2 && parts[1] == "openapi.json" && rq.r.Method == http.MethodGet
	if kind == "" && !contract {
		return nil, missing()
	}
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	t, err := s.store.load(ctx, tx, scope, false)
	if err != nil {
		return nil, err
	}
	rq.tenant, rq.tx = t, tx
	if contract {
		operation = "openapi"
		return s.keyOpenAPI(rq, key, topicCode)
	}
	explicit, err := s.topicReadVersion(rq, kind)
	if err != nil {
		return nil, err
	}
	c, service, release, config, err := key.access(rq, t, topicCode, kind, explicit)
	if err != nil {
		return nil, err
	}
	rq.apiKeyID, rq.apiTopicCode = keyID, topicCode
	allowed := []int{release.Version}
	explicit = release.Version
	if rq.agentJob != nil && service.Code != rq.agentJob.serviceCode {
		return nil, denied()
	}
	if len(parts) == 2 && rq.r.Method == http.MethodPost && (parts[1] == "data" || parts[1] == "conclusions") && strings.EqualFold(strings.TrimSpace(rq.r.Header.Get("Prefer")), "respond-async") {
		return s.enqueueAgentJob(rq, key, scope, topicCode, parts[1], service.Code, explicit)
	}
	defer func() {
		if resultErr != nil {
			return
		}
		latest, err := s.store.load(ctx, tx, scope, false)
		if err == nil {
			var current *caller
			var currentService *object
			current, currentService, _, _, err = s.topicKeyAccess(rq, latest, keyID, tokenDigest, topicCode, kind, explicit)
			if err == nil && (currentService.Code != service.Code || s.dataGrantScope(latest, current.Data) != s.dataGrantScope(t, c.Data)) {
				err = denied()
			}
			if err == nil {
				verification := request{tenant: latest}
				err = verification.useReleaseManifest(release)
			}
		}
		if err == nil {
			err = s.recordAgentResult(rq, keyID, topicCode, operation, service.Code, release, c, result)
		}
		if err != nil {
			result, resultErr = nil, err
		}
	}()

	switch {
	case kind == "rule-services" && len(parts) == 2 && rq.r.Method == http.MethodGet:
		return s.ruleList(rq, c, service, allowed, explicit)
	case kind == "rule-services" && len(parts) == 3 && codePattern.MatchString(parts[2]) && rq.r.Method == http.MethodPost:
		return s.readRules(rq, c, service, allowed, explicit, parts[2])
	case kind != "rule-services" && len(parts) == 3 && parts[2] == "parameters" && rq.r.Method == http.MethodGet:
		return s.serviceSearchContract(rq, service, allowed, explicit, topicCode)
	case len(parts) == 2 && kind == "conclusion-services" && rq.r.Method == http.MethodPost:
		return s.queryRuleResults(rq, c, service, allowed, explicit, topicCode, tokenDigest, outputConclusions)
	case len(parts) == 2 && kind == "data-services" && rq.r.Method == http.MethodPost:
		if !config.hasVerifiedOutput() {
			return s.queryData(rq, c, service, allowed, explicit, topicCode, tokenDigest)
		}
		return s.queryRuleResults(rq, c, service, allowed, explicit, topicCode, tokenDigest, outputData)
	default:
		return nil, missing()
	}
}

func topicAPIPath(code string) string { return topicAPI + "/" + url.PathEscape(code) }

func (s *Server) logAPIKeyCall(rq *request, keyID, topic, operation string, started time.Time, result body, callErr error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(rq.r.Context()), 2*time.Second)
	defer cancel()
	status := http.StatusOK
	if rq.status != 0 {
		status = rq.status
	}
	var errorCode any
	if callErr != nil {
		p := asProblem(callErr)
		status, errorCode = p.Status, p.Code
	}
	method := rq.r.Method
	if len(method) > 20 {
		method = "OTHER"
	}
	_, err := s.store.db.Exec(ctx, `INSERT INTO rulehub_api_key_calls
		(request_id,key_id,topic_code,operation,method,service_version,topic_version,status,error_code,duration_ms,called_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, rq.id, keyID, topic, operation, method,
		result["serviceVersion"], result["topicVersion"], status, errorCode, time.Since(started).Milliseconds(), started)
	if err != nil {
		slog.Error("API Key call log unavailable", "requestId", rq.id)
	}
}

func (s *Server) apiKeyLogs(rq *request, keyID string) (any, int, error) {
	ctx := rq.r.Context()
	var cursorTime *time.Time
	var cursorID string
	query := rq.r.URL.Query()
	if supplied := query.Get("cursor"); supplied != "" {
		stamp, id, ok := strings.Cut(supplied, "|")
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil || !ok || !codePattern.MatchString(id) {
			return nil, 0, invalidCursor()
		}
		cursorTime, cursorID = &at, id
	}
	const pageSize = 50
	rows, err := s.store.db.Query(ctx, `SELECT request_id,key_id,topic_code,operation,method,service_version,topic_version,
		status,error_code,duration_ms,called_at FROM rulehub_api_key_calls
		WHERE ($1='' OR key_id=$1) AND ($2='' OR request_id=$2)
		  AND ($3::timestamptz IS NULL OR (called_at,request_id)<($3,$4))
		ORDER BY called_at DESC,request_id DESC LIMIT $5`, keyID, query.Get("requestId"), cursorTime, cursorID, pageSize+1)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	items := []body{}
	var cursor any
	var lastTime time.Time
	var lastID string
	for rows.Next() {
		if len(items) == pageSize {
			cursor = lastTime.Format(time.RFC3339Nano) + "|" + lastID
			break
		}
		var id, rowKeyID, topic, operation, method string
		var errorCode *string
		var serviceVersion, topicVersion *int
		var status int
		var duration int64
		var at time.Time
		if err := rows.Scan(&id, &rowKeyID, &topic, &operation, &method, &serviceVersion, &topicVersion, &status, &errorCode, &duration, &at); err != nil {
			return nil, 0, err
		}
		items = append(items, body{"requestId": id, "keyId": rowKeyID, "topicCode": topic, "operation": operation, "method": method,
			"serviceVersion": serviceVersion, "topicVersion": topicVersion, "status": status, "errorCode": errorCode,
			"durationMs": duration, "calledAt": at})
		lastTime, lastID = at, id
	}
	return body{"items": items, "nextCursor": cursor}, http.StatusOK, rows.Err()
}
