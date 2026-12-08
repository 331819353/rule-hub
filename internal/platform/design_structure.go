package platform

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

type designBoilerplateRule struct {
	headingPattern *regexp.Regexp
	designKeywords []string
}

var unrequestedSectionRules = []designBoilerplateRule{
	{
		headingPattern: regexp.MustCompile(`(?i)(?:口[径徑][与與].*局限|[数數][据據]局限|口[径徑][说說]明|口[径徑]提示|局限性?[说說]明|局限性?[与與]口[径徑]|局限性?[与與][边邊]界|完整度[说說]明|[数數][据據]完整度|[数數][据據][范範][围圍][与與]口[径徑]|[数數][据據][范範][围圍][与與]局限|[数數][据據]缺失[说說]明|口[径徑][与與][数數][据據][说說]明|口[径徑][与與][边邊]界|[边邊]界[与與]局限|[说說]明[与與]局限)`),
		designKeywords: []string{"口径", "口徑", "局限", "完整度", "数据缺失", "數據缺失", "边界说明", "邊界說明", "数据说明", "數據說明", "数据范围", "數據範圍"},
	},
	{
		headingPattern: regexp.MustCompile(`(?i)(?:[关關][键鍵]推[论論]|核心推[论論]|推[论論][与與][风風][险險]|[风風][险險]提示|[风風][险險][预預]警|[风風][险險][与與]提示|[风風][险險][与與]建[议議]|[风風][险險][与與][关關]注|[潜潛]在[风風][险險]|主要[风風][险險])`),
		designKeywords: []string{"推论", "推論", "风险", "風險", "预警", "預警", "隐患", "隱患", "警示"},
	},
	{
		headingPattern: regexp.MustCompile(`(?i)(?:管理洞察[与與]行[动動]建[议議]|行[动動]建[议議]|[业業][务務]建[议議]|[后後][续續]建[议議]|管理建[议議]|改[进進]建[议議]|[优優]化建[议議]|[结結][论論][与與]建[议議])`),
		designKeywords: []string{"建议", "建議", "举措", "舉措", "措施", "行动", "行動", "对策", "對策", "改进", "改進", "优化", "優化", "方案"},
	},
}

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

func isUnrequestedBoilerplateSection(heading, design string) bool {
	if strings.TrimSpace(design) == "" {
		return false
	}
	plain := strings.TrimSpace(stripConclusionInlineHTML(heading))
	if plain == "" {
		return false
	}
	for _, rule := range unrequestedSectionRules {
		if !rule.headingPattern.MatchString(plain) {
			continue
		}
		authorized := false
		for _, kw := range rule.designKeywords {
			if strings.Contains(design, kw) {
				authorized = true
				break
			}
		}
		if !authorized {
			return true
		}
	}
	return false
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

// validateDesignSectionAlignment verifies that submitted conclusion sections
// strictly align with the author's custom design:
//   - When design declares an explicit section outline (extractDesignSections),
//     every expected section must be present in order with no extra unrequested sections.
//   - When design is free-form prose, common unrequested boilerplate sections
//     (口径与数据局限 / 关键推论与风险提示 / 行动建议) are rejected unless mentioned in design.
func validateDesignSectionAlignment(sections []topicConclusionBlock, design string) []string {
	if strings.TrimSpace(design) == "" || len(sections) == 0 {
		return nil
	}
	var errs []string
	expected := extractDesignSections(design)
	if len(expected) == 0 {
		if explicitCount := extractExplicitSectionCount(design); explicitCount > 0 && len(sections) != explicitCount {
			errs = append(errs, fmt.Sprintf("设计思路要求严格输出 %d 个板块，但当前提交了 %d 个板块，请严格按设计思路规定的板块数量与内容输出，不得擅自增减", explicitCount, len(sections)))
		}
		for i, sec := range sections {
			plain := strings.TrimSpace(stripConclusionInlineHTML(sec.Heading))
			if isUnrequestedBoilerplateSection(plain, design) {
				errs = append(errs, fmt.Sprintf("sections[%d]「%s」属于设计思路未要求的附加板块，请删除该板块并严格按设计思路输出（缺失或局部数据的限制仅在涉及对应内容时简短融入正文内，不要另起板块）", i, plain))
			}
		}
		return errs
	}

	// Map each submitted section to the best matching expected index.
	matchedExpected := make([]int, len(expected))
	for i := range matchedExpected {
		matchedExpected[i] = -1
	}
	var unrequested []string
	var duplicateFor []string
	for i, sec := range sections {
		plain := strings.TrimSpace(stripConclusionInlineHTML(sec.Heading))
		best := -1
		for j, exp := range expected {
			if headingMatchesExpected(plain, exp) {
				if matchedExpected[j] == -1 {
					best = j
					break
				}
				if best == -1 {
					best = j
				}
			}
		}
		if best == -1 {
			unrequested = append(unrequested, fmt.Sprintf("「%s」", plain))
			continue
		}
		if matchedExpected[best] != -1 {
			duplicateFor = append(duplicateFor, fmt.Sprintf("「%s」（与「%s」重复拆分）", plain, expected[best]))
			continue
		}
		matchedExpected[best] = i
	}

	var missing []string
	for j, exp := range expected {
		if matchedExpected[j] == -1 {
			missing = append(missing, fmt.Sprintf("「%s」", exp))
		}
	}

	expectedList := strings.Join(expected, "」→「")
	if len(unrequested) > 0 {
		errs = append(errs, fmt.Sprintf(
			"设计思路明确规定了 %d 个板块（「%s」），以下板块不在设计思路结构内：%s。请删除多余板块并严格按设计思路输出这 %d 个板块（非完整或缺失数据的说明请简短融入对应板块正文内，不要另起板块）",
			len(expected), expectedList, strings.Join(unrequested, "、"), len(expected),
		))
	}
	if len(duplicateFor) > 0 {
		errs = append(errs, fmt.Sprintf(
			"设计思路明确规定了 %d 个板块（「%s」），请勿将单个设计板块拆分为多个板块（重复拆分：%s），请合并归位",
			len(expected), expectedList, strings.Join(duplicateFor, "、"),
		))
	}
	if len(missing) > 0 {
		errs = append(errs, fmt.Sprintf(
			"缺少设计思路规定的板块：%s。请按顺序完整输出这 %d 个板块：「%s」",
			strings.Join(missing, "、"), len(expected), expectedList,
		))
	}
	if len(errs) == 0 && len(sections) == len(expected) {
		for j := 1; j < len(matchedExpected); j++ {
			if matchedExpected[j] < matchedExpected[j-1] {
				errs = append(errs, fmt.Sprintf(
					"板块顺序与设计思路不一致，请严格按顺序输出这 %d 个板块：「%s」",
					len(expected), expectedList,
				))
				break
			}
		}
	}
	if len(errs) == 0 {
		specs := extractDesignSectionSpecs(design)
		for j, secIdx := range matchedExpected {
			if secIdx < 0 || j >= len(specs) {
				continue
			}
			errs = append(errs, designSectionCoverageIssues(sections[secIdx], specs[j])...)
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

var (
	// requirementCodePattern matches short ASCII codes the author uses as
	// explicit markers, such as P0/P1/P2 tiers or Q3/Q4 periods.
	requirementCodePattern = regexp.MustCompile(`\b[A-Z]{1,3}[0-9]{1,2}\b`)
	// requirementQuotedPattern matches short quoted labels the author asks the
	// conclusion to name explicitly, e.g. “增长引擎” or 「头号短板」.
	requirementQuotedPattern = regexp.MustCompile(`[“「『"]([^“”「」『』"\r\n]{2,8})[”」』"]`)
)

// sectionPlainText concatenates the visible text of a submitted section
// (items, table header and cells) with inline HTML removed.
func sectionPlainText(sec topicConclusionBlock) string {
	var b strings.Builder
	for _, item := range sec.Items {
		b.WriteString(stripConclusionInlineHTML(item))
		b.WriteString("\n")
	}
	for _, col := range sec.Columns {
		b.WriteString(stripConclusionInlineHTML(col))
		b.WriteString(" ")
	}
	for _, row := range sec.Rows {
		for _, cell := range row {
			b.WriteString(stripConclusionInlineHTML(cell))
			b.WriteString(" ")
		}
		b.WriteString("\n")
	}
	return b.String()
}

// requirementMarkers lists the explicit markers in a section requirement that
// the submitted section must name verbatim: tier/period codes and short
// quoted labels. Markers are de-duplicated in order of appearance.
func requirementMarkers(requirement string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(m string) {
		m = strings.TrimSpace(m)
		if m != "" && !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	for _, m := range requirementCodePattern.FindAllString(requirement, -1) {
		add(m)
	}
	for _, m := range requirementQuotedPattern.FindAllStringSubmatch(requirement, -1) {
		if !strings.ContainsAny(m[1], "，,。；;：:（）()—-/") {
			add(m[1])
		}
	}
	return out
}

// designSectionCoverageIssues checks that a submitted section actually covers
// what the design asks of it, not just its heading:
//   - every explicit marker in the requirement (P0/P1/P2, quoted labels) appears;
//   - the section is not a one-line placeholder: its visible text must be at
//     least as long as the requirement's meaningful text, clamped to 40–120 runes.
func designSectionCoverageIssues(sec topicConclusionBlock, spec designSectionSpec) []string {
	requirement := strings.TrimSpace(spec.Requirement)
	if requirement == "" {
		return nil
	}
	var errs []string
	text := sectionPlainText(sec)
	var missing []string
	for _, marker := range requirementMarkers(requirement) {
		if !strings.Contains(strings.ToUpper(text), strings.ToUpper(marker)) {
			missing = append(missing, "「"+marker+"」")
		}
	}
	if len(missing) > 0 {
		errs = append(errs, fmt.Sprintf(
			"板块「%s」缺少设计思路明确要求的要素：%s。请对照该板块的设计要求（%s）逐项补全",
			spec.Heading, strings.Join(missing, "、"), requirement,
		))
	}
	reqRunes := len(significantRunes(requirement))
	if reqRunes >= 20 {
		minRunes := min(max(reqRunes, 40), 120)
		if got := len(significantRunes(text)); got < minRunes {
			errs = append(errs, fmt.Sprintf(
				"板块「%s」内容过于单薄（仅 %d 字），未充分覆盖设计思路对该板块的要求：%s。请依据各单元结论中的具体数值与发现，逐项覆盖该要求列出的每个指标、维度、示例链路、分级与预警类型（数据缺失的要素在正文中注明暂缺），不要只写一句概括",
				spec.Heading, got, requirement,
			))
		}
	}
	return errs
}

// designStructureRequirement returns the structure instruction sent to the
// agent, the expected section headings, and per-section requirement specs.
// The design body is analysis guidance: expected section titles are only sent
// when the design explicitly declares display titles. The instruction also
// forbids re-emitting the design text as the conclusion.
func designStructureRequirement(design string) (string, []string, []designSectionSpec) {
	if strings.TrimSpace(design) == "" {
		return "", nil, nil
	}
	const coverage = "每个板块内必须完整覆盖设计思路对该板块列出的全部要素（指标、维度、对比、示例链路、分级、预警类型与命名标签），依据单元结论中的具体数值逐项展开，不得只写一句概括或遗漏任一要素；设计要求的要素若因数据缺失无法给出，在该板块正文中注明暂缺。结论正文必须依据单元结论与证据中的真实数据重新撰写，严禁原样复述设计思路正文；设计中的文案模板与输出示例只用于约定格式与口径，必须用查数得到的真实数据替换占位符与示例数值，不得把模板原文或示例数值当作结论输出。"
	specs := extractDesignSectionSpecs(design)
	if len(specs) > 0 {
		expected := make([]string, len(specs))
		for i, spec := range specs {
			expected[i] = spec.Heading
		}
		return fmt.Sprintf(
			"设计思路已明确声明展示标题。必须且只能输出这 %d 个 section（「%s」，顺序与标题严格对齐），严禁遗漏、打乱顺序、拆分多余板块或新增展示标题未要求的板块与分析维度。%s各板块的具体要求见 sectionRequirements，请逐条对照自检。设计思路正文是分析要求与依据，不是要原样输出的内容。",
			len(specs), strings.Join(expected, "」→「"), coverage,
		), expected, specs
	}
	if explicitCount := extractExplicitSectionCount(design); explicitCount > 0 {
		return fmt.Sprintf(
			"设计思路是分析要求与判断依据，不是要原样输出的文本。设计思路要求严格输出 %d 个板块，请基于单元结论按实际数据自行提炼板块标题与内容，严禁擅自增减板块、照搬设计思路中的小标题，或补充设计思路未要求的板块与分析维度。%s",
			explicitCount, coverage,
		), nil, nil
	}
	return "设计思路正文是分析要求与判断依据，不是要原样输出的文本，设计思路中的小标题也不等于结论板块标题。请基于单元结论与证据按实际数据自行组织 1 至 10 个业务板块并重新撰写正文，只输出设计思路明确要求的分析内容；严禁擅自新增未要求的板块、维度、风险提示、行动建议或口径局限说明。" + coverage, nil, nil
}
