package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"rulehub/internal/engine"
	"time"

	"github.com/jackc/pgx/v5"
)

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
			(tenant_id, kind, object_code, actor, grant_scope, result, meta, generated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (tenant_id, kind, object_code, actor)
		DO UPDATE SET
			grant_scope = EXCLUDED.grant_scope,
			result = EXCLUDED.result,
			meta = EXCLUDED.meta,
			generated_at = EXCLUDED.generated_at`,
		tenantID, kind, code, actor, grantScope, resultJSON, metaJSON, generatedAt.UTC())
	if err != nil && ctx.Err() == nil {
		slog.Warn("failed to persist effect preview history", "kind", kind, "code", code, "error", err)
	}
}

func (s *Server) loadEffectPreviewHistory(ctx context.Context, rq *request, kind, code string) (previewHistoryRecord, bool, error) {
	if s.store.db == nil || rq.tenant == nil || code == "" || rq.account.user == "" {
		return previewHistoryRecord{}, false, nil
	}
	return s.scanPreviewHistory(rq, s.store.db.QueryRow(ctx, `
		SELECT grant_scope, result, meta, generated_at
		FROM rulehub_effect_preview_history
		WHERE tenant_id=$1 AND kind=$2 AND object_code=$3 AND actor=$4`,
		rq.tenant.ID, kind, code, rq.account.user))
}

// scanPreviewHistory 解析一条预览记录，并核对当前操作人的数据授权仍与生成时一致；不一致时视为没有记录。
func (s *Server) scanPreviewHistory(rq *request, row pgx.Row) (previewHistoryRecord, bool, error) {
	var grantScope string
	var resultRaw, metaRaw []byte
	var generatedAt time.Time
	err := row.Scan(&grantScope, &resultRaw, &metaRaw, &generatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return previewHistoryRecord{}, false, nil
	}
	if err != nil {
		return previewHistoryRecord{}, false, err
	}
	var result body
	dec := json.NewDecoder(bytes.NewReader(resultRaw))
	dec.UseNumber()
	if err := dec.Decode(&result); err != nil || result == nil {
		return previewHistoryRecord{}, false, nil
	}
	var meta previewHistoryMeta
	if len(metaRaw) > 0 {
		mdec := json.NewDecoder(bytes.NewReader(metaRaw))
		mdec.UseNumber()
		_ = mdec.Decode(&meta)
	}
	if !s.verifyPreviewTableScopes(rq, grantScope, meta.TableScopes) {
		return previewHistoryRecord{}, false, nil
	}
	return previewHistoryRecord{
		GrantScope:  grantScope,
		Result:      result,
		Meta:        meta,
		GeneratedAt: generatedAt.UTC(),
	}, true, nil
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
	rec, found, err := s.loadEffectPreviewHistory(rq.r.Context(), rq, kind, code)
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
				reason = savedUnitIssue(report, s.optimizationDatasetFields(rq, cfg))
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
	rec, found, err := s.loadEffectPreviewHistory(rq.r.Context(), rq, "topics", code)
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
