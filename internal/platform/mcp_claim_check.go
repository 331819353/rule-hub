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
	"unicode/utf8"
)

const (
	// mcpClaimCheckPath / mcpClaimCheckDomain 是比较用语核对技能的 MCP 入口与会话域。
	mcpClaimCheckPath   = "/internal/v1/mcp/claim-check"
	mcpClaimCheckDomain = "claim-check"
	claimCheckBudget    = 50 * time.Second
	// claimSampleRows 是随任务给出的数据行数，足以看清对象的写法；需要更多时由 query_dataset 查询。
	claimSampleRows = 12
)

// claimCheckHandler 为一批文字提供读取任务、查询与提交三个工具，真假由平台计算。
type claimCheckHandler struct {
	data   *ruleConfigMCPHandler
	texts  []claimText
	owners map[string]string

	mu     sync.Mutex
	claims map[string]conclusionClaim
	// verdicts 只在本批、本次不可变快照中复用；更正字段、比较方向或过滤条件时重新计算。
	verdicts map[string]claimVerdict
	repeated int
	// doubted 是已请智能体确认过对应关系、仍不成立的声明。
	doubted map[string]bool
	done    bool
	// 每个核对批次独立跟踪退回，展示实际进度。错误明细只留在本次调用内，日志只记次数。
	lastIssues []string
	returns    int
	onReturn   func(attempt, count int)
	// onDoubt 在首次算得不成立时调用，只用于提前安排独立复查，不影响本批结果；持锁调用，须立即返回。
	onDoubt func([]falseClaim)
}

// namedSteps 还原以步骤名为键的写法 {"filter":{"conditions":[…]}}。只在缺少 op、恰有一个键且键是内置步骤时处理，其余原样返回，
// 由计算环节报告错误。
func namedSteps(rawArgs json.RawMessage, claim int, steps []mcpProcessStep) []mcpProcessStep {
	if !slices.ContainsFunc(steps, func(s mcpProcessStep) bool { return s.Op == "" }) {
		return steps
	}
	var input struct {
		Claims []struct {
			Steps []map[string]json.RawMessage `json:"steps"`
		} `json:"claims"`
	}
	if json.Unmarshal(rawArgs, &input) != nil || claim >= len(input.Claims) || len(input.Claims[claim].Steps) != len(steps) {
		return steps
	}
	out := slices.Clone(steps)
	for i, raw := range input.Claims[claim].Steps {
		if out[i].Op != "" || len(raw) != 1 {
			continue
		}
		for name, content := range raw {
			var step mcpProcessStep
			switch name {
			case "filter", "derive", "aggregate", "sort", "select", "limit", "window", "compare_period":
				if json.Unmarshal(content, &step) == nil && step.Op == "" {
					step.Op = name
					out[i] = step
				}
			}
		}
	}
	return out
}

// finished 判断是否已有被接受的提交。
func (h *claimCheckHandler) finished() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.done
}

// tools 列出核对域的工具。
func (h *claimCheckHandler) tools() []mcpToolDefinition {
	text := func(description string) body { return body{"type": "string", "description": description} }
	object := body{"type": "object", "description": "字段到取值，定位唯一一行，如 {\"区域\":\"华南\"}"}
	claim := body{"type": "object", "properties": body{
		"text":           text("文字编号，如 t1"),
		"quote":          text("结论原文中的用语，须包含该处的 phrase，如「年内次低」"),
		"kind":           body{"type": "string", "enum": []string{claimRank, claimCount, claimCompare, claimRelation, claimSkip}},
		"dataset":        text("数据集编号"),
		"steps":          body{"type": "array", "items": processStepSchema(), "description": "可选的准备步骤，写法与加工步骤相同，每步须有 op，如 {\"op\":\"filter\",\"conditions\":[{\"field\":\"月份\",\"op\":\"gte\",\"value\":\"2026-02\"}]}"},
		"subject":        body{"type": "object", "description": "rank 与 compare 必填：是哪个对象，字段到取值，定位唯一一行，如 {\"统计月份\":\"2026-02\"}；count 说明唯一的是谁时填写"},
		"measure":        text("比较的字段"),
		"order":          body{"type": "string", "enum": []string{"desc", "asc"}, "description": "rank：desc 从高到低，asc 从低到高"},
		"position":       body{"type": "integer", "description": "rank：第几，最高为 desc 第 1，次低为 asc 第 2"},
		"within":         text("rank：原文说在每个区域、每个月份等「均为」最高或最低时，填该分组字段，平台逐组核对；subject 只写被比较的对象"),
		"conditions":     body{"type": "array", "items": mcpFieldConditionSchema(), "description": "count：要计数的条件"},
		"expected":       body{"type": "integer", "description": "count：原文说的个数，唯一为 1"},
		"all":            body{"type": "boolean", "description": "count：原文称全部对象都满足"},
		"op":             body{"type": "string", "enum": []string{"gt", "lt", "eq", "same", "opposite"}, "description": "relation：same 同向，opposite 反向；compare：gt 高于，lt 低于，eq 相等或持平。对多个参照对象必须逐个列入 against"},
		"against":        body{"type": "array", "items": object, "description": "compare：被比较的其他对象"},
		"againstMeasure": text("compare：与另一字段相比时填写；relation：另一个指标"),
		"againstValue":   body{"description": "compare：与原文写明的数字相比时填写该数字，单位与数据字段一致，如 28.87"},
		"againstAverage": body{"type": "boolean", "description": "compare：原文写明「平均」时使用，与全部对象的平均值相比"},
		"againstOverall": body{"type": "boolean", "description": "compare：原文说高于或低于「整体、全国、合计」时使用，平台取该数据集 overall 中的整体值，不要自己用 steps 汇总"},
		"reason":         text("skip：为什么无法用本次数据核对"),
	}, "required": []string{"text", "quote", "kind"}}
	out := []mcpToolDefinition{{
		Name:        "get_claim_task",
		Description: "读取待核对的结论文字 texts（id、section、text、phrases）、可用数据集 datasets 与请求参数 parameters。",
		InputSchema: body{"type": "object", "properties": body{}, "additionalProperties": false},
	}}
	for _, tool := range h.data.baseTools() {
		if tool.Name == "query_dataset" {
			out = append(out, tool)
		}
	}
	return append(out, mcpToolDefinition{
		Name:        "submit_claims",
		Description: "提交声明，平台据此计算真假。返回 accepted=false 时只需重新提交 feedback 中列出的声明，其余已保存。",
		InputSchema: body{"type": "object", "properties": body{"claims": body{"type": "array", "items": claim}}, "required": []string{"claims"}},
	})
}

// call 分派一次工具调用。
func (h *claimCheckHandler) call(_ context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	switch name {
	case "get_claim_task":
		task := claimTask{Texts: h.texts, Parameters: h.data.job.params}
		task.Datasets = fitClaimDatasets(claimDatasets(h.data, h.owners), writingContextRunes-encodedRunes(task))
		return mcpToolOK(task)
	case "query_dataset":
		return h.data.peekDataset(rawArgs)
	case "submit_claims":
		return h.submit(rawArgs)
	}
	return mcpToolError(body{"error": "unknown tool: " + name})
}

// claimTask 是 get_claim_task 的返回内容。智能体端对单次工具结果有字数上限，超出时截去末尾；用 body 编码会按字母排序，
// 把待核对的文字排在数据之后而被整段截掉，因此用结构体固定次序，数据放在最后。
type claimTask struct {
	Texts      []claimText `json:"texts"`
	Parameters any         `json:"parameters"`
	Datasets   []body      `json:"datasets"`
}

// encodedRunes 返回编码后的字数，与智能体端计算上限的方式一致。
func encodedRunes(value any) int {
	encoded, _ := json.Marshal(value)
	return utf8.RuneCount(encoded)
}

// fitClaimDatasets 让数据清单不超过 room 个字。放得下时原样返回；放不下时从行数最多的数据集开始，先减到 2 行示例，
// 再完全省略数据行。明细逐行内容对核对名次没有帮助，汇总结果的行最后才省略。编号、名称、字段与行数始终保留，
// 省略处以 rowsOmitted 标明，由智能体用 query_dataset 查询。
func fitClaimDatasets(entries []body, room int) []body {
	total := encodedRunes(entries)
	order := slices.Clone(entries)
	slices.SortStableFunc(order, func(a, b body) int { return b["rowCount"].(int) - a["rowCount"].(int) })
	for _, keep := range []int{2, 0} {
		for _, entry := range order {
			if total <= room {
				return entries
			}
			rows := entry["rows"].([]body)
			if len(rows) <= keep {
				continue
			}
			before := encodedRunes(entry)
			entry["rows"], entry["rowsOmitted"] = rows[:keep], true
			total += encodedRunes(entry) - before
		}
	}
	return entries
}

// claimDatasets 列出可用于核对的数据集：授权数据与在用的加工结果。局部数据不能证明名次，不列出。
func claimDatasets(h *ruleConfigMCPHandler, owners map[string]string) []body {
	var out []body
	inputs := slices.Clone(h.job.inputs)
	// 单元按规则只取了部分原始数据，结论中的「季度最高」也以此为范围；用原始数据核对时须先按同一条件筛选。
	scopes := map[string]string{}
	h.mu.Lock()
	for _, p := range h.processed {
		if p.SupersededBy == "" {
			inputs = append(inputs, p.asInput())
			if p.scope != "" {
				scopes[p.Source] = p.scope
			}
		}
	}
	h.mu.Unlock()
	for _, in := range inputs {
		if in.Partial || len(in.Rows) == 0 {
			continue
		}
		columns := make([]string, 0, len(in.Columns))
		for _, c := range in.Columns {
			name := c.Field
			if c.Label != "" && c.Label != c.Field {
				name += "（" + c.Label + "）"
			}
			columns = append(columns, name)
		}
		rows := make([]body, 0, claimSampleRows)
		for _, row := range in.Rows[:min(len(in.Rows), claimSampleRows)] {
			shown := body{}
			for _, c := range in.Columns {
				shown[c.Field] = transportScalar(row[c.Field])
			}
			rows = append(rows, shown)
		}
		entry := body{"id": in.ID, "name": in.Name, "columns": columns, "rowCount": len(in.Rows), "rows": rows}
		if in.scope != "" {
			entry["scope"] = in.scope
		} else if scope := scopes[in.ID]; scope != "" {
			entry["scopeNotice"] = "本单元只分析「" + scope + "」的数据，这里是未筛选的原始数据。核对结论中的名次与比较时，先用 steps 的 filter 加上同一条件，再按原文需要汇总。"
		}
		if unit := owners[in.ID]; unit != "" {
			entry["unit"] = unit
		}
		if overall := overallContext(in); overall != nil && len(in.overall) > 0 {
			entry["overall"] = overall["values"]
		}
		out = append(out, entry)
	}
	return out
}

// peekDataset 查询数据但不登记到数字台账：核对时看到的数字不能成为结论数字的出处。
func (h *ruleConfigMCPHandler) peekDataset(rawArgs json.RawMessage) mcpToolResult {
	var args mcpQueryDatasetArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return mcpToolError(body{"error": "invalid query_dataset arguments: " + err.Error()})
	}
	ds, ok := h.resolveDataset(args.Dataset)
	if !ok {
		return mcpToolError(body{"error": fmt.Sprintf("unknown dataset %q; available: %s", args.Dataset, strings.Join(h.datasetChoices(), ", "))})
	}
	if err := substituteParamConditions(args.Filters, h.job.params); err != nil {
		return mcpToolError(body{"error": "filters: " + err.Error()})
	}
	args.ctx = h.job.ctx
	res, err := executeMCPDatasetQuery(ds, args)
	if err != nil {
		return mcpToolError(body{"error": h.queryError(ds, err)})
	}
	return mcpToolOK(res)
}

// verdict 以整条声明作为键，在提交及汇总时共用确认结果。错误与其他批次的结果不能作为证据。
func (h *claimCheckHandler) verdict(c conclusionClaim) (claimVerdict, error) {
	key := jsonFingerprint(c)
	if val, ok := h.verdicts[key]; ok {
		return val, nil
	}
	computed, err := h.data.evaluateClaim(c)
	if err == nil && len(h.verdicts) < 128 {
		if h.verdicts == nil {
			h.verdicts = map[string]claimVerdict{}
		}
		h.verdicts[key] = computed
	}
	return computed, err
}

// submit 保存声明并逐条计算。写法有误、遗漏用语时退回；首次算得不成立时退回一次，请智能体确认对应关系，避免误改正确的文字。
func (h *claimCheckHandler) submit(rawArgs json.RawMessage) mcpToolResult {
	var input struct {
		Claims []conclusionClaim `json:"claims"`
		Final  bool              `json:"platformFinalSubmission"`
	}
	if err := json.Unmarshal(rawArgs, &input); err != nil {
		return mcpToolError(body{"accepted": false, "feedback": "claims 格式错误：" + err.Error()})
	}
	for i := range input.Claims {
		input.Claims[i].Steps = namedSteps(rawArgs, i, input.Claims[i].Steps)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	byID := map[string]claimText{}
	for _, t := range h.texts {
		byID[t.ID] = t
	}
	var issues []string
	var doubts []falseClaim
	// returned 是已因写法问题退回的用语，不再重复提示遗漏。
	returned := map[string]string{}
	for _, c := range input.Claims {
		returned[c.Text] += c.Quote + "\n"
		t, ok := byID[c.Text]
		if !ok || c.Quote == "" || !strings.Contains(t.Text, c.Quote) {
			issues = append(issues, fmt.Sprintf("%s「%s」：text 须是任务中的编号，quote 须逐字取自该段文字", c.Text, c.Quote))
			continue
		}
		verdict, err := h.verdict(c)
		if err != nil {
			issues = append(issues, fmt.Sprintf("%s「%s」：%s", c.Text, c.Quote, err))
			continue
		}
		if name := absentSubject(c, t.Text); !verdict.OK && name != "" {
			issues = append(issues, fmt.Sprintf("%s「%s」：原文没有提到「%s」，subject 与原文不对应。原文比较的若是几份数据各自的整体（如三类工单的整体超时率），请用 compare，subject 与 measure 取其中一份的整体值，againstValue 逐个填写其余各份的数字；找不到对应数据时用 skip", c.Text, c.Quote, name))
			continue
		}
		h.claims[c.key()] = c
		if !verdict.OK && !h.doubted[c.key()] {
			h.doubted[c.key()] = true
			doubts = append(doubts, falseClaim{path: t.path, quote: c.Quote, fact: verdict.Fact})
			issues = append(issues, fmt.Sprintf("%s「%s」按此声明计算不成立：%s。请核对数据集、对象范围、指标与方向是否对应原文；对应有误时改正，确认无误时原样重新提交这一条", c.Text, c.Quote, verdict.Fact))
		}
	}
	// 出现疑点时立即通知编排方，独立复查与本次确认同时进行。
	if len(doubts) > 0 && h.onDoubt != nil {
		h.onDoubt(doubts)
	}
	for _, t := range h.texts {
		for _, phrase := range t.Phrases {
			covered := strings.Contains(returned[t.ID], phrase)
			for _, c := range h.claims {
				covered = covered || c.Text == t.ID && strings.Contains(c.Quote, phrase)
			}
			if !covered {
				issues = append(issues, fmt.Sprintf("%s 的「%s」没有对应的声明；无法核对时提交 kind=skip 并说明原因", t.ID, phrase))
			}
		}
	}
	if len(issues) > 0 && !input.Final {
		h.returns++
		slices.Sort(issues)
		repeated := slices.Equal(h.lastIssues, issues)
		if repeated {
			h.repeated++
		} else {
			h.repeated = 0
		}
		// 经过具体反馈仍无进展时保留已证明部分，漏答由 results 逐项记作未核对。
		if h.repeated >= 2 || h.returns > 3 {
			h.done = true
			slog.Info("claim review stopped", "unresolved", len(issues), "returns", h.returns-1)
			return mcpToolOK(body{"accepted": true, "conclusion": body{"claims": len(h.claims), "unresolved": len(issues)}})
		}
		h.lastIssues = slices.Clone(issues)
		feedback := "请只重新提交以下声明：\n- " + strings.Join(issues, "\n- ")
		if repeated {
			feedback += "\n本批上次返回的问题没有改变。请先查看原文和实际字段，换用对应的数据与比较方式，不要照抄上次请求。证据不足时逐项说明无法核对的原因。"
		}
		if h.onReturn != nil {
			h.onReturn(h.returns, len(issues))
		}
		slog.Info("claims returned", "title", h.data.job.title, "issues", len(issues), "batch_return", h.returns, "same_issues", repeated)
		return mcpToolError(body{"accepted": false, "errors": issues, "feedback": feedback})
	}
	h.done = true
	return mcpToolOK(body{"accepted": true, "conclusion": body{"claims": len(h.claims)}})
}

// absentSubject 返回名次声明中原文没有提到的对象。「投诉记录超时率最高（17.09%）」比较的是三类工单，
// 若因数值相同而取了投诉记录中的华东一行，算得的不成立与原文无关，不能据此修改结论。
// 含数字的取值（月份、编号）在原文中常有别的写法，不作判断；名称只要求前两个字出现，容许「华东区」写作「华东」。
func absentSubject(c conclusionClaim, text string) string {
	if c.Kind != claimRank {
		return ""
	}
	for _, field := range subjectFields(c.Subject) {
		name, ok := c.Subject[field].(string)
		runes := []rune(strings.TrimSpace(name))
		if !ok || len(runes) < 2 || strings.ContainsAny(name, "0123456789") {
			continue
		}
		if !strings.Contains(text, string(runes[:2])) {
			return name
		}
	}
	return ""
}

// falseClaim 是经平台计算不成立的一处用语。
type falseClaim struct {
	path, quote, fact string
}

// results 汇总核对结果：可计算的条数、跳过的条数与不成立的用语。没有请智能体确认过的不计为错误。
func (h *claimCheckHandler) results() (checked, skipped int, wrong []falseClaim) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, t := range h.texts {
		// 最后一轮可带回部分核对结果。无效声明和漏答都没有进入 claims，不能因此计为通过。
		var covered strings.Builder
		for _, c := range h.claims {
			if c.Text != t.ID {
				continue
			}
			covered.WriteString(c.Quote)
			covered.WriteByte('\n')
			if c.Kind == claimSkip {
				skipped++
				continue
			}
			verdict, err := h.verdict(c)
			if err != nil {
				skipped++
				continue
			}
			checked++
			if !verdict.OK {
				wrong = append(wrong, falseClaim{path: t.path, quote: c.Quote, fact: verdict.Fact})
			}
		}
		for _, phrase := range t.Phrases {
			if !strings.Contains(covered.String(), phrase) {
				skipped++
			}
		}
	}
	return checked, skipped, wrong
}
