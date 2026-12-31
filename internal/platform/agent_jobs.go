package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

type agentJob struct {
	id, attempt, keyID, topic, operation, serviceCode string
	version, tokenVersion                             int
	// purpose 区分调用方提交的任务与平台生成成品的任务，见 release_products.go。
	purpose string
	payload []byte
}

func (s *Server) enqueueAgentJob(rq *request, credential apiKey, scope, topic, op, serviceCode string, version int) (body, error) {
	var payload json.RawMessage
	if err := rq.decode(&payload); err != nil {
		return nil, err
	}
	if len(payload) == 0 || payload[0] != '{' {
		return nil, invalid("任务参数须为对象", "")
	}
	retryKey := rq.r.Header.Get("Idempotency-Key")
	if len(retryKey) > 128 {
		return nil, invalid("幂等键最长 128 字节", "")
	}
	ctx := rq.r.Context()
	key := credential.ID
	// Serialize admission per Key, including concurrent retries.
	if _, err := rq.tx.Exec(ctx, "SELECT 1 FROM rulehub_agent_windows WHERE key_id=$1 FOR UPDATE", key); err != nil {
		return nil, err
	}
	jobID := "job_" + randomToken()
	status := "queued"
	found := false
	if retryKey != "" {
		var same bool
		var storedVersion int
		// A retry of "latest" refers to the original job even after a new release.
		selector := rq.r.URL.Query().Get("serviceVersion")
		followLatest := selector == "" || selector == "latest"
		err := rq.tx.QueryRow(ctx, `SELECT job_id,status,service_version,
			(topic_code=$3 AND operation=$4 AND ($8 OR service_version=$5) AND payload_digest=$6 AND service_code=$7)
		FROM rulehub_agent_jobs WHERE key_id=$1 AND idempotency_key=$2 AND expires_at>now()`, key, retryKey, topic, op, version, jsonDigest(payload), serviceCode, followLatest).Scan(&jobID, &status, &storedVersion, &same)
		if err == nil && !same {
			return nil, issue(409, "IDEMPOTENCY_CONFLICT", "该幂等键已用于不同任务", "")
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		found = err == nil
		if found && storedVersion != version {
			_, previous, _, _, err := credential.access(rq, rq.tenant, topic, outputServiceKind(op), storedVersion)
			if err != nil {
				return nil, err
			}
			if previous.Code != serviceCode {
				return nil, denied()
			}
			version = storedVersion
		}
	}
	if !found {
		var active int
		if err := rq.tx.QueryRow(ctx, `SELECT count(*) FROM rulehub_agent_jobs WHERE key_id=$1 AND purpose='call' AND status IN ('queued','running') AND expires_at>now()`, key).Scan(&active); err != nil {
			return nil, err
		}
		if active >= 12 {
			return nil, issue(429, "QUEUE_LIMITED", "此凭据已有 12 个进行中的任务", "")
		}
		if retryKey != "" {
			if _, err := rq.tx.Exec(ctx, "DELETE FROM rulehub_agent_jobs WHERE key_id=$1 AND idempotency_key=$2 AND expires_at<=now()", key, retryKey); err != nil {
				return nil, err
			}
		}
		_, err := rq.tx.Exec(ctx, `INSERT INTO rulehub_agent_jobs(job_id,key_id,scope_id,topic_code,operation,service_code,service_version,payload,payload_digest,idempotency_key)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10,''))`, jobID, key, scope, topic, op, serviceCode, version, payload, jsonDigest(payload), retryKey)
		if err != nil {
			return nil, err
		}
	}
	if err := rq.tx.Commit(ctx); err != nil {
		return nil, err
	}
	rq.status = http.StatusAccepted
	rq.w.Header().Set("Location", subjectAPIPath(topic)+"/jobs/"+jobID)
	rq.w.Header().Set("Preference-Applied", "respond-async")
	return body{"jobId": jobID, "status": status, "serviceVersion": version}, nil
}

func (s *Server) agentJobStatus(rq *request, key apiKey, scope, topic, id string) (body, error) {
	ctx := rq.r.Context()
	var state, code, op string
	var runID, errCode, errMessage *string
	var number int
	err := s.store.db.QueryRow(ctx, `SELECT status,service_code,operation,service_version,execution_id,error_code,error_message FROM rulehub_agent_jobs
		WHERE job_id=$1 AND key_id=$2 AND scope_id=$3 AND topic_code=$4 AND expires_at>now()`, id, key.ID, scope, topic).Scan(&state, &code, &op, &number, &runID, &errCode, &errMessage)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, missing()
	}
	if err != nil {
		return nil, err
	}
	// Archived non-conclusion jobs are unavailable together with retired endpoints.
	if outputServiceKind(op) != "conclusion-services" {
		return nil, missing()
	}
	t, err := s.store.load(ctx, s.store.db, scope, false)
	if err != nil {
		return nil, err
	}
	_, svc, _, _, err := key.access(rq, t, topic, outputServiceKind(op), number)
	if err != nil {
		return nil, err
	}
	if svc.Code != code {
		return nil, denied()
	}
	out := body{"jobId": id, "status": state, "serviceVersion": number}
	if runID != nil {
		out["executionId"] = *runID
	}
	if errCode != nil {
		out["errorCode"] = *errCode
	}
	if errMessage != nil {
		out["errorMessage"] = *errMessage
	}
	return out, nil
}

func (s *Server) StartAgentWorkers(ctx context.Context) {
	// 前两个执行进程处理调用方的任务，最后一个只生成成品，避免耗时的撰写让调用方排队。
	for _, purpose := range []string{jobPurposeCall, jobPurposeCall, jobPurposeProduct} {
		go func() {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					// 停止信号只阻止领取新任务，已领取的任务执行完再退出。
					if !s.tasksInFlight.begin() {
						return
					}
					err := s.workAgentJob(context.WithoutCancel(ctx), purpose)
					s.tasksInFlight.end()
					if err != nil && ctx.Err() == nil {
						slog.Error("Agent job worker", "error", err)
					}
				}
			}
		}()
	}
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				for _, stmt := range []string{
					"DELETE FROM rulehub_agent_jobs WHERE expires_at<=now()",
					"DELETE FROM rulehub_agent_executions WHERE expires_at<=now()",
					"DELETE FROM rulehub_agent_leases WHERE expires_at<=now()",
					"DELETE FROM rulehub_release_products WHERE last_used_at<=now()-interval '30 days'",
				} {
					if _, err := s.store.db.Exec(ctx, stmt); err != nil && ctx.Err() == nil {
						slog.Error("Agent record expiry", "error", err)
					}
				}
				if err := s.refreshProducts(ctx); err != nil && ctx.Err() == nil {
					slog.Error("Release product refresh", "error", err)
				}
			}
		}
	}()
}

// SKIP LOCKED permits multiple instances; an abandoned claim becomes eligible
// after its lease. Results and the succeeded state commit in one transaction.
func (s *Server) workAgentJob(ctx context.Context, purpose string) error {
	j := agentJob{attempt: randomToken(), purpose: purpose}
	err := s.store.db.QueryRow(ctx, `WITH candidate AS (
		SELECT job_id FROM rulehub_agent_jobs WHERE purpose=$2 AND status IN ('queued','running') AND available_at<=now() AND expires_at>now()
		ORDER BY available_at,job_id LIMIT 1 FOR UPDATE SKIP LOCKED
	) UPDATE rulehub_agent_jobs j SET status='running',attempt_id=$1,available_at=now()+interval '31 minutes'
	FROM candidate c,rulehub_api_keys k WHERE j.job_id=c.job_id AND j.key_id=k.key_id
	RETURNING j.job_id,j.key_id,j.topic_code,j.operation,j.service_code,j.service_version,j.payload,k.token_version`, j.attempt, purpose).Scan(&j.id, &j.keyID, &j.topic, &j.operation, &j.serviceCode, &j.version, &j.payload, &j.tokenVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// 成品任务结束后立即登记该主题的下一个，不必等到下一分钟。
	if purpose == jobPurposeProduct {
		defer func() {
			if err := s.refreshProducts(ctx); err != nil {
				slog.Error("Release product refresh", "error", err)
			}
		}()
	}
	execCtx, cancel := context.WithTimeout(ctx, asyncStreamTimeout+15*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(execCtx, http.MethodPost, subjectAPIPath(j.topic)+"/"+url.PathEscape(j.operation)+"?serviceVersion="+strconv.Itoa(j.version), bytes.NewReader(j.payload))
	if err != nil {
		return err
	}
	id := "req-" + randomToken()[:16]
	r = r.WithContext(context.WithValue(r.Context(), piRequestIDKey{}, id))
	r.Header.Set("Content-Type", "application/json")
	started := time.Now()
	rq := &request{r: r, id: id, w: &jobResponse{header: make(http.Header)}, agentJob: &j}
	_, err = s.externalTopicKey(rq, j.keyID, j.tokenVersion)
	if err == nil {
		slog.Info("Agent job completed", "jobId", j.id, "requestId", id, "durationMs", time.Since(started).Milliseconds())
		return nil
	}
	if ctx.Err() != nil {
		return nil
	}
	p := asProblem(err)
	if p.Status == 429 {
		_, err = s.store.db.Exec(ctx, `UPDATE rulehub_agent_jobs SET status='queued',available_at=now()+interval '5 seconds' WHERE job_id=$1 AND attempt_id=$2 AND status='running'`, j.id, j.attempt)
	} else {
		slog.Warn("Agent job failed", append(jobFailureLog(&j, rq.stage, err, p), "requestId", id, "durationMs", time.Since(started).Milliseconds())...)
		_, err = s.store.db.Exec(ctx, `UPDATE rulehub_agent_jobs SET status='failed',error_code=$3,error_message=$4,payload='{}'::jsonb WHERE job_id=$1 AND attempt_id=$2 AND status='running'`, j.id, j.attempt, p.Code, p.Message)
	}
	return err
}

// jobFailureLog 返回后台任务失败日志的排查字段：哪个主题的哪项操作、在哪个阶段、因为什么失败。
// 平台生成成品的任务不写调用日志，任务行又会过期清理，只记错误码时事后无从追查。
//
// 只取任务标识与错误说明，不含请求参数（payload）、凭据编号与令牌；说明中的地址与凭据写法由 logSafeText 去除。
func jobFailureLog(j *agentJob, stage string, err error, p *problem) []any {
	stage, message, detail := callFailure(stage, err, p)
	out := []any{"jobId", j.id, "topic", j.topic, "operation", j.operation, "serviceCode", j.serviceCode, "serviceVersion", j.version, "purpose", j.purpose,
		"stage", stage, "status", p.Status, "errorCode", p.Code, "message", logSafeText(message)}
	if p.Field != "" {
		out = append(out, "field", p.Field)
	}
	if p.SectionCode != "" {
		out = append(out, "sectionCode", p.SectionCode)
	}
	if text, ok := detail.(string); ok {
		out = append(out, "detail", logSafeText(text))
	}
	return out
}

var (
	// logURLQuery 匹配地址中的查询串，其中可能带有令牌与业务参数。
	logURLQuery = regexp.MustCompile(`(\w+://[^\s"'?#]*)[?#][^\s"']*`)
	// logURLUser 匹配地址中的账号密码。
	logURLUser = regexp.MustCompile(`(\w+://)[^\s"'/@]+@`)
	// logSecret 匹配「名称=值」或「名称: 值」写法的凭据，包括 Authorization 头。
	logSecret = regexp.MustCompile(`(?i)([\w-]*(?:password|passwd|pwd|secret|token|api[_-]?key|authorization|credential)["']?\s*[=:]\s*)(?:"[^"]*"|'[^']*'|(?:bearer |basic )?[^\s"',;&]+)`)
	// logBearer 匹配单独出现的令牌。
	logBearer = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[\w.~+/=-]{8,}`)
)

// logSafeText 去除错误说明中的凭据与地址参数并限制长度，供写入服务日志。底层驱动与 HTTP 客户端的错误会带上完整地址。
func logSafeText(text string) string {
	text = logURLUser.ReplaceAllString(text, "${1}***@")
	text = logURLQuery.ReplaceAllString(text, "${1}?***")
	text = logSecret.ReplaceAllString(text, "${1}***")
	return clipLogText(logBearer.ReplaceAllString(text, "${1} ***"))
}

type jobResponse struct{ header http.Header }

func (w *jobResponse) Header() http.Header         { return w.header }
func (w *jobResponse) WriteHeader(int)             {}
func (w *jobResponse) Write(p []byte) (int, error) { return io.Discard.Write(p) }
