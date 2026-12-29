package platform

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"rulehub/internal/engine"
)

const topicAPIDocPage = "/topic-api-docs"
const topicAPIDocAPI = "/api/v1" + topicAPIDocPage

type topicAPIDocument struct {
	// Kind 为 topic、unit 或 dataset，决定编码与版本的名称。
	Kind       string              `json:"kind"`
	Name       string              `json:"name"`
	Code       string              `json:"topicCode"`
	Version    int                 `json:"topicVersion"`
	Operations []topicAPIOperation `json:"operations"`
}

type topicAPIOperation struct {
	Title             string `json:"title"`
	Method            string `json:"method"`
	Path              string `json:"path"`
	ParameterEndpoint string `json:"parameterEndpoint,omitempty"`
	Parameters        []body `json:"parameters,omitempty"`
	// BodyFields 是请求体中与 params 同级的字段（目前只有结论接口的 refresh），格式与 Parameters 相同。
	BodyFields  []body              `json:"bodyFields,omitempty"`
	Constraints []engine.Constraint `json:"constraints,omitempty"`
	Notes       []string            `json:"notes"`
	Fields      []topicAPIField     `json:"fields"`
	Sections    []topicAPISection   `json:"sections,omitempty"`
	// Output 是接口路径末段：conclusions、data 或 charts。
	Output serviceOutput `json:"output"`
}

type topicAPISection struct {
	Code            string                   `json:"code"`
	Title           string                   `json:"title"`
	Datasets        []topicAPIDataset        `json:"datasets,omitempty"`
	Fields          []topicAPIField          `json:"fields,omitempty"`
	ParameterGroups []topicAPIParameterGroup `json:"parameterGroups,omitempty"`
}

type topicAPIParameterGroup struct {
	DatasetID  string   `json:"datasetId"`
	Parameters []string `json:"parameters"`
}

type topicAPIDataset struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Grain string `json:"grain,omitempty"`
}

type topicAPIField struct {
	Path        string `json:"path"`
	Type        string `json:"type"`
	Description string `json:"description"`
}

func (s *Server) topicAPIDocToken(tenantID string, topic *object) []byte {
	signer := hmac.New(sha256.New, s.cursorKey)
	signer.Write([]byte("rulehub/topic-api-document/v1\x00"))
	signer.Write([]byte(fingerprint([]string{tenantID, topic.Code, topic.APIDocShareID})))
	return signer.Sum(nil)
}

func (s *Server) topicAPIDocSharePath(tenantID string, topic *object) string {
	if topic.APIDocShareID == "" {
		return ""
	}
	token := base64.RawURLEncoding.EncodeToString(s.topicAPIDocToken(tenantID, topic))
	return topicAPIDocPage + "/" + url.PathEscape(tenantID) + "/" + url.PathEscape(topic.Code) + "#" + token
}

func (s *Server) manageTopicAPIDoc(rq *request, o *object) (any, int, error) {
	if !rq.canManageObject("topics", o) {
		return nil, 0, denied()
	}
	// 单元与数据集的分享标识保存在受管服务上，没有发行版时也就没有可分享的文档。
	ledger := subjectLedger(rq.tenant, o)
	if ledger == nil {
		ledger = &object{Code: o.Code}
	}
	if rq.r.Method == http.MethodDelete {
		if ledger.APIDocShareID != "" {
			ledger.APIDocShareID = ""
			rq.audit("topic.apiDocument.revoke", o.Code)
		}
		return body{"sharePath": ""}, http.StatusOK, nil
	}
	if rq.r.Method != http.MethodGet && rq.r.Method != http.MethodPost {
		return nil, 0, missing()
	}
	doc, err := s.buildTopicAPIDocument(rq.tenant, o)
	if err != nil {
		return nil, 0, err
	}
	if rq.r.Method == http.MethodPost {
		if rq.tenant.Status != "formal" && !rq.ownerMode {
			return nil, 0, formalRequired()
		}
		if len(doc.Operations) == 0 {
			return nil, 0, issue(409, "TOPIC_API_DOCUMENT_UNAVAILABLE", "请先发布可用的发行版", "")
		}
		if ledger.APIDocShareID == "" {
			ledger.APIDocShareID = randomToken()
			rq.audit("topic.apiDocument.share", o.Code)
		}
	}
	return body{"document": doc, "sharePath": s.topicAPIDocSharePath(rq.tenant.ID, ledger)}, http.StatusOK, nil
}

func (s *Server) sharedTopicAPIDoc(rq *request) (topicAPIDocument, error) {
	var empty topicAPIDocument
	parts := strings.Split(strings.TrimPrefix(rq.r.URL.Path, topicAPIDocAPI+"/"), "/")
	auth := strings.Fields(rq.r.Header.Get("Authorization"))
	plain := ""
	if len(parts) == 2 {
		_, plain = splitSubject(parts[1])
	}
	if rq.r.Method != http.MethodGet || len(parts) != 2 || !codePattern.MatchString(parts[0]) || !codePattern.MatchString(plain) ||
		len(auth) != 2 || !strings.EqualFold(auth[0], "Bearer") || len(auth[1]) != base64.RawURLEncoding.EncodedLen(sha256.Size) {
		return empty, missing()
	}
	token, err := base64.RawURLEncoding.Strict().DecodeString(auth[1])
	if err != nil {
		return empty, missing()
	}
	tenant, err := s.store.load(rq.r.Context(), s.store.db, parts[0], false)
	if errors.Is(err, pgx.ErrNoRows) {
		return empty, missing()
	}
	if err != nil {
		return empty, err
	}
	o := tenant.subject(parts[1])
	if tenant.Status == "frozen" || o == nil || o.DeletedAt != nil {
		return empty, missing()
	}
	ledger := subjectLedger(tenant, o)
	if ledger == nil || ledger.APIDocShareID == "" || !hmac.Equal(token, s.topicAPIDocToken(tenant.ID, ledger)) {
		return empty, missing()
	}
	doc, err := s.buildTopicAPIDocument(tenant, o)
	if err != nil {
		return empty, err
	}
	if len(doc.Operations) == 0 {
		return empty, missing()
	}
	return doc, nil
}

func (s *Server) buildTopicAPIDocument(t *tenantState, o *object) (topicAPIDocument, error) {
	kind, code := splitSubject(o.Code)
	doc := topicAPIDocument{Kind: kind, Name: code, Code: code, Operations: []topicAPIOperation{}}
	target := subjectReference(o.Code, 0).storedSnapshot(t)
	if target == nil {
		return doc, nil
	}
	doc.Version = target.Version
	if kind == subjectDataset {
		doc.Name = t.latestDataset(code).Name
	} else {
		doc.Name = cmp.Or(nameOf(target.Config), code)
	}
	_, release, cfg := currentTopicService(t, o, "conclusion-services")
	if release == nil {
		return doc, nil
	}
	// 单元与数据集的文档写明实际对外的版本，它可能落后于最新版本。
	if operations, err := s.releaseOperations(t, o.Code, release, cfg); err == nil {
		doc.Operations = operations
		if kind != subjectTopic {
			doc.Version = cfg.Version
		}
	}
	return doc, nil
}

// releaseOperations 生成一个发行版各接口的说明，内容取自发行版锁定的版本。接口文档与对外 MCP 共用。
func (s *Server) releaseOperations(t *tenantState, key string, release *version, cfg serviceConfig) ([]topicAPIOperation, error) {
	view, path := request{tenant: t}, subjectAPIPath(key)
	if err := view.useReleaseManifest(release); err != nil {
		return nil, err
	}
	if cfg.Dataset != nil {
		a, _, err := lockedDataset(view.tenant, release)
		if err != nil {
			return nil, err
		}
		return []topicAPIOperation{view.tenant.datasetAPIOperation(a, *cfg.Dataset, path)}, nil
	}
	topicRelease := cfg.topicReference().storedSnapshot(view.tenant)
	if topicRelease == nil {
		return nil, missing()
	}
	contract, err := cfg.serviceSearchTopic(view.tenant, topicRelease.Config)
	if err != nil {
		return nil, err
	}
	op, err := s.topicConclusionAPIOperation(view.tenant, cfg, contract, path)
	if err != nil {
		return nil, err
	}
	operations := []topicAPIOperation{}
	kind, _ := splitSubject(key)
	for _, output := range contract.outputs() {
		item := op.forOutput(output, path)
		if kind == subjectUnit {
			item = item.forUnit()
		}
		operations = append(operations, item)
	}
	return operations, nil
}

func (topic topicConfig) documentParameterGroups(cfg engine.Config, visible func(string) bool) []topicAPIParameterGroup {
	names := make(map[string]string, len(topic.SearchParameters))
	for _, p := range topic.SearchParameters {
		if p.ParameterID != "" {
			names[p.ParameterID] = p.Name
		}
	}
	var groups []topicAPIParameterGroup
	for _, dataset := range cfg.Datasets {
		if len(dataset.APIInputParams) == 0 || !visible(dataset.DatasetID) {
			continue
		}
		for _, input := range dataset.APIInputParams {
			var keys []string
			for _, id := range input.ParameterIDs {
				if name, ok := names[id]; ok {
					keys = append(keys, name)
				}
			}
			if len(keys) > 1 {
				groups = append(groups, topicAPIParameterGroup{DatasetID: dataset.DatasetID, Parameters: keys})
			}
		}
	}
	return groups
}

func topicDocumentParameters(cfg serviceConfig, topic topicConfig) []body {
	if cfg.usesTopicParameters() {
		return topic.publicSearchContract()
	}
	params := make([]body, 0, len(cfg.Parameters))
	for _, p := range cfg.Parameters {
		item := body{"name": p.Name, "type": p.Type, "required": p.Required}
		if p.Type == "date" {
			item["inputFormat"] = "YYYY-MM-DD"
		}
		if p.Default != nil {
			item["default"] = p.Default
		}
		if len(p.Enum) != 0 {
			item["enum"] = p.Enum
		}
		if p.Min != nil {
			item["min"] = p.Min
		}
		if p.Max != nil {
			item["max"] = p.Max
		}
		if len(p.SectionCodes) > 0 {
			item["sectionCodes"] = p.SectionCodes
		}
		params = append(params, item)
	}
	return params
}

// forUnit 去掉只对主题有意义的内容：单元只有自身一个章节，调用时不必填写 sectionCode。
func (op topicAPIOperation) forUnit() topicAPIOperation {
	replace := strings.NewReplacer(
		"可选 sectionCode（及对应 datasetId）聚焦单个章节结论", "可选 datasetId 只使用单元中的一个数据集",
		"综合多个单元的结论须先核对数字与表述，正文可能在数十秒后一次到达", "结论须先核对数字与表述，正文可能在数十秒后到达",
		"检索参数、sectionCode 与 datasetId", "检索参数与 datasetId",
		"主题名称，指定单个章节时为章节名称", "单元名称",
		"返回各单元经规则加工后的数据集合", "返回单元经规则加工后的数据集合",
	)
	op.Notes, op.Fields, op.Sections = slices.Clone(op.Notes), slices.Clone(op.Fields), nil
	for i := range op.Notes {
		op.Notes[i] = replace.Replace(op.Notes[i])
	}
	for i := range op.Fields {
		op.Fields[i].Description = replace.Replace(op.Fields[i].Description)
	}
	return op
}

// datasetAPIOperation 是数据集「数据」接口的说明，列出公开字段。
func (t *tenantState) datasetAPIOperation(a *businessAsset, release datasetRelease, path string) topicAPIOperation {
	op := topicAPIOperation{Output: outputData, Title: "数据接口", Method: "POST", Path: path + "/data", ParameterEndpoint: path + "/data/parameters",
		Parameters: t.datasetParameters(a, release),
		Notes: []string{
			fmt.Sprintf("返回数据集中符合条件的行，只含公开字段。page 从 1 开始，pageSize 默认 %d、最多 %d；一次调用最多匹配 %d 行，超出时返回 422 并提示增加筛选条件，不会返回截断的数据。", defaultResultPageSize, maxResultPageSize, datasetServiceRows),
			"翻页请用首次返回的 executionId 调用 GET " + path + "/data/{executionId}?page=2&pageSize=…：读取已保存的结果，不重新查数，各页来自同一份数据。重新 POST 会读取最新数据。",
			"未在下表列出的参数会被拒绝。支持 Prefer: respond-async 异步排队。",
		},
		Fields: []topicAPIField{
			{"executionId", "string", "本次执行的编号，结果保存 24 小时"},
			{"expiresAt", "string", "保存的结果到期时间"},
			{"title", "string", "数据集名称"},
			{"datasets[]", "array", "固定一个数据集合，resultId 为 " + datasetResultID},
			{"datasets[].columns[]", "array", "列定义 {field,name,type}"},
			{"datasets[].total / page / pageSize / totalPages", "integer", "完整行数、当前页、每页行数与总页数；页码超过总页数时 rows 为空"},
			{"datasets[].rows[]", "array", "本页数据，以 field 为键；数值以字符串传输以保持精度"},
		}}
	for _, f := range a.Table.Fields {
		if slices.Contains(release.Fields, f.ID) {
			op.Fields = append(op.Fields, topicAPIField{"datasets[].rows[]." + fieldName(f), f.Type, a.fieldLabel(f)})
		}
	}
	return op
}

// forOutput 由结论接口的说明派生数据或图形卡片接口的说明：检索参数、约束与章节相同，路径、返回方式和字段不同。
func (op topicAPIOperation) forOutput(output serviceOutput, path string) topicAPIOperation {
	if output == outputConclusions {
		return op
	}
	op.Output, op.Path = output, path+"/"+string(output)
	// refresh 只属于结论接口，派生出的数据与图形卡片接口不带。
	op.BodyFields = nil
	op.ParameterEndpoint = op.Path + "/parameters"
	shared := "与结论接口使用相同的票据、检索参数、sectionCode 与 datasetId；不调用模型，直接返回 JSON。支持 Prefer: respond-async 异步排队。"
	execution := []topicAPIField{
		{"executionId", "string", "本次执行的编号，结果保存 24 小时"},
		{"expiresAt", "string", "保存的结果到期时间"},
		{"title", "string", "主题名称，指定单个章节时为章节名称"},
	}
	if output == outputCharts {
		op.Title = "图形卡片接口"
		op.Notes = []string{"一次可返回多张图形卡片。charts[].html 是可直接嵌入的完整卡片，含标题、指标选择、图形、数据表与样式，不依赖脚本和外部资源；也可用 categories 与 series 自行绘图。", shared}
		op.Fields = append(execution, topicAPIField{"charts[]", "array", "每张图含 sectionCode、dataset、title、cardType（column 柱状图、bar 条形图、line 折线图、combo 组合图、pie 饼图、waterfall 瀑布图、stat 指标卡）、categoryName、categories 与 series，data 与 categories 一一对应；含 groupName 时为分组对比，series[].group 为所属分组"},
			topicAPIField{"charts[].html", "string", "完整卡片的 HTML，可插入页面或作为 iframe 的 srcdoc；多张图各有一张，可全部展示或只取其中几张"},
			topicAPIField{"charts[].series[]", "array", "可选指标 {field,name,unit,kind,axis,panel,selected,data}：axis 为 left 或 right，panel 相同的指标共用绘图区，selected 表示默认显示"},
			topicAPIField{"notes[]", "array", "本次没有数据的结果，以及没有中文名称的字段"})
		return op
	}
	op.Title = "数据接口"
	op.Notes = []string{
		fmt.Sprintf("返回各单元经规则加工后的数据集合，每个集合独立分页：page 从 1 开始，pageSize 默认 %d、最多 %d。传 resultId 只返回该集合。", defaultResultPageSize, maxResultPageSize),
		"翻页请用首次返回的 executionId 调用 GET " + op.Path + "/{executionId}?resultId=…&page=2&pageSize=…：直接读取已保存的结果，不重新查数，各页来自同一份数据。重新 POST 会按最新数据再次加工。",
		shared,
	}
	op.Fields = append(execution, topicAPIField{"datasets[]", "array", "数据集合：resultId（翻页时使用）、sectionCode、sectionTitle、name，intermediate 为 true 表示中间结果"},
		topicAPIField{"datasets[].columns[]", "array", "列定义 {field,name,type}"},
		topicAPIField{"datasets[].rows[]", "array", "本页数据，以 field 为键；数值以字符串传输以保持精度"},
		topicAPIField{"datasets[].total / page / pageSize / totalPages", "integer", "完整行数、当前页、每页行数与总页数；页码超过总页数时 rows 为空"})
	return op
}

func (s *Server) topicConclusionAPIOperation(t *tenantState, cfg serviceConfig, topic topicConfig, path string) (topicAPIOperation, error) {
	op := topicAPIOperation{
		Output:            outputConclusions,
		Title:             "结论接口",
		Method:            "POST",
		Path:              path + "/conclusions",
		ParameterEndpoint: path + "/conclusions/parameters",
		Parameters:        topicDocumentParameters(cfg, topic),
		Constraints:       cfg.Constraints,
		Notes: []string{
			"鉴权采用两步换票机制：先调用 POST /api/v1/auth/token 提交长期有效的账号密码（username / password，永不过期，直至手动撤销）换取短期 accessToken（默认有效期 3600 秒），再在请求头中携带 Authorization: Bearer <accessToken> 调用结论接口。",
			"响应采用 Server-Sent Events（Content-Type: text/event-stream; charset=utf-8），默认仅输出最终分析结论，不返回证据明细、单元中间元数据或系统包装字段。",
			"流启动前的鉴权（401）、权限（403）、限流（429）、资源不存在（404）、参数校验（400）及配置异常（409）仍返回标准 JSON 错误响应；进入流式阶段后，等待生成期间会定期发送 `: keep-alive` 注释心跳防止代理超时。综合多个单元的结论须先核对数字与表述，正文可能在数十秒后一次到达，请将读取超时设得足够长。",
			"请求体提交 params 对象，可选 sectionCode（及对应 datasetId）聚焦单个章节结论；支持 Prefer: respond-async 异步排队，完成后通过 GET /executions/{executionId} 获取仅含 title 与 sections 的 JSON 结论（或带 Accept: text/event-stream 以相同 SSE 事件流读取）。",
		},
		Fields: []topicAPIField{
			{"data.event = message", "object", "唯一的事件类型：{\"event\":\"message\",\"answer\":\"<p>本周东区…\"}，综合多个单元的结论核对通过后才一次推送全文，等待期间只有心跳，其余情况边撰写边推送；不要假定事件的条数与大小。按到达顺序拼接 answer 即得完整结论 HTML（h3 标题、section/h4 板块、p 段落、ul/li 要点、table 表格），连接正常关闭即表示结束；运行时错误同样以 message 推送错误提示"},
		},
	}
	// 只有编制过的发行版才保存结论成品（见 external_results.go 中的同一判断），未编制的发行版每次调用都重新撰写，
	// 因此不写成品与 refresh 的说明，避免调用方误以为结论会被沿用。
	if topic.Compiled != nil {
		op.Notes = append(op.Notes, productDocumentNotes()...)
		op.BodyFields = productBodyFields()
	}
	for _, entry := range topic.Sections {
		index := slices.IndexFunc(cfg.Sections, func(p publicSection) bool { return p.Code == entry.Code })
		unit := entry.reference().snapshot(t)
		if index < 0 || unit == nil {
			return op, issue(409, "CONFIGURATION_UNAVAILABLE", "已发布服务的章节或单元版本不可用", "")
		}
		config, err := engine.DecodeConfig(unit.Config)
		if err != nil {
			return op, err
		}
		section := topicAPISection{Code: entry.Code, Title: entry.Title}
		datasets := sceneDatasets(config)
		for i, dataset := range datasets {
			binding, found := s.resolveTable(t, dataset.TableID)
			if !found || binding.Disabled || !slices.ContainsFunc(cfg.Sections[index].Datasets, func(public publicDataset) bool {
				return public.DatasetID == dataset.DatasetID && len(public.Fields) > 0
			}) {
				return op, issue(409, "CONFIGURATION_UNAVAILABLE", "已发布服务的数据集不可用", "")
			}
			section.Datasets = append(section.Datasets, topicAPIDataset{ID: dataset.DatasetID, Name: effectDatasetName(dataset, binding.Table.Name, i)})
		}
		section.ParameterGroups = topic.documentParameterGroups(config, func(string) bool { return true })
		op.Sections = append(op.Sections, section)
	}
	return op, nil
}

// productHours 把成品的时间常量写成「N 小时」，文档中的时长因此始终与实际行为一致。
func productHours(d time.Duration) string {
	return fmt.Sprintf("%d 小时", int(d.Hours()))
}

// productValidityNote 说明结论成品：只有请求体显式传 refresh=false 才使用，以及此时多久内直接返回、过期后如何核对、
// 数据源不可用时如何处理、直接返回成品时附带的核对时间响应头。分享页接口文档与 OpenAPI 的接口描述共用这段文字。
func productValidityNote() string {
	return "结论按「发行版 + 参数 + 数据授权」保存为成品。默认每次调用都重新撰写结论并更新成品；请求体传 \"refresh\": false 时才使用成品：" +
		productHours(productFreshWindow) + "内核对过数据的成品直接返回，不读取数据源，也不重新撰写；" +
		"同步调用直接返回成品时带响应头 " + productTimeHeader + "，值为最近一次核对数据的时间（UTC，RFC 3339），异步调用与其余情况不带此响应头。" +
		"超过 " + productHours(productFreshWindow) + "后先重新读取数据核对，加工结果没有变化就沿用原结论，有变化才重新撰写；近 " + productHours(productActiveSpan) + "调用过的参数由后台提前核对，通常不必等待。" +
		"数据源暂时不可用时，返回 " + productHours(productFallbackAge) + "内核对过的成品，并在结论末尾附「数据时间」一节。"
}

// productRefreshNote 说明请求体的 refresh 字段：省略时为 true，按最新数据重新撰写结论；传 false 才沿用成品。
// 分享页接口文档的请求参数表与 OpenAPI 请求体中该字段的描述共用这段文字。
func productRefreshNote() string {
	return "与 params 同级，默认 true：重新读取数据并重新撰写结论、更新成品，加工结果没有变化时也不沿用原结论，通常需要几分钟，" +
		"建议同时使用 Prefer: respond-async；数据源不可用时直接报错，不退回已有成品。" +
		"传 false 时沿用已有成品，数据有变化才重新撰写。" +
		"refresh 只用于结论接口，数据与图形卡片接口每次都按最新数据加工，传 true 会返回 400。"
}

// productBodyFields 列出结论接口请求体中与 params 同级的字段，分享页据此在「请求参数」表中单列一行，
// 并写进请求示例。说明文字里的一段话容易被略过，调用方主要看参数表，因此 refresh 必须出现在表里。
func productBodyFields() []body {
	return []body{{"name": "refresh", "type": "boolean", "required": false, "default": true, "description": productRefreshNote()}}
}

// productDocumentNotes 是结论接口在分享页接口文档中追加的说明：成品的使用条件、有效期与核对时间响应头。
// refresh 字段本身列在请求参数表中（productBodyFields），这里不再重复。
func productDocumentNotes() []string {
	return []string{productValidityNote()}
}
