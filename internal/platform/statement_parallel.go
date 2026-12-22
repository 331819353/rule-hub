package platform

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"rulehub/internal/engine"
)

// 并列判定：同一对象常在一句话里给出几项判定，如「收入达成，利润未达成」。每条表述断言只管其中一项，
// 整段查找关键词会把另一项的用语算到自己头上。这里按分句归属指标，再判断用语属于哪一项。

// verdictLabelPattern 匹配跟在判定用语之后、使其成为栏目名称的后缀，如「达成情况」「达成率」。
const verdictLabelPattern = `(?:情况|判定|结果|结论|状态|与否|率|性质)`

// verdictFieldRef 匹配表达式中的字段引用 {字段} 与 {数据集:字段}。
var verdictFieldRef = regexp.MustCompile(`\{([^{}]+)\}`)

// standaloneWord 判断 word 是否作为判定单独出现：排除更长的相反用语（masks）与栏目名称。text 须已规范化。
func standaloneWord(text, word string, masks []string) bool {
	word = normalizedText(word)
	if word == "" {
		return false
	}
	for _, m := range masks {
		if m = normalizedText(m); m != word && strings.Contains(m, word) {
			text = strings.ReplaceAll(text, m, "\x00")
		}
	}
	text = regexp.MustCompile(regexp.QuoteMeta(word)+verdictLabelPattern).ReplaceAllString(text, "\x00")
	return strings.Contains(text, word)
}

// statementSubject 收集断言所判定指标的中文双字片段。优先取条件与数值引用的字段名称；described 为真时改用说明文字，
// 并去掉其中的判定用语，供字段名称无法区分时使用。
func statementSubject(t *statementTarget, sc *statementScope, described bool) map[string]bool {
	var texts []string
	if described {
		text := t.a.Description
		for _, w := range append(slices.Clone(t.a.Forbidden), t.a.Keywords...) {
			text = strings.ReplaceAll(text, w, " ")
		}
		texts = append(texts, text, t.a.Group)
	} else {
		exprs := []string{t.a.When}
		for _, v := range t.a.Values {
			exprs = append(exprs, v.Expr)
			texts = append(texts, v.Label)
		}
		for _, expr := range exprs {
			for _, m := range verdictFieldRef.FindAllStringSubmatch(expr, -1) {
				in, name := t.dataset, m[1]
				if ds, field, ok := strings.Cut(name, ":"); ok {
					other, found := sc.inputs[strings.TrimSpace(ds)]
					if !found {
						continue
					}
					in, name = other, field
				}
				texts = append(texts, columnLabels(in.Columns, []string{strings.TrimSpace(name)}))
			}
		}
	}
	out := map[string]bool{}
	for _, text := range texts {
		runes := []rune(text)
		for i := 0; i+1 < len(runes); i++ {
			if unicode.Is(unicode.Han, runes[i]) && unicode.Is(unicode.Han, runes[i+1]) {
				out[string(runes[i:i+2])] = true
			}
		}
	}
	return out
}

// verdictOwner 判断一个分句说的是本断言的指标、其他断言的指标，还是无法区分。
type verdictOwner struct{ own, other map[string]bool }

const (
	verdictUnclear = iota
	verdictOwn
	verdictOther
)

// newVerdictOwner 用双方各自独有的片段区分指标，共有的片段（如「完成率」）不起作用。
func newVerdictOwner(t *statementTarget, rivals []*statementTarget, sc *statementScope) verdictOwner {
	var o verdictOwner
	for _, described := range []bool{false, true} {
		o = verdictOwner{own: statementSubject(t, sc, described), other: map[string]bool{}}
		for _, r := range rivals {
			for g := range statementSubject(r, sc, described) {
				o.other[g] = true
			}
		}
		for g := range o.own {
			if o.other[g] {
				delete(o.own, g)
				delete(o.other, g)
			}
		}
		if len(o.own) > 0 && len(o.other) > 0 {
			break
		}
	}
	return o
}

// clauses 把一段文字拆成分句并标明归属。没有写出指标的分句沿用前一分句的归属，如「收入完成率 92%，未达成」。
func (o verdictOwner) clauses(text string, visit func(clause string, owner int)) {
	owner := verdictUnclear
	for _, clause := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune("，,；;。！？!?\n", r) }) {
		own, other := containsAny(clause, o.own), containsAny(clause, o.other)
		switch {
		case own && other:
			owner = verdictUnclear
		case own:
			owner = verdictOwn
		case other:
			owner = verdictOther
		}
		visit(clause, owner)
	}
}

// containsAny 判断文字是否包含任一片段。
func containsAny(text string, grams map[string]bool) bool {
	for g := range grams {
		if strings.Contains(text, g) {
			return true
		}
	}
	return false
}

// verdictRivals 找出同一对象上要求写出禁用词的其他适用断言。没有这类断言时，禁用词出现即为错误，无须区分归属。
func verdictRivals(t *statementTarget, forbidden string, peers []*statementTarget) []*statementTarget {
	forbidden = normalizedText(forbidden)
	var out []*statementTarget
	for _, p := range peers {
		if p != t && p.holds && p.key == t.key && p.a.Expect != engine.StatementAbsent &&
			slices.ContainsFunc(p.a.Keywords, func(k string) bool { return strings.Contains(normalizedText(k), forbidden) }) {
			out = append(out, p)
		}
	}
	return out
}

// forbiddenProblems 返回一段文字违反禁用词的问题。text 是对象自己的文字，withLead 还包含列表引导语，两者均已规范化。
// 禁用词由另一项指标的判定要求写出时，只有写在本指标的分句中才算违反；此时本指标的关键词也须在自己的分句中单独写出，
// 不能借用另一项的判定，也不能由更长的相反用语（「未达成」中的「达成」）充数。
func forbiddenProblems(t *statementTarget, peers []*statementTarget, sc *statementScope, text, withLead string) []string {
	var problems []string
	for _, f := range t.a.Forbidden {
		if !standaloneWord(text, f, t.a.Keywords) {
			continue
		}
		rivals := verdictRivals(t, f, peers)
		if len(rivals) == 0 {
			problems = append(problems, "不应出现「"+f+"」")
			continue
		}
		owner, misplaced := newVerdictOwner(t, rivals, sc), false
		owner.clauses(text, func(clause string, who int) {
			misplaced = misplaced || who == verdictOwn && standaloneWord(clause, f, t.a.Keywords)
		})
		if misplaced {
			problems = append(problems, "本项判定不应写「"+f+"」")
			continue
		}
		for _, k := range t.a.Keywords {
			stated := false
			owner.clauses(withLead, func(clause string, who int) {
				stated = stated || who != verdictOther && standaloneWord(clause, k, t.a.Forbidden)
			})
			if !stated {
				problems = append(problems, "本项判定缺少「"+k+"」")
			}
		}
	}
	return problems
}
