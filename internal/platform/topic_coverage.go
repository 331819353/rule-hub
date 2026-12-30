package platform

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
)

// 主题综合须覆盖每个有结论的单元。智能体只写其中几个单元时，数字核对照样通过，漏掉的单元会无声消失，
// 因此由平台按内容核对：先退回一次请智能体补写；仍缺少时附上该单元已核对的结论。
// 设计思路限定了输出内容时不自行增加板块，只记录下来提示作者。

const (
	// coverageMaxRejects 是因漏写单元或内容超出上限而退回的次数。
	coverageMaxRejects = 1
	// 以下是一份主题结论的篇幅上限，超出部分会被截去，见 topicSynthesisCandidate.finish。
	topicMaxSections = 10
	topicMaxItems    = 24
	topicMaxRows     = 60
)

// unitTraces 是能在结论文字中认出一个单元的线索。
type unitTraces struct {
	name    string
	texts   string
	labels  []string
	figures *numberLedger
}

// tracesOf 收集单元结论与最终数据集合中的文字、指标名称和数值。行数很多的集合只登记合计，
// 逐行登记会与其他单元的数字偶然相同。
func tracesOf(unit topicUnitConclusion) unitTraces {
	t := unitTraces{name: strings.TrimSpace(unit.Unit), figures: &numberLedger{}}
	var texts []string
	if unit.Report != nil {
		for _, text := range conclusionTexts(unit.Report) {
			texts = append(texts, text[1])
			t.figures.addText(text[1], ledgerContext, unit.Unit)
		}
	}
	if unit.material != nil {
		for _, in := range unit.material.inputs {
			if in.intermediate {
				continue
			}
			for _, c := range in.Columns {
				label := cmp.Or(c.Label, c.Field)
				texts = append(texts, label)
				// 两个字的名称（数量、金额）过于常见，不能说明写的是哪个单元；文本列是各单元共有的维度。
				if c.Type != "string" && len([]rune(label)) > 2 {
					t.labels = append(t.labels, label)
				}
			}
			if len(in.Rows) <= compiledContextRowLimit {
				compiledLedgerText(t.figures, []conclusionDatasetInput{in})
			}
			t.figures.addColumnTotals(in.Rows, in.Columns, ledgerContext, unit.Unit)
		}
	}
	t.texts = strings.Join(texts, "\n")
	return t
}

// hasFindings 判断单元本次是否有内容可写：有结论正文，且加工后的数据不为空。
func (unit topicUnitConclusion) hasFindings() bool {
	if unit.Report == nil || unit.material != nil && !unit.material.hasRows() {
		return false
	}
	return slices.ContainsFunc(unit.Report.Sections, func(b topicConclusionBlock) bool { return len(b.Items)+len(b.Rows) > 0 })
}

// omittedUnits 返回主题结论没有写到的单元序号。写到指结论中出现该单元的名称、只属于它的指标名称，
// 或只能在它的结果中找到的数字；references 由智能体自行填写，不能证明正文写了这个单元。
func omittedUnits(report *topicConclusionReport, units []topicUnitConclusion) []int {
	if report == nil || len(units) < 2 {
		return nil
	}
	traces := make([]unitTraces, len(units))
	for i, unit := range units {
		traces[i] = tracesOf(unit)
	}
	var lines []string
	covered := make([]bool, len(units))
	for _, text := range conclusionTexts(report) {
		lines = append(lines, text[1])
		for _, n := range extractNumbers(text[1], true) {
			// 不带小数和单位的小整数容易偶然相同。
			if n.decimals == 0 && !n.percent && n.scale == 1 && n.value < 100 {
				continue
			}
			owner, owners := 0, 0
			for i := range traces {
				if _, ok := traces[i].figures.match(n); ok {
					owner, owners = i, owners+1
				}
			}
			if owners == 1 {
				covered[owner] = true
			}
		}
	}
	text := strings.Join(lines, "\n")
	// exclusive 判断一个名称是否只属于单元 i：其他单元的名称与内容中都没有出现。
	exclusive := func(i int, name string) bool {
		for j, other := range traces {
			if j != i && (strings.Contains(other.name, name) || strings.Contains(other.texts, name)) {
				return false
			}
		}
		return true
	}
	var out []int
	for i, t := range traces {
		if covered[i] || !units[i].hasFindings() {
			continue
		}
		named := t.name != "" && (strings.Contains(text, "「"+t.name+"」") || strings.Contains(text, t.name+"单元") ||
			strings.Contains(text, t.name) && exclusive(i, t.name))
		if named || slices.ContainsFunc(t.labels, func(label string) bool { return strings.Contains(text, label) && exclusive(i, label) }) {
			continue
		}
		out = append(out, i)
	}
	return out
}

// limitsOutput 表示设计思路限定了结论的板块或内容，平台不能自行增加板块。
func (r designRule) limitsOutput() bool { return len(r.Titles) > 0 || r.Count > 0 || r.Cited }

// clippedContent 列出提交内容中超出篇幅上限、会被截去的部分。
func clippedContent(sections []topicConclusionBlock) []string {
	var out []string
	if whole, _ := wholeSections(sections); len(whole) > topicMaxSections {
		out = append(out, fmt.Sprintf("共有 %d 个板块，最多 %d 个，请合并相近的板块", len(whole), topicMaxSections))
	}
	for i, b := range sections {
		if b.Layout == "table" && len(b.Rows) > topicMaxRows {
			out = append(out, fmt.Sprintf("%s的表格有 %d 行，最多 %d 行，请只列重点对象并注明总数", sectionName(b.Heading, b.position(i)), len(b.Rows), topicMaxRows))
		} else if b.Layout != "table" && len(b.Items) > topicMaxItems {
			out = append(out, fmt.Sprintf("%s有 %d 条，最多 %d 条，请合并后提交", sectionName(b.Heading, b.position(i)), len(b.Items), topicMaxItems))
		}
	}
	return out
}

// coverageFeedback 核对一次提交是否漏写单元或超出篇幅上限，返回非空时应退回修改。
func (h *analysisTopicMCPHandler) coverageFeedback(sections []topicConclusionBlock, report *topicConclusionReport, final bool) string {
	units := h.resolvedUnits()
	h.mu.Lock()
	defer h.mu.Unlock()
	if final || h.coverageRejections >= coverageMaxRejects {
		return ""
	}
	problems := clippedContent(sections)
	var names []string
	omitted := omittedUnits(report, units)
	// 分支只写在设计思路中时，没有写到的单元可能属于其他分支，不能要求补写。
	if undeclaredBranch(h.topicDesign) {
		omitted = nil
	}
	for _, i := range omitted {
		names = append(names, fmt.Sprintf("「%s」（u%d）", units[i].Unit, i+1))
	}
	if len(names) > 0 {
		problems = append(problems, "没有写到以下单元的任何结论或数据："+strings.Join(names, "、"))
	}
	if len(problems) == 0 {
		return ""
	}
	h.coverageRejections++
	advice := "每个有结论的单元至少写出一条带具体数值的发现，并点明单元名称或指标名称。"
	if designRuleOf(h.topicDesign).limitsOutput() {
		advice = "设计思路限定了板块，请把与其相关的单元发现并入已有板块，不要增加板块；确实与设计思路无关的单元可以不写，保持原文重新提交即可。"
	}
	return "主题结论的内容不完整，暂不交付：\n- " + strings.Join(problems, "\n- ") + "\n" + advice + "修改后重新提交完整结论。"
}

// restoreOmittedUnits 在综合与复核结束后处理仍未写到的单元：附上该单元已核对的结论与证据，
// 设计思路限定了输出内容时只记录名称，由预览页提示作者。
func (report *topicConclusionReport) restoreOmittedUnits(ctx context.Context, design string, units []topicUnitConclusion) {
	omitted := omittedUnits(report, units)
	if len(omitted) == 0 {
		return
	}
	limited := designRuleOf(design).limitsOutput() || undeclaredBranch(design)
	for _, i := range omitted {
		unit := units[i]
		if limited {
			report.OmittedUnits = append(report.OmittedUnits, unit.Unit)
			continue
		}
		report.AppendedUnits = append(report.AppendedUnits, unit.Unit)
		report.appendUnit(unit)
	}
	// 设计思路限定了内容时，不写无关单元是预期结果，只留记录；由平台补上单元结论才说明综合有遗漏。
	level := slog.LevelWarn
	if limited {
		level = slog.LevelInfo
	}
	slog.Log(ctx, level, "topic conclusion left out units", "limited", limited, "appended", len(report.AppendedUnits), "omitted", len(report.OmittedUnits), "units", len(units))
}

// appendUnit 把一个单元已核对的结论附在末尾，板块标题冠以单元名称。没有结论的单元不处理。
func (report *topicConclusionReport) appendUnit(unit topicUnitConclusion) {
	if unit.Report == nil {
		return
	}
	offset := len(report.Sections)
	sections := unit.Report.Sections
	if unit.Report.Method == "compiled" {
		// 指标表与明细表是普通文本，而主题结论的正文按安全行内 HTML 展示，须先转义并套用样式。
		sections = compiledPayload(unit.Report).Sections
	} else {
		for path, parts := range unit.Report.StyledText {
			// 标题加上了单元名称，原有的标题样式不再对应。
			if moved, ok := shiftSectionPath(path, offset); ok && !strings.HasSuffix(moved, "/heading") {
				report.setStyledText(moved, parts)
			}
		}
	}
	name := escapeInlineHTMLText(unit.Unit)
	for _, block := range sections {
		if plain := strings.TrimSpace(stripConclusionInlineHTML(block.Heading)); plain == "" || plain == strings.TrimSpace(unit.Unit) {
			block.Heading = name
		} else {
			block.Heading = name + " · " + block.Heading
		}
		block.markup = markupAll
		report.Sections = append(report.Sections, block)
	}
	report.addEvidence(unit)
}

// coverageNotices 是预览页对漏写单元与恢复情况的说明。
func (report *topicConclusionReport) coverageNotices() []string {
	if report == nil {
		return nil
	}
	out := report.recoveryNotices()
	if len(report.RemovedSections) > 0 {
		out = append(out, "已删去设计思路没有要求的分节「"+strings.Join(report.RemovedSections, "」「")+"」。")
	}
	if len(report.AppendedUnits) > 0 {
		out = append(out, "综合分析没有写到「"+strings.Join(report.AppendedUnits, "」「")+"」，已在主题结论末尾附上单元结论。")
	}
	if len(report.OmittedUnits) > 0 {
		out = append(out, "主题设计思路限定了输出内容，「"+strings.Join(report.OmittedUnits, "」「")+"」没有写入主题结论，可在下方「各单元结论」中查看。需要展示时，请在设计思路中写明。")
	}
	return out
}
