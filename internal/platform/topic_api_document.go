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
	// Types 是请求体 type 可选的输出类型，首项为默认值。
	Types []string `json:"types,omitempty"`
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
		doc.Operations = append(doc.Operations, op)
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

func (s *Server) topicConclusionAPIOperation(t *tenantState, cfg serviceConfig, topic topicConfig, path string) (topicAPIOperation, error) {
	op := topicAPIOperation{
		Title:             "分析结论",
		Method:            "POST",
		Path:              path + "/conclusions",
		ParameterEndpoint: path + "/conclusions/parameters",
		Parameters:        topicDocumentParameters(cfg, topic),
		Constraints:       cfg.Constraints,
		Notes: []string{
			"鉴权采用两步换票机制：先调用 POST /api/v1/auth/token 提交长期有效的账号密码（username / password，永不过期，直至手动撤销）换取短期 accessToken（默认有效期 3600 秒），再在请求头中携带 Authorization: Bearer <accessToken> 调用结论接口。",
			"响应采用 Server-Sent Events（Content-Type: text/event-stream; charset=utf-8），默认仅输出最终分析结论，不返回证据明细、单元中间元数据或系统包装字段。",
			"流启动前的鉴权（401）、权限（403）、限流（429）、资源不存在（404）、参数校验（400）及配置异常（409）仍返回标准 JSON 错误响应；进入流式阶段后，等待生成期间会定期发送 `: keep-alive` 注释心跳防止代理超时。",
			"请求体提交 params 对象，可选 sectionCode（及对应 datasetId）聚焦单个章节结论；支持 Prefer: respond-async 异步排队，完成后通过 GET /executions/{executionId} 获取仅含 title 与 sections 的 JSON 结论（或带 Accept: text/event-stream 以相同 SSE 事件流读取）。",
		},
		Fields: []topicAPIField{
			{"data.event = message", "object", "唯一的事件类型：{\"event\":\"message\",\"answer\":\"<p>本周东区…\"}，结论撰写期间逐 token 推送 HTML 增量，按到达顺序拼接 answer 即得完整结论 HTML（h3 标题、section/h4 板块、p 段落、ul/li 要点、table 表格），连接正常关闭即表示结束；运行时错误同样以 message 推送错误提示"},
		},
	}
	op.Types = []string{resultConclusion}
	if topic.Compiled != nil {
		op.Types = topic.Outputs.allowed()
	}
	if len(op.Types) > 1 {
		op.Notes = append(op.Notes, "请求体可选 type 选择输出类型：conclusion 为结论（不填时的默认值），data 为各单元经规则加工后的数据集合，chart 为据此生成的图表数据。数据与图表不调用模型，通常数秒内返回。")
	}
	if slices.Contains(op.Types, resultData) {
		op.Fields = append(op.Fields, topicAPIField{"data.data（type = data）", "object", fmt.Sprintf("只推送一个事件：{\"event\":\"message\",\"type\":\"data\",\"data\":{\"type\",\"title\",\"datasets\"}}。datasets[] 含 sectionCode、name、columns[{field,name,type}]、rows（以 field 为键）、total 与 truncated；每个数据集合至多 %d 行，合计至多 %d 行", resultRowsPerDataset, resultRowsTotal)})
	}
	if slices.Contains(op.Types, resultChart) {
		op.Fields = append(op.Fields, topicAPIField{"data.data（type = chart）", "object", "只推送一个事件，data 含 charts[]：title、kind（bar 柱状图 / line 折线图）、categoryName、categories 与 series[{name,unit,data}]，data 与 categories 一一对应；没有适合绘图的分组数据时在 notes 中说明"})
	}
	if len(op.Types) > 1 {
		op.Fields = append(op.Fields, topicAPIField{"data.error", "object", "请求数据或图表时的运行时错误：{\"code\",\"message\"}"})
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
