package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"rulehub/internal/engine"
	"time"

	"github.com/jackc/pgx/v5"
)

// previewHistoryLimit 是每个对象保留的预览结论份数。
const previewHistoryLimit = 20

type previewHistoryMeta struct {
	DraftRevision int               `json:"draftRevision,omitempty"`
	UseDrafts     *bool             `json:"useDrafts,omitempty"`
	Params        map[string]any    `json:"params,omitempty"`
	TableScopes   map[string]string `json:"tableScopes,omitempty"`
	// ChainDigest 是生成预览时影响算子链路的配置摘要，发布时据此判断预览是否仍然有效。
	ChainDigest string `json:"chainDigest,omitempty"`
	// RuleState 是各规则与数据集的摘要，下次编排据此沿用没有变化的部分（见 unit_incremental.go）。
	RuleState *ruleState `json:"ruleState,omitempty"`
}

type previewHistoryRecord struct {
	GrantScope  string
	Result      body
	Meta        previewHistoryMeta
	GeneratedAt time.Time
}

func (s *Server) collectEffectTableScopes(rq *request, samples []effectSample) map[string]string {
	scopes := make(map[string]string, len(samples))
	grants := rq.userDataGrants()
	for _, sample := range samples {
		id := sample.table.ID
		if id == "" {
			continue
		}
		if sample.sourceScope != "" {
			scopes[id] = sample.sourceScope
			continue
		}
		if binding, found := s.resolveTable(rq.tenant, id); found {
			scopes[id] = sourceEffectScope(rq, binding, grants[id])
		}
	}
	return scopes
}

func (s *Server) verifyPreviewTableScopes(rq *request, grantScope string, scopes map[string]string) bool {
	grants := rq.userDataGrants()
	if len(scopes) == 0 {
		return grantScope == "" || s.dataGrantScope(rq.tenant, grants) == grantScope
	}
	for tableID, expected := range scopes {
		binding, found := s.resolveTable(rq.tenant, tableID)
		access, granted := grants[tableID]
		if !found || binding.Disabled || !granted || access.Revoked {
			return false
		}
		if sourceEffectScope(rq, binding, access) != expected {
			return false
		}
	}
	return true
}

func (s *Server) saveEffectPreviewHistory(ctx context.Context, tenantID, kind, code, actor, grantScope string, result body, meta previewHistoryMeta, generatedAt time.Time) {
	if s.store.db == nil || tenantID == "" || kind == "" || code == "" || actor == "" || result == nil {
		return
	}
	if ctx.Err() != nil {
		return
	}
	resultJSON, err := json.Marshal(result)
	if err != nil {
		return
	}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return
	}
	writeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, err = s.store.db.Exec(writeCtx, `
		INSERT INTO rulehub_effect_preview_history
			(tenant_id, kind, object_code, actor, grant_scope, config_digest, params_digest, result, meta, generated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (tenant_id, kind, object_code, config_digest, params_digest, grant_scope)
		DO UPDATE SET
			actor = EXCLUDED.actor,
			result = EXCLUDED.result,
			meta = EXCLUDED.meta,
			generated_at = EXCLUDED.generated_at`,
		tenantID, kind, code, actor, grantScope, meta.configDigest(), jsonFingerprint(meta.Params), resultJSON, metaJSON, generatedAt.UTC())
	if err == nil {
		// 配置每次修改都会产生新的记录，只保留最近的若干份。
		_, err = s.store.db.Exec(writeCtx, `
			DELETE FROM rulehub_effect_preview_history
			WHERE tenant_id=$1 AND kind=$2 AND object_code=$3 AND (config_digest, params_digest, grant_scope) IN (
				SELECT config_digest, params_digest, grant_scope FROM rulehub_effect_preview_history
				WHERE tenant_id=$1 AND kind=$2 AND object_code=$3
				ORDER BY generated_at DESC OFFSET $4)`, tenantID, kind, code, previewHistoryLimit)
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn("failed to persist effect preview history", "kind", kind, "code", code, "error", err)
	}
}

// configDigest 标识生成预览时的配置：单元用影响链路的配置摘要，主题用草稿修订号与是否采用单元草稿。
func (meta previewHistoryMeta) configDigest() string {
	if meta.ChainDigest != "" {
		return meta.ChainDigest
	}
	return fmt.Sprintf("r%d/%t", meta.DraftRevision, meta.UseDrafts != nil && *meta.UseDrafts)
}

// loadEffectPreviewHistory 读取一个对象的预览结论。协作者共用这些记录：先取与 config 相同的配置所生成的，
// 其次取当前操作人自己的，再取最近的；每条都须通过当前操作人的数据授权核对。config 为空时不区分配置。
func (s *Server) loadEffectPreviewHistory(ctx context.Context, rq *request, kind, code string, config json.RawMessage) (previewHistoryRecord, bool, error) {
	if s.store.db == nil || rq.tenant == nil || code == "" || rq.account.user == "" {
		return previewHistoryRecord{}, false, nil
	}
	digest := ""
	if len(config) > 0 && kind == "scenes" {
		digest = chainDigest(config)
	}
	return s.pickPreviewHistory(ctx, rq, kind, code, digest)
}

// pickPreviewHistory 按 loadEffectPreviewHistory 的顺序，返回第一条当前操作人有权查看的记录。
// 结论可能很大，因此先凭摘要信息核对授权，确定后才读取正文。
func (s *Server) pickPreviewHistory(ctx context.Context, rq *request, kind, code, digest string) (previewHistoryRecord, bool, error) {
	none := previewHistoryRecord{}
	rows, err := s.store.db.Query(ctx, `
		SELECT actor, grant_scope, config_digest, params_digest, meta, generated_at
		FROM rulehub_effect_preview_history
		WHERE tenant_id=$1 AND kind=$2 AND object_code=$3
		ORDER BY (config_digest=$4) DESC, (actor=$5) DESC, generated_at DESC`,
		rq.tenant.ID, kind, code, digest, rq.account.user)
	if err != nil {
		return none, false, err
	}
	type entry struct {
		actor, scope, config, params string
		meta                         []byte
		at                           time.Time
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (entry, error) {
		var e entry
		err := row.Scan(&e.actor, &e.scope, &e.config, &e.params, &e.meta, &e.at)
		return e, err
	})
	if err != nil {
		return none, false, err
	}
	for _, e := range entries {
		record := previewHistoryRecord{GrantScope: e.scope, GeneratedAt: e.at.UTC()}
		decodePreserving(e.meta, &record.Meta)
		if !s.canViewPreview(rq, e.actor, e.scope, record.Meta.TableScopes) {
			continue
		}
		var raw []byte
		err := s.store.db.QueryRow(ctx, `
			SELECT result FROM rulehub_effect_preview_history
			WHERE tenant_id=$1 AND kind=$2 AND object_code=$3 AND config_digest=$4 AND params_digest=$5 AND grant_scope=$6 AND generated_at=$7`,
			rq.tenant.ID, kind, code, e.config, e.params, e.scope, e.at).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // 读取期间被新的结果替换
		}
		if err != nil {
			return none, false, err
		}
		if decodePreserving(raw, &record.Result); record.Result != nil {
			return record, true, nil
		}
	}
	return none, false, nil
}

// canViewPreview 判断当前操作人能否查看一条预览：数据授权须与生成时一致。
// 他人生成的记录若没有逐表授权信息就无从核对，不予展示。
func (s *Server) canViewPreview(rq *request, actor, grantScope string, scopes map[string]string) bool {
	if actor != rq.account.user && len(scopes) == 0 {
		return false
	}
	return s.verifyPreviewTableScopes(rq, grantScope, scopes)
}

// decodePreserving 解析 JSON 并保留数字原文，失败时 out 保持零值。
func decodePreserving(raw []byte, out any) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	_ = dec.Decode(out)
}

func (meta previewHistoryMeta) publicBody() body {
	out := body{}
	if meta.DraftRevision > 0 {
		out["draftRevision"] = meta.DraftRevision
	}
	if meta.UseDrafts != nil {
		out["useDrafts"] = *meta.UseDrafts
	}
	if len(meta.Params) > 0 {
		out["params"] = meta.Params
	}
	return out
}

func (s *Server) getRulePreviewHistory(rq *request, kind, code string) (any, int, error) {
	obj := rq.tenant.Resources[kind][code]
	access := rq.objectAccess(obj)
	if obj == nil || access == "" {
		return nil, 0, missing()
	}
	if access != "edit" || !s.editableConfig(rq, kind, obj.Config) {
		return nil, 0, denied()
	}
	rec, found, err := s.loadEffectPreviewHistory(rq.r.Context(), rq, kind, code, obj.Config)
	if err != nil {
		return nil, 0, err
	}
	if !found {
		return body{"exists": false}, 200, nil
	}
	// 仅同一配置可以按当前规则重验。过期配置仍按历史版本展示，不能拿新草稿误判旧数据。
	if rec.Meta.ChainDigest != "" && rec.Meta.ChainDigest == chainDigest(obj.Config) {
		raw, _ := json.Marshal(rec.Result["unitConclusion"])
		var report *topicConclusionReport
		if json.Unmarshal(raw, &report) == nil && report != nil {
			reason := previewCalculationIssue(obj.Config, report)
			if cfg, e := engine.DecodeConfig(obj.Config); e == nil && reason == "" {
				reason = savedUnitIssue(report, s.checkedUnitFields(rq, cfg, rulePreviewAnalysis(cfg, obj.Config)))
			}
			if reason != "" {
				rec.Result = body{"unitConclusion": nil, "conclusionError": reason, "conclusionCode": "CALCULATION_INCOMPLETE", "datasets": rec.Result["datasets"]}
			}
		}
	}
	return body{
		"exists":      true,
		"generatedAt": rec.GeneratedAt,
		"result":      s.withUnitCharts(rq, obj.Config, rec.Result),
		"meta":        rec.Meta.publicBody(),
	}, 200, nil
}

func (s *Server) getTopicPreviewHistory(rq *request, code string) (any, int, error) {
	obj := rq.tenant.Resources["topics"][code]
	access := rq.objectAccess(obj)
	if access == "" {
		return nil, 0, missing()
	}
	if access != "edit" {
		return nil, 0, denied()
	}
	rec, found, err := s.loadEffectPreviewHistory(rq.r.Context(), rq, "topics", code, nil)
	if err != nil {
		return nil, 0, err
	}
	if !found {
		return body{"exists": false}, 200, nil
	}
	return body{
		"exists":      true,
		"generatedAt": rec.GeneratedAt,
		"result":      rec.Result,
		"meta":        rec.Meta.publicBody(),
	}, 200, nil
}
