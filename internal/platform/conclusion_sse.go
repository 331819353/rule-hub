package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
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
			markup:  sec.markup,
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

// conclusionAnswerText converts model text to the HTML answer: inline HTML is
// kept as authored (callers sanitize with their allowlist) and newlines become
// <br>, matching the Pi agent's streamed message fragments.
func conclusionAnswerText(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return strings.ReplaceAll(text, "\n", "<br>")
}

// conclusionAnswerHTML renders the conclusion as the HTML answer carried by
// message_end. The markup mirrors assistant/src/conclusion-html-stream.ts so a
// platform-generated answer looks the same as one streamed by the Pi agent:
// <h3> title, one <section> per block with an <h4> heading and <p> paragraphs,
// a <ul> list or a <table> with <thead>/<tbody>.
func conclusionAnswerHTML(c conclusionPayload) string {
	var out strings.Builder
	if c.Title != "" {
		out.WriteString("<h3>" + conclusionAnswerText(c.Title) + "</h3>")
	}
	for _, sec := range conclusionPayloadFromReport(&topicConclusionReport{Title: c.Title, Sections: c.Sections}).Sections {
		out.WriteString("<section>")
		if sec.Heading != "" {
			out.WriteString("<h4>" + conclusionAnswerText(sec.Heading) + "</h4>")
		}
		switch sec.Layout {
		case "table":
			if len(sec.Columns) == 0 && len(sec.Rows) == 0 {
				break
			}
			out.WriteString("<table>")
			if len(sec.Columns) > 0 {
				out.WriteString("<thead><tr>")
				for _, column := range sec.Columns {
					out.WriteString("<th>" + conclusionAnswerText(column) + "</th>")
				}
				out.WriteString("</tr></thead>")
			}
			if len(sec.Rows) > 0 {
				out.WriteString("<tbody>")
				for _, row := range sec.Rows {
					out.WriteString("<tr>")
					for _, cell := range row {
						out.WriteString("<td>" + conclusionAnswerText(cell) + "</td>")
					}
					out.WriteString("</tr>")
				}
				out.WriteString("</tbody>")
			}
			out.WriteString("</table>")
		case "bullets":
			if len(sec.Items) == 0 {
				break
			}
			out.WriteString("<ul>")
			for _, item := range sec.Items {
				out.WriteString("<li>" + conclusionAnswerText(item) + "</li>")
			}
			out.WriteString("</ul>")
		default:
			for _, item := range sec.Items {
				out.WriteString("<p>" + conclusionAnswerText(item) + "</p>")
			}
		}
		out.WriteString("</section>")
	}
	return out.String()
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

// conclusionRelay forwards the Pi agent's SSE output to the conclusion API
// caller. The public stream carries only `message` events: those blocks are
// written unchanged as they arrive; Pi's internal message_end ends the stream
// silently and an error is rewritten as a message with the error text.
type conclusionRelay interface {
	// RelayEvent writes one complete SSE event block (including its trailing
	// blank line) to the caller. "message_end" and "error" end the response.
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
	// typed 表示调用方请求的是数据或图表，失败时另附机器可读的错误。
	typed bool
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

func (st *conclusionSSEStream) sendEvent(event string, data body) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.sendEventLocked(event, data)
}

// sendEventLocked writes one public SSE event as a single `data:` line whose
// JSON object names the event in its "event" field (no SSE `event:` line).
func (st *conclusionSSEStream) sendEventLocked(event string, data body) error {
	if st.closed {
		return nil
	}
	payload := body{"event": event}
	for key, value := range data {
		if key != "event" {
			payload[key] = value
		}
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(st.w, "data: %s\n\n", encoded); err != nil {
		return err
	}
	_ = http.NewResponseController(st.w).Flush()
	return nil
}

// SendStatus accepts progress updates from the analysis pipeline but writes
// nothing: the public stream carries only `message` events, and keep-alive
// comments keep the connection open while units are analysed.
func (st *conclusionSSEStream) SendStatus(conclusionStatus) error {
	return nil
}

// RelayEvent passes one Pi SSE event block to the caller. Only `message`
// blocks are written (unchanged) and flushed; Pi's terminal message_end
// closes the stream without output, and a terminal error is written as a
// message carrying the error text. Once closed, later platform writes
// (heartbeats, finishConclusion, finishError) become no-ops.
func (st *conclusionSSEStream) RelayEvent(event string, block []byte) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.closed {
		return nil
	}
	st.relayed = true
	switch event {
	case "message":
		if _, err := st.w.Write(block); err != nil {
			return err
		}
		_ = http.NewResponseController(st.w).Flush()
	case "message_end":
		st.closed = true
	case "error":
		var failure struct{ Message string }
		if value, ok := bytes.CutPrefix(bytes.TrimSpace(block), []byte("data:")); ok {
			_ = json.Unmarshal(bytes.TrimSpace(value), &failure)
		}
		err := st.sendEventLocked("message", body{"answer": conclusionErrorAnswer(failure.Message)})
		st.closed = true
		return err
	}
	return nil
}

// conclusionErrorAnswer renders a runtime failure as the HTML answer of the
// only event type the public stream carries.
func conclusionErrorAnswer(message string) string {
	if strings.TrimSpace(message) == "" {
		message = "分析结果暂未生成"
	}
	return "<p>" + html.EscapeString(message) + "，请稍后重试。</p>"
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
	// Platform-generated conclusions (empty data, execution replay) are
	// delivered as one message with the full HTML answer; closing the
	// connection marks the end of the stream.
	err := st.sendEvent("message", body{"answer": conclusionAnswerHTML(normalized)})
	st.mu.Lock()
	st.closed = true
	st.mu.Unlock()
	return err
}

func (st *conclusionSSEStream) finishError(err error) {
	st.stopHeartbeat()
	p := asProblem(err)
	event := body{"answer": conclusionErrorAnswer(p.Message)}
	if st.typed {
		event["error"] = body{"code": p.Code, "message": p.Message}
	}
	_ = st.sendEvent("message", event)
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
