package platform

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
)

type topicOutputs struct {
	Rules        bool              `json:"rules"`
	Conclusions  bool              `json:"conclusions"`
	Data         bool              `json:"data,omitempty"` // Decodes historical topic snapshots.
	RuleSections []topicRuleOutput `json:"ruleSections,omitempty"`
}

type topicRuleOutput struct {
	SectionCode string   `json:"sectionCode"`
	RuleIDs     []string `json:"publicRuleIds"`
}

var topicOutputKinds = []string{"rule-services", "conclusion-services"}

// Include retired managed services in topic ownership and version maintenance.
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
	settings := topic.Outputs
	if !settings.Rules && !settings.Conclusions {
		return nil, nil
	}
	if rq.tenant.Status != "formal" && !rq.ownerMode {
		return nil, formalRequired()
	}
	rules := []ruleBinding{}
	public := []publicSection{}
	knownSections := map[string]section{}
	automaticRules := settings.Rules && len(settings.RuleSections) == 0
	verifiedResults := settings.Conclusions
	for _, unit := range topic.Sections {
		knownSections[unit.Code] = unit
		if !automaticRules && !verifiedResults {
			continue
		}
		v := unit.reference().snapshot(rq.tenant)
		if v == nil || v.RulePackage == nil || len(v.RulePackage.Scripts) == 0 {
			if verifiedResults {
				return nil, sectionError(badConfig("/config/outputs", "启用结论输出前，请为主题内每个单元发布带校验包的规则配置"), unit.Code, false)
			}
			continue
		}
		if automaticRules {
			ids := []string{}
			for _, script := range v.RulePackage.Scripts {
				ids = append(ids, script.RuleIDs...)
			}
			slices.Sort(ids)
			rules = append(rules, bindTopicRules(unit, slices.Compact(ids)))
		}
		if verifiedResults {
			entry := publicSection{Code: unit.Code, Datasets: []publicDataset{}}
			for _, script := range v.RulePackage.Scripts {
				entry.Datasets = append(entry.Datasets, publicDataset{DatasetID: script.DatasetID, Fields: script.FieldIDs})
			}
			public = append(public, entry)
		}
	}
	if automaticRules && len(rules) == 0 {
		return nil, badConfig("/config/outputs/rules", "启用规则输出前，请为至少一个主题单元发布带校验包的规则配置")
	}
	// Historical releases retain the explicitly selected sections and rule IDs.
	if settings.Rules && !automaticRules {
		seen := map[string]bool{}
		for _, selected := range settings.RuleSections {
			unit, exists := knownSections[selected.SectionCode]
			v := unit.reference().snapshot(rq.tenant)
			if !exists || seen[unit.Code] || len(selected.RuleIDs) == 0 || !packageCoversRules(v, selected.RuleIDs) {
				return nil, badConfig("/config/outputs/ruleSections", "规则输出须选择唯一的主题单元，公开规则须覆盖该单元校验包引用的规则")
			}
			seen[unit.Code] = true
			rules = append(rules, bindTopicRules(unit, selected.RuleIDs))
		}
	}
	// Validate the service snapshots against the proposed topic release before changing current pointers.
	proposed := *rq.tenant
	proposed.Resources = maps.Clone(rq.tenant.Resources)
	proposed.Resources["topics"] = maps.Clone(rq.tenant.Resources["topics"])
	if proposed.Resources["topics"] == nil {
		proposed.Resources["topics"] = map[string]*object{}
	}
	proposed.Resources["topics"][topicCode] = &object{Code: topicCode, CurrentVersion: &target.Version, Versions: map[int]*version{target.Version: target}}
	candidate := *rq
	candidate.tenant = &proposed
	if target.Manifest == nil {
		target.Manifest, err = buildReleaseManifest(&proposed, []reference{{"topics", topicCode, target.Version}})
		if err != nil {
			return nil, err
		}
	}
	outputs := map[string]json.RawMessage{}
	for _, kind := range topicOutputKinds {
		cfg := serviceConfig{Name: topic.Name + " · " + topicOutputLabel(kind), Description: topic.Description, Topic: topicCode, Version: target.Version, ManagedByTopic: true}
		switch kind {
		case "rule-services":
			if !settings.Rules {
				continue
			}
			cfg.Scenes = rules
		case "conclusion-services":
			if !settings.Conclusions {
				continue
			}
			cfg.Sections = public
			cfg.pinOutputSkills(kind)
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
		outputs[kind] = raw
	}
	return outputs, nil
}

func bindTopicRules(unit section, ids []string) ruleBinding {
	return ruleBinding{SectionCode: unit.Code, Scene: unit.Scene, Version: unit.Version, RuleConfiguration: unit.RuleConfiguration,
		FollowCurrent: unit.FollowCurrent, Public: ids}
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

// Synchronize active services and retire any managed data output without rewriting its history.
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
	topic, err := configDecode[topicConfig](o.Config)
	if err != nil {
		return nil, 0, err
	}
	units := map[reference]bool{}
	collect := func(cfg topicConfig) {
		for _, section := range cfg.Sections {
			ref := section.reference()
			ref.Version = 0
			units[ref] = true
		}
	}
	collect(topic)
	for _, v := range o.Versions {
		if cfg, err := configDecode[topicConfig](v.Config); err == nil {
			collect(cfg)
		}
	}
	result := []body{}
	for _, kind := range topicOutputKinds {
		for _, service := range rq.tenant.Resources[kind] {
			if service.ManagedTopic != "" || rq.objectAccess(service) == "" {
				continue
			}
			matches := func(raw json.RawMessage) bool {
				cfg, err := configDecode[serviceConfig](raw)
				if err != nil {
					return false
				}
				if kind != "rule-services" {
					return cfg.Topic == o.Code
				}
				return slices.ContainsFunc(cfg.Scenes, func(binding ruleBinding) bool {
					ref := binding.reference()
					ref.Version = 0
					return units[ref]
				})
			}
			if !matches(service.Config) && (service.CurrentVersion == nil || service.Versions[*service.CurrentVersion] == nil ||
				!matches(service.Versions[*service.CurrentVersion].Config)) {
				continue
			}
			result = append(result, body{"kind": kind, "code": service.Code, "name": nameOf(service.Config)})
		}
	}
	slices.SortFunc(result, func(a, b body) int {
		return cmp.Or(cmp.Compare(a["kind"].(string), b["kind"].(string)), cmp.Compare(a["code"].(string), b["code"].(string)))
	})
	return body{"items": result}, 200, nil
}

func packageCoversRules(v *version, ids []string) bool {
	return v != nil && v.RulePackage != nil && len(v.RulePackage.Scripts) > 0 &&
		!slices.ContainsFunc(v.RulePackage.Scripts, func(script publishedRuleScript) bool {
			return slices.ContainsFunc(script.RuleIDs, func(id string) bool { return !slices.Contains(ids, id) })
		})
}

func topicOutputSubscribed(t *tenantState, kind, code string) bool {
	key := objectTypes[kind] + "/" + code
	for _, caller := range t.Callers {
		if _, subscribed := caller.Services[key]; subscribed {
			return true
		}
	}
	return false
}
