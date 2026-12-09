package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"rulehub/internal/engine"
)

const (
	rulePolisherBudget      = 90 * time.Second
	rulePolisherOutputLimit = 128 << 10
	rulePolisherMaxAttempts = 2
)

// rulePolisher calls a dedicated fixed OpenAI-compatible Chat Completions model
// at temperature=0 to polish rule drafts into structured cards, conflicts and
// field dictionary notes without involving Pi Agent.
type rulePolisher struct {
	endpoint string
	model    string
	apiKey   string
	http     http.Client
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

const rulePolisherSystemPrompt = `你是 Rule Hub 的固定规则润色引擎。你的职责是将业务人员编写的逻辑规则草稿与样式规则草稿，结合各数据集的字段字典，整理为结构清晰、无歧义、可直接用于分析执行的中文业务规则，并检查规则冲突与字段核对提示。

严格遵守以下要求：
1. 只输出一个合法的 JSON 对象，不要包含任何 Markdown 代码块或额外解释文字。
2. 输出 JSON 结构必须包含且仅包含以下字段：
{
  "summary": "用简洁业务语言总结整体规则要点（可为空字符串）",
  "logicCards": [
    { "title": "卡片标题", "instruction": "润色后的明确业务执行指令", "sourceRuleIds": ["原始逻辑规则ID"],
      "assertions": [
        { "kind": "rows_match | rows_exclude | covers | total", "datasetId": "数据集ID", "description": "用业务语言说明检查什么",
          "conditions": [ { "field": "字段", "op": "eq", "value": "取值" } ], "match": "all | any",
          "resultField": "仅 total：加工结果中的字段名", "sourceField": "仅 total 求和：源数据字段", "metric": "仅 total：sum | count" }
      ] }
  ],
  "styleCards": [
    { "title": "卡片标题", "instruction": "润色后的明确样式呈现指令", "sourceRuleIds": ["原始样式规则ID"] }
  ],
  "changes": ["逐条说明本次润色做了哪些澄清、规范化或合并"],
  "conflicts": [
    { "sourceRuleIds": ["冲突规则ID1", "冲突规则ID2"], "message": "说明具体冲突点及修复建议" }
  ],
  "fieldNotes": [
    { "sourceRuleIds": ["相关规则ID"], "datasetIds": ["相关数据集ID"], "message": "对照字段字典发现的字段缺失、口径不匹配、枚举差异或与接口固有入参重复的提示" }
  ],
  "validationNotes": ["其他规则完整度或业务边界提醒（可选）"]
}
3. 覆盖约束（极其重要）：
   - 输入 drafts.logic 和 drafts.style 中每一条规则的 ruleId，都必须被覆盖：要么出现在对应分组（logic -> logicCards，style -> styleCards）的某张卡片的 sourceRuleIds 中，要么出现在 conflicts 的 sourceRuleIds 中。
   - logicCards 的 sourceRuleIds 只能引用 drafts.logic 中的 ruleId；styleCards 的 sourceRuleIds 只能引用 drafts.style 中的 ruleId。
   - 仅当多条规则属于同一分组且具有完全相同的数据集适用范围（datasetIds 与 excludedDatasetIds 完全一致）时，才可合并到同一张卡片；范围不同必须拆分为独立卡片。
4. 业务保真：
   - 完整保留原草稿中的阈值、比较方向、公式口径、维度和样式要求（含颜色、标签、加粗、字体/字号等呈现细节），不得擅自更改数值或编造不存在的指标。
   - 全部严格使用自然简体中文业务语言表达（不得输出繁体中文），不得泄露技术字段名（如 fieldId、datasetId）到业务结论说明中，也不要在卡片中输出 fieldBindings。
5. 字段核对（fieldNotes）：
   - 仅依据输入的 datasetFields 元数据进行只读核对：若规则提到的指标/维度在对应数据集字段字典中找不到合适字段，或枚举值明显不一致，或规则筛选条件已由接口 apiInputs 固有参数覆盖，则在 fieldNotes 中提醒业务人员。
   - 若某数据集标记 unavailable，则只按文本润色，不误报字段缺失。
6. 无冲突时 conflicts 返回空数组 []；无字段提示时 fieldNotes 返回空数组 []；无改动说明时 changes 返回空数组 []。
7. 规则断言（assertions，仅逻辑卡片）：
   - 目的：分析时由另一个执行者按卡片加工数据，平台用你写的断言独立核对加工是否符合规则原意。断言只描述规则要求的结果性质，不描述加工步骤。
   - 每张逻辑卡片按其适用的每个数据集给出 0–6 条断言，datasetId 必须是 datasetFields 中该卡片适用的数据集 ID；conditions、sourceField 的 field 必须使用该数据集 datasetFields 中的 field 原值（不要用 label），op 取 eq、ne、gt、gte、lt、lte、in、not_in、contains、not_contains、starts_with、ends_with、is_null、is_not_null（in/not_in 的 value 为数组）。所有断言都基于参与加工结果的原始数据行检查，分组汇总后同样有效。
   - 断言类型：
     - rows_match：参与结果的每一行原始数据都满足 conditions（用于规则中的筛选口径，如「只统计已结案工单」→ status eq 已结案）。
     - rows_exclude：参与结果的原始数据都不满足 conditions（用于排除要求，如「排除测试工单」）。
     - covers：输入中满足 conditions 的原始数据都被纳入结果（用于防止漏数，如「全部华东区域订单都要纳入」）；规则含取前 N、抽样或只看部分记录时不要使用。
     - total：结果字段 resultField 的合计，等于输入中满足 conditions 的原始数据按 sourceField 求和（metric=sum，默认）或计数（metric=count）。仅用于规则明确要求某个汇总量时（如「按区域汇总营收」→ resultField 写规则中的指标名称如「营收合计」，sourceField 写营收字段）；resultField 是加工结果中的列名，未知时写规则中的业务指标名称。
   - 只写规则文本能直接推出、且字段字典能支持的断言；规则含糊、字段缺失或数据集 unavailable 时不写断言，不要臆造取值、阈值或字段。`

type chatCompletionRequest struct {
	Model          string                  `json:"model"`
	Temperature    float64                 `json:"temperature"`
	ResponseFormat *chatResponseFormat     `json:"response_format,omitempty"`
	Messages       []chatCompletionMessage `json:"messages"`
}

type chatResponseFormat struct {
	Type string `json:"type"`
}

type chatCompletionMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatCompletionResponse struct {
	Choices []struct {
		Message struct {
			Content any `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    any    `json:"code"`
	} `json:"error,omitempty"`
}

func (p *rulePolisher) polish(ctx context.Context, input body, sent ruleDrafts, activity func(piActivity) error) (engine.RuleOptimization, error) {
	var zero engine.RuleOptimization
	userPayload, err := json.Marshal(input)
	if err != nil {
		return zero, err
	}
	if len(userPayload) > piInputLimit {
		return zero, issue(422, "PI_INPUT_TOO_LARGE", "规则草稿或字段字典超出处理上限", "")
	}
	requestID, _ := ctx.Value(piRequestIDKey{}).(string)
	var feedback string
	useJSONFormat := true
	var lastErr error
	for attempt := 1; attempt <= rulePolisherMaxAttempts; attempt++ {
		if attempt > 1 && activity != nil {
			if err := activity(piActivity{Stage: "retrying", Message: fmt.Sprintf("固定润色模型输出未通过校验，正在进行第 %d 次重试。", attempt)}); err != nil {
				return zero, err
			}
		}
		attemptCtx, cancel := context.WithTimeout(ctx, rulePolisherBudget)
		started := time.Now()
		rawContent, status, callErr := p.callChatCompletions(attemptCtx, requestID, string(userPayload), feedback, useJSONFormat)
		cancel()
		if callErr != nil {
			// Retry once without response_format if the provider rejected the parameter.
			if status == http.StatusBadRequest && useJSONFormat {
				useJSONFormat = false
				attempt--
				continue
			}
			lastErr = callErr
			slog.WarnContext(ctx, "rule polisher request failed", "request_id", requestID, "attempt", attempt,
				"error", callErr, "duration_ms", time.Since(started).Milliseconds())
			if attempt == rulePolisherMaxAttempts || !retryablePiFailure(callErr) || !waitPiRetry(ctx, rulePolisherBudget/2) {
				return zero, callErr
			}
			continue
		}
		if activity != nil {
			if err := activity(piActivity{Stage: "validating", Message: "正在核验规则润色结果的结构与适用范围。"}); err != nil {
				return zero, err
			}
		}
		candidate, parseFeedback, ok := parsePolisherOutput(rawContent, sent)
		if ok {
			return candidate, nil
		}
		lastErr = invalidPiOutput()
		feedback = parseFeedback
		slog.WarnContext(ctx, "rule polisher output rejected", "request_id", requestID, "attempt", attempt,
			"feedback", parseFeedback, "duration_ms", time.Since(started).Milliseconds())
		if attempt == rulePolisherMaxAttempts || !waitPiRetry(ctx, rulePolisherBudget/2) {
			return zero, lastErr
		}
	}
	if lastErr == nil {
		lastErr = invalidPiOutput()
	}
	return zero, lastErr
}

func (p *rulePolisher) callChatCompletions(ctx context.Context, requestID, userJSON, feedback string, useJSONFormat bool) (string, int, error) {
	messages := []chatCompletionMessage{
		{Role: "system", Content: rulePolisherSystemPrompt},
		{Role: "user", Content: userJSON},
	}
	if feedback != "" {
		messages = append(messages, chatCompletionMessage{
			Role:    "user",
			Content: "上一次输出未通过平台结构校验：" + feedback + "。请严格按 JSON 结构重新输出完整结果。",
		})
	}
	payload := chatCompletionRequest{
		Model:       p.model,
		Temperature: 0,
		Messages:    messages,
	}
	if useJSONFormat {
		payload.ResponseFormat = &chatResponseFormat{Type: "json_object"}
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(encoded))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if p.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	if requestID != "" {
		req.Header.Set("X-Request-ID", requestID)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return "", 0, piTransportFailure(err)
	}
	defer resp.Body.Close()
	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, int64(rulePolisherOutputLimit)+1))
	if err != nil {
		return "", resp.StatusCode, piTransportFailure(err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", resp.StatusCode, polisherHTTPFailure(resp.StatusCode)
	}
	if len(bodyBytes) > rulePolisherOutputLimit {
		return "", resp.StatusCode, invalidPiOutput()
	}
	var parsed chatCompletionResponse
	if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
		return "", resp.StatusCode, invalidPiOutput()
	}
	if parsed.Error != nil {
		return "", resp.StatusCode, issue(503, "PI_PROTOCOL_ERROR", "规则润色模型返回错误", "")
	}
	if len(parsed.Choices) == 0 {
		return "", resp.StatusCode, invalidPiOutput()
	}
	content := extractChatMessageText(parsed.Choices[0].Message.Content)
	if strings.TrimSpace(content) == "" {
		return "", resp.StatusCode, invalidPiOutput()
	}
	return content, resp.StatusCode, nil
}

func polisherHTTPFailure(status int) error {
	switch {
	case status == http.StatusGatewayTimeout || status == http.StatusRequestTimeout:
		return piTransportFailure(context.DeadlineExceeded)
	case status == http.StatusTooManyRequests:
		return issue(503, "PI_RATE_LIMIT", "规则润色服务当前较忙", "")
	case status >= 500:
		return issue(502, "PI_RUN_FAILED", "规则润色暂未生成", "")
	default:
		return issue(503, "PI_PROTOCOL_ERROR", "规则润色模型调用失败", "")
	}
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
	for _, group := range [][]engine.RuleCard{result.LogicCards, result.StyleCards} {
		for i := range group {
			group[i].FieldBindings = nil
		}
	}
	// Scopes are inherited with the assertions set aside, so each assertion is
	// then checked against the scope its card will actually have; an unusable
	// assertion is dropped rather than failing the whole polish.
	held := make([][]engine.RuleAssertion, len(result.LogicCards))
	for i := range result.LogicCards {
		held[i], result.LogicCards[i].Assertions = result.LogicCards[i].Assertions, nil
	}
	for i := range result.StyleCards {
		result.StyleCards[i].Assertions = nil
	}
	if !result.InheritDatasetScopes(sent.Logic, sent.Style) {
		return engine.RuleOptimization{}, "每条启用草稿的 ruleId 必须被同分组的卡片或 conflicts 覆盖，且合并到同一卡片的规则必须具有相同数据集范围", false
	}
	for i := range result.LogicCards {
		result.LogicCards[i].Assertions = held[i]
	}
	result.DropInvalidAssertions()
	if !result.InheritDatasetScopes(sent.Logic, sent.Style) {
		return engine.RuleOptimization{}, "每条启用草稿的 ruleId 必须被同分组的卡片或 conflicts 覆盖，且合并到同一卡片的规则必须具有相同数据集范围", false
	}
	return result, "", true
}
