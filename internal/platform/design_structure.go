package platform

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

var (
	mdHeadingLinePattern     = regexp.MustCompile(`^(#{1,3})\s+(.+?)\s*#*$`)
	numberedBoldItemPattern  = regexp.MustCompile(`^(?:\d+[.、)）]|[一二三四五六七八九十]+[、.）)]|[-*•])\s*\*\*([^*\r\n]{2,36}?)\*\*(?:\s*[：:（(—–-]|$)`)
	numberedPlainItemPattern = regexp.MustCompile(`^(?:\d+[.、)）]|[一二三四五六七八九十]+[、.）)]|[-*•])\s*([^\r\n：:]{2,24}?)\s*[：:]`)
	explicitBlockLinePattern = regexp.MustCompile(`^(?:第[一二三四五六七八九十\d]+个?)?(?:板块|板塊|分块|分塊|模块|模塊|部分|章节|章節)\s*[一二三四五六七八九十\d]*\s*[：:]\s*([^\r\n：:。；;]{2,36})`)
	explicitSectionCountExpr = regexp.MustCompile(`(?:只|仅|僅|严格|嚴格)?(?:输出|輸出|保留|展示|包含|设计了?|設計了?|配置了?|分为|分為|分成|写成|寫成)\s*([1-9一二两兩三四五六七八九十])\s*个?(?:板块|板塊|分块|分塊|模块|模塊|部分|章节|章節)`)
	leadingSectionPrefix     = regexp.MustCompile(`^(?:第[一二三四五六七八九十\d]+[章节部分项步]\s*[：:、. ]*|[\(（][一二三四五六七八九十\d]+[\)）]\s*|[一二三四五六七八九十]+[、.．]\s*|\d+[.、．)）]\s*)`)
	// explicitTitleLabelPattern matches a line or heading that names an output
	// section title explicitly, e.g. "展示标题：经营概况" or
	// "## 输出标题：库存健康度".
	explicitTitleLabelPattern = regexp.MustCompile(`^(?:展示标题|顯示標題|显示标题|輸出標題|输出标题|板块标题|板塊標題|章节标题|章節標題|结论标题|結論標題|标题列表|標題列表)\s*[：:]\s*(\S.*)$`)
	// explicitTitleDeclarationLine matches a standalone declaration such as
	// "展示标题如下：" or "## 输出标题" that introduces a list of titles.
	explicitTitleDeclarationLine = regexp.MustCompile(`^(?:展示标题|顯示標題|显示标题|輸出標題|输出标题|板块标题|板塊標題|章节标题|章節標題|结论标题|結論標題|标题列表|標題列表)(?:如下|列表|清单|清單)?\s*[：:]?\s*$`)
)

var metaDesignHeadingSuffixes = []string{
	"设计思路", "設計思路", "分析思路", "报告定位", "報告定位", "分析定位",
	"分析目标", "分析目標", "核心目标", "核心目標", "总体目标", "總體目標", "业务目标", "業務目標",
	"分析背景", "业务背景", "業務背景", "背景说明", "背景說明", "背景与目标", "背景與目標",
	"写作要求", "寫作要求", "输出要求", "輸出要求", "格式要求", "样式要求", "樣式要求",
	"呈现要求", "呈現要求", "表达要求", "表達要求", "注意事项", "注意事項", "通用要求", "约束条件", "約束條件",
}

var sectionContainerHeadingTerms = []string{
	"核心分析维度", "核心分析維度", "分析维度", "分析維度",
	"综合结构与分析重点", "綜合結構與分析重點", "综合结构", "綜合結構",
	"报告结构", "報告結構", "输出结构", "輸出結構", "板块结构", "板塊結構", "章节结构", "章節結構",
	"分析框架", "分析重点", "分析重點", "核心板块", "核心板塊", "输出板块", "輸出板塊",
	"结论结构", "結論結構", "结构设计", "結構設計", "分析内容", "分析內容", "报告框架", "報告框架",
	"展示标题", "顯示標題", "显示标题", "输出标题", "輸出標題", "板块标题", "板塊標題",
	"章节标题", "章節標題", "结论标题", "結論標題", "标题列表", "標題列表",
	"展示板块", "展示板塊", "展示章节", "展示章節", "输出章节", "輸出章節",
	"展示结构", "展示結構",
}

func cleanSectionHeading(raw string) string {
	s := stripConclusionInlineHTML(raw)
	s = strings.TrimSpace(s)
	s = strings.Trim(s, "*_` ")
	s = leadingSectionPrefix.ReplaceAllString(s, "")
	s = strings.Trim(s, "*_`：: ")
	return strings.TrimSpace(s)
}

func isSectionContainerHeading(title string) bool {
	cleaned := cleanSectionHeading(title)
	if cleaned == "" {
		return false
	}
	for _, term := range sectionContainerHeadingTerms {
		if cleaned == term || strings.HasSuffix(cleaned, term) {
			return true
		}
	}
	return false
}

func isMetaDesignHeading(title string) bool {
	cleaned := cleanSectionHeading(title)
	if cleaned == "" {
		return true
	}
	if strings.HasPrefix(cleaned, "设计思路附件") || strings.HasPrefix(cleaned, "設計思路附件") {
		return true
	}
	for _, suffix := range metaDesignHeadingSuffixes {
		if cleaned == suffix || strings.HasSuffix(cleaned, suffix) {
			return true
		}
	}
	return false
}

// designSectionSpec is one output section declared by an author's design:
// its heading plus the requirement text that describes what the section must
// cover (metrics, comparisons, examples, tiers, alert thresholds…).
type designSectionSpec struct {
	Heading     string `json:"heading"`
	Requirement string `json:"requirement,omitempty"`
}

// extractDesignSections parses explicit output section titles from an author's
// Markdown design. The design body is normally an analysis requirement, not
// output text: plain Markdown headings only become output sections when the
// design explicitly declares display titles (e.g. "## 展示标题" followed by a
// title list, "## 输出标题：经营概况", or an outline under a container heading
// such as "## 核心分析维度"). Free-form prose and instruction headings return nil.
func extractDesignSections(design string) []string {
	specs := extractDesignSectionSpecs(design)
	if len(specs) == 0 {
		return nil
	}
	out := make([]string, len(specs))
	for i, spec := range specs {
		out[i] = spec.Heading
	}
	return out
}

// extractDesignSectionSpecs parses explicitly declared output titles together
// with the requirement text that follows each title.
//
// Design content is analysis guidance. Candidate titles are therefore only
// recorded from:
//   - list items under an explicit container heading such as
//     "## 综合结构与分析重点" or "## 展示标题";
//   - headings that follow a title declaration ("## 展示标题") or carry one
//     inline ("## 输出标题：经营概况");
//   - explicit title labels ("展示标题：经营概况") and block labels
//     ("板块1：营收表现");
//   - top-level list items when the design has no headings at all.
//
// Bare Markdown headings (e.g. "## 输出方式" / "## 格式约束") are instruction
// sections and return no output titles unless the design declares them to be
// display titles.
func extractDesignSectionSpecs(design string) []designSectionSpec {
	design = strings.TrimSpace(design)
	if design == "" {
		return nil
	}
	type designLine struct {
		text         string // trimmed line
		headingLevel int    // 1-3 for Markdown headings, 0 otherwise
	}
	type candidate struct {
		title string
		line  int    // index into lines
		level int    // heading level for Markdown candidates
		rest  string // requirement text on the same line (list items only)
	}
	var (
		lines               []designLine
		inFence             bool
		inContainer         bool
		inMetaNonList       bool
		sawAnyHeading       bool
		sawTitleDeclaration bool
		mdHeadings          []candidate
		declaredTitles      []candidate
		containerItems      []candidate
		topLevelItems       []candidate
		seenDeclared        = map[string]bool{}
		seenContainer       = map[string]bool{}
		seenTopLevel        = map[string]bool{}
	)

	// addUnique records a list-item candidate once per cleaned title, skipping
	// meta headings (背景/目标/要求…) and container headings.
	addUnique := func(dst *[]candidate, seen map[string]bool, raw string, lineIdx int, rest string) {
		title := cleanSectionHeading(raw)
		if m := explicitTitleLabelPattern.FindStringSubmatch(title); m != nil {
			title = cleanSectionHeading(m[1])
		}
		if title == "" || isMetaDesignHeading(title) || isSectionContainerHeading(title) {
			return
		}
		if len([]rune(title)) < 2 || len([]rune(title)) > 36 {
			return
		}
		if !seen[title] {
			seen[title] = true
			*dst = append(*dst, candidate{title: title, line: lineIdx, rest: rest})
		}
	}

	for _, rawLine := range strings.Split(strings.ReplaceAll(design, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "```") {
			inFence = !inFence
			continue
		}
		if inFence || line == "" {
			continue
		}
		idx := len(lines)

		if m := mdHeadingLinePattern.FindStringSubmatch(line); m != nil {
			level := len(m[1])
			lines = append(lines, designLine{text: line, headingLevel: level})
			title := cleanSectionHeading(m[2])
			sawAnyHeading = true
			if tm := explicitTitleLabelPattern.FindStringSubmatch(title); tm != nil {
				sawTitleDeclaration = true
				inContainer = false
				inMetaNonList = false
				if inner := cleanSectionHeading(tm[1]); inner != "" && len([]rune(inner)) >= 2 && len([]rune(inner)) <= 36 {
					mdHeadings = append(mdHeadings, candidate{title: inner, line: idx, level: level})
				}
				continue
			}
			if isSectionContainerHeading(title) {
				sawTitleDeclaration = true
				inContainer = true
				inMetaNonList = false
				continue
			}
			if isMetaDesignHeading(title) {
				inContainer = false
				inMetaNonList = true
				continue
			}
			inContainer = false
			inMetaNonList = false
			if title != "" && len([]rune(title)) >= 2 && len([]rune(title)) <= 36 {
				mdHeadings = append(mdHeadings, candidate{title: title, line: idx, level: level})
			}
			continue
		}
		lines = append(lines, designLine{text: line})

		if explicitTitleDeclarationLine.MatchString(line) {
			sawTitleDeclaration = true
			inContainer = true
			inMetaNonList = false
			continue
		}
		if tm := explicitTitleLabelPattern.FindStringSubmatch(line); tm != nil {
			sawTitleDeclaration = true
			addUnique(&declaredTitles, seenDeclared, tm[1], idx, "")
			continue
		}

		// Ignore indented sub-bullets; only top-level list items define sections.
		if strings.HasPrefix(rawLine, "  ") || strings.HasPrefix(rawLine, "\t") {
			continue
		}
		if inMetaNonList {
			continue
		}

		var itemTitle, rest string
		if m := explicitBlockLinePattern.FindStringSubmatchIndex(line); m != nil {
			itemTitle, rest = line[m[2]:m[3]], line[m[3]:]
		} else if m := numberedBoldItemPattern.FindStringSubmatchIndex(line); m != nil {
			itemTitle = line[m[2]:m[3]]
			if end := strings.Index(line[m[3]:], "**"); end >= 0 {
				rest = line[m[3]+end+2:]
			}
		} else if m := numberedPlainItemPattern.FindStringSubmatchIndex(line); m != nil {
			itemTitle, rest = line[m[2]:m[3]], line[m[3]:]
		}
		rest = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(rest), "：:—–-"))
		if itemTitle != "" {
			if inContainer {
				addUnique(&containerItems, seenContainer, itemTitle, idx, rest)
			} else if !sawAnyHeading {
				addUnique(&topLevelItems, seenTopLevel, itemTitle, idx, rest)
			}
		}
	}

	// headingSpecs builds specs for Markdown headings of one level; a section's
	// requirement runs until the next heading of the same or a higher level.
	headingSpecs := func(level int) []designSectionSpec {
		var out []designSectionSpec
		seen := map[string]bool{}
		for _, c := range mdHeadings {
			if c.level != level || seen[c.title] {
				continue
			}
			seen[c.title] = true
			var body []string
			for k := c.line + 1; k < len(lines); k++ {
				if lv := lines[k].headingLevel; lv > 0 && lv <= level {
					break
				}
				body = append(body, lines[k].text)
			}
			out = append(out, designSectionSpec{Heading: c.title, Requirement: clipRequirement(strings.Join(body, "\n"))})
		}
		return out
	}
	// itemSpecs builds specs for list items; a section's requirement is its own
	// line remainder plus continuation lines until the next item or heading.
	itemSpecs := func(items []candidate) []designSectionSpec {
		out := make([]designSectionSpec, 0, len(items))
		for i, c := range items {
			stop := len(lines)
			if i+1 < len(items) {
				stop = items[i+1].line
			}
			body := []string{}
			if c.rest != "" {
				body = append(body, c.rest)
			}
			for k := c.line + 1; k < stop; k++ {
				if lines[k].headingLevel > 0 {
					break
				}
				body = append(body, lines[k].text)
			}
			out = append(out, designSectionSpec{Heading: c.title, Requirement: clipRequirement(strings.Join(body, "\n"))})
		}
		return out
	}

	inRange := func(n int) bool { return n >= 1 && n <= 10 }
	// Explicit title lists win over headings: a trailing instruction heading
	// must not override the titles declared under a container heading.
	if inRange(len(containerItems)) {
		return itemSpecs(containerItems)
	}
	if inRange(len(declaredTitles)) {
		return itemSpecs(declaredTitles)
	}
	if sawTitleDeclaration {
		if l2 := headingSpecs(2); inRange(len(l2)) {
			return l2
		}
		if l3 := headingSpecs(3); inRange(len(l3)) {
			return l3
		}
		if l1 := headingSpecs(1); inRange(len(l1)) {
			return l1
		}
	}
	if inRange(len(topLevelItems)) {
		return itemSpecs(topLevelItems)
	}
	return nil
}

// clipRequirement keeps a section requirement readable in tool payloads.
func clipRequirement(text string) string {
	return truncateRunes(strings.TrimSpace(text), 600)
}

func extractExplicitSectionCount(design string) int {
	m := explicitSectionCountExpr.FindStringSubmatch(design)
	if m == nil {
		return 0
	}
	switch m[1] {
	case "1", "一":
		return 1
	case "2", "二", "两", "兩":
		return 2
	case "3", "三":
		return 3
	case "4", "四":
		return 4
	case "5", "五":
		return 5
	case "6", "六":
		return 6
	case "7", "七":
		return 7
	case "8", "八":
		return 8
	case "9", "九":
		return 9
	case "十":
		return 10
	default:
		return 0
	}
}

func significantRunes(s string) []rune {
	var out []rune
	for _, r := range strings.ToLower(cleanSectionHeading(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			out = append(out, r)
		}
	}
	return out
}

func headingMatchesExpected(actual, expected string) bool {
	a := strings.ToLower(cleanSectionHeading(actual))
	e := strings.ToLower(cleanSectionHeading(expected))
	if a == "" || e == "" {
		return false
	}
	if a == e {
		return true
	}
	if len([]rune(e)) >= 2 && strings.Contains(a, e) {
		return true
	}
	if len([]rune(a)) >= 2 && strings.Contains(e, a) {
		return true
	}
	ar := significantRunes(a)
	er := significantRunes(e)
	if len(ar) == 0 || len(er) == 0 {
		return false
	}
	// Check ordered subsequence recall against expected runes (handles minor wording
	// expansions like "供应链与品控建议" -> "供应链与品控整改建议").
	matched := 0
	pos := 0
	for _, r := range er {
		for k := pos; k < len(ar); k++ {
			if ar[k] == r {
				matched++
				pos = k + 1
				break
			}
		}
	}
	if float64(matched)/float64(len(er)) >= 0.75 {
		return true
	}
	// Also check unordered rune recall on expected when expected is a short phrase (>= 4 runes).
	if len(er) >= 4 {
		bag := make(map[rune]int, len(ar))
		for _, r := range ar {
			bag[r]++
		}
		hits := 0
		for _, r := range er {
			if bag[r] > 0 {
				bag[r]--
				hits++
			}
		}
		if float64(hits)/float64(len(er)) >= 0.8 {
			return true
		}
	}
	return false
}

// validateDesignSectionAlignment checks a submitted conclusion against the
// author's design with as few hard rules as possible. The design is guidance
// for what to analyze, not an output template, so only two things are
// enforced:
//   - when the design explicitly declares display titles (extractDesignSections),
//     every declared title must appear, in the declared order; additional
//     sections chosen by the agent are allowed;
//   - conclusion text must not copy the design body verbatim (designEchoIssues).
//
// Section counts, per-section element coverage, minimum lengths and
// "unrequested" headings are deliberately not validated: they pushed the agent
// to restate the design instead of analyzing data.
func validateDesignSectionAlignment(sections []topicConclusionBlock, design string) []string {
	if strings.TrimSpace(design) == "" || len(sections) == 0 {
		return nil
	}
	var errs []string
	if expected := extractDesignSections(design); len(expected) > 0 {
		// Map each declared title to the first unused submitted section that
		// matches it; -1 means the title is missing.
		position := make([]int, len(expected))
		used := make([]bool, len(sections))
		var missing []string
		for j, exp := range expected {
			position[j] = -1
			for i, sec := range sections {
				if !used[i] && headingMatchesExpected(strings.TrimSpace(stripConclusionInlineHTML(sec.Heading)), exp) {
					position[j], used[i] = i, true
					break
				}
			}
			if position[j] == -1 {
				missing = append(missing, "「"+exp+"」")
			}
		}
		expectedList := strings.Join(expected, "」→「")
		if len(missing) > 0 {
			errs = append(errs, fmt.Sprintf(
				"设计思路明确声明了展示标题，缺少：%s。请补上这些板块（按「%s」的顺序），内容依据查数结果撰写",
				strings.Join(missing, "、"), expectedList,
			))
		} else {
			for j := 1; j < len(position); j++ {
				if position[j] < position[j-1] {
					errs = append(errs, fmt.Sprintf("声明的展示标题顺序为「%s」，请按此顺序排列对应板块", expectedList))
					break
				}
			}
		}
	}
	errs = append(errs, designEchoIssues(sections, design)...)
	return errs
}

// designEchoMinRunes is the shortest contiguous run of design text treated as
// a copied passage. Shorter requirement phrases are common business wording.
const designEchoMinRunes = 24

func normalizedCopyText(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(stripConclusionInlineHTML(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// designEchoIssues rejects conclusion passages that are copied verbatim from
// the design. The design is analysis guidance; conclusions must be written from
// the actual unit conclusions and evidence, not re-emitted as output text.
func designEchoIssues(sections []topicConclusionBlock, design string) []string {
	if strings.TrimSpace(design) == "" || len(sections) == 0 {
		return nil
	}
	designNorm := normalizedCopyText(design)
	if designNorm == "" {
		return nil
	}
	var passages []string
	for _, raw := range strings.FieldsFunc(design, func(r rune) bool {
		return r == '\n' || r == '。' || r == '；' || r == ';'
	}) {
		if p := normalizedCopyText(raw); len([]rune(p)) >= designEchoMinRunes {
			passages = append(passages, p)
		}
	}
	var errs []string
	seen := map[string]bool{}
	check := func(label, text string) {
		norm := normalizedCopyText(text)
		if len([]rune(norm)) < designEchoMinRunes || seen[norm] {
			return
		}
		copied := strings.Contains(designNorm, norm)
		if !copied {
			for _, p := range passages {
				if strings.Contains(norm, p) {
					copied = true
					break
				}
			}
		}
		if copied {
			seen[norm] = true
			errs = append(errs, label+" 与设计思路原文高度重合，设计思路是分析要求与依据，不能原样复述；请改用单元结论与证据中的真实数据重新撰写")
		}
	}
	for i, sec := range sections {
		for j, item := range sec.Items {
			check(fmt.Sprintf("sections[%d].items[%d]", i, j), item)
		}
		for r, row := range sec.Rows {
			for c, cell := range row {
				check(fmt.Sprintf("sections[%d].rows[%d][%d]", i, r, c), cell)
			}
		}
	}
	if len(errs) > 6 {
		errs = errs[:6]
	}
	return errs
}

// designStructureRequirement returns the guidance sent to the agent, the
// explicitly declared display titles, and the notes the design gives for each
// declared title.
//
// The design body tells the agent what to analyze and how to judge it; it is
// not output text. The guidance therefore only asks the agent to use the design
// as direction, write every sentence from queried data, and — when the author
// explicitly declared display titles — keep those titles in order. Everything
// else (section count, headings, layout, extra observations) is left to the
// agent's judgment.
func designStructureRequirement(design string) (string, []string, []designSectionSpec) {
	if strings.TrimSpace(design) == "" {
		return "", nil, nil
	}
	const guidance = "设计思路说明本次要分析什么、关注哪些指标与维度、按什么口径和阈值判断，用来指导你查数与分析，不是要输出的文本。请先理解设计意图，再用工具取得真实数据，用自己的话写出数据呈现的发现与判断；不要复述、摘抄或仅改排版地搬运设计思路原文，文案模板与示例数值只说明格式与口径，须换成真实结果。板块的数量、标题与版式按分析结果自行组织，便于业务读者阅读即可。"
	specs := extractDesignSectionSpecs(design)
	if len(specs) > 0 {
		expected := make([]string, len(specs))
		for i, spec := range specs {
			expected[i] = spec.Heading
		}
		return guidance + fmt.Sprintf(
			"作者明确声明了展示标题（「%s」），请包含这些板块并保持该顺序；sectionRequirements 是各板块的分析要点，用来理解要回答什么，不要照抄。如确有必要，可在其后补充其他板块。",
			strings.Join(expected, "」→「"),
		), expected, specs
	}
	if explicitCount := extractExplicitSectionCount(design); explicitCount > 0 {
		return guidance + fmt.Sprintf("设计思路提到希望输出 %d 个板块，请尽量按此组织。", explicitCount), nil, nil
	}
	return guidance, nil, nil
}
