package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
)

// 主题综合的增量保存与自我修复。原先综合稿只有「整份通过」与「整份作废」两种结果：智能体中途停止，
// 已写好的内容全部丢失；一个数字没有出处，其余已核对的分析也不交付。现在按以下顺序逐级恢复：
//
//	写作时   每写完一个板块就用 save_topic_section 保存并立即核对，问题随写随改
//	中断后   重试沿用已保存的板块；不能重试时，由平台把已保存或被退回的内容整理成结论
//	复核后   仍找不到依据的文字只删去所在句子、单元格或板块，其余内容照常交付
//	都没有   以各单元已核对的结论组成主题结论，并在预览提示与调用日志中写明
//
// 任何一级都不放宽数字核对：交付的内容仍须全部通过核对。

const (
	// topicRetryBudget 是综合中断后续写的时限。板块已保存，续写只需补齐其余部分。
	topicRetryBudget = 90 * time.Second
	// topicReviewReserve 是首次综合结束后，留给复核与修正的时间；时间紧张时按 topicReviewShare 减少。
	topicReviewReserve = 60 * time.Second
	topicReviewShare   = 5
	// topicSettleRounds 是删去无依据文字的轮数上限；每轮至少删去一处，正常情况下一两轮即可。
	topicSettleRounds = 40
)

// disputedText 是复核后仍未解决的一处文字。quote 为空表示问题没有对应的原文片段；
// wording 表示只是写法不合要求（如金额单位），数字本身正确，不因此删去内容。
type disputedText struct {
	path, quote string
	wording     bool
}

// disputedTextsOf 汇总修正与比较用语核对后仍未解决的位置。
func disputedTextsOf(pending []conclusionIssue, wrong []falseClaim) []disputedText {
	var out []disputedText
	for _, p := range pending {
		wording := !slices.ContainsFunc(p.Problems, func(text string) bool { return !strings.HasPrefix(text, yuanProblem) })
		out = append(out, disputedText{path: p.Path, wording: wording})
	}
	for _, w := range wrong {
		out = append(out, disputedText{path: w.path, quote: w.quote})
	}
	return out
}

// saveSectionTool 声明逐板块保存工具。工具名不以 submit_ 开头，智能体侧不会把它当作最终提交。
func saveSectionTool() mcpToolDefinition {
	return mcpToolDefinition{
		Name: "save_topic_section",
		Description: "保存一个写好的板块并立即核对其中的数字。板块多于两个时，每写完一个就保存一次；全部保存后调用 submit_topic_conclusion，填写 title 与 references，sections 填空数组，不必重写。" +
			"返回 problems 时用相同的 section 重新保存该板块即可。已保存的内容在运行中断后仍会保留。",
		InputSchema: body{
			"type": "object",
			"properties": body{
				"section":     body{"type": "integer", "minimum": 1, "description": "板块序号（从 1 开始）；填已保存的序号表示重写，不填表示追加在最后"},
				"heading":     body{"type": "string", "description": sectionHeadingGuide},
				"designBasis": body{"type": "string", "description": "要求这个板块的设计思路原文片段，与 submit_topic_conclusion 相同"},
				"layout":      body{"type": "string", "enum": []string{"paragraphs", "bullets", "table"}},
				"items":       body{"type": "array", "items": body{"type": "string"}},
				"columns":     body{"type": "array", "items": body{"type": "string"}},
				"rows":        body{"type": "array", "items": body{"type": "array", "items": body{"type": "string"}}},
			},
			"required": []string{"layout"},
		},
	}
}

// saveTopicSection 把一个板块写入草稿。形状有误时不保存；数字问题只提示，内容照常保存，
// 这样即使随后中断，平台也能删去有问题的文字后交付其余部分。
func (h *analysisTopicMCPHandler) saveTopicSection(rawArgs json.RawMessage) mcpToolResult {
	reject := func(reason string) mcpToolResult { return mcpToolError(body{"saved": false, "error": reason}) }
	var block map[string]any
	if err := decodeNumbers(rawArgs, &block); err != nil || block == nil {
		return reject("请按 { section?, heading, layout, items 或 columns 与 rows } 的格式保存一个板块。")
	}
	var at struct {
		Section int `json:"section"`
	}
	if err := json.Unmarshal(rawArgs, &at); err != nil {
		return reject("section 须为整数板块序号。")
	}
	delete(block, "section")
	wrapped, err := json.Marshal(body{"title": h.title, "sections": []any{block}, "references": []string{}})
	if err != nil {
		return reject("板块内容无法保存：" + err.Error())
	}
	// 与正式提交使用同一套整理与校验，避免保存时通过、提交时才发现格式问题。
	wrapped = normalizeSubmission(wrapped, false)
	expanded, tables := expandInlineTables(wrapped)
	if len(tables) > 0 {
		return reject(inlineTableFeedback(tables))
	}
	var candidate topicSynthesisCandidate
	if err := json.Unmarshal(expanded, &candidate); err != nil {
		return reject("板块格式错误：" + err.Error())
	}
	if reason := conclusionTableIssue(candidate.Sections); reason != "" {
		return reject(reason)
	}
	report, err := candidate.finish(nil, 1)
	if err != nil {
		return reject("板块没有可输出的内容：table 须有非空 columns 和 rows，paragraphs 与 bullets 须有非空 items。")
	}
	var shaped map[string]any
	if err := decodeNumbers(wrapped, &shaped); err != nil {
		return reject("板块内容无法保存：" + err.Error())
	}
	draft, sections := h.draftSections()
	if at.Section < 0 || at.Section > len(sections)+1 {
		return reject(fmt.Sprintf("没有第 %d 个板块，目前已保存 %d 个；追加时不填 section。", at.Section, len(sections)))
	}
	next := shaped["sections"].([]any)[0]
	if at.Section == 0 || at.Section == len(sections)+1 {
		sections = append(sections, next)
		at.Section = len(sections)
	} else {
		sections[at.Section-1] = next
	}
	draft["sections"] = sections
	raw, err := json.Marshal(draft)
	if err != nil {
		return reject("板块内容无法保存：" + err.Error())
	}
	h.draft.save(raw)
	out := body{"saved": true, "section": at.Section, "total": len(sections)}
	var problems []string
	// 形式问题在保存时就指出，不必等到提交整份结论再退回。
	h.plan.fillBasis(report.Sections)
	whole, _ := wholeSections(report.Sections)
	if len(designRuleOf(h.topicDesign).Titles) == 0 {
		if problem := narrativeProblem(whole[0], at.Section-1); problem != "" {
			problems = append(problems, problem+"。请修改后重新保存本板块")
		}
	}
	if h.data != nil {
		if check := h.data.checkNumbersAndOwners(report, numberCheckEnforce); check.Status == numberCheckUnmatched || len(check.Unclear) > 0 {
			problems = append(problems, strings.ReplaceAll(check.gateFeedback(), "结论暂不交付", "请修改后重新保存本板块"))
		}
	}
	if len(problems) > 0 {
		out["problems"] = strings.Join(problems, "\n")
	}
	return mcpToolOK(out)
}

// draftSections 读取当前草稿及其板块；没有草稿时返回空草稿。
func (h *analysisTopicMCPHandler) draftSections() (map[string]any, []any) {
	draft := map[string]any{}
	if raw := h.draft.load(); len(raw) > 0 {
		if decodeNumbers(raw, &draft) != nil || draft == nil {
			draft = map[string]any{}
		}
	}
	sections, _ := draft["sections"].([]any)
	return draft, sections
}

// addSavedSections 在重试时把已保存的板块随上下文交给智能体，使其接着写而不是从头开始。
func (h *analysisTopicMCPHandler) addSavedSections(payload body) {
	if _, sections := h.draftSections(); len(sections) > 0 {
		payload["savedSections"] = sections
		payload["savedNotice"] = "上次运行中断前已写好 savedSections（按顺序编号，从 1 开始），平台仍保留这些内容。不要重写：只用 save_topic_section 补上缺少的板块或更正有问题的板块，" +
			"然后调用 submit_topic_conclusion，填写 title 与 references，sections 填空数组。"
	}
}

// topicAttempts 指定主题综合的时限：首次使用扣除复核后的全部剩余时间，提前失败时用较短的时限续写。
// 默认重试要求剩下一半的完整时限（约 8 分钟），对外接口与预览都达不到，等于从不重试。
func topicAttempts(ctx context.Context) context.Context {
	first := piAnalysisTopicBudget
	if deadline, ok := ctx.Deadline(); ok {
		left := time.Until(deadline)
		first = min(first, left-min(topicReviewReserve, left/topicReviewShare))
	}
	if first <= 0 {
		return ctx
	}
	return context.WithValue(ctx, piAttemptPlanKey{}, piAttemptPlan{First: first, Retry: min(first, topicRetryBudget)})
}

// recoverDraft 在智能体没有完成提交时，把已保存或最近一次被退回的内容整理成结论；没有可用内容时返回 nil。
// 仍按最后一次提交执行全部核对，整份无法接受时只保留单独能通过的板块。
func (h *analysisTopicMCPHandler) recoverDraft(ctx context.Context) *topicConclusionReport {
	draft, sections := h.draftSections()
	if len(sections) == 0 {
		return nil
	}
	// 证据索引在读取单元结论时建立；各单元此时都已有结论，不会再次运行智能体。
	h.getUnitConclusions(ctx)
	if title, _ := draft["title"].(string); strings.TrimSpace(title) == "" {
		draft["title"] = escapeInlineHTMLText(h.title)
	}
	if references, _ := draft["references"].([]any); len(references) == 0 {
		var all []any
		for i := range h.units {
			all = append(all, fmt.Sprintf("u%d", i+1))
		}
		draft["references"] = all
	}
	draft["platformFinalSubmission"] = true
	accept := func(sections []any) bool {
		draft["sections"] = sections
		raw, err := json.Marshal(draft)
		if err != nil {
			return false
		}
		expanded, _ := expandInlineTables(normalizeSubmission(raw, false))
		return !h.submitFullTopic(expanded).IsError
	}
	if !accept(sections) {
		var usable []any
		for _, section := range sections {
			if accept([]any{section}) {
				usable = append(usable, section)
			}
		}
		if len(usable) == 0 || !accept(usable) {
			return nil
		}
	}
	report := h.acceptedReport()
	report.Recovered = true
	return report
}

// settle 在复核结束后删去仍没有依据的文字，只保留通过核对的内容。没有剩余内容时返回 nil。
func (h *analysisTopicMCPHandler) settle(ctx context.Context, report *topicConclusionReport) *topicConclusionReport {
	if report == nil || h.data == nil {
		return report
	}
	next := report.clone()
	trim := &reportTrimmer{report: next, title: escapeInlineHTMLText(h.title), titles: designRuleOf(h.topicDesign).Titles, touched: map[string]bool{}}
	if claims := report.ClaimCheck; claims != nil {
		settled := *claims
		wording := false
		for _, d := range claims.disputed {
			switch {
			case d.wording:
				wording = true
			case d.quote != "":
				trim.drop(d.path, func(sentence string) bool { return strings.Contains(sentence, d.quote) })
			default:
				trim.drop(d.path, h.faultySentence)
			}
		}
		if trim.count > 0 {
			settled.Found = append(slices.Clone(settled.Found), "已删去修订后仍与数据不符的内容")
		}
		if len(settled.Remaining) > 0 {
			// 有具体位置的问题已删去；其余是写法问题，不影响数字的正确性，照常交付并注明。
			if wording || trim.count == 0 {
				next.Unverified = append(slices.Clone(next.Unverified), "部分表述的写法未完全符合规则要求")
			}
			settled.Remaining, settled.Status = nil, claimsIncomplete
		}
		next.ClaimCheck = &settled
	}
	clean := trim.numbers(h.data)
	trim.compact()
	if len(next.Sections) == 0 {
		return nil
	}
	next.Trimmed = trim.count
	if trim.count > 0 {
		slog.WarnContext(ctx, "topic conclusion trimmed", "topic", h.title, "removed", trim.count, "sections", len(next.Sections), "clean", clean, "reasons", strings.Join(trim.reasons, " "))
	}
	return next
}

// faultySentence 单独核对一句话中的数字，避免误删恰好含有相同数字的其他句子。
func (h *analysisTopicMCPHandler) faultySentence(sentence string) bool {
	return h.data.faultySentence(sentence)
}

// faultySentence 单独核对一句话，判断其中的数字是否没有依据。
func (h *ruleConfigMCPHandler) faultySentence(sentence string) bool {
	one := &topicConclusionReport{Sections: []topicConclusionBlock{{Layout: "paragraphs", Items: []string{escapeInlineHTMLText(sentence)}}}}
	return h.checkNumbersAndOwners(one, numberCheckEnforce).Status == numberCheckUnmatched
}

// reportTrimmer 就地清空有问题的文字，最后由 compact 统一移除空白，期间各处路径保持不变。
type reportTrimmer struct {
	report  *topicConclusionReport
	title   string          // 结论标题不能保留时改用的主题名称
	titles  []string        // 设计思路声明的板块标题，不能清空
	touched map[string]bool // 有单元格被清空的行，以及整个清空的板块
	count   int             // 删去的处数
	reasons []string        // 各处删减的原因类别与写法，不含数值，只写入日志
}

// numbers 反复核对数字并删去没有依据的句子、单元格、标题或表格，直到其余数字全部有依据；核对结果写入结论。
// 返回假表示仍有删不掉的问题，结论标为未核实。主题与单元共用。
func (t *reportTrimmer) numbers(h *ruleConfigMCPHandler) bool {
	rejections := 0
	if t.report.NumberCheck != nil {
		rejections = t.report.NumberCheck.Rejections
	}
	for range topicSettleRounds {
		check := h.checkNumbersAndOwners(t.report, numberCheckEnforce)
		check.Rejections = rejections
		t.report.NumberCheck = check
		if check.Status != numberCheckUnmatched {
			return true
		}
		changed := false
		for _, f := range slices.Concat(check.Unmatched, check.Misattributed) {
			// f.Text 是数字与单位相连的写法，原文可能写成「4.3 亿元」，比较前去掉空白，否则会误删整段。
			mentions := func(sentence string) bool {
				return f.Text != "" && strings.Contains(strings.Join(strings.Fields(sentence), ""), strings.Join(strings.Fields(f.Text), ""))
			}
			// 先找单独核对也有问题的句子；问题依赖上下文时，改为删去出现该数字的句子。
			if t.drop(f.Path, func(sentence string) bool { return mentions(sentence) && h.faultySentence(sentence) }, mentions) {
				changed = true
			}
		}
		if changed {
			t.reasons = append(t.reasons, findingForms(check)...)
		}
		if !changed {
			break
		}
	}
	t.report.NumberCheck.Status = numberCheckUnverified
	return false
}

// drop 删去 path 处的问题文字，返回是否有改动。正文依次用 faulty 定位有问题的句子，都定位不到时删去整段；
// 标题改用主题名称，单元格改为「—」，表头有误时整张表不能保留。
func (t *reportTrimmer) drop(path string, faulty ...func(sentence string) bool) bool {
	text := t.report.textAt(path)
	plain := strings.TrimSpace(stripConclusionInlineHTML(*text))
	if plain == "" || plain == "—" {
		return false
	}
	replacement := ""
	switch {
	case path == "/title":
		if *text == t.title {
			return false
		}
		replacement = t.title
	case strings.HasSuffix(path, "/heading"):
		if slices.Contains(t.titles, plain) {
			return false
		}
	case strings.Contains(path, "/rows/"):
		replacement = "—"
		t.touched[path[:strings.LastIndex(path, "/")]] = true
	case strings.Contains(path, "/columns/"):
		section := path[:strings.Index(path, "/columns/")]
		if t.touched[section] {
			return false
		}
		t.touched[section] = true
		t.count++
		// 表头随整张表移除，先清空全部文字，避免继续参与核对。
		block := t.report.textSection(path)
		block.Columns, block.Rows = nil, nil
		return true
	default:
		sentences := strings.SplitAfter(*text, "。")
		for _, match := range faulty {
			kept := slices.DeleteFunc(slices.Clone(sentences), func(sentence string) bool { return match(stripConclusionInlineHTML(sentence)) })
			if len(kept) < len(sentences) {
				// 句子可能落在行内标签中间，重新净化以补齐标签；没有剩余文字时整段删去。
				replacement = sanitizeAndClipConclusionText(strings.Join(kept, ""), 8000)
				break
			}
		}
	}
	t.report.replaceText(path, replacement)
	t.count++
	return true
}

// textSection 返回路径所在的板块。
func (report *topicConclusionReport) textSection(path string) *topicConclusionBlock {
	var i int
	if n, _ := fmt.Sscanf(path, "/sections/%d/", &i); n == 1 && i >= 0 && i < len(report.Sections) {
		return &report.Sections[i]
	}
	return &topicConclusionBlock{}
}

// compact 移除清空后的要点、行与板块，并把样式路径改到新的位置。
func (t *reportTrimmer) compact() {
	if t.count == 0 {
		return
	}
	report := t.report
	sections, styled := report.Sections, report.StyledText
	report.Sections, report.StyledText = nil, nil
	moved := map[string]string{"/title": "/title"}
	blank := func(text string) bool { return strings.TrimSpace(stripConclusionInlineHTML(text)) == "" }
	for i, block := range sections {
		from, to := fmt.Sprintf("/sections/%d", i), fmt.Sprintf("/sections/%d", len(report.Sections))
		paths := map[string]string{from + "/heading": to + "/heading"}
		var items []string
		for j, item := range block.Items {
			if !blank(item) {
				paths[fmt.Sprintf("%s/items/%d", from, j)] = fmt.Sprintf("%s/items/%d", to, len(items))
				items = append(items, item)
			}
		}
		var rows [][]string
		for j, row := range block.Rows {
			at := fmt.Sprintf("%s/rows/%d", from, j)
			// 一行的指标全部被清空后只剩对象名称，没有信息可读。
			if t.touched[at] && !slices.ContainsFunc(row[min(1, len(row)-1):], func(cell string) bool { return !blank(cell) && strings.TrimSpace(cell) != "—" }) {
				continue
			}
			for k := range row {
				paths[fmt.Sprintf("%s/%d", at, k)] = fmt.Sprintf("%s/rows/%d/%d", to, len(rows), k)
			}
			rows = append(rows, row)
		}
		for j := range block.Columns {
			paths[fmt.Sprintf("%s/columns/%d", from, j)] = fmt.Sprintf("%s/columns/%d", to, j)
		}
		if len(items)+len(rows) == 0 {
			continue
		}
		block.Items, block.Rows = items, rows
		report.Sections = append(report.Sections, block)
		for a, b := range paths {
			moved[a] = b
		}
	}
	for path, parts := range styled {
		if to, ok := moved[path]; ok {
			report.setStyledText(to, parts)
		}
	}
}

// designUnmetCode 表示没有得到符合设计思路的结论，且不能用各单元结论代替。
const designUnmetCode = "TOPIC_DESIGN_UNMET"

// deliveryError 决定综合失败时能否改用各单元结论。提交内容全是自拟分节，或分支只写在设计思路的文字里
// （拼接会带出其他分支的单元）时，返回明确的错误；其余情况，以及没有加工材料的历史主题，
// 原样返回 cause，由调用方按原有方式处理。
func (h *analysisTopicMCPHandler) deliveryError(cause error) error {
	h.mu.Lock()
	unmet := h.designUnmet
	h.mu.Unlock()
	if !h.reviewing || !unmet && !undeclaredBranch(h.topicDesign) {
		return cause
	}
	slog.Warn("topic conclusion does not meet the design", "topic", h.title, "straySections", unmet, "cause", cause)
	return issue(502, designUnmetCode, "本次没有得到符合设计思路的主题结论，请重新生成。如持续出现，请在「单元配置」中为各分支的单元设置执行条件，或检查设计思路。", "")
}

// designUnmet 判断错误是否为没有得到符合设计思路的结论。
func designUnmet(err error) bool {
	var p *problem
	return errors.As(err, &p) && p.Code == designUnmetCode
}

// assembledTopic 在没有任何可用的综合内容时，把各单元已核对的结论组成主题结论。
// 正文不夹带运行说明；原因写入预览提示（coverageNotices）与调用日志（noteDegraded）。
func assembledTopic(title string, units []topicUnitConclusion) *topicConclusionReport {
	report := &topicConclusionReport{Title: title, Method: "compiled", Assembled: true}
	for _, unit := range units {
		report.appendUnit(unit)
	}
	return report
}

// recoveryNotices 是预览页对恢复过程的说明，作者据此判断是否需要重新生成。
func (report *topicConclusionReport) recoveryNotices() []string {
	var out []string
	if report.Assembled {
		out = append(out, "本次没有得到可交付的综合分析，主题结论由各单元已核对的结论组成。可重新生成以获得跨单元的综合判断。")
	}
	if report.Recovered {
		out = append(out, "综合分析在提交前中断，主题结论由中断前已写好并通过核对的内容整理而成，个别板块可能缺少。")
	}
	if report.Trimmed > 0 {
		out = append(out, fmt.Sprintf("结论中有 %d 处内容找不到数据依据，已删去，其余内容均已通过核对。", report.Trimmed))
	}
	return out
}

// addEvidence 合并一个单元的证据，已有的不重复加入。
func (report *topicConclusionReport) addEvidence(unit topicUnitConclusion) {
	for _, e := range cmp.Or(unit.table, unit.Report).Evidence {
		if !slices.ContainsFunc(report.Evidence, func(x topicConclusionEvidence) bool { return x.ID == e.ID && x.SectionCode == e.SectionCode }) {
			report.Evidence = append(report.Evidence, e)
		}
	}
}
