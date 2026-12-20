package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"rulehub/internal/engine"
)

// 规则复核：润色后由独立的 rule-review 技能只依据规则文字重新写出断言与判定逻辑，平台再与润色结果比较。
// 每次运行是新的会话，只下发规则文字、字段字典与参数，不含润色时写的断言，避免自己检查自己。
// 发现表述断言有问题时，修订仍交回 rule-polish 技能：断言格式只在那份技能说明中维护。

const (
	// mcpRuleReviewPath / mcpRuleReviewDomain 是规则复核技能的 MCP 入口与会话域。
	mcpRuleReviewPath   = "/internal/v1/mcp/rule-review"
	mcpRuleReviewDomain = "rule-review"
	// 复核任务：为数据加工写断言，或梳理结论表述的判定分支。
	reviewAssertions = "assertions"
	reviewBranches   = "branches"
)

// ruleReviewCard 是一条规则的复核结果，按任务填写 assertions 或 branches。
type ruleReviewCard struct {
	ID         string                 `json:"id"`
	Assertions []engine.RuleAssertion `json:"assertions"`
	Branches   []statementBranchSpec  `json:"branches"`
}

// ruleReviewHandler 为一次复核提供读取任务与提交两个工具。提交时核对字段与表达式，问题逐条退回修正。
type ruleReviewHandler struct {
	// request 是 get_review_request 返回的内容。
	request body
	task    string
	cards   []qualifyCard
	fields  map[string]optimizationDataset
	ctxVars []engine.StatementContextVar

	mu     sync.Mutex
	result map[string]ruleReviewCard
}

// accepted 返回按规则编号整理的复核结果，尚未提交时为 nil。
func (h *ruleReviewHandler) accepted() map[string]ruleReviewCard {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.result
}

// tools 列出复核域的工具，提交结构随任务而定。
func (h *ruleReviewHandler) tools() []mcpToolDefinition {
	text := func(description string) body { return body{"type": "string", "description": description} }
	item := body{"id": text("规则编号，如 L1"), "notes": text("可选：说明为什么没有写某项")}
	if h.task == reviewAssertions {
		item["assertions"] = body{"type": "array", "description": "没有筛选、排除或汇总口径时为空数组", "items": body{"type": "object", "properties": body{
			"kind":        body{"type": "string", "enum": []string{engine.AssertionRowsMatch, engine.AssertionRowsExclude, engine.AssertionCovers, engine.AssertionTotal}},
			"datasetId":   text("该规则适用的数据集 ID"),
			"description": text("一句业务描述"),
			"conditions":  body{"type": "array", "items": mcpFieldConditionSchema()},
			"match":       body{"type": "string", "enum": []string{"all", "any"}},
			"resultField": text("仅 total：结果中的合计列名"),
			"sourceField": text("仅 total 求和：被求和的字段"),
			"metric":      body{"type": "string", "enum": []string{"sum", "count"}},
		}, "required": []string{"kind", "datasetId", "description"}}}
	} else {
		item["branches"] = body{"type": "array", "description": "没有按条件区分输出时为空数组", "items": body{"type": "object", "properties": body{
			"group":       text("分组名，同组分支互斥"),
			"priority":    body{"type": "integer"},
			"when":        text("条件表达式；留空表示该组兜底"),
			"expect":      body{"type": "string", "enum": []string{engine.StatementPresent, engine.StatementAbsent}},
			"description": text("该分支输出什么"),
		}, "required": []string{"group", "priority", "expect", "description"}}}
	}
	return []mcpToolDefinition{
		{
			Name: "get_review_request",
			Description: "读取本次复核任务：task（assertions 或 branches）、cards（规则编号、标题、规则文字、适用数据集）、datasetFields（字段字典）、parameters（请求参数），" +
				"branches 任务另含 statementContext。收到过平台核对反馈时另含 findings（上一轮的断言与有问题的数据行）。",
			InputSchema: body{"type": "object", "properties": body{}, "additionalProperties": false},
		},
		{
			Name:        "submit_review",
			Description: "一次性提交 cards 中全部规则的复核结果。平台核对编号、字段与表达式，未通过时按反馈修正后重新提交全部规则。",
			InputSchema: body{"type": "object", "properties": body{"cards": body{"type": "array", "items": body{"type": "object", "properties": item, "required": []string{"id", h.task}}}}, "required": []string{"cards"}},
		},
	}
}

// call 分派一次工具调用。
func (h *ruleReviewHandler) call(_ context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	switch name {
	case "get_review_request":
		return mcpToolOK(h.request)
	case "submit_review":
		return h.submit(rawArgs)
	}
	return mcpToolError(body{"error": "unknown tool: " + name})
}

// submit 核对每条规则都有结果、断言可执行、条件表达式可解析。最后一次提交只保留有效内容，不再退回。
func (h *ruleReviewHandler) submit(rawArgs json.RawMessage) mcpToolResult {
	var input struct {
		Cards []ruleReviewCard `json:"cards"`
		Final bool             `json:"platformFinalSubmission"`
	}
	if err := json.Unmarshal(rawArgs, &input); err != nil {
		return mcpToolError(body{"accepted": false, "feedback": "参数格式错误：" + err.Error()})
	}
	given := map[string]ruleReviewCard{}
	for _, c := range input.Cards {
		given[strings.TrimSpace(c.ID)] = c
	}
	result := map[string]ruleReviewCard{}
	var issues []string
	for _, card := range h.cards {
		c, ok := given[card.ID]
		if !ok {
			issues = append(issues, fmt.Sprintf("缺少规则 %s", card.ID))
			continue
		}
		if h.task == reviewAssertions {
			valid := []engine.RuleAssertion{}
			for i, a := range c.Assertions {
				if kept := sanitizeReviewAssertion(card, a, h.fields); kept != nil {
					valid = append(valid, *kept)
				} else {
					issues = append(issues, fmt.Sprintf("规则 %s 的第 %d 条断言无效：请核对 kind、数据集、字段原值与运算符，比率和平均值不要写 total", card.ID, i+1))
				}
			}
			// 编号在单条整理后重新排列，与润色结果的编号方式一致。
			for i := range valid {
				valid[i].ID = fmt.Sprintf("a%d", i+1)
			}
			c.Assertions = valid
		} else {
			if c.Branches == nil {
				c.Branches = []statementBranchSpec{}
			}
			env := newStmtEnv(h.fields, card.Datasets, h.ctxVars)
			if _, err := compileSpecReading(c.Branches, env.strict); err != nil {
				issues = append(issues, fmt.Sprintf("规则 %s 的判定条件无法解析：%s", card.ID, err.Error()))
			}
		}
		result[card.ID] = c
	}
	if len(issues) > 0 && !input.Final {
		return mcpToolError(body{"accepted": false, "errors": issues, "feedback": "复核结果未通过校验，请修正后重新提交全部规则：\n- " + strings.Join(issues, "\n- ")})
	}
	h.mu.Lock()
	h.result = result
	h.mu.Unlock()
	return mcpToolOK(body{"accepted": true, "conclusion": body{"cards": len(result)}})
}

// sanitizeReviewAssertion 用与润色相同的规则整理一条断言（字段名称、适用范围、比率不写合计），无效时返回 nil。
func sanitizeReviewAssertion(card qualifyCard, a engine.RuleAssertion, fields map[string]optimizationDataset) *engine.RuleAssertion {
	if !a.Valid() {
		return nil
	}
	scratch := engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: card.Title, Instruction: card.Text,
		RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: card.Datasets}, Assertions: []engine.RuleAssertion{a}}}}
	sanitizeRuleAssertions(&scratch, fields)
	if kept := scratch.LogicCards[0].Assertions; len(kept) == 1 {
		return &kept[0]
	}
	return nil
}

// statementRevisionHandler 让 rule-polish 技能只修订一张卡片的表述断言，工具名称与润色相同。
type statementRevisionHandler struct {
	request body

	mu         sync.Mutex
	statements []engine.StatementAssertion
}

// accepted 返回修订后的表述断言，尚未提交时为 nil。
func (h *statementRevisionHandler) accepted() []engine.StatementAssertion {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.statements
}

// tools 列出修订任务的工具。
func (h *statementRevisionHandler) tools() []mcpToolDefinition {
	return []mcpToolDefinition{
		{
			Name: "get_polish_context",
			Description: "读取复核修订任务（task 为 revise_statements）：card（规则文字）、statements（当前表述断言）、findings（平台发现的问题）、" +
				"datasetFields、parameters 与 statementContext。",
			InputSchema: body{"type": "object", "properties": body{}, "additionalProperties": false},
		},
		{
			Name:        "submit_polished_rules",
			Description: "提交该卡片修订后的完整表述断言 statements，格式与润色结果中的 statements 相同，不要只给改动部分。",
			InputSchema: body{"type": "object", "properties": body{"statements": body{"type": "array", "items": body{"type": "object"}}}, "required": []string{"statements"}},
		},
	}
}

// call 分派一次工具调用。是否采用修订由复核流程按抽样结果决定，这里只核对格式。
func (h *statementRevisionHandler) call(_ context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	switch name {
	case "get_polish_context":
		return mcpToolOK(h.request)
	case "submit_polished_rules":
		var input struct {
			Statements []engine.StatementAssertion `json:"statements"`
		}
		if err := json.Unmarshal(rawArgs, &input); err != nil {
			return mcpToolError(body{"accepted": false, "feedback": "statements 格式错误：" + err.Error()})
		}
		if len(input.Statements) == 0 {
			return mcpToolError(body{"accepted": false, "feedback": "请提交该卡片修订后的完整 statements，不能为空"})
		}
		h.mu.Lock()
		h.statements = input.Statements
		h.mu.Unlock()
		return mcpToolOK(body{"accepted": true, "conclusion": body{"statements": len(input.Statements)}})
	}
	return mcpToolError(body{"error": "unknown tool: " + name})
}

// skillReviewer 以 DeerFlow 技能实现断言编写（assertionAuthor）与表述判定的独立阅读（statementReader）。
type skillReviewer struct {
	s        *Server
	meta     mcpSessionMeta
	title    string
	activity func(piActivity) error
}

// run 执行一次技能运行；done 判断是否已有被接受的提交，有则即使随后中断也采用。
func (v *skillReviewer) run(ctx context.Context, domain string, handler mcpHandler, budget time.Duration, done func() bool) error {
	agent := v.s.skillAgent()
	if agent == nil {
		return issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用规则复核智能体", "")
	}
	token, cleanup := v.s.mcp.register(domain, v.meta, handler, 2*budget+time.Minute)
	defer cleanup()
	ctx = withoutConclusionRelay(ctx)
	ctx = context.WithValue(ctx, piBudgetKey{}, budget)
	ctx = context.WithValue(ctx, piBudgetAllowanceKey{}, time.Duration(0))
	started := time.Now()
	var returned json.RawMessage
	err := agent.runSkillWithActivity(ctx, unifiedAgentRequest{
		accepted: done,
		Skill:    domain, MCPURL: v.s.mcpEndpointURL(domain), ExecutionToken: token, Task: &unifiedAgentTask{Title: v.title, Mode: v.meta.Mode},
	}, &returned, v.activity, func() error {
		if !done() {
			return invalidPiOutput()
		}
		return nil
	})
	slog.InfoContext(ctx, "rule review run finished", "skill", domain, "duration_ms", time.Since(started).Milliseconds(), "error", err)
	if done() {
		return nil
	}
	if err == nil {
		err = invalidPiOutput()
	}
	return err
}

// reviewFields 只取本次规则适用的数据集字段。
func reviewFields(cards []qualifyCard, fields map[string]optimizationDataset) map[string]optimizationDataset {
	out := map[string]optimizationDataset{}
	for _, c := range cards {
		for _, ds := range c.Datasets {
			out[ds] = fields[ds]
		}
	}
	return out
}

// review 运行一次 rule-review 技能。
func (v *skillReviewer) review(ctx context.Context, task string, cards []qualifyCard, fields map[string]optimizationDataset, ctxVars []engine.StatementContextVar, request body) (map[string]ruleReviewCard, error) {
	request["task"], request["cards"], request["datasetFields"] = task, cards, reviewFields(cards, fields)
	h := &ruleReviewHandler{request: request, task: task, cards: cards, fields: fields, ctxVars: ctxVars}
	if err := v.run(ctx, mcpRuleReviewDomain, h, assertionAuthorBudget, func() bool { return h.accepted() != nil }); err != nil {
		return nil, err
	}
	return h.accepted(), nil
}

// author 实现 assertionAuthor：只依据规则文字与字段字典写断言，有核对反馈时连同上一轮的断言复查。
func (v *skillReviewer) author(ctx context.Context, cards []qualifyCard, fields map[string]optimizationDataset, params []body, feedback map[string][]string, previous map[string][]engine.RuleAssertion) (map[string][]engine.RuleAssertion, error) {
	request := body{"parameters": params}
	var findings []body
	for _, c := range cards {
		if fb := feedback[c.ID]; len(fb) > 0 {
			findings = append(findings, body{"id": c.ID, "yourAssertions": previous[c.ID], "findings": fb})
		}
	}
	if len(findings) > 0 {
		request["findings"] = findings
	}
	result, err := v.review(ctx, reviewAssertions, cards, fields, nil, request)
	if err != nil {
		return nil, err
	}
	out := map[string][]engine.RuleAssertion{}
	for id, c := range result {
		out[id] = c.Assertions
	}
	return out, nil
}

// readBranches 实现 statementReader：只依据规则文字梳理每个对象按什么条件输出哪种表述。
func (v *skillReviewer) readBranches(ctx context.Context, cards []qualifyCard, fields map[string]optimizationDataset, params []body, ctxVars []engine.StatementContextVar) (map[string][]statementBranchSpec, error) {
	result, err := v.review(ctx, reviewBranches, cards, fields, ctxVars, body{"parameters": params, "statementContext": ctxVars})
	if err != nil {
		return nil, err
	}
	out := map[string][]statementBranchSpec{}
	for id, c := range result {
		out[id] = c.Branches
	}
	return out, nil
}

// reviseStatements 实现 statementReader：由润色技能对照抽样发现的问题修订一张卡片的表述断言。
func (v *skillReviewer) reviseStatements(ctx context.Context, card qualifyCard, current []engine.StatementAssertion, findings []string, fields map[string]optimizationDataset, params []body, ctxVars []engine.StatementContextVar) ([]engine.StatementAssertion, error) {
	h := &statementRevisionHandler{request: body{
		"task":             "revise_statements",
		"card":             body{"title": card.Title, "instruction": card.Text, "datasetIds": card.Datasets},
		"datasetFields":    reviewFields([]qualifyCard{card}, fields),
		"parameters":       params,
		"statementContext": ctxVars,
		"statements":       current,
		"findings":         findings,
	}}
	if err := v.run(ctx, mcpRulePolishDomain, h, statementReviseBudget, func() bool { return h.accepted() != nil }); err != nil {
		return nil, err
	}
	return h.accepted(), nil
}
