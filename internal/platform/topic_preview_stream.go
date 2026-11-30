package platform

import (
	"encoding/json"
	"net/http"
)

const topicPreviewStreamType = "application/x-ndjson"

type topicPreviewStream struct {
	w         http.ResponseWriter
	requestID string
	started   bool
}

func (stream *topicPreviewStream) sendData(data body) error {
	stream.w.Header().Set("Content-Type", topicPreviewStreamType+"; charset=utf-8")
	stream.w.Header().Set("Cache-Control", "no-store")
	stream.started = true
	if err := json.NewEncoder(stream.w).Encode(body{"type": "data", "data": data}); err != nil {
		return err
	}
	return http.NewResponseController(stream.w).Flush()
}

func (stream *topicPreviewStream) finish(data any, err error) {
	frame := body{"type": "complete", "data": data}
	if err != nil {
		p := asProblem(err)
		frame = body{"type": "error", "status": p.Status, "requestId": stream.requestID, "error": p}
	}
	_ = json.NewEncoder(stream.w).Encode(frame)
}
