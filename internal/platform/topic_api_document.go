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
			return nil, 0, issue(409, "TOPIC_API_DOCUMENT_UNAVAILABLE", "请先发布带有可用对外输出的分析主题", "")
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
	for _, kind := range topicOutputKinds {
		_, release, cfg := currentTopicService(t, o, kind)
		if release == nil {
			continue
		}
		view := request{tenant: t}
		if err := view.useReleaseManifest(release); err != nil {
			continue
		}
		topicRelease := cfg.topicReference().storedSnapshot(view.tenant)
		if topicRelease == nil {
			continue
		}
		contract, err := cfg.serviceSearchTopic(view.tenant, topicRelease.Config)
		if err != nil {
			continue
		}
		if kind == "rule-services" {
			doc.Operations = append(doc.Operations, topicRuleAPIOperations(view.tenant, cfg, contract, path)...)
			continue
		}
		op, err := s.topicResultAPIOperation(view.tenant, kind, cfg, contract, path)
		if err == nil {
			doc.Operations = append(doc.Operations, op)
		}
	}
	return doc, nil
}

func topicRuleAPIOperations(t *tenantState, cfg serviceConfig, topic topicConfig, path string) []topicAPIOperation {
	sections := make([]topicAPISection, 0, len(cfg.Scenes))
	for _, binding := range cfg.Scenes {
		unit := binding.reference().snapshot(t)
		if unit == nil {
			continue
		}
		section := topicAPISection{Code: binding.lookupCode(), Title: nameOf(unit.Config)}
		if unit.RulePackage != nil {
			for _, script := range unit.RulePackage.Scripts {
				section.Datasets = append(section.Datasets, topicAPIDataset{ID: script.DatasetID, Grain: script.Grain})
			}
			if config, err := engine.DecodeConfig(unit.Config); err == nil {
				section.ParameterGroups = topic.documentParameterGroups(config, func(id string) bool { return unit.RulePackage.script(id) != nil })
			}
		}
		sections = append(sections, section)
	}
	if len(sections) == 0 {
		return nil
	}
	return []topicAPIOperation{
		{Title: "列出规则单元", Method: "GET", Path: path + "/rules",
			Notes: []string{"可选查询参数：sceneCode、name、tag、limit（1 至 100）和 cursor。续页使用 nextCursor。"},
			Fields: []topicAPIField{
				{"requestId", "string", "请求标识"}, {"serviceVersion", "integer", "规则服务版本"},
				{"topicCode / topicVersion", "string / integer", "主题编码和版本"},
				{"items[]", "array", "可访问的单元，包含 sceneCode、sceneVersion、name、tags、sectionCode 和 ruleConfigurationCode"},
				{"parameters[]", "array", "主题参数定义"}, {"nextCursor", "string | null", "续页游标"},
			}},
		{Title: "读取规则与校验包", Method: "POST", Path: path + "/rules/{sceneCode}",
			Notes:      []string{"sceneCode 使用列表中的值。可选 datasetId 指定数据集。params 可省略，提交时按参数定义校验。"},
			Parameters: topic.publicSearchContract(), Sections: sections,
			Fields: []topicAPIField{
				{"requestId", "string", "请求标识"}, {"serviceVersion / sceneVersion", "integer", "服务和规则版本"},
				{"sceneCode / sectionCode / ruleConfigurationCode", "string", "单元与规则配置标识"},
				{"topicCode / topicVersion", "string / integer", "主题编码和版本"},
				{"outputType", "string", "rules"}, {"parameters[] / appliedParams", "array / object", "参数定义和已应用值"},
				{"columns[] / derivedFields[]", "array", "可见字段和派生字段"},
				{"logicRules[] / styleRules[]", "array", "有授权的结构化逻辑规则与样式规则"},
				{"agentLogicRules[] / agentStyleRules[]", "array", "有授权的规则草稿条目"},
				{"searchBindings[]", "array", "有授权的检索字段映射"},
				{"rulePackage", "object", "可用时返回校验协议、规则版本和已授权脚本清单"},
			}},
	}
}

// documentParameterGroups lists the published caller keys in their upstream
// order. The shared document only needs public keys and dataset identifiers.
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

func (s *Server) topicResultAPIOperation(t *tenantState, kind string, cfg serviceConfig, topic topicConfig, path string) (topicAPIOperation, error) {
	op := topicAPIOperation{Method: "POST", Parameters: topicDocumentParameters(cfg, topic), Constraints: cfg.Constraints,
		ParameterEndpoint: path + "/data/parameters"}
	verified := cfg.hasVerifiedOutput()
	hasRowPlan, hasGroupPlan, hasBudget, hasAnalysis := false, false, false, false
	switch {
	case kind == "conclusion-services":
		op.Title, op.Path = "分析结论", path+"/conclusions"
		op.ParameterEndpoint = path + "/conclusions/parameters"
		verified = true
	case verified:
		op.Title, op.Path = "处理后数据", path+"/data"
	default:
		op.Title, op.Path = "明细数据", path+"/data"
	}
	op.Fields = []topicAPIField{
		{"requestId", "string", "请求标识"}, {"serviceVersion / topicVersion", "integer", "服务和主题版本"},
		{"topicCode", "string", "主题编码"}, {"queriedAt", "string", "查询时间（RFC 3339）"},
		{"sections[]", "array", "按主题顺序返回的章节"},
		{"sections[].sectionCode / title / sceneCode", "string", "章节编码、标题和引用的单元编码"},
	}
	if verified {
		op.Notes = []string{"请求提交 params 对象，可选 sectionCode、datasetId 指定章节及数据集。服务分批校验授权范围内的全部匹配记录，读完并核验后返回完整结果。"}
	} else {
		op.Notes = []string{"请求提交 params 对象。可选 page.limit（1 至 200）、page.sectionCode 与 page.datasetId。续页同时提交 page.cursor 和 page.sectionCode。"}
		op.Fields = append(op.Fields,
			topicAPIField{"sections[].sceneVersion", "integer", "分析单元版本"},
			topicAPIField{"sections[].columns[]", "array", "公开列的 field、label 和 type"},
			topicAPIField{"sections[].rows[]", "array", "每行包含 data 和 style，具体返回列见下方清单"},
			topicAPIField{"sections[].nextCursor", "string | null", "当前章节的续页游标"})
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
		if verified {
			datasets := sceneDatasets(config)
			if unit.RulePackage == nil || len(unit.RulePackage.Scripts) != len(datasets) || len(cfg.Sections[index].Datasets) != len(datasets) {
				return op, issue(409, "CONFIGURATION_UNAVAILABLE", "已发布单元的校验包不可用", "")
			}
			for i, dataset := range datasets {
				script := unit.RulePackage.script(dataset.DatasetID)
				binding, found := s.resolveTable(t, dataset.TableID)
				if script == nil || !found || binding.Disabled || !slices.ContainsFunc(cfg.Sections[index].Datasets, func(public publicDataset) bool {
					return public.DatasetID == dataset.DatasetID && len(public.Fields) > 0 && packageFieldsUsable(public.Fields, script.FieldIDs)
				}) {
					return op, issue(409, "CONFIGURATION_UNAVAILABLE", "已发布服务的数据集不可用", "")
				}
				if script.Plan.isAnalysis() {
					hasAnalysis = true
				} else if script.Plan != nil && script.Plan.Contract == groupPlanContract {
					hasGroupPlan = true
				} else if script.Plan != nil && script.Plan.Contract == rowPlanContract {
					hasRowPlan = true
				} else {
					hasBudget = true
				}
				section.Datasets = append(section.Datasets, topicAPIDataset{dataset.DatasetID, effectDatasetName(dataset, binding.Table.Name, i), script.Grain})
			}
		} else {
			selected, ok := config.ForDataset("")
			binding, found := s.resolveTable(t, selected.DataScope.TableID)
			if !ok || !found || binding.Disabled || len(cfg.Sections[index].Fields) == 0 {
				return op, issue(409, "CONFIGURATION_UNAVAILABLE", "已发布服务的结果表不可用", "")
			}
			columns, err := engine.ProjectColumns(selected, binding.Table, engine.Options{PublicFieldIDs: cfg.Sections[index].Fields})
			if err != nil {
				return op, err
			}
			for _, column := range columns {
				section.Fields = append(section.Fields, topicAPIField{column.Field, column.Type, column.Label})
			}
		}
		section.ParameterGroups = topic.documentParameterGroups(config, func(id string) bool {
			if verified {
				return true // Every dataset's published projection was checked above.
			}
			_, _, err := selectDetailDataset(config.Datasets, cfg.Sections[index], id)
			return err == nil
		})
		op.Sections = append(op.Sections, section)
	}
	if hasBudget {
		op.Fields = append(op.Fields, topicVerifiedAPIFields(kind)...)
	}
	if kind == "conclusion-services" && (hasAnalysis || hasRowPlan || hasGroupPlan) {
		op.Fields = append(op.Fields, topicAPIField{"sections[].unitConclusion / topicConclusion", "object", "依据所选数据集的加工记录综合分析，含 sections、styledText 和 evidence；每条通用证据含 datasetId、row、data"})
	}
	if hasAnalysis {
		prefix := "sections[].datasets[]."
		op.Fields = append(op.Fields, topicAPIField{prefix + "scriptSha256", "string", "发布的 Agent 分析脚本摘要"}, topicAPIField{prefix + "processing", "object", "分块执行的批次数、拆分次数、修复次数和实际脚本摘要"})
		if kind == "conclusion-services" {
			op.Fields = append(op.Fields, topicAPIField{prefix + "conclusions[]", "array", "既有版本可附逐行结论。新加工脚本的综合结论见 unitConclusion 和 topicConclusion"})
		} else {
			op.Fields = append(op.Fields, topicAPIField{prefix + "records[].data", "object", "脚本输出的加工数据"})
		}
	}
	if hasGroupPlan {
		prefix := "sections[].datasets[]."
		field := "records[].data"
		if kind == "conclusion-services" {
			field = "conclusions[].evidence"
		}
		op.Fields = append(op.Fields,
			topicAPIField{prefix + "sourceRowCount / keptRowCount / resultRowCount", "integer", "来源行数、参与聚合的行数和结果分组数"},
			topicAPIField{prefix + field, "object", "每个分组一条记录，含分组字段、记录数及规则指定的聚合值"})
	}
	if hasRowPlan {
		prefix := "sections[].datasets[]."
		record := "records[]."
		if kind == "conclusion-services" {
			record = "conclusions[]."
		}
		op.Fields = append(op.Fields, topicAPIField{prefix + "planSha256 / verification", "string", "逐行计划摘要与验证状态"},
			topicAPIField{prefix + "sourceRowCount / resultRowCount / droppedRowCount", "integer", "输入、保留和剔除行数"},
			topicAPIField{prefix + record + "decisions[]", "array", "按已发布规则给出判定和执行依据"})
		field := "data"
		if kind == "conclusion-services" {
			field = "evidence"
		}
		op.Fields = append(op.Fields, topicAPIField{prefix + record + field, "object", "该行获准公开的字段和派生值"})
	}
	return op, nil
}

func topicVerifiedAPIFields(kind string) []topicAPIField {
	const dataset = "sections[].datasets[]."
	fields := []topicAPIField{
		{"outputType / skills[]", "string / array", "输出类型和处理 Skill 标识"},
		{"complete / sourceRowCount", "boolean / integer", "完整校验状态和来源行数"},
		{"sections[].ruleVersion / analysisUnitVersion", "integer", "规则和分析单元版本"},
		{"sections[].contract", "string", "校验包协议"},
		{dataset + "datasetId / name / grain", "string", "数据集标识、显示名称和日/月粒度"},
		{dataset + "sourceRowCount", "integer", "该数据集的来源行数"},
		{dataset + "scriptSha256 / verification", "string", "脚本摘要和复算状态（oracle_verified 或 no_data）"},
		{dataset + "views[] / gapColors", "array / boolean", "显示视图和是否标色"},
	}
	prefix := dataset + "records[]."
	if kind == "conclusion-services" {
		fields = append(fields,
			topicAPIField{dataset + "conclusions[]", "array", "单元结论，含 kind、summary 和 evidence"},
			topicAPIField{dataset + "conclusions[].evidence", "object | array", "单条复算记录，趋势结论提供两条记录"},
			topicAPIField{"topicConclusion", "object", "可选的主题结论，含 title、sections 和 evidence"},
			topicAPIField{"topicConclusionStatus", "string", "主题结论不可用时返回 unavailable"})
		prefix = dataset + "conclusions[].evidence."
	} else {
		fields = append(fields, topicAPIField{dataset + "records[]", "array", "经复算和数据 Skill 整理的记录"},
			topicAPIField{dataset + "units", "object", "金额和达成率的计量单位"})
	}
	return append(fields,
		topicAPIField{prefix + "level", "string", "total、period 或 channel"},
		topicAPIField{prefix + "period / channel", "string", "统计期间和渠道，汇总层级可为空字符串"},
		topicAPIField{prefix + "sourceRowCount", "integer", "该分组的来源行数"},
		topicAPIField{prefix + "netRevenue / budgetRevenue / budgetGap", "string", "净收入、预算收入和预算差额，均为十进制字符串"},
		topicAPIField{prefix + "attainmentRate", "string | null", "达成率百分数，预算为零时为 null"},
		topicAPIField{prefix + "dataThrough", "string", "数据截止日期，缺省为空字符串"})
}
