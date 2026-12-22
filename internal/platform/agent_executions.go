package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The window row serializes admission across processes. Leases also expire if
// a process exits before it can release its slot.
func (s *Server) acquireAgentQuota(ctx context.Context, key string, countRequest bool) (func(), error) {
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var calls, increment int
	if countRequest {
		increment = 1
	}
	err = tx.QueryRow(ctx, `INSERT INTO rulehub_agent_windows(key_id,calls) VALUES($1,$2)
	ON CONFLICT(key_id) DO UPDATE SET
	calls=CASE WHEN rulehub_agent_windows.window_start<=now()-interval '1 minute' THEN EXCLUDED.calls ELSE rulehub_agent_windows.calls+EXCLUDED.calls END,
	window_start=CASE WHEN rulehub_agent_windows.window_start<=now()-interval '1 minute' THEN now() ELSE rulehub_agent_windows.window_start END
	RETURNING calls`, key, increment).Scan(&calls)
	if err != nil {
		return nil, err
	}
	if countRequest && calls > s.agentRateLimit() {
		return nil, issue(429, "RATE_LIMITED", "每分钟调用次数已达上限", "")
	}
	if _, err = tx.Exec(ctx, "DELETE FROM rulehub_agent_leases WHERE key_id=$1 AND expires_at<=now()", key); err != nil {
		return nil, err
	}
	var active int
	if err = tx.QueryRow(ctx, "SELECT count(*) FROM rulehub_agent_leases WHERE key_id=$1", key).Scan(&active); err != nil {
		return nil, err
	}
	if active >= s.agentConcurrencyLimit() {
		return nil, issue(429, "CONCURRENCY_LIMITED", "同时执行的调用数已达上限", "")
	}
	id := randomToken()
	// 异步执行占用并发配额至任务结束，租约覆盖执行上限和提交余量。
	leaseMinutes := 3
	if !countRequest {
		leaseMinutes = 31
	}
	if _, err = tx.Exec(ctx, `INSERT INTO rulehub_agent_leases VALUES ($1,$2,now()+make_interval(mins=>$3))`, id, key, leaseMinutes); err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return func() {
		c, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		_, _ = s.store.db.Exec(c, "DELETE FROM rulehub_agent_leases WHERE lease_id=$1", id)
	}, nil
}

func (s *Server) agentRateLimit() int {
	if s.agentRequestsPerMinute > 0 {
		return s.agentRequestsPerMinute
	}
	return 120
}
func (s *Server) agentConcurrencyLimit() int {
	if s.agentMaxConcurrent > 0 {
		return s.agentMaxConcurrent
	}
	return 4
}

// dataGrantScope binds archived and cached results to the current row and field
// grants, table registrations and source configuration for this principal.
func (s *Server) dataGrantScope(t *tenantState, grants map[string]grant) string {
	scope := map[string]any{}
	for id, g := range grants {
		binding, found := s.resolveTable(t, id)
		scope[id] = []any{g, found, binding, t.Sources[binding.Table.SourceID]}
	}
	return fingerprint(scope)
}

func outputServiceKind(operation string) string {
	if _, ok := outputResultTypes[serviceOutput(strings.SplitN(operation, "/", 2)[0])]; ok {
		return "conclusion-services"
	}
	return ""
}

func (s *Server) recordAgentResult(rq *request, key, topic, operation, code string, v *version, c *caller, result body) error {
	kind := outputServiceKind(operation)
	if kind == "" {
		return nil
	}
	manifest := v.Manifest
	mode := "frozen"
	if manifest == nil {
		var err error
		manifest, err = buildReleaseManifest(rq.tenant, references(kind, v.Config))
		if err != nil {
			return err
		}
		mode = "resolvedAtQuery"
	}
	executionID := cmp.Or(rq.executionID, "run_"+randomToken())
	if rq.executionID != "" {
		// 重试时，上一次提交可能已经成功而只是没有收到回应，此时直接沿用已保存的记录。
		err := rq.tx.QueryRow(rq.r.Context(), "SELECT expires_at FROM rulehub_agent_executions WHERE execution_id=$1", executionID).Scan(&rq.executionExpires)
		if err == nil || !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	if _, query := outputResultTypes[serviceOutput(operation)]; !query {
		result["executionId"] = executionID
		result["requestId"] = rq.id
		// Only the rule list has URL filters. Use the resolved version for every
		// selector so an async worker and the caller describe the same request.
		filters := url.Values{}
		if operation == "rules" {
			query := rq.r.URL.Query()
			for _, name := range []string{"sceneCode", "tag", "name", "limit", "cursor"} {
				if query.Has(name) {
					filters.Set(name, query.Get(name))
				}
			}
		}
		sourcePolicy := "queryTime"
		if rq.w.Header().Get(cacheStatusHeader) == "HIT" {
			sourcePolicy = "dailyCache"
		}
		result["releaseEvidence"] = body{
			"dependencyPolicy": mode, "manifestSha256": fingerprint(manifest), "serviceConfigSha256": jsonDigest(v.Config),
			"inputSha256": fingerprint([]any{topic, code, operation, v.Version, filters.Encode(), rq.agentBodyDigest}), "sourceDataPolicy": sourcePolicy,
		}
	}
	ctx := rq.r.Context()
	err := rq.tx.QueryRow(ctx, `INSERT INTO rulehub_agent_executions
	(execution_id,key_id,scope_id,topic_code,service_kind,service_code,service_version,authorization_digest,dependencies,result)
	VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING expires_at`, executionID, key, rq.tenant.ID, topic, kind, code, v.Version, s.dataGrantScope(rq.tenant, c.Data), manifest, result).Scan(&rq.executionExpires)
	if err != nil {
		return err
	}
	rq.executionID = executionID
	if err = saveResultRows(ctx, rq.tx, executionID, rq.resultRows); err != nil {
		return err
	}
	_, err = rq.tx.Exec(ctx, `DELETE FROM rulehub_agent_executions WHERE execution_id IN
	(SELECT execution_id FROM rulehub_agent_executions WHERE expires_at<=now() ORDER BY expires_at LIMIT 100 FOR UPDATE SKIP LOCKED)`)
	if err != nil {
		return err
	}
	if job := rq.agentJob; job != nil {
		tag, err := rq.tx.Exec(ctx, `UPDATE rulehub_agent_jobs SET status='succeeded',execution_id=$3,payload='{}'::jsonb WHERE job_id=$1 AND attempt_id=$2 AND status='running'`, job.id, job.attempt, executionID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return issue(409, "JOB_CLAIM_LOST", "任务已由其他执行进程接管", "")
		}
	}
	return rq.tx.Commit(ctx)
}

// getAgentExecution 复核凭据、订阅与数据授权后取回已完成的结果。结论保持原有格式；图形卡片返回 JSON；
// 数据按查询参数 resultId、page、pageSize 返回一页。dataOnly 为真时只接受数据结果，供数据接口翻页。
func (s *Server) getAgentExecution(rq *request, key string, tokenVersion int, scope, topic, id string, dataOnly bool) (body, error) {
	ctx := rq.r.Context()
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var kind, code, authorization string
	var number int
	var manifest releaseManifest
	var result json.RawMessage
	var expires time.Time
	err = tx.QueryRow(ctx, `SELECT service_kind, service_code, service_version, authorization_digest, dependencies, result, expires_at
	FROM rulehub_agent_executions WHERE execution_id=$1 AND key_id=$2 AND scope_id=$3 AND topic_code=$4 AND expires_at>now()`, id, key, scope, topic).Scan(&kind, &code, &number, &authorization, &manifest, &result, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, missing()
	}
	if err != nil {
		return nil, err
	}
	// Existing execution records remain stored while legacy data/rule outputs are unavailable.
	if kind != "conclusion-services" {
		return nil, missing()
	}
	rq.tx = tx
	rq.tenant, err = s.store.load(ctx, tx, scope, false)
	if err != nil {
		return nil, err
	}
	c, service, _, _, err := s.topicKeyAccess(rq, rq.tenant, key, tokenVersion, topic, kind, number)
	if err != nil {
		return nil, err
	}
	if service.Code != code || s.dataGrantScope(rq.tenant, c.Data) != authorization {
		return nil, denied()
	}
	if err = rq.useReleaseManifest(&version{Manifest: &manifest}); err != nil {
		return nil, err
	}
	typed, ok := storedTypedResult(result)
	if dataOnly && typed.Type != resultData {
		return nil, missing()
	}
	if ok {
		out := body{"executionId": id, "expiresAt": expires, "serviceVersion": number, "title": typed.Title}
		if typed.Type == resultChart {
			out["charts"] = withCards(typed.Charts)
			if len(typed.Notes) > 0 {
				out["notes"] = typed.Notes
			}
			return out, nil
		}
		page, err := resultPageFromQuery(rq.r.URL.Query())
		if err != nil {
			return nil, err
		}
		out["datasets"], err = loadResultPage(ctx, tx, id, typed.Datasets, page)
		return out, err
	}
	payload, ok := extractConclusionPayload(result)
	if !ok {
		return nil, missing()
	}
	if acceptsSSE(rq.r) {
		sse := newConclusionSSEStream(rq.w)
		sse.start(30 * time.Second)
		rq.sseStarted = true
		_ = sse.finishConclusion(payload)
		return body{}, nil
	}
	rq.rawResponse = true
	return payload.asBody(), nil
}
