package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
)

const ruleConfigurations = "rule-configurations"

type analysisUnitBinding struct {
	Code          string `json:"analysisUnitCode"`
	Version       int    `json:"analysisUnitVersion"`
	FollowCurrent bool   `json:"analysisUnitFollowCurrent"`
	UseDraft      bool   `json:"analysisUnitUseDraft"`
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

// mergeRuleConfiguration takes the complete ordered dataset list from the unit.
// Only the rule fields, optional independent ruleName/ruleDescription, and binding policy belong to the rule configuration.
func mergeRuleConfiguration(code string, number int, unit, rules json.RawMessage) (json.RawMessage, error) {
	cfg, err := configDecode[map[string]json.RawMessage](unit)
	if err != nil {
		return nil, err
	}
	ruleFields, err := configDecode[map[string]json.RawMessage](rules)
	if err != nil {
		return nil, err
	}
	for _, key := range []string{"agentLogicRules", "agentStyleRules", "ruleOptimization", "ruleName", "ruleDescription"} {
		delete(cfg, key)
		if value := ruleFields[key]; value != nil {
			cfg[key] = value
		}
	}
	var customMeta struct {
		RuleName        string `json:"ruleName"`
		RuleDescription string `json:"ruleDescription"`
	}
	_ = json.Unmarshal(rules, &customMeta)
	if strings.TrimSpace(customMeta.RuleName) != "" {
		cfg["name"], _ = json.Marshal(strings.TrimSpace(customMeta.RuleName))
	}
	if strings.TrimSpace(customMeta.RuleDescription) != "" {
		cfg["description"], _ = json.Marshal(strings.TrimSpace(customMeta.RuleDescription))
	}
	cfg["analysisUnitCode"], _ = json.Marshal(code)
	cfg["analysisUnitVersion"], _ = json.Marshal(number)
	delete(cfg, "analysisUnitFollowCurrent")
	delete(cfg, "analysisUnitUseDraft")
	if number == 0 {
		cfg["analysisUnitUseDraft"] = json.RawMessage("true")
	} else if ruleUnitBinding(rules).FollowCurrent {
		cfg["analysisUnitFollowCurrent"] = json.RawMessage("true")
	}
	return json.Marshal(cfg)
}

// effectiveRuleConfig resolves the unit for a stored rule. Older unbound drafts
// also have version zero and must pick up later edits to the saved unit draft.
func effectiveRuleConfig(t *tenantState, raw json.RawMessage) (json.RawMessage, error) {
	binding := ruleUnitBinding(raw)
	if !binding.FollowCurrent {
		if binding.Code != "" && binding.Version == 0 {
			unit := t.Resources["scenes"][binding.Code]
			if unit == nil || unit.DeletedAt != nil {
				return nil, missing()
			}
			return mergeRuleConfiguration(binding.Code, 0, unit.Config, raw)
		}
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

// previewRuleConfig resolves a rule configuration for polishing and previews.
// Whatever unit version the rules are bound to, a preview runs on the analysis
// unit's latest saved draft (design, datasets, filters and parameters), so an
// edit to the unit shows in the next preview without publishing it and
// rebinding the rules first. Releases keep pinning the bound version through
// ruleReleaseConfig; only previews follow the draft.
func previewRuleConfig(t *tenantState, code string, raw json.RawMessage) (json.RawMessage, error) {
	unitCode := cmp.Or(ruleUnitBinding(raw).Code, code)
	unit := t.Resources["scenes"][unitCode]
	if unit == nil || unit.DeletedAt != nil {
		return nil, missing()
	}
	return mergeRuleConfiguration(unitCode, 0, unit.Config, raw)
}

func ruleConfigurationUnitCode(t *tenantState, code string) string {
	if t != nil {
		if o := t.Resources[ruleConfigurations][code]; o != nil {
			if bound := strings.TrimSpace(ruleUnitBinding(o.Config).Code); bound != "" {
				return bound
			}
		}
	}
	return code
}

// occupiedRuleUnits 同时保留草稿和当前发布版本占用的分析单元。改绑草稿时，
// 旧单元仍在使用已发布的规则，直到新绑定发布才释放。历史版本不占用名额。
func occupiedRuleUnits(o *object) (draft, published string) {
	draft = cmp.Or(strings.TrimSpace(ruleUnitBinding(o.Config).Code), o.Code)
	if o.CurrentVersion != nil {
		if v := o.Versions[*o.CurrentVersion]; v != nil && !v.Retired {
			published = cmp.Or(strings.TrimSpace(ruleUnitBinding(v.Config).Code), o.Code)
		}
	}
	return draft, published
}

// checkRuleUnitAvailable 在租户写事务内按真实单元编码检查唯一性。允许更新同一配置
// 的内容或版本，停用仍保留绑定，删除后才允许其他配置占用。
func checkRuleUnitAvailable(t *tenantState, code, unitCode string) error {
	for otherCode, other := range t.Resources[ruleConfigurations] {
		if otherCode == code || other.DeletedAt != nil {
			continue
		}
		draft, published := occupiedRuleUnits(other)
		if draft == unitCode || published == unitCode {
			return issue(http.StatusConflict, "ANALYSIS_UNIT_ALREADY_BOUND", "该分析单元已有规则配置，请直接编辑已有配置或选择其他分析单元。", "/config/analysisUnitCode")
		}
	}
	return nil
}

func ruleConfigurationAccess(rq *request, code string) string {
	if o := rq.tenant.Resources[ruleConfigurations][code]; o != nil && o.DeletedAt != nil {
		return ""
	}
	unitCode := ruleConfigurationUnitCode(rq.tenant, code)
	unit := rq.tenant.Resources["scenes"][unitCode]
	if unit == nil || unit.DeletedAt != nil {
		if o := rq.tenant.Resources[ruleConfigurations][code]; o != nil {
			return rq.objectAccess(o)
		}
		return ""
	}
	return rq.objectAccess(unit)
}

// prepareRuleConfiguration resolves the selected source again on save. Explicit
// draft selection works even after a release, while older callers that omit a
// binding still get the current release when one exists.
func (s *Server) prepareRuleConfiguration(rq *request, code string, raw json.RawMessage) (json.RawMessage, error) {
	binding := ruleUnitBinding(raw)
	unitCode := cmp.Or(strings.TrimSpace(binding.Code), ruleConfigurationUnitCode(rq.tenant, code))
	unit := rq.tenant.Resources["scenes"][unitCode]
	if unit == nil || unit.DeletedAt != nil {
		return nil, invalid("请选择可用的分析单元", "/config/analysisUnitCode")
	}
	if rq.objectAccess(unit) != "edit" {
		return nil, denied()
	}
	if err := checkRuleUnitAvailable(rq.tenant, code, unitCode); err != nil {
		return nil, err
	}
	if binding.Version < 0 {
		return nil, invalid("请选择所属分析单元的发布版本", "/config/analysisUnitVersion")
	}
	number, base := binding.Version, unit.Config
	// A client can switch a round-tripped draft to a release by setting the
	// existing version or follow field. The merge normalizes the resulting policy.
	if (binding.FollowCurrent || (number == 0 && !binding.UseDraft)) && unit.CurrentVersion != nil {
		number = *unit.CurrentVersion
	}
	if binding.FollowCurrent && unit.CurrentVersion == nil {
		return nil, badConfig("/config/analysisUnitVersion", "分析单元没有可用的当前发布版本")
	}
	if number > 0 {
		v := snapshot(rq.tenant, "scenes", unitCode, number)
		if v == nil {
			return nil, badConfig("/config/analysisUnitVersion", "请选择可用的分析单元发布版本")
		}
		base = v.Config
	}
	if !s.editableConfig(rq, "scenes", base) {
		return nil, denied()
	}
	return mergeRuleConfiguration(unitCode, number, base, raw)
}

// publishedUnitDraft checks the revision that produced the unit release. Before
// releases stored it explicitly, the successful publish request fingerprint
// recorded the revision, previous version pointer and change note.
func publishedUnitDraft(unit *object, release *version) bool {
	if unit == nil || unit.DeletedAt != nil || unit.DraftRevision <= 0 || release == nil || release.Retired {
		return false
	}
	if release.SourceDraftRevision != 0 {
		return release.SourceDraftRevision == unit.DraftRevision
	}
	for _, receipt := range unit.Publications {
		if receipt.Version != release.Version {
			continue
		}
		if receipt.Fingerprint == publicationFingerprint(unit.DraftRevision, nil, release.ChangeNote, nil) {
			return true
		}
		// A release after a version switch can have any earlier release as its predecessor.
		for previous := range unit.Versions {
			if previous < release.Version && receipt.Fingerprint == publicationFingerprint(unit.DraftRevision, &previous, release.ChangeNote, nil) {
				return true
			}
		}
	}
	return false
}

// ruleReleaseConfig resolves the rule against a usable published unit. A live
// draft must have published its current revision, and its rule release then pins
// that immutable snapshot. Explicit version and follow-current choices keep their policies.
func ruleReleaseConfig(t *tenantState, raw json.RawMessage) (json.RawMessage, error) {
	binding := ruleUnitBinding(raw)
	release := unitReference(raw).storedSnapshot(t)
	if binding.Version == 0 && !binding.FollowCurrent {
		unit := t.Resources["scenes"][binding.Code]
		if unit == nil || unit.DeletedAt != nil {
			return nil, badConfig("/config/analysisUnitVersion", "引用的分析单元不可用")
		}
		if !publishedUnitDraft(unit, release) {
			p := badConfig("/config/analysisUnitVersion", fmt.Sprintf("请先发布分析单元「%s」的草稿修订 %d，再发布规则。", nameOf(unit.Config), unit.DraftRevision))
			p.Details = body{"reason": "ANALYSIS_UNIT_DRAFT_UNPUBLISHED", "analysisUnitCode": binding.Code, "analysisUnitDraftRevision": unit.DraftRevision}
			return nil, p
		}
		return mergeRuleConfiguration(binding.Code, release.Version, release.Config, raw)
	}
	if release == nil {
		return nil, badConfig("/config/analysisUnitVersion", "规则配置须绑定可用的分析单元发布版本")
	}
	return effectiveRuleConfig(t, raw)
}

// ruleConfigurationResource opens an existing rule binding unchanged. A new
// form starts with the saved unit draft, using its release directly when that
// revision is published or when the caller can only work with the released data.
func (s *Server) ruleConfigurationResource(rq *request, code string, parts []string) (*object, error) {
	access := ruleConfigurationAccess(rq, code)
	if access == "" {
		return nil, missing()
	}
	if o := rq.tenant.Resources[ruleConfigurations][code]; o != nil {
		unitCode := ruleConfigurationUnitCode(rq.tenant, code)
		if unit := rq.tenant.Resources["scenes"][unitCode]; unit != nil {
			o.Grants = unit.Grants
			if o.OwnerID == "" || code == unitCode {
				o.OwnerID = unit.OwnerID
			}
		}
		return o, nil
	}
	method := rq.r.Method
	view := method == http.MethodGet && (len(parts) == 2 || (len(parts) == 3 && parts[2] == "versions"))
	save := access == "edit" && method == http.MethodPut && len(parts) == 3 && parts[2] == "draft"
	if !view && !save {
		return nil, missing()
	}
	unit := rq.tenant.Resources["scenes"][code]
	base, number := unit.Config, 0
	if unit.CurrentVersion != nil {
		release := unit.Versions[*unit.CurrentVersion]
		if release != nil && (publishedUnitDraft(unit, release) || !s.editableConfig(rq, "scenes", base)) {
			base, number = release.Config, release.Version
		}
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
