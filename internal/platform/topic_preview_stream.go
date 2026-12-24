package platform

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

const previewStreamType = "application/x-ndjson"

type previewStream struct {
	// mu serializes frames, because datasets of one preview are processed
	// concurrently and each reports its own progress on this stream.
	mu        sync.Mutex
	w         http.ResponseWriter
	requestID string
	started   bool
	// entries 记录每条流式日志在当前步骤首次出现的时间，由 mu 保护。
	entries map[int]streamEntry
}

// streamEntry 是一条流式日志所在的步骤及其开始时间。
type streamEntry struct {
	step string
	at   time.Time
}

// entryStart 返回流式日志在当前步骤的开始时间。同一条日志反复更新时只保留最新一行，
// 页面需要它才能算出步骤真实耗时；换到新步骤时重新计时，没有步骤标识时沿用原步骤。
func (stream *previewStream) entryStart(id int, step string, now time.Time) time.Time {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if stream.entries == nil {
		stream.entries = map[int]streamEntry{}
	}
	entry, ok := stream.entries[id]
	if !ok || step != "" && step != entry.step {
		entry = streamEntry{step: step, at: now}
		stream.entries[id] = entry
	}
	return entry.at
}

// acceptPreviewStream lets an authorized preview opt into flushed updates on its
// existing request. The final result uses JSON until the first update is written.
func (rq *request) acceptPreviewStream() {
	rq.w.Header().Add("Vary", "Accept")
	if rq.r.Header.Get("Accept") == previewStreamType {
		rq.previewStream = &previewStream{w: rq.w, requestID: rq.id}
	}
}

// sendData flushes one intermediate update through the browser and reverse proxy.
func (stream *previewStream) sendData(data body) error {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if !stream.started {
		stream.w.Header().Set("Content-Type", previewStreamType+"; charset=utf-8")
		stream.w.Header().Set("Cache-Control", "no-store")
		stream.w.Header().Set("X-Accel-Buffering", "no")
		stream.started = true
	}
	if err := json.NewEncoder(stream.w).Encode(body{"type": "data", "data": data}); err != nil {
		return err
	}
	return http.NewResponseController(stream.w).Flush()
}

// finish preserves the result or its original API error after headers were sent.
func (stream *previewStream) finish(data any, err error) {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	frame := body{"type": "complete", "data": data}
	if err != nil {
		p := asProblem(err)
		logFailure(stream.requestID, p)
		frame = body{"type": "error", "status": p.Status, "requestId": stream.requestID, "error": p}
	}
	_ = json.NewEncoder(stream.w).Encode(frame)
}
