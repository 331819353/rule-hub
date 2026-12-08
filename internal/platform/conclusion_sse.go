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

type conclusionStreamDelta struct {
	Type        string `json:"type"`
	Delta       string `json:"delta,omitempty"`
	Index       *int   `json:"index,omitempty"`
	ItemIndex   *int   `json:"itemIndex,omitempty"`
	ColumnIndex *int   `json:"columnIndex,omitempty"`
	RowIndex    *int   `json:"rowIndex,omitempty"`
	Layout      string `json:"layout,omitempty"`
}

type conclusionDeltaSink interface {
	SendDelta(delta conclusionStreamDelta) error
	SendReset(reason string) error
}

type conclusionDeltaSinkKey struct{}

func withConclusionDeltaSink(ctx context.Context, sink conclusionDeltaSink) context.Context {
	if sink == nil {
		return ctx
	}
	return context.WithValue(ctx, conclusionDeltaSinkKey{}, sink)
}

func withoutConclusionDeltaSink(ctx context.Context) context.Context {
	return context.WithValue(ctx, conclusionDeltaSinkKey{}, nil)
}

func conclusionDeltaSinkFromContext(ctx context.Context) conclusionDeltaSink {
	if ctx == nil {
		return nil
	}
	sink, _ := ctx.Value(conclusionDeltaSinkKey{}).(conclusionDeltaSink)
	return sink
}

// streamingHTMLSanitizer buffers partial inline HTML tags across token chunks
// and enforces the same tag/class/style allowlist as sanitizeConclusionInlineHTML,
// so streaming deltas never flash raw half-tags or emit unsafe HTML.
type streamingHTMLSanitizer struct {
	pending     string
	stack       []string
	discardTag  string
	discardNest int
}

const maxPendingHTMLTagBytes = 512

func newStreamingHTMLSanitizer() *streamingHTMLSanitizer {
	return &streamingHTMLSanitizer{}
}

func (s *streamingHTMLSanitizer) Push(chunk string) string {
	if chunk == "" {
		return ""
	}
	s.pending += chunk
	var out strings.Builder
	i, n := 0, len(s.pending)
	for i < n {
		if s.pending[i] != '<' {
			next := strings.IndexByte(s.pending[i:], '<')
			var seg string
			if next == -1 {
				seg = s.pending[i:]
				i = n
			} else {
				seg = s.pending[i : i+next]
				i += next
			}
			if s.discardTag == "" {
				out.WriteString(seg)
			}
			continue
		}

		// Need at least 1 character after '<' to distinguish literal "< 80%" from a tag.
		if i+1 == n {
			break
		}

		// HTML comment: <!-- ... -->
		if s.pending[i+1] == '!' {
			if n-i < 4 {
				if strings.HasPrefix("<!--", s.pending[i:]) {
					break
				}
			} else if strings.HasPrefix(s.pending[i:], "<!--") {
				end := strings.Index(s.pending[i+4:], "-->")
				if end == -1 {
					if n-i < maxPendingHTMLTagBytes {
						break
					}
					i = n
					break
				}
				i = i + 4 + end + 3
				continue
			}
		}

		nextChar := s.pending[i+1]
		if !isASCIILetter(nextChar) && nextChar != '/' {
			// Literal comparison like "< 90%" or "<90%".
			if s.discardTag == "" {
				out.WriteByte('<')
			}
			i++
			continue
		}

		end := findTagEnd(s.pending, i+1)
		if end == -1 {
			if n-i < maxPendingHTMLTagBytes {
				break
			}
			// Excessively long unclosed '<': treat '<' as literal and advance.
			if s.discardTag == "" {
				out.WriteByte('<')
			}
			i++
			continue
		}

		s.processTag(&out, s.pending[i+1:end])
		i = end + 1
	}
	s.pending = s.pending[i:]
	return out.String()
}

func (s *streamingHTMLSanitizer) processTag(out *strings.Builder, inner string) {
	pos := 0
	closing := false
	if pos < len(inner) && inner[pos] == '/' {
		closing = true
		pos++
	}
	nameStart := pos
	for pos < len(inner) && isTagNameChar(inner[pos]) {
		pos++
	}
	rawName := strings.ToLower(inner[nameStart:pos])
	if rawName == "" {
		return
	}

	if s.discardTag != "" {
		if rawName == s.discardTag {
			if closing {
				s.discardNest--
				if s.discardNest <= 0 {
					s.discardTag = ""
					s.discardNest = 0
				}
			} else {
				s.discardNest++
			}
		}
		return
	}

	if !closing && dangerousHTMLBlockTags[rawName] {
		s.discardTag = rawName
		s.discardNest = 1
		return
	}

	tag, allowed := canonicalConclusionTag(rawName)
	if !allowed {
		return
	}

	if closing {
		for k := len(s.stack) - 1; k >= 0; k-- {
			if s.stack[k] == tag {
				for m := len(s.stack) - 1; m >= k; m-- {
					out.WriteString("</")
					out.WriteString(s.stack[m])
					out.WriteByte('>')
				}
				s.stack = s.stack[:k]
				return
			}
		}
		return
	}

	if len(s.stack) >= maxConclusionHTMLDepth {
		return
	}
	attrRaw := strings.TrimSpace(inner[pos:])
	selfClosing := strings.HasSuffix(attrRaw, "/")
	attrs := parseTagAttributes(attrRaw)
	out.WriteByte('<')
	out.WriteString(tag)
	if cls := sanitizeConclusionClasses(attrs["class"]); cls != "" {
		out.WriteString(` class="`)
		out.WriteString(cls)
		out.WriteByte('"')
	}
	if style := sanitizeConclusionStyle(attrs["style"]); style != "" {
		out.WriteString(` style="`)
		out.WriteString(style)
		out.WriteByte('"')
	}
	out.WriteByte('>')
	if selfClosing {
		out.WriteString("</")
		out.WriteString(tag)
		out.WriteByte('>')
		return
	}
	s.stack = append(s.stack, tag)
}

func (s *streamingHTMLSanitizer) Flush() string {
	var out strings.Builder
	if s.discardTag == "" && s.pending == "<" {
		out.WriteByte('<')
	}
	s.pending = ""
	for k := len(s.stack) - 1; k >= 0; k-- {
		out.WriteString("</")
		out.WriteString(s.stack[k])
		out.WriteByte('>')
	}
	s.stack = nil
	s.discardTag = ""
	s.discardNest = 0
	return out.String()
}

type conclusionSSEStream struct {
	mu              sync.Mutex
	w               http.ResponseWriter
	started         bool
	closed          bool
	stopHB          func()
	streamedDeltas  bool
	writingNotified bool
	activeField     string
	activeMeta      conclusionStreamDelta
	htmlSanitizer   *streamingHTMLSanitizer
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

func deltaFieldKey(delta conclusionStreamDelta) (string, bool) {
	switch delta.Type {
	case "title":
		return "title", true
	case "section_heading":
		if delta.Index == nil || *delta.Index < 0 {
			return "", false
		}
		return fmt.Sprintf("heading:%d", *delta.Index), true
	case "section_item":
		if delta.Index == nil || *delta.Index < 0 || delta.ItemIndex == nil || *delta.ItemIndex < 0 {
			return "", false
		}
		return fmt.Sprintf("item:%d:%d", *delta.Index, *delta.ItemIndex), true
	case "section_column":
		if delta.Index == nil || *delta.Index < 0 || delta.ColumnIndex == nil || *delta.ColumnIndex < 0 {
			return "", false
		}
		return fmt.Sprintf("col:%d:%d", *delta.Index, *delta.ColumnIndex), true
	case "section_cell":
		if delta.Index == nil || *delta.Index < 0 || delta.RowIndex == nil || *delta.RowIndex < 0 || delta.ColumnIndex == nil || *delta.ColumnIndex < 0 {
			return "", false
		}
		return fmt.Sprintf("cell:%d:%d:%d", *delta.Index, *delta.RowIndex, *delta.ColumnIndex), true
	default:
		return "", false
	}
}

func (st *conclusionSSEStream) flushActiveDeltaLocked() error {
	if st.htmlSanitizer == nil {
		return nil
	}
	tail := st.htmlSanitizer.Flush()
	st.htmlSanitizer = nil
	meta := st.activeMeta
	st.activeField = ""
	st.activeMeta = conclusionStreamDelta{}
	if tail == "" {
		return nil
	}
	meta.Delta = tail
	st.streamedDeltas = true
	return st.sendEventLocked("delta", meta)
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

func (st *conclusionSSEStream) notifyWritingLocked() error {
	if st.writingNotified {
		return nil
	}
	st.writingNotified = true
	return st.sendEventLocked("status", body{
		"stage":   "writing",
		"message": "正在撰写最终结论…",
	})
}

func (st *conclusionSSEStream) SendDelta(delta conclusionStreamDelta) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.closed {
		return nil
	}
	if delta.Type == "section_layout" {
		if delta.Index == nil || *delta.Index < 0 {
			return nil
		}
		switch delta.Layout {
		case "paragraphs", "bullets", "table":
		default:
			return nil
		}
		if err := st.notifyWritingLocked(); err != nil {
			return err
		}
		if err := st.flushActiveDeltaLocked(); err != nil {
			return err
		}
		st.streamedDeltas = true
		return st.sendEventLocked("delta", conclusionStreamDelta{
			Type:   "section_layout",
			Index:  delta.Index,
			Layout: delta.Layout,
		})
	}

	fieldKey, ok := deltaFieldKey(delta)
	if !ok || delta.Delta == "" {
		return nil
	}
	if err := st.notifyWritingLocked(); err != nil {
		return err
	}
	if fieldKey != st.activeField {
		if err := st.flushActiveDeltaLocked(); err != nil {
			return err
		}
		st.activeField = fieldKey
		st.activeMeta = delta
		st.activeMeta.Delta = ""
		st.htmlSanitizer = newStreamingHTMLSanitizer()
	}
	clean := st.htmlSanitizer.Push(delta.Delta)
	if clean == "" {
		return nil
	}
	out := st.activeMeta
	out.Delta = clean
	st.streamedDeltas = true
	return st.sendEventLocked("delta", out)
}

func (st *conclusionSSEStream) SendReset(reason string) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.activeField = ""
	st.activeMeta = conclusionStreamDelta{}
	st.htmlSanitizer = nil
	st.writingNotified = false
	if st.closed || !st.streamedDeltas {
		return nil
	}
	st.streamedDeltas = false
	if reason == "" {
		reason = "retry"
	}
	if err := st.sendEventLocked("reset", body{"reason": reason}); err != nil {
		return err
	}
	return st.sendEventLocked("status", body{
		"stage":   "retrying",
		"message": "结论校验未通过，正在重新生成…",
	})
}

func (st *conclusionSSEStream) finishConclusion(c conclusionPayload) error {
	st.stopHeartbeat()
	st.mu.Lock()
	if err := st.flushActiveDeltaLocked(); err != nil {
		st.mu.Unlock()
		return err
	}
	st.mu.Unlock()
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
	st.mu.Lock()
	st.activeField = ""
	st.activeMeta = conclusionStreamDelta{}
	st.htmlSanitizer = nil
	st.mu.Unlock()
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
