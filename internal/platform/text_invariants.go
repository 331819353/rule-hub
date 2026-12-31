package platform

import (
	"fmt"
	"math/big"
	"regexp"
	"strings"
)

// Conclusion text invariants: what the wording claims about a percentage
// must agree with the percentage itself, whatever the rule. They catch a
// branch written for the wrong side of a threshold, e.g.
// 「海尔海外利润完成率仅 80.4%，均未达 80%」 or 「GEA 利润完成率 78%，处于 80%~100% 区间」.
//
// Only percentages are compared, and only with a subject the sentence ties
// to the comparison: the percentage right before it (joined by punctuation
// and a few connectives), or every earlier percentage of the sentence when
// the comparison says 均/都/全部. A comparison whose subject is a word
// (「利润率低于 5%」) has no number before it and is not checked. A percentage
// quoted as the reference of a comparison with another object
// (「85.11%，比华南 104.29% 低」) belongs to that object and is never a subject.

const textComparisonCode = "TEXT_COMPARISON"

// textPercentPattern finds a percentage with its sign.
var textPercentPattern = regexp.MustCompile(`([+\-−]?)\s*(\d+(?:\.\d+)?)\s*%`)

// textComparePattern finds 「(均)未达 80%」-style comparisons.
var textComparePattern = regexp.MustCompile(`(均|都|全部|皆)?\s*(未达到|未达|没有达到|没达到|不足|不到|低于|高于|超过|超出)\s*([+\-−]?)\s*(\d+(?:\.\d+)?)\s*%`)

// textRangePattern finds 「(均)处于 80%~100% (区间)」-style intervals.
var textRangePattern = regexp.MustCompile(`(均|都|全部|皆)?\s*(处于|位于|落在|介于|在)\s*([+\-−]?)\s*(\d+(?:\.\d+)?)\s*%?\s*(?:~|～|–|—|-|至|到)\s*([+\-−]?)\s*(\d+(?:\.\d+)?)\s*%\s*(?:的)?(?:区间|之间|范围)`)

// textSubjectGap is what may stand between a percentage and the comparison
// that is about it: punctuation, brackets and short connectives.
var textSubjectGap = regexp.MustCompile(`^[\s，,、)）]*(?:仍|但|已|也|尚|且|则|还|依然|均|都)?[\s，,、]*$`)

// textClauseStart finds where the clause holding a percentage begins: after
// the last clause punctuation before it.
var textClauseStart = regexp.MustCompile(`[，,、：:（(]`)

// textReferenceClause matches a clause that opens a comparison with another
// object (「比华南 104.29%」「较上月 3%」「与华东相比 …」), not 同比/环比, whose
// clauses open with 同/环.
var textReferenceClause = regexp.MustCompile(`^\s*(?:与|和|跟)?\s*(?:比|较|相比|对比)`)

// isReferencePercent reports whether the percentage starting at byte offset
// start sits in a clause that compares with another object.
func isReferencePercent(s string, start int) bool {
	prefix := s[:start]
	if locs := textClauseStart.FindAllStringIndex(prefix, -1); len(locs) > 0 {
		prefix = prefix[locs[len(locs)-1][1]:]
	}
	return textReferenceClause.MatchString(prefix)
}

// textSentenceSplit splits a unit's text into sentences.
var textSentenceSplit = regexp.MustCompile(`[。；;！!？?\n]`)

// textDecline 匹配紧挨百分数之前的下降类用语。「下降 8%」的变化率是 -8%，按 8% 比较会把「下降 8%，低于 2%」误判为矛盾。
var textDecline = regexp.MustCompile(`(?:下降|下滑|回落|降低|减少|下跌|降幅|跌幅|负增长|缩减)[^\d%，,、：:]{0,6}$`)

// textMetricKind 判断百分数属于增幅类还是完成率、占比等比率，依据是它与前一个百分数之间最近的指标用语；看不出时返回空文本。
func textMetricKind(between string) string {
	words := ratioWord.FindAllString(between, -1)
	if len(words) == 0 {
		return ""
	}
	if growthWord.MatchString(words[len(words)-1]) {
		return "增幅"
	}
	return "比率"
}

// textDigits 匹配日志中须隐去的数值。
var textDigits = regexp.MustCompile(`\d+(?:\.\d+)?`)

// textPercent is one percentage in a sentence (byte offsets).
type textPercent struct {
	start, end int
	value      *big.Rat
	text       string
	// decline 表示前面是下降类用语，实际变化率可能是负数；kind 是指标类别。
	decline bool
	kind    string
}

// contradicts 判断百分数与比较用语是否确实矛盾。只凭文字无法断定的不算：下降类用语按正负两种读法都不成立才算；
// 与阈值恰好相等时，四舍五入之前的数值可能在阈值的任何一侧。
func (p textPercent) contradicts(holds func(*big.Rat) bool, limit *big.Rat) bool {
	if holds(p.value) || limit != nil && p.value.Cmp(limit) == 0 {
		return false
	}
	return !p.decline || !holds(new(big.Rat).Neg(p.value))
}

// parseSignedRat parses digits with an optional sign (-, −, +).
func parseSignedRat(sign, digits string) *big.Rat {
	v, ok := new(big.Rat).SetString(digits)
	if !ok {
		return nil
	}
	if sign == "-" || sign == "−" {
		v.Neg(v)
	}
	return v
}

// checkTextComparisons returns one failure per sentence whose comparison or
// interval contradicts its percentages.
func checkTextComparisons(units []*statementUnit) []verificationIssue {
	var out []verificationIssue
	for _, u := range units {
		for _, sentence := range textSentenceSplit.Split(string(u.text), -1) {
			if msg := textContradiction(sentence); msg != "" {
				out = append(out, verificationIssue{Code: textComparisonCode, shape: textDigits.ReplaceAllString(msg, "#"), Message: fmt.Sprintf(
					"表述与数值矛盾：%s（「%s」）。请按数据重新判断该对象落在规则的哪个分支，改用对应的表述", msg, clipRunes(strings.TrimSpace(sentence), 80))})
			}
		}
	}
	return out
}

// textContradiction checks one sentence and describes the first
// contradiction, or returns "".
func textContradiction(s string) string {
	// Thresholds are the numbers inside comparisons and intervals; they are
	// never subjects.
	type claim struct {
		start, end int
		all        bool
		holds      func(*big.Rat) bool
		limit      *big.Rat // 比较的阈值；区间没有单一阈值，为空
		phrase     string
	}
	var claims []claim
	var spans [][2]int
	for _, m := range textComparePattern.FindAllStringSubmatchIndex(s, -1) {
		word := s[m[4]:m[5]]
		y := parseSignedRat(s[m[6]:m[7]], s[m[8]:m[9]])
		if y == nil {
			continue
		}
		var holds func(*big.Rat) bool
		switch word {
		case "高于", "超过", "超出":
			holds = func(x *big.Rat) bool { return x.Cmp(y) > 0 }
		default:
			holds = func(x *big.Rat) bool { return x.Cmp(y) < 0 }
		}
		claims = append(claims, claim{start: m[0], end: m[1], all: m[2] >= 0, holds: holds, limit: y, phrase: strings.TrimSpace(s[m[4]:m[1]])})
		spans = append(spans, [2]int{m[0], m[1]})
	}
	for _, m := range textRangePattern.FindAllStringSubmatchIndex(s, -1) {
		lo := parseSignedRat(s[m[6]:m[7]], s[m[8]:m[9]])
		hi := parseSignedRat(s[m[10]:m[11]], s[m[12]:m[13]])
		if lo == nil || hi == nil {
			continue
		}
		if lo.Cmp(hi) > 0 {
			lo, hi = hi, lo
		}
		claims = append(claims, claim{start: m[0], end: m[1], all: m[2] >= 0,
			holds:  func(x *big.Rat) bool { return x.Cmp(lo) >= 0 && x.Cmp(hi) <= 0 },
			phrase: strings.TrimSpace(s[m[4]:m[1]])})
		spans = append(spans, [2]int{m[0], m[1]})
	}
	if len(claims) == 0 {
		return ""
	}
	inSpan := func(i int) bool {
		for _, sp := range spans {
			if i >= sp[0] && i < sp[1] {
				return true
			}
		}
		return false
	}
	var percents []textPercent
	last := 0
	for _, m := range textPercentPattern.FindAllStringSubmatchIndex(s, -1) {
		if inSpan(m[0]) || inSpan(m[4]) || isReferencePercent(s, m[0]) {
			continue
		}
		if v := parseSignedRat(s[m[2]:m[3]], s[m[4]:m[5]]); v != nil {
			percents = append(percents, textPercent{start: m[0], end: m[1], value: v, text: strings.TrimSpace(s[m[0]:m[1]]),
				decline: s[m[2]:m[3]] == "" && textDecline.MatchString(s[last:m[0]]), kind: textMetricKind(s[last:m[0]])})
			last = m[1]
		}
	}
	for _, c := range claims {
		var subjects []textPercent
		for i := len(percents) - 1; i >= 0; i-- {
			p := percents[i]
			if p.end > c.start {
				continue
			}
			if c.all {
				// 「均」只统领同一类指标：完成率均未达 80% 与前面的同比增幅无关。
				if len(subjects) > 0 && p.kind != "" && subjects[0].kind != "" && p.kind != subjects[0].kind {
					continue
				}
				subjects = append(subjects, p)
				continue
			}
			if textSubjectGap.MatchString(s[p.end:c.start]) {
				subjects = append(subjects, p)
			}
			break
		}
		for _, p := range subjects {
			if p.contradicts(c.holds, c.limit) {
				return fmt.Sprintf("「%s」与「%s」不符", p.text, c.phrase)
			}
		}
	}
	return ""
}
