package platform

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"rulehub/internal/engine"
)

// legacyPreviewKind 是清空旧规则前生成的单元预览在预览历史表中的类别。草稿的效果预览不再读取它们，
// 只用于展示早期没有单独保存结论的已发布版本（见 versionConclusion）。
const legacyPreviewKind = "scenes-legacy"

// migrateLegacyRules 把仍使用自然语言规则的分析单元草稿改为新的规则配置：只保留基本信息与数据集设置，
// 规则、样式与润色结果清空，由作者重新点选。每个租户只处理一次；已发布的版本、链路与发行版不受影响。
func migrateLegacyRules(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT state FROM rulehub_tenants WHERE NOT (state ? 'rulePolicy') FOR UPDATE`)
	if err != nil {
		return err
	}
	tenants, err := pgx.CollectRows(rows, pgx.RowTo[tenantState])
	if err != nil {
		return err
	}
	for i := range tenants {
		tenant := &tenants[i]
		cleared, err := tenant.clearLegacyRules(time.Now().UTC())
		if err != nil {
			return err
		}
		if err := (store{}).save(ctx, tx, tenant); err != nil {
			return err
		}
		// 旧规则的预览移出草稿，避免打开页面时仍显示清空前的结论。
		if _, err := tx.Exec(ctx, `UPDATE rulehub_effect_preview_history SET kind=$3
			WHERE tenant_id=$1 AND kind='scenes' AND object_code=ANY($2)`, tenant.ID, cleared, legacyPreviewKind); err != nil {
			return err
		}
	}
	return nil
}

// clearLegacyRules 清空一个租户中各分析单元草稿的旧规则，返回处理过的单元编码。
// 清空前的草稿存入草稿备份，可在「版本」窗口下载；已删除的单元不处理。
func (t *tenantState) clearLegacyRules(at time.Time) ([]string, error) {
	cleared := []string{}
	for code, o := range t.Resources["scenes"] {
		if o.DeletedAt != nil {
			continue
		}
		config, changed, err := withoutLegacyRules(o.Config)
		if err != nil {
			return nil, err
		}
		if !changed {
			continue
		}
		base := 0
		if o.CurrentVersion != nil {
			base = *o.CurrentVersion
		}
		o.DraftBackups = append(o.DraftBackups, draftBackup{ID: "draft_" + randomToken(), DraftRevision: o.DraftRevision,
			BaseVersion: base, CreatedAt: at, Config: o.Config})
		o.Config = config
		o.DraftRevision++
		cleared = append(cleared, code)
	}
	t.RulePolicy = 1
	return cleared, nil
}

// withoutLegacyRules 去掉配置中的自然语言规则、样式规则与润色结果，并改为点选式配置；其余字段原样保留。
// 已是点选式配置，或本来就没有旧规则时不改动，changed 为 false。
// 迁移旧草稿、把历史版本恢复为草稿以及切换版本时都经过这里，因此旧规则不会再回到草稿中。
func withoutLegacyRules(raw json.RawMessage) (config json.RawMessage, changed bool, err error) {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil {
		return raw, false, err
	}
	var mode string
	if value, ok := document["ruleMode"]; ok {
		if err := json.Unmarshal(value, &mode); err != nil {
			return raw, false, err
		}
	}
	if mode == engine.RuleModeStructured {
		return raw, false, nil
	}
	for _, key := range ruleFieldKeys {
		switch string(document[key]) {
		case "", "null", "[]":
		default:
			changed = true
		}
		delete(document, key)
	}
	if !changed {
		return raw, false, nil
	}
	document["ruleMode"], _ = json.Marshal(engine.RuleModeStructured)
	document["structuredRules"] = json.RawMessage("[]")
	config, err = json.Marshal(document)
	return config, true, err
}
