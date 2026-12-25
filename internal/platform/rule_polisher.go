package platform

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"

	"rulehub/internal/engine"
)

// rulePolisher 是独立于智能体的固定模型客户端（OpenAI 兼容 Chat Completions，temperature=0）。
// 规则润色已改由 DeerFlow 规则润色技能完成（mcp_rule_polish.go）；断言复核由独立的规则复核技能
// 完成（mcp_rule_review.go）。这个固定模型只用于规则编制（plan_model.go）与旧版主题计划的综合。
type rulePolisher struct {
	endpoint string
	model    string
	apiKey   string
	http     http.Client
	// plainRequests 为真表示网关不认识思考开关，此后不再附带（见 send）。
	plainRequests atomic.Bool
}

func (s *Server) ConfigureRulePolisher(endpoint, model, apiKey string) error {
	endpoint = strings.TrimSpace(endpoint)
	model = strings.TrimSpace(model)
	apiKey = strings.TrimSpace(apiKey)
	if endpoint == "" && model == "" && apiKey == "" {
		return nil
	}
	if endpoint == "" || model == "" {
		return errors.New("RULEHUB_POLISH_MODEL_URL and RULEHUB_POLISH_MODEL (or RULEHUB_PI_MODEL_URL and RULEHUB_PI_MODEL) must both be set")
	}
	normalized, err := normalizeChatCompletionsURL(endpoint)
	if err != nil {
		return err
	}
	s.rulePolisher = &rulePolisher{
		endpoint: normalized,
		model:    model,
		apiKey:   apiKey,
		http: http.Client{
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	return nil
}

func normalizeChatCompletionsURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("rule polisher model URL must be an HTTP(S) base URL")
	}
	trimmed := strings.TrimRight(u.String(), "/")
	if strings.HasSuffix(trimmed, "/chat/completions") {
		return trimmed, nil
	}
	return trimmed + "/chat/completions", nil
}

// chatCompletionMessage 是一条对话消息。
type chatCompletionMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func extractChatMessageText(content any) string {
	switch typed := content.(type) {
	case string:
		return typed
	case []any:
		var out strings.Builder
		for _, part := range typed {
			if m, ok := part.(map[string]any); ok {
				if text, ok := m["text"].(string); ok {
					out.WriteString(text)
				}
			}
		}
		return out.String()
	default:
		return ""
	}
}

func stripJSONCodeFence(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if nl := strings.IndexByte(s, '\n'); nl >= 0 {
			s = s[nl+1:]
		}
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
		s = strings.TrimSpace(s)
	}
	if start := strings.IndexByte(s, '{'); start >= 0 {
		if end := strings.LastIndexByte(s, '}'); end > start {
			return s[start : end+1]
		}
	}
	return s
}

func parsePolisherOutput(raw string, sent ruleDrafts) (engine.RuleOptimization, string, bool) {
	cleaned := stripJSONCodeFence(raw)
	var result engine.RuleOptimization
	decoder := json.NewDecoder(strings.NewReader(cleaned))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&result); err != nil {
		// Retry decoding leniently if model added a benign metadata field, then sanitize.
		result = engine.RuleOptimization{}
		if err2 := json.Unmarshal([]byte(cleaned), &result); err2 != nil {
			return engine.RuleOptimization{}, "输出不是合法的 JSON 对象", false
		}
	}
	if result.LogicCards == nil {
		result.LogicCards = []engine.RuleCard{}
	}
	if result.StyleCards == nil {
		result.StyleCards = []engine.RuleCard{}
	}
	if result.Changes == nil {
		result.Changes = []string{}
	}
	if result.Conflicts == nil {
		result.Conflicts = []engine.RuleConflict{}
	}
	result.DraftFingerprint = ""
	// 先剔除不完整的数据集写法与修改建议：后面的范围校验会检查整份结果。
	result.DropInvalidMentions()
	result.DropInvalidAdvice()
	for _, group := range [][]engine.RuleCard{result.LogicCards, result.StyleCards} {
		for i := range group {
			group[i].FieldBindings = nil
		}
	}
	// Scopes are inherited with the assertions set aside, so each assertion is
	// then checked against the scope its card will actually have; an unusable
	// assertion is dropped rather than failing the whole polish.
	held := make([][]engine.RuleAssertion, len(result.LogicCards))
	heldStatements := make([][]engine.StatementAssertion, len(result.LogicCards))
	for i := range result.LogicCards {
		held[i], result.LogicCards[i].Assertions = result.LogicCards[i].Assertions, nil
		heldStatements[i], result.LogicCards[i].Statements = result.LogicCards[i].Statements, nil
	}
	for i := range result.StyleCards {
		result.StyleCards[i].Assertions = nil
		result.StyleCards[i].Statements = nil
	}
	if !result.InheritDatasetScopes(sent.Logic, sent.Style) {
		return engine.RuleOptimization{}, "每条启用草稿的 ruleId 必须被同分组的卡片或 conflicts 覆盖，且合并到同一卡片的规则必须具有相同数据集范围", false
	}
	for i := range result.LogicCards {
		result.LogicCards[i].Assertions = held[i]
		result.LogicCards[i].Statements = heldStatements[i]
	}
	// 丢弃的核对项不影响润色，但会减少可核对的内容，须留下记录供排查。
	if dropped := result.DropInvalidAssertions(); dropped > 0 {
		slog.Warn("rule polisher assertions invalid or over the limit", "dropped", dropped)
	}
	result.DropInvalidStatements()
	if !result.InheritDatasetScopes(sent.Logic, sent.Style) {
		return engine.RuleOptimization{}, "每条启用草稿的 ruleId 必须被同分组的卡片或 conflicts 覆盖，且合并到同一卡片的规则必须具有相同数据集范围", false
	}
	return result, "", true
}
