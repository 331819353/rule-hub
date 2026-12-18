package platform

import (
	"encoding/json"
	"fmt"
	"time"
)

// 分析主题的单元概览展示所引用单元版本的结论样式。发布时把据以发布的预览结论另存一份，
// 之后重新编排草稿不会改变已发布版本的展示。

// versionConclusionKind 是版本结论在预览历史表中的类别，object_code 为「单元编码@版本号」。
const versionConclusionKind = "scene-versions"

// versionConclusionKey 生成版本结论的存储编码。单元编码不含 @，不会与其他单元混淆。
func versionConclusionKey(code string, number int) string {
	return fmt.Sprintf("%s@%d", code, number)
}

// saveVersionConclusion 在发布事务内把当前操作人 at 时刻生成的预览结论复制为版本结论。
// 加工数据、证据与执行步骤不用于展示，不复制；授权范围一并保存，读取时重新核对。
func saveVersionConclusion(rq *request, code string, number int, at time.Time) error {
	_, err := rq.tx.Exec(rq.r.Context(), `
		INSERT INTO rulehub_effect_preview_history
			(tenant_id, kind, object_code, actor, grant_scope, result, meta, generated_at)
		SELECT tenant_id, $2, $3, actor, grant_scope,
			jsonb_build_object('unitConclusion', (result->'unitConclusion') - 'processedDatasets' - 'evidence' - 'chainInputs'),
			meta, generated_at
		FROM rulehub_effect_preview_history
		WHERE tenant_id=$1 AND kind='scenes' AND object_code=$4 AND actor=$5 AND generated_at=$6
		ON CONFLICT (tenant_id, kind, object_code, actor)
		DO UPDATE SET grant_scope=EXCLUDED.grant_scope, result=EXCLUDED.result, meta=EXCLUDED.meta, generated_at=EXCLUDED.generated_at`,
		rq.tenant.ID, versionConclusionKind, versionConclusionKey(code, number), code, rq.account.user, at)
	return err
}

// versionConclusion 返回一个已发布单元版本的结论样式。优先使用发布时保存的结论；早期版本没有保存时，
// 取当前操作人最近一次预览，并以 matched 说明它是否就是该版本据以发布的那一次。
func (s *Server) versionConclusion(rq *request, o *object, v *version) (any, int, error) {
	if s.store.db == nil {
		return body{"exists": false}, 200, nil
	}
	record, found, err := s.scanPreviewHistory(rq, s.store.db.QueryRow(rq.r.Context(), `
		SELECT grant_scope, result, meta, generated_at
		FROM rulehub_effect_preview_history
		WHERE tenant_id=$1 AND kind=$2 AND object_code=$3
		ORDER BY generated_at DESC LIMIT 1`,
		rq.tenant.ID, versionConclusionKind, versionConclusionKey(o.Code, v.Version)))
	if err != nil {
		return nil, 0, err
	}
	// 版本结论可能由他人生成，没有逐表授权记录时无法核对，不展示。
	if found && len(record.Meta.TableScopes) > 0 {
		return versionConclusionView(record, true), 200, nil
	}
	if record, found, err = s.loadEffectPreviewHistory(rq.r.Context(), rq, "scenes", o.Code); err != nil {
		return nil, 0, err
	}
	if !found {
		return body{"exists": false}, 200, nil
	}
	return versionConclusionView(record, releasedFromPreview(v.withChain(o.chainFor(v)), record.GeneratedAt)), 200, nil
}

// releasedFromPreview 判断版本是否由 at 时刻生成的预览发布。数据库时间精度为微秒，比较前统一截断。
func releasedFromPreview(v *version, at time.Time) bool {
	var released executionPackage
	if json.Unmarshal(v.RulePackage, &released) != nil || released.Chain == nil {
		return false
	}
	return released.Chain.At.Truncate(time.Microsecond).Equal(at.Truncate(time.Microsecond))
}

// versionConclusionView 只保留展示结论所需的标题、章节、样式与未验证说明；预览没有结论时返回 exists=false。
func versionConclusionView(record previewHistoryRecord, matched bool) body {
	conclusion, _ := record.Result["unitConclusion"].(map[string]any)
	if conclusion == nil {
		return body{"exists": false}
	}
	shown := body{}
	for _, key := range []string{"title", "sections", "styledText", "unverified"} {
		if value, ok := conclusion[key]; ok {
			shown[key] = value
		}
	}
	return body{"exists": true, "matched": matched, "generatedAt": record.GeneratedAt, "conclusion": shown}
}
