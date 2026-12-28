package platform

// 较大的分析单元：把一次会话读到的内容控制在上下文窗口之内。
//
//  1. 分层上下文：get_unit_context 放得下时一次返回全部；放不下时依次改为设计思路开头加大纲、规则索引、去掉样例行，
//     其余由智能体用 get_unit_context_part 按需读取。
//  2. 分批撰写：结果表较多时逐批撰写再成稿（见 unit_batch_writing.go），各批内容由成稿阶段用 get_group_findings 读取。
//  3. 降级交付：成稿没有完成时，把各批内容合并交付并标为未完全验证，不使整个单元失败。
//
// 各阶段有各自的处理器与会话凭证，但共用同一份执行状态，加工结果、豁免、断言与数字台账因此前后一致。

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// unitContextInlineBudget is the largest get_unit_context result sent
	// whole; above it the context is tiered (see fitUnitContext).
	unitContextInlineBudget = 48 << 10
	// unitDesignExcerptRunes is how much of a long design the tiered
	// context includes; the rest is read with get_unit_context_part.
	unitDesignExcerptRunes = 2400
	// unitDesignPartRunes bounds one design page of get_unit_context_part.
	unitDesignPartRunes = 8000
	// unitContextPartBudget bounds one get_unit_context_part or
	// get_group_findings result in bytes.
	unitContextPartBudget = 40 << 10
	// unitCardPartDefault and unitCardPartMax are the default and largest
	// page sizes for rule cards and field notes.
	unitCardPartDefault = 8
	unitCardPartMax     = 16
	// unitDesignOutlineMax bounds the headings listed in a design outline.
	unitDesignOutlineMax = 60

	unitStageSingle = ""      // 由一个会话撰写整份结论
	unitStageBatch  = "batch" // 分批撰写中的一批
	unitStageMerge  = "merge" // 各批完成后的成稿
)

// unitBatchFinding 是一批撰写提交的内容及其核对结果。
type unitBatchFinding struct {
	Batch        int
	Report       *topicConclusionReport
	Verification verificationReport
}

// unitBatchPlan 是分批撰写中的一批：批次编号与本批的结果表（p… 或 d…）。
type unitBatchPlan struct {
	Batch  int
	Tables []string
}

// stageView 返回另一阶段的处理器，与原处理器共用执行状态。
func (h *ruleConfigMCPHandler) stageView(stage string) *ruleConfigMCPHandler {
	return &ruleConfigMCPHandler{job: h.job, ruleConfigShared: h.ruleConfigShared, draft: &submissionStore{}, numberMode: h.numberMode,
		recomputeMode: h.recomputeMode, recomputeRun: h.recomputeRun, arbitrationRun: h.arbitrationRun, unitDeadline: h.unitDeadline, stage: stage}
}

// computeQuota decides whether this stage may add n compute results. Like
// processed datasets, the cap of computeMaxResults counts only the stage's
// own results, and the total is bounded per stage. It must be called with
// h.mu held; the error is the message for the agent, empty when allowed.
func (h *ruleConfigMCPHandler) computeQuota(n int) string {
	own := 0
	for id := range h.computed {
		if h.owners[id] == h.batch {
			own++
		}
	}
	if own+n > computeMaxResults {
		hint := ""
		if h.stage == unitStageMerge {
			hint = "；各批的计算结果（见 get_group_findings 的 computed）已在台账中，可直接以 {c…} 引用，不必重算"
		}
		next := "本阶段不能再新增计算，请直接用已有结果撰写并提交，没有算出的数字不要写"
		if left := computeMaxResults - own; left > 0 {
			next = fmt.Sprintf("最多还能新增 %d 项，请只保留结论必须写到的数字，其余直接用已有结果", left)
		}
		return fmt.Sprintf("每个阶段最多保存 %d 项计算结果，本阶段已有 %d 项，这次提交的 %d 项放不下，一项都没有保存。%s。不要原样重交%s", computeMaxResults, own, n, next, hint)
	}
	return ""
}

// groupComputed lists the compute results a group produced, in id order.
func (h *ruleConfigMCPHandler) groupComputed(group int) []body {
	h.mu.Lock()
	defer h.mu.Unlock()
	var ids []string
	for id := range h.computed {
		if h.owners[id] == group {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b string) int { return cardOrdinal(a) - cardOrdinal(b) })
	out := make([]body, 0, len(ids))
	for _, id := range ids {
		out = append(out, body{"id": id, "label": h.computedLabels[id], "value": formatRatValue(h.computed[id])})
	}
	return out
}

// ---------------------------------------------------------------------------
// Tiered get_unit_context
// ---------------------------------------------------------------------------

// fitUnitContext returns the payload unchanged when it fits
// unitContextInlineBudget. Otherwise it degrades it one step at a time until
// it fits: design excerpt and outline, rule index, no sample rows. Whatever
// is left out stays readable with get_unit_context_part.
func (h *ruleConfigMCPHandler) fitUnitContext(payload body) body {
	if encodedSize(payload) <= unitContextInlineBudget {
		return payload
	}
	var omitted []string
	if design, _ := payload["designMarkdown"].(string); utf8.RuneCountInString(design) > unitDesignExcerptRunes {
		excerpt := cutAtLine(design, 0, unitDesignExcerptRunes)
		payload["designMarkdown"] = excerpt
		payload["designOutline"] = designOutline(design)
		payload["designPaging"] = body{"totalChars": utf8.RuneCountInString(design), "nextOffset": utf8.RuneCountInString(excerpt)}
		omitted = append(omitted, "designMarkdown 只给出开头部分与标题大纲：请用 get_unit_context_part(part=\"design\", offset=designPaging.nextOffset) 继续读取")
	}
	if encodedSize(payload) > unitContextInlineBudget {
		if rules, ok := payload["polishedRules"].(body); ok {
			payload["polishedRules"] = h.ruleIndex(rules)
			omitted = append(omitted, "polishedRules 只给出规则索引（编号、标题、断言数量）：处理某条规则前，请用 get_unit_context_part(part=\"logicCards\" 或 \"styleCards\", ids=[...]) 读取完整说明与断言；fieldNotes 用 part=\"fieldNotes\" 读取")
		}
	}
	if encodedSize(payload) > unitContextInlineBudget {
		if datasets, ok := payload["datasets"].([]body); ok {
			for _, ds := range datasets {
				delete(ds, "sampleRows")
			}
			omitted = append(omitted, "datasets 省略了样例行：请用 query_dataset 查看数据")
		}
	}
	payload["contextPaging"] = body{
		"mode":   "outline",
		"notice": "本单元上下文较大，已分层返回，避免一次读入过多内容。" + strings.Join(omitted, "；") + "。按需分批读取，读过的内容无需重复读取。",
	}
	return payload
}

// ruleIndex is the compact polishedRules of a tiered context: ids, titles,
// scopes and check counts, without instructions.
func (h *ruleConfigMCPHandler) ruleIndex(rules body) body {
	index := func(cards []body) []body {
		out := make([]body, 0, len(cards))
		for _, card := range cards {
			entry := body{"id": card["id"], "title": card["title"]}
			if ds, ok := card["datasets"]; ok {
				entry["datasets"] = ds
			}
			if checks, ok := card["assertions"].([]body); ok {
				entry["assertionCount"] = len(checks)
			}
			if checks, ok := card["statements"].([]body); ok {
				entry["statementCount"] = len(checks)
			}
			out = append(out, entry)
		}
		return out
	}
	logic, _ := rules["logicCards"].([]body)
	style, _ := rules["styleCards"].([]body)
	notes, _ := rules["fieldNotes"].([]body)
	out := body{
		"summary":         rules["summary"],
		"logicCards":      index(logic),
		"styleCards":      index(style),
		"fieldNoteCount":  len(notes),
		"detailAvailable": true,
	}
	if ctx, ok := rules["statementContext"]; ok {
		out["statementContext"] = ctx
	}
	return out
}

// designOutline lists the markdown headings of a design, bounded.
func designOutline(design string) []string {
	var out []string
	for _, line := range strings.Split(design, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, truncateRunes(line, 80))
		if len(out) >= unitDesignOutlineMax {
			break
		}
	}
	return out
}

// cutAtLine returns up to limit runes of text starting at rune offset start,
// ending at the last line break of the second half of that window when there
// is one, so pages do not split lines.
func cutAtLine(text string, start, limit int) string {
	runes := []rune(text)
	if start >= len(runes) {
		return ""
	}
	end := min(len(runes), start+limit)
	if end < len(runes) {
		for i := end - 1; i > start+limit/2; i-- {
			if runes[i] == '\n' {
				end = i + 1
				break
			}
		}
	}
	return string(runes[start:end])
}

// encodedSize is the JSON size of a tool payload in bytes.
func encodedSize(value any) int {
	encoded, err := json.Marshal(value)
	if err != nil {
		return 0
	}
	return len(encoded)
}

// ---------------------------------------------------------------------------
// get_unit_context_part
// ---------------------------------------------------------------------------

type mcpContextPartArgs struct {
	Part   string   `json:"part"`
	IDs    []string `json:"ids,omitempty"`
	Offset int      `json:"offset,omitempty"`
	Limit  int      `json:"limit,omitempty"`
}

func unitContextPartTool() mcpToolDefinition {
	return mcpToolDefinition{
		Name: "get_unit_context_part",
		Description: "分批读取分析单元上下文中未一次返回的部分（仅当 get_unit_context 返回 contextPaging 时需要）：" +
			"part=design 按字符偏移读取设计思路；part=logicCards / styleCards 按 ids 或 offset/limit 读取规则的完整说明、断言与表述断言；part=fieldNotes 读取字段提示。返回 nextOffset 表示还有后续内容。",
		InputSchema: body{
			"type": "object",
			"properties": body{
				"part":   body{"type": "string", "enum": []string{"design", "logicCards", "styleCards", "fieldNotes"}},
				"ids":    body{"type": "array", "items": body{"type": "string"}, "maxItems": unitCardPartMax, "description": "要读取的规则编号（如 L3、S1）；给出时忽略 offset/limit"},
				"offset": body{"type": "integer", "minimum": 0, "description": "design 为字符偏移；其余为条目偏移"},
				"limit":  body{"type": "integer", "minimum": 1, "maximum": unitCardPartMax, "description": "条目数（design 不适用）"},
			},
			"required":             []string{"part"},
			"additionalProperties": false,
		},
	}
}

// getUnitContextPart serves one bounded page of the unit context.
func (h *ruleConfigMCPHandler) getUnitContextPart(rawArgs json.RawMessage) mcpToolResult {
	var args mcpContextPartArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return mcpToolError(body{"error": "invalid get_unit_context_part arguments: " + err.Error()})
	}
	if args.Offset < 0 {
		return mcpToolError(body{"error": "offset must be >= 0"})
	}
	switch args.Part {
	case "design":
		design := unitDesignOrDefault(h.job.design)
		total := utf8.RuneCountInString(design)
		if args.Offset >= total {
			return mcpToolOK(body{"part": "design", "offset": args.Offset, "totalChars": total, "text": "", "done": true})
		}
		text := cutAtLine(design, args.Offset, unitDesignPartRunes)
		next := args.Offset + utf8.RuneCountInString(text)
		out := body{"part": "design", "offset": args.Offset, "totalChars": total, "text": text, "done": next >= total}
		if next < total {
			out["nextOffset"] = next
		}
		return mcpToolOK(out)
	case "logicCards":
		return pageEntries("logicCards", h.logicCardEntries(), args)
	case "styleCards":
		return pageEntries("styleCards", h.styleCardEntries(), args)
	case "fieldNotes":
		notes := []body{}
		for i, n := range h.ruleOptimization().FieldNotes {
			notes = append(notes, body{"id": "F" + strconv.Itoa(i+1), "datasetIds": n.DatasetIDs, "message": n.Message})
		}
		return pageEntries("fieldNotes", notes, args)
	default:
		return mcpToolError(body{"error": "part must be one of design, logicCards, styleCards, fieldNotes"})
	}
}

// pageEntries returns the requested entries (by id, else by offset/limit),
// dropping trailing ones until the page fits unitContextPartBudget.
func pageEntries(part string, entries []body, args mcpContextPartArgs) mcpToolResult {
	var page []body
	next := -1
	if len(args.IDs) > 0 {
		if len(args.IDs) > unitCardPartMax {
			return mcpToolError(body{"error": fmt.Sprintf("at most %d ids per call", unitCardPartMax)})
		}
		var unknown []string
		for _, id := range args.IDs {
			i := slices.IndexFunc(entries, func(e body) bool { return strings.EqualFold(fmt.Sprint(e["id"]), strings.TrimSpace(id)) })
			if i < 0 {
				unknown = append(unknown, id)
				continue
			}
			page = append(page, entries[i])
		}
		if len(page) == 0 {
			return mcpToolError(body{"error": fmt.Sprintf("unknown %s ids %v; available: %s", part, unknown, entryRange(entries))})
		}
	} else {
		limit := cmp.Or(args.Limit, unitCardPartDefault)
		if limit < 1 || limit > unitCardPartMax {
			return mcpToolError(body{"error": fmt.Sprintf("limit must be between 1 and %d", unitCardPartMax)})
		}
		start := min(args.Offset, len(entries))
		end := min(start+limit, len(entries))
		page = entries[start:end]
		if end < len(entries) {
			next = end
		}
	}
	// Keep at least one entry so a single oversized card is still readable.
	for len(page) > 1 && encodedSize(page) > unitContextPartBudget {
		page = page[:len(page)-1]
		if len(args.IDs) == 0 {
			next = args.Offset + len(page)
		}
	}
	out := body{"part": part, "total": len(entries), "items": page}
	if len(args.IDs) > 0 && len(page) < len(args.IDs) {
		out["notice"] = "结果较大，只返回了部分条目：请用剩余的编号再次读取。"
	}
	if next >= 0 {
		out["nextOffset"] = next
	}
	return mcpToolOK(out)
}

// entryRange describes the ids available, for errors.
func entryRange(entries []body) string {
	if len(entries) == 0 {
		return "none"
	}
	return fmt.Sprintf("%v–%v (%d)", entries[0]["id"], entries[len(entries)-1]["id"], len(entries))
}

// ---------------------------------------------------------------------------
// Group split
// ---------------------------------------------------------------------------

// groupFinding returns the draft of one group, if submitted.
func (h *ruleConfigMCPHandler) groupFinding(group int) *unitBatchFinding {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.batchFindings[group]
}

// sortedFindings returns every submitted group draft in group order.
func (h *ruleConfigMCPHandler) sortedFindings() []*unitBatchFinding {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := slices.Collect(maps.Values(h.batchFindings))
	slices.SortFunc(out, func(a, b *unitBatchFinding) int { return a.Batch - b.Batch })
	return out
}

// groupFindingIndex is the merge stage's overview of the group drafts.
func (h *ruleConfigMCPHandler) groupFindingIndex() []body {
	findings := h.sortedFindings()
	out := make([]body, 0, len(findings))
	for _, f := range findings {
		headings := make([]string, 0, len(f.Report.Sections))
		for _, s := range f.Report.Sections {
			headings = append(headings, cmp.Or(truncateRunes(stripConclusionInlineHTML(s.Heading), 60), "（无标题）"))
		}
		entry := body{
			"group":        f.Batch,
			"title":        truncateRunes(stripConclusionInlineHTML(f.Report.Title), 120),
			"headings":     headings,
			"evidence":     len(f.Report.Evidence),
			"verification": f.Verification.Status,
		}
		entry["tables"] = h.batchTablesOf(f.Batch)
		out = append(out, entry)
	}
	return out
}

// inlineFindings 在分组发现不长时随上下文一次给出，省去逐组读取；较长时只留索引，由 get_group_findings 分批读取。
func (h *ruleConfigMCPHandler) inlineFindings(payload body) {
	index, _ := payload["groupFindings"].([]body)
	findings := h.sortedFindings()
	if len(index) != len(findings) {
		return
	}
	details := make([]body, len(findings))
	for i, f := range findings {
		details[i] = body{"sections": f.Report.Sections}
		if computed := h.groupComputed(f.Batch); len(computed) > 0 {
			details[i]["computed"] = computed
		}
	}
	if len(findings) == 0 || encodedSize(details) > batchFindingsBudget {
		return
	}
	for i := range index {
		maps.Copy(index[i], details[i])
	}
	payload["groupFindingsNotice"] = "groupFindings 已附各批的完整内容（sections 与 computed），不需要再调用 get_group_findings。"
}

// missingGroups lists the planned groups with no draft, with their rules.
func (h *ruleConfigMCPHandler) missingGroups() []body {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []body
	for _, plan := range h.batchPlans {
		if h.batchFindings[plan.Batch] == nil {
			out = append(out, body{"group": plan.Batch, "tables": plan.Tables})
		}
	}
	return out
}

type mcpGroupFindingsArgs struct {
	Group  int `json:"group"`
	Offset int `json:"offset,omitempty"`
}

func groupFindingsTool() mcpToolDefinition {
	return mcpToolDefinition{
		Name:        "get_group_findings",
		Description: "读取一批已保存的内容（标题、板块、引用的数据行与核验状态）。按 groupFindings 索引逐批读取；板块较多时返回 nextOffset，用 offset 继续读取。",
		InputSchema: body{
			"type": "object",
			"properties": body{
				"group":  body{"type": "integer", "minimum": 1},
				"offset": body{"type": "integer", "minimum": 0, "description": "从第几个板块开始"},
			},
			"required":             []string{"group"},
			"additionalProperties": false,
		},
	}
}

// getGroupFindings serves one group draft, a bounded run of sections at a
// time, with the dataset rows it cites so the merge can cite them again.
func (h *ruleConfigMCPHandler) getGroupFindings(rawArgs json.RawMessage) mcpToolResult {
	var args mcpGroupFindingsArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return mcpToolError(body{"error": "invalid get_group_findings arguments: " + err.Error()})
	}
	f := h.groupFinding(args.Group)
	if f == nil {
		return mcpToolError(body{"error": fmt.Sprintf("group %d has no findings; see groupFindings in get_unit_context", args.Group)})
	}
	if args.Offset < 0 || args.Offset > len(f.Report.Sections) {
		return mcpToolError(body{"error": fmt.Sprintf("offset must be between 0 and %d", len(f.Report.Sections))})
	}
	refs := make([]body, 0, len(f.Report.Evidence))
	for _, ev := range f.Report.Evidence {
		dataset, _, _ := strings.Cut(ev.ID, ".")
		refs = append(refs, body{"dataset": dataset, "row": ev.Row})
	}
	sections := f.Report.Sections[args.Offset:]
	out := body{
		"group":        f.Batch,
		"title":        f.Report.Title,
		"sections":     sections,
		"references":   refs,
		"verification": body{"status": f.Verification.Status, "failures": f.Verification.Failures},
		"computed":     h.groupComputed(f.Batch),
	}
	for len(sections) > 1 && encodedSize(out) > unitContextPartBudget {
		sections = sections[:len(sections)-1]
		out["sections"] = sections
		out["nextOffset"] = args.Offset + len(sections)
	}
	return mcpToolOK(out)
}

// mergeFindingsFallback joins the group drafts into one unit conclusion when
// the merge stage could not finish: sections in group order (within the
// section limit), evidence deduplicated, styled runs moved to the new section
// positions. The full gate is run for the record, and a failing result is
// marked unverified, as the gate would after its retries.
func (h *ruleConfigMCPHandler) mergeFindingsFallback() *topicConclusionReport {
	findings := h.sortedFindings()
	if len(findings) == 0 {
		return nil
	}
	report := &topicConclusionReport{Method: "unit-analysis", Title: sanitizeAndClipConclusionText(h.job.title, 400)}
	if strings.TrimSpace(stripConclusionInlineHTML(report.Title)) == "" {
		report.Title = findings[0].Report.Title
	}
	seen := map[string]bool{}
	for _, f := range findings {
		offset := len(report.Sections)
		for i, section := range f.Report.Sections {
			if len(report.Sections) >= 10 {
				break
			}
			report.Sections = append(report.Sections, section)
			prefix := fmt.Sprintf("/sections/%d", i)
			for path, parts := range f.Report.StyledText {
				if path == prefix || strings.HasPrefix(path, prefix+"/") {
					if report.StyledText == nil {
						report.StyledText = map[string][]conclusionPart{}
					}
					report.StyledText[fmt.Sprintf("/sections/%d", offset+i)+strings.TrimPrefix(path, prefix)] = parts
				}
			}
		}
		for _, ev := range f.Report.Evidence {
			if !seen[ev.ID] && len(report.Evidence) < 120 {
				seen[ev.ID] = true
				report.Evidence = append(report.Evidence, ev)
			}
		}
	}
	if len(report.Sections) == 0 {
		return nil
	}
	verification := h.runVerification()
	results, failures, warnings := checkConclusionStatements(h.logicCardRefs(), h.statementScope(), report)
	verification.addStatementResults(results, failures, warnings)
	if verification.Status == verificationFailed {
		verification.Status = verificationUnverified
	}
	report.Verification = &verification
	h.attachChain(report)
	return report
}

// cardOrdinal is the number of a card id (L12 → 12), for ordering.
func cardOrdinal(id string) int {
	n, _ := strconv.Atoi(strings.TrimLeft(id, "LSFc"))
	return n
}
