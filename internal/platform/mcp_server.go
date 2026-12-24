package platform

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	mcpRuleConfigPath       = "/internal/v1/mcp/rule-config"
	mcpAnalysisTopicPath    = "/internal/v1/mcp/analysis-topic"
	mcpRecomputePath        = "/internal/v1/mcp/recompute"
	mcpArbitrationPath      = "/internal/v1/mcp/arbitration"
	mcpRuleConfigDomain     = "rule-configuration"
	mcpAnalysisDomain       = "analysis-topic"
	mcpRecomputeDomain      = "recompute"
	mcpArbitrationDomain    = "arbitration"
	mcpProtocolVersion      = "2025-03-26"
	mcpDefaultTokenTTL      = 15 * time.Minute
	mcpRequestBodyLimit     = 512 << 10
	mcpSSEKeepaliveInterval = 15 * time.Second
)

type mcpToolDefinition struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	InputSchema body   `json:"inputSchema"`
	// Annotations 是给客户端的提示，如只读；内部工具不填。
	Annotations body `json:"annotations,omitempty"`
}

type mcpToolResult struct {
	Content           []mcpContentBlock `json:"content"`
	StructuredContent any               `json:"structuredContent,omitempty"`
	IsError           bool              `json:"isError,omitempty"`
}

type mcpContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mcpSessionMeta struct {
	TenantID      string
	Actor         string
	Mode          string // "preview" or "service"
	GrantScope    string
	ParamsDigest  string
	PinnedVersion int // 0 for draft
}

type mcpHandler interface {
	tools() []mcpToolDefinition
	call(ctx context.Context, name string, rawArgs json.RawMessage) mcpToolResult
}

type mcpExecutionSession struct {
	token     string
	domain    string
	meta      mcpSessionMeta
	handler   mcpHandler
	expiresAt time.Time
}

type mcpRegistry struct {
	mu       sync.RWMutex
	sessions map[string]*mcpExecutionSession
}

func (r *mcpRegistry) register(domain string, meta mcpSessionMeta, handler mcpHandler, ttl time.Duration) (string, func()) {
	if ttl <= 0 {
		ttl = mcpDefaultTokenTTL
	}
	token := "mcp_" + randomToken()
	now := time.Now().UTC()
	sess := &mcpExecutionSession{
		token:     token,
		domain:    domain,
		meta:      meta,
		handler:   handler,
		expiresAt: now.Add(ttl),
	}
	r.mu.Lock()
	if r.sessions == nil {
		r.sessions = map[string]*mcpExecutionSession{}
	}
	// Prune expired tokens opportunistically.
	for k, existing := range r.sessions {
		if now.After(existing.expiresAt) {
			delete(r.sessions, k)
		}
	}
	r.sessions[token] = sess
	r.mu.Unlock()
	return token, func() {
		r.mu.Lock()
		delete(r.sessions, token)
		r.mu.Unlock()
	}
}

func (r *mcpRegistry) lookup(token, domain string) (*mcpExecutionSession, bool) {
	if token == "" {
		return nil, false
	}
	r.mu.RLock()
	sess := r.sessions[token]
	r.mu.RUnlock()
	if sess == nil || sess.domain != domain || time.Now().UTC().After(sess.expiresAt) {
		return nil, false
	}
	return sess, true
}

func (s *Server) ConfigureInternalURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		s.internalURL = ""
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("RULEHUB_INTERNAL_URL must be an HTTP(S) base URL")
	}
	s.internalURL = strings.TrimRight(u.String(), "/")
	return nil
}

func (s *Server) mcpEndpointURL(domain string) string {
	base := s.internalURL
	if base == "" {
		base = "http://127.0.0.1:8080"
	}
	switch domain {
	case mcpAnalysisDomain:
		return base + mcpAnalysisTopicPath
	case mcpRecomputeDomain:
		return base + mcpRecomputePath
	case mcpArbitrationDomain:
		return base + mcpArbitrationPath
	case mcpRulePolishDomain:
		return base + mcpRulePolishPath
	case mcpRuleReviewDomain:
		return base + mcpRuleReviewPath
	case mcpOutputPlanDomain:
		return base + mcpOutputPlanPath
	case mcpProcessingPlanDomain:
		return base + mcpProcessingPlanPath
	case mcpChainRecomputeDomain:
		return base + mcpChainRecomputePath
	case mcpClaimCheckDomain:
		return base + mcpClaimCheckPath
	case mcpRevisionDomain:
		return base + mcpRevisionPath
	case mcpComposeDomain:
		return base + mcpComposePath
	case mcpScriptAuthorDomain:
		return base + mcpScriptAuthorPath
	}
	return base + mcpRuleConfigPath
}

func mcpToolOK(data any) mcpToolResult {
	encoded, _ := json.Marshal(data)
	return mcpToolResult{
		Content:           []mcpContentBlock{{Type: "text", Text: string(encoded)}},
		StructuredContent: data,
		IsError:           false,
	}
}

func mcpToolError(data any) mcpToolResult {
	encoded, _ := json.Marshal(data)
	return mcpToolResult{
		Content:           []mcpContentBlock{{Type: "text", Text: string(encoded)}},
		StructuredContent: data,
		IsError:           true,
	}
}

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

func writeJSONRPC(w http.ResponseWriter, status int, resp jsonRPCResponse) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
}

func acceptsEventStream(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream")
}

func writeJSONRPCSSEStream(w http.ResponseWriter, r *http.Request, id json.RawMessage, interval time.Duration, fn func(context.Context) mcpToolResult) {
	if interval <= 0 {
		interval = mcpSSEKeepaliveInterval
	}
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, ": keepalive\n\n")
	_ = rc.Flush()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	type toolOutcome struct {
		result mcpToolResult
		panic  any
	}
	done := make(chan toolOutcome, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- toolOutcome{panic: p}
			}
		}()
		done <- toolOutcome{result: fn(ctx)}
	}()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case out := <-done:
			if out.panic != nil {
				panic(out.panic)
			}
			encoded, err := json.Marshal(jsonRPCResponse{
				JSONRPC: "2.0",
				ID:      id,
				Result:  out.result,
			})
			if err != nil {
				encoded, _ = json.Marshal(jsonRPCResponse{
					JSONRPC: "2.0",
					ID:      id,
					Error:   &jsonRPCError{Code: -32603, Message: "failed to encode tool result"},
				})
			}
			_, _ = io.WriteString(w, "data: "+string(encoded)+"\n\n")
			_ = rc.Flush()
			return
		case <-ticker.C:
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil {
				cancel()
				return
			}
			if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
				cancel()
				return
			}
		case <-r.Context().Done():
			cancel()
			return
		}
	}
}

func (s *Server) serveMCP(w http.ResponseWriter, r *http.Request, domain string) {
	if domain == mcpAnalysisDomain {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(conclusionServiceBudget + 15*time.Second))
	} else {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(unitAnalysisMaxBudget + 15*time.Second))
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSONRPC(w, http.StatusMethodNotAllowed, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &jsonRPCError{Code: -32600, Message: "only POST is supported"},
		})
		return
	}
	auth := strings.Fields(r.Header.Get("Authorization"))
	if len(auth) != 2 || !strings.EqualFold(auth[0], "Bearer") {
		writeJSONRPC(w, http.StatusUnauthorized, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &jsonRPCError{Code: -32001, Message: "missing execution token"},
		})
		return
	}
	sess, ok := s.mcp.lookup(auth[1], domain)
	if !ok {
		writeJSONRPC(w, http.StatusUnauthorized, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &jsonRPCError{Code: -32001, Message: "invalid or expired execution token"},
		})
		return
	}
	s.serveMCPProtocol(w, r, "rulehub-mcp-"+domain, sess.handler)
}

// mcpDocumented 由带使用说明书的处理器实现：握手时返回简要说明，每个对象的说明书各是一个资源。
type mcpDocumented interface {
	instructions(ctx context.Context) string
	manuals(ctx context.Context) ([]body, error)
	readManual(ctx context.Context, uri string) (string, error)
}

// serveMCPProtocol 处理一次已通过鉴权的 JSON-RPC 请求，内部与对外的 MCP 端点共用。
func (s *Server) serveMCPProtocol(w http.ResponseWriter, r *http.Request, name string, handler mcpHandler) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, mcpRequestBodyLimit+1))
	if err != nil || len(raw) > mcpRequestBodyLimit {
		writeJSONRPC(w, http.StatusBadRequest, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &jsonRPCError{Code: -32700, Message: "request body too large or unreadable"},
		})
		return
	}
	var req jsonRPCRequest
	if err := json.Unmarshal(raw, &req); err != nil || req.JSONRPC != "2.0" || req.Method == "" {
		writeJSONRPC(w, http.StatusBadRequest, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &jsonRPCError{Code: -32600, Message: "invalid JSON-RPC 2.0 request"},
		})
		return
	}
	isNotification := len(req.ID) == 0 || string(req.ID) == "null"
	doc, documented := handler.(mcpDocumented)
	if documented && strings.HasPrefix(req.Method, "resources/") {
		result, rpcErr := mcpManualResource(r.Context(), doc, req)
		writeJSONRPC(w, http.StatusOK, jsonRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rpcErr})
		return
	}
	switch req.Method {
	case "notifications/initialized", "notifications/cancelled":
		w.WriteHeader(http.StatusAccepted)
		return
	case "initialize":
		result := body{
			"protocolVersion": negotiateMCPVersion(req.Params),
			"capabilities":    body{"tools": body{}},
			"serverInfo":      body{"name": name, "version": "1.0.0"},
		}
		if documented {
			result["capabilities"] = body{"tools": body{}, "resources": body{}}
			result["instructions"] = doc.instructions(r.Context())
		}
		writeJSONRPC(w, http.StatusOK, jsonRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: result})
		return
	case "ping":
		writeJSONRPC(w, http.StatusOK, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  body{},
		})
		return
	case "tools/list":
		writeJSONRPC(w, http.StatusOK, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  body{"tools": handler.tools()},
		})
		return
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || strings.TrimSpace(params.Name) == "" {
			writeJSONRPC(w, http.StatusOK, jsonRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &jsonRPCError{Code: -32602, Message: "tools/call requires name"},
			})
			return
		}
		for _, tool := range handler.tools() {
			if tool.Name == params.Name {
				params.Arguments = decodeEncodedArguments(params.Arguments, tool.InputSchema)
			}
		}
		if acceptsEventStream(r) {
			writeJSONRPCSSEStream(w, r, req.ID, s.mcpKeepaliveInterval, func(ctx context.Context) mcpToolResult {
				return handler.call(ctx, params.Name, params.Arguments)
			})
			return
		}
		result := handler.call(r.Context(), params.Name, params.Arguments)
		writeJSONRPC(w, http.StatusOK, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  result,
		})
		return
	default:
		if isNotification {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeJSONRPC(w, http.StatusOK, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &jsonRPCError{Code: -32601, Message: "method not found: " + req.Method},
		})
	}
}

// mcpProtocolVersions 是支持的协议版本，本端点用到的部分在各版本中相同。
var mcpProtocolVersions = []string{"2024-11-05", mcpProtocolVersion, "2025-06-18", "2025-11-25"}

// negotiateMCPVersion 沿用客户端请求的协议版本，不支持时返回默认版本，由客户端决定是否继续。
func negotiateMCPVersion(raw json.RawMessage) string {
	var params struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if json.Unmarshal(raw, &params) == nil && slices.Contains(mcpProtocolVersions, params.ProtocolVersion) {
		return params.ProtocolVersion
	}
	return mcpProtocolVersion
}

// mcpManualResource 处理资源请求，资源是各对象的使用说明书。
func mcpManualResource(ctx context.Context, doc mcpDocumented, req jsonRPCRequest) (any, *jsonRPCError) {
	switch req.Method {
	case "resources/list":
		resources, err := doc.manuals(ctx)
		if err != nil {
			return nil, &jsonRPCError{Code: -32603, Message: asProblem(err).Message}
		}
		return body{"resources": resources}, nil
	case "resources/templates/list":
		return body{"resourceTemplates": []body{{"uriTemplate": mcpManualPrefix + "{kind}/{code}", "name": "manual", "title": "对象使用说明书",
			"description": "一个数据集、分析单元或分析主题的参数、填写方式、调用示例与返回内容", "mimeType": "text/markdown"}}}, nil
	case "resources/read":
		var params struct {
			URI string `json:"uri"`
		}
		if json.Unmarshal(req.Params, &params) != nil {
			return nil, &jsonRPCError{Code: -32602, Message: "resources/read requires uri"}
		}
		text, err := doc.readManual(ctx, params.URI)
		if err != nil {
			p := asProblem(err)
			code := -32603
			if p.Status == http.StatusNotFound || p.Status == http.StatusForbidden || p.Status == http.StatusBadRequest {
				code = -32002
			}
			return nil, &jsonRPCError{Code: code, Message: p.Message}
		}
		return body{"contents": []body{{"uri": params.URI, "mimeType": "text/markdown", "text": text}}}, nil
	}
	return nil, &jsonRPCError{Code: -32601, Message: "method not found: " + req.Method}
}
