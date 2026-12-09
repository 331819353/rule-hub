package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"time"
)

// recomputeMCPHandler serves the recompute MCP domain for one recompute
// agent session (see recompute.go). It exposes only the task's rules, design,
// parameters, raw datasets and masked claims, plus read-only SQL over the
// raw data — nothing of the main agent's processing.
type recomputeMCPHandler struct {
	task *recomputeTask
	db   *recomputeDB

	mu sync.Mutex
	// answers holds every validated result recorded so far, by claim id
	// (record_recomputation and submit_recomputation both add to it; a later
	// result for the same claim replaces the earlier one).
	answers map[string]recomputeAnswer
	// finalized is set once submit_recomputation accepted a complete set.
	finalized bool
}

// newRecomputeMCPHandler loads the task's datasets into a private SQLite
// database. The caller must close the handler.
func newRecomputeMCPHandler(ctx context.Context, task *recomputeTask) (*recomputeMCPHandler, error) {
	db, err := openRecomputeDB(ctx, task.Inputs)
	if err != nil {
		return nil, err
	}
	return &recomputeMCPHandler{task: task, db: db, answers: map[string]recomputeAnswer{}}, nil
}

// close releases the SQLite database.
func (h *recomputeMCPHandler) close() { h.db.close() }

// accepted returns the answers once submit_recomputation accepted a complete
// set, or nil before that.
func (h *recomputeMCPHandler) accepted() map[string]recomputeAnswer {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.finalized {
		return nil
	}
	return maps.Clone(h.answers)
}

// recorded returns a copy of every result recorded so far, complete or not,
// so a run that ends early (turn limit, timeout) still yields what it proved.
func (h *recomputeMCPHandler) recorded() map[string]recomputeAnswer {
	h.mu.Lock()
	defer h.mu.Unlock()
	return maps.Clone(h.answers)
}

// tools lists the recompute domain tools.
func (h *recomputeMCPHandler) tools() []mcpToolDefinition {
	return []mcpToolDefinition{
		{
			Name:        "get_recompute_context",
			Description: "读取独立重算任务：分析单元标题、设计思路、逻辑规则（L1…）、本次参数值、原始数据集表结构（表名 d1…、列名、业务标签、存储类型、总行数与样例行），以及待重算的数字（claims：编号 R…、所在位置、把数字遮盖为【R…】的原句，空位后的单位如 %、亿、个百分点 保留）。",
			InputSchema: body{"type": "object", "properties": body{}, "additionalProperties": false},
		},
		{
			Name:        "run_sql",
			Description: "在原始数据集的只读 SQLite 副本上执行一条 SELECT/WITH 查询，用于探查数据与验证口径。表名为数据集标识（d1、d2…），列名为字段名（中文列名请用双引号，如 \"实际金额\"），隐藏列 _row 为 1-based 原始行号。支持 SQLite 全部查询能力：WHERE、GROUP BY、HAVING、JOIN、子查询、CTE、窗口函数（RANK/ROW_NUMBER/LAG/SUM() OVER）、CASE、ROUND、ABS、NULLIF、COALESCE 等。整数相除会截断，算比例时请写 1.0 * a / b。",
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
			Name:        "record_recomputation",
			Description: "分批保存重算结果（可多次调用，每批建议 10–15 个编号，同一编号再次提交会覆盖之前的结果）。平台立即执行每条 SQL 并返回取到的值，所以不必先用 run_sql 试算同一条 SQL；返回中 errors 是需要修正的条目，remaining 是尚未保存结果的编号。" + recomputeAnswerRules,
			InputSchema: recomputeResultsSchema(1),
		},
		{
			Name:        "submit_recomputation",
			Description: "结束重算并交付：可在 results 中附上最后一批结果（已用 record_recomputation 保存的不必重复），平台确认每个编号都已有结果后接受。仍有编号缺少结果或本批有错误时会退回并列出，请补齐后再提交；无法推导的编号填写 unresolved。" + recomputeAnswerRules,
			InputSchema: recomputeResultsSchema(0),
		},
	}
}

// recomputeAnswerRules explains how one result is given; shared by the record
// and submit tools.
const recomputeAnswerRules = "每条结果：能算出的数字提交得出它的 SQL（必须恰好返回 1 行；多列时用 column 指明取哪一列；结果列不能只是常量），平台会重新执行 SQL 取值，不接受手写数字；数值请按原句空位后的单位给出（% 前给百分数如 23.5，亿 前给以亿为单位的数，个百分点 前给百分点差），正负号不影响比对。若空位是规则或设计思路中写明的阈值（如「80%–100% 区间」的边界），不要用 SQL 返回常量，改填 threshold 写明出自哪条规则，平台会核对该数字确实写在规则或设计思路中。确实无法从规则与数据推导的，填写 unresolved 说明原因。"

// recomputeResultsSchema is the input schema of the record and submit tools;
// minItems is 1 for record (a batch must hold something) and 0 for submit
// (everything may already be recorded).
func recomputeResultsSchema(minItems int) body {
	return body{
		"type": "object",
		"properties": body{
			"results": body{
				"type":     "array",
				"minItems": minItems,
				"items": body{
					"type": "object",
					"properties": body{
						"claim":      body{"type": "string", "description": "数字编号，如 R1"},
						"sql":        body{"type": "string", "description": "得出该数字的只读 SQL"},
						"column":     body{"type": "string", "description": "结果有多列时，取值的列名"},
						"note":       body{"type": "string", "description": "简述口径：依据哪条规则、筛选条件、分子分母"},
						"unresolved": body{"type": "string", "description": "无法推导时的原因（此时不填 sql）"},
						"threshold":  body{"type": "string", "description": "空位是规则或设计思路中写明的阈值时，填写出处，如 \"L2 完成率 80%–100% 区间\"（此时不填 sql）"},
					},
					"required": []string{"claim"},
				},
			},
		},
		"required": []string{"results"},
	}
}

// call dispatches one tool call.
func (h *recomputeMCPHandler) call(ctx context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	switch name {
	case "get_recompute_context":
		return h.getContext()
	case "run_sql":
		return h.runSQL(ctx, rawArgs)
	case "record_recomputation":
		return h.record(ctx, rawArgs)
	case "submit_recomputation":
		return h.submit(ctx, rawArgs)
	default:
		return mcpToolError(body{"error": "unknown tool: " + name})
	}
}

// getContext returns the task the recompute agent may see.
func (h *recomputeMCPHandler) getContext() mcpToolResult {
	t := h.task
	tables := recomputeTables(h.db, t.Inputs)
	payload := body{
		"title":          t.Title,
		"designMarkdown": t.Design,
		"logicRules":     t.Rules,
		"parameters":     t.Params,
		"tables":         tables,
		"claims":         t.Claims,
		"notice": "你只负责独立重算 claims 中被遮盖的数字，不撰写结论。请依据 logicRules 与 designMarkdown 理解口径（筛选、层级、分子分母、单位），用少量 run_sql 弄清数据结构后，直接把每个编号的 SQL 用 record_recomputation 分批保存（平台会执行并返回取值），全部保存后调用 submit_recomputation 结束。" +
			"规则提到的“当前产业”“分析月份”等以 parameters 为准，在 SQL 中直接写入参数值。",
	}
	if len(t.Missing) > 0 {
		payload["missingDatasets"] = t.Missing
	}
	if len(t.Rulings) > 0 {
		payload["arbitrationRulings"] = t.Rulings
		payload["notice"] = payload["notice"].(string) + "此前重算与结论有分歧，仲裁对照规则与原始数据裁定结论正确、重算口径有误，arbitrationRulings 是裁定理由（例如取错了字段或口径）。这些 claims 是仍有分歧的数字，请先对照裁定理由与规则原文检查口径，再独立重算；裁定理由与规则原文冲突时以规则原文为准。"
	}
	return mcpToolOK(payload)
}

// recomputeTables lists the SQLite tables an independent agent may query:
// table name, dataset name, row count, columns and a few sample rows.
// Shared by the recompute and arbitration domains.
func recomputeTables(db *recomputeDB, inputs []conclusionDatasetInput) []body {
	tables := make([]body, 0, len(db.tables))
	for i, tb := range db.tables {
		samples := []body{}
		if i < len(inputs) {
			in := inputs[i]
			for r := 0; r < min(len(in.Rows), mcpContextSampleRowLimit); r++ {
				row := body{"_row": r + 1}
				for k, v := range in.Rows[r] {
					row[k] = transportScalar(v)
				}
				samples = append(samples, row)
			}
		}
		tables = append(tables, body{
			"table":      tb.Table,
			"name":       tb.Name,
			"rowCount":   tb.RowCount,
			"partial":    tb.Partial,
			"columns":    tb.Columns,
			"sampleRows": samples,
		})
	}
	return tables
}

// runReadOnlySQL executes one exploratory query for run_sql (recompute and
// arbitration domains).
func runReadOnlySQL(ctx context.Context, db *recomputeDB, rawArgs json.RawMessage) mcpToolResult {
	var args mcpRunSQLArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return mcpToolError(body{"error": "invalid run_sql arguments: " + err.Error()})
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, recomputeSQLMaxRows)
	res, err := db.query(ctx, args.SQL, limit)
	if err != nil {
		return mcpToolError(body{"error": "SQL 执行失败：" + err.Error()})
	}
	return mcpToolOK(res)
}

// mcpRunSQLArgs are run_sql's arguments.
type mcpRunSQLArgs struct {
	SQL   string `json:"sql"`
	Limit int    `json:"limit"`
}

// runSQL executes one exploratory read-only query.
func (h *recomputeMCPHandler) runSQL(ctx context.Context, rawArgs json.RawMessage) mcpToolResult {
	return runReadOnlySQL(ctx, h.db, rawArgs)
}

// mcpRecomputeResult is one entry of submit_recomputation.
type mcpRecomputeResult struct {
	Claim      string `json:"claim"`
	SQL        string `json:"sql"`
	Column     string `json:"column"`
	Note       string `json:"note"`
	Unresolved string `json:"unresolved"`
	Threshold  string `json:"threshold"`
}

// validate checks one batch of results: each item must name a task claim
// once and carry a working SQL, a confirmed threshold or a reason. It returns
// the valid answers by claim id and per-claim errors; nothing is stored.
func (h *recomputeMCPHandler) validate(ctx context.Context, results []mcpRecomputeResult) (map[string]recomputeAnswer, []string) {
	claims := map[string]recomputeClaim{}
	for _, c := range h.task.Claims {
		claims[c.ID] = c
	}
	answers := map[string]recomputeAnswer{}
	seen := map[string]bool{}
	var errs []string
	for _, r := range results {
		id := strings.ToUpper(strings.TrimSpace(r.Claim))
		claim, known := claims[id]
		switch {
		case !known:
			errs = append(errs, fmt.Sprintf("%s：不是本次待重算的编号", r.Claim))
			continue
		case seen[id]:
			errs = append(errs, fmt.Sprintf("%s：同一批中重复提交", id))
			continue
		}
		seen[id] = true
		note := clipBytes(strings.TrimSpace(r.Note), 400)
		// A threshold is confirmed against the numbers written in the design
		// and rules, so a figure cannot be waved through as one.
		if source := strings.TrimSpace(r.Threshold); source != "" && strings.TrimSpace(r.SQL) == "" {
			if !isRecomputeThreshold(h.task.thresholds, claim.number) {
				errs = append(errs, fmt.Sprintf("%s：该数字没有写在规则或设计思路中，不是阈值；请用 SQL 重算或填写 unresolved", id))
				continue
			}
			answers[id] = recomputeAnswer{Threshold: clipBytes(source, 200), Note: note}
			continue
		}
		if reason := strings.TrimSpace(r.Unresolved); reason != "" && strings.TrimSpace(r.SQL) == "" {
			answers[id] = recomputeAnswer{Unresolved: clipBytes(reason, 400), Note: note}
			continue
		}
		v, err := h.db.scalar(ctx, r.SQL, r.Column)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s：%s", id, err.Error()))
			continue
		}
		answers[id] = recomputeAnswer{Value: v, SQL: strings.TrimSpace(r.SQL), Column: strings.TrimSpace(r.Column), Note: note}
	}
	return answers, errs
}

// store adds validated answers to the recorded set and returns the claim ids
// that still have no result, in task order.
func (h *recomputeMCPHandler) store(answers map[string]recomputeAnswer) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	maps.Copy(h.answers, answers)
	var remaining []string
	for _, c := range h.task.Claims {
		if _, ok := h.answers[c.ID]; !ok {
			remaining = append(remaining, c.ID)
		}
	}
	return remaining
}

// answerSummary shows what the platform took from one answer.
func answerSummary(id string, a recomputeAnswer) body {
	entry := body{"claim": id}
	switch {
	case a.Value != nil:
		entry["value"] = formatRecomputed(a.Value)
	case a.Threshold != "":
		entry["threshold"] = a.Threshold
	default:
		entry["unresolved"] = a.Unresolved
	}
	return entry
}

// parseResults decodes the results argument shared by record and submit.
func parseResults(rawArgs json.RawMessage) ([]mcpRecomputeResult, error) {
	var args struct {
		Results []mcpRecomputeResult `json:"results"`
	}
	if len(rawArgs) == 0 {
		return nil, nil
	}
	err := json.Unmarshal(rawArgs, &args)
	return args.Results, err
}

// record saves one batch: valid items are kept even when others in the batch
// fail, so progress is never lost to one bad SQL. The result is an error only
// when nothing in the batch could be kept.
func (h *recomputeMCPHandler) record(ctx context.Context, rawArgs json.RawMessage) mcpToolResult {
	results, err := parseResults(rawArgs)
	if err != nil {
		return mcpToolError(body{"recorded": []body{}, "error": "JSON 参数格式错误：" + err.Error()})
	}
	answers, errs := h.validate(ctx, results)
	remaining := h.store(answers)
	recorded := make([]body, 0, len(answers))
	for _, r := range results {
		id := strings.ToUpper(strings.TrimSpace(r.Claim))
		if a, ok := answers[id]; ok {
			recorded = append(recorded, answerSummary(id, a))
			delete(answers, id)
		}
	}
	out := body{"recorded": recorded, "remaining": remaining}
	if len(errs) > 0 {
		out["errors"] = errs
	}
	switch {
	case len(recorded) == 0:
		out["hint"] = "本批没有可保存的结果，请按 errors 修正后重新保存。"
		return mcpToolError(out)
	case len(remaining) == 0 && len(errs) == 0:
		out["hint"] = "全部编号都已保存，请调用 submit_recomputation 结束。"
	default:
		out["hint"] = fmt.Sprintf("已保存 %d 个，还剩 %d 个编号；请继续分批保存，全部完成后调用 submit_recomputation。", len(recorded), len(remaining))
	}
	return mcpToolOK(out)
}

// submit records an optional last batch and accepts once every claim has a
// result. Errors in the batch or missing claims send it back with the list;
// valid items of the batch are kept either way.
func (h *recomputeMCPHandler) submit(ctx context.Context, rawArgs json.RawMessage) mcpToolResult {
	results, err := parseResults(rawArgs)
	if err != nil {
		return mcpToolError(body{"accepted": false, "feedback": "JSON 参数格式错误：" + err.Error()})
	}
	answers, errs := h.validate(ctx, results)
	remaining := h.store(answers)
	for _, id := range remaining {
		if !slicesContainsPrefix(errs, id+"：") {
			errs = append(errs, fmt.Sprintf("%s：缺少结果", id))
		}
	}
	if len(errs) > 0 {
		feedback := "重算结果尚未完整（本批中有效的结果已保存，只需补交下列编号）：\n- " + strings.Join(errs, "\n- ")
		return mcpToolError(body{"accepted": false, "errors": errs, "remaining": remaining, "feedback": feedback})
	}
	h.mu.Lock()
	h.finalized = true
	all := maps.Clone(h.answers)
	h.mu.Unlock()
	summary := make([]body, 0, len(all))
	for _, c := range h.task.Claims {
		summary = append(summary, answerSummary(c.ID, all[c.ID]))
	}
	return mcpToolOK(body{"accepted": true, "conclusion": body{"results": summary}})
}

// slicesContainsPrefix reports whether any string starts with prefix.
func slicesContainsPrefix(list []string, prefix string) bool {
	for _, s := range list {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

// runRecompute runs one recompute agent session for the task within budget
// and returns its answers by claim id: all of them once submit was accepted,
// otherwise (with the run's error) those recorded before it ended. The session gets its own
// scoped execution token; the conclusion relay and retry feedback of the
// calling run are dropped, so nothing of the recompute reaches the caller's
// stream or the main agent.
func (s *Server) runRecompute(ctx context.Context, meta mcpSessionMeta, task *recomputeTask, budget time.Duration) (map[string]recomputeAnswer, error) {
	if s.piAgent == nil {
		return nil, issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用独立重算服务", "")
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	handler, err := newRecomputeMCPHandler(ctx, task)
	if err != nil {
		return nil, err
	}
	defer handler.close()
	token, cleanup := s.mcp.register(mcpRecomputeDomain, meta, handler, budget+time.Minute)
	defer cleanup()
	ctx = withoutConclusionRelay(ctx)
	ctx = context.WithValue(ctx, piRetryFeedbackKey{}, "")
	ctx = context.WithValue(ctx, piBudgetKey{}, budget)
	// The calling stage's recompute allowance is not this run's to add.
	ctx = context.WithValue(ctx, piBudgetAllowanceKey{}, time.Duration(0))
	reqBody := unifiedAgentRequest{
		Skill:          mcpRecomputeDomain,
		MCPURL:         s.mcpEndpointURL(mcpRecomputeDomain),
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
	slog.InfoContext(ctx, "recompute run finished", "claims", len(task.Claims), "duration_ms", time.Since(started).Milliseconds(), "error", err)
	if answers := handler.accepted(); answers != nil {
		return answers, nil
	}
	if err == nil {
		err = invalidPiOutput()
	}
	// Keep the results recorded before the run ended; the claims without one
	// stay unchecked and the error is noted on the report.
	return handler.recorded(), err
}
