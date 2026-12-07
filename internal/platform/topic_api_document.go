package platform

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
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
		Notes:             []string{"请求提交 params 对象，可选 sectionCode、datasetId 指定章节及数据集。服务按授权范围读取数据，由统一 Pi Agent 通过 MCP 工具查询聚合后生成单元结论与主题最终结论；支持 Prefer: respond-async 异步执行。"},
		Fields: []topicAPIField{
			{"requestId", "string", "请求标识"},
			{"serviceVersion / topicVersion", "integer", "服务和主题版本"},
			{"topicCode", "string", "主题编码"},
			{"queriedAt", "string", "查询时间（RFC 3339）"},
			{"complete", "boolean", "全部数据集是否完整参与分析"},
			{"sourceRowCount", "integer", "参与分析的授权数据总行数"},
			{"outputType", "string", "conclusions"},
			{"sections[]", "array", "按主题顺序返回的章节及其单元结论"},
			{"sections[].sectionCode / title / sceneCode", "string", "章节编码、标题和引用的单元编码"},
			{"sections[].unitConclusion", "object", "单元依据设计、润色规则与授权数据生成的结构化结论，含 sections、styledText 和 evidence"},
			{"sections[].unitConclusionStatus", "string", "单元数据不完整时返回 partial、missing 或 failed"},
			{"sections[].failedDatasets", "array", "本次未能参与结论的数据集及原因"},
			{"sections[].partialDatasets", "array", "分页读取中途中断、仅基于已读页参与结论的数据集"},
			{"topicConclusion", "object", "依据主题设计思路和各单元结论综合生成的主题最终结论，evidence 为引用的单元证据"},
			{"topicConclusionStatus", "string", "主题结论不可用时返回 unavailable"},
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
