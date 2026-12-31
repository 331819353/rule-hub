package platform

import (
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// 结论章节须严格遵守设计思路：作者写明要哪些内容时，多出或缺少章节都退回修改，分析单元与分析主题共用。
// 只有方向、没有写明内容或格式的设计思路，以及留空时的默认思路，仍由智能体组织章节。

// designGateMaxRejects 是因章节与设计思路不符而退回的最多次数；之后按作者声明的标题整理后交付。
// 主题的设计思路禁止标题时另删去自拟的分节，全部都是自拟分节则不交付，见 dropStraySections。
const designGateMaxRejects = 2

var (
	// strictTitleWords 出现在声明标题的小标题中时，其下列出的就是全部输出章节。
	// 「分析维度」「分析重点」等只说明分析要点，不在此列。
	strictTitleWords = regexp.MustCompile(`标题|標題|板块|板塊|章节|章節|(?:输出|輸出|结论|結論|报告|報告|展示)(?:结构|結構)`)
	// limitingWords 表示作者限定了输出范围。
	limitingWords = regexp.MustCompile(`(?:只|仅|僅)(?:需|要|输出|輸出|保留|展示|写|寫|包含|给|給|列)|(?:不要|不需要|无需|無需|不必|不用)`)
	// formatWords 表示作者写明了篇幅、版式或先后顺序。
	formatWords = regexp.MustCompile(`[一二两兩三四五\d]\s*(?:段|句|张|張|个表|個表)|表格|列表|先[^。；;\n]{1,60}(?:再|然后|然後|最后|最後)`)
)

// headingBan 匹配「禁止输出任何标题」「正文无标题行」这类对全部标题的禁令。只点名某个标题（如「禁止分层标题」）
// 或只限制标题前缀的写法不算。
var headingBan = regexp.MustCompile(`(?:禁止|不得|不要|不能|不)(?:再|自行)?(?:输出|出现|使用|添加|增加|写|加|带)?(?:任何|一切|所有|各级)(?:小|章节|板块|分节)?标题(?:[^前]|$)|(?:正文|全文|结论)(?:中)?(?:均)?(?:无|没有|不要|不写|不带|不加|不设)(?:小|章节|板块)?标题(?:[^前]|$)`)

var (
	// narrativeWords 是要求用文字回答的用语。「比较」「对比」常以表格呈现，不在此列。
	narrativeWords = regexp.MustCompile(`说明|分析|解读|总结|概括|概述|评价|点评|归因|阐述`)
	// tabularWords 表示同一要求允许或点名使用表格。
	tabularWords = regexp.MustCompile(`表格|列表|一览|清单|明细|列出|罗列|逐行|逐条|每行|排名|排行|对象行|[一二两三四五\d用以张个]表(?:[^现达示明]|$)`)
)

// needsNarrative 判断一段设计思路是否要求文字说明：写明「说明」「分析」等，且没有点名表格或明细。繁体同样识别。
func needsNarrative(basis string) bool {
	text := simplify(designKey(basis))
	return narrativeWords.MatchString(text) && !tabularWords.MatchString(text)
}

// narrativeProblem 核对板块形式：设计思路要求说明或分析而只提交了表格时返回问题，否则为空。
func narrativeProblem(section topicConclusionBlock, index int) string {
	if section.Layout != "table" || !needsNarrative(section.DesignBasis) {
		return ""
	}
	return sectionName(section.Heading, index) + "只有表格，而设计思路要求「" + strings.TrimSpace(section.DesignBasis) + "」：请将 layout 改为 paragraphs 或 bullets，用文字写出判断、差异与关键数值，不要只罗列数据"
}

// sectionHeadingGuide 是提交工具对板块标题的说明，单元与主题共用。
const sectionHeadingGuide = "板块标题，概括这个板块的业务内容，可含安全行内 HTML。设计思路没有给出标题、只要求按对象逐行或逐条输出时留空，正文照常展示；「对象行」「列表」「明细行」等说明版式的词不是标题。"

// layoutHeading 匹配只描述版式的标题，例如「对象行列表」「逐行输出」；「产品明细」这类带业务内容的不匹配。
var layoutHeading = regexp.MustCompile(`^(?:(?:分析|输出|展示|数据)?(?:对象行|明细行|数据行)|逐行|逐条|逐对象|列表|清单|表格|段落)(?:列表|清单|明细|表格|输出|展示|结论|内容|顺序)*$`)

// isLayoutHeading 判断标题是否只描述版式，繁体同样识别。
func isLayoutHeading(heading string) bool {
	return layoutHeading.MatchString(simplify(designKey(cleanSectionHeading(heading))))
}

// sectionName 是反馈与核对说明中对板块的称呼，没有标题时用序号。
func sectionName(heading string, index int) string {
	if heading = strings.TrimSpace(stripConclusionInlineHTML(heading)); heading != "" {
		return "板块「" + heading + "」"
	}
	return fmt.Sprintf("第 %d 个板块", index+1)
}

// tableName 是反馈中对表格的称呼，没有标题时用板块序号。
func tableName(heading string, index int) string {
	if heading = strings.TrimSpace(stripConclusionInlineHTML(heading)); heading != "" {
		return "表格「" + heading + "」"
	}
	return fmt.Sprintf("第 %d 个板块的表格", index+1)
}

// designRule 是一份设计思路对章节的约束。
type designRule struct {
	// Titles 是作者声明的全部章节标题，结论须恰好包含它们并保持顺序。
	Titles []string
	// Count 是作者写明的章节数。
	Count int
	// Cited 为真时没有列出标题，但写明了内容或格式：每个章节须引用设计思路中各自对应的原文。
	Cited bool
	// Branch 为真时主题按入参分支：Titles 是各分支板块的全集，只要求输出命中分支的部分。
	Branch bool
	// NoHeadings 为真时设计思路禁止任何标题，交付时清空全部板块标题。作者另外声明了标题时以声明为准。
	NoHeadings bool
}

// designRuleOf 解析设计思路的章节约束；零值表示不限制。
func designRuleOf(design string) designRule {
	rule := sectionRuleOf(design)
	text, _ := splitBranchDesign(design)
	rule.NoHeadings = len(rule.Titles) == 0 && headingBan.MatchString(simplify(text))
	return rule
}

// sectionRuleOf 解析标题、数量与内容三类约束，标题禁令由 designRuleOf 另行判断。
func sectionRuleOf(design string) designRule {
	design, note := splitBranchDesign(design)
	if strings.TrimSpace(design) == "" {
		return designRule{}
	}
	if note != "" {
		// 板块数针对的是完整报告或某个分支，命中的分支不同时不适用。
		rule := sectionRuleOf(design)
		if rule.Count > 0 {
			return designRule{Branch: true}
		}
		rule.Branch = true
		return rule
	}
	if titles := extractDesignSections(design); len(titles) > 0 {
		if declaresTitles(design) || limitingWords.MatchString(design) {
			return designRule{Titles: titles}
		}
		return designRule{}
	}
	if count := extractExplicitSectionCount(design); count > 0 {
		return designRule{Count: count}
	}
	return designRule{Cited: limitingWords.MatchString(design) || formatWords.MatchString(design)}
}

// declaresTitles 判断设计思路是否明确声明了输出标题，例如「## 展示标题」「输出标题：…」「板块1：…」。
func declaresTitles(design string) bool {
	for _, line := range strings.Split(design, "\n") {
		line = strings.TrimSpace(line)
		if explicitTitleDeclarationLine.MatchString(line) || explicitTitleLabelPattern.MatchString(line) || explicitBlockLinePattern.MatchString(line) {
			return true
		}
		if m := mdHeadingLinePattern.FindStringSubmatch(line); m != nil {
			title := cleanSectionHeading(m[2])
			if explicitTitleLabelPattern.MatchString(title) || isSectionContainerHeading(title) && strictTitleWords.MatchString(title) {
				return true
			}
		}
	}
	return false
}

// instruction 是随上下文交给智能体的章节要求，禁止标题时一并说明不能按单元分节。
func (r designRule) instruction() string {
	text := r.sectionInstruction()
	if r.NoHeadings {
		text += "设计思路禁止输出任何标题：所有板块的 heading 一律留空，也不要按分析单元或分析主题自拟分节，需要的内容并入设计思路要求的对象行或段落。"
	}
	return text
}

// sectionInstruction 说明标题、数量或内容方面的限制，没有限制时为空。
func (r designRule) sectionInstruction() string {
	basis := "提交时在每个 section 的 designBasis 填写"
	switch {
	case len(r.Titles) > 0 && r.Branch:
		return fmt.Sprintf("设计思路列出了各分支的全部板块：「%s」。本次只输出命中分支对应的板块并保持顺序，其他分支的板块不得出现，也不得增加任何其他板块。%s它对应的标题原文。", strings.Join(r.Titles, "」→「"), basis)
	case len(r.Titles) > 0:
		return fmt.Sprintf("作者限定了全部输出板块：「%s」。只输出这 %d 个板块并保持顺序，不得增加明细、风险、建议等任何其他板块，也不得合并或省略；没有数据的板块保留并注明暂缺。%s它对应的标题原文。", strings.Join(r.Titles, "」→「"), len(r.Titles), basis)
	case r.Count > 0:
		return fmt.Sprintf("作者限定输出 %d 个板块，须恰好输出 %d 个，不得增减。", r.Count, r.Count)
	case r.Cited:
		return "作者写明了要输出的内容或格式：只输出设计思路要求的内容，一项要求对应一个板块，篇幅与版式照写明的来；要求说明或分析的板块须用文字写出判断，不能只给表格；作者写明的明细必须逐项写出，作者没有要求的明细、补充说明、风险、建议等板块不得增加。" + basis + "要求这个板块的设计思路原文片段（逐字摘录，各板块不能引用同一处）。"
	}
	return ""
}

// designKey 去除空白、标点与标记，便于比较标题和摘录。
func designKey(text string) string {
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(" \t\r\n　*_`#“”\"「」『』，,。.：:；;、（）()", r) {
			return -1
		}
		return r
	}, stripConclusionInlineHTML(text))
}

// excerptKey 是核对摘录用的写法：只留文字与数字，繁体统一为简体。
//
// 设计思路多用表格、箭头、书名号与占位括号排版（| → 【】 {} -），模型摘录时常省去或换掉这些符号，按原样比较会把照抄原文的
// 摘录判成没有依据。这里只忽略符号，不放宽字句：多写、少写或改写一个字仍然找不到。
func excerptKey(text string) string {
	return simplify(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return r
		}
		return -1
	}, stripConclusionInlineHTML(text)))
}

// match 找出每个章节对应的标题序号，没有对应或重复时为 -1。标题以结论标题或 designBasis 匹配，
// 因此繁体的标题改写为简体后仍能对应。
func (r designRule) match(sections []topicConclusionBlock) []int {
	used := make([]bool, len(r.Titles))
	out := make([]int, len(sections))
	for i, section := range sections {
		heading, basis := designKey(cleanSectionHeading(section.Heading)), designKey(cleanSectionHeading(section.DesignBasis))
		out[i] = slices.IndexFunc(r.Titles, func(title string) bool { key := designKey(title); return key == heading || key == basis })
		if out[i] >= 0 && used[out[i]] {
			out[i] = -1
		} else if out[i] >= 0 {
			used[out[i]] = true
		}
	}
	return out
}

// positions 与 match 相同，但拆开的各部分都取所属板块的标题序号。
func (r designRule) positions(sections []topicConclusionBlock) []int {
	whole, owner := wholeSections(sections)
	matched := r.match(whole)
	out := make([]int, len(sections))
	for i, at := range owner {
		out[i] = matched[at]
	}
	return out
}

// problems 列出结论章节与设计思路不符之处，没有则为空。
func (r designRule) problems(design string, sections []topicConclusionBlock) []string {
	var out []string
	switch {
	case len(r.Titles) > 0:
		matched := r.match(sections)
		for i, title := range matched {
			if title < 0 {
				out = append(out, sectionName(sections[i].Heading, i)+"不在设计思路限定的板块内，请删除")
			}
		}
		for i, title := range r.Titles {
			if !r.Branch && !slices.Contains(matched, i) {
				out = append(out, "缺少板块「"+title+"」")
			}
		}
		if len(out) == 0 && !slices.IsSorted(matched) {
			out = append(out, "板块顺序须为「"+strings.Join(r.Titles, "」→「")+"」")
		}
	case r.Count > 0:
		if len(sections) != r.Count {
			out = append(out, fmt.Sprintf("设计思路限定 %d 个板块，本次提交了 %d 个", r.Count, len(sections)))
		}
	case r.Cited:
		for i, state := range citedSections(design, sections) {
			if state != excerptFound {
				out = append(out, sectionName(sections[i].Heading, i)+"没有对应的设计思路要求："+state.advice(sections[i].DesignBasis))
			}
		}
	}
	return out
}

// excerptState 是一个板块的摘录核对结果。
type excerptState int

const (
	// excerptFound 表示在设计思路中找到了未被其他板块引用的原文。
	excerptFound excerptState = iota
	// excerptEmpty 表示没有填写摘录，或短到无法定位。
	excerptEmpty
	// excerptUnknown 表示设计思路中没有这段文字。
	excerptUnknown
	// excerptTaken 表示原文存在，但已被前面的板块引用。
	excerptTaken
)

// advice 说明摘录为什么不成立以及怎样改。三种情形的改法不同，合成一句时模型往往原样重交，直到退回次数用完。
func (s excerptState) advice(basis string) string {
	const drop = "；设计思路确实没有要求它时，删除这个板块或并入所属板块"
	quoted := "「" + truncateRunes(strings.TrimSpace(basis), 60) + "」"
	switch s {
	case excerptEmpty:
		return "没有填写 designBasis，请逐字摘录要求它的一段原文" + drop
	case excerptTaken:
		return "designBasis " + quoted + "已被前面的板块引用，请改为摘录只要求这个板块的那一段原文；两个板块回答的是同一处要求时，合并为一个板块"
	default:
		return "designBasis " + quoted + "在设计思路中找不到，请逐字照抄一段连续的原文，不要概括、改写或拼接多处" + drop
	}
}

// citedSections 逐个判断板块的 designBasis 能否在设计思路中找到各自对应的原文。
func citedSections(design string, sections []topicConclusionBlock) []excerptState {
	text := excerptKey(design)
	taken := make([]bool, len(text))
	out := make([]excerptState, len(sections))
	for i, section := range sections {
		out[i] = claimExcerpt(text, excerptKey(section.DesignBasis), taken)
	}
	return out
}

// straySections 找出自拟的分节：设计思路禁止标题并写明了内容，而板块带有标题、又找不到对应的原文。
// 没有标题的板块，以及「制冷产业对象行结论」这类对象行只是依据摘录不准，内容仍是设计思路要求的，不算自拟。
// 返回与 sections 等长的标记；拆开的各部分与所属板块一致。
func (r designRule) straySections(design string, sections []topicConclusionBlock) []bool {
	out := make([]bool, len(sections))
	if !r.NoHeadings || !r.Cited {
		return out
	}
	design, _ = splitBranchDesign(design)
	whole, owner := wholeSections(sections)
	cited := citedSections(design, whole)
	for i, at := range owner {
		heading := simplify(designKey(whole[at].Heading))
		out[i] = cited[at] != excerptFound && heading != "" && !strings.Contains(heading, "对象行") && !isLayoutHeading(whole[at].Heading)
	}
	return out
}

// dropStraySections 在退回次数用完后删去自拟的分节，并记下删去的标题供预览提示。
// 全部板块都是自拟分节时不改动内容并返回假：这样的结论与设计思路不符，不能交付。
func (report *topicConclusionReport) dropStraySections(design string) bool {
	stray := designRuleOf(design).straySections(design, report.Sections)
	if !slices.Contains(stray, true) {
		return true
	}
	if !slices.Contains(stray, false) {
		return false
	}
	position := make([]int, len(stray))
	for i, drop := range stray {
		position[i] = i
		if drop {
			position[i] = -1
			if !continues(report.Sections, i) {
				report.RemovedSections = append(report.RemovedSections, strings.TrimSpace(stripConclusionInlineHTML(report.Sections[i].Heading)))
			}
		}
	}
	report.arrangeSections(position)
	return true
}

// strayFeedback 说明整份结论都是自拟分节、不能交付的原因与改法。
const strayFeedback = "结论全部是自拟的分节，与设计思路不符，不能交付。设计思路禁止输出标题：请删除这些分节，只按设计思路规定的顺序写出命中分支要求的对象行或段落，heading 一律留空，并在 designBasis 逐字摘录要求它的原文，然后重新提交完整结论。"

// claimExcerpt 在 text 中找到一处未被其他章节引用的摘录并占用；找不到、过短或已被占用时返回相应的原因。
func claimExcerpt(text, excerpt string, taken []bool) excerptState {
	if len([]rune(excerpt)) < 2 {
		return excerptEmpty
	}
	state := excerptUnknown
	for from := 0; from < len(text); {
		at := strings.Index(text[from:], excerpt)
		if at < 0 {
			break
		}
		start, end := from+at, from+at+len(excerpt)
		if !slices.Contains(taken[start:end], true) {
			for i := start; i < end; i++ {
				taken[i] = true
			}
			return excerptFound
		}
		state = excerptTaken
		from = end
	}
	return state
}

// applyDesignRule 核对一次提交的章节。rejections 为已退回次数，final 表示最后一次提交机会。
// 返回非空 feedback 时应退回；否则 report 可交付，其中限定了标题的会删去多余章节并按声明的顺序排列。
func applyDesignRule(report *topicConclusionReport, design string, rejections int, final bool) (feedback string) {
	rule := designRuleOf(design)
	// 从文字中拆出的表格仍属于原板块，按合并后的板块核对。
	whole, _ := wholeSections(report.Sections)
	problems := rule.problems(design, whole)
	// 作者声明了标题时以声明为准，否则只描述版式的标题须留空或改为业务标题。
	if len(rule.Titles) == 0 {
		for _, section := range whole {
			if isLayoutHeading(section.Heading) {
				problems = append(problems, "「"+stripConclusionInlineHTML(section.Heading)+"」只说明版式，不是板块标题：请将 heading 留空，或改为概括业务内容的标题")
			}
		}
		// 声明的标题（如「渠道分析」）只是名称，不说明形式；其余 designBasis 是要求原文，据此核对有没有文字。
		for i, section := range whole {
			if problem := narrativeProblem(section, i); problem != "" {
				problems = append(problems, problem)
			}
		}
	}
	if len(problems) > 0 && !final && rejections < designGateMaxRejects {
		return "结论板块与设计思路不符，暂不交付：\n- " + strings.Join(problems, "\n- ") + "\n" + rule.instruction() + "修正后重新提交完整结论。"
	}
	if len(problems) > 0 {
		slog.Warn("conclusion delivered with sections differing from the design", "problems", strings.Join(problems, "；"))
		if len(rule.Titles) > 0 {
			report.arrangeSections(rule.positions(report.Sections))
		}
	}
	matched := rule.positions(report.Sections)
	for i := range report.Sections {
		section := &report.Sections[i]
		if len(rule.Titles) > 0 {
			// 声明的标题必须展示：只在 designBasis 中写明时补到标题上。
			if section.Heading == "" && matched[i] >= 0 && !continues(report.Sections, i) {
				section.Heading = rule.Titles[matched[i]]
			}
		} else if rule.NoHeadings || isLayoutHeading(section.Heading) {
			section.Heading = ""
			delete(report.StyledText, fmt.Sprintf("/sections/%d/heading", i))
		}
		section.DesignBasis = ""
	}
	return ""
}

// arrangeSections 按 position（每个章节的目标次序，-1 为删除）重排章节，并同步样式路径。
// 一个章节都对不上时保留原样，避免交付空结论。
func (report *topicConclusionReport) arrangeSections(position []int) {
	var keep []int
	for i, p := range position {
		if p >= 0 {
			keep = append(keep, i)
		}
	}
	if len(keep) == 0 {
		return
	}
	slices.SortStableFunc(keep, func(a, b int) int { return position[a] - position[b] })
	sections, styled := report.Sections, report.StyledText
	report.Sections, report.StyledText = nil, nil
	moved := map[string]string{}
	for to, from := range keep {
		report.Sections = append(report.Sections, sections[from])
		moved[strconv.Itoa(from)] = strconv.Itoa(to)
	}
	for path, parts := range styled {
		rest, ok := strings.CutPrefix(path, "/sections/")
		if !ok {
			report.setStyledText(path, parts)
			continue
		}
		index, tail, _ := strings.Cut(rest, "/")
		if to, ok := moved[index]; ok {
			report.setStyledText("/sections/"+to+"/"+tail, parts)
		}
	}
}
