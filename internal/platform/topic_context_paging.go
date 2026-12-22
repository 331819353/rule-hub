package platform

// Large analysis topics: keeping the topic writer's session bounded.
//
// get_topic_context and get_unit_conclusions return everything when it fits
// topicContextInlineBudget (unchanged behaviour). A topic with many units, or
// long unit conclusions, gets per-unit summaries instead — title, section
// headings, status, evidence count — and the writer reads full conclusions a
// few units at a time with get_unit_conclusion_detail. Nothing is summarized
// by a model: the detail tool serves the same conclusions and evidence ids,
// so figures stay exact and citations (u1, u1.e2) stay valid.

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const (
	// topicContextInlineBudget is the largest topic context or unit
	// conclusion list sent whole.
	topicContextInlineBudget = 64 << 10
	// topicUnitDesignSummaryRunes bounds a unit design in the summary form.
	topicUnitDesignSummaryRunes = 300
	// topicDetailMaxUnits bounds the units one detail call may ask for.
	topicDetailMaxUnits = 6
	// topicDetailBudget bounds one get_unit_conclusion_detail result.
	topicDetailBudget = 48 << 10
)

// fitTopicUnits shortens the unit designs of get_topic_context when the
// payload is over budget; the full designs come with the unit details.
func fitTopicUnits(payload body, units []body) {
	if encodedSize(payload) <= topicContextInlineBudget {
		return
	}
	for _, u := range units {
		if design, ok := u["design"].(string); ok {
			u["design"] = truncateRunes(design, topicUnitDesignSummaryRunes)
		}
		delete(u, "styleRules")
	}
	payload["contextPaging"] = body{
		"mode":   "outline",
		"notice": "关联单元较多，units 中的单元设计思路已截短、样式规则已省略；完整内容在 get_unit_conclusions 之后用 get_unit_conclusion_detail 按单元读取。",
	}
}

// unitConclusionItems is the full get_unit_conclusions entry of every unit.
func (h *analysisTopicMCPHandler) unitConclusionItems() []body {
	h.mu.Lock()
	wire := h.wireUnits
	h.mu.Unlock()
	items := make([]body, 0, len(wire))
	for i, w := range wire {
		item := body{
			"id":          w.ID,
			"sectionCode": h.units[i].SectionCode,
			"unit":        w.Unit,
			"status":      w.Status,
			"notes":       w.Notes,
		}
		if w.Design != "" {
			item["design"] = w.Design
		}
		if len(w.StyleRules) > 0 {
			item["styleRules"] = w.StyleRules
		}
		if w.Conclusion != nil {
			item["conclusion"] = w.Conclusion
		}
		items = append(items, item)
	}
	return items
}

// fitUnitConclusions replaces each unit's full conclusion with a summary when
// the list is over budget, and says how to read the details.
func fitUnitConclusions(payload body, items []body) {
	if encodedSize(payload) <= topicContextInlineBudget {
		return
	}
	for i, item := range items {
		items[i] = unitConclusionSummary(item)
	}
	payload["contextPaging"] = body{
		"mode": "outline",
		"notice": fmt.Sprintf("单元结论总量较大，units 只列出各单元摘要（标题、板块标题、证据数量）。请按主题设计思路决定阅读顺序，"+
			"用 get_unit_conclusion_detail(ids=[...]) 每次读取至多 %d 个单元的完整结论与证据，读完一批再读下一批；引用编号（u1、u1.e2）与完整结论一致。", topicDetailMaxUnits),
	}
}

// unitConclusionSummary is the compact form of one unit conclusion entry.
func unitConclusionSummary(item body) body {
	out := body{}
	for _, key := range []string{"id", "sectionCode", "unit", "status", "notes"} {
		if v, ok := item[key]; ok {
			out[key] = v
		}
	}
	if design, ok := item["design"].(string); ok {
		out["design"] = truncateRunes(design, topicUnitDesignSummaryRunes)
	}
	if c, ok := item["conclusion"].(*topicSynthesisConclusion); ok && c != nil {
		headings := make([]string, 0, len(c.Sections))
		for _, s := range c.Sections {
			headings = append(headings, cmp.Or(truncateRunes(stripConclusionInlineHTML(s.Heading), 60), "（无标题）"))
		}
		out["conclusionSummary"] = body{
			"title":     truncateRunes(stripConclusionInlineHTML(c.Title), 120),
			"headings":  headings,
			"evidence":  len(c.Evidence),
			"sizeBytes": encodedSize(c),
		}
	}
	return out
}

type mcpUnitDetailArgs struct {
	IDs []string `json:"ids"`
}

func topicUnitDetailTool() mcpToolDefinition {
	return mcpToolDefinition{
		Name:        "get_unit_conclusion_detail",
		Description: "按单元标识（如 u1）读取单元的完整结论、样式规则、设计思路与核心证据。仅在 get_unit_conclusions 返回 contextPaging（只给摘要）时需要，须先调用 get_unit_conclusions。",
		InputSchema: body{
			"type": "object",
			"properties": body{
				"ids": body{"type": "array", "items": body{"type": "string"}, "minItems": 1, "maxItems": topicDetailMaxUnits},
			},
			"required":             []string{"ids"},
			"additionalProperties": false,
		},
	}
}

// getUnitConclusionDetail serves full unit entries, fewer than asked when
// they would not fit topicDetailBudget (always at least one).
func (h *analysisTopicMCPHandler) getUnitConclusionDetail(rawArgs json.RawMessage) mcpToolResult {
	var args mcpUnitDetailArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return mcpToolError(body{"error": "invalid get_unit_conclusion_detail arguments: " + err.Error()})
	}
	if len(args.IDs) == 0 || len(args.IDs) > topicDetailMaxUnits {
		return mcpToolError(body{"error": fmt.Sprintf("ids must list 1 to %d units", topicDetailMaxUnits)})
	}
	h.mu.Lock()
	resolved := h.resolved
	h.mu.Unlock()
	if !resolved {
		return mcpToolError(body{"error": "请先调用 get_unit_conclusions 获取单元结论。"})
	}
	items := h.unitConclusionItems()
	var page []body
	var unknown []string
	for _, id := range args.IDs {
		i := slices.IndexFunc(items, func(item body) bool { return strings.EqualFold(fmt.Sprint(item["id"]), strings.TrimSpace(id)) })
		if i < 0 {
			unknown = append(unknown, id)
			continue
		}
		page = append(page, items[i])
	}
	if len(page) == 0 {
		return mcpToolError(body{"error": fmt.Sprintf("unknown unit ids %v; available: u1–u%d", unknown, len(items))})
	}
	out := body{"units": page}
	var rest []string
	for len(page) > 1 && encodedSize(out) > topicDetailBudget {
		rest = append([]string{fmt.Sprint(page[len(page)-1]["id"])}, rest...)
		page = page[:len(page)-1]
		out["units"] = page
	}
	if len(rest) > 0 {
		out["remaining"] = rest
		out["notice"] = "结果较大，本次只返回了部分单元：请用 remaining 中的编号再次读取。"
	}
	if len(unknown) > 0 {
		out["unknown"] = unknown
	}
	return mcpToolOK(out)
}
