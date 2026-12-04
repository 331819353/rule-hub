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
	"slices"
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

func (s *Server) external(rq *request) (result body, resultErr error) {
	start := time.Now().UTC()
	ctx := rq.r.Context()
	bearer := strings.Fields(rq.r.Header.Get("Authorization"))
	notLoggedIn := issue(401, "UNAUTHENTICATED", "访问令牌无效或已失效", "")
	if len(bearer) != 2 || !strings.EqualFold(bearer[0], "Bearer") {
		return nil, notLoggedIn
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
		return nil, notLoggedIn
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
		return nil, notLoggedIn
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
	if !fixtureLoginEnabled && kind == "rule-services" {
		topicCode := rq.r.URL.Query().Get("topicCode")
		if !codePattern.MatchString(topicCode) {
			return nil, invalid("请指定分析主题编码", "/topicCode")
		}
		if obj.ManagedTopic != topicCode {
			return nil, denied()
		}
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
	case (kind == "data-services" || kind == "conclusion-services") && len(parts) == 5 && parts[2] == "topics" &&
		parts[4] == "parameters" && rq.r.Method == http.MethodGet:
		if err := requireOutputs(c, objectTypes[kind]+"/"+code, objectTypes[kind], availableOutputs(objectTypes[kind])...); err != nil {
			return nil, err
		}
		return s.serviceSearchContract(rq, obj, allowed, serviceVersion, parts[3])
	case kind == "rule-services" && len(parts) == 3 && parts[2] == "scenes" && rq.r.Method == http.MethodGet:
		return s.ruleList(rq, c, obj, allowed, serviceVersion)
	case kind == "rule-services" && len(parts) == 5 && parts[2] == "scenes" && parts[4] == "rules" && rq.r.Method == http.MethodPost:
		return s.readRules(rq, c, obj, allowed, serviceVersion, parts[3])
	case kind == "data-services" && len(parts) == 5 && parts[2] == "topics" && parts[4] == "query" && rq.r.Method == http.MethodPost:
		if err := requireOutputs(c, "dataService/"+code, "dataService", outputData); err != nil {
			return nil, err
		}
		return s.queryData(rq, c, obj, allowed, serviceVersion, parts[3], key)
	case kind == "data-services" && len(parts) == 5 && parts[2] == "topics" &&
		(parts[4] == string(outputData) || parts[4] == "results") && rq.r.Method == http.MethodPost:
		output := outputData
		if parts[4] == "results" {
			output = ""
		}
		return s.queryRuleResults(rq, c, obj, allowed, serviceVersion, parts[3], key, output)
	case kind == "conclusion-services" && len(parts) == 5 && parts[2] == "topics" &&
		parts[4] == string(outputConclusions) && rq.r.Method == http.MethodPost:
		return s.queryRuleResults(rq, c, obj, allowed, serviceVersion, parts[3], key, outputConclusions)
	}
	return nil, missing()
}

func resultServiceKind(output serviceOutput) string {
	if output == outputConclusions {
		return "conclusion-services"
	}
	return "data-services"
}

func requireResultOutput(t *tenantState, c *caller, code string, version int, output serviceOutput) error {
	if output != "" {
		typ := objectTypes[resultServiceKind(output)]
		return requireOutputs(c, typ+"/"+code, typ, output)
	}
	if _, explicit := c.Outputs["dataService/"+code]; !explicit {
		allowed, granted := c.Services["conclusionService/"+code]
		service := t.Resources["conclusion-services"][code]
		if granted && service != nil && !service.Disabled && snapshot(t, "conclusion-services", code, version) != nil &&
			(len(allowed) == 0 || slices.Contains(allowed, version)) {
			return nil
		}
	}
	return issue(403, "OUTPUT_NOT_SUBSCRIBED", "合并接口需要历史数据与结论授权，请使用已订阅的独立服务", "")
}

func (s *Server) cursorFor(value string, t *tenantState, c *caller, o *object, kind string, explicit int) (*cursorState, error) {
	if value == "" {
		return nil, nil
	}
	state, err := s.parseCursor(value)
	if err != nil {
		return nil, err
	}
	if state.Tenant != t.ID || state.Caller != c.ID || state.Service != o.Code || state.Kind != kind || (explicit != 0 && state.Version != explicit) {
		return nil, cursorMismatch()
	}
	return &state, nil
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

func (s *Server) ruleList(rq *request, c *caller, o *object, allowed []int, explicit int) (body, error) {
	q := rq.r.URL.Query()
	cs, err := s.cursorFor(q.Get("cursor"), rq.tenant, c, o, "rules", explicit)
	if err != nil {
		return nil, err
	}
	v, err := serviceSnapshot(o, allowed, explicit, cs)
	if err != nil {
		return nil, err
	}
	if err := rq.useReleaseManifest(v); err != nil {
		return nil, err
	}
	if err := checkExpiry(cs); err != nil {
		return nil, err
	}
	cfg, err := configDecode[serviceConfig](v.Config)
	if err != nil {
		return nil, err
	}
	limit := 20
	if cs != nil {
		limit = cs.Limit
	}
	if q.Has("limit") {
		parsed, ok := positive(q.Get("limit"))
		if !ok || parsed > 100 {
			return nil, issue(400, "INVALID_PARAMETERS", "分页大小须在 1 至 100 之间", "limit")
		}
		if cs != nil && parsed != limit {
			return nil, cursorMismatch()
		}
		limit = parsed
	}
	filters := map[string]string{}
	for _, key := range []string{"sceneCode", "name", "tag"} {
		if cs != nil {
			filters[key] = cs.Filters[key]
			if q.Has(key) && q.Get(key) != filters[key] {
				return nil, cursorMismatch()
			}
		} else {
			filters[key] = q.Get(key)
		}
	}
	slices.SortFunc(cfg.Scenes, func(a, b ruleBinding) int { return strings.Compare(a.lookupCode(), b.lookupCode()) })
	items := []body{}
	var next any
	var last string
	for _, ref := range cfg.Scenes {
		code := ref.lookupCode()
		if (filters["sceneCode"] != "" && filters["sceneCode"] != code) || (cs != nil && code <= cs.LastCode) {
			continue
		}
		scene, _, _, err := s.sceneForDataset(rq.tenant, c, ref.reference(), "")
		if err != nil {
			continue
		}
		if !strings.Contains(scene.Name, filters["name"]) || (filters["tag"] != "" && !includes(scene.Tags, filters["tag"])) {
			continue
		}
		if len(items) == limit {
			next = s.makeCursor(cursorState{Tenant: rq.tenant.ID, Caller: c.ID, Service: o.Code, Kind: "rules", Version: v.Version, Limit: limit, Filters: filters, LastCode: last})
			break
		}
		item := body{"sceneCode": code, "sceneVersion": ref.reference().storedSnapshot(rq.tenant).Version, "name": scene.Name, "tags": scene.Tags}
		if ref.SectionCode != "" {
			item["sectionCode"] = ref.SectionCode
			item["ruleConfigurationCode"] = ref.Scene
		}
		items = append(items, item)
		last = code
	}
	result := body{"serviceVersion": v.Version, "items": items, "nextCursor": next}
	if cfg.ManagedByTopic {
		release := cfg.topicReference().snapshot(rq.tenant)
		if release == nil {
			return nil, missing()
		}
		topic, err := cfg.serviceSearchTopic(rq.tenant, release.Config)
		if err != nil {
			return nil, err
		}
		result["topicCode"], result["topicVersion"], result["parameters"] = cfg.Topic, release.Version, topic.publicSearchContract()
	}
	return result, nil
}

func (s *Server) readRules(rq *request, c *caller, o *object, allowed []int, explicit int, code string) (body, error) {
	v, err := serviceSnapshot(o, allowed, explicit, nil)
	if err != nil {
		return nil, err
	}
	if err := rq.useReleaseManifest(v); err != nil {
		return nil, err
	}
	service, err := configDecode[serviceConfig](v.Config)
	if err != nil {
		return nil, err
	}
	idx := slices.IndexFunc(service.Scenes, func(b ruleBinding) bool { return b.lookupCode() == code })
	if idx < 0 {
		return nil, missing()
	}
	ref := service.Scenes[idx]
	var input struct {
		Params    json.RawMessage `json:"params"`
		DatasetID string          `json:"datasetId"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, err
	}
	cfg, table, opts, err := s.sceneForDataset(rq.tenant, c, ref.reference(), input.DatasetID)
	if err != nil {
		return nil, err
	}
	defs := scopedParams(service.Parameters, "rule-services", code)
	public := slices.Clone(defs)
	for i := range public {
		public[i].SectionCodes = nil
		public[i].SceneCodes = nil
	}
	ruleVersion := ref.reference().storedSnapshot(rq.tenant)
	out := body{"serviceVersion": v.Version, "sceneCode": code, "sceneVersion": ruleVersion.Version, "parameters": public}
	out["outputType"] = outputRules
	if !service.ManagedByTopic && len(input.Params) > 0 {
		params, err := configDecode[map[string]any](input.Params)
		if err != nil {
			return nil, issue(400, "INVALID_PARAMETERS", "参数须为对象", "params")
		}
		constraints := []engine.Constraint{}
		for _, cons := range service.Constraints {
			if slices.ContainsFunc(defs, func(p engine.Parameter) bool { return p.Name == cons.Left }) &&
				slices.ContainsFunc(defs, func(p engine.Parameter) bool { return p.Name == cons.Right }) {
				constraints = append(constraints, cons)
			}
		}
		params, err = engine.NormalizeParams(defs, constraints, params)
		if err != nil {
			return nil, err
		}
		params, err = engine.CheckQuery(cfg, table, params, opts)
		if err != nil {
			return nil, err
		}
		out["appliedParams"] = subsetParams(params, defs)
	}
	if service.ManagedByTopic {
		if err := s.addRuleSearchContract(rq, c, service, ref, input.DatasetID, input.Params, out); err != nil {
			return nil, err
		}
	}
	view, err := engine.PublicRules(cfg, table, legacyRuleIDs(cfg, ref.Public), opts)
	if err != nil {
		return nil, err
	}
	out["columns"], out["derivedFields"], out["logicRules"], out["styleRules"] = view.Columns, view.DerivedFields, view.LogicRules, view.StyleRules
	s.publicAgentConfiguration(rq.tenant, c, cfg, ref.Public, input.DatasetID, out)
	if pkg, err := s.exportRulePackage(rq, c, ref, ruleVersion, input.DatasetID); err != nil {
		return nil, err
	} else if pkg != nil {
		out["rulePackage"] = pkg
	}
	return out, nil
}

// A cached detail page retains the continuation position. The encrypted cursor
// itself is issued on delivery so its one-hour lifetime starts with this response.
type topicDetailSection struct {
	Unit      section
	DatasetID string
	Columns   []engine.Column
	Rows      []engine.Row
	Next      *cursorState
}

type topicDetailPage struct {
	QueriedAt time.Time
	Sections  []topicDetailSection
}

// response applies the public projection already used to build the page and
// issues each continuation independently for the authorized caller.
func (page topicDetailPage) response(s *Server, serviceVersion, topicVersion int, code string) body {
	sections := make([]body, 0, len(page.Sections))
	for _, result := range page.Sections {
		var next any
		if result.Next != nil {
			next = s.makeCursor(*result.Next)
		}
		unit := result.Unit
		sections = append(sections, body{"sectionCode": unit.Code, "title": unit.Title, "sceneCode": unit.Scene, "sceneVersion": unit.Version,
			"datasetId": result.DatasetID, "columns": result.Columns, "rows": result.Rows, "nextCursor": next})
	}
	return body{"serviceVersion": serviceVersion, "topicCode": code, "topicVersion": topicVersion, "queriedAt": page.QueriedAt, "sections": sections}
}

// detailCursorBinding ties a continuation to the same effective unit version
// and configuration, including a rule configuration following its analysis unit.
func detailCursorBinding(unit *version) string {
	return fingerprint(struct {
		Version int
		Config  json.RawMessage
	}{unit.Version, unit.Config})
}

// queryData validates the caller's page and cursor, then reuses or reads that
// page of authorized detail rows before issuing its next continuation.
func (s *Server) queryData(rq *request, c *caller, o *object, allowed []int, explicit int, code, tokenDigest string) (body, error) {
	var input struct {
		Params map[string]any `json:"params"`
		Page   struct {
			Limit   *int   `json:"limit"`
			Section string `json:"sectionCode"`
			Dataset string `json:"datasetId"`
			Cursor  string `json:"cursor"`
		} `json:"page"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, issue(400, "INVALID_PARAMETERS", "请求字段或类型无效", "")
	}
	if input.Params == nil {
		return nil, issue(400, "INVALID_PARAMETERS", "参数须为对象", "params")
	}
	if input.Page.Dataset != "" && input.Page.Section == "" {
		return nil, invalid("选择数据集需要指定章节", "page.sectionCode")
	}
	if input.Page.Cursor != "" && input.Page.Section == "" {
		return nil, issue(400, "INVALID_PARAMETERS", "续页需要指定主题内单元", "page.sectionCode")
	}
	cs, err := s.cursorFor(input.Page.Cursor, rq.tenant, c, o, "data", explicit)
	if err != nil {
		return nil, err
	}
	v, err := serviceSnapshot(o, allowed, explicit, cs)
	if err != nil {
		return nil, err
	}
	if err := rq.useReleaseManifest(v); err != nil {
		return nil, err
	}
	cfg, err := configDecode[serviceConfig](v.Config)
	if err != nil {
		return nil, err
	}
	if cs != nil && (code != cs.Topic || input.Page.Section != cs.Section || input.Page.Dataset != "" && input.Page.Dataset != cs.Dataset) {
		return nil, cursorMismatch()
	}
	if cfg.Topic != code {
		return nil, missing()
	}
	_, explicitOutput := c.Outputs["dataService/"+o.Code]
	if cfg.hasVerifiedOutput() && (explicitOutput || cfg.DataSkill != "") {
		return nil, issue(409, "PROCESSED_DATA_REQUIRED", "此数据订阅请使用处理后数据接口", "")
	}
	topicRef := cfg.topicReference()
	if cs != nil && cs.TopicVersion > 0 {
		topicRef.Version = cs.TopicVersion
	}
	topicSnapshot := topicRef.storedSnapshot(rq.tenant)
	if topicSnapshot == nil {
		return nil, missing()
	}
	topic, err := cfg.serviceSearchTopic(rq.tenant, topicSnapshot.Config)
	if err != nil {
		return nil, err
	}
	targets := make([]section, 0, len(topic.Sections))
	for _, entry := range topic.Sections {
		if input.Page.Section == "" || input.Page.Section == entry.Code {
			if cs != nil && cs.UnitVersion > 0 {
				entry.Version, entry.FollowCurrent = cs.UnitVersion, false
			}
			targets = append(targets, entry)
		}
	}
	if len(targets) == 0 {
		return nil, missing()
	}
	datasetID := input.Page.Dataset
	var after []any
	if cs != nil {
		datasetID, after = cs.Dataset, cs.After
	}
	for _, entry := range targets {
		if _, _, _, err := s.sceneForDataset(rq.tenant, c, entry.reference(), datasetID); err != nil {
			return nil, sectionError(err, entry.Code, true)
		}
	}
	if err := checkExpiry(cs); err != nil {
		return nil, err
	}
	if cs != nil && cs.Binding != "" && cs.Binding != detailCursorBinding(targets[0].reference().snapshot(rq.tenant)) {
		return nil, cursorMismatch()
	}
	params, err := topic.normalizeSearch(cfg.Parameters, cfg.Constraints, input.Params)
	if err != nil {
		return nil, err
	}
	limit := 50
	if cs != nil {
		limit = cs.Limit
		if (input.Page.Limit != nil && *input.Page.Limit != limit) || cs.Params != fingerprint(params) {
			return nil, cursorMismatch()
		}
	}
	if input.Page.Limit != nil {
		limit = *input.Page.Limit
	}
	if limit < 1 || limit > 200 {
		return nil, issue(400, "INVALID_PARAMETERS", "分页大小须在 1 至 200 之间", "page.limit")
	}
	now := time.Now().UTC()
	cacheTopic := topic
	cacheTopic.Sections = targets
	cache := s.topicCacheEntry(rq, now, cacheTopic, code, c, params, "detail", o.Code, v.Version, topicSnapshot.Version, cfg, datasetID, limit, after)
	page := topicDetailPage{QueriedAt: now}
	// Both cached and newly read pages must still be deliverable under live
	// permissions before their data or a fresh continuation leaves the service.
	deliver := func(hit bool) (body, error) {
		if cache.client != nil {
			refs := []reference{{"topics", code, topicSnapshot.Version}}
			if err := s.recheckRuleResultAccess(rq, c, o.Code, v.Version, tokenDigest, outputData, refs, nil, cache); err != nil {
				return nil, err
			}
			if !hit {
				cache.write(rq, page)
			}
		}
		return page.response(s, v.Version, topicSnapshot.Version, code), nil
	}
	if readDailyCache(cache.dailyCacheEntry, rq, &page, nil) {
		return deliver(true)
	}
	for _, entry := range targets {
		n := slices.IndexFunc(cfg.Sections, func(p publicSection) bool { return p.Code == entry.Code })
		if n < 0 {
			return nil, sectionError(issue(409, "CONFIGURATION_UNAVAILABLE", "主题内单元的公开配置不可用", ""), entry.Code, true)
		}
		opts := engine.Options{SourcePage: true, Limit: limit, ScanLimit: 10000, After: after}
		unit := entry.reference().snapshot(rq.tenant)
		if unit == nil {
			return nil, sectionError(missing(), entry.Code, true)
		}
		raw := unit.Config
		sceneParams := subsetParams(params, scopedParams(cfg.Parameters, "data-services", entry.Code))
		scene, err := engine.DecodeConfig(raw)
		if err != nil {
			return nil, sectionError(err, entry.Code, true)
		}
		datasets := sceneDatasets(scene)
		if len(datasets) == 0 {
			return nil, sectionError(missing(), entry.Code, true)
		}
		dataset, fields, err := selectDetailDataset(datasets, cfg.Sections[n], datasetID)
		if err != nil {
			return nil, sectionError(err, entry.Code, true)
		}
		opts.PublicFieldIDs = fields
		selected, _ := scene.ForDataset(dataset.DatasetID)
		selected, sceneParams, err = topic.datasetSearch(selected, entry.Code, dataset.DatasetID, params, sceneParams, s.automaticParameters(rq, selected, c.Data))
		if err != nil {
			return nil, sectionError(err, entry.Code, true)
		}
		result, err := s.executeSelectedSceneDataset(rq, selected, dataset.DatasetID, c.Data, sceneParams, opts)
		if err != nil {
			return nil, sectionError(err, entry.Code, true)
		}
		for i := range result.Columns {
			result.Columns[i].FieldID = ""
		}
		for i := range result.Rows {
			result.Rows[i].Hits = nil
		}
		entry.Version = unit.Version
		section := topicDetailSection{Unit: entry, DatasetID: dataset.DatasetID, Columns: result.Columns, Rows: result.Rows}
		if result.Truncated && len(result.LastKey) > 0 {
			section.Next = &cursorState{Tenant: rq.tenant.ID, Caller: c.ID, Service: o.Code, Kind: "data", Version: v.Version,
				Topic: code, TopicVersion: topicSnapshot.Version, Section: entry.Code, UnitVersion: unit.Version,
				Limit: limit, Params: fingerprint(params), After: result.LastKey, Binding: detailCursorBinding(unit), Dataset: dataset.DatasetID}
		}
		page.Sections = append(page.Sections, section)
	}
	return deliver(false)
}

// Historical publicFieldIds describe the first dataset. Each additional
// dataset needs its own explicit projection before a caller can select it.
func selectDetailDataset(datasets []engine.Dataset, section publicSection, id string) (engine.Dataset, []string, error) {
	index := 0
	if id != "" {
		index = slices.IndexFunc(datasets, func(d engine.Dataset) bool { return d.DatasetID == id })
	}
	if index < 0 || index >= len(datasets) {
		return engine.Dataset{}, nil, missing()
	}
	dataset := datasets[index]
	for _, public := range section.DetailDatasets {
		if public.DatasetID == dataset.DatasetID && len(public.Fields) > 0 {
			return dataset, public.Fields, nil
		}
	}
	if index == 0 && len(section.Fields) > 0 {
		return dataset, section.Fields, nil
	}
	return engine.Dataset{}, nil, denied()
}
