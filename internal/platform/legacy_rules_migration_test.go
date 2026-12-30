package platform

import (
	"encoding/json"
	"testing"
	"time"

	"rulehub/internal/engine"
)

const legacyUnitConfig = `{"name":"门店销售","description":"说明","analysisMarkdown":"## 思路","tags":["销售"],
	"datasets":[{"datasetId":"d","sourceId":"s","tableId":"t","filter":{"fieldId":"f","operator":"eq","value":"华南"},"apiInputParams":[{"input":"/region","parameterIds":["p"]}]}],
	"unifiedParameterBindings":[{"parameterId":"p","bindings":[{"datasetId":"d","fieldId":"f","operator":"eq","transform":"auto"}]}],
	"agentLogicRules":[{"ruleId":"r1","instruction":"按门店汇总"}],"agentStyleRules":[{"ruleId":"r2"}],"ruleOptimization":{"summary":"x"}}`

// TestWithoutLegacyRules: 只清空规则，基本信息与数据集设置原样保留；没有旧规则或已是点选式时不改动。
func TestWithoutLegacyRules(t *testing.T) {
	out, changed, err := withoutLegacyRules(json.RawMessage(legacyUnitConfig))
	if err != nil || !changed {
		t.Fatalf("changed = %v, err = %v", changed, err)
	}
	var before, after map[string]json.RawMessage
	if json.Unmarshal([]byte(legacyUnitConfig), &before) != nil || json.Unmarshal(out, &after) != nil {
		t.Fatal("invalid config")
	}
	for _, key := range []string{"name", "description", "analysisMarkdown", "tags", "datasets", "unifiedParameterBindings"} {
		if jsonFingerprint(before[key]) != jsonFingerprint(after[key]) {
			t.Errorf("%s changed: %s", key, after[key])
		}
	}
	for _, key := range ruleFieldKeys {
		if _, ok := after[key]; ok {
			t.Errorf("%s was kept", key)
		}
	}
	if string(after["ruleMode"]) != `"structured"` || string(after["structuredRules"]) != "[]" {
		t.Errorf("rule mode = %s, rules = %s", after["ruleMode"], after["structuredRules"])
	}
	for _, raw := range []string{string(out), `{"name":"空单元","datasets":[],"agentLogicRules":[],"agentStyleRules":null}`} {
		if same, changed, err := withoutLegacyRules(json.RawMessage(raw)); err != nil || changed || string(same) != raw {
			t.Errorf("rewrote %s to %s (%v)", raw, same, err)
		}
	}
}

// TestClearLegacyRulesKeepsReleases: 清空草稿时备份原草稿并增加修订号，已发布版本不变，已删除的单元不处理。
func TestClearLegacyRulesKeepsReleases(t *testing.T) {
	current, gone := 3, time.Now()
	raw := json.RawMessage(legacyUnitConfig)
	unit := &object{Code: "unit", DraftRevision: 7, CurrentVersion: &current, Config: raw, Versions: map[int]*version{3: {Version: 3, Config: raw}}}
	deleted := &object{Code: "deleted", DraftRevision: 1, DeletedAt: &gone, Config: raw}
	tenant := newTenant("tenant", "租户", "active", "owner", nil)
	tenant.RulePolicy = 0
	tenant.Resources["scenes"] = map[string]*object{"unit": unit, "deleted": deleted}
	cleared, err := tenant.clearLegacyRules(time.Now())
	if err != nil || len(cleared) != 1 || cleared[0] != "unit" || tenant.RulePolicy != 1 {
		t.Fatalf("cleared = %v, policy = %d, err = %v", cleared, tenant.RulePolicy, err)
	}
	if unit.DraftRevision != 8 || *unit.CurrentVersion != 3 || string(unit.Versions[3].Config) != legacyUnitConfig {
		t.Errorf("release changed: revision %d, version %d", unit.DraftRevision, *unit.CurrentVersion)
	}
	if len(unit.DraftBackups) != 1 || string(unit.DraftBackups[0].Config) != legacyUnitConfig || unit.DraftBackups[0].DraftRevision != 7 || unit.DraftBackups[0].BaseVersion != 3 {
		t.Errorf("backup = %+v", unit.DraftBackups)
	}
	if string(deleted.Config) != legacyUnitConfig {
		t.Error("deleted unit was changed")
	}
	if cfg, err := engine.DecodeConfig(unit.Config); err != nil || !cfg.Structured() || len(cfg.Datasets) != 1 {
		t.Errorf("draft is not a structured unit: %v", err)
	}
	if again, err := tenant.clearLegacyRules(time.Now()); err != nil || len(again) != 0 || len(unit.DraftBackups) != 1 {
		t.Errorf("second pass cleared %v (%v)", again, err)
	}
}
