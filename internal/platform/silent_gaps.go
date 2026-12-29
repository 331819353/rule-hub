package platform

import (
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"rulehub/internal/design"
)

// 有些规则写明「未命中或取不到数据时零文字」。加工阶段把缺少数据的分支记为 unmet，撰写阶段原先一律要求在结论中说明缺口，
// 结论因此多出规则禁止的文字。这里把两类缺口分开：规则要求静默的只在预览的设计中提示作者，不写进结论。

// silentGapsNotice 告诉撰写者如何处理规则要求静默的缺口。
const silentGapsNotice = "silentGaps 是现有数据无法判断、而规则要求未命中或取不到数据时零文字的内容：结论中一个字也不要写，也不要为它设「数据缺口」之类的板块。平台会在预览中另行提示作者。"

// silentRule 匹配规则要求未命中时不输出任何文字的说法。
var silentRule = regexp.MustCompile(`静默|零文字|(?:不|禁止|不得)(?:输出|出现|写)任何(?:文字|内容|文案|说明)|(?:不得|禁止|不要)(?:输出|出现|写)[^。；;\n]{0,80}(?:否定性|解释性)`)

// gapPhrases 把缺口的原文摘录拆成可在规则中查找的短语。摘录常把几处原文用竖线连在一起。
func gapPhrases(basis string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(basis, func(r rune) bool { return strings.ContainsRune("|｜\n。；;，,、：:「」『』“”\"{}", r) }) {
		if key := designKey(part); utf8.RuneCountInString(key) >= 6 {
			out = append(out, key)
		}
	}
	return out
}

var (
	// gapNoteText 匹配交代为什么写不出内容的说法，例如「缺少成本字段，无法计算」。
	gapNoteText = regexp.MustCompile(`缺少|暂缺|暂无|无法|未命中|没有命中|未提供|未出现|不涉及|没有[^，。；]{0,12}(?:数据|字段|对象)`)
	// dataExcuse 匹配以数据不足为由写不出内容的说法。编排没有登记缺口时只认这类说法，避免误删「华东无法达成目标」这样的结论。
	dataExcuse = regexp.MustCompile(`(?:数据|数据集|字段)[^，。；]{0,10}(?:不含|缺少|缺失|未提供|没有)|(?:缺少|没有|未提供|不含)[^，。；]{0,16}(?:数据|字段|明细|记录)|(?:无法|不能|未能)[^，。；]{0,6}(?:判定|判断|核对|计算|下钻|确定|评估|验证)`)
	// trailingNote 匹配句末括注，其中的编号不算数值，例如「（O4）」。
	trailingNote = regexp.MustCompile(`\s*[（(][^（）()]*[)）]\s*$`)
)

// onlyGapNote 判断一句话是否只交代缺少内容的原因，没有给出任何数值。
func onlyGapNote(sentence string) bool {
	sentence = trailingNote.ReplaceAllString(sentence, "")
	return !strings.ContainsAny(sentence, "0123456789") && gapNoteText.MatchString(sentence)
}

// gapNoteAsked 匹配作者在设计思路中要求注明缺少内容的说法，例如「缺少数据时标注暂缺」。
var gapNoteAsked = regexp.MustCompile(`暂缺|暂无|(?:注明|说明|标注)[^。；;\n]{0,8}(?:缺|无数据|没有数据)`)

// silentScope 返回要求静默的范围：设计思路约束整个单元时 everywhere 为 true，rules 是各自要求静默的规则文字。
// 作者要求在正文注明缺口时，一律照写，两者都为空。
func (h *ruleConfigMCPHandler) silentScope() (everywhere bool, rules []string) {
	text := simplify(h.job.design)
	if gapNoteAsked.MatchString(text) {
		return false, nil
	}
	for _, card := range h.chainCardRefs() {
		if silentRule.MatchString(card.Card.Instruction) {
			rules = append(rules, designKey(card.Card.Instruction))
		}
	}
	return silentRule.MatchString(text), rules
}

// splitGaps 把设计中的缺口分为规则要求静默的与需要说明的。缺口的原文出现在要求静默的规则中即为静默；
// 设计思路本身要求静默（「未命中的规则不输出任何文字」）时，约束整个单元，全部缺口都不写。
func (h *ruleConfigMCPHandler) splitGaps() (silent, open []design.Gap) {
	if h.design == nil || len(h.design.Unmet) == 0 {
		return nil, nil
	}
	everywhere, rules := h.silentScope()
	for _, gap := range h.design.Unmet {
		quiet := everywhere || slices.ContainsFunc(gapPhrases(gap.Basis), func(phrase string) bool {
			return slices.ContainsFunc(rules, func(rule string) bool { return strings.Contains(rule, phrase) })
		})
		if quiet {
			silent = append(silent, gap)
		} else {
			open = append(open, gap)
		}
	}
	return silent, open
}

// dropSilentGaps 从结论中删去规则不允许写的缺口说明。只删没有数值、只交代写不出内容的句子，且须与登记的静默缺口有关，
// 或以数据不足为由谈到要求静默的规则：编排漏记缺口时，撰写者会自行加上「现有数据不含市场费用，暂无法判定」。
// 删后没有内容的板块一并去掉。全部内容都是这类说明时保留原样，结论不能为空。
func (h *ruleConfigMCPHandler) dropSilentGaps(report *topicConclusionReport) {
	silent, _ := h.splitGaps()
	everywhere, rules := h.silentScope()
	if len(silent) == 0 && !everywhere && len(rules) == 0 {
		return
	}
	excuse := func(sentence string) bool {
		if !onlyGapNote(sentence) {
			return false
		}
		key := designKey(sentence)
		if slices.ContainsFunc(silent, func(gap design.Gap) bool { return sharesPhrase(key, designKey(gap.Basis+gap.Reason), 4) }) {
			return true
		}
		return dataExcuse.MatchString(sentence) && (everywhere || slices.ContainsFunc(rules, func(rule string) bool { return sharesPhrase(key, rule, 6) }))
	}
	removed := 0
	var kept []topicConclusionBlock
	for _, section := range report.Sections {
		before := len(section.Items)
		var items []string
		for _, item := range section.Items {
			rest, dropped := withoutSentences(item, excuse)
			removed += dropped
			if rest != "" || dropped == 0 {
				items = append(items, rest)
			}
		}
		section.Items = items
		if before > 0 && len(section.Items) == 0 && len(section.Rows) == 0 {
			continue
		}
		kept = append(kept, section)
	}
	if removed == 0 || len(kept) == 0 {
		return
	}
	report.Sections = kept
	slog.Info("silent gaps removed from conclusion", "title", h.job.title, "items", removed)
}

// withoutSentences 删去一段文字中符合条件的句子，返回剩余文字与删去的句数。带行内标签的文字不拆开，
// 只在每一句都符合时整段删去，以免留下不成对的标签。
func withoutSentences(item string, drop func(string) bool) (string, int) {
	var parts []string
	from := 0
	for i, r := range item {
		if strings.ContainsRune("。；;\n", r) {
			parts = append(parts, item[from:i+utf8.RuneLen(r)])
			from = i + utf8.RuneLen(r)
		}
	}
	parts = append(parts, item[from:])
	var kept []string
	dropped := 0
	for _, part := range parts {
		plain := strings.Trim(simplify(stripConclusionInlineHTML(part)), "。；; \n")
		switch {
		case plain == "":
			// 只有标签或标点，跟随其他句子。
			kept = append(kept, part)
		case drop(plain):
			dropped++
		default:
			kept = append(kept, part)
		}
	}
	if dropped == 0 {
		return item, 0
	}
	rest := strings.TrimSpace(strings.Join(kept, ""))
	if strings.Trim(stripConclusionInlineHTML(rest), "。；; \n") == "" {
		return "", dropped
	}
	if strings.Contains(item, "<") {
		return item, 0
	}
	return strings.TrimRight(rest, "；; "), dropped
}

// sharesPhrase 判断两段文字是否有至少 n 个字的相同片段。
func sharesPhrase(a, b string, n int) bool {
	runes := []rune(a)
	for i := 0; i+n <= len(runes); i++ {
		if strings.Contains(b, string(runes[i:i+n])) {
			return true
		}
	}
	return false
}
