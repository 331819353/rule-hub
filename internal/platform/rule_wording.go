package platform

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// 本文件处理「点名」类文案与规则范围的关系，避免两种相反的错误：
//
//   - 比较用语核对选错范围：规则写明只在五个区域中取前两名，核对时却把上级汇总行也排进去，正确的句子因此被退回，
//     修正后反而写成范围之外的名称。规则步骤已算出的句子原样写入结论时不再另选范围重排（computedWording）；
//     改写过的句子把规则限定的名单一并交给核对（claimScopeNote）。
//   - 结论点名了规则禁止的对象：从规则原文读出限定的名单与文案写法，名单之外的名称一律退回（nameScopeProblem）。

// clausesOf 按中文标点把文字拆成分句，并返回各分句在原文中的起止位置。英文逗号是千分位，不拆。
func clausesOf(text string) (parts []string, spans [][2]int) {
	start := 0
	flush := func(end int) {
		if strings.TrimSpace(text[start:end]) != "" {
			parts, spans = append(parts, plainClause(text[start:end])), append(spans, [2]int{start, end})
		}
	}
	for i, r := range text {
		if strings.ContainsRune("，。；：！？\n", r) {
			flush(i)
			start = i + utf8.RuneLen(r)
		}
	}
	flush(len(text))
	return parts, spans
}

// clauseNoise 匹配不影响含义的写法差别：空白与千分位逗号。
var clauseNoise = regexp.MustCompile(`[\s,]+`)

// plainClause 去掉分句中不影响含义的写法差别，便于逐字比较。
func plainClause(s string) string {
	return clauseNoise.ReplaceAllString(stripConclusionInlineHTML(s), "")
}

// computedWording 保存规则步骤算出的文案，以及数据中的对象名称。
type computedWording struct {
	cells [][]string // 每条文案拆成的分句
	names []string   // 原始数据中的对象名称
}

// newComputedWording 从加工结果中取出由规则的分类步骤写成的文案。没有标注规则的步骤不算依据。
func newComputedWording(items []processedDatasetSummary, inputs []conclusionDatasetInput) *computedWording {
	written := map[string]bool{}
	for _, p := range items {
		for _, step := range expandSteps(p.Steps) {
			if field, _ := step.Detail["field"].(string); step.Op == "derive" && step.RuleRef != "" && step.Detail["cases"] != nil {
				written[field] = true
			}
		}
	}
	w := &computedWording{}
	for _, p := range items {
		if p.SupersededBy != "" {
			continue
		}
		for _, row := range p.Rows {
			for field, value := range row {
				if text, ok := value.(string); ok && written[field] {
					if parts, _ := clausesOf(text); len(parts) > 0 {
						w.cells = append(w.cells, parts)
					}
				}
			}
		}
	}
	if len(w.cells) == 0 {
		return w
	}
	known := map[string]bool{}
	for _, in := range inputs {
		for _, row := range in.Rows {
			for _, value := range row {
				text, ok := value.(string)
				if _, number := parseMCPRat(value); ok && !number && utf8.RuneCountInString(text) >= 2 && !known[text] {
					known[text] = true
					w.names = append(w.names, text)
				}
			}
		}
	}
	return w
}

// covers 判断文字中 [start, end) 所在的分句是否原样取自规则算出的文案。
// 分句须写有对象名称，且与前一分句的衔接也和文案一致，避免把甲指标的判断套到乙指标上。
func (w *computedWording) covers(text string, start, end int) bool {
	if w == nil || len(w.cells) == 0 {
		return false
	}
	parts, spans := clausesOf(text)
	found := false
	for i, span := range spans {
		if span[1] <= start || span[0] >= end {
			continue
		}
		found = true
		if !slices.ContainsFunc(w.names, func(n string) bool { return strings.Contains(parts[i], plainClause(n)) }) {
			return false
		}
		if !slices.ContainsFunc(w.cells, func(cell []string) bool {
			for j, part := range cell {
				if part == parts[i] && (j == 0 || i > 0 && cell[j-1] == parts[i-1]) {
					return true
				}
			}
			return false
		}) {
			return false
		}
	}
	return found
}

// coversQuote 判断一处引文在文字中的每次出现是否都原样取自规则算出的文案。
func (w *computedWording) coversQuote(text, quote string) bool {
	if quote == "" {
		return false
	}
	found := false
	for from := 0; ; {
		at := strings.Index(text[from:], quote)
		if at < 0 {
			return found
		}
		if start := from + at; !w.covers(text, start, start+len(quote)) {
			return false
		}
		found, from = true, from+at+len(quote)
	}
}

// unsettled 去掉已由规则算出的用语，只留下仍须核对的文字。
func (w *computedWording) unsettled(texts []claimText) []claimText {
	var out []claimText
	for _, t := range texts {
		t.Phrases = slices.DeleteFunc(slices.Clone(t.Phrases), func(p string) bool { return w.coversQuote(t.Text, p) })
		if len(t.Phrases) > 0 {
			out = append(out, t)
		}
	}
	return out
}

// nameScope 是规则对一处点名的限定：写在 before 与 after 之间的名称只能取自 names。
type nameScope struct {
	names         []string
	before, after string
	noun          string
	pattern       *regexp.Regexp
}

var (
	// outsideBan 匹配「不得引用五区域之外的区域名」，取出个数与对象类别。
	outsideBan = regexp.MustCompile(`(?:不得|不能|不可|禁止|严禁|不要|切勿|不应)[^，。；;\n]{0,8}?([二两三四五六七八九十]|\d{1,2})(?:个|大|家|类)?(\p{Han}{1,4}?)(?:之外|以外|范围外)`)
	// nameSlot 匹配文案写法中的一处占位及其前后文字，例如「主要由{区域}贡献」。
	nameSlot = regexp.MustCompile(`([^{}「」『』"“”'‘’，。；：、\s]*)\{([^{}]{1,12})\}([^{}「」『』"“”'‘’，。；：、\s]*)`)
	// nameList 匹配以顿号、斜线或加号相连的一串名称。
	nameList = regexp.MustCompile(`[\p{Han}A-Za-z0-9\-]{1,20}(?:\s*[、/／＋+]\s*[\p{Han}A-Za-z0-9\-]{1,20})+`)
	listMark = regexp.MustCompile(`\s*[、/／＋+]\s*`)
	// listLead 与 listTail 是名单首尾连带的说明，例如「并购区为欧白」「Kwikot五个区域」。
	listLead = regexp.MustCompile(`^.*(?:为|是|即|含|包括)`)
	listTail = regexp.MustCompile(`(?:[二两三四五六七八九十]|\d{1,2})(?:个|大|家|类).*$`)
	// wordyLead 匹配占位之前至少两个字的说明，仅有标点时无法在结论中定位。
	wordyLead = regexp.MustCompile(`\p{Han}{2,}`)
	// nameJoin 匹配点名多个对象时的连接写法。
	nameJoin = regexp.MustCompile(`[、/／]|以及|[和与及]`)
	// nameFiller 匹配点名中不是名称的附带文字：括号说明、数值与「等两个」。
	nameFiller = regexp.MustCompile(`[（(][^（）()]*[）)]|[\d.,%％+\-万亿元]+|等|共|[一二两三四五六七八九十]?[个大家类]`)
)

// listedNames 找出规则中恰有 count 个名称的名单。没有或有多份不同的名单时返回空，不猜测是哪一份。
func listedNames(rule string, count int) []string {
	var found []string
	for _, raw := range nameList.FindAllString(rule, -1) {
		names := listMark.Split(raw, -1)
		names[0] = listLead.ReplaceAllString(names[0], "")
		names[len(names)-1] = listTail.ReplaceAllString(names[len(names)-1], "")
		sorted := slices.Compact(slices.Sorted(slices.Values(names)))
		if len(names) != count || len(sorted) != count || slices.Contains(names, "") {
			continue
		}
		if found != nil && !slices.Equal(slices.Sorted(slices.Values(found)), sorted) {
			return nil
		}
		if found == nil {
			found = names // 保留规则中的先后，便于作者对照
		}
	}
	return found
}

// nameScopes 从规则原文读出点名的限定。三项都写明时才生效：禁止引用 N 个对象之外的名称、恰有 N 个名称的名单、
// 同一段中占位名称与对象类别相符的文案写法。另一条规则用同样的文案却没有这份名单时，无法分辨属于谁，不限定。
func nameScopes(rules []string) []nameScope {
	var out []nameScope
	for at, rule := range rules {
		for _, line := range strings.Split(rule, "\n") {
			ban := outsideBan.FindStringSubmatch(line)
			if ban == nil {
				continue
			}
			names := listedNames(rule, smallCount(ban[1]))
			if len(names) == 0 {
				continue
			}
			for _, slot := range nameSlot.FindAllStringSubmatch(line, -1) {
				before, label, after := slot[1], slot[2], slot[3]
				if !wordyLead.MatchString(before) || !strings.Contains(label, ban[2]) && !strings.Contains(ban[2], label) {
					continue
				}
				if slices.ContainsFunc(out, func(s nameScope) bool {
					return s.before == before && s.after == after && slices.Equal(slices.Sorted(slices.Values(s.names)), slices.Sorted(slices.Values(names)))
				}) {
					continue
				}
				shared := false
				for i, other := range rules {
					if i != at && strings.Contains(other, before+"{") && !slices.ContainsFunc(names, func(n string) bool { return strings.Contains(other, n) }) {
						shared = true
					}
				}
				if !shared {
					tail := regexp.QuoteMeta(after)
					body := `([^，。；：\n]{1,80}?)`
					if after == "" {
						body = `([^，。；：\n]{1,80})`
					}
					out = append(out, nameScope{names: names, before: before, after: after, noun: ban[2], pattern: regexp.MustCompile(regexp.QuoteMeta(before) + body + tail)})
				}
			}
		}
	}
	return out
}

// outsiders 返回一处点名中不在名单内的名称。
func (s nameScope) outsiders(named string) []string {
	// 名称本身可能含「和」「与」，先整体换成标记再拆开；较长的先换，避免只换掉一部分。
	names := slices.Clone(s.names)
	slices.SortFunc(names, func(a, b string) int { return len(b) - len(a) })
	for _, n := range names {
		named = strings.ReplaceAll(named, n, "◆")
	}
	var out []string
	for _, token := range nameJoin.Split(named, -1) {
		if strings.Contains(token, "◆") {
			continue
		}
		if rest := strings.TrimSpace(nameFiller.ReplaceAllString(token, "")); rest != "" && rest != s.noun {
			out = append(out, strings.TrimSpace(token))
		}
	}
	return out
}

// nameScopeProblem 检查一段结论有没有点名规则限定范围之外的对象，返回交给修正的说明。
func nameScopeProblem(text string, scopes []nameScope) string {
	for _, s := range scopes {
		for _, m := range s.pattern.FindAllStringSubmatch(text, -1) {
			if wrong := s.outsiders(m[1]); len(wrong) > 0 {
				return fmt.Sprintf("「%s」点名了规则范围之外的「%s」：规则限定这里只能写%s，不得引用其他名称。请按加工结果中该规则算出的文案改正；没有符合条件的对象时删去这一处点名。",
					m[0], strings.Join(wrong, "、"), strings.Join(s.names, "、"))
			}
		}
	}
	return ""
}

// claimScopeNote 说明一段文字中的点名按规则只在哪些对象之间比较，供比较用语核对限定范围。
func claimScopeNote(text string, scopes []nameScope) string {
	var out []string
	for _, s := range scopes {
		if m := s.pattern.FindString(text); m != "" {
			out = append(out, fmt.Sprintf("「%s」按规则只在%s之间比较名次，其他行（如上级汇总行）不参与", m, strings.Join(s.names, "、")))
		}
	}
	return strings.Join(out, "；")
}
