package platform

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"rulehub/internal/engine"
)

const topicAPIDocPage = "/topic-api-docs"
const topicAPIDocAPI = "/api/v1" + topicAPIDocPage

type topicAPIDocument struct {
	Name       string              `json:"name"`
	Code       string              `json:"topicCode"`
	Version    int                 `json:"topicVersion"`
	Operations []topicAPIOperation `json:"operations"`
}

type topicAPIOperation struct {
	Title             string              `json:"title"`
	Method            string              `json:"method"`
	Path              string              `json:"path"`
	ParameterEndpoint string              `json:"parameterEndpoint,omitempty"`
	Parameters        []body              `json:"parameters,omitempty"`
	Constraints       []engine.Constraint `json:"constraints,omitempty"`
	Notes             []string            `json:"notes"`
	Fields            []topicAPIField     `json:"fields"`
	Sections          []topicAPISection   `json:"sections,omitempty"`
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
	if rq.r.Method == http.MethodDelete {
		if o.APIDocShareID != "" {
			o.APIDocShareID = ""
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
			return nil, 0, issue(409, "TOPIC_API_DOCUMENT_UNAVAILABLE", "请先发布带有可用结论输出的分析主题", "")
		}
		if o.APIDocShareID == "" {
			o.APIDocShareID = randomToken()
			rq.audit("topic.apiDocument.share", o.Code)
		}
	}
	return body{"document": doc, "sharePath": s.topicAPIDocSharePath(rq.tenant.ID, o)}, http.StatusOK, nil
}

func (s *Server) sharedTopicAPIDoc(rq *request) (topicAPIDocument, error) {
	var empty topicAPIDocument
	parts := strings.Split(strings.TrimPrefix(rq.r.URL.Path, topicAPIDocAPI+"/"), "/")
	auth := strings.Fields(rq.r.Header.Get("Authorization"))
	if rq.r.Method != http.MethodGet || len(parts) != 2 || !codePattern.MatchString(parts[0]) || !codePattern.MatchString(parts[1]) ||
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
	o := tenant.Resources["topics"][parts[1]]
	if tenant.Status == "frozen" || o == nil || o.DeletedAt != nil || o.APIDocShareID == "" ||
		!hmac.Equal(token, s.topicAPIDocToken(tenant.ID, o)) {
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
	doc := topicAPIDocument{Code: o.Code, Operations: []topicAPIOperation{}}
	target := (reference{"topics", o.Code, 0}).storedSnapshot(t)
	if target == nil {
		return doc, nil
	}
	topic, err := configDecode[topicConfig](target.Config)
	if err != nil {
		return doc, err
	}
	doc.Name, doc.Version = topic.Name, target.Version
	path := topicAPIPath(o.Code)
	_, release, cfg := currentTopicService(t, o, "conclusion-services")
	if release == nil {
		return doc, nil
	}
	view := request{tenant: t}
	if err := view.useReleaseManifest(release); err != nil {
		return doc, nil
	}
	topicRelease := cfg.topicReference().storedSnapshot(view.tenant)
	if topicRelease == nil {
		return doc, nil
	}
	contract, err := cfg.serviceSearchTopic(view.tenant, topicRelease.Config)
	if err != nil {
		return doc, nil
	}
	op, err := s.topicConclusionAPIOperation(view.tenant, cfg, contract, path)
	if err == nil {
		for _, output := range contract.outputs() {
			doc.Operations = append(doc.Operations, op.forOutput(output, path))
		}
	}
	return doc, nil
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

// forOutput 由结论接口的说明派生数据或图形卡片接口的说明：检索参数、约束与章节相同，路径、返回方式和字段不同。
func (op topicAPIOperation) forOutput(output serviceOutput, path string) topicAPIOperation {
	if output == outputConclusions {
		return op
	}
	op.Output, op.Path = output, path+"/"+string(output)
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
