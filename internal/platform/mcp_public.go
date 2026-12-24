package platform

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"rulehub/internal/haieriam"
)

// 对外 MCP：外部智能体凭 Haier token 调用已授权的数据集、分析单元与分析主题。
//
//	鉴权    只接受 Haier token，由海尔 IAM 确认账号；可用对象取自管理员指定的一份 API Key，所有账号共用
//	调用    query_objects 一次提交多个对象，每个对象有各自的参数；各项独立执行，一项失败不影响其他项
//	耗时    结论改用后台任务，等待一段时间后仍未完成就返回任务编号，避免客户端超时后白做
//	说明书  按凭据实际授权的对象生成，可由工具 get_manual 或资源读取，握手时另有简要说明
//
// 取数全部经过 externalTopicKey，与 HTTP 接口使用同一套授权、限流、参数校验、结果保存和调用日志。

const (
	mcpPublicPath = "/api/v1/mcp"
	mcpManualURI  = "rulehub://manual"

	// mcpMaxCalls 是一次可提交的调用数，低于每个凭据 12 个进行中任务的上限。
	mcpMaxCalls = 10
	// mcpParallelReads 是同时执行的数据与图形卡片调用数。每个凭据默认最多 4 个并发，留出余量给后台任务。
	mcpParallelReads = 2
	// 等待后台任务的秒数。多数客户端的工具调用在 60 秒左右超时。
	mcpDefaultWait = 40
	mcpMaxWait     = 50

	// mcpIdentityTTL 是令牌核对结果的沿用时间，IAM 注销令牌后最迟在此时间内失效。
	mcpIdentityTTL    = 2 * time.Minute
	mcpIdentityLimit  = 4096
	mcpIdentityChecks = 8
)

// mcpIdentity 是一次令牌核对的结果，account 为空表示 IAM 已拒绝该令牌。
type mcpIdentity struct {
	account string
	expires time.Time
}

// mcpIdentityCache 短时记住令牌的核对结果，避免每次工具调用都请求 IAM；被拒绝的令牌同样记住，重复尝试不会转嫁给 IAM。
// 只保存令牌的带密钥摘要。checks 限制同时进行的核对数，零值可用。
type mcpIdentityCache struct {
	mu     sync.Mutex
	items  map[string]mcpIdentity
	checks chan struct{}
}

// get 返回未过期的记录。
func (c *mcpIdentityCache) get(digest string, now time.Time) (mcpIdentity, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	identity, ok := c.items[digest]
	return identity, ok && now.Before(identity.expires)
}

// put 保存一条记录；数量达到上限时先清除过期的，仍然过多就全部重来。
func (c *mcpIdentityCache) put(digest string, identity mcpIdentity, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.items) >= mcpIdentityLimit {
		for key, item := range c.items {
			if !now.Before(item.expires) {
				delete(c.items, key)
			}
		}
	}
	if c.items == nil || len(c.items) >= mcpIdentityLimit {
		c.items = map[string]mcpIdentity{}
	}
	c.items[digest] = identity
}

// acquire 取得一个核对名额，返回归还方法；请求取消时返回错误。
func (c *mcpIdentityCache) acquire(ctx context.Context) (func(), error) {
	c.mu.Lock()
	if c.checks == nil {
		c.checks = make(chan struct{}, mcpIdentityChecks)
	}
	checks := c.checks
	c.mu.Unlock()
	select {
	case checks <- struct{}{}:
		return func() { <-checks }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// haierToken 读取请求携带的 Haier 令牌：Authorization: Bearer，或 IAM 惯用的 Access-Token 请求头。
func haierToken(r *http.Request) string {
	if auth := strings.Fields(r.Header.Get("Authorization")); len(auth) == 2 && strings.EqualFold(auth[0], "Bearer") {
		return auth[1]
	}
	return strings.TrimSpace(r.Header.Get("Access-Token"))
}

// haierAccount 向 IAM 核对令牌并返回所属账号。
func (s *Server) haierAccount(r *http.Request) (string, error) {
	if s.haierIAM == nil {
		return "", issue(http.StatusServiceUnavailable, "HAIER_IAM_UNAVAILABLE", "当前环境没有配置海尔 IAM，暂时不能使用 MCP", "")
	}
	rejected := issue(http.StatusUnauthorized, "HAIER_TOKEN_INVALID", "Haier token 无效或已过期，请重新获取后再连接", "")
	token := haierToken(r)
	if token == "" {
		return "", issue(http.StatusUnauthorized, "HAIER_TOKEN_REQUIRED", "请在请求头中携带 Haier token：Authorization: Bearer <token>", "")
	}
	mac := hmac.New(sha256.New, s.cursorKey)
	_, _ = io.WriteString(mac, "rulehub/mcp-haier-token/v1\x00"+token)
	digest := string(mac.Sum(nil))
	identity, found := s.mcpIdentities.get(digest, time.Now())
	if !found {
		release, err := s.mcpIdentities.acquire(r.Context())
		if err != nil {
			return "", err
		}
		defer release()
		account, err := s.haierIAM.Identify(r.Context(), token)
		if err != nil && !errors.Is(err, haieriam.ErrRejected) {
			if r.Context().Err() != nil {
				return "", r.Context().Err()
			}
			return "", issue(http.StatusServiceUnavailable, "HAIER_IAM_UNAVAILABLE", "暂时无法向海尔 IAM 核对 token，请稍后重试", "")
		}
		now := time.Now()
		identity = mcpIdentity{account: account, expires: now.Add(mcpIdentityTTL)}
		s.mcpIdentities.put(digest, identity, now)
	}
	if identity.account == "" {
		return "", rejected
	}
	return identity.account, nil
}

// mcpSharedKey 返回管理员指定的共用授权。所有 Haier 账号使用同一份授权，每次请求读库，改动立即生效。
func (s *Server) mcpSharedKey(ctx context.Context) (apiKey, error) {
	key, err := scanAPIKey(s.store.db.QueryRow(ctx, "SELECT "+apiKeyColumns+" FROM rulehub_api_keys WHERE mcp_shared AND revoked_at IS NULL"))
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !key.active() {
		return apiKey{}, issue(http.StatusForbidden, "MCP_NOT_ENABLED", "管理员还没有指定 MCP 使用的授权，请在服务授权中设置", "")
	}
	return key, err
}

// servePublicMCP 是对外 MCP 的入口，采用无会话的 Streamable HTTP。
func (s *Server) servePublicMCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSONRPC(w, http.StatusMethodNotAllowed, jsonRPCResponse{JSONRPC: "2.0", ID: json.RawMessage("null"),
			Error: &jsonRPCError{Code: -32600, Message: "only POST is supported"}})
		return
	}
	account, err := s.haierAccount(r)
	var key apiKey
	if err == nil {
		key, err = s.mcpSharedKey(r.Context())
	}
	if err != nil {
		p := asProblem(err)
		switch p.Status {
		case http.StatusUnauthorized:
			w.Header().Set("WWW-Authenticate", `Bearer realm="rulehub"`)
		case http.StatusServiceUnavailable:
			w.Header().Set("Retry-After", "60")
		}
		writeJSONRPC(w, p.Status, jsonRPCResponse{JSONRPC: "2.0", ID: json.RawMessage("null"),
			Error: &jsonRPCError{Code: -32001, Message: p.Message, Data: body{"code": p.Code}}})
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(conclusionServiceBudget + 15*time.Second))
	s.serveMCPProtocol(w, r, "rule-hub", &publicMCPHandler{gate: &mcpKeyGate{server: s, key: key, account: account}})
}

// mcpObject 是一个对象的调用说明，取自凭据授权的发行版。
type mcpObject struct {
	Kind           string `json:"kind"`
	Code           string `json:"code"`
	Name           string `json:"name"`
	ServiceVersion int    `json:"serviceVersion,omitempty"`
	// Outputs 是可用的 output 取值。
	Outputs     []serviceOutput   `json:"outputs,omitempty"`
	Parameters  []body            `json:"parameters,omitempty"`
	Constraints any               `json:"constraints,omitempty"`
	Sections    []topicAPISection `json:"sections,omitempty"`
	// Fields 是数据集的公开字段。
	Fields  []topicAPIField `json:"fields,omitempty"`
	Example body            `json:"example,omitempty"`
	Error   *problem        `json:"error,omitempty"`
}

// mcpJobState 是后台任务的当前状态。
type mcpJobState struct{ status, executionID, code, message string }

// mcpGate 是工具使用平台能力的入口，测试以替身代替。
type mcpGate interface {
	// meter 为不取数的查询计入每分钟调用次数，与 HTTP 接口使用同一限额。
	meter(ctx context.Context) error
	// objects 列出凭据可用的对象，kind 为空时包括全部类别。
	objects(ctx context.Context, kind string) ([]mcpObject, error)
	// describe 返回一个对象的参数、内容与示例。
	describe(ctx context.Context, key string) (mcpObject, error)
	// invoke 按对外接口执行一次调用，返回响应与请求编号。
	invoke(ctx context.Context, method, key, path string, query url.Values, payload body, async bool) (body, string, error)
	// jobs 读取任务状态，不存在或不属于该对象的不返回。
	jobs(ctx context.Context, ids []string) (map[string]mcpJobState, error)
	// begin 登记一次执行，服务更新期间返回假。
	begin() (func(), bool)
}

// mcpKeyGate 以一份 API Key 的身份调用平台。
type mcpKeyGate struct {
	server *Server
	key    apiKey
	// account 是调用人的 Haier 账号，写入调用日志。
	account string
}

func (g *mcpKeyGate) meter(ctx context.Context) error {
	release, err := g.server.acquireAgentQuota(ctx, g.key.ID, true)
	if err == nil {
		release()
	}
	return err
}

func (g *mcpKeyGate) objects(ctx context.Context, kind string) ([]mcpObject, error) {
	out := []mcpObject{}
	for _, target := range []string{subjectDataset, subjectUnit, subjectTopic} {
		if kind != "" && kind != target {
			continue
		}
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, subjectAPIs[target], nil)
		if err != nil {
			return nil, err
		}
		found, err := g.server.discoverKeyTopics(&request{r: r}, g.key, target)
		if err != nil {
			return nil, err
		}
		codeField, _ := subjectFieldNames(target)
		for _, item := range found["items"].([]body) {
			object := mcpObject{Kind: target, Code: item[codeField].(string), Name: item["name"].(string)}
			for _, output := range mcpOutputs {
				if version, ok := item["outputs"].(map[serviceOutput]int)[output]; ok {
					object.Outputs, object.ServiceVersion = append(object.Outputs, output), version
				}
			}
			out = append(out, object)
		}
	}
	return out, nil
}

func (g *mcpKeyGate) describe(ctx context.Context, key string) (mcpObject, error) {
	kind, code := splitSubject(key)
	object := mcpObject{Kind: kind, Code: code, Name: code}
	scope := g.key.Topics[key]
	if scope == "" {
		return object, denied()
	}
	t, err := g.server.store.load(ctx, g.server.store.db, scope, false)
	if err != nil {
		return object, err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, subjectAPIPath(key), nil)
	if err != nil {
		return object, err
	}
	release, cfg, err := g.key.discoverRelease(&request{r: r}, t, key, "conclusion-services")
	if err != nil {
		return object, err
	}
	operations, err := g.server.releaseOperations(t, key, release, cfg)
	if err != nil || len(operations) == 0 {
		return object, cmp.Or[error](err, missing())
	}
	if cfg.Dataset != nil {
		object.Name = t.latestDataset(code).Name
	} else if topic, err := releasedTopic(t, cfg); err == nil {
		object.Name = cmp.Or(topic.Name, code)
	}
	return object.document(release.Version, operations), nil
}

func (g *mcpKeyGate) invoke(ctx context.Context, method, key, path string, query url.Values, payload body, async bool) (body, string, error) {
	var content io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, "", err
		}
		content = bytes.NewReader(raw)
	}
	id := "req-" + randomToken()[:16]
	r, err := http.NewRequestWithContext(context.WithValue(ctx, piRequestIDKey{}, id), method, subjectAPIPath(key)+path+"?"+query.Encode(), content)
	if err != nil {
		return nil, id, err
	}
	r.Header.Set("Content-Type", "application/json")
	if async {
		r.Header.Set("Prefer", "respond-async")
	}
	result, err := g.server.externalTopicKey(&request{r: r, id: id, w: &jobResponse{header: make(http.Header)}, haierAccount: g.account}, g.key.ID, g.key.TokenVersion)
	nameSubjectFields(r.URL.Path, result)
	return result, id, err
}

func (g *mcpKeyGate) jobs(ctx context.Context, ids []string) (map[string]mcpJobState, error) {
	rows, err := g.server.store.db.Query(ctx, `SELECT job_id,status,COALESCE(execution_id,''),COALESCE(error_code,''),COALESCE(error_message,'')
		FROM rulehub_agent_jobs WHERE key_id=$1 AND job_id=ANY($2) AND purpose='call' AND expires_at>now()`, g.key.ID, ids)
	if err != nil {
		return nil, err
	}
	out := map[string]mcpJobState{}
	var id string
	var state mcpJobState
	_, err = pgx.ForEachRow(rows, []any{&id, &state.status, &state.executionID, &state.code, &state.message}, func() error {
		out[id] = state
		return nil
	})
	return out, err
}

func (g *mcpKeyGate) begin() (func(), bool) {
	return g.server.tasksInFlight.end, g.server.tasksInFlight.begin()
}

// mcpOutputs 是 output 的取值，按推荐的使用顺序排列。
var mcpOutputs = []serviceOutput{outputData, outputCharts, outputConclusions}

// publicMCPHandler 实现对外 MCP 的工具与说明书。
type publicMCPHandler struct {
	gate mcpGate
	// pollEvery 与 retryAfter 是轮询任务和并发受限后重试的间隔，零值使用默认值，测试时缩短。
	pollEvery, retryAfter time.Duration
}

// tools 列出对外工具。说明写给调用方的智能体：何时使用、怎样分别传参、下一步做什么。
func (h *publicMCPHandler) tools() []mcpToolDefinition {
	readOnly := func(title string) body {
		return body{"title": title, "readOnlyHint": true, "destructiveHint": false, "openWorldHint": false}
	}
	str := func(description string) body { return body{"type": "string", "description": description} }
	integer := func(low, high int, description string) body {
		return body{"type": "integer", "minimum": low, "maximum": high, "description": description}
	}
	kind := body{"type": "string", "enum": []string{subjectDataset, subjectUnit, subjectTopic}, "description": "对象类别：dataset 数据集、unit 分析单元、topic 分析主题"}
	code := str("对象编码，取自 list_objects")
	wait := integer(0, mcpMaxWait, "等待后台任务完成的秒数，默认 "+strconv.Itoa(mcpDefaultWait)+"；0 表示立即返回任务编号")
	page := integer(1, maxResultPage, "页码，从 1 开始，仅用于数据")
	size := integer(1, maxResultPageSize, "每页行数，默认 "+strconv.Itoa(defaultResultPageSize)+"，仅用于数据")
	resultID := str("只返回指定的数据集合，取自结果的 datasets[].resultId；翻页时必填，仅用于数据")
	html := body{"type": "boolean", "description": "图形卡片是否附带可嵌入网页的 HTML，默认不附带以节省篇幅"}
	strict := func(properties body, required ...string) body {
		schema := schemaObject(properties, required...)
		schema["additionalProperties"] = false
		return schema
	}
	list := func(item body, description string) body {
		return body{"type": "array", "minItems": 1, "maxItems": mcpMaxCalls, "items": item, "description": description}
	}
	return []mcpToolDefinition{
		{"get_manual", "返回使用说明书：工具用法、当前授权可用的对象与各自的参数、多对象分别传参的完整示例、错误处理。第一次使用时先读。", strict(body{}), readOnly("使用说明书")},
		{"list_objects", "列出当前授权可用的数据集、分析单元与分析主题，以及每个对象可用的 output。", strict(body{"kind": kind}), readOnly("可用对象")},
		{"describe_objects", "返回一个或多个对象的参数（名称、类型、格式、是否必填）、章节、字段与调用示例。各对象的参数互不相同，调用 query_objects 前先核对。",
			strict(body{"objects": list(strict(body{"kind": kind, "code": code}, "kind", "code"), "要查看的对象")}, "objects"), readOnly("对象说明")},
		{"query_objects", "调用一个或多个对象。每一项是一次独立的调用，params 只作用于该项，不同对象分别填写各自的参数；同一对象也可以用不同参数出现多次。" +
			"结果按提交顺序返回，某一项失败不影响其他项。结论需要撰写与核对，未在等待时间内完成的项返回 status=running 与 jobId，用 get_results 取回，不要重新提交。",
			strict(body{
				"calls": list(strict(body{
					"id":          str("自定的标识，原样返回，便于区分同一对象的多次调用；默认为序号"),
					"kind":        kind,
					"code":        code,
					"output":      body{"type": "string", "enum": mcpOutputs, "description": "data 数据、charts 图形卡片、conclusions 结论；数据集只有 data"},
					"params":      body{"type": "object", "additionalProperties": true, "description": "本项的参数，名称与格式见 describe_objects；没有参数时传 {}"},
					"sectionCode": str("只调用主题中的一个章节，取自 describe_objects 的 sections，仅用于主题"),
					"datasetId":   str("只使用所选章节中的一个数据集，仅用于主题，须同时指定 sectionCode"),
					"resultId":    resultID, "page": page, "pageSize": size,
					"refresh":        body{"type": "boolean", "description": "要求按最新数据核对结论，不直接使用已有成品，仅用于结论"},
					"async":          body{"type": "boolean", "description": "数据与图形卡片也改用后台任务。数据量大、曾经超时的对象使用；结论始终如此"},
					"includeHtml":    html,
					"serviceVersion": integer(1, 1<<31-1, "发行版编号，省略时使用授权的发行版"),
				}, "kind", "code", "output"), "要执行的调用，每项各自传参"),
				"waitSeconds": wait,
			}, "calls"), readOnly("分别传参调用对象")},
		{"get_results", "取回后台任务的结果（传 jobId），或读取已保存结果的其他页（传 executionId）。翻页读取同一份数据，不重新查数。结果保存 24 小时。",
			strict(body{
				"items": list(strict(body{
					"id": str("自定的标识，原样返回；默认为序号"), "kind": kind, "code": code,
					"jobId":       str("query_objects 返回的任务编号，与 executionId 二选一"),
					"executionId": str("结果的执行编号，与 jobId 二选一"),
					"resultId":    resultID, "page": page, "pageSize": size, "includeHtml": html,
				}, "kind", "code"), "要取回的结果"),
				"waitSeconds": wait,
			}, "items"), readOnly("取回结果与翻页")},
	}
}

// call 执行一个工具，参数错误与平台错误都以工具结果返回，便于智能体改正后重试。
func (h *publicMCPHandler) call(ctx context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	fail := func(err error) mcpToolResult {
		p := asProblem(err)
		return mcpToolError(body{"error": p, "hint": mcpHint(p)})
	}
	switch name {
	case "get_manual":
		text, err := h.manual(ctx)
		if err != nil {
			return fail(err)
		}
		return mcpToolResult{Content: []mcpContentBlock{{Type: "text", Text: text}}}
	case "list_objects":
		var input struct {
			Kind string `json:"kind"`
		}
		if err := decodeToolInput(rawArgs, &input); err != nil {
			return fail(err)
		}
		if input.Kind != "" && subjectAPIs[input.Kind] == "" {
			return fail(invalid("kind 须为 dataset、unit 或 topic", "kind"))
		}
		if err := h.gate.meter(ctx); err != nil {
			return fail(err)
		}
		objects, err := h.gate.objects(ctx, input.Kind)
		if err != nil {
			return fail(err)
		}
		return mcpToolOK(body{"objects": objects})
	case "describe_objects":
		return h.describeObjects(ctx, rawArgs, fail)
	case "query_objects":
		return h.queryObjects(ctx, rawArgs, fail)
	case "get_results":
		return h.getResults(ctx, rawArgs, fail)
	}
	return fail(invalid("没有名为 "+name+" 的工具", ""))
}

// decodeToolInput 解析工具参数，保留数值精度。未知字段一律拒绝并说明名称，避免写错的参数被忽略。
func decodeToolInput(raw json.RawMessage, dst any) error {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return invalid("工具参数格式有误："+strings.TrimPrefix(err.Error(), "json: "), "")
	}
	return nil
}

// mcpTarget 指定一个对象。
type mcpTarget struct {
	Kind string `json:"kind"`
	Code string `json:"code"`
}

// key 校验并返回对象标识。
func (o mcpTarget) key() (string, error) {
	if subjectAPIs[o.Kind] == "" {
		return "", invalid("kind 须为 dataset、unit 或 topic", "kind")
	}
	if !codePattern.MatchString(o.Code) {
		return "", invalid("code 须为对象编码，不含类别前缀", "code")
	}
	return subjectKey(o.Kind, o.Code), nil
}

// describeObjects 逐个返回对象说明，不可用的对象给出原因。
func (h *publicMCPHandler) describeObjects(ctx context.Context, rawArgs json.RawMessage, fail func(error) mcpToolResult) mcpToolResult {
	var input struct {
		Objects []mcpTarget `json:"objects"`
	}
	if err := decodeToolInput(rawArgs, &input); err != nil {
		return fail(err)
	}
	if len(input.Objects) == 0 || len(input.Objects) > mcpMaxCalls {
		return fail(invalid("objects 须包含 1 到 "+strconv.Itoa(mcpMaxCalls)+" 个对象", "objects"))
	}
	if err := h.gate.meter(ctx); err != nil {
		return fail(err)
	}
	out, failed := []mcpObject{}, 0
	for _, target := range input.Objects {
		object, err := mcpObject{Kind: target.Kind, Code: target.Code}, error(nil)
		key, err := target.key()
		if err == nil {
			object, err = h.gate.describe(ctx, key)
		}
		if err != nil {
			object.Error = asProblem(err)
			failed++
		}
		out = append(out, object)
	}
	result := mcpToolOK(body{"objects": out})
	result.IsError = failed == len(out)
	return result
}

// mcpPaging 是数据结果的分页选择。
type mcpPaging struct {
	ResultID string `json:"resultId"`
	Page     *int   `json:"page"`
	PageSize *int   `json:"pageSize"`
}

// fill 把填写了的分页选择写入 set。
func (p mcpPaging) fill(set func(name string, value any)) {
	if p.ResultID != "" {
		set("resultId", p.ResultID)
	}
	if p.Page != nil {
		set("page", *p.Page)
	}
	if p.PageSize != nil {
		set("pageSize", *p.PageSize)
	}
}

// query 返回分页选择的查询参数形式。
func (p mcpPaging) query() url.Values {
	out := url.Values{}
	p.fill(func(name string, value any) {
		if n, ok := value.(int); ok {
			value = strconv.Itoa(n)
		}
		out.Set(name, value.(string))
	})
	return out
}

// mcpCall 是 query_objects 的一项。
type mcpCall struct {
	ID string `json:"id"`
	mcpTarget
	mcpPaging
	Output         serviceOutput   `json:"output"`
	Params         json.RawMessage `json:"params"`
	SectionCode    string          `json:"sectionCode"`
	DatasetID      string          `json:"datasetId"`
	Refresh        bool            `json:"refresh"`
	Async          bool            `json:"async"`
	IncludeHTML    bool            `json:"includeHtml"`
	ServiceVersion int             `json:"serviceVersion"`
}

// payload 校验一项调用并组成接口请求体。只带填写了的字段，不适用的字段由接口拒绝。
func (c mcpCall) payload() (body, error) {
	if _, ok := outputResultTypes[c.Output]; !ok {
		return nil, invalid("output 须为 data、charts 或 conclusions", "output")
	}
	if c.Kind != subjectTopic && (c.SectionCode != "" || c.DatasetID != "") {
		return nil, invalid("sectionCode 与 datasetId 仅用于分析主题", "sectionCode")
	}
	if c.ServiceVersion < 0 {
		return nil, invalid("serviceVersion 须为正整数", "serviceVersion")
	}
	params, err := toolParams(c.Params)
	if err != nil {
		return nil, err
	}
	out := body{"params": params}
	c.fill(func(name string, value any) { out[name] = value })
	if c.SectionCode != "" {
		out["sectionCode"] = c.SectionCode
	}
	if c.DatasetID != "" {
		out["datasetId"] = c.DatasetID
	}
	if c.Refresh {
		out["refresh"] = true
	}
	return out, nil
}

// toolParams 读取一项的参数对象，兼容被编码成字符串的写法；省略时为空对象。
func toolParams(raw json.RawMessage) (map[string]any, error) {
	var text string
	if json.Unmarshal(raw, &text) == nil && strings.TrimSpace(text) != "" {
		raw = json.RawMessage(text)
	}
	params := map[string]any{}
	if len(raw) == 0 || string(raw) == "null" {
		return params, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&params); err != nil {
		return nil, invalid("params 须为对象，例如 {\"region\": \"华东\"}", "params")
	}
	return params, nil
}

// mcpOutcome 记录一项的执行过程，最后由 entry 转为返回内容。
type mcpOutcome struct {
	id, kind, code string
	output         serviceOutput
	key            string
	page           mcpPaging
	html           bool

	jobID, requestID string
	result           body
	err              error
}

// newOutcome 建立一项的记录，未填标识时使用从 1 开始的序号。
func newOutcome(index int, id string, target mcpTarget) *mcpOutcome {
	return &mcpOutcome{id: cmp.Or(id, strconv.Itoa(index+1)), kind: target.Kind, code: target.Code}
}

// entry 组成返回内容：succeeded 带 result，running 带 jobId，failed 带错误与改正方法。
func (o *mcpOutcome) entry() body {
	out := body{"id": o.id, "kind": o.kind, "code": o.code}
	if o.output != "" {
		out["output"] = o.output
	}
	if o.requestID != "" {
		out["requestId"] = o.requestID
	}
	switch {
	case o.err != nil:
		p := asProblem(o.err)
		out["status"], out["error"] = "failed", p
		if hint := mcpHint(p); hint != "" {
			out["hint"] = hint
		}
	case o.result != nil:
		if charts, ok := o.result["charts"].([]resultChartSpec); ok && !o.html {
			charts = slices.Clone(charts)
			for i := range charts {
				charts[i].HTML = ""
			}
			o.result["charts"] = charts
		}
		out["status"], out["result"] = "succeeded", o.result
	default:
		out["status"], out["jobId"] = "running", o.jobID
		out["hint"] = "仍在处理。稍后用 get_results 传入同一 kind、code 与 jobId 取回，不要重新提交。"
	}
	return out
}

// mcpHint 按错误码给出智能体可以采取的下一步。
func mcpHint(p *problem) string {
	switch p.Code {
	case "INVALID_PARAMETERS", "INVALID_REQUEST":
		return "用 describe_objects 核对该对象的参数名称、类型与格式，改正后只重新提交这一项。"
	case "FORBIDDEN", "OUTPUT_NOT_SUBSCRIBED":
		return "没有该对象的授权，用 list_objects 查看可用对象，或请管理员在 MCP 使用的 API Key 中增加授权。"
	case "RESOURCE_NOT_FOUND":
		return "对象、任务或结果不存在，或已超过 24 小时。用 list_objects 核对编码与类别。"
	case "OUTPUT_TYPE_UNAVAILABLE":
		return "该对象没有开放这种 output，用 list_objects 查看可用的 output。"
	case "RESULT_TOO_LARGE":
		return "匹配的数据过多，请增加筛选参数缩小范围。"
	case "RATE_LIMITED", "CONCURRENCY_LIMITED", "QUEUE_LIMITED", "SERVICE_UPDATING":
		return "稍后再试，一次少提交几项。"
	case "OPERATION_TIMEOUT", "SOURCE_TIMEOUT":
		return "对该项设置 async=true 改用后台任务，或缩小筛选范围。"
	}
	return ""
}

// finish 汇总各项。全部失败时整次调用标为错误。
func (h *publicMCPHandler) finish(outcomes []*mcpOutcome) mcpToolResult {
	entries, count := []body{}, map[string]int{"succeeded": 0, "running": 0, "failed": 0}
	for _, o := range outcomes {
		entry := o.entry()
		count[entry["status"].(string)]++
		entries = append(entries, entry)
	}
	result := mcpToolOK(body{"results": entries, "summary": count})
	result.IsError = count["failed"] == len(entries)
	return result
}

// waitUntil 校验等待秒数并返回截止时间。
func waitUntil(seconds *int) (time.Time, error) {
	wait := mcpDefaultWait
	if seconds != nil {
		wait = *seconds
	}
	if wait < 0 || wait > mcpMaxWait {
		return time.Time{}, invalid("waitSeconds 须为 0 到 "+strconv.Itoa(mcpMaxWait), "waitSeconds")
	}
	return time.Now().Add(time.Duration(wait) * time.Second), nil
}

// queryObjects 执行多项调用：先提交后台任务，再并行读取数据与图形卡片，最后在剩余时间内等待任务完成。
func (h *publicMCPHandler) queryObjects(ctx context.Context, rawArgs json.RawMessage, fail func(error) mcpToolResult) mcpToolResult {
	var input struct {
		Calls       []mcpCall `json:"calls"`
		WaitSeconds *int      `json:"waitSeconds"`
	}
	if err := decodeToolInput(rawArgs, &input); err != nil {
		return fail(err)
	}
	if len(input.Calls) == 0 || len(input.Calls) > mcpMaxCalls {
		return fail(invalid("calls 须包含 1 到 "+strconv.Itoa(mcpMaxCalls)+" 项调用", "calls"))
	}
	deadline, err := waitUntil(input.WaitSeconds)
	if err != nil {
		return fail(err)
	}
	end, ok := h.gate.begin()
	if !ok {
		return fail(errServiceUpdating())
	}
	defer end()

	outcomes := make([]*mcpOutcome, len(input.Calls))
	var reads []func()
	for i, call := range input.Calls {
		o := newOutcome(i, call.ID, call.mcpTarget)
		o.output, o.page, o.html = call.Output, call.mcpPaging, call.IncludeHTML
		outcomes[i] = o
		var payload body
		if o.key, o.err = call.key(); o.err == nil {
			payload, o.err = call.payload()
		}
		if o.err != nil {
			continue
		}
		query := url.Values{}
		if call.ServiceVersion > 0 {
			query.Set("serviceVersion", strconv.Itoa(call.ServiceVersion))
		}
		path := "/" + string(call.Output)
		if call.Output != outputConclusions && !call.Async {
			reads = append(reads, func() {
				o.result, o.requestID, o.err = h.invoke(ctx, http.MethodPost, o.key, path, query, payload, false)
			})
			continue
		}
		var job body
		if job, o.requestID, o.err = h.invoke(ctx, http.MethodPost, o.key, path, query, payload, true); o.err == nil {
			o.jobID, _ = job["jobId"].(string)
		}
	}
	slots := make(chan struct{}, mcpParallelReads)
	var group sync.WaitGroup
	for _, read := range reads {
		group.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			read()
		})
	}
	group.Wait()
	h.await(ctx, outcomes, deadline)
	return h.finish(outcomes)
}

// getResults 取回任务结果或已保存结果的一页。
func (h *publicMCPHandler) getResults(ctx context.Context, rawArgs json.RawMessage, fail func(error) mcpToolResult) mcpToolResult {
	var input struct {
		Items []struct {
			ID string `json:"id"`
			mcpTarget
			mcpPaging
			JobID       string `json:"jobId"`
			ExecutionID string `json:"executionId"`
			IncludeHTML bool   `json:"includeHtml"`
		} `json:"items"`
		WaitSeconds *int `json:"waitSeconds"`
	}
	if err := decodeToolInput(rawArgs, &input); err != nil {
		return fail(err)
	}
	if len(input.Items) == 0 || len(input.Items) > mcpMaxCalls {
		return fail(invalid("items 须包含 1 到 "+strconv.Itoa(mcpMaxCalls)+" 项", "items"))
	}
	deadline, err := waitUntil(input.WaitSeconds)
	if err != nil {
		return fail(err)
	}
	outcomes := make([]*mcpOutcome, len(input.Items))
	for i, item := range input.Items {
		o := newOutcome(i, item.ID, item.mcpTarget)
		o.page, o.html = item.mcpPaging, item.IncludeHTML
		outcomes[i] = o
		if o.key, o.err = item.key(); o.err != nil {
			continue
		}
		if (item.JobID == "") == (item.ExecutionID == "") {
			o.err = invalid("jobId 与 executionId 须填写其中一个", "jobId")
			continue
		}
		if item.JobID != "" {
			o.jobID = item.JobID
			continue
		}
		h.fetch(ctx, o, item.ExecutionID)
	}
	h.await(ctx, outcomes, deadline)
	return h.finish(outcomes)
}

// await 等待后台任务完成并取回结果，到截止时间仍未完成的保持 running。任务至少查询一次。
func (h *publicMCPHandler) await(ctx context.Context, outcomes []*mcpOutcome, deadline time.Time) {
	for {
		var ids []string
		for _, o := range outcomes {
			if o.jobID != "" && o.result == nil && o.err == nil {
				ids = append(ids, o.jobID)
			}
		}
		if len(ids) == 0 {
			return
		}
		states, err := h.gate.jobs(ctx, ids)
		pending := false
		for _, o := range outcomes {
			if o.jobID == "" || o.result != nil || o.err != nil {
				continue
			}
			state, found := states[o.jobID]
			switch {
			case err != nil:
				o.err = err
			case !found:
				o.err = missing()
			case state.status == "succeeded":
				h.fetch(ctx, o, state.executionID)
			case state.status == "failed":
				o.err = &problem{Status: http.StatusUnprocessableEntity, Code: state.code, Message: cmp.Or(state.message, "任务执行失败")}
			default:
				pending = true
			}
		}
		if !pending || !time.Now().Before(deadline) || !sleepContext(ctx, cmp.Or(h.pollEvery, time.Second)) {
			return
		}
	}
}

// fetch 读取已保存的结果。对象与凭据由接口核对，不能用其他对象的编号取数。
func (h *publicMCPHandler) fetch(ctx context.Context, o *mcpOutcome, executionID string) {
	if !codePattern.MatchString(executionID) || !strings.HasPrefix(executionID, "run_") {
		o.err = missing()
		return
	}
	o.result, o.requestID, o.err = h.invoke(ctx, http.MethodGet, o.key, "/executions/"+executionID, o.page.query(), nil, false)
	if o.err == nil {
		o.result["executionId"] = executionID
	}
}

// invoke 执行一次接口调用。同一凭据的并发已满时稍候重试，多项同时提交时不必由调用方处理。
func (h *publicMCPHandler) invoke(ctx context.Context, method, key, path string, query url.Values, payload body, async bool) (body, string, error) {
	for attempt := 1; ; attempt++ {
		result, id, err := h.gate.invoke(ctx, method, key, path, query, payload, async)
		if err == nil || attempt == 5 || asProblem(err).Code != "CONCURRENCY_LIMITED" || !sleepContext(ctx, cmp.Or(h.retryAfter, 2*time.Second)) {
			return result, id, err
		}
	}
}

// sleepContext 等待一段时间，请求取消时提前返回假。
func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
