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
	// doubted 是已请智能体确认过对应关系、仍不成立的声明。
	doubted map[string]bool
	done    bool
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
		"kind":           body{"type": "string", "enum": []string{claimRank, claimCount, claimCompare, claimSkip}},
		"dataset":        text("数据集编号"),
		"steps":          body{"type": "array", "items": body{"type": "object"}, "description": "可选的准备步骤，写法与 process_dataset 相同：filter{conditions}、derive{field,expr}、aggregate{groupBy,metrics[{op,field,alias}]}、compare_period、window"},
		"subject":        body{"type": "object", "description": "rank 与 compare 必填：是哪个对象，字段到取值，定位唯一一行，如 {\"统计月份\":\"2026-02\"}；count 说明唯一的是谁时填写"},
		"measure":        text("比较的字段"),
		"order":          body{"type": "string", "enum": []string{"desc", "asc"}, "description": "rank：desc 从高到低，asc 从低到高"},
		"position":       body{"type": "integer", "description": "rank：第几，最高为 desc 第 1，次低为 asc 第 2"},
		"conditions":     body{"type": "array", "items": mcpFieldConditionSchema(), "description": "count：要计数的条件"},
		"expected":       body{"type": "integer", "description": "count：原文说的个数，唯一为 1"},
		"all":            body{"type": "boolean", "description": "count：原文称全部对象都满足"},
		"op":             body{"type": "string", "enum": []string{"gt", "lt"}, "description": "compare：gt 高于，lt 低于"},
		"against":        body{"type": "array", "items": object, "description": "compare：被比较的其他对象"},
		"againstMeasure": text("compare：与另一字段相比时填写"),
		"againstValue":   body{"description": "compare：与原文写明的数字相比时填写该数字，单位与数据字段一致，如 28.87"},
		"againstAverage": body{"type": "boolean", "description": "compare：与全部对象的平均值相比"},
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
		return mcpToolOK(body{"texts": h.texts, "datasets": claimDatasets(h.data, h.owners), "parameters": h.data.job.params})
	case "query_dataset":
		return h.data.peekDataset(rawArgs)
	case "submit_claims":
		return h.submit(rawArgs)
	}
	return mcpToolError(body{"error": "unknown tool: " + name})
}

// claimDatasets 列出可用于核对的数据集：授权数据与在用的加工结果。局部数据不能证明名次，不列出。
func claimDatasets(h *ruleConfigMCPHandler, owners map[string]string) []body {
	var out []body
	inputs := slices.Clone(h.job.inputs)
	h.mu.Lock()
	for _, p := range h.processed {
		if p.SupersededBy == "" {
			inputs = append(inputs, p.asInput())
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
		if unit := owners[in.ID]; unit != "" {
			entry["unit"] = unit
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
		return mcpToolError(body{"error": fmt.Sprintf("unknown dataset %q", args.Dataset)})
	}
	if err := substituteParamConditions(args.Filters, h.job.params); err != nil {
		return mcpToolError(body{"error": "filters: " + err.Error()})
	}
	res, err := executeMCPDatasetQuery(ds, args)
	if err != nil {
		return mcpToolError(body{"error": err.Error()})
	}
	return mcpToolOK(res)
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
	h.mu.Lock()
	defer h.mu.Unlock()
	byID := map[string]claimText{}
	for _, t := range h.texts {
		byID[t.ID] = t
	}
	var issues []string
	// returned 是已因写法问题退回的用语，不再重复提示遗漏。
	returned := map[string]string{}
	for _, c := range input.Claims {
		returned[c.Text] += c.Quote + "\n"
		t, ok := byID[c.Text]
		if !ok || c.Quote == "" || !strings.Contains(t.Text, c.Quote) {
			issues = append(issues, fmt.Sprintf("%s「%s」：text 须是任务中的编号，quote 须逐字取自该段文字", c.Text, c.Quote))
			continue
		}
		verdict, err := h.data.evaluateClaim(c)
		if err != nil {
			issues = append(issues, fmt.Sprintf("%s「%s」：%s", c.Text, c.Quote, err))
			continue
		}
		h.claims[c.key()] = c
		if !verdict.OK && !h.doubted[c.key()] {
			h.doubted[c.key()] = true
			issues = append(issues, fmt.Sprintf("%s「%s」按此声明计算不成立：%s。请核对数据集、对象范围、指标与方向是否对应原文；对应有误时改正，确认无误时原样重新提交这一条", c.Text, c.Quote, verdict.Fact))
		}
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
		slog.Info("claims returned", "title", h.data.job.title, "issues", len(issues))
		return mcpToolError(body{"accepted": false, "errors": issues, "feedback": "请只重新提交以下声明：\n- " + strings.Join(issues, "\n- ")})
	}
	h.done = true
	return mcpToolOK(body{"accepted": true, "conclusion": body{"claims": len(h.claims)}})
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
		for _, c := range h.claims {
			if c.Text != t.ID {
				continue
			}
			if c.Kind == claimSkip {
				skipped++
				continue
			}
			verdict, err := h.data.evaluateClaim(c)
			if err != nil {
				skipped++
				continue
			}
			checked++
			if !verdict.OK {
				wrong = append(wrong, falseClaim{path: t.path, quote: c.Quote, fact: verdict.Fact})
			}
		}
	}
	return checked, skipped, wrong
}
