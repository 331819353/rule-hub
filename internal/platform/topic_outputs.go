package platform

import (
	"cmp"
	"encoding/json"
	"slices"
)

type topicOutputs struct {
	// Rules, Data and RuleSections are kept only for backwards-compatible JSONB
	// decoding of historical topic snapshots; new releases only publish conclusions.
	Rules       bool `json:"rules,omitempty"`
	Conclusions bool `json:"conclusions"`
	// Types 是结论接口开放的输出类型（conclusion、data、chart），见 topic_result_types.go。
	Types        []string          `json:"types,omitempty"`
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
