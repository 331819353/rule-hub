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

const (
	// mcpScriptAuthorPath / mcpScriptAuthorDomain 是算子编写技能的 MCP 入口与会话域。
	mcpScriptAuthorPath   = "/internal/v1/mcp/operator-authoring"
	mcpScriptAuthorDomain = "operator-authoring"
	// scriptAuthorAttemptBudget 是算子编写技能单次运行的时长；技能最多运行两次。
	scriptAuthorAttemptBudget = 200 * time.Second
	// scriptAuthorTests 是一次编写中可以运行测试的次数，防止反复试错。
	scriptAuthorTests = 12
)

// scriptAuthorOutcome 是一次编写的结果：写好的定义与测试，或需要用户回答的问题。
type scriptAuthorOutcome struct {
	Definition engine.CustomOperator
	Test       scriptTest
	Result     body
	Summary    string
	Questions  []string
}

// scriptAuthorHandler 为算子编写技能提供读取任务、运行测试与提交三个工具。脚本只在隔离的执行器中运行，
// 提交前由平台重新校验并测试。用户提供的测试数据只用于执行，取值不返回给技能。
type scriptAuthorHandler struct {
	// request 是 get_operator_request 返回的内容。
	request body
	// code 非空时为继续修改已有算子，编码不随提交改变。
	code string
	// rows 非空时为用户提供的测试数据，代替技能给出的数据。
	rows []body
	test func(engine.CustomOperator, scriptTest) (body, error)

	mu      sync.Mutex
	tests   int
	outcome *scriptAuthorOutcome
}

// scriptSubmission 是测试与提交共用的参数。
type scriptSubmission struct {
	engine.CustomOperator
	Test      scriptTest `json:"test"`
	Summary   string     `json:"summary"`
	Questions []string   `json:"questions"`
	// Final 由智能体服务在最后一次提交时加上：仍未通过测试也交付，由用户继续处理。
	Final bool `json:"platformFinalSubmission"`
}

// accepted 返回已交付的结果，尚未提交时为 nil。
func (h *scriptAuthorHandler) accepted() *scriptAuthorOutcome {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.outcome
}

// operatorSchema 是算子定义的参数结构，测试与提交共用。
func operatorSchema(extra body, required ...string) body {
	text := func(description string) body { return body{"type": "string", "description": description} }
	categories := make([]string, 0, len(operatorCategories))
	for _, c := range operatorCategories {
		categories = append(categories, c.Key)
	}
	properties := body{
		"name":        text("简短的业务名称"),
		"code":        text("编码：小写字母开头，只含小写字母、数字、下划线，3 至 48 位。继续修改时平台会沿用原编码"),
		"category":    body{"type": "string", "enum": categories, "description": "用途类别"},
		"description": text("一两句话说明它做什么"),
		"output":      text("输出结果：行数怎样变化，新增或移除哪些字段，各取值代表什么"),
		"parameters": body{"type": "array", "items": body{"type": "object", "properties": body{
			"name":        text("中文业务名称，脚本中用 params[\"名称\"] 读取"),
			"type":        body{"type": "string", "enum": []string{"field", "text", "number", "boolean", "date"}, "description": "field 为数据中的字段名称，脚本读取的输入字段都用它声明；脚本新增的输出字段名称用 text"},
			"required":    body{"type": "boolean"},
			"default":     body{"description": "默认值；要求中给出的取值必须写在这里"},
			"description": text("参数含义"),
		}, "required": []string{"name", "type", "description"}}},
		"script": text("完整的 Python 脚本，只有一个 run(rows, params) 方法"),
		"test": body{"type": "object", "description": "测试输入。keepRows 为 true 时省略 rows，平台使用用户提供的数据", "properties": body{
			"rows":   body{"type": "array", "items": body{"type": "object"}, "description": "3 至 8 行，覆盖主要分支与空值，不含 _row"},
			"params": body{"type": "object", "description": "只填与默认值不同的参数取值"},
		}},
	}
	for key, value := range extra {
		properties[key] = value
	}
	return body{"type": "object", "properties": properties, "required": required}
}

// tools 列出算子编写域的工具。
func (h *scriptAuthorHandler) tools() []mcpToolDefinition {
	fields := []string{"name", "code", "category", "description", "parameters", "output", "script"}
	return []mcpToolDefinition{
		{
			Name: "get_operator_request",
			Description: "读取本次任务：requirement（本轮要求）、template（脚本必须遵循的模板）、modules（可用的第三方模块）、categories（用途类别）、" +
				"fields（测试数据的字段名称与类型）、keepRows（测试数据是否由用户提供）、existingOperators（已有的自订算子，避免重名）。" +
				"继续修改时另含 current（当前完整内容，可能有用户手工改动）与 history（之前各轮的要求与答复）。",
			InputSchema: body{"type": "object", "properties": body{}, "additionalProperties": false},
		},
		{
			Name: "test_operator",
			Description: "在隔离环境中用测试数据运行当前内容，返回是否通过、报错与行号、打印内容、输出字段与行，以及实际新增和移除的字段。" +
				"不会保存。每次都要提交完整定义。用户提供测试数据时只返回字段、行数与报错类型，不返回数据取值。",
			InputSchema: operatorSchema(nil, fields...),
		},
		{
			Name: "submit_operator",
			Description: "提交完成的算子。平台会重新校验并测试，未通过时按反馈修正后重新提交完整内容。" +
				"缺少必要口径、无法合理假定时，只提交 questions（一至两个具体问题），由用户回答后再继续。",
			InputSchema: operatorSchema(body{
				"summary":   body{"type": "string", "description": "用一两句话告诉用户写了什么；继续修改时只说明改了哪里、结果有什么不同"},
				"questions": body{"type": "array", "items": body{"type": "string"}, "description": "需要用户回答的问题；填写时省略其他内容"},
			}),
		},
	}
}

// call 分派一次工具调用。
func (h *scriptAuthorHandler) call(_ context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	switch name {
	case "get_operator_request":
		return mcpToolOK(h.request)
	case "test_operator", "submit_operator":
		var input scriptSubmission
		decoder := json.NewDecoder(strings.NewReader(string(rawArgs)))
		decoder.UseNumber()
		if err := decoder.Decode(&input); err != nil {
			return mcpToolError(body{"accepted": false, "feedback": "参数格式错误：" + err.Error()})
		}
		if name == "test_operator" {
			return h.runTest(input)
		}
		return h.submit(input)
	}
	return mcpToolError(body{"error": "unknown tool: " + name})
}

// check 整理定义并执行测试。problem 说明未通过的原因，供技能修正；err 表示执行器不可用等平台问题。
func (h *scriptAuthorHandler) check(input scriptSubmission) (d engine.CustomOperator, test scriptTest, result body, problem string, err error) {
	definition := input.CustomOperator
	definition.Origin = "agent"
	if h.code != "" {
		definition.Code = h.code
	}
	d, err = normalizeScript(definition)
	if err != nil {
		p := asProblem(err)
		return d, test, nil, strings.TrimSpace(p.Message + " " + p.Field), nil
	}
	test = input.Test
	if len(h.rows) > 0 {
		test.Rows = h.rows
	}
	if result, err = h.test(d, test); err != nil {
		if p := asProblem(err); p.Status < 500 {
			return d, test, nil, p.Message, nil
		}
		return d, test, nil, "", err
	}
	if ok, _ := result["ok"].(bool); !ok {
		problem, _ = result["message"].(string)
		if failure, isFailure := result["error"].(*scriptFailure); isFailure && len(h.rows) > 0 && failure.Type != "" {
			// 报错可能带有用户数据的取值，只告诉技能类型与行号。
			problem = fmt.Sprintf("用用户的数据测试时，脚本第 %d 行出现 %s", failure.Line, failure.Type)
		}
	}
	return d, test, result, problem, nil
}

// runTest 执行一次测试并返回结果。用户提供的数据不返回取值与打印内容。
func (h *scriptAuthorHandler) runTest(input scriptSubmission) mcpToolResult {
	h.mu.Lock()
	h.tests++
	used := h.tests
	h.mu.Unlock()
	if used > scriptAuthorTests {
		return mcpToolError(body{"error": "本次的测试次数已用完，请直接提交当前最好的版本。"})
	}
	d, _, result, problem, err := h.check(input)
	if err != nil {
		return mcpToolError(body{"error": asProblem(err).Message})
	}
	if problem != "" {
		out := body{"passed": false, "problem": problem}
		if len(h.rows) == 0 && result != nil {
			out["log"] = result["log"]
		}
		return mcpToolError(out)
	}
	out := body{"passed": true, "inputRows": result["inputRows"], "outputRows": result["outputRows"], "columns": result["columns"], "changes": result["changes"],
		"keepsRowNumber": result["traced"], "usage": d.Example}
	if len(h.rows) == 0 {
		out["rows"], out["log"] = result["rows"], result["log"]
	}
	return mcpToolOK(out)
}

// submit 校验并测试后保存结果。最后一次提交仍未通过时照样交付，由用户在页面上继续处理。
func (h *scriptAuthorHandler) submit(input scriptSubmission) mcpToolResult {
	deliver := func(outcome scriptAuthorOutcome) mcpToolResult {
		h.mu.Lock()
		h.outcome = &outcome
		h.mu.Unlock()
		return mcpToolOK(body{"accepted": true, "conclusion": body{"operator": outcome.Definition.Code, "questions": len(outcome.Questions)}})
	}
	var questions []string
	for _, q := range input.Questions {
		if q = truncateRunes(strings.TrimSpace(q), 300); q != "" {
			questions = append(questions, q)
		}
	}
	if len(questions) > 0 && strings.TrimSpace(input.Script) == "" {
		return deliver(scriptAuthorOutcome{Questions: questions})
	}
	d, test, result, problem, err := h.check(input)
	if err != nil {
		return mcpToolError(body{"accepted": false, "feedback": asProblem(err).Message})
	}
	if problem != "" && !(input.Final && result != nil) {
		return mcpToolError(body{"accepted": false, "feedback": problem + "。请修正后重新提交完整内容。"})
	}
	return deliver(scriptAuthorOutcome{Definition: d, Test: test, Result: result, Summary: truncateRunes(strings.TrimSpace(input.Summary), 1000)})
}

// runScriptAuthor 通过 DeerFlow 智能体运行算子编写技能，过程推送到 activity。
func (s *Server) runScriptAuthor(ctx context.Context, meta mcpSessionMeta, title string, handler *scriptAuthorHandler, activity func(piActivity) error) (*scriptAuthorOutcome, error) {
	agent := s.skillAgent()
	if agent == nil {
		return nil, issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用算子编写智能体", "")
	}
	token, cleanup := s.mcp.register(mcpScriptAuthorDomain, meta, handler, 2*scriptAuthorAttemptBudget+time.Minute)
	defer cleanup()
	ctx = withoutConclusionRelay(ctx)
	ctx = context.WithValue(ctx, piBudgetKey{}, scriptAuthorAttemptBudget)
	ctx = context.WithValue(ctx, piBudgetAllowanceKey{}, time.Duration(0))
	started := time.Now()
	var returned json.RawMessage
	err := agent.runSkillWithActivity(ctx, unifiedAgentRequest{
		Skill: mcpScriptAuthorDomain, MCPURL: s.mcpEndpointURL(mcpScriptAuthorDomain), ExecutionToken: token, Task: &unifiedAgentTask{Title: title, Mode: meta.Mode},
	}, &returned, activity, func() error {
		if handler.accepted() == nil {
			return invalidPiOutput()
		}
		return nil
	})
	slog.InfoContext(ctx, "operator authoring finished", "tests", handler.tests, "duration_ms", time.Since(started).Milliseconds(), "error", err)
	if outcome := handler.accepted(); outcome != nil {
		return outcome, nil
	}
	if err == nil {
		err = invalidPiOutput()
	}
	return nil, err
}
