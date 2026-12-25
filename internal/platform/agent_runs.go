package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// 润色、单元编排与主题预览动辄一两分钟。任务若绑在发起它的那条连接上，刷新、切换页面或网络抖动都会让这一轮白做，
// 页面也只剩旧结果。因此任务在服务端独立执行：连接只负责转发进度，断开后任务继续；同一账号重新打开页面时，
// 通过 GET …/run 接回进度或取得尚未送达的结果，通过 DELETE …/run 主动停止。
// 任务保存在进程内存中：服务更新时由 Drain 等待完成，进程异常退出则任务丢失，页面按「没有进行中的任务」处理。

const (
	// agentRunLimit 是单个任务的总时限，各技能另有更短的预算。润色按数据集逐个整理步骤，数据集多时需要较长时间。
	agentRunLimit = 60 * time.Minute
	// agentRunRetention 是任务结束后等待页面取回结果的时间。
	agentRunRetention = time.Hour
	// agentRunsPerUser 限制一个账号同时进行的任务数。
	agentRunsPerUser = 5
	// agentRunWriteWindow 是向浏览器写一段进度的时限，每次写入前顺延。
	agentRunWriteWindow = 30 * time.Second
)

var (
	errRunStopped    = errors.New("agent run stopped by user")
	errRunSuperseded = errors.New("agent run superseded")
)

// agentRun 是一个独立于连接执行的任务及其已产生的进度。
type agentRun struct {
	key, user, digest string
	cancel            context.CancelCauseFunc

	mu sync.Mutex
	// frames 是按产生顺序保存的 NDJSON 行；同一条流式日志只保留最新内容，旧位置置空，重新接上时不会重放过程稿。
	frames [][]byte
	// entries 记录流式日志编号最近一次所在的位置。
	entries map[int]int
	// plain 是没有产生进度就直接得到的普通 JSON 响应。
	plain    []byte
	header   http.Header
	status   int
	done     bool
	finished time.Time
	// changed 在每次更新时关闭并替换，唤醒所有正在转发的连接。
	changed chan struct{}
}

func newAgentRun(key, user, digest string, cancel context.CancelCauseFunc) *agentRun {
	return &agentRun{key: key, user: user, digest: digest, cancel: cancel, header: http.Header{}, entries: map[int]int{}, changed: make(chan struct{})}
}

// notify 唤醒等待更新的连接，调用方须持有锁。
func (run *agentRun) notify() {
	close(run.changed)
	run.changed = make(chan struct{})
}

// append 保存一行进度。
func (run *agentRun) append(line []byte) {
	var frame struct {
		Data struct {
			ModelAttempt int `json:"modelAttempt"`
		} `json:"data"`
	}
	_ = json.Unmarshal(line, &frame)
	run.mu.Lock()
	defer run.mu.Unlock()
	if id := frame.Data.ModelAttempt; id > 0 {
		if at, ok := run.entries[id]; ok {
			run.frames[at] = nil
		}
		run.entries[id] = len(run.frames)
	}
	run.frames = append(run.frames, bytes.Clone(line))
	run.notify()
}

// finish 标记任务结束。
func (run *agentRun) finish() {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.done, run.finished = true, time.Now()
	run.notify()
}

// active 报告任务是否仍在执行。
func (run *agentRun) active() bool {
	run.mu.Lock()
	defer run.mu.Unlock()
	return !run.done
}

// next 返回 cursor 之后的进度、新的位置、是否已结束，以及下一次更新的通知。
func (run *agentRun) next(cursor int) ([][]byte, int, bool, <-chan struct{}) {
	run.mu.Lock()
	defer run.mu.Unlock()
	return slices.Clone(run.frames[cursor:]), len(run.frames), run.done, run.changed
}

// agentRunWriter 把任务写出的响应收进 agentRun，使现有处理函数无需区分是否脱离连接。
type agentRunWriter struct {
	run     *agentRun
	pending []byte
}

func (w *agentRunWriter) Header() http.Header { return w.run.header }

func (w *agentRunWriter) WriteHeader(status int) { w.run.status = status }

// Write 按行保存进度流；普通响应整体保存。
func (w *agentRunWriter) Write(data []byte) (int, error) {
	if !strings.HasPrefix(w.run.header.Get("Content-Type"), previewStreamType) {
		w.run.plain = append(w.run.plain, data...)
		return len(data), nil
	}
	w.pending = append(w.pending, data...)
	for {
		end := bytes.IndexByte(w.pending, '\n')
		if end < 0 {
			return len(data), nil
		}
		w.run.append(w.pending[:end+1])
		w.pending = w.pending[end+1:]
	}
}

// Flush 与 SetWriteDeadline 供 http.ResponseController 调用：进度写入内存，没有连接可刷新，也没有写时限。
func (w *agentRunWriter) Flush() {}

func (w *agentRunWriter) SetWriteDeadline(time.Time) error { return nil }

// agentRuns 登记各账号进行中与待取回的任务，键为账号与任务地址。
type agentRuns struct {
	mu   sync.Mutex
	runs map[string]*agentRun
}

// find 返回指定任务；已结束且超过保留时间的任务顺带清除。
func (a *agentRuns) find(key string) *agentRun {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.prune()
	return a.runs[key]
}

// prune 清除过期的已结束任务，调用方须持有锁。
func (a *agentRuns) prune() {
	for key, run := range a.runs {
		run.mu.Lock()
		expired := run.done && time.Since(run.finished) > agentRunRetention
		run.mu.Unlock()
		if expired {
			delete(a.runs, key)
		}
	}
}

// claim 登记一个任务。相同内容的任务仍在执行时返回它并由调用方接上（重复点击或多个窗口不会重复执行）；
// 内容不同时停止旧任务。超过同时进行的数量时返回 false。
func (a *agentRuns) claim(key, user, digest string, cancel context.CancelCauseFunc) (run *agentRun, created, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.prune()
	if current := a.runs[key]; current != nil && current.active() {
		if current.digest == digest {
			return current, false, true
		}
		current.cancel(errRunSuperseded)
		delete(a.runs, key)
	}
	count := 0
	for _, other := range a.runs {
		if other.user == user && other.active() {
			count++
		}
	}
	if count >= agentRunsPerUser {
		return nil, false, false
	}
	if a.runs == nil {
		a.runs = map[string]*agentRun{}
	}
	run = newAgentRun(key, user, digest, cancel)
	a.runs[key] = run
	return run, true, true
}

// release 在结果送达后移除任务；同一地址已换成新任务时不受影响。
func (a *agentRuns) release(run *agentRun) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.runs[run.key] == run {
		delete(a.runs, run.key)
	}
}

// agentRunPath 返回可以脱离连接执行的任务地址（不含 /run 后缀）：已保存单元的润色与编排、已保存主题的预览。
func agentRunPath(parts []string) (path string, attach, ok bool) {
	if len(parts) == 6 && parts[5] == "run" {
		attach, parts = true, parts[:5]
	}
	if len(parts) != 5 || parts[3] == "" {
		return "", false, false
	}
	switch {
	case parts[2] == "scenes" && (parts[4] == "rule-optimization" || parts[4] == "rule-conclusion-preview"),
		parts[2] == "topics" && parts[4] == "effect-preview":
		return strings.Join(parts, "/"), attach, true
	}
	return "", false, false
}

// startAgentRun 启动（或接上相同内容的）任务，并把进度转发到当前连接。身份、来源与 CSRF 已由 adminRequest 校验，
// 任务内部仍以同一请求身份重新走完整的授权流程，结束前再次核对会话与数据授权。
func (s *Server) startAgentRun(rq *request, path string) error {
	raw, err := io.ReadAll(http.MaxBytesReader(rq.w, rq.r.Body, adminJSONLimit))
	if err != nil {
		return invalid("请求 JSON 格式或字段无效", "")
	}
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(rq.r.Context()))
	run, created, ok := s.agentRuns.claim(rq.account.user+"\x00"+path, rq.account.user, fingerprint(string(raw)), cancel)
	if !ok {
		cancel(nil)
		return issue(http.StatusTooManyRequests, "TOO_MANY_RUNS", "同时进行的任务已达上限，请等待已有任务完成或先停止其中一个。", "")
	}
	if !created {
		cancel(nil)
		s.relayAgentRun(rq, run)
		return nil
	}
	// 排空统计跟随任务而不是连接：断开后仍在执行的任务同样要等。
	if !s.tasksInFlight.begin() {
		cancel(nil)
		s.agentRuns.release(run)
		return errServiceUpdating()
	}
	inner := rq.r.Clone(ctx)
	inner.Body = io.NopCloser(bytes.NewReader(raw))
	go s.executeAgentRun(ctx, run, &request{w: &agentRunWriter{run: run}, r: inner, id: rq.id, detached: true})
	s.relayAgentRun(rq, run)
	return nil
}

// executeAgentRun 在后台执行任务，把结果写成与原接口一致的响应。
func (s *Server) executeAgentRun(ctx context.Context, run *agentRun, rq *request) {
	defer s.tasksInFlight.end()
	defer run.finish()
	defer run.cancel(nil)
	limited, stop := context.WithTimeout(ctx, agentRunLimit)
	defer stop()
	rq.r = rq.r.WithContext(limited)
	var (
		data   any
		status int
		err    error
	)
	func() {
		// 后台协程中的崩溃不会被 HTTP 服务兜住，须转为本次任务失败。
		defer func() {
			if cause := recover(); cause != nil {
				slog.Error("agent run crashed", "request_id", rq.id, "panic", cause)
				err = issue(500, "INTERNAL_ERROR", "本次任务意外中断，请重试。", "")
			}
		}()
		data, status, err = s.adminRequest(rq)
	}()
	switch cause := context.Cause(ctx); {
	case err == nil:
	case errors.Is(cause, errRunStopped):
		err = issue(409, "RUN_STOPPED", "已停止，本次没有生成新的结果。", "")
	case errors.Is(cause, errRunSuperseded):
		err = issue(409, "RUN_SUPERSEDED", "已按最新内容重新开始，本次结果不再使用。", "")
	}
	s.finishAdmin(rq, data, status, err)
}

// relayAgentRun 把任务从头到当前的进度及后续更新写到连接。连接断开只结束转发，不影响任务；
// 结果完整送达后任务从登记中移除。
func (s *Server) relayAgentRun(rq *request, run *agentRun) {
	rq.responded = true
	control := http.NewResponseController(rq.w)
	rq.w.Header().Set("Cache-Control", "no-store")
	cursor, streaming := 0, false
	for {
		frames, position, done, changed := run.next(cursor)
		cursor = position
		_ = control.SetWriteDeadline(time.Now().Add(agentRunWriteWindow))
		if position == 0 && done {
			// 没有进度的普通响应：沿用任务的状态码与内容类型。
			rq.w.Header().Set("Content-Type", run.header.Get("Content-Type"))
			if after := run.header.Get("Retry-After"); after != "" {
				rq.w.Header().Set("Retry-After", after)
			}
			rq.w.WriteHeader(max(run.status, http.StatusOK))
			if _, err := rq.w.Write(run.plain); err != nil || control.Flush() != nil {
				return
			}
			s.agentRuns.release(run)
			return
		}
		if len(frames) > 0 && !streaming {
			rq.w.Header().Set("Content-Type", previewStreamType+"; charset=utf-8")
			rq.w.Header().Set("X-Accel-Buffering", "no")
			streaming = true
		}
		for _, frame := range frames {
			if len(frame) == 0 {
				continue
			}
			if _, err := rq.w.Write(frame); err != nil {
				return
			}
		}
		if len(frames) > 0 && control.Flush() != nil {
			return
		}
		if done {
			if rq.r.Context().Err() == nil {
				s.agentRuns.release(run)
			}
			return
		}
		select {
		case <-changed:
		case <-rq.r.Context().Done():
			return
		}
	}
}

// resumeAgentRun 处理 GET 与 DELETE …/run：接回或停止当前账号在该对象上的任务。
// 接回前重新核对对象权限，撤权后不能再读取进度。
func (s *Server) resumeAgentRun(rq *request, parts []string, path string) (any, int, error) {
	run := s.agentRuns.find(rq.account.user + "\x00" + path)
	if rq.r.Method == http.MethodDelete {
		if run != nil {
			run.cancel(errRunStopped)
		}
		return body{"stopped": run != nil && run.active()}, 200, nil
	}
	if rq.r.Method != http.MethodGet {
		return nil, 0, missing()
	}
	tenant, err := s.store.load(rq.r.Context(), s.store.db, parts[1], false)
	if err != nil {
		return nil, 0, missing()
	}
	if !rq.canOpenScope(tenant) {
		return nil, 0, missing()
	}
	rq.tenant = tenant
	if rq.objectAccess(tenant.Resources[parts[2]][parts[3]]) != "edit" {
		return nil, 0, denied()
	}
	if run == nil {
		return body{"active": false}, 200, nil
	}
	s.relayAgentRun(rq, run)
	return nil, 0, nil
}
