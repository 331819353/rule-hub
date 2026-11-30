package platform

import (
	"context"
	"errors"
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
	ID         string            `json:"keyId"`
	Name       string            `json:"name"`
	Prefix     string            `json:"prefix"`
	Topics     map[string]string `json:"topics"`
	CreatedAt  time.Time         `json:"createdAt"`
	RevokedAt  *time.Time        `json:"revokedAt,omitempty"`
	Credential string            `json:"apiKey,omitempty"`
}

const apiKeyColumns = "key_id,label,key_prefix,topic_scopes,created_at,revoked_at"

func scanAPIKey(row pgx.Row) (apiKey, error) {
	var key apiKey
	err := row.Scan(&key.ID, &key.Name, &key.Prefix, &key.Topics, &key.CreatedAt, &key.RevokedAt)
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
	if len(parts) == 3 && parts[2] == "logs" && method == http.MethodGet {
		return s.apiKeyLogs(rq, parts[1])
	}
	return nil, 0, missing()
}

func (s *Server) createAPIKey(rq *request) (any, int, error) {
	var input struct {
		Name   string `json:"name"`
		Topics []struct {
			Code  string `json:"code"`
			Scope string `json:"scope"`
		} `json:"topics"`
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
	ctx := rq.r.Context()
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	topics := make(map[string]string, len(input.Topics))
	scopes := map[string]*tenantState{}
	for _, entry := range input.Topics {
		if !codePattern.MatchString(entry.Scope) || !codePattern.MatchString(entry.Code) || topics[entry.Code] != "" {
			return nil, 0, invalid("主题编码须有效且在同一个 API Key 中唯一", "/topics")
		}
		scope := scopes[entry.Scope]
		if scope == nil {
			scope, err = s.store.load(ctx, tx, entry.Scope, false)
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
		topics[entry.Code] = entry.Scope
	}
	secret := "rh_" + randomToken()
	keyID := "key_" + randomToken()[:16]
	key, err := scanAPIKey(tx.QueryRow(ctx, `INSERT INTO rulehub_api_keys (key_id,secret_digest,key_prefix,label,topic_scopes,created_by)
		VALUES ($1,$2,$3,$4,$5,$6) RETURNING `+apiKeyColumns, keyID, digest(secret), secret[:11], name, topics, rq.account.user))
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
	return topic != nil && scope.Status != "frozen" && slices.ContainsFunc(topicOutputKinds, func(kind string) bool {
		service, _, _ := currentTopicService(scope, topic, kind)
		return service != nil
	})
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
		binding := cfg.topicReference().storedSnapshot(t)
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

func (s *Server) topicKeyAccess(rq *request, t *tenantState, keyID, tokenDigest, topicCode, kind string) (*caller, *object, *version, serviceConfig, error) {
	var empty serviceConfig
	var permitted bool
	err := rq.tx.QueryRow(rq.r.Context(), `SELECT revoked_at IS NULL AND (topic_scopes->>$3=$4) IS TRUE
		FROM rulehub_api_keys WHERE key_id=$1 AND secret_digest=$2`, keyID, tokenDigest, topicCode, t.ID).Scan(&permitted)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !permitted {
		return nil, nil, nil, empty, denied()
	}
	if err != nil {
		return nil, nil, nil, empty, err
	}
	topic := t.Resources["topics"][topicCode]
	if t.Status == "frozen" || topic == nil {
		return nil, nil, nil, empty, missing()
	}
	service, release, cfg := currentTopicService(t, topic, kind)
	if release == nil {
		return nil, nil, nil, empty, missing()
	}
	capability := objectTypes[kind]
	serviceKey := capability + "/" + service.Code
	view := *rq
	view.tenant, view.ownerMode = t, true
	c := &caller{ID: keyID, Status: "active", Services: map[string][]int{serviceKey: {release.Version}},
		Outputs: map[string][]serviceOutput{serviceKey: availableOutputs(capability)}, Data: view.dataGrantsFor(topic.OwnerID, false)}
	return c, service, release, cfg, nil
}

func (s *Server) externalTopic(rq *request) (result body, resultErr error) {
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
	auth := strings.Fields(rq.r.Header.Get("Authorization"))
	credential := rq.r.Header.Get("X-API-Key")
	const keyLength = len("rh_") + 43
	if credential == "" && len(auth) == 2 && strings.EqualFold(auth[0], "Bearer") {
		credential = auth[1]
	}
	noKey := issue(401, "INVALID_API_KEY", "API Key 无效或已撤销", "")
	if len(credential) != keyLength || !strings.HasPrefix(credential, "rh_") {
		return nil, noKey
	}
	tokenDigest := digest(credential)
	ctx := rq.r.Context()
	var keyID, scope string
	var revoked bool
	err := s.store.db.QueryRow(ctx, `SELECT key_id,COALESCE(topic_scopes->>$2,''),revoked_at IS NOT NULL
		FROM rulehub_api_keys WHERE secret_digest=$1`, tokenDigest, topicCode).Scan(&keyID, &scope, &revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, noKey
	}
	if err != nil {
		return nil, err
	}
	defer func() { s.logAPIKeyCall(rq, keyID, topicCode, operation, start, result, resultErr) }()
	if revoked {
		return nil, noKey
	}
	if topicCode == "" {
		return nil, invalid("请在接口路径中指定分析主题编码", "/topicCode")
	}
	if scope == "" {
		return nil, denied()
	}
	if len(parts) < 2 || len(parts) > 3 {
		return nil, missing()
	}
	kind := map[string]string{"rules": "rule-services", "data": "data-services", "conclusions": "conclusion-services"}[parts[1]]
	if kind == "" {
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
	c, service, release, config, err := s.topicKeyAccess(rq, t, keyID, tokenDigest, topicCode, kind)
	if err != nil {
		return nil, err
	}
	rq.apiKeyID, rq.apiTopicCode = keyID, topicCode
	allowed := []int{release.Version}
	explicit := 0
	if values, found := rq.r.URL.Query()["serviceVersion"]; found {
		valid := false
		if len(values) == 1 {
			explicit, valid = positive(values[0])
		}
		if !valid {
			return nil, invalid("服务版本须为正整数", "/serviceVersion")
		}
		if explicit != release.Version {
			return nil, denied()
		}
	}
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
			return s.queryData(rq, c, service, allowed, explicit, topicCode)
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
	if keyID != "" {
		var exists bool
		if err := s.store.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM rulehub_api_keys WHERE key_id=$1)`, keyID).Scan(&exists); err != nil {
			return nil, 0, err
		}
		if !exists {
			return nil, 0, missing()
		}
	}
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
