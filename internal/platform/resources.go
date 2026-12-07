package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

var objectTypes = map[string]string{"scenes": "scene", ruleConfigurations: "ruleConfiguration", "topics": "topic", "rule-services": "ruleService", "data-services": "dataService", "conclusion-services": "conclusionService"}

type section struct {
	Code              string `json:"sectionCode"`
	Title             string `json:"title"`
	Scene             string `json:"sceneCode"`
	Version           int    `json:"sceneVersion"`
	RuleConfiguration bool   `json:"ruleConfiguration,omitempty"`
	FollowCurrent     bool   `json:"followCurrent,omitempty"`
}
type topicConfig struct {
	Name                    string                  `json:"name"`
	Description             string                  `json:"description"`
	DesignMarkdown          string                  `json:"designMarkdown,omitempty"`
	DailyCacheEnabled       bool                    `json:"dailyCacheEnabled,omitempty"`
	DesignAttachments       []topicAttachment       `json:"designAttachments,omitempty"`
	Sections                []section               `json:"sections"`
	SearchParameters        []topicSearchParameter  `json:"searchParameters,omitempty"`
	UnifiedSearchParameters []topicUnifiedParameter `json:"unifiedSearchParameters,omitempty"`
	AutomaticSearch         *topicAutomaticSearch   `json:"automaticSearch,omitempty"`
	DatasetInputsResolved   bool                    `json:"datasetInputsResolved,omitempty"`
	Outputs                 *topicOutputs           `json:"outputs,omitempty"`
}
type ruleBinding struct {
	SectionCode       string   `json:"sectionCode,omitempty"`
	Scene             string   `json:"sceneCode"`
	Version           int      `json:"sceneVersion"`
	Public            []string `json:"publicRuleIds"`
	RuleConfiguration bool     `json:"ruleConfiguration,omitempty"`
	FollowCurrent     bool     `json:"followCurrent,omitempty"`
}
type publicSection struct {
	DetailDatasets []publicDataset `json:"detailDatasets,omitempty"`
	Code           string          `json:"sectionCode"`
	Fields         []string        `json:"publicFieldIds"`
	Datasets       []publicDataset `json:"datasets,omitempty"`
}
type publicDataset struct {
	DatasetID string   `json:"datasetId"`
	Fields    []string `json:"publicFieldIds"`
}
type serviceConfig struct {
	ManagedByTopic     bool                `json:"managedByTopic,omitempty"`
	UseTopicParameters bool                `json:"useTopicParameters,omitempty"`
	Name               string              `json:"name"`
	Description        string              `json:"description"`
	Scenes             []ruleBinding       `json:"scenes"`
	Topic              string              `json:"topicCode"`
	Version            int                 `json:"topicVersion"`
	TopicFollowCurrent bool                `json:"topicFollowCurrent,omitempty"`
	Parameters         []engine.Parameter  `json:"parameters"`
	Constraints        []engine.Constraint `json:"parameterConstraints"`
	Sections           []publicSection     `json:"sections"`
	DataSkill          string              `json:"dataSkill,omitempty"`
	ConclusionSkill    string              `json:"conclusionSkill,omitempty"`
}

func configDecode[T any](raw json.RawMessage) (T, error) {
	var v T
	if len(raw) == 0 || raw[0] != '{' {
		return v, invalid("配置须为 JSON 对象", "/config")
	}
	env := json.NewDecoder(bytes.NewReader(raw))
	env.UseNumber()
	env.DisallowUnknownFields()
	if err := env.Decode(&v); err != nil {
		return v, invalid("配置字段或类型无效", "/config")
	}
	return v, nil
}

func (rq *request) objectAccess(o *object) string {
	if o == nil || o.DeletedAt != nil {
		return ""
	}
	if rq.admin() {
		return "edit"
	}
	if rq.ownerMode {
		if rq.owns(o.OwnerID) {
			return "edit"
		}
		return ""
	}
	return o.Grants[rq.account.user]
}

func formalRequired() *problem {
	p := denied()
	p.Message = "请先使用正式租户"
	p.Details = body{"reason": "FORMAL_TENANT_REQUIRED"}
	return p
}

func isService(kind string) bool { return strings.HasSuffix(kind, "-services") }

func objectCaps(rq *request, kind string, o *object) []string {
	prefix := objectTypes[kind] + "."
	caps := []string{prefix + "read"}
	if rq.objectAccess(o) == "edit" {
		caps = append(caps, prefix+"edit", prefix+"restore")
		if !isService(kind) {
			caps = append(caps, prefix+"preview")
		}
	}
	if rq.canManageObject(kind, o) && (!isService(kind) || rq.tenant.Status == "formal" || rq.ownerMode) {
		caps = append(caps, prefix+"publish", prefix+"retire", prefix+"delete")
		if !rq.ownerMode && !isService(kind) && kind != ruleConfigurations {
			caps = append(caps, prefix+"grant")
		}
		if rq.ownerMode && rq.admin() && (kind == "scenes" || kind == "topics") {
			caps = append(caps, "content.transfer")
		}
		if isService(kind) {
			caps = append(caps, prefix+"enable", prefix+"disable")
		}
	}
	return caps
}

func nameOf(raw json.RawMessage) string {
	var v struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(raw, &v)
	return v.Name
}
func objectStatus(o *object) string {
	if o.Disabled {
		return "disabled"
	}
	if o.CurrentVersion == nil {
		return "draft"
	}
	return "published"
}
func versionStatus(o *object, v *version) string {
	if v.Retired {
		return "retired"
	}
	if o.CurrentVersion != nil && *o.CurrentVersion == v.Version {
		return "current"
	}
	return "historical"
}
func versionView(o *object, v *version) body {
	view := body{"code": o.Code, "version": v.Version, "status": versionStatus(o, v), "config": v.Config, "publishedAt": v.At, "publishedBy": releaseActor(o, v), "changeNote": v.ChangeNote, "restoredFromVersion": v.Restored, "dependencies": []any{}}
	if v.ByAccount != "" {
		view["publishedByAccount"] = v.ByAccount
	}
	if v.ByName != "" {
		view["publishedByName"] = v.ByName
	}
	if v.Manifest != nil {
		view["releaseManifest"] = v.Manifest
	}
	if v.RulePackage != nil {
		datasets := make([]body, 0, len(v.RulePackage.Scripts))
		for _, script := range v.RulePackage.Scripts {
			datasets = append(datasets, body{"datasetId": script.DatasetID, "fieldIds": script.FieldIDs, "ruleIds": script.RuleIDs})
		}
		view["rulePackage"] = body{"contract": v.RulePackage.Contract, "scriptCount": len(v.RulePackage.Scripts), "datasets": datasets}
	}
	return view
}

func (s *Server) objectView(rq *request, kind string, o *object) body {
	result := body{"code": o.Code, "name": nameOf(o.Config), "ownerId": o.OwnerID, "draftRevision": o.DraftRevision, "currentVersion": o.CurrentVersion, "status": objectStatus(o), "issues": s.diagnostics(rq, kind, o.Config), "capabilities": objectCaps(rq, kind, o)}
	config := o.Config
	if kind == ruleConfigurations {
		if effective, err := effectiveRuleConfig(rq.tenant, config); err == nil {
			config = effective
		}
	}
	if s.canViewConfig(rq, kind, config) {
		result["config"] = config
	} else {
		result["config"] = body{"name": nameOf(o.Config)}
		result["issues"] = []engine.Issue{}
		prefix := objectTypes[kind] + "."
		result["capabilities"] = []string{prefix + "read"}
		for _, cap := range objectCaps(rq, kind, o) {
			if cap == prefix+"delete" || cap == prefix+"grant" || cap == "content.transfer" {
				result["capabilities"] = append(result["capabilities"].([]string), cap)
			}
		}
	}
	return result
}

func (s *Server) canViewConfig(rq *request, kind string, raw json.RawMessage) bool {
	if kind == "scenes" || kind == ruleConfigurations {
		if kind == ruleConfigurations && ruleConfigurationAccess(rq, unitReference(raw).Code) == "" {
			return false
		}
		if kind == ruleConfigurations {
			var err error
			raw, err = effectiveRuleConfig(rq.tenant, raw)
			if err != nil {
				return false
			}
		}
		cfg, err := engine.DecodeConfig(raw)
		if err != nil {
			return true
		}
		return s.sceneConfigAccess(rq, cfg, false)
	}
	if kind == "topics" {
		cfg, err := configDecode[topicConfig](raw)
		if err != nil {
			return false
		}
		for _, section := range cfg.Sections {
			if ref := section.reference(); rq.tenant.Resources[ref.Kind][ref.Code] != nil && !rq.canAccessReference(ref) {
				return false
			}
		}
	}
	return true
}
func grantsCoverScene(cfg engine.Config, table engine.Table, access grant, edit bool) bool {
	physical := make(map[string]bool, len(table.Fields))
	for _, field := range table.Fields {
		physical[field.ID] = true
	}
	visible := func(id string) bool {
		return !physical[id] || includes(access.Usable, id) || includes(access.Readable, id)
	}
	usable := func(id string) bool {
		if edit {
			return !physical[id] || includes(access.Usable, id)
		}
		return visible(id)
	}
	var allowedCondition func(engine.Condition) bool
	allowedCondition = func(cond engine.Condition) bool {
		if !usable(cond.FieldID) || !usable(cond.RightFieldID) {
			return false
		}
		for _, group := range [][]engine.Condition{cond.All, cond.Any} {
			for _, child := range group {
				if !allowedCondition(child) {
					return false
				}
			}
		}
		return true
	}
	if cfg.DataScope.FixedFilter != nil && !allowedCondition(*cfg.DataScope.FixedFilter) {
		return false
	}
	for _, binding := range cfg.ParameterBindings {
		if !usable(binding.FieldID) {
			return false
		}
	}
	for _, rules := range [][]engine.Rule{cfg.LogicRules, cfg.StyleRules} {
		for _, rule := range rules {
			if !allowedCondition(rule.Condition) || !usable(rule.Action.FieldID) {
				return false
			}
		}
	}
	for _, column := range cfg.Columns {
		if !visible(column.FieldID) || (edit && column.Visible && physical[column.FieldID] && !includes(access.Readable, column.FieldID)) {
			return false
		}
	}
	return true
}
func (s *Server) editableConfig(rq *request, kind string, raw json.RawMessage) bool {
	if kind != "scenes" && kind != ruleConfigurations {
		return s.canViewConfig(rq, kind, raw)
	}
	if kind == ruleConfigurations && ruleConfigurationAccess(rq, unitReference(raw).Code) != "edit" {
		return false
	}
	if kind == ruleConfigurations {
		var err error
		raw, err = effectiveRuleConfig(rq.tenant, raw)
		if err != nil {
			return false
		}
	}
	cfg, err := engine.DecodeConfig(raw)
	if err != nil {
		return false
	}
	return s.sceneConfigAccess(rq, cfg, true)
}
func (s *Server) configShape(kind string, raw json.RawMessage) error {
	switch kind {
	case "scenes", ruleConfigurations:
		cfg, err := engine.DecodeConfig(raw)
		if err != nil {
			return invalid("分析单元配置的 JSON 字段或类型无效", "/config")
		}
		if issues := cfg.LocalParameterIssues(); len(issues) > 0 {
			p := badConfig(issues[0].Field, issues[0].Message)
			p.Issues = issues
			return p
		}
		if len(cfg.AnalysisMarkdown) > 256<<10 {
			return invalid("设计思路最多为 256 KiB", "/config/analysisMarkdown")
		}
		// A polish result that no longer matches the drafts is only a stale
		// suggestion: it never blocks a save, and every reader falls back to
		// the drafts (see publishedEffectRules). Saves drop it.
	case "topics":
		return topicConfigShape(raw)
	case "rule-services", "data-services", "conclusion-services":
		cfg, err := configDecode[serviceConfig](raw)
		if err == nil && (cfg.ManagedByTopic || (kind == "rule-services" && cfg.Topic != "")) {
			return invalid("请在分析主题的对外输出中调整此服务", "/config")
		}
		return err
	}
	return nil
}

func (s *Server) resources(rq *request, parts []string) (any, int, error) {
	kind, method := parts[0], rq.r.Method
	if isService(kind) {
		if !rq.admin() {
			return nil, 0, denied()
		}

	}
	items := rq.tenant.Resources[kind]
	if len(parts) == 1 {
		switch method {
		case http.MethodGet:
			if kind == "scenes" {
				return s.listRuleScenes(rq, items), http.StatusOK, nil
			}
			q := rq.r.URL.Query()
			matches := []body{}
			codes := make([]string, 0, len(items))
			for code := range items {
				codes = append(codes, code)
			}
			slices.Sort(codes)
			for _, code := range codes {
				o := items[code]
				access := rq.objectAccess(o)
				if kind == ruleConfigurations {
					access = ruleConfigurationAccess(rq, code)
					if access != "" {
						o.Grants = rq.tenant.Resources["scenes"][code].Grants
					}
				}
				if access == "" || (q.Get("code") != "" && q.Get("code") != code) || !strings.Contains(nameOf(o.Config), q.Get("name")) ||
					!strings.Contains(nameOf(o.Config), q.Get("q")) ||
					(q.Get("status") != "" && q.Get("status") != objectStatus(o)) {
					continue
				}
				row := s.objectView(rq, kind, o)
				delete(row, "config")
				matches = append(matches, row)
			}
			return listing(matches), 200, nil
		case http.MethodPost:
			if kind == ruleConfigurations {
				return nil, 0, missing()
			}
			var input struct {
				Code   string          `json:"code"`
				Config json.RawMessage `json:"config"`
			}
			files, err := decodeResourceSave(rq, kind, &input)
			if form := rq.r.MultipartForm; form != nil {
				defer form.RemoveAll()
			}
			if err != nil {
				return nil, 0, err
			}
			if (kind == "scenes" || kind == "topics") && input.Code == "" {
				for {
					input.Code = objectTypes[kind] + "_" + randomToken()[:16]
					if _, exists := items[input.Code]; !exists {
						break
					}
				}
			}
			if !codePattern.MatchString(input.Code) {
				return nil, 0, invalid("编码须为 1 至 64 位字母、数字、连字符或下划线", "/code")
			}
			if _, exists := items[input.Code]; exists {
				return nil, 0, issue(409, "DUPLICATE_CODE", "编码已存在", "/code")
			}
			input.Config = dropStaleRuleOptimization(kind, input.Config)
			if err := s.configShape(kind, input.Config); err != nil {
				return nil, 0, err
			}
			if !s.editableConfig(rq, kind, input.Config) {
				return nil, 0, denied()
			}
			if kind == "scenes" {
				if err := s.validateNewValueSources(rq.tenant, input.Config, nil); err != nil {
					return nil, 0, err
				}
				input.Config, err = s.prepareSceneConfig(rq.tenant, input.Config)
				if err != nil {
					return nil, 0, err
				}
			}
			if kind == "topics" {
				input.Config, err = saveTopicAttachments(rq, input.Code, nil, input.Config, files)
				if err != nil {
					return nil, 0, err
				}
			}
			o := &object{Code: input.Code, OwnerID: rq.account.user, DraftRevision: 1, Config: input.Config, Versions: map[int]*version{}, Grants: map[string]string{}, Publications: map[string]publication{}}
			if !rq.admin() {
				o.Grants[rq.account.user] = "edit"
			}
			if items == nil {
				items = map[string]*object{}
				rq.tenant.Resources[kind] = items
			}
			items[o.Code] = o
			rq.audit(objectTypes[kind]+".create", o.Code)
			return s.objectView(rq, kind, o), 201, nil
		}
	}
	if len(parts) == 2 && parts[1] == "preview" && method == http.MethodPost && !isService(kind) {
		return s.preview(rq, kind, nil)
	}
	if len(parts) < 2 {
		return nil, 0, missing()
	}
	o := items[parts[1]]
	if kind == ruleConfigurations {
		var err error
		o, err = s.ruleConfigurationResource(rq, parts[1], parts)
		if err != nil {
			return nil, 0, err
		}
	}
	access := rq.objectAccess(o)
	if access == "" {
		return nil, 0, missing()
	}
	if len(parts) == 2 && method == http.MethodGet {
		return s.objectView(rq, kind, o), 200, nil
	}
	if o.ManagedTopic != "" && method != http.MethodGet {
		return nil, 0, issue(409, "TOPIC_MANAGED_OUTPUT", "请在分析主题的对外输出中调整此服务", "")
	}
	if (kind == "topics" || isService(kind)) && (method == http.MethodDelete || method == http.MethodPost &&
		len(parts) >= 3 && slices.Contains([]string{"publish", "switch", "enable", "disable"}, parts[len(parts)-1])) {
		remember := topicKeyBaselineRecorder(rq.tenant, kind, o)
		remember()
		defer remember()
	}
	if len(parts) == 2 && method == http.MethodDelete {
		return s.deleteResource(rq, kind, o)
	}
	if len(parts) < 3 {
		return nil, 0, missing()
	}
	action := parts[2]
	if kind == "topics" && action == "unit-versions" && len(parts) == 3 && method == http.MethodGet {
		return s.topicUnitVersions(rq, o), http.StatusOK, nil
	}
	if kind == "topics" && action == "api-document" && len(parts) == 3 {
		return s.manageTopicAPIDoc(rq, o)
	}
	if kind == "topics" && action == "legacy-outputs" && len(parts) == 3 && method == http.MethodGet {
		return s.topicLegacyOutputs(rq, o)
	}
	if action == "draft-backups" && (kind == "scenes" || kind == ruleConfigurations || kind == "topics") {
		return s.draftBackups(rq, kind, o, parts[3:])
	}
	if (kind == "scenes" || kind == ruleConfigurations) && action == "published-rule-preview" && len(parts) == 3 && method == http.MethodGet {
		return s.readPublishedRulePreview(rq, kind, o.Code)
	}
	if action == "versions" {
		return s.versions(rq, kind, o, parts[3:])
	}
	if action == "grants" {
		if rq.ownerMode {
			return nil, 0, missing()
		}
		if kind == ruleConfigurations {
			return nil, 0, missing()
		}
		return s.objectGrants(rq, kind, o, parts[3:])
	}
	if kind == "topics" && action == "attachments" && len(parts) == 4 && method == http.MethodGet {
		return s.downloadTopicAttachment(rq, o, parts[3])
	}
	if len(parts) != 3 {
		return nil, 0, missing()
	}
	if access != "edit" {
		return nil, 0, denied()
	}
	switch {
	case kind == ruleConfigurations && action == "execution-plan" && method == http.MethodPost:
		return s.previewExecutionPlan(rq, o)
	case action == "preview" && method == http.MethodPost && !isService(kind):
		return s.preview(rq, kind, o)
	case action == "draft" && method == http.MethodPut:
		var input struct {
			DraftRevision int             `json:"draftRevision"`
			Config        json.RawMessage `json:"config"`
		}
		files, err := decodeResourceSave(rq, kind, &input)
		if form := rq.r.MultipartForm; form != nil {
			defer form.RemoveAll()
		}
		if err != nil {
			return nil, 0, err
		}
		if err := checkRevision(o, input.DraftRevision); err != nil {
			return nil, 0, err
		}
		if kind == ruleConfigurations {
			input.Config, err = s.prepareRuleConfiguration(rq, o.Code, input.Config)
			if err != nil {
				return nil, 0, err
			}
			if items == nil {
				items = map[string]*object{}
				rq.tenant.Resources[kind] = items
			}
			items[o.Code] = o
		}
		input.Config = dropStaleRuleOptimization(kind, input.Config)
		if err := s.configShape(kind, input.Config); err != nil {
			return nil, 0, err
		}
		if !s.editableConfig(rq, kind, o.Config) || !s.editableConfig(rq, kind, input.Config) {
			return nil, 0, denied()
		}
		if kind == "scenes" {
			if err := s.validateNewValueSources(rq.tenant, input.Config, o.Config); err != nil {
				return nil, 0, err
			}
			input.Config, err = s.prepareSceneConfig(rq.tenant, input.Config)
			if err != nil {
				return nil, 0, err
			}
		}
		if kind == "topics" {
			input.Config, err = saveTopicAttachments(rq, o.Code, o.Config, input.Config, files)
			if err != nil {
				return nil, 0, err
			}
			if err := pruneTopicAttachments(rq, o, input.Config); err != nil {
				return nil, 0, err
			}
		}
		o.Config = input.Config
		o.DraftRevision++
		rq.audit(objectTypes[kind]+".save", o.Code)
		return s.objectView(rq, kind, o), 200, nil
	case action == "validate" && method == http.MethodPost:
		var input struct {
			DraftRevision int             `json:"draftRevision"`
			Config        json.RawMessage `json:"config"`
		}
		if err := rq.decode(&input); err != nil {
			return nil, 0, err
		}
		if err := checkRevision(o, input.DraftRevision); err != nil {
			return nil, 0, err
		}
		if len(input.Config) == 0 {
			input.Config = o.Config
		} else if kind == ruleConfigurations {
			prepared, err := s.prepareRuleConfiguration(rq, o.Code, input.Config)
			if err != nil {
				return nil, 0, err
			}
			input.Config = prepared
		}
		input.Config = dropStaleRuleOptimization(kind, input.Config)
		if err := s.configShape(kind, input.Config); err != nil {
			return nil, 0, err
		}
		if !s.editableConfig(rq, kind, o.Config) || !s.editableConfig(rq, kind, input.Config) {
			return nil, 0, denied()
		}
		if kind == "scenes" {
			if err := s.validateNewValueSources(rq.tenant, input.Config, o.Config); err != nil {
				return nil, 0, err
			}
			prepared, err := s.prepareSceneConfig(rq.tenant, input.Config)
			if err != nil {
				return nil, 0, err
			}
			input.Config = prepared
		}
		if kind == ruleConfigurations {
			resolved, err := ruleReleaseConfig(rq.tenant, input.Config)
			if err != nil {
				return nil, 0, err
			}
			input.Config = resolved
		}
		if err := s.validate(rq, kind, input.Config); err != nil {
			return nil, 0, err
		}
		response := body{"issues": []engine.Issue{}, "dependencies": references(kind, input.Config)}
		if kind == ruleConfigurations {
			checked, err := s.preflightRuleDatasets(rq, input.Config)
			if err != nil {
				return nil, 0, err
			}
			response["executionPlan"] = checked.view()
		}
		if kind == "topics" {
			number := 1
			for published := range o.Versions {
				number = max(number, published+1)
			}
			topic, err := configDecode[topicConfig](input.Config)
			if err != nil {
				return nil, 0, err
			}
			raw, err := topic.releaseConfig(rq.tenant, input.Config)
			if err != nil {
				return nil, 0, err
			}
			if _, err := s.prepareTopicOutputs(rq, o.Code, &version{Version: number, Config: raw}); err != nil {
				return nil, 0, err
			}
		}
		return response, 200, nil
	case action == "publish" && method == http.MethodPost:
		return s.publish(rq, kind, o)
	case isService(kind) && (action == "enable" || action == "disable") && method == http.MethodPost:
		if action == "enable" {
			if o.CurrentVersion == nil {
				return nil, 0, missing()
			}
			if err := s.validate(rq, kind, o.Versions[*o.CurrentVersion].Config); err != nil {
				return nil, 0, err
			}
		}
		o.Disabled = action == "disable"
		rq.audit(objectTypes[kind]+"."+action, o.Code)
		return s.objectView(rq, kind, o), 200, nil
	}
	return nil, 0, missing()
}

func checkRevision(o *object, revision int) error {
	if revision == o.DraftRevision {
		return nil
	}
	p := issue(409, "DRAFT_CONFLICT", "草稿修订已更新", "/draftRevision")
	p.Details = body{"draftRevision": o.DraftRevision}
	return p
}

func (s *Server) deleteResource(rq *request, kind string, o *object) (any, int, error) {
	if !rq.canManageObject(kind, o) {
		return nil, 0, denied()
	}
	if isService(kind) && rq.tenant.Status != "formal" && !rq.ownerMode {
		return nil, 0, formalRequired()
	}
	if deps := resourceDependents(rq.tenant, kind, o.Code); len(deps) > 0 {
		p := issue(409, "DEPENDENCY_CONFLICT", "仍有草稿或发布版本引用此对象，请先处理引用", "")
		p.Details = body{"dependents": deps}
		return nil, 0, p
	}
	if kind == "topics" {
		if err := deleteTopicAttachments(rq, o.Code, []string{}); err != nil {
			return nil, 0, err
		}
		for _, outputKind := range managedTopicOutputKinds {
			if generated := rq.tenant.Resources[outputKind][o.Code]; generated != nil && generated.ManagedTopic == o.Code {
				now := time.Now().UTC()
				generated.DeletedAt = &now
			}
		}
	}
	if kind == "scenes" {
		if _, err := rq.tx.Exec(rq.r.Context(), "DELETE FROM rulehub_scene_effect_cards WHERE tenant_id=$1 AND scene_code=$2", rq.tenant.ID, o.Code); err != nil {
			return nil, 0, err
		}
	}
	now := time.Now().UTC()
	o.DeletedAt = &now
	if isService(kind) {
		for _, caller := range rq.tenant.Callers {
			key := objectTypes[kind] + "/" + o.Code
			delete(caller.Services, key)
			delete(caller.Outputs, key)
		}
	}
	rq.audit(objectTypes[kind]+".delete", o.Code)
	return body{"code": o.Code, "deletedAt": now}, http.StatusOK, nil
}

func resourceDependents(t *tenantState, kind, code string) []reference {
	result := []reference{}
	for relatedKind, objects := range t.Resources {
		for relatedCode, object := range objects {
			if object.DeletedAt != nil || (kind == "topics" && object.ManagedTopic == code &&
				!topicOutputSubscribed(t, relatedKind, relatedCode)) {
				continue
			}
			usesObject := func(raw json.RawMessage) bool {
				return slices.ContainsFunc(references(relatedKind, raw), func(ref reference) bool {
					return ref.Kind == kind && ref.Code == code
				})
			}
			if usesObject(object.Config) {
				result = append(result, reference{Kind: relatedKind, Code: relatedCode})
			}
			for number, published := range object.Versions {
				if usesObject(published.Config) {
					result = append(result, reference{Kind: relatedKind, Code: relatedCode, Version: number})
				}
			}
		}
	}
	slices.SortFunc(result, func(a, b reference) int {
		if compared := strings.Compare(a.Kind, b.Kind); compared != 0 {
			return compared
		}
		if compared := strings.Compare(a.Code, b.Code); compared != 0 {
			return compared
		}
		return a.Version - b.Version
	})
	return result
}

// publicationFingerprint keeps previous idempotency receipts readable. For a
// checked rule draft it also ties retries to the unit version the author confirmed.
func publicationFingerprint(revision int, expected *int, note string, expectedUnit *int) string {
	return fingerprint(struct {
		Revision    int
		Version     *int
		Note        string
		UnitVersion *int `json:",omitempty"`
	}{revision, expected, note, expectedUnit})
}

func (s *Server) publish(rq *request, kind string, o *object) (any, int, error) {
	if !rq.canManageObject(kind, o) || !s.editableConfig(rq, kind, o.Config) {
		return nil, 0, denied()
	}
	if isService(kind) && rq.tenant.Status != "formal" && !rq.ownerMode {
		return nil, 0, formalRequired()
	}
	key := rq.r.Header.Get("Idempotency-Key")
	if len(key) == 0 || len(key) > 128 {
		return nil, 0, invalid("发布需要有效的 Idempotency-Key", "")
	}
	var input struct {
		DraftRevision int             `json:"draftRevision"`
		Expected      json.RawMessage `json:"expectedCurrentVersion"`
		ChangeNote    string          `json:"changeNote"`
		ExpectedUnit  *int            `json:"expectedAnalysisUnitVersion"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	var expected *int
	if len(input.Expected) == 0 || json.Unmarshal(input.Expected, &expected) != nil || (expected != nil && *expected < 1) {
		return nil, 0, invalid("请输入预期的当前版本", "/expectedCurrentVersion")
	}
	if input.ExpectedUnit != nil && (kind != ruleConfigurations || *input.ExpectedUnit < 1) {
		return nil, 0, invalid("请输入已校验的分析单元发布版本", "/expectedAnalysisUnitVersion")
	}
	hash := publicationFingerprint(input.DraftRevision, expected, input.ChangeNote, input.ExpectedUnit)
	scope := rq.account.user + ":" + key
	check := func(o *object) (body, error) {
		if existing, ok := o.Publications[scope]; ok {
			if existing.Fingerprint != hash {
				return nil, issue(409, "IDEMPOTENCY_CONFLICT", "幂等键已用于其他发布内容", "")
			}
			response := body{"version": existing.Version, "currentVersion": o.CurrentVersion}
			if v := o.Versions[existing.Version]; v != nil && v.RulePackage != nil {
				var gaps []capabilityGap
				for _, spec := range v.RulePackage.Scripts {
					if spec.Plan != nil {
						for _, g := range spec.Plan.Gaps {
							g.DatasetID = spec.DatasetID
							gaps = append(gaps, g)
						}
					}
				}
				if list := capabilityGapView2(gaps); len(list) > 0 {
					response["capabilityGaps"] = list
				}
			}
			return response, nil
		}
		if err := checkRevision(o, input.DraftRevision); err != nil {
			return nil, err
		}
		if (expected == nil) != (o.CurrentVersion == nil) || (expected != nil && *expected != *o.CurrentVersion) {
			p := issue(409, "VERSION_CONFLICT", "当前发布版本已更新", "/expectedCurrentVersion")
			p.Details = body{"currentVersion": o.CurrentVersion}
			return nil, p
		}
		return nil, nil
	}
	if result, err := check(o); err != nil || result != nil {
		return result, 200, err
	}
	publishedConfig := o.Config
	if kind == "scenes" {
		var err error
		publishedConfig, err = s.prepareSceneConfig(rq.tenant, publishedConfig)
		if err != nil {
			return nil, 0, err
		}
	}
	if kind == ruleConfigurations {
		var err error
		publishedConfig, err = ruleReleaseConfig(rq.tenant, o.Config)
		if err != nil {
			return nil, 0, err
		}
		if input.ExpectedUnit != nil && ruleUnitBinding(publishedConfig).Version != *input.ExpectedUnit {
			return nil, 0, issue(409, "VERSION_CONFLICT", "分析单元发布版本已变更，请重新校验后发布规则。", "/expectedAnalysisUnitVersion")
		}
		// Publishing only needs rules to exist; polish and effect preview are advice.
		if err := requireEnabledRule(publishedConfig); err != nil {
			return nil, 0, err
		}
	}
	if err := s.validate(rq, kind, publishedConfig); err != nil {
		return nil, 0, err
	}
	var checked rulePreflight
	if kind == ruleConfigurations {
		// Group preflight may ask Pi to resolve business terms. Release the write
		// lock first; the publish path rechecks the snapshot after script trials.
		if s.piAgent != nil {
			cfg, err := engine.DecodeConfig(publishedConfig)
			if err != nil {
				return nil, 0, err
			}
			_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(datasetAuthoringBudget(len(sceneDatasets(cfg))) + 5*time.Second))
			if err := rq.tx.Commit(rq.r.Context()); err != nil {
				return nil, 0, err
			}
			tx, err := s.store.db.Begin(rq.r.Context())
			if err != nil {
				return nil, 0, err
			}
			defer tx.Rollback(rq.r.Context())
			rq.tx = tx
		}
		var err error
		checked, err = s.preflightRuleDatasets(rq, publishedConfig)
		if err != nil {
			return nil, 0, err
		}
	}
	if kind == "scenes" || kind == ruleConfigurations {
		if err := s.validateLocalResultAtPublish(rq, publishedConfig); err != nil {
			return nil, 0, err
		}
	}
	var rulePackage *publishedRulePackage
	var releaseInputs []packageReleaseInput
	if kind == ruleConfigurations {
		budget := datasetAuthoringBudget(len(checked.datasets))
		_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(budget + 5*time.Second))
		if len(checked.datasets) != 0 {
			ctx := rq.r.Context()
			generationCtx := s.withAdminPiSession(rq, piRulePublish, kind, o.Code)
			generationCtx, stopGeneration := context.WithTimeout(generationCtx, budget)
			var err error
			rulePackage, releaseInputs, err = s.authorRuleRelease(generationCtx, rq, checked, o, publishedConfig)
			stopGeneration()
			if err != nil {
				return nil, 0, err
			}
			tx, err := s.store.db.Begin(ctx)
			if err != nil {
				return nil, 0, err
			}
			rq.tx = tx
			latest, err := s.store.load(ctx, tx, rq.tenant.ID, true)
			if err != nil {
				return nil, 0, err
			}
			rq.tenant = latest
			o = latest.Resources[kind][o.Code]
			if !rq.canOpenScope(latest) || rq.objectAccess(o) != "edit" || !rq.canManageObject(kind, o) || !s.editableConfig(rq, kind, o.Config) {
				return nil, 0, denied()
			}
			if result, err := check(o); err != nil || result != nil {
				return result, 200, err
			}
			current, err := ruleReleaseConfig(latest, o.Config)
			if err != nil {
				return nil, 0, err
			}
			if !sameDraft(current, publishedConfig) {
				return nil, 0, issue(409, "VERSION_CONFLICT", "生成脚本期间分析单元或规则配置发生变化，请重新发布", "")
			}
			for _, item := range releaseInputs {
				if err := s.verifyEffectSample(rq, item.sample); err != nil {
					return nil, 0, err
				}
			}
		}
	}
	if kind == "topics" {
		topic, err := configDecode[topicConfig](o.Config)
		if err != nil {
			return nil, 0, err
		}
		publishedConfig, err = topic.releaseConfig(rq.tenant, o.Config)
		if err != nil {
			return nil, 0, err
		}
	}
	if kind == "data-services" || kind == "conclusion-services" {
		cfg, err := configDecode[serviceConfig](publishedConfig)
		if err != nil {
			return nil, 0, err
		}
		if kind == "conclusion-services" || cfg.hasVerifiedOutput() {
			cfg.pinOutputSkills(kind)
			publishedConfig, err = json.Marshal(cfg)
			if err != nil {
				return nil, 0, err
			}
		}
	}
	number := 1
	for published := range o.Versions {
		number = max(number, published+1)
	}
	next := &version{Version: number, Config: publishedConfig, ChangeNote: input.ChangeNote, By: rq.account.user, ByAccount: rq.account.subject, ByName: rq.account.displayName, At: time.Now().UTC(),
		Restored: o.RestoredFrom, RulePackage: rulePackage}
	if kind == "scenes" {
		next.SourceDraftRevision = o.DraftRevision
	}
	if isService(kind) {
		var err error
		next.Manifest, err = buildReleaseManifest(rq.tenant, references(kind, publishedConfig))
		if err != nil {
			return nil, 0, err
		}
	}
	affected := s.releaseImpact(rq, kind, o, next)
	if kind == "topics" {
		outputs, err := s.prepareTopicOutputs(rq, o.Code, next)
		if err != nil {
			return nil, 0, err
		}
		applyTopicOutputs(rq.tenant, o.Code, next, outputs)
	}
	if kind == "scenes" || kind == ruleConfigurations {
		if err := copySceneEffectCards(rq, o.Code, next); err != nil {
			return nil, 0, err
		}
		for _, item := range releaseInputs {
			if item.card == nil {
				continue
			}
			config := effectCardSampleConfig(effectCardConfig(checked.config, checked.design), item.sample.defaultsKey)
			key := sceneEffectCardKey{tenant: rq.tenant.ID, scene: o.Code, version: number, dataset: item.spec.DatasetID,
				config: rulePackage.cardConfig(config, item.spec.DatasetID), scope: item.sample.scope}
			if err := key.save(rq.r.Context(), rq.tx, *item.card); err != nil {
				return nil, 0, err
			}
		}
	}
	// Capabilities this release asked for but the executor cannot evaluate are
	// stored instead of blocking publication, so one addition covers every rule
	// already waiting for it.
	if strings.TrimSpace(o.Code) != "" && recordCapabilityGaps(rq.tenant, strings.TrimSuffix(kind, "s"), o.Code, checked.gaps) {
		rq.audit(objectTypes[kind]+".capability_gaps", o.Code)
	}
	response := body{"version": number, "currentVersion": number}
	if notices := releaseNotices(affected); len(notices) > 0 {
		response["notices"] = notices
	}
	if gaps := capabilityGapView2(checked.gaps); len(gaps) > 0 {
		response["capabilityGaps"] = gaps
	}
	o.Versions[number] = next
	o.CurrentVersion = &number
	o.Publications[scope] = publication{Fingerprint: hash, Version: number}
	rq.tenant.ReleaseRevision++
	rq.audit(objectTypes[kind]+".publish", o.Code)
	return response, 200, nil
}

type reference struct {
	Kind    string `json:"kind"`
	Code    string `json:"code"`
	Version int    `json:"version"`
}

func (s section) reference() reference {
	if s.FollowCurrent {
		s.Version = 0
	}
	return ruleTarget(s.Scene, s.Version, s.RuleConfiguration)
}

func (b ruleBinding) reference() reference {
	if b.FollowCurrent {
		b.Version = 0
	}
	return ruleTarget(b.Scene, b.Version, b.RuleConfiguration)
}

func (cfg serviceConfig) topicReference() reference {
	if cfg.TopicFollowCurrent {
		cfg.Version = 0
	}
	return reference{"topics", cfg.Topic, cfg.Version}
}

func (cfg serviceConfig) hasVerifiedOutput() bool {
	return slices.ContainsFunc(cfg.Sections, func(section publicSection) bool { return len(section.Datasets) > 0 })
}

func ruleTarget(code string, number int, rules bool) reference {
	kind := "scenes"
	if rules {
		kind = ruleConfigurations
	}
	return reference{kind, code, number}
}

func (rq *request) canAccessReference(ref reference) bool {
	if rq.ownerMode && (ref.Kind == ruleConfigurations || ref.Kind == "scenes") && rq.referencesOwnedTopic(ref) {
		return true
	}
	if ref.Kind == ruleConfigurations {
		return ruleConfigurationAccess(rq, ref.Code) != ""
	}
	return rq.objectAccess(rq.tenant.Resources[ref.Kind][ref.Code]) != ""
}

func (r reference) snapshot(t *tenantState) *version {
	v := r.storedSnapshot(t)
	if v == nil || r.Kind != ruleConfigurations {
		return v
	}
	raw, err := effectiveRuleConfig(t, v.Config)
	if err != nil {
		return nil
	}
	effective := *v
	effective.Config = raw
	return &effective
}

func (r reference) storedSnapshot(t *tenantState) *version {
	if r.Version == 0 && t.release != nil {
		r.Version = t.release.Current[r.Kind+"/"+r.Code]
	}
	if r.Version == 0 {
		if o := t.Resources[r.Kind][r.Code]; o != nil && o.CurrentVersion != nil {
			r.Version = *o.CurrentVersion
		}
	}
	return snapshot(t, r.Kind, r.Code, r.Version)
}

func references(kind string, raw json.RawMessage) []reference {
	items := []reference{}
	switch kind {
	case ruleConfigurations:
		items = append(items, unitReference(raw))
	case "topics":
		cfg, _ := configDecode[topicConfig](raw)
		for _, section := range cfg.Sections {
			items = append(items, section.reference())
		}
	case "rule-services":
		cfg, _ := configDecode[serviceConfig](raw)
		if cfg.Topic != "" {
			items = append(items, cfg.topicReference())
		}
		for _, scene := range cfg.Scenes {
			items = append(items, scene.reference())
		}
	case "data-services", "conclusion-services":
		cfg, _ := configDecode[serviceConfig](raw)
		items = append(items, cfg.topicReference())
	}
	return items
}
func snapshot(t *tenantState, kind, code string, n int) *version {
	o := t.Resources[kind][code]
	if o == nil || o.DeletedAt != nil {
		return nil
	}
	v := o.Versions[n]
	if v == nil || v.Retired {
		return nil
	}
	return v
}

// Pin the effective versions for a single preview or validation read.
func (topic *topicConfig) pinUnitVersions(t *tenantState) error {
	for index := range topic.Sections {
		if err := topic.Sections[index].pinVersion(t); err != nil {
			return err
		}
	}
	return nil
}

func (unit *section) pinVersion(t *tenantState) error {
	if unit.Version != 0 && !unit.FollowCurrent {
		return nil
	}
	v := unit.reference().storedSnapshot(t)
	if v == nil {
		return sectionError(badConfig("/config/sections", "单元没有可用的当前发布版本"), unit.Code, false)
	}
	unit.Version, unit.FollowCurrent = v.Version, false
	return nil
}

func (s *Server) diagnostics(rq *request, kind string, raw json.RawMessage) []engine.Issue {
	issues := []engine.Issue{}
	if err := s.validate(rq, kind, raw); err != nil {
		p := asProblem(err)
		if len(p.Issues) > 0 {
			return p.Issues
		}
		return append(issues, engine.Issue{Field: p.Field, Code: p.Code, Message: p.Message})
	}
	return issues
}

func badConfig(field, message string) *problem {
	return issue(422, "INVALID_CONFIGURATION", message, field)
}

func (s *Server) validate(rq *request, kind string, raw json.RawMessage) error {
	if strings.TrimSpace(nameOf(raw)) == "" {
		return badConfig("/config/name", "请输入名称")
	}
	if kind == "scenes" || kind == ruleConfigurations {
		if kind == ruleConfigurations {
			var err error
			raw, err = ruleReleaseConfig(rq.tenant, raw)
			if err != nil {
				return err
			}
		}
		cfg, err := engine.DecodeConfig(raw)
		if err != nil {
			return err
		}
		return s.validateSceneConfig(rq, cfg)
	}
	switch kind {
	case "topics":
		cfg, err := configDecode[topicConfig](raw)
		if err != nil {
			return err
		}
		if len(cfg.Sections) == 0 {
			return badConfig("/config/sections", "至少需要一个分析单元")
		}
		codes := map[string]bool{}
		for _, section := range cfg.Sections {
			if !codePattern.MatchString(section.Code) || codes[section.Code] || strings.TrimSpace(section.Title) == "" {
				return badConfig("/config/sections", "主题内单元须有唯一编码及标题")
			}
			if ref := section.reference(); !rq.canAccessReference(ref) || (ref.Version != 0 && ref.snapshot(rq.tenant) == nil) {
				return badConfig("/config", "引用须指向可访问的已发布版本")
			}
			codes[section.Code] = true
		}
		if err := cfg.pinUnitVersions(rq.tenant); err != nil {
			return err
		}
		if err := cfg.resolveUnifiedSearch(rq.tenant); err != nil {
			return err
		}
		if len(cfg.SearchParameters) != 0 || cfg.AutomaticSearch != nil {
			return s.validateTopicSearch(rq, cfg)
		}
		_, err = topicParameters(rq.tenant, cfg)
		return err
	case "rule-services", "data-services", "conclusion-services":
		for _, ref := range references(kind, raw) {
			if ref.Version < 0 || ref.snapshot(rq.tenant) == nil || !rq.canAccessReference(ref) {
				return badConfig("/config", "引用须指向可访问的已发布版本")
			}
		}
		cfg, err := configDecode[serviceConfig](raw)
		if err != nil {
			return err
		}
		return s.validateService(rq, kind, cfg)
	}
	return nil
}

func (s *Server) validateService(rq *request, kind string, cfg serviceConfig) error {
	if cfg.UseTopicParameters && (kind != "data-services" || cfg.hasVerifiedOutput() || cfg.DataSkill != "" || len(cfg.Parameters) != 0 || len(cfg.Constraints) != 0) {
		return badConfig("/config/useTopicParameters", "使用主题参数的明细数据服务须在主题中配置入参")
	}
	if err := cfg.validateOutputSkills(kind); err != nil {
		return err
	}
	if issues := engine.ValidateParameters(cfg.Parameters, cfg.Constraints); len(issues) != 0 {
		p := badConfig("/config/parameters", "服务参数声明有待修复的问题")
		p.Issues = issues
		return p
	}
	targets := map[string]*version{}
	if kind == "rule-services" {
		if len(cfg.Scenes) == 0 {
			return badConfig("/config/scenes", "至少需要一个已发布分析单元")
		}
		for _, ref := range cfg.Scenes {
			if !ref.FollowCurrent && ref.Version < 1 {
				return badConfig("/config/scenes", "请指定版本或选择跟随当前发布版本")
			}
			if targets[ref.lookupCode()] != nil {
				return badConfig("/config/scenes", "分析单元引用不能重复")
			}
			v := ref.reference().snapshot(rq.tenant)
			if v == nil {
				return badConfig("/config/scenes", "引用的规则配置版本不可用")
			}
			if cfg.Topic != "" && !packageCoversRules(v, ref.Public) {
				return badConfig("/config/scenes", "公开规则须覆盖该单元校验包引用的规则")
			}
			targets[ref.lookupCode()] = v
			scene, err := engine.DecodeConfig(v.Config)
			if err != nil {
				return err
			}
			known := agentRuleIDs(scene)
			for _, rule := range scene.LogicRules {
				known[rule.RuleID] = true
			}
			for _, rule := range scene.StyleRules {
				known[rule.RuleID] = true
			}
			seen := map[string]bool{}
			for _, id := range ref.Public {
				if !known[id] || seen[id] {
					return badConfig("/config/scenes", "公开规则须存在且不能重复")
				}
				seen[id] = true
			}
			legacy, _ := scene.ForDataset("")
			binding, ok := s.resolveTable(rq.tenant, legacy.DataScope.TableID)
			if !ok || binding.Disabled {
				return badConfig("/config/scenes", "引用分析单元的结果表不可用")
			}
			if _, err := engine.PublicRules(legacy, binding.Table, legacyRuleIDs(legacy, ref.Public), engine.Options{}); err != nil {
				return err
			}
		}
	} else {
		if !cfg.TopicFollowCurrent && cfg.Version < 1 {
			return badConfig("/config/topicVersion", "请指定分析主题版本或选择跟随当前发布版本")
		}
		topicVersion := cfg.topicReference().storedSnapshot(rq.tenant)
		if topicVersion == nil {
			return badConfig("/config/topicVersion", "引用的分析主题版本不可用")
		}
		topic, err := configDecode[topicConfig](topicVersion.Config)
		if err != nil {
			return err
		}
		if cfg.UseTopicParameters {
			if err := topic.validatePublishedUnifiedSearch(rq.tenant); err != nil {
				return err
			}
			if !topic.hasSearchParameters() {
				return badConfig("/config/useTopicParameters", "请先发布包含检索参数的分析主题版本")
			}
		}
		for _, section := range topic.Sections {
			v := section.reference().snapshot(rq.tenant)
			if v == nil {
				return badConfig("/config/topicVersion", "分析主题包含不可用的分析单元版本")
			}
			targets[section.Code] = v
		}
		if len(cfg.Sections) != len(topic.Sections) {
			return badConfig("/config/sections", "须配置分析主题中各单元的公开字段")
		}
		seen := map[string]bool{}
		for _, public := range cfg.Sections {
			v := targets[public.Code]
			if v == nil || seen[public.Code] || (len(public.Fields) == 0 && len(public.Datasets) == 0 && len(public.DetailDatasets) == 0) {
				return badConfig("/config/sections", "主题内单元及其公开列须唯一且有效")
			}
			seen[public.Code] = true
			if kind == "conclusion-services" && len(public.Datasets) == 0 {
				return badConfig("/config/sections", "结论服务的每个单元都需要启用校验数据")
			}
			scene, err := engine.DecodeConfig(v.Config)
			if err != nil {
				return err
			}
			if len(public.DetailDatasets) > 0 {
				if kind != "data-services" || len(public.Datasets) > 0 {
					return badConfig("/config/sections", "明细数据集须用于明细数据服务")
				}
				seenDetails := map[string]bool{}
				for _, ds := range public.DetailDatasets {
					if ds.DatasetID == "" || seenDetails[ds.DatasetID] {
						return badConfig("/config/sections", "明细数据集标识必须非空且唯一")
					}
					seenDetails[ds.DatasetID] = true
					if err := s.validateServiceDataset(rq, scene, ds.DatasetID, ds.Fields, nil); err != nil {
						return err
					}
				}
			}
			if len(public.Fields) != 0 {
				if err := s.validateServiceDataset(rq, scene, "", public.Fields, nil); err != nil {
					return err
				}
			}
			if len(public.Datasets) != 0 {
				if v.RulePackage == nil || len(public.Datasets) != len(sceneDatasets(scene)) ||
					len(public.Datasets) != len(v.RulePackage.Scripts) {
					return badConfig("/config/sections", "校验结果需要为该单元每个数据集配置已发布脚本")
				}
				seenDatasets := map[string]bool{}
				for _, dataset := range public.Datasets {
					script := v.RulePackage.script(dataset.DatasetID)
					if script == nil || seenDatasets[dataset.DatasetID] {
						return badConfig("/config/sections", "公开数据集必须唯一且具有已发布脚本")
					}
					seenDatasets[dataset.DatasetID] = true
					if err := s.validateServiceDataset(rq, scene, dataset.DatasetID, dataset.Fields, script); err != nil {
						return err
					}
				}
			}
		}
	}
	if cfg.usesTopicParameters() {
		return nil
	}
	known := map[string]bool{}
	for _, p := range cfg.Parameters {
		if !codePattern.MatchString(p.Name) || known[p.Name] {
			return badConfig("/config/parameters", "参数名称必须有效且唯一")
		}
		known[p.Name] = true
		scope := p.SectionCodes
		if kind == "rule-services" {
			scope = p.SceneCodes
		}
		seen := map[string]bool{}
		for _, code := range scope {
			if targets[code] == nil || seen[code] {
				return badConfig("/config/parameters", "参数适用范围无效")
			}
			seen[code] = true
		}
	}
	for code, v := range targets {
		scene, err := engine.DecodeConfig(v.Config)
		if err != nil {
			return err
		}
		selected := scopedParams(cfg.Parameters, kind, code)
		defs := scene.Parameters()
		for _, p := range selected {
			i := slices.IndexFunc(defs, func(v engine.Parameter) bool { return p.Name == v.Name })
			if i < 0 || p.Type != defs[i].Type {
				return badConfig("/config/parameters", "参数与所引用分析单元的绑定不兼容")
			}
			if p.Default != nil {
				if _, err := engine.NormalizeParams([]engine.Parameter{defs[i]}, nil, map[string]any{p.Name: p.Default}); err != nil {
					return badConfig("/config/parameters", "参数默认值超出分析单元约束")
				}
			}
			if len(defs[i].Enum) > 0 {
				if len(p.Enum) == 0 {
					return badConfig("/config/parameters", "参数可选值须在分析单元的枚举范围内")
				}
				for _, value := range p.Enum {
					if _, err := engine.NormalizeParams([]engine.Parameter{defs[i]}, nil, map[string]any{p.Name: value}); err != nil {
						return badConfig("/config/parameters", "参数可选值超出分析单元约束")
					}
				}
			}
		}
		for _, p := range defs {
			if p.Required && !slices.ContainsFunc(selected, func(v engine.Parameter) bool { return v.Name == p.Name && (v.Required || v.Default != nil) }) {
				return badConfig("/config/parameters", "服务须提供分析单元的必填参数")
			}
		}
	}
	for _, constraint := range cfg.Constraints {
		if !known[constraint.Left] || !known[constraint.Right] || constraint.Operator != "lt" {
			return badConfig("/config/parameterConstraints", "参数区间约束无效")
		}
	}
	return nil
}

func (s *Server) validateServiceDataset(rq *request, scene engine.Config, datasetID string, fields []string, script *publishedRuleScript) error {
	selected, ok := scene.ForDataset(datasetID)
	if !ok || len(fields) == 0 {
		return badConfig("/config/sections", "公开数据集和字段不能为空或无效")
	}
	binding, ok := s.resolveTable(rq.tenant, selected.DataScope.TableID)
	if !ok || binding.Disabled {
		return badConfig("/config/sections", "引用分析单元的结果表不可用")
	}
	columns, err := engine.ProjectColumns(selected, binding.Table, engine.Options{})
	if err != nil {
		return err
	}
	for index, id := range fields {
		if slices.Contains(fields[:index], id) || !slices.ContainsFunc(columns, func(col engine.Column) bool { return col.FieldID == id }) {
			return badConfig("/config/sections", "公开列须在分析单元的可见列中且不能重复")
		}
	}
	if script != nil {
		if err := checkPackageFields(rq, binding, columns, script); err != nil {
			return err
		}
		if slices.ContainsFunc(script.FieldIDs, func(id string) bool { return !slices.Contains(fields, id) }) {
			return badConfig("/config/sections", "公开字段未覆盖脚本所需的字段")
		}
	}
	return nil
}

func scopedParams(params []engine.Parameter, kind, code string) []engine.Parameter {
	out := []engine.Parameter{}
	for _, p := range params {
		scope := p.SectionCodes
		if kind == "rule-services" {
			scope = p.SceneCodes
		}
		if len(scope) == 0 || includes(scope, code) {
			out = append(out, p)
		}
	}
	return out
}

func topicParameters(t *tenantState, topic topicConfig) ([]engine.Parameter, error) {
	var params []engine.Parameter
	for _, section := range topic.Sections {
		v := section.reference().snapshot(t)
		if v == nil {
			return nil, sectionError(badConfig("/config/sections", "引用的分析单元版本不可用"), section.Code, false)
		}
		cfg, err := engine.DecodeConfig(v.Config)
		if err != nil {
			return nil, sectionError(err, section.Code, false)
		}
		cfg, _ = cfg.ForDataset("")
		for _, p := range cfg.Parameters() {
			idx := slices.IndexFunc(params, func(v engine.Parameter) bool { return p.Name == v.Name })
			if idx == -1 {
				params = append(params, p)
			} else if fingerprint(p) != fingerprint(params[idx]) {
				return nil, sectionError(badConfig("/config/sections", "主题内单元的同名参数声明冲突"), section.Code, false)
			}
		}
	}
	return params, nil
}

func sectionError(err error, code string, external bool) *problem {
	p := *asProblem(err)
	if external {
		p.SectionCode = code
	} else {
		p.Details = maps.Clone(p.Details)
		if p.Details == nil {
			p.Details = body{}
		}
		p.Details["sectionCode"] = code
	}
	return &p
}

func subsetParams(in map[string]any, defs []engine.Parameter) map[string]any {
	out := make(map[string]any)
	for _, p := range defs {
		if value, ok := in[p.Name]; ok {
			out[p.Name] = value
		}
	}
	return out
}

func (s *Server) execute(rq *request, raw json.RawMessage, g map[string]grant, params map[string]any, opts engine.Options) (engine.Result, error) {
	cfg, err := engine.DecodeConfig(raw)
	if err != nil {
		return engine.Result{}, err
	}
	return s.executeSceneDataset(rq, cfg, "", g, params, opts)
}

func (s *Server) executeSceneDataset(rq *request, cfg engine.Config, datasetID string, g map[string]grant, params map[string]any, opts engine.Options) (engine.Result, error) {
	if len(cfg.Datasets) > 0 && datasetID == "" {
		datasetID = cfg.Datasets[0].DatasetID
	}
	cfg, selected := cfg.ForDataset(datasetID)
	if !selected {
		return engine.Result{}, invalid("请选择分析单元的数据集", "/datasetId")
	}
	return s.executeSelectedSceneDataset(rq, cfg, datasetID, g, params, opts)
}

func (s *Server) executeSelectedSceneDataset(rq *request, cfg engine.Config, datasetID string, g map[string]grant, params map[string]any, opts engine.Options) (engine.Result, error) {
	return s.executeDatasetQuery(rq, cfg, datasetID, g, params, opts, false)
}

func (s *Server) prepareDatasetQuery(rq *request, cfg engine.Config, datasetID string, g map[string]grant, params map[string]any, opts engine.Options) (registeredTable, engine.Options, map[string]any, error) {
	binding, ok := s.resolveTable(rq.tenant, cfg.DataScope.TableID)
	table := binding.Table
	if !ok {
		return registeredTable{}, opts, nil, badConfig("/config/dataScope/tableId", "请选择已登记的结果表")
	}
	if datasetID != "" && slices.ContainsFunc(cfg.Datasets, func(dataset engine.Dataset) bool {
		return dataset.DatasetID == datasetID && dataset.SourceID != table.SourceID
	}) {
		return registeredTable{}, opts, nil, badConfig("/datasetId", "数据集的表不属于所选数据源")
	}
	if binding.Disabled {
		return registeredTable{}, opts, nil, issue(409, "CONFIGURATION_UNAVAILABLE", "结果表的数据源已停用", "/config/dataScope/tableId")
	}
	access, ok := g[table.ID]
	if !ok {
		return registeredTable{}, opts, nil, denied()
	}
	if len(cfg.APIInputValues) != 0 && (binding.Registration == nil || binding.Registration.API == nil) {
		return registeredTable{}, opts, nil, badConfig("/config/dataScope/tableId", "绑定 API 入参的数据集须使用接口结果表")
	}
	opts.OrganizationIDs, opts.UsableFieldIDs, opts.ReadableFieldIDs = access.Organizations, access.Usable, access.Readable
	appliedParams, err := engine.CheckQuery(cfg, table, params, opts)
	return binding, opts, appliedParams, err
}

// datasetQueryConfig builds a fresh request for the selected dataset. One input
// position is filled in this order: the dataset's own filter values, then the
// caller's unified parameter values. A controllable parameter only names the
// position the caller may fill; it adds no member of its own.
func (s *Server) datasetQueryConfig(rq *request, cfg engine.Config, datasetID string, params map[string]any) (engine.Config, error) {
	cfg.APIInputValues = maps.Clone(cfg.APIInputValues)
	// Direct unified bindings already resolved for this request.
	shared := maps.Clone(cfg.APIInputValues)
	if len(cfg.APIParameterValues) > 0 {
		values := make(map[string]any, len(params)+len(cfg.APIParameterValues))
		maps.Copy(values, params)
		maps.Copy(values, cfg.APIParameterValues)
		params = values
	}
	caller, err := s.datasetAPIInputParamMembers(rq, &cfg, datasetID, params)
	if err != nil {
		return cfg, err
	}
	if err := s.applyDatasetAPIInputFilters(rq, &cfg, datasetID, params); err != nil {
		return cfg, err
	}
	s.assembleAPIInputValues(&cfg, shared, caller)
	return cfg, nil
}

// assembleAPIInputValues composes each position from its filter values, the
// caller's unified value and the values the controllable parameters supply. A
// filter and a unified value on one position are concatenated rather than one
// replacing the other, in that order.
func (s *Server) assembleAPIInputValues(cfg *engine.Config, shared map[string]any, caller map[string][]any) {
	if len(shared) == 0 && len(caller) == 0 && len(cfg.APIInputValues) == 0 {
		return
	}
	filtered := make(map[string]any, len(cfg.APIInputValues))
	for path, value := range cfg.APIInputValues {
		if existing, taken := shared[path]; taken && reflect.DeepEqual(existing, value) {
			continue
		}
		filtered[path] = value
	}
	for path := range shared {
		if _, ok := filtered[path]; !ok {
			filtered[path] = nil
		}
	}
	for path := range caller {
		if _, ok := filtered[path]; !ok {
			filtered[path] = nil
		}
	}
	for path := range filtered {
		unified, hasUnified := shared[path]
		// A structured value already describes the whole position.
		if hasUnified && !requestInputList(unified) {
			cfg.APIInputValues[path] = unified
			continue
		}
		members := []any{}
		if value, ok := filtered[path]; ok && value != nil {
			members = append(members, inputMembers(value)...)
		}
		if hasUnified {
			members = append(members, inputMembers(unified)...)
		}
		members = appendUniqueMembers(members, caller[path])
		if len(members) == 0 {
			delete(cfg.APIInputValues, path)
			continue
		}
		concatenated := hasUnified || len(caller[path]) > 0
		if cfg.APIInputValues == nil {
			cfg.APIInputValues = make(map[string]any, len(filtered))
		}
		cfg.APIInputValues[path] = apiInputValue(members, concatenated)
	}
}

// appendUniqueMembers appends the controllable values after the existing members,
// skipping a value that is already there so a position never repeats a caller value.
func appendUniqueMembers(members []any, extra []any) []any {
	seen := make(map[string]bool, len(members)+len(extra))
	for _, member := range members {
		seen[fmt.Sprint(member)] = true
	}
	for _, member := range extra {
		key := fmt.Sprint(member)
		if seen[key] {
			continue
		}
		seen[key] = true
		members = append(members, member)
	}
	return members
}

// apiInputValue sends several members as the single comma-separated value a
// position reads once the caller contributes to it, and keeps the established
// array form for multi-value filters alone. Structured members keep their type.
func apiInputValue(members []any, concatenated bool) any {
	if len(members) == 1 {
		return members[0]
	}
	if concatenated {
		texts := make([]string, 0, len(members))
		for _, member := range members {
			if !requestInputList(member) {
				return members
			}
			texts = append(texts, fmt.Sprint(member))
		}
		return strings.Join(texts, ",")
	}
	return members
}

// datasetAPIInputDefault reads one dataset-level default in the asset's own
// storage format, so a date or decimal keeps the meaning the catalog gave it.
// A nil result means the dataset states no default for this parameter.
func datasetAPIInputDefault(asset parameterAsset, raw any) (any, error) {
	if raw == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, errors.New("默认值无法编码")
	}
	if len(encoded) == 0 || string(encoded) == "null" {
		return nil, nil
	}
	return asset.normalizeDefault(encoded, asset.Shape, "/default")
}

// datasetAPIInputParamMembers resolves the values the controllable parameters send to
// each position, in the order the author configured them. A range contributes its
// JSON text so the joined value keeps exact endpoints.
func (s *Server) datasetAPIInputParamMembers(rq *request, cfg *engine.Config, datasetID string, params map[string]any) (map[string][]any, error) {
	if datasetID == "" && len(cfg.Datasets) > 0 {
		datasetID = cfg.Datasets[0].DatasetID
	}
	dataset, ok := datasetByID(*cfg, datasetID)
	if !ok || len(dataset.APIInputParams) == 0 {
		return nil, nil
	}
	resolved := make(map[string][]any, len(dataset.APIInputParams))
	for _, param := range dataset.APIInputParams {
		for _, id := range param.ParameterIDs {
			asset, exists := rq.tenant.ParameterAssets[id]
			if !exists {
				return nil, badConfig("/config/datasets", "数据集可控参数引用的参数已不可用，请重新选择")
			}
			value, present := params[asset.Code]
			if !present || value == nil {
				// This dataset may state its own value for a parameter the caller
				// omitted. prepareUnitPreview leaves the asset default out for
				// such a parameter, so the dataset default reaches here first.
				fallback, err := datasetAPIInputDefault(asset, param.Defaults[id])
				if err != nil {
					return nil, badConfig("/config/datasets", "数据集可控参数的默认值无效："+err.Error())
				}
				if fallback == nil {
					continue
				}
				value = fallback
			}
			if bounds, ok := value.(searchRange); ok {
				encoded, err := json.Marshal((topicSearchParameter{Type: asset.Type}).apiInputValue(bounds))
				if err != nil {
					return nil, invalid("无法将区间参数写入 API 入参", "params."+asset.Code)
				}
				value = string(encoded)
			}
			for _, member := range parameterValueMembers(value) {
				if member = strings.TrimSpace(member); member != "" {
					resolved[param.Input] = append(resolved[param.Input], member)
				}
			}
		}
	}
	return resolved, nil
}

// parameterValueMembers flattens a resolved parameter value into the text members a
// comma-joined input lists.
func parameterValueMembers(value any) []string {
	switch typed := value.(type) {
	case []any:
		members := make([]string, 0, len(typed))
		for _, item := range typed {
			members = append(members, parameterValueMembers(item)...)
		}
		return members
	case string:
		return []string{typed}
	case nil:
		return nil
	default:
		return []string{fmt.Sprint(typed)}
	}
}

func requestInputList(value any) bool {
	switch value.(type) {
	case map[string]any, searchRange:
		return false
	}
	return true
}

func inputMembers(value any) []any {
	if list, ok := value.([]any); ok {
		return slices.Clone(list)
	}
	return []any{value}
}

// applyDatasetAPIInputFilters writes the selected dataset's resolved filter values.
// The caller merges any shared positions with the request's unified parameters.
func (s *Server) applyDatasetAPIInputFilters(rq *request, cfg *engine.Config, datasetID string, params map[string]any) error {
	if datasetID == "" && len(cfg.Datasets) > 0 {
		datasetID = cfg.Datasets[0].DatasetID
	}
	dataset, ok := datasetByID(*cfg, datasetID)
	if !ok || len(dataset.APIInputFilters) == 0 {
		return nil
	}
	values := make(map[string]any, len(dataset.APIInputFilters))
	for _, filter := range dataset.APIInputFilters {
		members := make([]any, 0, len(filter.Values))
		for _, value := range filter.Values {
			if value.LocalParameterID != "" {
				local := cfg.LocalParameter(value.LocalParameterID)
				if local == nil || len(local.Values) == 0 || value.Fixed != "" || value.ParameterID != "" {
					return badConfig("/config/datasets", "请检查该数据集过滤引用的局部参数及其取值")
				}
				// Preserve the order and wire types of the unit's values within this input.
				members = append(members, local.Values...)
				continue
			}
			if value.ParameterID == "" {
				// An author may type several values separated by commas in one field.
				for _, member := range strings.Split(value.Fixed, ",") {
					if member = strings.TrimSpace(member); member != "" {
						members = append(members, member)
					}
				}
				continue
			}
			asset, exists := rq.tenant.ParameterAssets[value.ParameterID]
			if !exists {
				return badConfig("/config/datasets", "数据集过滤引用的参数已不可用，请重新选择")
			}
			resolved, present := params[asset.Code]
			if !present || resolved == nil {
				continue
			}
			if list, ok := resolved.([]any); ok {
				members = append(members, list...)
				continue
			}
			members = append(members, resolved)
		}
		if len(members) == 0 {
			continue
		}
		if len(members) == 1 {
			values[filter.Input] = members[0]
		} else {
			values[filter.Input] = members
		}
	}
	if len(values) == 0 {
		return nil
	}
	if cfg.APIInputValues == nil {
		cfg.APIInputValues = make(map[string]any, len(values))
	}
	// The map is shared with the caller, so results reach the read that follows.
	maps.Copy(cfg.APIInputValues, values)
	return nil
}

func datasetByID(cfg engine.Config, datasetID string) (engine.Dataset, bool) {
	for _, dataset := range cfg.Datasets {
		if dataset.DatasetID == datasetID {
			return dataset, true
		}
	}
	return engine.Dataset{}, false
}

func datasetSourceConditions(cfg engine.Config) []engine.Condition {
	if cfg.DataScope.FixedFilter != nil {
		// withSearchConditions includes resolved parameters in this filter.
		return []engine.Condition{*cfg.DataScope.FixedFilter}
	}
	return cfg.SearchConditions
}

func (s *Server) executeDatasetQuery(rq *request, cfg engine.Config, datasetID string, g map[string]grant, params map[string]any,
	opts engine.Options, allowPartial bool) (engine.Result, error) {
	cfg, err := s.datasetQueryConfig(rq, cfg, datasetID, params)
	if err != nil {
		return engine.Result{}, err
	}
	binding, opts, appliedParams, err := s.prepareDatasetQuery(rq, cfg, datasetID, g, params, opts)
	if err != nil {
		return engine.Result{}, err
	}
	table := binding.Table
	if entry := binding.Registration; entry != nil && entry.API != nil {
		// These business interfaces answer in 0.1-1.1s, but the shared gateway
		// occasionally stalls under several parallel dataset reads. An 8 second
		// budget turned that into a failed preview or release.
		ctx, cancel := context.WithTimeout(rq.r.Context(), 20*time.Second)
		defer cancel()
		rows, err := s.readAPIResult(ctx, rq, *entry, opts.OrganizationIDs, cfg.APIInputValues)
		if err != nil {
			return engine.Result{}, err
		}
		return engine.Execute(ctx, cfg, table, rows, params, opts)
	}
	ctx, cancel := context.WithTimeout(rq.r.Context(), 3*time.Second)
	defer cancel()
	if binding.Registration != nil {
		target, password, err := s.localResultCredentials(rq, table.SourceID)
		if err != nil {
			return engine.Result{}, err
		}
		conditions := datasetSourceConditions(cfg)
		opts.SourceProjection = engine.SelectSourceFields(cfg, table, opts, appliedParams)
		sourcePage := opts.SourcePage && dbconnection.HasIntegerPageKey(table)
		var rows []engine.RawRow
		if sourcePage {
			rows, err = target.ReadPage(ctx, password, binding.Registration.Relation, table, opts.SourceProjection, opts.OrganizationIDs, opts.After, max(128, opts.Limit+1), conditions)
		} else {
			rows, err = target.Read(ctx, password, binding.Registration.Relation, table, opts.SourceProjection, opts.OrganizationIDs, conditions...)
		}
		partial := (allowPartial || sourcePage) && errors.Is(err, dbconnection.ErrResultTableScanLimit)
		if err != nil && !partial {
			return engine.Result{}, resultSourceError(ctx, err)
		}
		result, err := engine.Execute(ctx, cfg, table, rows, params, opts)
		if err == nil && partial {
			if sourcePage && !result.Truncated {
				// The engine consumed this entire source window, including rows
				// rejected by local predicates. Continue after its final input.
				result.LastKey = nil
				for _, id := range table.SortKeyFieldIDs {
					result.LastKey = append(result.LastKey, rows[len(rows)-1][id])
				}
			}
			result.Truncated = true
			result.ScanLimited = result.ScanLimited || len(result.Rows) < opts.Limit
		}
		return result, err
	}
	rows, err := s.source.Rows(ctx, binding.Physical.ID, opts.OrganizationIDs)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return engine.Result{}, issue(504, "SOURCE_TIMEOUT", "工单源读取超时", "")
		}
		return engine.Result{}, issue(503, "SOURCE_UNAVAILABLE", "工单源不可用", "")
	}
	return engine.Execute(ctx, cfg, table, binding.remapRows(rows), params, opts)
}

type previewResult struct {
	engine.Result
	Source      body      `json:"source"`
	QueriedAt   time.Time `json:"queriedAt"`
	SampleLimit int       `json:"sampleLimit"`
}
type previewSection struct {
	engine.Result
	Code        string `json:"sectionCode"`
	Title       string `json:"title"`
	Scene       string `json:"sceneCode"`
	Version     int    `json:"sceneVersion"`
	SampleLimit int    `json:"sampleLimit"`
	DatasetID   string `json:"datasetId,omitempty"`
}

func (s *Server) preview(rq *request, kind string, o *object) (any, int, error) {
	var input struct {
		DraftRevision *int            `json:"draftRevision"`
		Version       *int            `json:"version"`
		Config        json.RawMessage `json:"config"`
		Params        map[string]any  `json:"params"`
		Limit         *int            `json:"limit"`
		SectionCode   string          `json:"sectionCode"`
		DatasetID     string          `json:"datasetId"`
		SourceRows    bool            `json:"sourceRows"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	if input.Params == nil {
		return nil, 0, invalid("请输入参数对象", "/params")
	}
	if input.SourceRows && kind != "scenes" {
		return nil, 0, invalid("源表数据预览仅适用于分析单元", "/sourceRows")
	}
	limit := 100
	if input.Limit != nil {
		limit = *input.Limit
	}
	if limit < 1 || limit > 100 {
		return nil, 0, invalid("样本上限须在 1 至 100 之间", "/limit")
	}
	raw := input.Config
	source := body{}
	switch {
	case o == nil:
		if len(raw) == 0 || input.Version != nil || input.DraftRevision != nil {
			return nil, 0, invalid("新对象预览需要当前表单", "/config")
		}
		source["unsaved"] = true
	case input.Version != nil:
		if len(raw) > 0 || input.DraftRevision != nil {
			return nil, 0, invalid("请选择一个预览来源", "/version")
		}
		v := snapshot(rq.tenant, kind, o.Code, *input.Version)
		if v == nil {
			return nil, 0, missing()
		}
		raw = v.Config
		source["version"] = *input.Version
	default:
		if input.DraftRevision == nil {
			return nil, 0, invalid("预览需要草稿修订", "/draftRevision")
		}
		if err := checkRevision(o, *input.DraftRevision); err != nil {
			return nil, 0, err
		}
		source["draftRevision"] = *input.DraftRevision
		if len(raw) == 0 {
			raw = o.Config
		} else {
			source["unsaved"] = true
		}
	}
	if err := s.configShape(kind, raw); err != nil {
		return nil, 0, err
	}
	now := time.Now().UTC()
	opts := engine.Options{Limit: limit, ScanLimit: 10000}
	if kind == "scenes" {
		if input.SectionCode != "" {
			return nil, 0, invalid("分析单元预览不接受主题内单元编码", "/sectionCode")
		}
		if len(input.Config) != 0 {
			var previous json.RawMessage
			if o != nil {
				previous = o.Config
			}
			if err := s.validateNewValueSources(rq.tenant, raw, previous); err != nil {
				return nil, 0, err
			}
		}
		if input.Version == nil {
			prepared, err := s.prepareSceneConfig(rq.tenant, raw)
			if err != nil {
				return nil, 0, err
			}
			raw = prepared
		}
		cfg, err := engine.DecodeConfig(raw)
		if err != nil {
			return nil, 0, err
		}
		if input.DatasetID != "" {
			source["datasetId"] = input.DatasetID
		}
		if input.SourceRows {
			cfg = cfg.ForSourceRows()
		}
		result, err := s.executeUnitPreview(rq, cfg, input.DatasetID, input.Params, opts)
		return previewResult{Result: result, Source: source, QueriedAt: now, SampleLimit: limit}, 200, err
	}
	if input.DatasetID != "" {
		return nil, 0, invalid("分析主题预览通过单元选择数据范围", "/datasetId")
	}
	topic, err := configDecode[topicConfig](raw)
	if err != nil {
		return nil, 0, err
	}
	if len(topic.Sections) == 0 {
		return nil, 0, badConfig("/config/sections", "至少需要一个分析单元")
	}
	for _, section := range topic.Sections {
		if !rq.canAccessReference(section.reference()) {
			return nil, 0, sectionError(denied(), section.Code, false)
		}
	}
	if err := topic.pinUnitVersions(rq.tenant); err != nil {
		return nil, 0, err
	}
	if input.Version == nil {
		if err := topic.resolveUnifiedSearch(rq.tenant); err != nil {
			return nil, 0, err
		}
	} else if err := topic.validatePublishedUnifiedSearch(rq.tenant); err != nil {
		return nil, 0, err
	}
	var decl []engine.Parameter
	if len(topic.SearchParameters) == 0 && topic.AutomaticSearch == nil {
		decl, err = topicParameters(rq.tenant, topic)
	} else {
		err = s.validateTopicSearch(rq, topic)
	}
	if err != nil {
		return nil, 0, err
	}
	normalized, err := topic.normalizeSearchWithPreviewDefaults(decl, nil, input.Params, rq.tenant.ParameterAssets)
	if err != nil {
		return nil, 0, err
	}
	code := ""
	if o != nil {
		code = o.Code
	}
	cache := s.topicCacheEntry(rq, now, topic, code, nil, normalized, "sample-preview", input.Version, input.SectionCode, limit)
	// Keep source/revision metadata request-local even when the samples can be
	// reused across equivalent drafts.
	var samples struct {
		QueriedAt time.Time
		Sections  []previewSection
	}
	if readDailyCache(cache.dailyCacheEntry, rq, &samples, nil) {
		return body{"source": source, "queriedAt": samples.QueriedAt, "sampleLimit": limit, "appliedParams": normalized, "sections": samples.Sections}, 200, nil
	}
	samples.QueriedAt = now
	for _, section := range topic.Sections {
		if input.SectionCode != "" && input.SectionCode != section.Code {
			continue
		}
		v := section.reference().snapshot(rq.tenant)
		cfg, err := engine.DecodeConfig(v.Config)
		if err != nil {
			return nil, 0, sectionError(err, section.Code, false)
		}
		datasets := sceneDatasets(cfg)
		if !topic.hasSearchParameters() && len(datasets) > 1 {
			datasets = datasets[:1]
		}
		for _, dataset := range datasets {
			selected, _ := cfg.ForDataset(dataset.DatasetID)
			grants := rq.userDataGrants()
			selected, params, err := topic.datasetSearch(selected, section.Code, dataset.DatasetID, normalized, subsetParams(normalized, selected.Parameters()), s.automaticParameters(rq, selected, grants))
			if err != nil {
				return nil, 0, sectionError(err, section.Code, false)
			}
			result, err := s.executeSelectedSceneDataset(rq, selected, dataset.DatasetID, rq.userDataGrants(), params, opts)
			if err != nil {
				return nil, 0, sectionError(err, section.Code, false)
			}
			id := dataset.DatasetID
			if !topic.hasSearchParameters() {
				id = ""
			}
			samples.Sections = append(samples.Sections, previewSection{Result: result, Code: section.Code, Title: section.Title, Scene: section.Scene, Version: section.Version, SampleLimit: limit, DatasetID: id})
		}
	}
	if len(samples.Sections) == 0 {
		return nil, 0, missing()
	}
	cache.write(rq, samples)
	return body{"source": source, "queriedAt": now, "sampleLimit": limit, "appliedParams": normalized, "sections": samples.Sections}, 200, nil
}
