package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"rulehub/internal/engine"
)

const (
	// mcpRulePolishPath / mcpRulePolishDomain 是规则润色技能的 MCP 入口与会话域。
	mcpRulePolishPath   = "/internal/v1/mcp/rule-polish"
	mcpRulePolishDomain = "rule-polish"
	// rulePolishAttemptBudget 是润色技能单次运行的时长；技能最多运行两次。
	rulePolishAttemptBudget = 240 * time.Second
)

// rulePolishTask 是一次润色交给技能的全部输入：只有规则草稿、数据集名称、字段字典（含少量样例取值）
// 与参数定义，不含业务数据行。
type rulePolishTask struct {
	Title string
	Input body
	Sent  ruleDrafts
}

// rulePolishMCPHandler 为一次润色提供读取上下文与提交结果两个工具。提交由平台逐项校验，
// 通过后保存为本次润色结果；校验不通过时把具体问题退回给技能修正。
type rulePolishMCPHandler struct {
	task   rulePolishTask
	mu     sync.Mutex
	result *engine.RuleOptimization
}

// accepted 返回已通过校验的润色结果；尚未提交或未通过时返回 nil。
func (h *rulePolishMCPHandler) accepted() *engine.RuleOptimization {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.result == nil {
		return nil
	}
	copy := *h.result
	return &copy
}

// polishCardSchema 是三类规则卡片的结构；逻辑卡片另可带断言与表述断言（结构见技能说明）。
func polishCardSchema(style bool) body {
	categories := []string{engine.CardCalculation, engine.CardFilter, engine.CardDisplay}
	if style {
		categories = []string{engine.CardDisplay}
	}
	properties := body{
		"title":         body{"type": "string", "description": "卡片标题（业务语言）"},
		"category":      body{"type": "string", "enum": categories, "description": "calculation 计算规则、filter 过滤规则、display 展示规则"},
		"instruction":   body{"type": "string", "description": "润色后明确、无歧义的业务指令"},
		"sourceRuleIds": body{"type": "array", "items": body{"type": "string"}, "description": "来源草稿的 ruleId"},
	}
	if !style {
		properties["assertions"] = body{"type": "array", "items": body{"type": "object"}, "description": "可选：平台据此核对加工结果的断言"}
		properties["statements"] = body{"type": "array", "items": body{"type": "object"}, "description": "可选：平台据此核对结论表述的断言"}
	}
	return body{"type": "object", "properties": properties, "required": []string{"title", "category", "instruction", "sourceRuleIds"}}
}

// tools 列出润色域的工具。
func (h *rulePolishMCPHandler) tools() []mcpToolDefinition {
	notes := body{"type": "array", "items": body{"type": "string"}}
	return []mcpToolDefinition{
		{
			Name: "get_polish_context",
			Description: "读取本次润色任务：分析单元名称、逻辑规则草稿与样式规则草稿（ruleId、名称、指令、适用数据集）、" +
				"各数据集名称与字段字典（字段、业务标签、类型、少量样例取值、接口固有入参）以及可引用的参数。",
			InputSchema: body{"type": "object", "properties": body{}, "additionalProperties": false},
		},
		{
			Name: "submit_polished_rules",
			Description: "提交润色结果。每条启用草稿都要被同分组卡片（逻辑草稿 → logicCards，样式草稿 → styleCards）或 conflicts 覆盖；" +
				"每张卡片标注类别：计算规则 calculation、过滤规则 filter、展示规则 display（样式卡片只能是 display）。一条草稿同时含过滤与计算时拆成多张卡片。" +
				"平台校验覆盖、类别、适用范围与断言字段；未通过时按反馈修正后重新提交全部内容。",
			InputSchema: body{
				"type": "object",
				"properties": body{
					"summary":          body{"type": "string", "description": "用业务语言总结整体规则要点"},
					"logicCards":       body{"type": "array", "items": polishCardSchema(false)},
					"styleCards":       body{"type": "array", "items": polishCardSchema(true)},
					"changes":          notes,
					"conflicts":        body{"type": "array", "items": body{"type": "object", "properties": body{"sourceRuleIds": body{"type": "array", "items": body{"type": "string"}}, "message": body{"type": "string"}}, "required": []string{"sourceRuleIds", "message"}}},
					"fieldNotes":       body{"type": "array", "items": body{"type": "object", "properties": body{"sourceRuleIds": body{"type": "array", "items": body{"type": "string"}}, "datasetIds": body{"type": "array", "items": body{"type": "string"}}, "message": body{"type": "string"}}, "required": []string{"sourceRuleIds", "message"}}},
					"validationNotes":  notes,
					"statementContext": body{"type": "array", "items": body{"type": "object", "properties": body{"name": body{"type": "string"}, "description": body{"type": "string"}}, "required": []string{"name", "description"}}},
				},
				"required": []string{"logicCards", "styleCards", "changes", "conflicts"},
			},
		},
	}
}

// call 分派一次工具调用。
func (h *rulePolishMCPHandler) call(_ context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	switch name {
	case "get_polish_context":
		payload := body{"title": h.task.Title}
		for k, v := range h.task.Input {
			payload[k] = v
		}
		return mcpToolOK(payload)
	case "submit_polished_rules":
		return h.submit(rawArgs)
	default:
		return mcpToolError(body{"error": "unknown tool: " + name})
	}
}

// submit 先给出逐项可修正的问题（覆盖、分组、类别），再按平台既有规则校验结构、适用范围与断言。
func (h *rulePolishMCPHandler) submit(rawArgs json.RawMessage) mcpToolResult {
	if errs := polishSubmissionIssues(rawArgs, h.task.Sent); len(errs) > 0 {
		feedback := "润色结果未通过校验，请修正后重新提交全部内容：\n- " + strings.Join(errs, "\n- ")
		return mcpToolError(body{"accepted": false, "errors": errs, "feedback": feedback})
	}
	result, feedback, ok := parsePolisherOutput(string(rawArgs), h.task.Sent)
	if !ok {
		return mcpToolError(body{"accepted": false, "feedback": "润色结果未通过校验：" + feedback + "。请修正后重新提交全部内容。"})
	}
	h.mu.Lock()
	h.result = &result
	h.mu.Unlock()
	return mcpToolOK(body{"accepted": true, "conclusion": body{
		"logicCards": len(result.LogicCards), "styleCards": len(result.StyleCards), "conflicts": len(result.Conflicts),
	}})
}

// polishSubmissionIssues 列出提交中可以逐条指出的问题：卡片缺少字段或类别、类别与分组不符、
// 引用了不存在或其他分组的草稿、启用草稿未被覆盖。返回空表示交给结构校验继续检查。
func polishSubmissionIssues(rawArgs json.RawMessage, sent ruleDrafts) []string {
	var args struct {
		LogicCards []engine.RuleCard     `json:"logicCards"`
		StyleCards []engine.RuleCard     `json:"styleCards"`
		Conflicts  []engine.RuleConflict `json:"conflicts"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return []string{"JSON 参数格式错误：" + err.Error()}
	}
	group := map[string]string{}
	for _, r := range sent.Logic {
		group[r.RuleID] = "logic"
	}
	for _, r := range sent.Style {
		group[r.RuleID] = "style"
	}
	covered := map[string]bool{}
	var errs []string
	check := func(kind string, cards []engine.RuleCard) {
		for i, card := range cards {
			name := fmt.Sprintf("%s[%d]「%s」", map[string]string{"logic": "logicCards", "style": "styleCards"}[kind], i, card.Title)
			if strings.TrimSpace(card.Title) == "" || strings.TrimSpace(card.Instruction) == "" {
				errs = append(errs, name+"：标题与指令不能为空")
			}
			switch {
			case card.Category == "":
				errs = append(errs, name+"：缺少类别 category（calculation、filter 或 display）")
			case kind == "style" && card.Category != engine.CardDisplay:
				errs = append(errs, name+"：样式草稿只能润色为展示规则（display）")
			case !slices.Contains([]string{engine.CardCalculation, engine.CardFilter, engine.CardDisplay}, card.Category):
				errs = append(errs, name+"：类别只能是 calculation、filter 或 display")
			}
			if len(card.SourceRuleIDs) == 0 {
				errs = append(errs, name+"：缺少来源草稿 sourceRuleIds")
			}
			for _, id := range card.SourceRuleIDs {
				switch group[id] {
				case "":
					errs = append(errs, fmt.Sprintf("%s：%s 不是本次的规则草稿", name, id))
				case kind:
					covered[id] = true
				default:
					errs = append(errs, fmt.Sprintf("%s：%s 属于另一组草稿，逻辑草稿放 logicCards，样式草稿放 styleCards", name, id))
				}
			}
		}
	}
	check("logic", args.LogicCards)
	check("style", args.StyleCards)
	for _, c := range args.Conflicts {
		for _, id := range c.SourceRuleIDs {
			covered[id] = true
		}
	}
	for _, rules := range [][]engine.AgentRule{sent.Logic, sent.Style} {
		for _, r := range rules {
			if !covered[r.RuleID] {
				errs = append(errs, fmt.Sprintf("草稿 %s「%s」没有被任何卡片或冲突覆盖", r.RuleID, r.Name))
			}
		}
	}
	return errs
}

// runRulePolish 通过 DeerFlow 智能体运行规则润色技能，返回平台校验通过的润色结果。
// 技能只经 MCP 读取草稿与字段字典并提交结果，不接触业务数据行；运行过程推送到 activity。
func (s *Server) runRulePolish(ctx context.Context, meta mcpSessionMeta, task rulePolishTask, activity func(piActivity) error) (engine.RuleOptimization, error) {
	agent := s.skillAgent()
	if agent == nil {
		return engine.RuleOptimization{}, issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用规则润色智能体", "")
	}
	handler := &rulePolishMCPHandler{task: task}
	token, cleanup := s.mcp.register(mcpRulePolishDomain, meta, handler, 2*rulePolishAttemptBudget+time.Minute)
	defer cleanup()
	ctx = withoutConclusionRelay(ctx)
	ctx = context.WithValue(ctx, piBudgetKey{}, rulePolishAttemptBudget)
	ctx = context.WithValue(ctx, piBudgetAllowanceKey{}, time.Duration(0))
	reqBody := unifiedAgentRequest{
		Skill:          mcpRulePolishDomain,
		MCPURL:         s.mcpEndpointURL(mcpRulePolishDomain),
		ExecutionToken: token,
		Task:           &unifiedAgentTask{Title: task.Title, Mode: meta.Mode},
	}
	started := time.Now()
	var returned json.RawMessage
	err := agent.runSkillWithActivity(ctx, reqBody, &returned, activity, func() error {
		if handler.accepted() == nil {
			return invalidPiOutput()
		}
		return nil
	})
	slog.InfoContext(ctx, "rule polish run finished", "logic", len(task.Sent.Logic), "style", len(task.Sent.Style),
		"duration_ms", time.Since(started).Milliseconds(), "error", err)
	if result := handler.accepted(); result != nil {
		return *result, nil
	}
	if err == nil {
		err = invalidPiOutput()
	}
	return engine.RuleOptimization{}, err
}
