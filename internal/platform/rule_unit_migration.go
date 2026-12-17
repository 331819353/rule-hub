package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// legacyRuleConfigurations 是已取消的“规则配置”资源类型。规则现在直接保存在分析单元中，
// 该键只在迁移旧数据时读取，迁移完成后从租户状态中删除。
const legacyRuleConfigurations = "rule-configurations"

// removedRulePrefix 标记无法迁移的旧规则引用（规则配置或其分析单元已不存在）。
// 带此前缀的单元编码不会匹配任何分析单元，引用保持不可用，与迁移前的行为一致。
const removedRulePrefix = "removed-rule-configuration-"

// ruleFieldKeys 是规则配置在分析单元配置之上额外保存的字段。
var ruleFieldKeys = []string{"agentLogicRules", "agentStyleRules", "ruleOptimization"}

// legacyRuleBinding 读取旧规则配置中记录的分析单元绑定。
type legacyRuleBinding struct {
	Code          string `json:"analysisUnitCode"`
	Version       int    `json:"analysisUnitVersion"`
	FollowCurrent bool   `json:"analysisUnitFollowCurrent"`
}

// legacyRuleKey 定位旧规则配置的一个发布版本。
type legacyRuleKey struct {
	code    string
	version int
}

// ruleUnitMapping 记录旧规则配置迁移到分析单元后的去向：规则编码对应的单元编码，
// 以及每个规则发布版本对应的新单元版本。
type ruleUnitMapping struct {
	unitOf   map[string]string
	versions map[legacyRuleKey]int
}

// migrateRulesIntoUnits 把仍保存“规则配置”的租户迁移为由分析单元直接承载规则：
// 规则版本成为单元的新版本，主题、服务及其发布清单改为引用这些单元版本，
// 规则预览历史改记到分析单元名下。可重复执行：已迁移的租户不再含旧键，不会被选中。
func migrateRulesIntoUnits(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT state FROM rulehub_tenants
		WHERE coalesce(state->'resources', '{}'::jsonb) ? 'rule-configurations' FOR UPDATE`)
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
		mapping, err := mergeRuleConfigurationsIntoUnits(tenant)
		if err != nil {
			return err
		}
		if err := (store{}).save(ctx, tx, tenant); err != nil {
			return err
		}
		if err := moveRulePreviewHistory(ctx, tx, tenant.ID, mapping); err != nil {
			return err
		}
	}
	return nil
}

// moveRulePreviewHistory 把规则配置名下的效果预览历史改记到对应分析单元。
// 同一操作人在单元名下已有记录时保留单元记录；无法对应单元的旧记录删除。
func moveRulePreviewHistory(ctx context.Context, tx pgx.Tx, tenantID string, mapping ruleUnitMapping) error {
	for ruleCode, unitCode := range mapping.unitOf {
		if _, err := tx.Exec(ctx, `DELETE FROM rulehub_effect_preview_history r
			WHERE r.tenant_id=$1 AND r.kind='rule-configurations' AND r.object_code=$2 AND EXISTS (
				SELECT 1 FROM rulehub_effect_preview_history s
				WHERE s.tenant_id=r.tenant_id AND s.kind='scenes' AND s.object_code=$3 AND s.actor=r.actor)`,
			tenantID, ruleCode, unitCode); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE rulehub_effect_preview_history SET kind='scenes', object_code=$3
			WHERE tenant_id=$1 AND kind='rule-configurations' AND object_code=$2`, tenantID, ruleCode, unitCode); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, "DELETE FROM rulehub_effect_preview_history WHERE tenant_id=$1 AND kind='rule-configurations'", tenantID)
	return err
}

// mergeRuleConfigurationsIntoUnits 在内存中完成一个租户的迁移，便于测试。
//
//  1. 每个规则配置的发布版本按顺序追加为其分析单元的新版本，配置与计算包原样复制，
//     因此计算包摘要、主题编制计划和服务清单中的摘要保持有效；已删除规则的版本以停用状态保留。
//  2. 仍有效的规则配置：其当前版本成为分析单元的当前版本，规则草稿并入单元草稿。
//  3. 主题章节、规则服务绑定和所有发布清单改为引用新的分析单元版本。
//  4. 删除旧的规则配置资源。
func mergeRuleConfigurationsIntoUnits(t *tenantState) (ruleUnitMapping, error) {
	mapping := ruleUnitMapping{unitOf: map[string]string{}, versions: map[legacyRuleKey]int{}}
	rules := t.Resources[legacyRuleConfigurations]
	defer delete(t.Resources, legacyRuleConfigurations)
	if len(rules) == 0 {
		return mapping, nil
	}
	// 先按迁移前的状态解析每个规则版本的实际配置，避免追加的新单元版本影响“跟随当前版本”的解析。
	resolved := map[legacyRuleKey]json.RawMessage{}
	codes := slices.Sorted(maps.Keys(rules))
	for _, code := range codes {
		rule := rules[code]
		unitCode := cmp.Or(strings.TrimSpace(legacyBinding(rule.Config).Code), code)
		unit := t.Resources["scenes"][unitCode]
		if unit == nil {
			continue
		}
		mapping.unitOf[code] = unitCode
		for number, v := range rule.Versions {
			raw, err := resolveLegacyRuleConfig(unit, v.Config)
			if err != nil {
				return mapping, err
			}
			resolved[legacyRuleKey{code, number}] = raw
		}
	}
	for _, code := range codes {
		unitCode, ok := mapping.unitOf[code]
		if !ok {
			continue
		}
		rule, unit := rules[code], t.Resources["scenes"][unitCode]
		if unit.Versions == nil {
			unit.Versions = map[int]*version{}
		}
		for _, number := range slices.Sorted(maps.Keys(rule.Versions)) {
			next := 1
			for existing := range unit.Versions {
				next = max(next, existing+1)
			}
			migrated := *rule.Versions[number]
			migrated.Version = next
			migrated.Config = resolved[legacyRuleKey{code, number}]
			migrated.Retired = migrated.Retired || rule.DeletedAt != nil
			migrated.SourceDraftRevision = 0
			unit.Versions[next] = &migrated
			mapping.versions[legacyRuleKey{code, number}] = next
		}
		if rule.DeletedAt != nil || unit.DeletedAt != nil {
			continue
		}
		if rule.CurrentVersion != nil {
			if mapped, ok := mapping.versions[legacyRuleKey{code, *rule.CurrentVersion}]; ok {
				unit.CurrentVersion = &mapped
			}
		}
		draft, err := withLegacyRuleFields(unit.Config, rule.Config)
		if err != nil {
			return mapping, err
		}
		unit.Config = draft
		unit.DraftRevision++
	}
	// 记录主题与规则服务改写前的配置摘要，改写后同步更新发布清单中对应的摘要。
	oldDigests := map[reference]string{}
	for _, kind := range []string{"topics", "rule-services"} {
		for code, o := range t.Resources[kind] {
			for number, v := range o.Versions {
				oldDigests[reference{kind, code, number}] = jsonDigest(v.Config)
			}
		}
	}
	for kind, field := range map[string]string{"topics": "sections", "rule-services": "scenes"} {
		for _, o := range t.Resources[kind] {
			configs := []*json.RawMessage{&o.Config}
			for _, v := range o.Versions {
				configs = append(configs, &v.Config)
			}
			for _, raw := range configs {
				if err := mapping.rewriteBindings(raw, field); err != nil {
					return mapping, err
				}
			}
		}
	}
	for _, objects := range t.Resources {
		for _, o := range objects {
			for _, v := range o.Versions {
				if v.Manifest != nil {
					mapping.rewriteManifest(t, v.Manifest, oldDigests)
				}
			}
		}
	}
	return mapping, nil
}

// legacyBinding 读取旧规则配置的分析单元绑定。
func legacyBinding(raw json.RawMessage) legacyRuleBinding {
	var binding legacyRuleBinding
	_ = json.Unmarshal(raw, &binding)
	return binding
}

// resolveLegacyRuleConfig 还原旧规则版本运行时实际使用的配置：固定绑定的版本原样保存；
// 跟随单元当前版本的规则以当时的当前单元版本为底，叠加规则字段。
func resolveLegacyRuleConfig(unit *object, raw json.RawMessage) (json.RawMessage, error) {
	if !legacyBinding(raw).FollowCurrent || unit.CurrentVersion == nil || unit.Versions[*unit.CurrentVersion] == nil {
		return raw, nil
	}
	return withLegacyRuleFields(unit.Versions[*unit.CurrentVersion].Config, raw)
}

// withLegacyRuleFields 以分析单元配置为底，用规则配置中的规则字段替换单元中的同名字段。
func withLegacyRuleFields(unit, rules json.RawMessage) (json.RawMessage, error) {
	cfg, err := configDecode[map[string]json.RawMessage](unit)
	if err != nil {
		return nil, err
	}
	ruleFields, err := configDecode[map[string]json.RawMessage](rules)
	if err != nil {
		return nil, err
	}
	for _, key := range ruleFieldKeys {
		delete(cfg, key)
		if value := ruleFields[key]; value != nil {
			cfg[key] = value
		}
	}
	return json.Marshal(cfg)
}

// unitRef 把一个旧规则引用（编码与版本，0 表示当前版本）换成分析单元引用。
// 无法对应时返回带 removedRulePrefix 的编码，引用保持不可用。
func (m ruleUnitMapping) unitRef(code string, number int) (string, int) {
	unitCode, ok := m.unitOf[code]
	if !ok {
		return removedRulePrefix + code, number
	}
	if number == 0 {
		return unitCode, 0
	}
	mapped, ok := m.versions[legacyRuleKey{code, number}]
	if !ok {
		return removedRulePrefix + code, number
	}
	return unitCode, mapped
}

// rewriteBindings 改写主题章节或规则服务绑定：显式的规则配置引用与服务端自动绑定的规则
// 都改为引用分析单元版本；自动绑定原本固定执行某个规则版本，改写后同样固定该版本。
func (m ruleUnitMapping) rewriteBindings(raw *json.RawMessage, field string) error {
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
		var explicit bool
		_ = json.Unmarshal(binding["ruleConfiguration"], &explicit)
		var bound struct {
			Code    string `json:"code"`
			Version int    `json:"version"`
		}
		_ = json.Unmarshal(binding["boundRule"], &bound)
		switch {
		case bound.Code != "":
			code, number = m.unitRef(bound.Code, bound.Version)
			delete(binding, "followCurrent")
		case explicit:
			code, number = m.unitRef(code, number)
		default:
			continue
		}
		delete(binding, "ruleConfiguration")
		delete(binding, "boundRule")
		binding["sceneCode"], _ = json.Marshal(code)
		binding["sceneVersion"], _ = json.Marshal(number)
		changed = true
	}
	if !changed {
		return nil
	}
	if cfg[field], err = json.Marshal(bindings); err != nil {
		return err
	}
	*raw, err = json.Marshal(cfg)
	return err
}

// rewriteManifest 把发布清单中的规则配置依赖换成对应的分析单元版本，并同步改写过的
// 主题、规则服务配置摘要。迁移后的单元版本与原规则版本内容相同，摘要保持一致。
func (m ruleUnitMapping) rewriteManifest(t *tenantState, manifest *releaseManifest, oldDigests map[reference]string) {
	current := map[string]int{}
	for key, number := range manifest.Current {
		// 跟随当前版本的规则引用：键换成单元，版本换成发布时实际执行的单元版本。
		if code, ok := strings.CutPrefix(key, legacyRuleConfigurations+"/"); ok {
			unitCode, mapped := m.unitRef(code, number)
			current["scenes/"+unitCode] = mapped
			continue
		}
		if _, overridden := current[key]; !overridden {
			current[key] = number
		}
	}
	manifest.Current = current
	for i := range manifest.Dependencies {
		dep := &manifest.Dependencies[i]
		switch dep.Kind {
		case legacyRuleConfigurations:
			dep.Kind = "scenes"
			dep.Code, dep.Version = m.unitRef(dep.Code, dep.Version)
		case "topics", "rule-services":
			if old, ok := oldDigests[dep.reference]; ok && old == dep.ConfigDigest {
				if o := t.Resources[dep.Kind][dep.Code]; o != nil && o.Versions[dep.Version] != nil {
					dep.ConfigDigest = jsonDigest(o.Versions[dep.Version].Config)
				}
			}
		}
	}
}
