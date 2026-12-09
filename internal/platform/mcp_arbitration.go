package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math/big"
	"strings"
	"sync"
	"time"
)

// Arbitration settles disputes between the main agent and the independent
// recompute. When the main agent disputes a figure the recompute disagrees
// with (recomputeDisputes), a third agent that sees the rules, the design,
// the raw data (read-only SQL), the sentence, both values and both sides'
// reasoning decides which side follows the rules:
//
//	conclusion    the conclusion's figure is right; the verdict must carry an
//	              SQL that yields that figure, so it cannot be waved through
//	recompute     the recompute is right; the main agent is sent back with the
//	              arbiter's reasoning and may no longer dispute that figure
//	undetermined  the rules do not settle it; the figure stays disputed
//
// It sees neither agent's process, only their outputs and stated reasons.

// Verdict sides.
const (
	verdictConclusion   = "conclusion"
	verdictRecompute    = "recompute"
	verdictUndetermined = "undetermined"
)

// Arbitration limits.
const (
	arbitrationMaxBudget = 90 * time.Second // one arbitration agent run
	arbitrationMinBudget = 30 * time.Second // below this the run is skipped
	arbitrationMaxRuns   = 2                // per unit execution
	arbitrationReasonMin = 8                // runes; a verdict must say why
)

// arbitrationCase is one disputed figure as the arbiter sees it.
type arbitrationCase struct {
	ID       string `json:"id"`
	Location string `json:"location"`
	// Text is the sentence or cell as the conclusion wrote it.
	Text string `json:"text"`
	// ConclusionValue is the figure as displayed; ConclusionReason the main
	// agent's dispute.
	ConclusionValue  string `json:"conclusionValue"`
	ConclusionReason string `json:"conclusionReason"`
	// RecomputeValue, RecomputeSQL and RecomputeNote are the recompute's.
	RecomputeValue string `json:"recomputeValue"`
	RecomputeSQL   string `json:"recomputeSql"`
	RecomputeNote  string `json:"recomputeNote,omitempty"`

	number    displayedNumber
	recompute *big.Rat
}

// arbitrationTask is what one arbitration run sees.
type arbitrationTask struct {
	Title   string
	Design  string
	Rules   []recomputeRule
	Params  []unitParameter
	Missing []string
	Inputs  []conclusionDatasetInput
	Cases   []arbitrationCase
}

// arbitrationVerdict is the arbiter's decision on one case. Shown is the
// figure it was about: a verdict no longer applies once the conclusion shows
// another figure in that place.
type arbitrationVerdict struct {
	Side   string
	Reason string
	SQL    string
	Value  *big.Rat
	Shown  string
}

// arbitrationRunner runs one arbitration agent session and returns its
// verdicts by claim id. The server's is (*Server).runArbitration.
type arbitrationRunner func(ctx context.Context, task *arbitrationTask, budget time.Duration) (map[string]arbitrationVerdict, error)

// arbitrationMCPHandler serves the arbitration MCP domain for one session.
type arbitrationMCPHandler struct {
	task *arbitrationTask
	db   *recomputeDB

	mu       sync.Mutex
	verdicts map[string]arbitrationVerdict // accepted submission; nil before
}

// newArbitrationMCPHandler loads the task's datasets into a private SQLite
// database. The caller must close the handler.
func newArbitrationMCPHandler(ctx context.Context, task *arbitrationTask) (*arbitrationMCPHandler, error) {
	db, err := openRecomputeDB(ctx, task.Inputs)
	if err != nil {
		return nil, err
	}
	return &arbitrationMCPHandler{task: task, db: db}, nil
}

// close releases the SQLite database.
func (h *arbitrationMCPHandler) close() { h.db.close() }

// accepted returns the accepted verdicts, or nil before acceptance.
func (h *arbitrationMCPHandler) accepted() map[string]arbitrationVerdict {
	h.mu.Lock()
	defer h.mu.Unlock()
	return maps.Clone(h.verdicts)
}

// tools lists the arbitration domain tools.
func (h *arbitrationMCPHandler) tools() []mcpToolDefinition {
	return []mcpToolDefinition{
		{
			Name:        "get_arbitration_context",
			Description: "读取仲裁任务：分析单元标题、设计思路、逻辑规则（L1…）、本次参数值、原始数据集表结构（表名 d1…、列名、业务标签、样例行），以及待裁定的争议（cases：编号、位置、原句、结论方的数值与理由、重算方的数值、SQL 与口径）。",
			InputSchema: body{"type": "object", "properties": body{}, "additionalProperties": false},
		},
		{
			Name:        "run_sql",
			Description: "在原始数据集的只读 SQLite 副本上执行一条 SELECT/WITH 查询，用于核对双方口径。表名为 d1、d2…，中文列名用双引号，整数相除请写 1.0 * a / b。",
			InputSchema: body{
				"type": "object",
				"properties": body{
					"sql":   body{"type": "string", "description": "一条只读 SQL"},
					"limit": body{"type": "integer", "minimum": 1, "maximum": recomputeSQLMaxRows, "description": "最多返回的行数（默认 50）"},
				},
				"required": []string{"sql"},
			},
		},
		{
			Name: "submit_verdicts",
			Description: "提交全部争议的裁定，每个编号恰好一条。side=conclusion 表示结论数字符合规则，必须附上按规则口径得出该数字的 SQL（平台会执行并核对取值与结论数字一致）；side=recompute 表示重算符合规则、结论有误；side=undetermined 表示规则本身不足以判定。" +
				"reason 写明依据的规则编号与原文要点（例如「L2 规定取月累计完成率，对应 YLWCL」），不能只写结论。",
			InputSchema: body{
				"type": "object",
				"properties": body{
					"verdicts": body{
						"type":     "array",
						"minItems": 1,
						"items": body{
							"type": "object",
							"properties": body{
								"claim":  body{"type": "string", "description": "争议编号，如 R3"},
								"side":   body{"type": "string", "enum": []string{verdictConclusion, verdictRecompute, verdictUndetermined}},
								"reason": body{"type": "string", "description": "依据的规则编号与要点"},
								"sql":    body{"type": "string", "description": "side=conclusion 时必填：按规则口径得出结论数字的只读 SQL（恰好 1 行）"},
								"column": body{"type": "string", "description": "SQL 结果有多列时取值的列名"},
							},
							"required": []string{"claim", "side", "reason"},
						},
					},
				},
				"required": []string{"verdicts"},
			},
		},
	}
}

// call dispatches one tool call.
func (h *arbitrationMCPHandler) call(ctx context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	switch name {
	case "get_arbitration_context":
		return h.getContext()
	case "run_sql":
		return runReadOnlySQL(ctx, h.db, rawArgs)
	case "submit_verdicts":
		return h.submit(ctx, rawArgs)
	default:
		return mcpToolError(body{"error": "unknown tool: " + name})
	}
}

// getContext returns the task the arbiter may see.
func (h *arbitrationMCPHandler) getContext() mcpToolResult {
	t := h.task
	payload := body{
		"title":          t.Title,
		"designMarkdown": t.Design,
		"logicRules":     t.Rules,
		"parameters":     t.Params,
		"tables":         recomputeTables(h.db, t.Inputs),
		"cases":          t.Cases,
		"notice": "你是仲裁方：结论方（写结论的 Agent）与重算方（独立用 SQL 重算的 Agent）对 cases 中的数字有分歧。请依据 logicRules、designMarkdown 与 parameters 判断哪一方的口径符合规则，必要时用 run_sql 在原始数据上核对，" +
			"然后用 submit_verdicts 为每个编号裁定。只认规则与数据，不因任何一方的措辞或自信程度偏向它。",
	}
	if len(t.Missing) > 0 {
		payload["missingDatasets"] = t.Missing
	}
	return mcpToolOK(payload)
}

// mcpVerdict is one entry of submit_verdicts.
type mcpVerdict struct {
	Claim  string `json:"claim"`
	Side   string `json:"side"`
	Reason string `json:"reason"`
	SQL    string `json:"sql"`
	Column string `json:"column"`
}

// submit checks that every case has exactly one verdict with a reason, and
// that a verdict for the conclusion carries an SQL yielding its figure (and
// one for the recompute, when it gives an SQL, yields the recompute's value).
// Any error sends the whole submission back.
func (h *arbitrationMCPHandler) submit(ctx context.Context, rawArgs json.RawMessage) mcpToolResult {
	var args struct {
		Verdicts []mcpVerdict `json:"verdicts"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return mcpToolError(body{"accepted": false, "feedback": "JSON 参数格式错误：" + err.Error()})
	}
	cases := map[string]arbitrationCase{}
	for _, c := range h.task.Cases {
		cases[c.ID] = c
	}
	verdicts := map[string]arbitrationVerdict{}
	var errs []string
	for _, v := range args.Verdicts {
		id := strings.ToUpper(strings.TrimSpace(v.Claim))
		c, known := cases[id]
		side := strings.ToLower(strings.TrimSpace(v.Side))
		reason := clipBytes(strings.TrimSpace(v.Reason), 600)
		switch {
		case !known:
			errs = append(errs, fmt.Sprintf("%s：不是待裁定的编号", v.Claim))
			continue
		case verdicts[id].Side != "":
			errs = append(errs, fmt.Sprintf("%s：重复裁定", id))
			continue
		case side != verdictConclusion && side != verdictRecompute && side != verdictUndetermined:
			errs = append(errs, fmt.Sprintf("%s：side 只能是 conclusion、recompute 或 undetermined", id))
			continue
		case len([]rune(reason)) < arbitrationReasonMin:
			errs = append(errs, fmt.Sprintf("%s：reason 须写明依据的规则编号与要点", id))
			continue
		}
		verdict := arbitrationVerdict{Side: side, Reason: reason, Shown: c.ConclusionValue}
		if sql := strings.TrimSpace(v.SQL); sql != "" {
			value, err := h.db.scalar(ctx, sql, v.Column)
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s：%s", id, err.Error()))
				continue
			}
			verdict.SQL, verdict.Value = sql, value
		}
		switch side {
		case verdictConclusion:
			if verdict.Value == nil {
				errs = append(errs, fmt.Sprintf("%s：裁定结论方正确时须附上按规则口径得出 %s 的 SQL", id, c.ConclusionValue))
				continue
			}
			if !recomputeMatches(c.number, verdict.Value) {
				errs = append(errs, fmt.Sprintf("%s：SQL 取值 %s 与结论数字 %s 不符，不能支持结论方；请按规则口径重新核对", id, formatRecomputed(verdict.Value), c.ConclusionValue))
				continue
			}
		case verdictRecompute:
			if verdict.Value != nil && c.recompute != nil && verdict.Value.Cmp(c.recompute) != 0 {
				errs = append(errs, fmt.Sprintf("%s：SQL 取值 %s 与重算值 %s 不同；裁定重算方正确时请不填 SQL 或给出得出重算值的 SQL", id, formatRecomputed(verdict.Value), c.RecomputeValue))
				continue
			}
		}
		verdicts[id] = verdict
	}
	for _, c := range h.task.Cases {
		if _, ok := verdicts[c.ID]; !ok && !slicesContainsPrefix(errs, c.ID+"：") {
			errs = append(errs, fmt.Sprintf("%s：缺少裁定", c.ID))
		}
	}
	if len(errs) > 0 {
		feedback := "裁定未通过校验，请修正后重新提交全部编号：\n- " + strings.Join(errs, "\n- ")
		return mcpToolError(body{"accepted": false, "errors": errs, "feedback": feedback})
	}
	h.mu.Lock()
	h.verdicts = verdicts
	h.mu.Unlock()
	summary := make([]body, 0, len(verdicts))
	for _, c := range h.task.Cases {
		summary = append(summary, body{"claim": c.ID, "side": verdicts[c.ID].Side})
	}
	return mcpToolOK(body{"accepted": true, "conclusion": body{"verdicts": summary}})
}

// runArbitration runs one arbitration agent session within budget and
// returns its accepted verdicts by claim id. Like runRecompute, it has its
// own scoped token and nothing of it reaches the caller's stream.
func (s *Server) runArbitration(ctx context.Context, meta mcpSessionMeta, task *arbitrationTask, budget time.Duration) (map[string]arbitrationVerdict, error) {
	if s.piAgent == nil {
		return nil, issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用仲裁服务", "")
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	handler, err := newArbitrationMCPHandler(ctx, task)
	if err != nil {
		return nil, err
	}
	defer handler.close()
	token, cleanup := s.mcp.register(mcpArbitrationDomain, meta, handler, budget+time.Minute)
	defer cleanup()
	ctx = withoutConclusionRelay(ctx)
	ctx = context.WithValue(ctx, piRetryFeedbackKey{}, "")
	ctx = context.WithValue(ctx, piBudgetKey{}, budget)
	ctx = context.WithValue(ctx, piBudgetAllowanceKey{}, time.Duration(0))
	reqBody := unifiedAgentRequest{
		Skill:          mcpArbitrationDomain,
		MCPURL:         s.mcpEndpointURL(mcpArbitrationDomain),
		ExecutionToken: token,
		Task:           &unifiedAgentTask{Title: task.Title, Mode: meta.Mode},
	}
	started := time.Now()
	var returned json.RawMessage
	err = s.piAgent.runSkillWithActivity(ctx, reqBody, &returned, nil, func() error {
		if handler.accepted() == nil {
			return invalidPiOutput()
		}
		return nil
	})
	slog.InfoContext(ctx, "arbitration run finished", "cases", len(task.Cases), "duration_ms", time.Since(started).Milliseconds(), "error", err)
	if verdicts := handler.accepted(); verdicts != nil {
		return verdicts, nil
	}
	if err == nil {
		err = invalidPiOutput()
	}
	return nil, err
}
