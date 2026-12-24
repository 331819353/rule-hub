package platform

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const topicAPI = "/api/v1/topics"

type apiKey struct {
	ID            string                `json:"keyId"`
	Name          string                `json:"name"`
	Username      string                `json:"username,omitempty"`
	Prefix        string                `json:"prefix"`
	Topics        map[string]string     `json:"topics"`
	CreatedAt     time.Time             `json:"createdAt"`
	RevokedAt     *time.Time            `json:"revokedAt,omitempty"`
	ExpiresAt     *time.Time            `json:"expiresAt"`
	TokenVersion  int                   `json:"tokenVersion"`
	Bindings      map[string]keyBinding `json:"bindings,omitempty"`
	Password      string                `json:"password,omitempty"`
	TokenEndpoint string                `json:"tokenEndpoint,omitempty"`
	// MCPShared 表示对外 MCP 使用这份授权，同时最多一份。
	MCPShared bool `json:"mcpShared,omitempty"`
}

const apiKeyColumns = "key_id,label,COALESCE(username,''),key_prefix,topic_scopes,created_at,revoked_at,expires_at,token_version,bindings,mcp_shared"

func scanAPIKey(row pgx.Row) (apiKey, error) {
	var key apiKey
	err := row.Scan(&key.ID, &key.Name, &key.Username, &key.Prefix, &key.Topics, &key.CreatedAt, &key.RevokedAt, &key.ExpiresAt, &key.TokenVersion, &key.Bindings, &key.MCPShared)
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
		return s.revokeAPIKey(rq, parts[1])
	}
	if len(parts) == 2 && method == http.MethodPatch {
		return s.updateAPIKey(rq, parts[1])
	}
	if len(parts) == 3 && parts[2] == "reset-password" && method == http.MethodPost {
		return s.resetAPIKeyPassword(rq, parts[1])
	}
	if len(parts) == 3 && parts[2] == "mcp" && method == http.MethodGet {
		return s.mcpAccess(rq, parts[1], nil)
	}
	if len(parts) == 5 && parts[2] == "mcp" && method == http.MethodGet {
		return s.mcpAccess(rq, parts[1], &mcpTarget{Kind: parts[3], Code: parts[4]})
	}
	if len(parts) == 3 && parts[2] == "mcp" && (method == http.MethodPost || method == http.MethodDelete) {
		return s.shareMCP(rq, parts[1], method == http.MethodPost)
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
		Username  string            `json:"username"`
		Password  string            `json:"password"`
		ExpiresAt *time.Time        `json:"expiresAt"` // ignored; credentials are always long-lived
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
		return nil, 0, invalid("请选择 1 至 100 个已开放对外接口的对象", "/topics")
	}
	username := strings.TrimSpace(input.Username)
	if username == "" {
		username = generateAPIUsername()
	} else if !apiUsernamePattern.MatchString(username) {
		return nil, 0, invalid("换票账号须为 3 至 64 位字母、数字或 . _ - 组合", "/username")
	}
	password := input.Password
	if password == "" {
		password = generateAPIPassword()
	} else if err := validateCustomPassword(password); err != nil {
		return nil, 0, err
	}
	passwordHash, err := hashPassword(password)
	if err != nil {
		return nil, 0, err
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
		if err := entry.normalize(); err != nil {
			return nil, 0, err
		}
		if topics[entry.Code] != "" {
			return nil, 0, invalid("同一类对象的编码在同一个 API Key 中须唯一", "/topics")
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
		topic := scope.subject(entry.Code)
		if !topicHasAPIOutput(scope, topic) {
			return nil, 0, issue(422, "TOPIC_OUTPUT_UNAVAILABLE", "所选对象还没有对外开放的发行版，请先在发行管理中发布", "/topics")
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
	keyID := "key_" + randomToken()[:16]
	prefix := username
	if len(prefix) > 16 {
		prefix = prefix[:16]
	}
	internalDigest := digest("key:" + keyID + ":" + randomToken())
	key, err := scanAPIKey(tx.QueryRow(ctx, `INSERT INTO rulehub_api_keys
		(key_id,secret_digest,key_prefix,label,topic_scopes,created_by,expires_at,bindings,username,password_hash,token_version)
		VALUES ($1,$2,$3,$4,$5,$6,NULL,$7,$8,$9,1) RETURNING `+apiKeyColumns,
		keyID, internalDigest, prefix, name, topics, rq.account.user, bindings, username, passwordHash))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && strings.Contains(pgErr.ConstraintName, "username") {
			return nil, 0, issue(http.StatusConflict, "USERNAME_TAKEN", "该换票账号已被占用，请更换账号名称", "/username")
		}
		return nil, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	key.Password = password
	key.TokenEndpoint = authTokenPath
	rq.w.Header().Set("Cache-Control", "no-store")
	return key, http.StatusCreated, nil
}

func (s *Server) updateAPIKey(rq *request, keyID string) (any, int, error) {
	var input struct {
		Name   *string           `json:"name"`
		Topics []keyTopicRequest `json:"topics"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	ctx := rq.r.Context()
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	existing, err := scanAPIKey(tx.QueryRow(ctx, `SELECT `+apiKeyColumns+` FROM rulehub_api_keys WHERE key_id=$1 FOR UPDATE`, keyID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, missing()
	}
	if err != nil {
		return nil, 0, err
	}
	if existing.RevokedAt != nil {
		return nil, 0, issue(http.StatusConflict, "KEY_REVOKED", "已撤销的凭据无法修改", "")
	}
	name := existing.Name
	if input.Name != nil {
		name = strings.TrimSpace(*input.Name)
		if name == "" || utf8.RuneCountInString(name) > 100 || strings.ContainsFunc(name, unicode.IsControl) {
			return nil, 0, invalid("名称须为 1 至 100 个字符", "/name")
		}
	}
	nextTopics := existing.Topics
	nextBindings := existing.Bindings
	if input.Topics != nil {
		if len(input.Topics) < 1 || len(input.Topics) > 100 {
			return nil, 0, invalid("请选择 1 至 100 个已开放对外接口的对象", "/topics")
		}
		scopeSet := map[string]bool{}
		for _, sc := range existing.Topics {
			if sc != "" {
				scopeSet[sc] = true
			}
		}
		for i := range input.Topics {
			if err := input.Topics[i].normalize(); err != nil {
				return nil, 0, err
			}
			scopeSet[input.Topics[i].Scope] = true
		}
		scopeIDs := make([]string, 0, len(scopeSet))
		for sc := range scopeSet {
			scopeIDs = append(scopeIDs, sc)
		}
		slices.Sort(scopeIDs)
		scopes := map[string]*tenantState{}
		for _, sc := range scopeIDs {
			loaded, loadErr := s.store.load(ctx, tx, sc, true)
			if errors.Is(loadErr, pgx.ErrNoRows) {
				return nil, 0, missing()
			}
			if loadErr != nil {
				return nil, 0, loadErr
			}
			scopes[sc] = loaded
		}
		nextTopics = make(map[string]string, len(input.Topics))
		nextBindings = make(map[string]keyBinding, len(input.Topics))
		for _, entry := range input.Topics {
			if nextTopics[entry.Code] != "" {
				return nil, 0, invalid("同一类对象的编码在同一个 API Key 中须唯一", "/topics")
			}
			scope := scopes[entry.Scope]
			topic := scope.subject(entry.Code)
			if !topicHasAPIOutput(scope, topic) {
				return nil, 0, issue(422, "TOPIC_OUTPUT_UNAVAILABLE", "所选对象还没有对外开放的发行版，请先在发行管理中发布", "/topics")
			}
			if prevBinding, kept := existing.Bindings[entry.Code]; kept && existing.Topics[entry.Code] == entry.Scope && (entry.CallerID == "" || entry.CallerID == prevBinding.CallerID) && prevBinding.sameReleases(entry.Versions) {
				nextBindings[entry.Code] = prevBinding
				nextTopics[entry.Code] = entry.Scope
				continue
			}
			binding, provErr := provisionKeyCaller(rq, scope, topic, entry, name)
			if provErr != nil {
				return nil, 0, provErr
			}
			nextBindings[entry.Code] = binding
			nextTopics[entry.Code] = entry.Scope
		}
		// 清理已移除主题的机器账号；更换发行版会重新签发机器账号，旧账号同样清理。
		removed := apiKey{Name: existing.Name, Topics: map[string]string{}, Bindings: map[string]keyBinding{}}
		for oldCode, oldScope := range existing.Topics {
			if nextTopics[oldCode] != oldScope || nextBindings[oldCode].CallerID != existing.Bindings[oldCode].CallerID {
				removed.Topics[oldCode] = oldScope
				removed.Bindings[oldCode] = existing.Bindings[oldCode]
			}
		}
		for _, scope := range scopes {
			revokeKeyCallers(scope, removed)
			if err := s.store.save(ctx, tx, scope); err != nil {
				return nil, 0, err
			}
		}
	}
	updated, err := scanAPIKey(tx.QueryRow(ctx, `UPDATE rulehub_api_keys
		SET label=$2, topic_scopes=$3, bindings=$4
		WHERE key_id=$1 AND revoked_at IS NULL RETURNING `+apiKeyColumns,
		keyID, name, nextTopics, nextBindings))
	if err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	return updated, http.StatusOK, nil
}

func (s *Server) resetAPIKeyPassword(rq *request, keyID string) (any, int, error) {
	var input struct {
		Password string `json:"password"`
	}
	if rq.r.Body != nil && rq.r.ContentLength != 0 {
		if err := rq.decode(&input); err != nil {
			return nil, 0, err
		}
	}
	password := input.Password
	if password == "" {
		password = generateAPIPassword()
	} else if err := validateCustomPassword(password); err != nil {
		return nil, 0, err
	}
	passwordHash, err := hashPassword(password)
	if err != nil {
		return nil, 0, err
	}
	fallbackUsername := generateAPIUsername()
	ctx := rq.r.Context()
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	var existing apiKey
	existing, err = scanAPIKey(tx.QueryRow(ctx, `SELECT `+apiKeyColumns+` FROM rulehub_api_keys WHERE key_id=$1 FOR UPDATE`, keyID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, missing()
	}
	if err != nil {
		return nil, 0, err
	}
	if existing.RevokedAt != nil {
		return nil, 0, issue(http.StatusConflict, "KEY_REVOKED", "已撤销的凭据无法重置密码", "")
	}
	key, err := scanAPIKey(tx.QueryRow(ctx, `UPDATE rulehub_api_keys
		SET password_hash=$2, token_version=token_version+1, expires_at=NULL,
		    username=COALESCE(NULLIF(username,''), $3),
		    key_prefix=CASE WHEN COALESCE(username,'')='' THEN LEFT($3, 16) ELSE key_prefix END
		WHERE key_id=$1 AND revoked_at IS NULL RETURNING `+apiKeyColumns,
		keyID, passwordHash, fallbackUsername))
	if err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	rq.w.Header().Set("Cache-Control", "no-store")
	return body{
		"keyId":         key.ID,
		"name":          key.Name,
		"username":      key.Username,
		"password":      password,
		"tokenVersion":  key.TokenVersion,
		"tokenEndpoint": authTokenPath,
	}, http.StatusOK, nil
}

func (s *Server) revokeAPIKey(rq *request, keyID string) (any, int, error) {
	ctx := rq.r.Context()
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	key, err := scanAPIKey(tx.QueryRow(ctx, `UPDATE rulehub_api_keys
		SET revoked_at=COALESCE(revoked_at,now()), token_version=token_version+1
		WHERE key_id=$1 RETURNING `+apiKeyColumns, keyID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, missing()
	}
	if err != nil {
		return nil, 0, err
	}
	scopeIDs := make([]string, 0, len(key.Topics))
	for _, scopeID := range key.Topics {
		if scopeID != "" && !slices.Contains(scopeIDs, scopeID) {
			scopeIDs = append(scopeIDs, scopeID)
		}
	}
	slices.Sort(scopeIDs)
	for _, scopeID := range scopeIDs {
		scope, err := s.store.load(ctx, tx, scopeID, true)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, 0, err
		}
		if revokeKeyCallers(scope, key) {
			view := *rq
			view.tenant = scope
			view.audit("caller.revokeTopicKey", key.ID)
			if err := s.store.save(ctx, tx, scope); err != nil {
				return nil, 0, err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	return key, http.StatusOK, nil
}

func topicHasAPIOutput(scope *tenantState, topic *object) bool {
	return len(topicServiceBindings(scope, topic)) > 0
}

func currentTopicService(t *tenantState, topic *object, kind string) (*object, *version, serviceConfig) {
	var empty serviceConfig
	topicVersion := subjectReference(topic.Code, 0).storedSnapshot(t)
	if topicVersion == nil {
		return nil, nil, empty
	}
	match := func(service *object) (*version, serviceConfig) {
		if service == nil || service.Disabled || service.ManagedTopic != "" && service.ManagedTopic != topic.Code {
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
		// 受管服务的 Release 独立于主题的内部版本；其他服务仍须指向主题的当前版本。
		if binding == nil || service.ManagedTopic == "" && binding.Version != topicVersion.Version {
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

func (s *Server) topicKeyAccess(rq *request, t *tenantState, keyID string, tokenVersion int, topicCode, kind string, version int) (*caller, *object, *version, serviceConfig, error) {
	key, err := scanAPIKey(rq.tx.QueryRow(rq.r.Context(), "SELECT "+apiKeyColumns+" FROM rulehub_api_keys WHERE key_id=$1", keyID))
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (!key.active() || (tokenVersion > 0 && key.TokenVersion != tokenVersion)) {
		return nil, nil, nil, serviceConfig{}, invalidTicket()
	}
	if err != nil {
		return nil, nil, nil, serviceConfig{}, err
	}
	return key.access(rq, t, topicCode, kind, version)
}

func (k apiKey) active() bool {
	return k.RevokedAt == nil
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
	if cursor == "" {
		return 0, nil
	}
	state, err := s.parseCursor(cursor)
	return state.Version, err
}

func (s *Server) externalTopic(rq *request) (result body, resultErr error) {
	_, parts, ok := parseSubjectPath(rq.r.URL.Path)
	if !ok {
		return nil, missing()
	}
	// 旧的规则接口已下线。
	if len(parts) >= 2 && parts[1] == "rules" {
		return nil, missing()
	}
	credential := extractBearerOrAPIKey(rq.r)
	if credential == "" {
		return nil, invalidTicket()
	}
	claims, err := s.parseTicket(credential, time.Now())
	if err != nil {
		return nil, err
	}
	result, resultErr = s.externalTopicKey(rq, claims.KeyID, claims.TokenVersion)
	// 调用日志已按统一的字段写入，之后再换成单元或数据集自己的字段名称。
	nameSubjectFields(rq.r.URL.Path, result)
	return result, resultErr
}

// externalTopicKey authenticates an active long-lived API Key by its verified
// ticket claims (keyID + tokenVersion) or server-side async worker identity.
func (s *Server) externalTopicKey(rq *request, keyID string, tokenVersion int) (result body, resultErr error) {
	start := time.Now().UTC()
	subject, parts, ok := parseSubjectPath(rq.r.URL.Path)
	if !ok {
		return nil, missing()
	}
	// 旧的规则接口已下线。
	if len(parts) >= 2 && parts[1] == "rules" {
		return nil, missing()
	}
	topicCode := ""
	if codePattern.MatchString(parts[0]) {
		topicCode = subjectKey(subject, parts[0])
	}
	operation := "unknown"
	output := serviceOutput("")
	if len(parts) >= 2 {
		output = serviceOutput(parts[1])
	}
	if _, ok := outputResultTypes[output]; ok {
		operation = parts[1]
		if len(parts) == 3 && parts[2] == "parameters" {
			operation += "/parameters"
		}
	}

	ctx := rq.r.Context()
	key, err := scanAPIKey(s.store.db.QueryRow(ctx, "SELECT "+apiKeyColumns+" FROM rulehub_api_keys WHERE key_id=$1", keyID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, invalidTicket()
	}
	if err != nil {
		return nil, err
	}
	defer func() {
		// 后台任务提交时已记过一次调用，这里只补记失败与改用备用结论的情况；因限流重新排队的不算失败。
		// 平台生成成品的任务不是调用方发起的，不写入凭据的调用日志，失败原因见服务日志。
		if rq.agentJob != nil && rq.agentJob.purpose == jobPurposeProduct {
			return
		}
		if rq.agentJob == nil || resultErr == nil && rq.degraded.text() != nil || resultErr != nil && asProblem(resultErr).Status != http.StatusTooManyRequests {
			s.logAPIKeyCall(rq, key.ID, topicCode, operation, start, result, resultErr)
		}
	}()
	if !key.active() || (tokenVersion > 0 && key.TokenVersion != tokenVersion) {
		return nil, invalidTicket()
	}
	discovery := rq.r.Method == http.MethodGet && len(parts) == 1 && parts[0] == ""
	if !discovery && topicCode == "" {
		return nil, invalid("请在接口路径中指定"+subjectNames[subject]+"编码", "/"+subject+"Code")
	}
	scope := key.Topics[topicCode]
	if !discovery && scope == "" {
		return nil, denied()
	}
	// 生成成品的任务不占用凭据的并发配额，它由单独的执行进程逐个处理。
	if rq.agentJob == nil || rq.agentJob.purpose != jobPurposeProduct {
		releaseQuota, err := s.acquireAgentQuota(ctx, key.ID, rq.agentJob == nil)
		if err != nil {
			return nil, err
		}
		defer releaseQuota()
	}
	if discovery {
		operation = "discovery"
		return s.discoverKeyTopics(rq, key, subject)
	}

	if len(parts) == 3 && parts[1] == "jobs" && rq.r.Method == http.MethodGet {
		operation = "jobs"
		return s.agentJobStatus(rq, key, scope, topicCode, parts[2])
	}
	if len(parts) == 3 && parts[1] == "executions" && rq.r.Method == http.MethodGet && strings.HasPrefix(parts[2], "run_") && codePattern.MatchString(parts[2]) {
		operation = "executions"
		return s.getAgentExecution(rq, key.ID, key.TokenVersion, scope, topicCode, parts[2], false)
	}
	// 数据接口翻页：读取已保存的结果，不重新查数和加工。
	if len(parts) == 3 && output == outputData && rq.r.Method == http.MethodGet && strings.HasPrefix(parts[2], "run_") && codePattern.MatchString(parts[2]) {
		return s.getAgentExecution(rq, key.ID, key.TokenVersion, scope, topicCode, parts[2], true)
	}
	if len(parts) < 2 || len(parts) > 3 {
		return nil, missing()
	}
	kind := outputServiceKind(parts[1])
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
	c, service, release, _, err := key.access(rq, t, topicCode, kind, explicit)
	if err != nil {
		return nil, err
	}
	rq.apiKeyID, rq.apiTopicCode, rq.apiTokenVersion = key.ID, topicCode, key.TokenVersion
	allowed := []int{release.Version}
	explicit = release.Version
	if rq.agentJob != nil && service.Code != rq.agentJob.serviceCode {
		return nil, denied()
	}
	if len(parts) == 2 && rq.r.Method == http.MethodPost && kind != "" && strings.EqualFold(strings.TrimSpace(rq.r.Header.Get("Prefer")), "respond-async") {
		return s.enqueueAgentJob(rq, key, scope, topicCode, parts[1], service.Code, explicit)
	}
	defer func() {
		if resultErr != nil || rq.executionRecorded {
			return
		}
		latest, err := s.store.load(ctx, tx, scope, false)
		if err == nil {
			var current *caller
			var currentService *object
			current, currentService, _, _, err = s.topicKeyAccess(rq, latest, key.ID, key.TokenVersion, topicCode, kind, explicit)
			if err == nil && (currentService.Code != service.Code || s.dataGrantScope(latest, current.Data) != s.dataGrantScope(t, c.Data)) {
				err = denied()
			}
			if err == nil {
				verification := request{tenant: latest}
				err = verification.useReleaseManifest(release)
			}
		}
		if err == nil {
			err = s.recordAgentResult(rq, key.ID, topicCode, operation, service.Code, release, c, result)
		}
		if err != nil {
			result, resultErr = nil, err
		}
	}()

	switch {
	case subject == subjectDataset && output == outputData:
		if len(parts) == 3 && parts[2] == "parameters" && rq.r.Method == http.MethodGet {
			return s.datasetSearchContract(rq, release)
		}
		if len(parts) == 2 && rq.r.Method == http.MethodPost {
			return s.queryDataset(rq, c, service, release, topicCode)
		}
		return nil, missing()
	case subject == subjectDataset:
		return nil, issue(409, "OUTPUT_TYPE_UNAVAILABLE", "数据集只提供「数据」接口 /data", "")
	case len(parts) == 3 && parts[2] == "parameters" && rq.r.Method == http.MethodGet:
		return s.serviceSearchContract(rq, service, allowed, explicit, topicCode)
	case len(parts) == 2 && kind == "conclusion-services" && rq.r.Method == http.MethodPost:
		return s.queryRuleResults(rq, c, service, allowed, explicit, topicCode, "", output)
	default:
		return nil, missing()
	}
}

// callFailure 返回写入调用日志的失败阶段、对外说明与内部原因。内部原因只在它与对外说明不同时记录，仅管理员可见。
func callFailure(stage string, err error, p *problem) (string, string, any) {
	stage = cmp.Or(stage, stagePrepare)
	detail := clipLogText(err.Error())
	if detail == p.Message || detail == p.Error() || detail == "" {
		return stage, p.Message, nil
	}
	return stage, p.Message, detail
}

// logAPIKeyCall 写入一条调用日志。它使用独立于请求的期限，调用方断开或请求超时后仍能留下原因。
func (s *Server) logAPIKeyCall(rq *request, keyID, topic, operation string, started time.Time, result body, callErr error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(rq.r.Context()), 10*time.Second)
	defer cancel()
	status := http.StatusOK
	if rq.status != 0 {
		status = rq.status
	}
	var errorCode, errorStage, errorMessage, errorDetail any
	if callErr != nil {
		p := asProblem(callErr)
		status, errorCode = p.Status, p.Code
		errorStage, errorMessage, errorDetail = callFailure(rq.stage, callErr, p)
		// The HTTP status of a streaming call is already 200, so the table alone
		// cannot explain why the caller received no data. Keep the diagnostic
		// message next to the request id so a repeated failure is actionable.
		slog.Warn("API Key call failed", "requestId", rq.id, "topic", topic, "operation", operation,
			"status", p.Status, "code", p.Code, "message", p.Message, "stage", errorStage, "detail", errorDetail)
	}
	method := rq.r.Method
	if len(method) > 20 {
		method = "OTHER"
	}
	if rq.agentJob != nil {
		method = "ASYNC"
	}
	if rq.haierAccount != "" {
		method = "MCP"
	}
	_, err := s.store.db.Exec(ctx, `INSERT INTO rulehub_api_key_calls
		(request_id,key_id,topic_code,operation,method,service_version,topic_version,status,error_code,duration_ms,called_at,error_stage,error_message,error_detail,degraded,caller_account)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,NULLIF($16,''))`, rq.id, keyID, topic, operation, method,
		result["serviceVersion"], result["topicVersion"], status, errorCode, time.Since(started).Milliseconds(), started, errorStage, errorMessage, errorDetail, rq.degraded.text(), rq.haierAccount)
	if err != nil {
		slog.Error("API Key call log unavailable", "requestId", rq.id, "error", err)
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
	reqFilter := strings.TrimSpace(query.Get("requestId"))
	topicFilter := strings.TrimSpace(query.Get("topicCode"))
	statusFilter := strings.TrimSpace(query.Get("statusGroup"))
	kwFilter := strings.ToLower(strings.TrimSpace(query.Get("q")))
	rows, err := s.store.db.Query(ctx, `SELECT request_id,key_id,topic_code,operation,method,service_version,topic_version,
		status,error_code,duration_ms,called_at,error_stage,error_message,error_detail,degraded,caller_account FROM rulehub_api_key_calls
		WHERE ($1='' OR key_id=$1)
		  AND ($2='' OR request_id=$2 OR strpos(lower(request_id), lower($2))>0)
		  AND ($3='' OR topic_code=$3 OR strpos(lower(topic_code), lower($3))>0)
		  AND ($4='' OR ($4='2xx' AND status>=200 AND status<300) OR ($4='4xx' AND status>=400 AND status<500) OR ($4='5xx' AND status>=500))
		  AND ($5='' OR strpos(lower(request_id||' '||key_id||' '||topic_code||' '||operation||' '||coalesce(error_code,'')||' '||coalesce(caller_account,'')), $5)>0)
		  AND ($6::timestamptz IS NULL OR (called_at,request_id)<($6,$7))
		ORDER BY called_at DESC,request_id DESC LIMIT $8`, keyID, reqFilter, topicFilter, statusFilter, kwFilter, cursorTime, cursorID, pageSize+1)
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
		var errorCode, errorStage, errorMessage, errorDetail, degraded, account *string
		var serviceVersion, topicVersion *int
		var status int
		var duration int64
		var at time.Time
		if err := rows.Scan(&id, &rowKeyID, &topic, &operation, &method, &serviceVersion, &topicVersion, &status, &errorCode, &duration, &at, &errorStage, &errorMessage, &errorDetail, &degraded, &account); err != nil {
			return nil, 0, err
		}
		items = append(items, body{"requestId": id, "keyId": rowKeyID, "topicCode": topic, "operation": operation, "method": method,
			"serviceVersion": serviceVersion, "topicVersion": topicVersion, "status": status, "errorCode": errorCode,
			"errorStage": errorStage, "errorMessage": errorMessage, "errorDetail": errorDetail, "degraded": degraded, "callerAccount": account,
			"durationMs": duration, "calledAt": at})
		lastTime, lastID = at, id
	}
	return body{"items": items, "nextCursor": cursor}, http.StatusOK, rows.Err()
}
