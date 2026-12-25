package platform

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"rulehub/internal/engine"
)

const asyncStreamTimeout = 30 * time.Minute

// operatorTimeout 同步查询保持短超时。后台任务使用同一截止时间，子查询不能延期。
func (rq *request) operatorTimeout() time.Duration {
	if rq.task != nil || rq.agentJob != nil {
		return asyncStreamTimeout
	}
	return apiResultTimeout
}

// streamSetting 读取部署配额，限制异常配置和整数溢出。
func streamSetting(name string, fallback, ceiling int) int {
	n, err := strconv.Atoi(os.Getenv("RULEHUB_STREAM_" + name))
	if err != nil || n < 1 || n > ceiling {
		return fallback
	}
	return n
}

// streamContext 每条独立执行链共享资源。并发分析单元分别建立上下文，防止相互修改计量。
func streamContext(ctx context.Context) context.Context {
	return engine.WithDataFusion(engine.WithStreamLimits(ctx, engine.StreamLimits{
		Rows:      streamSetting("ROWS", engine.MaxOperatorRows, engine.MaxOperatorRows),
		Pages:     streamSetting("PAGES", 100000, 1000000),
		Bytes:     streamSetting("INPUT_MIB", 10240, 1048576) << 20,
		SortBytes: streamSetting("SORT_MIB", 8, 256) << 20,
		TempBytes: streamSetting("TEMP_MIB", 5120, 1048576) << 20,
		Work:      streamSetting("WORK", 2000000000, 100000000000),
	}), dataFusionSettings(ctx))
}

// dataFusionSettings 读取明细链的计算引擎设置。RULEHUB_DATAFUSION 未设置或无法识别时沿用现有引擎。
// 日志只含引擎、原因、行数与耗时，不含字段名和取值；比对不一致按错误级别记录，便于告警。
func dataFusionSettings(ctx context.Context) engine.DataFusionOptions {
	o := engine.DataFusionOptions{
		Mode:   engine.EngineMode(os.Getenv("RULEHUB_DATAFUSION")),
		Socket: os.Getenv("RULEHUB_DATAFUSION_SOCKET"),
		Memory: dataFusionSetting("MEMORY_MIB", 256, 4096) << 20,
		Temp:   dataFusionSetting("TEMP_MIB", 512, 102400) << 20,
	}
	switch o.Mode {
	case "", engine.EngineLegacy:
		return engine.DataFusionOptions{}
	case engine.EngineDual, engine.EngineDataFusion:
	default:
		slog.WarnContext(ctx, "RULEHUB_DATAFUSION must be off, dual or on; using the existing engine")
		return engine.DataFusionOptions{}
	}
	o.Observe = func(r engine.DataFusionReport) {
		level := slog.LevelInfo
		if r.Mismatch != "" {
			level = slog.LevelError
		}
		slog.Log(ctx, level, "relation engine", "mode", r.Mode, "engine", r.Engine, "compared", r.Compared, "reason", r.Reason, "mismatch", r.Mismatch,
			"rows", r.Rows, "steps", r.Steps, "legacyMs", r.LegacyMillis, "dataFusionMs", r.DataFusionMillis, "peakRssBytes", r.PeakRSS, "inputBytes", r.InputBytes)
	}
	return o
}

// dataFusionSetting 读取执行服务的单次配额，越界时使用默认值。
func dataFusionSetting(name string, fallback, ceiling int) int {
	n, err := strconv.Atoi(os.Getenv("RULEHUB_DATAFUSION_" + name))
	if err != nil || n < 1 || n > ceiling {
		return fallback
	}
	return n
}

// studioTasks 限制同时运行数与短时保留的结果数。任务只在当前实例有效，重启后重新完整执行。
type studioTasks struct {
	mu      sync.Mutex
	running int
	jobs    map[string]*studioTask
}

// studioTask 只把完成的运行记录写入项目库。原始查询参数和受限样本不进入持久化任务表。
type studioTask struct {
	mu                                    sync.Mutex
	tenant, owner, session, id, signature string
	input                                 studioInput
	start                                 time.Time
	cancel                                context.CancelFunc
	status, message                       string
	reply                                 body
	pages, rows, bytes, peak              int
	elapsed                               int64
}

// observe 记录已读取的数量，未知总数时不估算百分比。
func (j *studioTask) observe(pages, rows, size int) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.pages = max(pages, j.pages)
	j.rows = max(rows, j.rows)
	j.bytes = max(size, j.bytes)
}

// startStudioTask 只接收已通过权限和编译检查的请求。后台任务不持有 HTTP 请求的事务及连接。
func (s *Server) startStudioTask(rq *request, input studioInput, signature string) (any, int, error) {
	jobs := &s.tasks
	jobs.mu.Lock()
	defer jobs.mu.Unlock()
	if jobs.running >= streamSetting("PARALLEL", 2, 8) || len(jobs.jobs) >= 64 {
		return nil, 0, issue(429, "CONCURRENCY_LIMITED", "后台试算繁忙，请稍后重试", "")
	}
	if jobs.jobs == nil {
		jobs.jobs = map[string]*studioTask{}
	}
	ctx, cancel := context.WithTimeout(streamContext(context.Background()), asyncStreamTimeout)
	j := &studioTask{id: randomToken(), tenant: rq.tenant.ID, owner: rq.account.user, session: rq.sessionDigest, input: input, signature: signature, start: time.Now(), status: "running", cancel: cancel}
	jobs.running++
	jobs.jobs[j.id] = j
	go s.runStudioTask(ctx, j)
	return body{"job": j.id, "status": "running"}, 202, nil
}

// verify 在读取前、写凭证前及交付时重新解析权限和链，禁止新修订或授权沿用旧结果。
func (j *studioTask) verify(rq *request, d chainDictionary) (engine.Measure, error) {
	m, parents, e := d.studioCompile(j.input.Spec)
	if e != nil {
		return m, denied()
	}
	if e = rq.tenant.verifyAssetParams(parents, j.input.Params, m); e != nil {
		return m, e
	}
	sig, e := studioDigest(rq, j.input, m, parents, rq.userDataGrants())
	if e != nil || sig != j.signature {
		return m, denied()
	}
	return m, nil
}

// studioTaskStatus 只允许发起会话查询和取消。已提交的成功记录不可反向取消。
func (s *Server) studioTaskStatus(rq *request, d chainDictionary, id string, cancel bool) (any, int, error) {
	s.tasks.mu.Lock()
	j := s.tasks.jobs[id]
	s.tasks.mu.Unlock()
	if j == nil || j.owner != rq.account.user || j.tenant != rq.tenant.ID || j.session != rq.sessionDigest {
		return nil, 0, missing()
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if cancel && j.status == "running" {
		j.status = "cancelling"
		j.cancel()
	}
	elapsed := j.elapsed
	if j.status == "running" || j.status == "cancelling" {
		elapsed = time.Since(j.start).Milliseconds()
	}
	info := body{"job": id, "status": j.status, "pages": j.pages, "rows": j.rows, "bytes": j.bytes, "peakTempBytes": j.peak, "millis": elapsed, "message": j.message}
	if j.reply != nil {
		if _, err := j.verify(rq, d); err != nil {
			return nil, 0, err
		}
		info["result"] = j.reply
	}
	return info, 200, nil
}

// taskRequest 取回当前账户和最新租户状态，写锁仅用于最终的短事务。
func (s *Server) taskRequest(ctx context.Context, j *studioTask, write bool) (*request, chainDictionary, engine.Measure, error) {
	var d chainDictionary
	var m engine.Measure
	tx, e := s.store.db.Begin(ctx)
	if e != nil {
		return nil, d, m, e
	}
	ok := false
	defer func() {
		if !ok {
			_ = tx.Rollback(context.Background())
		}
	}()
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, "/studio/test", nil)
	if e != nil {
		return nil, d, m, e
	}
	rq := &request{task: j, r: req, tx: tx, id: "req-" + randomToken()[:16], sessionDigest: j.session, ownerMode: true}
	rq.account, e = loadSession(ctx, tx, j.session)
	if e != nil || rq.account.user != j.owner {
		return nil, d, m, denied()
	}
	rq.tenant, e = s.store.load(ctx, tx, j.tenant, write)
	if e != nil {
		return nil, d, m, e
	}
	if !rq.canOpenScope(rq.tenant) {
		return nil, d, m, denied()
	}
	list, e := rq.operatorCatalog()
	if e != nil {
		return nil, d, m, e
	}
	d = s.studioDictionary(rq, list)
	m, e = j.verify(rq, d)
	ok = e == nil
	return rq, d, m, e
}

// executeStudioTask 在计算完成后释放读事务，再获取最新状态保存统计，杜绝长时间阻塞编辑及覆盖并发更新。
func (s *Server) executeStudioTask(ctx context.Context, j *studioTask) error {
	rq, d, m, e := s.taskRequest(ctx, j, false)
	if e != nil {
		return e
	}
	defer rq.tx.Rollback(context.Background())
	reply := s.trialResult(rq, d, j.input, m, rq.userDataGrants(), j.signature)
	_ = rq.tx.Rollback(context.Background())
	if e = ctx.Err(); e != nil {
		return e
	}
	final, _, _, e := s.taskRequest(ctx, j, true)
	if e != nil {
		return e
	}
	defer final.tx.Rollback(context.Background())
	record := reply["run"].(studioRun)
	final.saveTrial(record)
	if e = s.store.save(ctx, final.tx, final.tenant); e != nil {
		return e
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if e = ctx.Err(); e != nil {
		return e
	}
	if e = final.tx.Commit(ctx); e != nil {
		return e
	}
	j.peak = record.Stats.PeakTempBytes
	j.rows = max(j.rows, record.Stats.SourceRows)
	j.bytes = max(j.bytes, record.Stats.SourceBytes)
	j.status = "succeeded"
	if record.Error != "" {
		j.status = "failed"
		j.message = record.Error
		delete(reply, "rows")
		delete(reply, "table")
	}
	j.reply = reply
	return nil
}

// runStudioTask 捕获后台异常、超时和取消并释放并发槽。定时清除任务参数与短时样本。
func (s *Server) runStudioTask(ctx context.Context, j *studioTask) {
	var err error
	defer func() {
		if recover() != nil {
			err = errors.New("后台试算异常")
		}
		j.mu.Lock()
		if j.reply == nil {
			j.status, j.message = "failed", "后台试算失败，来源或授权可能已变更。请重新完整试算"
			if err != nil {
				j.message = asProblem(err).Message
			}
			if ctx.Err() == context.Canceled {
				j.status, j.message = "cancelled", "已取消，未交付结果"
			}
			if ctx.Err() == context.DeadlineExceeded {
				j.message = "试算超时，未交付结果"
			}
		}
		j.elapsed = time.Since(j.start).Milliseconds()
		j.cancel()
		j.mu.Unlock()
		s.tasks.mu.Lock()
		s.tasks.running--
		s.tasks.mu.Unlock()
		time.AfterFunc(5*time.Minute, func() { s.tasks.mu.Lock(); delete(s.tasks.jobs, j.id); s.tasks.mu.Unlock() })
	}()
	ctx = engine.WithSpillProgress(ctx, func(peak int) { j.mu.Lock(); j.peak = max(j.peak, peak); j.mu.Unlock() })
	err = s.executeStudioTask(ctx, j)
}
