package platform

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"rulehub/internal/engine"
)

type cursorState struct {
	Tenant       string
	Caller       string
	Service      string
	Kind         string
	Version      int
	Topic        string
	Section      string
	Limit        int
	Expires      time.Time
	Params       string
	After        []any
	Filters      map[string]string
	LastCode     string
	Binding      string
	Dataset      string
	TopicVersion int
	UnitVersion  int
}

func (s *Server) cipher() cipher.AEAD {
	block, err := aes.NewCipher(s.cursorKey)
	if err != nil {
		panic(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return gcm
}

func (s *Server) makeCursor(state cursorState) string {
	state.Expires = time.Now().Add(time.Hour)
	gcm := s.cipher()
	nonce := make([]byte, gcm.NonceSize())
	rand.Read(nonce)
	b, _ := json.Marshal(state)
	return base64.RawURLEncoding.EncodeToString(gcm.Seal(nonce, nonce, b, nil))
}

func (s *Server) parseCursor(value string) (cursorState, error) {
	var state cursorState
	b, err := base64.RawURLEncoding.DecodeString(value)
	gcm := s.cipher()
	if err != nil || len(b) <= gcm.NonceSize() || len(b) > 16384 {
		return state, invalidCursor()
	}
	n := gcm.NonceSize()
	clear, err := gcm.Open(nil, b[:n], b[n:], nil)
	if err != nil {
		return state, invalidCursor()
	}
	decoder := json.NewDecoder(bytes.NewReader(clear))
	decoder.UseNumber()
	if err := decoder.Decode(&state); err != nil {
		return state, invalidCursor()
	}
	return state, nil
}

func invalidCursor() *problem {
	return issue(400, "INVALID_CURSOR", "游标格式或完整性无效", "page.cursor")
}
func cursorMismatch() *problem {
	return issue(409, "CURSOR_MISMATCH", "游标与当前请求不匹配", "page.cursor")
}
func checkExpiry(state *cursorState) error {
	if state != nil && !time.Now().Before(state.Expires) {
		return issue(410, "CURSOR_EXPIRED", "游标已过期", "page.cursor")
	}
	return nil
}

// external handles conclusion-service external endpoints using exchanged tickets
// (Authorization: Bearer <accessToken> or X-API-Key: <accessToken>) or legacy caller tokens.
func (s *Server) external(rq *request) (result body, resultErr error) {
	start := time.Now().UTC()
	ctx := rq.r.Context()
	credential := extractBearerOrAPIKey(rq.r)
	if strings.HasPrefix(credential, ticketPrefix) {
		return s.externalWithTicket(rq, credential, start)
	}
	bearer := strings.Fields(rq.r.Header.Get("Authorization"))
	if len(bearer) != 2 || !strings.EqualFold(bearer[0], "Bearer") {
		return nil, invalidTicket()
	}
	key := digest(bearer[1])
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var tenantID string
	err = tx.QueryRow(ctx, "SELECT tenant_id FROM rulehub_token_lookup WHERE digest=$1", key).Scan(&tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, invalidTicket()
	}
	if err != nil {
		return nil, err
	}
	t, err := s.store.load(ctx, tx, tenantID, false)
	if err != nil {
		return nil, err
	}
	token := t.Tokens[key]
	if token == nil || token.RevokedAt != nil || !time.Now().Before(token.ExpiresAt) {
		return nil, invalidTicket()
	}
	c := t.Callers[token.CallerID]
	if c == nil || c.Status != "active" || t.Status == "frozen" {
		return nil, denied()
	}
	rq.tenant, rq.tx = t, tx
	parts := strings.Split(strings.TrimPrefix(rq.r.URL.Path, "/api/v1/"), "/")
	if len(parts) < 3 {
		return nil, missing()
	}
	kind, code := parts[0], parts[1]
	if kind != "conclusion-services" {
		return nil, missing()
	}
	defer func() {
		_ = tx.Rollback(ctx)
		s.logCall(rq, kind, code, c.ID, start, result, resultErr)
	}()
	obj := t.Resources[kind][code]
	if obj == nil || obj.DeletedAt != nil || (obj.CurrentVersion == nil && obj.ManagedTopic == "") || obj.Disabled {
		return nil, missing()
	}
	allowed, ok := c.Services[objectTypes[kind]+"/"+code]
	if !ok {
		return nil, denied()
	}
	serviceVersion := 0
	if values, found := rq.r.URL.Query()["serviceVersion"]; found {
		var valid bool
		if len(values) == 1 {
			serviceVersion, valid = positive(values[0])
		}
		if !valid {
			return nil, issue(400, "INVALID_PARAMETERS", "服务版本须为正整数", "serviceVersion")
		}
	}
	switch {
	case len(parts) == 5 && parts[2] == "topics" && parts[4] == "parameters" && rq.r.Method == http.MethodGet:
		if err := requireOutputs(c, "conclusionService/"+code, "conclusionService", outputConclusions); err != nil {
			return nil, err
		}
		return s.serviceSearchContract(rq, obj, allowed, serviceVersion, parts[3])
	case len(parts) == 5 && parts[2] == "topics" && parts[4] == string(outputConclusions) && rq.r.Method == http.MethodPost:
		return s.queryRuleResults(rq, c, obj, allowed, serviceVersion, parts[3], key, outputConclusions)
	}
	return nil, missing()
}

func (s *Server) externalWithTicket(rq *request, rawTicket string, start time.Time) (result body, resultErr error) {
	claims, err := s.parseTicket(rawTicket, time.Now())
	if err != nil {
		return nil, err
	}
	parts := strings.Split(strings.TrimPrefix(rq.r.URL.Path, "/api/v1/"), "/")
	if len(parts) != 5 || parts[0] != "conclusion-services" || parts[2] != "topics" {
		return nil, missing()
	}
	kind, code, topicCode, action := parts[0], parts[1], parts[3], parts[4]
	ctx := rq.r.Context()
	key, err := scanAPIKey(s.store.db.QueryRow(ctx, "SELECT "+apiKeyColumns+" FROM rulehub_api_keys WHERE key_id=$1", claims.KeyID))
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (!key.active() || key.TokenVersion != claims.TokenVersion)) {
		return nil, invalidTicket()
	}
	if err != nil {
		return nil, err
	}
	scope := key.Topics[topicCode]
	if scope == "" {
		return nil, denied()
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
	serviceVersion := 0
	if values, found := rq.r.URL.Query()["serviceVersion"]; found {
		var valid bool
		if len(values) == 1 {
			serviceVersion, valid = positive(values[0])
		}
		if !valid {
			return nil, issue(400, "INVALID_PARAMETERS", "服务版本须为正整数", "serviceVersion")
		}
	}
	c, service, release, _, err := key.access(rq, t, topicCode, kind, serviceVersion)
	if err != nil {
		return nil, err
	}
	if service.Code != code {
		return nil, denied()
	}
	rq.apiKeyID, rq.apiTopicCode, rq.apiTokenVersion = key.ID, topicCode, key.TokenVersion
	defer func() {
		_ = tx.Rollback(ctx)
		s.logCall(rq, kind, code, c.ID, start, result, resultErr)
	}()
	allowed := []int{release.Version}
	switch {
	case action == "parameters" && rq.r.Method == http.MethodGet:
		return s.serviceSearchContract(rq, service, allowed, release.Version, topicCode)
	case action == string(outputConclusions) && rq.r.Method == http.MethodPost:
		return s.queryRuleResults(rq, c, service, allowed, release.Version, topicCode, "", outputConclusions)
	}
	return nil, missing()
}

func resultServiceKind(output serviceOutput) string {
	return "conclusion-services"
}

func requireResultOutput(t *tenantState, c *caller, code string, version int, output serviceOutput) error {
	if output != outputConclusions {
		return issue(403, "OUTPUT_NOT_SUBSCRIBED", "仅支持结论输出服务", "")
	}
	return requireOutputs(c, "conclusionService/"+code, "conclusionService", outputConclusions)
}

func serviceSnapshot(o *object, allowed []int, explicit int, cs *cursorState) (*version, error) {
	if cs != nil {
		explicit = cs.Version
	}
	if explicit == 0 {
		if o.CurrentVersion == nil {
			return nil, missing()
		}
		explicit = *o.CurrentVersion
	}
	v := o.Versions[explicit]
	if v == nil || v.Retired {
		return nil, missing()
	}
	if len(allowed) > 0 && !includes(allowed, explicit) {
		return nil, denied()
	}
	return v, nil
}

func (s *Server) sceneForDataset(t *tenantState, c *caller, ref reference, datasetID string) (engine.Config, engine.Table, engine.Options, error) {
	scene := ref.snapshot(t)
	if scene == nil {
		return engine.Config{}, engine.Table{}, engine.Options{}, missing()
	}
	cfg, err := engine.DecodeConfig(scene.Config)
	if err != nil {
		return cfg, engine.Table{}, engine.Options{}, err
	}
	cfg, selected := cfg.ForDataset(datasetID)
	if !selected {
		return cfg, engine.Table{}, engine.Options{}, missing()
	}
	binding, ok := s.resolveTable(t, cfg.DataScope.TableID)
	table := binding.Table
	if !ok || binding.Disabled {
		return cfg, table, engine.Options{}, issue(409, "CONFIGURATION_UNAVAILABLE", "公开分析单元的结果表不可用", "")
	}
	g, ok := c.Data[table.ID]
	if !ok || (table.OrganizationFieldID != "" && len(g.Organizations) == 0) {
		return cfg, table, engine.Options{}, denied()
	}
	return cfg, table, engine.Options{OrganizationIDs: g.Organizations, UsableFieldIDs: g.Usable, ReadableFieldIDs: g.Readable}, nil
}
