package platform

// Large analysis units: keeping one model session within its context window.
//
// A unit's design, rules and data can outgrow one model session. Three
// mechanisms keep the work going, all on the platform side, so the agent
// runtime only ever sees bounded tool results:
//
//  1. Tiered context: get_unit_context returns everything when it fits
//     unitContextInlineBudget (the usual case, unchanged). Otherwise it
//     degrades step by step — design excerpt plus outline, then a rule index
//     (ids and titles), then no sample rows — and the agent reads the rest on
//     demand with get_unit_context_part.
//  2. Group split: when the logic rules themselves are too many for one
//     session (planUnitGroups), runUnitAnalysis runs one group stage per
//     slice of rules. Each group processes, verifies and drafts findings for
//     its own rules only. A merge stage then reads the drafts one group at a
//     time (get_group_findings) and writes the unit conclusion, which the full
//     gate checks against every rule.
//  3. Degraded delivery: when the merge stage cannot finish, the group drafts
//     are concatenated into one conclusion marked unverified, instead of
//     failing the whole unit.
//
// Every stage has its own handler and execution token but shares one
// ruleConfigShared, so processed datasets (p1…), waivers, declared
// assertions and the number ledger carry over from group runs to the merge.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"rulehub/internal/engine"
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

	// A unit is split into group stages when it has more logic cards than
	// unitSplitCardThreshold, or when its logic cards encode to more than
	// unitSplitBytesThreshold.
	unitSplitCardThreshold  = 24
	unitSplitBytesThreshold = 48 << 10
	// Each group takes at most unitGroupMaxCards cards and unitGroupCardBudget
	// bytes of card text, with at most unitMaxGroups groups per unit.
	unitGroupMaxCards   = 12
	unitGroupCardBudget = 24 << 10
	unitMaxGroups       = 6
	// groupInlineBudget bounds the group drafts the merge context includes in
	// full; longer drafts are read with get_group_findings.
	groupInlineBudget = 12 << 10
	// unitGroupConcurrency bounds the group stages running at once.
	unitGroupConcurrency = 3

	unitStageSingle = "" // 规则不多时一次会话完成全部工作
	unitStageGroup  = "group"
	unitStageMerge  = "merge"
	unitStageBatch  = "batch" // 分批撰写中的一批，见 unit_batch_writing.go
)

// unitGroupFinding is the draft one group stage submitted: a normalized
// conclusion covering its rules, and the verification of those rules.
type unitGroupFinding struct {
	Group        int
	Cards        []string
	Report       *topicConclusionReport
	Verification verificationReport
}

// unitGroupPlan is one group stage: its number and the logic cards it owns.
// Datasets is set when the unit is split by dataset (planDatasetGroups): the
// group then owns those datasets, with every rule that applies to them.
type unitGroupPlan struct {
	Group    int
	Cards    []string
	Datasets []string
	// Tables 是分批撰写时本批的结果表编号（p… 或 d…），其他分组为空。
	Tables []string
}

// ---------------------------------------------------------------------------
// Stage views
// ---------------------------------------------------------------------------

// groupView returns the handler of one group stage, sharing this handler's
// execution state.
func (h *ruleConfigMCPHandler) groupView(plan unitGroupPlan) *ruleConfigMCPHandler {
	focus := make(map[string]bool, len(plan.Cards))
	for _, id := range plan.Cards {
		focus[id] = true
	}
	var datasets map[string]bool
	for _, id := range plan.Datasets {
		if datasets == nil {
			datasets = map[string]bool{}
		}
		datasets[id] = true
	}
	return &ruleConfigMCPHandler{job: h.job, ruleConfigShared: h.ruleConfigShared, draft: &submissionStore{}, numberMode: h.numberMode,
		recomputeMode: h.recomputeMode, recomputeRun: h.recomputeRun, arbitrationRun: h.arbitrationRun, stage: unitStageGroup, group: plan.Group, focus: focus, datasets: datasets}
}

// mergeView returns the handler of the merge stage, sharing this handler's
// execution state.
func (h *ruleConfigMCPHandler) mergeView() *ruleConfigMCPHandler {
	return &ruleConfigMCPHandler{job: h.job, ruleConfigShared: h.ruleConfigShared, draft: &submissionStore{}, numberMode: h.numberMode,
		recomputeMode: h.recomputeMode, recomputeRun: h.recomputeRun, arbitrationRun: h.arbitrationRun, stage: unitStageMerge}
}

// scopedCardRefs returns the logic cards this stage is responsible for: the
// group's own cards in a group stage, every card otherwise.
func (h *ruleConfigMCPHandler) scopedCardRefs() []logicCardRef {
	refs := h.logicCardRefs()
	if h.stage != unitStageGroup {
		return refs
	}
	return h.limitDatasets(slices.DeleteFunc(refs, func(ref logicCardRef) bool { return !h.focus[ref.ID] }))
}

// scopeVerification adapts a verification of the scoped cards to a group
// stage: processing steps that cite another group's rules are not unknown
// rules, they belong to that group and are checked by the merge stage.
func (h *ruleConfigMCPHandler) scopeVerification(report verificationReport) verificationReport {
	// 按数据集分组时，组内可以看到适用的全部规则，核验结果不必放宽。
	if h.stage != unitStageGroup || h.datasets != nil {
		return report
	}
	all := map[string]bool{}
	for _, ref := range h.logicCardRefs() {
		all[ref.ID] = true
	}
	report.Failures = slices.DeleteFunc(report.Failures, func(issue verificationIssue) bool {
		// 各组并行加工，组内看不到其他组的筛选，也不能替换对方的结果；是否落实全部筛选由汇总阶段检查。
		return issue.Code == "FILTER_NOT_APPLIED" || issue.Code == "RULE_REF_UNKNOWN" && all[issue.RuleRef] && !h.focus[issue.RuleRef]
	})
	switch {
	case len(report.Failures) > 0:
		report.Status = verificationFailed
	case len(report.Warnings) > 0:
		report.Status = verificationWarnings
	default:
		report.Status = verificationPassed
	}
	return report
}

// processLimitMost 是按规则放宽后的结果集上限，避免单元占用过多内存。
const processLimitMost = 400

// processStoredMost 是每个阶段保存的结果集总量上限，含已被替换的。单独封顶，使在用上限放宽时内存占用不随之成倍增加。
const processStoredMost = 600

// processLimit 是一个阶段同时使用的加工结果集上限：数据集较多时随数量放宽，使每个数据集都能有一份明细和一份汇总。
// 核验要求每条规则在每个适用数据集上都有实现，粒度不同的规则又不能共用一份结果；必要的份数更多时以它为准，
// 否则平台一边要求补齐规则、一边不允许新建，怎样编排都无法完成。
func (h *ruleConfigMCPHandler) processLimit() int {
	base := max(mcpProcessMaxDatasets, 2*len(h.job.inputs))
	return max(base, min(h.neededResults(), processLimitMost)) + h.plannedResults
}

// neededResults 统计本阶段的规则与指标在各适用数据集上共需多少份实现，即每条规则都不与其他规则共用结果时的份数。
// 范围与 chainCardRefs 相同；调用方可能持有 h.mu，因此直接读取规则卡片，不经过会加锁的方法。
func (h *ruleConfigMCPHandler) neededResults() int {
	opt, grouped := h.ruleOptimization(), h.stage == unitStageGroup
	needed := 0
	add := func(card engine.RuleCard) {
		if !card.Rendered() {
			needed += len(h.ownDatasets(h.cardDatasets(card)))
		}
	}
	for i, card := range opt.LogicCards {
		if !grouped || h.focus["L"+strconv.Itoa(i+1)] {
			add(card)
		}
	}
	if grouped && h.datasets == nil {
		return needed
	}
	for _, card := range opt.StyleCards {
		if card.Category == engine.CardDisplay {
			add(card)
		}
	}
	for _, m := range opt.Metrics {
		if m.Chained() {
			add(engine.RuleCard{RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: m.DatasetIDs}})
		}
	}
	return needed
}

// processQuota decides whether this stage may store one more processed
// dataset, replacing the one named by replaces (if any), and returns that
// dataset. It must be called with h.mu held; the error is the message for the
// agent, empty when allowed.
//
//   - Replacing: a group stage may only replace the datasets it built itself,
//     since the others implement another group's rules; the merge stage and
//     single-session runs may replace any.
//   - In-use cap: processLimit active (not replaced) datasets per
//     stage, counting only the stage's own. A replacement does not add one,
//     so repairing processing is never blocked.
//   - Hard ceiling: three times the cap (at most processStoredMost) per stage, replaced ones included,
//     bounding the memory of one unit analysis.
func (h *ruleConfigMCPHandler) processQuota(replaces string) (*processedDataset, string) {
	owner := func(p *processedDataset) int { return h.owners[p.ID] }
	var replaced *processedDataset
	if r := strings.TrimSpace(replaces); r != "" {
		for _, p := range h.processed {
			if strings.EqualFold(p.ID, r) {
				replaced = p
			}
		}
		if replaced == nil {
			return nil, fmt.Sprintf("replaces: unknown processed dataset %q", r)
		}
		if h.stage == unitStageGroup && owner(replaced) != h.group {
			return nil, fmt.Sprintf("replaces: %s 由%s建立，实现的是其他分组的规则，本组不能替换；请新建结果集，或替换本组建立的结果集（%s）",
				replaced.ID, stageName(owner(replaced)), strings.Join(h.ownActiveIDs(), "、"))
		}
	}
	if len(h.processed) < h.processLimit() {
		return replaced, "" // 总数未到上限，不必再区分中间结果
	}
	// 被其他有效结果继续加工的中间结果不占名额：分步加工时它们必须保留，计入会使数据集较多的单元无法完成。
	upstream := map[string]bool{}
	for _, p := range h.processed {
		if p.SupersededBy == "" {
			for _, id := range p.summary(0).upstream() {
				upstream[id] = true
			}
		}
	}
	active := 0
	for _, p := range h.processed {
		if p.SupersededBy == "" && owner(p) == h.group && !upstream[p.ID] {
			active++
		}
	}
	if replaced == nil && active >= h.processLimit() {
		scope := "analysis"
		if h.stage == unitStageGroup {
			scope = "group"
		}
		return nil, fmt.Sprintf("at most %d processed datasets in use per %s：不要再新建。已算出的结果直接使用；要修正或补充规则时，填 replaces 取代同一来源的旧结果。现有结果：%s",
			h.processLimit(), scope, strings.Join(h.ownActiveLabels(), "；"))
	}
	stages := 1
	if len(h.groupPlans) > 0 {
		stages = len(h.groupPlans) + 1
	}
	if ceiling := (min(h.processLimit()*3, processStoredMost) + h.plannedResults) * stages; len(h.processed) >= ceiling {
		return nil, fmt.Sprintf("at most %d processed datasets per analysis, replaced ones included; reuse the existing ones", ceiling)
	}
	return replaced, ""
}

// computeQuota decides whether this stage may add n compute results. Like
// processed datasets, the cap of computeMaxResults counts only the stage's
// own results, and the total is bounded per stage. It must be called with
// h.mu held; the error is the message for the agent, empty when allowed.
func (h *ruleConfigMCPHandler) computeQuota(n int) string {
	own := 0
	for id := range h.computed {
		if h.owners[id] == h.group {
			own++
		}
	}
	if own+n > computeMaxResults {
		hint := ""
		if h.stage == unitStageMerge {
			hint = "；分组的计算结果（见 get_group_findings 的 computed）已在台账中，可直接以 {c…} 引用，不必重算"
		}
		return fmt.Sprintf("compute supports at most %d results per execution stage (this stage has %d)%s", computeMaxResults, own, hint)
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

// ownActiveIDs lists the active processed datasets this stage built. It
// must be called with h.mu held.
func (h *ruleConfigMCPHandler) ownActiveIDs() []string {
	var out []string
	for _, p := range h.processed {
		if p.SupersededBy == "" && h.owners[p.ID] == h.group {
			out = append(out, p.ID)
		}
	}
	if len(out) == 0 {
		return []string{"无"}
	}
	return out
}

// stageName names the stage that built a processed dataset, for messages.
func stageName(group int) string {
	if group == 0 {
		return "汇总阶段"
	}
	return fmt.Sprintf("分组 %d", group)
}

// stageContext adds what a group or merge stage needs to know to the
// get_unit_context payload.
func (h *ruleConfigMCPHandler) stageContext(payload body) body {
	switch h.stage {
	case unitStageGroup:
		if h.datasets != nil {
			payload["stage"] = h.datasetStageContext()
			break
		}
		ids := slices.Sorted(maps.Keys(h.focus))
		slices.SortFunc(ids, func(a, b string) int { return cardOrdinal(a) - cardOrdinal(b) })
		payload["stage"] = body{
			"kind":  unitStageGroup,
			"group": h.group,
			"rules": ids,
			"notice": fmt.Sprintf("本单元逻辑规则较多，已拆分为多个分组子任务。本次为第 %d 组，只负责规则 %s：polishedRules.logicCards 仅列出这些规则。"+
				"请只为这些规则加工、核验（verify_processing 只核验本组规则），再用 submit_unit_conclusion 提交本组的分析发现（标题写本组主题，板块写本组规则的结论与数据）。"+
				"本组提交是中间稿，样式规则与最终结构由汇总阶段处理；不要处理其他规则。"+
				"其他分组同时在运行，加工结果集编号会交错：本组最多同时使用 %d 个自己建立的结果集，replaces 只能替换本组建立的结果集。", h.group, cardRange(ids), h.processLimit()),
		}
	case unitStageBatch:
		h.batchContext(payload)
	case unitStageMerge:
		if h.batched {
			h.batchFinalContext(payload)
			break
		}
		payload["stage"] = body{
			"kind": unitStageMerge,
			"notice": "本单元规则或数据集较多，已由分组子任务分别加工、核验并起草了分组发现。请先查看 groupFindings 索引，用 get_group_findings 逐组读取，整合成一份完整、不重复的单元结论，落实样式规则后用 submit_unit_conclusion 提交。" +
				"分组发现中的数字都来自分组的加工、查询或计算，已登记在本次数字台账中，可直接沿用，不需要重新查询或重算；分组的计算结果（get_group_findings 的 computed）可直接以 {c…} 引用。" +
				"只为整合时新出现的派生数字（例如跨组比较）调用 compute，只在需要核对或补充时查询加工结果集（processedDatasets 中的 p 编号）。提交会按全部规则核验。",
		}
		payload["groupFindings"] = h.groupFindingIndex()
		if failed := h.missingGroups(); len(failed) > 0 {
			payload["missingGroups"] = failed
			payload["missingGroupNotice"] = "上述分组未能产出分组发现：请在本阶段自行为这些规则加工并核验，或在 verify_processing 的 waivers 中说明原因。"
		}
		previews := h.resultPreviews(func(*processedDataset) bool { return true })
		if results := previews["results"].([]body); len(results) > 0 {
			payload["processedDatasets"] = results
			payload["processedNotice"] = "processedDatasets 已附各加工结果的数据行，直接以 p 编号与 _row 引用；returnedRows 小于 rowCount 时才需要用 query_dataset 读取其余行。"
			built := map[string]bool{}
			for _, result := range results {
				built[fmt.Sprint(result["source"])] = true
			}
			dropSamples(payload, built)
		}
		h.inlineFindings(payload)
	}
	return payload
}

// compactProcessed lists the active processed datasets with the rules their
// steps implement, small enough for the merge stage's context.
func (h *ruleConfigMCPHandler) compactProcessed() []body {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]body, 0, len(h.processed))
	for _, p := range h.processed {
		if p.SupersededBy != "" {
			continue
		}
		out = append(out, body{"id": p.ID, "name": p.Name, "source": p.Source, "rowCount": len(p.Rows), "rules": p.citedRules(), "builtBy": stageName(h.owners[p.ID])})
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
		if h.stage == unitStageGroup && h.datasets == nil {
			return mcpToolError(body{"error": "分组子任务不处理样式规则，样式由汇总阶段落实。"})
		}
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

// planUnitGroups decides whether the unit's logic rules need group stages
// and, if so, packs consecutive cards into groups by count and text size.
// It returns nil when one session can take every rule.
func (h *ruleConfigMCPHandler) planUnitGroups() []unitGroupPlan {
	refs := h.logicCardRefs()
	sizes := make([]int, len(refs))
	total := 0
	for i, ref := range refs {
		sizes[i] = encodedSize(h.logicCardEntry(ref))
		total += sizes[i]
	}
	if len(refs) <= unitSplitCardThreshold && total <= unitSplitBytesThreshold {
		return nil
	}
	pack := func(maxCards, maxBytes int) []unitGroupPlan {
		var groups []unitGroupPlan
		var current []string
		bytes := 0
		for i, ref := range refs {
			if len(current) > 0 && (len(current) >= maxCards || (maxBytes > 0 && bytes+sizes[i] > maxBytes)) {
				groups = append(groups, unitGroupPlan{Group: len(groups) + 1, Cards: current})
				current, bytes = nil, 0
			}
			current = append(current, ref.ID)
			bytes += sizes[i]
		}
		if len(current) > 0 {
			groups = append(groups, unitGroupPlan{Group: len(groups) + 1, Cards: current})
		}
		return groups
	}
	groups := pack(unitGroupMaxCards, unitGroupCardBudget)
	if len(groups) > unitMaxGroups {
		// Too many groups: spread the cards evenly over the allowed number
		// and rely on paged reads for the larger groups.
		groups = pack((len(refs)+unitMaxGroups-1)/unitMaxGroups, 0)
	}
	if len(groups) < 2 {
		return nil
	}
	return groups
}

// acceptGroupFinding is submit_unit_conclusion in a group stage: the draft
// passes the gate for the group's own rules (with the same repair allowance
// as a unit) and is stored for the merge stage instead of delivered.
func (h *ruleConfigMCPHandler) acceptGroupFinding(report *topicConclusionReport, verification verificationReport) mcpToolResult {
	h.mu.Lock()
	if h.groupRejections == nil {
		h.groupRejections = map[int]int{}
	}
	if verification.Status == verificationFailed && h.groupRejections[h.group] < processingGateMaxRejects {
		h.groupRejections[h.group]++
		h.mu.Unlock()
		feedback := verification.gateFeedback()
		return mcpToolError(body{"accepted": false, "errors": []string{feedback}, "feedback": feedback})
	}
	verification.GateRejections = h.groupRejections[h.group]
	if verification.Status == verificationFailed {
		verification.Status = verificationUnverified
	}
	cards := slices.Sorted(maps.Keys(h.focus))
	slices.SortFunc(cards, func(a, b string) int { return cardOrdinal(a) - cardOrdinal(b) })
	if h.groupFindings == nil {
		h.groupFindings = map[int]*unitGroupFinding{}
	}
	h.groupFindings[h.group] = &unitGroupFinding{Group: h.group, Cards: cards, Report: report, Verification: verification}
	h.mu.Unlock()
	return mcpToolOK(body{
		"accepted":   true,
		"conclusion": report,
		"notice":     "本组分析发现已记录，最终单元结论由汇总阶段撰写。",
	})
}

// groupFinding returns the draft of one group, if submitted.
func (h *ruleConfigMCPHandler) groupFinding(group int) *unitGroupFinding {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.groupFindings[group]
}

// sortedFindings returns every submitted group draft in group order.
func (h *ruleConfigMCPHandler) sortedFindings() []*unitGroupFinding {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := slices.Collect(maps.Values(h.groupFindings))
	slices.SortFunc(out, func(a, b *unitGroupFinding) int { return a.Group - b.Group })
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
			"group":        f.Group,
			"title":        truncateRunes(stripConclusionInlineHTML(f.Report.Title), 120),
			"headings":     headings,
			"evidence":     len(f.Report.Evidence),
			"verification": f.Verification.Status,
		}
		if tables := h.batchTablesOf(f.Group); len(tables) > 0 {
			entry["tables"] = tables
		} else {
			entry["rules"], entry["datasets"] = cardRange(f.Cards), h.groupDatasets(f.Group)
		}
		out = append(out, entry)
	}
	return out
}

// groupDatasets 返回一个分组负责的数据集；按规则分组时为空。
func (h *ruleConfigMCPHandler) groupDatasets(group int) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, plan := range h.groupPlans {
		if plan.Group == group {
			return plan.Datasets
		}
	}
	return nil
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
		if computed := h.groupComputed(f.Group); len(computed) > 0 {
			details[i]["computed"] = computed
		}
	}
	budget := groupInlineBudget
	if h.batched {
		budget = batchFindingsBudget
	}
	if len(findings) == 0 || encodedSize(details) > budget {
		return
	}
	for i := range index {
		maps.Copy(index[i], details[i])
	}
	payload["groupFindingsNotice"] = "groupFindings 已附各组的完整发现（sections 与 computed），不需要再调用 get_group_findings。"
}

// missingGroups lists the planned groups with no draft, with their rules.
func (h *ruleConfigMCPHandler) missingGroups() []body {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []body
	for _, plan := range h.groupPlans {
		if h.groupFindings[plan.Group] == nil {
			entry := body{"group": plan.Group}
			if len(plan.Tables) > 0 {
				entry["tables"] = plan.Tables
			} else {
				entry["rules"] = cardRange(plan.Cards)
			}
			if len(plan.Datasets) > 0 {
				entry["datasets"] = plan.Datasets
			}
			out = append(out, entry)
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
		Description: "读取一个分组子任务提交的分析发现（标题、板块、引用的数据行与核验状态）。按 groupFindings 索引逐组读取；板块较多时返回 nextOffset，用 offset 继续读取。",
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
		"group":        f.Group,
		"rules":        f.Cards,
		"title":        f.Report.Title,
		"sections":     sections,
		"references":   refs,
		"verification": body{"status": f.Verification.Status, "failures": f.Verification.Failures},
		"computed":     h.groupComputed(f.Group),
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
	merge := h.mergeView()
	verification := merge.runVerification()
	results, failures, warnings := checkConclusionStatements(merge.scopedCardRefs(), merge.statementScope(), report)
	verification.addStatementResults(results, failures, warnings)
	if verification.Status == verificationFailed {
		verification.Status = verificationUnverified
	}
	report.Verification = &verification
	report.ProcessedDatasets = h.processedSummaries()
	report.ChainInputs = h.chainInputs()
	report.ChainKeys = h.chainKeys()
	report.ChainOperators = h.usedScripts()
	return report
}

// cardOrdinal is the number of a card id (L12 → 12), for ordering.
func cardOrdinal(id string) int {
	n, _ := strconv.Atoi(strings.TrimLeft(id, "LSFc"))
	return n
}

// cardRange describes a run of card ids compactly (L1–L12, or L3 alone).
func cardRange(ids []string) string {
	switch len(ids) {
	case 0:
		return ""
	case 1:
		return ids[0]
	}
	return ids[0] + "–" + ids[len(ids)-1]
}

// ---------------------------------------------------------------------------
// Staged run
// ---------------------------------------------------------------------------

// runStagedUnitAnalysis runs the group stages (bounded concurrency), then
// the merge stage, and falls back to joining the group drafts when the merge
// cannot finish. run executes one stage with its handler and task notes and
// reports the stage's accepted conclusion (nil for group stages).
func (s *Server) runStagedUnitAnalysis(ctx context.Context, job *unitAnalysisJob, handler *ruleConfigMCPHandler, plans []unitGroupPlan,
	run func(ctx context.Context, stage *ruleConfigMCPHandler, label string, notes []string) (*topicConclusionReport, error)) (*topicConclusionReport, error) {
	handler.mu.Lock()
	handler.groupPlans = plans
	handler.mu.Unlock()

	// Group stages never write into the caller's conclusion stream: only the
	// merge stage produces the conclusion the caller sees.
	grouped := job.timings.track("groups")
	groupCtx := withoutConclusionRelay(ctx)
	errs := make([]error, len(plans))
	var wg sync.WaitGroup
	slots := make(chan struct{}, unitGroupConcurrency)
	for i, plan := range plans {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case slots <- struct{}{}:
			case <-groupCtx.Done():
				errs[i] = groupCtx.Err()
				return
			}
			defer func() { <-slots }()
			label := fmt.Sprintf("分组 %d/%d（%s）", plan.Group, len(plans), plan.scope())
			notes := append(slices.Clone(job.missing), plan.task())
			_, errs[i] = run(groupCtx, handler.groupView(plan), label, notes)
			if errs[i] == nil && handler.groupFinding(plan.Group) == nil {
				errs[i] = invalidPiOutput()
			}
		}()
	}
	wg.Wait()
	grouped()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(handler.sortedFindings()) == 0 {
		// No group produced anything: report the first failure as the
		// unit's failure, like a single-session run would.
		return nil, cmp.Or(errors.Join(slices.DeleteFunc(errs, func(e error) bool { return e == nil })...), error(invalidPiOutput()))
	}
	for i, err := range errs {
		if err != nil {
			slog.WarnContext(ctx, "unit group stage failed", "group", plans[i].Group, "scope", plans[i].scope(), "error", err)
		}
	}

	notes := append(slices.Clone(job.missing), "汇总阶段：读取各分组发现，整合成完整的单元结论后提交。")
	merged := job.timings.track("merge")
	report, err := run(ctx, handler.mergeView(), "汇总", notes)
	merged()
	if err == nil && report != nil {
		return report, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if fallback := handler.mergeFindingsFallback(); fallback != nil {
		slog.WarnContext(ctx, "unit merge stage failed; delivering joined group findings", "groups", len(plans), "error", err)
		return fallback, nil
	}
	return nil, cmp.Or(err, error(invalidPiOutput()))
}
