package platform

import (
	"encoding/json"
	"net/http"
	"sync"
)

const previewStreamType = "application/x-ndjson"

type previewStream struct {
	// mu serializes frames, because datasets of one preview are processed
	// concurrently and each reports its own progress on this stream.
	mu        sync.Mutex
	w         http.ResponseWriter
	requestID string
	started   bool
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
