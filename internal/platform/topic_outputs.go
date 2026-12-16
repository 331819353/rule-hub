package platform

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"

	"rulehub/internal/engine"
)

type topicOutputs struct {
	// Rules, Data and RuleSections are kept only for backwards-compatible JSONB
	// decoding of historical topic snapshots; new releases only publish conclusions.
	Rules        bool              `json:"rules,omitempty"`
	Conclusions  bool              `json:"conclusions"`
	Data         bool              `json:"data,omitempty"`
	RuleSections []topicRuleOutput `json:"ruleSections,omitempty"`
}

type topicRuleOutput struct {
	SectionCode string   `json:"sectionCode"`
	RuleIDs     []string `json:"publicRuleIds"`
}

var topicOutputKinds = []string{"conclusion-services"}

// Include retired managed services in topic ownership, retirement and deletion cleanup.
var managedTopicOutputKinds = []string{"rule-services", "conclusion-services", "data-services"}

func (r ruleBinding) lookupCode() string {
	if r.SectionCode != "" {
		return r.SectionCode
	}
	return r.Scene
}

func (s *Server) prepareTopicOutputs(rq *request, topicCode string, target *version) (map[string]json.RawMessage, error) {
	topic, err := configDecode[topicConfig](target.Config)
	if err != nil || topic.Outputs == nil {
		return nil, err
	}
	if !topic.Outputs.Conclusions {
		return nil, nil
	}
	if rq.tenant.Status != "formal" && !rq.ownerMode {
		return nil, formalRequired()
	}
	public := make([]publicSection, 0, len(topic.Sections))
	for _, unit := range topic.Sections {
		v := unit.reference().snapshot(rq.tenant)
		if v == nil {
			return nil, sectionError(badConfig("/config/outputs", "启用结论输出前，请为主题内每个单元绑定有效的已发布版本"), unit.Code, false)
		}
		scene, err := engine.DecodeConfig(v.Config)
		if err != nil {
			return nil, sectionError(err, unit.Code, false)
		}
		datasets := sceneDatasets(scene)
		if len(datasets) == 0 {
			return nil, sectionError(badConfig("/config/outputs", "启用结论输出前，请为单元配置至少一个可用数据集"), unit.Code, false)
		}
		entry := publicSection{Code: unit.Code, Datasets: make([]publicDataset, 0, len(datasets))}
		for _, ds := range datasets {
			selected, ok := scene.ForDataset(ds.DatasetID)
			if !ok {
				return nil, sectionError(badConfig("/config/outputs", "单元数据集配置无效"), unit.Code, false)
			}
			binding, found := s.resolveTable(rq.tenant, selected.DataScope.TableID)
			if !found || binding.Disabled {
				return nil, sectionError(badConfig("/config/outputs", "单元引用的结果表不可用"), unit.Code, false)
			}
			columns, err := engine.ProjectColumns(selected, binding.Table, engine.Options{})
			if err != nil {
				return nil, sectionError(err, unit.Code, false)
			}
			fields := make([]string, 0, len(columns))
			for _, col := range columns {
				if !slices.Contains(fields, col.FieldID) {
					fields = append(fields, col.FieldID)
				}
			}
			if len(fields) == 0 {
				return nil, sectionError(badConfig("/config/outputs", "单元数据集没有可公开的可见字段"), unit.Code, false)
			}
			entry.Datasets = append(entry.Datasets, publicDataset{DatasetID: ds.DatasetID, Fields: fields})
		}
		public = append(public, entry)
	}

	proposed := *rq.tenant
	proposed.Resources = maps.Clone(rq.tenant.Resources)
	proposed.Resources["topics"] = maps.Clone(rq.tenant.Resources["topics"])
	if proposed.Resources["topics"] == nil {
		proposed.Resources["topics"] = map[string]*object{}
	}
	// 仅在副本中预演版本切换。沿用原主题的归属、授权和删除状态，
	// 让自动生成的结论服务与正式发布走相同的访问校验，不能用申请人冒充所有者。
	next := object{Code: topicCode}
	if existing := rq.tenant.Resources["topics"][topicCode]; existing != nil {
		next = *existing
	}
	next.CurrentVersion = &target.Version
	next.Versions = map[int]*version{target.Version: target}
	proposed.Resources["topics"][topicCode] = &next
	candidate := *rq
	candidate.tenant = &proposed
	if target.Manifest == nil {
		target.Manifest, err = buildReleaseManifest(&proposed, []reference{{"topics", topicCode, target.Version}})
		if err != nil {
			return nil, err
		}
	}
	const kind = "conclusion-services"
	cfg := serviceConfig{
		Name:           topic.Name + " · " + topicOutputLabel(kind),
		Description:    topic.Description,
		Topic:          topicCode,
		Version:        target.Version,
		ManagedByTopic: true,
		Sections:       public,
	}
	if current := rq.tenant.Resources[kind][topicCode]; current != nil && current.ManagedTopic != topicCode {
		return nil, issue(409, "TOPIC_OUTPUT_CODE_CONFLICT", "主题编码与已有"+topicOutputLabel(kind)+"重名，请使用其他主题编码", "/config/outputs")
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	if err := s.validate(&candidate, kind, raw); err != nil {
		return nil, err
	}
	return map[string]json.RawMessage{kind: raw}, nil
}

func topicOutputLabel(kind string) string {
	switch kind {
	case "rule-services":
		return "规则服务"
	case "conclusion-services":
		return "结论服务"
	default:
		return "数据服务"
	}
}

// Synchronize active conclusion service and retire any legacy managed rule/data outputs.
func applyTopicOutputs(t *tenantState, code string, release *version, outputs map[string]json.RawMessage) {
	for _, kind := range managedTopicOutputKinds {
		items := t.Resources[kind]
		service := items[code]
		raw, on := outputs[kind]
		if !on {
			if service != nil && service.ManagedTopic == code {
				service.CurrentVersion = nil
			}
			continue
		}
		if items == nil {
			items = map[string]*object{}
			t.Resources[kind] = items
		}
		if service == nil {
			service = &object{Code: code, ManagedTopic: code, Versions: map[int]*version{}}
			items[code] = service
		}
		if topic := t.Resources["topics"][code]; topic != nil {
			service.OwnerID = topic.OwnerID
		}
		if service.Versions[release.Version] == nil {
			service.Versions[release.Version] = &version{Version: release.Version, Config: raw, Manifest: release.Manifest, ChangeNote: release.ChangeNote, By: release.By, ByAccount: release.ByAccount, ByName: release.ByName, At: release.At}
		}
		service.CurrentVersion = &release.Version
		service.Config = service.Versions[release.Version].Config
		service.DraftRevision++
	}
}

func (s *Server) topicLegacyOutputs(rq *request, o *object) (any, int, error) {
	if !rq.admin() {
		return body{"items": []body{}}, 200, nil
	}
	result := []body{}
	for _, service := range rq.tenant.Resources["conclusion-services"] {
		if service.ManagedTopic != "" || rq.objectAccess(service) == "" {
			continue
		}
		matches := func(raw json.RawMessage) bool {
			cfg, err := configDecode[serviceConfig](raw)
			return err == nil && cfg.Topic == o.Code
		}
		if !matches(service.Config) && (service.CurrentVersion == nil || service.Versions[*service.CurrentVersion] == nil ||
			!matches(service.Versions[*service.CurrentVersion].Config)) {
			continue
		}
		result = append(result, body{"kind": "conclusion-services", "code": service.Code, "name": nameOf(service.Config)})
	}
	slices.SortFunc(result, func(a, b body) int {
		return cmp.Or(cmp.Compare(a["kind"].(string), b["kind"].(string)), cmp.Compare(a["code"].(string), b["code"].(string)))
	})
	return body{"items": result}, 200, nil
}

func topicOutputSubscribed(t *tenantState, kind, code string) bool {
	key := objectTypes[kind] + "/" + code
	for _, caller := range t.Callers {
		if caller == nil || caller.Status != "active" {
			continue
		}
		if _, subscribed := caller.Services[key]; subscribed {
			return true
		}
	}
	return false
}
