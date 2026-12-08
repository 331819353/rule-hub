package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const sseContentType = "text/event-stream"

// sseHeartbeatInterval controls how often SSE comment heartbeats are flushed
// while waiting for conclusion generation (overridable in unit tests).
var sseHeartbeatInterval = 10 * time.Second

// conclusionPayload is the canonical conclusion-only representation returned
// by external SSE events and execution retrieval endpoints.
type conclusionPayload struct {
	Title    string                 `json:"title"`
	Sections []topicConclusionBlock `json:"sections"`
}

func conclusionPayloadFromReport(report *topicConclusionReport) conclusionPayload {
	if report == nil {
		return conclusionPayload{Sections: []topicConclusionBlock{}}
	}
	sections := make([]topicConclusionBlock, 0, len(report.Sections))
	for _, sec := range report.Sections {
		layout := sec.Layout
		if layout == "" {
			layout = "paragraphs"
		}
		block := topicConclusionBlock{
			Heading: sec.Heading,
			Layout:  layout,
		}
		if layout == "table" {
			cols := sec.Columns
			if cols == nil {
				cols = []string{}
			}
			rows := sec.Rows
			if rows == nil {
				rows = [][]string{}
			}
			block.Columns = cols
			block.Rows = rows
		} else {
			items := sec.Items
			if items == nil {
				items = []string{}
			}
			block.Items = items
		}
		sections = append(sections, block)
	}
	return conclusionPayload{
		Title:    report.Title,
		Sections: sections,
	}
}

func emptyConclusionPayload(title string) conclusionPayload {
	return conclusionPayload{
		Title: strings.TrimSpace(title),
		Sections: []topicConclusionBlock{
			{
				Heading: "数据说明",
				Layout:  "paragraphs",
				Items:   []string{"当前检索条件下暂无匹配数据，未生成分析结论。"},
			},
		},
	}
}

func (c conclusionPayload) asBody() body {
	normalized := conclusionPayloadFromReport(&topicConclusionReport{
		Title:    c.Title,
		Sections: c.Sections,
	})
	return body{
		"title":    normalized.Title,
		"sections": normalized.Sections,
	}
}

// extractConclusionPayload reads a conclusionPayload from a stored execution
// result JSONB, supporting both the current conclusion-only format
// ({"title","sections"}) and legacy archived records containing
// "topicConclusion" or "sections[].unitConclusion".
func extractConclusionPayload(raw json.RawMessage) (conclusionPayload, bool) {
	if len(raw) == 0 {
		return conclusionPayload{}, false
	}
	var doc struct {
		Title           *string                `json:"title"`
		Sections        json.RawMessage        `json:"sections"`
		TopicConclusion *topicConclusionReport `json:"topicConclusion"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return conclusionPayload{}, false
	}
	if doc.TopicConclusion != nil {
		return conclusionPayloadFromReport(doc.TopicConclusion), true
	}
	if doc.Title != nil {
		var blocks []topicConclusionBlock
		if len(doc.Sections) > 0 {
			if err := json.Unmarshal(doc.Sections, &blocks); err != nil {
				return conclusionPayload{}, false
			}
		}
		return conclusionPayloadFromReport(&topicConclusionReport{
			Title:    *doc.Title,
			Sections: blocks,
		}), true
	}
	if len(doc.Sections) > 0 {
		var legacy []struct {
			UnitConclusion *topicConclusionReport `json:"unitConclusion"`
		}
		if err := json.Unmarshal(doc.Sections, &legacy); err == nil {
			for _, item := range legacy {
				if item.UnitConclusion != nil {
					return conclusionPayloadFromReport(item.UnitConclusion), true
				}
			}
		}
	}
	return conclusionPayload{}, false
}

type conclusionStatus struct {
	Stage     string `json:"stage"`
	Message   string `json:"message"`
	Completed int    `json:"completed,omitempty"`
	Total     int    `json:"total,omitempty"`
}

type conclusionStatusSink interface {
	SendStatus(status conclusionStatus) error
}

type conclusionStatusSinkKey struct{}

func withConclusionStatusSink(ctx context.Context, sink conclusionStatusSink) context.Context {
	if sink == nil {
		return ctx
	}
	return context.WithValue(ctx, conclusionStatusSinkKey{}, sink)
}

func conclusionStatusSinkFromContext(ctx context.Context) conclusionStatusSink {
	if ctx == nil {
		return nil
	}
	sink, _ := ctx.Value(conclusionStatusSinkKey{}).(conclusionStatusSink)
	return sink
}

// conclusionRelay forwards the Pi agent's own SSE events to the conclusion
// API caller without re-encoding them. The platform does not sanitize, merge
// or rewrite the agent's delta/reset/conclusion/done/error events; it only
// writes each complete event block to the caller as it arrives.
type conclusionRelay interface {
	// RelayEvent writes one complete SSE event block (including its trailing
	// blank line) to the caller. "done" and "error" end the response.
	RelayEvent(event string, block []byte) error
	// Relayed reports whether any agent event already reached the caller, after
	// which the platform can no longer retry the agent transparently.
	Relayed() bool
}

type conclusionRelayKey struct{}

// withConclusionRelay routes the Pi agent's SSE output for this run straight
// to the given caller stream.
func withConclusionRelay(ctx context.Context, relay conclusionRelay) context.Context {
	if relay == nil {
		return ctx
	}
	return context.WithValue(ctx, conclusionRelayKey{}, relay)
}

// withoutConclusionRelay keeps nested agent runs (unit conclusions gathered by
// a topic synthesis) from writing into the caller stream.
func withoutConclusionRelay(ctx context.Context) context.Context {
	return context.WithValue(ctx, conclusionRelayKey{}, nil)
}

// conclusionRelayFromContext returns the caller stream for this run, if any.
func conclusionRelayFromContext(ctx context.Context) conclusionRelay {
	if ctx == nil {
		return nil
	}
	relay, _ := ctx.Value(conclusionRelayKey{}).(conclusionRelay)
	return relay
}

type conclusionSSEStream struct {
	mu      sync.Mutex
	w       http.ResponseWriter
	started bool
	closed  bool
	stopHB  func()
	relayed bool
}

func newConclusionSSEStream(w http.ResponseWriter) *conclusionSSEStream {
	return &conclusionSSEStream{w: w}
}

func (st *conclusionSSEStream) start(deadline time.Duration) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.started {
		return
	}
	if deadline > 0 {
		_ = http.NewResponseController(st.w).SetWriteDeadline(time.Now().Add(deadline))
	}
	h := st.w.Header()
	h.Set("Content-Type", sseContentType+"; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	st.w.WriteHeader(http.StatusOK)
	_ = http.NewResponseController(st.w).Flush()
	st.started = true
}

func (st *conclusionSSEStream) startHeartbeat(ctx context.Context) {
	hbCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	st.mu.Lock()
	st.stopHB = func() {
		cancel()
		<-done
	}
	st.mu.Unlock()

	go func() {
		defer close(done)
		interval := sseHeartbeatInterval
		if interval <= 0 {
			interval = 10 * time.Second
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				st.mu.Lock()
				if st.closed {
					st.mu.Unlock()
					return
				}
				_ = http.NewResponseController(st.w).SetWriteDeadline(time.Now().Add(conclusionServiceBudget + 15*time.Second))
				_, err := fmt.Fprint(st.w, ": keep-alive\n\n")
				if err == nil {
					_ = http.NewResponseController(st.w).Flush()
				}
				st.mu.Unlock()
				if err != nil {
					return
				}
			}
		}
	}()
}

func (st *conclusionSSEStream) stopHeartbeat() {
	st.mu.Lock()
	stop := st.stopHB
	st.stopHB = nil
	st.mu.Unlock()
	if stop != nil {
		stop()
	}
}

func (st *conclusionSSEStream) sendEvent(event string, data any) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.sendEventLocked(event, data)
}

func (st *conclusionSSEStream) sendEventLocked(event string, data any) error {
	if st.closed {
		return nil
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(st.w, "event: %s\ndata: %s\n\n", event, encoded); err != nil {
		return err
	}
	_ = http.NewResponseController(st.w).Flush()
	return nil
}

func (st *conclusionSSEStream) SendStatus(status conclusionStatus) error {
	if strings.TrimSpace(status.Stage) == "" || strings.TrimSpace(status.Message) == "" {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.closed {
		return nil
	}
	payload := body{
		"stage":   status.Stage,
		"message": status.Message,
	}
	if status.Total > 0 {
		payload["completed"] = status.Completed
		payload["total"] = status.Total
	}
	return st.sendEventLocked("status", payload)
}

// RelayEvent writes one Pi SSE event block to the caller unchanged and flushes
// it. A terminal "done" or "error" event closes the stream so later platform
// writes (heartbeats, finishConclusion, finishError) become no-ops.
func (st *conclusionSSEStream) RelayEvent(event string, block []byte) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.closed {
		return nil
	}
	if _, err := st.w.Write(block); err != nil {
		return err
	}
	_ = http.NewResponseController(st.w).Flush()
	st.relayed = true
	if event == "done" || event == "error" {
		st.closed = true
	}
	return nil
}

// Relayed reports whether any Pi event has been written to the caller.
func (st *conclusionSSEStream) Relayed() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.relayed
}

func (st *conclusionSSEStream) finishConclusion(c conclusionPayload) error {
	st.stopHeartbeat()
	st.mu.Lock()
	closed := st.closed
	st.mu.Unlock()
	if closed {
		return nil
	}
	normalized := conclusionPayloadFromReport(&topicConclusionReport{
		Title:    c.Title,
		Sections: c.Sections,
	})
	if err := st.sendEvent("conclusion", body{"type": "title", "title": normalized.Title}); err != nil {
		return err
	}
	for i, sec := range normalized.Sections {
		eventData := body{
			"type":    "section",
			"index":   i,
			"heading": sec.Heading,
			"layout":  sec.Layout,
		}
		if sec.Layout == "table" {
			eventData["columns"] = sec.Columns
			eventData["rows"] = sec.Rows
		} else {
			eventData["items"] = sec.Items
		}
		if err := st.sendEvent("conclusion", eventData); err != nil {
			return err
		}
	}
	err := st.sendEvent("done", body{"done": true})
	st.mu.Lock()
	st.closed = true
	st.mu.Unlock()
	return err
}

func (st *conclusionSSEStream) finishError(err error) {
	st.stopHeartbeat()
	p := asProblem(err)
	_ = st.sendEvent("error", body{"code": p.Code, "message": p.Message})
	st.mu.Lock()
	st.closed = true
	st.mu.Unlock()
}

func acceptsSSE(r *http.Request) bool {
	if r == nil {
		return false
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), sseContentType)
}
