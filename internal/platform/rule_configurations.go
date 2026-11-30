package platform

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"

	"github.com/jackc/pgx/v5"
)

const ruleConfigurations = "rule-configurations"

type analysisUnitBinding struct {
	Code          string `json:"analysisUnitCode"`
	Version       int    `json:"analysisUnitVersion"`
	FollowCurrent bool   `json:"analysisUnitFollowCurrent"`
}

func ruleUnitBinding(raw json.RawMessage) analysisUnitBinding {
	var binding analysisUnitBinding
	_ = json.Unmarshal(raw, &binding)
	return binding
}

func unitReference(raw json.RawMessage) reference {
	binding := ruleUnitBinding(raw)
	if binding.FollowCurrent {
		binding.Version = 0
	}
	return reference{"scenes", binding.Code, binding.Version}
}

func mergeRuleConfiguration(code string, number int, unit, rules json.RawMessage) (json.RawMessage, error) {
	cfg, err := configDecode[map[string]json.RawMessage](unit)
	if err != nil {
		return nil, err
	}
	ruleFields, err := configDecode[map[string]json.RawMessage](rules)
	if err != nil {
		return nil, err
	}
	for _, key := range []string{"agentLogicRules", "agentStyleRules", "ruleOptimization"} {
		delete(cfg, key)
		if value := ruleFields[key]; value != nil {
			cfg[key] = value
		}
	}
	cfg["analysisUnitCode"], _ = json.Marshal(code)
	cfg["analysisUnitVersion"], _ = json.Marshal(number)
	delete(cfg, "analysisUnitFollowCurrent")
	if ruleUnitBinding(rules).FollowCurrent {
		cfg["analysisUnitFollowCurrent"] = json.RawMessage("true")
	}
	return json.Marshal(cfg)
}

func effectiveRuleConfig(t *tenantState, raw json.RawMessage) (json.RawMessage, error) {
	binding := ruleUnitBinding(raw)
	if !binding.FollowCurrent {
		return raw, nil
	}
	unit := (reference{"scenes", binding.Code, 0}).storedSnapshot(t)
	if unit == nil {
		return nil, badConfig("/config/analysisUnitVersion", "分析单元没有可用的当前发布版本")
	}
	if unit.Version == binding.Version {
		return raw, nil
	}
	return mergeRuleConfiguration(binding.Code, unit.Version, unit.Config, raw)
}

func ruleConfigurationAccess(rq *request, code string) string {
	unit := rq.tenant.Resources["scenes"][code]
	if rq.tenant.Resources[ruleConfigurations][code] != nil && rq.tenant.Resources[ruleConfigurations][code].DeletedAt != nil {
		return ""
	}
	return rq.objectAccess(unit)
}

func (s *Server) prepareRuleConfiguration(rq *request, code string, raw json.RawMessage) (json.RawMessage, error) {
	unit := rq.tenant.Resources["scenes"][code]
	if ruleConfigurationAccess(rq, code) != "edit" {
		return nil, denied()
	}
	binding := ruleUnitBinding(raw)
	if (binding.Code != "" && binding.Code != code) || binding.Version < 0 {
		return nil, invalid("请选择所属分析单元的发布版本", "/config/analysisUnitVersion")
	}
	number, base := binding.Version, unit.Config
	if (number == 0 || binding.FollowCurrent) && unit.CurrentVersion != nil {
		number = *unit.CurrentVersion
	}
	if binding.FollowCurrent && unit.CurrentVersion == nil {
		return nil, badConfig("/config/analysisUnitVersion", "分析单元没有可用的当前发布版本")
	}
	if number > 0 {
		v := snapshot(rq.tenant, "scenes", code, number)
		if v == nil {
			return nil, badConfig("/config/analysisUnitVersion", "请选择可用的分析单元发布版本")
		}
		base = v.Config
	}
	if !s.editableConfig(rq, "scenes", base) {
		return nil, denied()
	}
	return mergeRuleConfiguration(code, number, base, raw)
}

func (s *Server) ruleConfigurationResource(rq *request, code string, parts []string) (*object, error) {
	access := ruleConfigurationAccess(rq, code)
	if access == "" {
		return nil, missing()
	}
	if o := rq.tenant.Resources[ruleConfigurations][code]; o != nil {
		// Rule drafts and releases inherit access from their analysis unit.
		o.Grants = rq.tenant.Resources["scenes"][code].Grants
		o.OwnerID = rq.tenant.Resources["scenes"][code].OwnerID
		return o, nil
	}
	method := rq.r.Method
	view := method == http.MethodGet && (len(parts) == 2 || (len(parts) == 3 && parts[2] == "versions"))
	save := access == "edit" && method == http.MethodPut && len(parts) == 3 && parts[2] == "draft"
	plan := access == "edit" && method == http.MethodPost && len(parts) == 3 && parts[2] == "execution-plan"
	if !view && !save && !plan {
		return nil, missing()
	}
	unit := rq.tenant.Resources["scenes"][code]
	base, number := unit.Config, 0
	if unit.CurrentVersion != nil {
		number = *unit.CurrentVersion
		base = unit.Versions[number].Config
	}
	cfg, err := mergeRuleConfiguration(code, number, base, json.RawMessage("{}"))
	if err != nil {
		return nil, err
	}
	return &object{Code: code, OwnerID: unit.OwnerID, Config: cfg, Grants: unit.Grants, Versions: map[int]*version{}, Publications: map[string]publication{}}, nil
}

// Older versions held the unit and rules in one snapshot. Split their pointers
// while preserving the existing release numbers and the meaning of topic and service bindings.
func migrateRuleConfigurations(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT state FROM rulehub_tenants
		WHERE NOT (coalesce(state->'resources', '{}'::jsonb) ? 'rule-configurations') FOR UPDATE`)
	if err != nil {
		return err
	}
	tenants, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (tenantState, error) {
		var tenant tenantState
		err := row.Scan(&tenant)
		return tenant, err
	})
	if err != nil {
		return err
	}
	for i := range tenants {
		tenant := &tenants[i]
		if err := splitRuleConfigurations(tenant); err != nil {
			return err
		}
		if err := (store{}).save(ctx, tx, tenant); err != nil {
			return err
		}
	}
	return nil
}

func splitRuleConfigurations(tenant *tenantState) error {
	if tenant.Resources == nil {
		tenant.Resources = make(map[string]map[string]*object)
	}
	if _, done := tenant.Resources[ruleConfigurations]; done {
		return nil
	}
	rules := make(map[string]*object)
	for code, unit := range tenant.Resources["scenes"] {
		if unit.DeletedAt != nil {
			continue
		}
		cloned := *unit
		cloned.Grants = maps.Clone(unit.Grants)
		cloned.Versions = make(map[int]*version, len(unit.Versions))
		cloned.Publications = map[string]publication{}
		bound := 0
		base := unit.Config
		if unit.CurrentVersion != nil && unit.Versions[*unit.CurrentVersion] != nil {
			bound = *unit.CurrentVersion
			base = unit.Versions[bound].Config
		}
		var err error
		cloned.Config, err = mergeRuleConfiguration(code, bound, base, unit.Config)
		if err != nil {
			return err
		}
		for number, original := range unit.Versions {
			v := *original
			v.Config, err = mergeRuleConfiguration(code, number, v.Config, v.Config)
			if err != nil {
				return err
			}
			cloned.Versions[number] = &v
		}
		rules[code] = &cloned
	}
	for kind, field := range map[string]string{"topics": "sections", "rule-services": "scenes"} {
		for _, item := range tenant.Resources[kind] {
			configs := []*json.RawMessage{&item.Config}
			for _, v := range item.Versions {
				configs = append(configs, &v.Config)
			}
			for _, raw := range configs {
				if err := migrateRuleReferences(raw, field, rules); err != nil {
					return err
				}
			}
		}
	}
	tenant.Resources[ruleConfigurations] = rules
	return nil
}

func migrateRuleReferences(raw *json.RawMessage, field string, rules map[string]*object) error {
	cfg, err := configDecode[map[string]json.RawMessage](*raw)
	if err != nil || len(cfg[field]) == 0 {
		return err
	}
	var bindings []map[string]json.RawMessage
	if err := json.Unmarshal(cfg[field], &bindings); err != nil {
		return err
	}
	changed := false
	for _, binding := range bindings {
		var code string
		var number int
		_ = json.Unmarshal(binding["sceneCode"], &code)
		_ = json.Unmarshal(binding["sceneVersion"], &number)
		rule := rules[code]
		if rule != nil && ((number == 0 && rule.CurrentVersion != nil) || rule.Versions[number] != nil) {
			binding["ruleConfiguration"] = json.RawMessage("true")
			changed = true
		}
	}
	if changed {
		cfg[field], err = json.Marshal(bindings)
		if err == nil {
			*raw, err = json.Marshal(cfg)
		}
	}
	return err
}
