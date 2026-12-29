package engine

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Statement assertion kinds. They check the delivered conclusion text against
// the source data, per object the rule covers (e.g. 国内, 海尔海外, GEA):
//
//	statement  when the branch condition holds on the object's row, the
//	           conclusion says it (keywords + figures, optionally in red), or
//	           — with expect "absent" — does not say it
//	order      objects are presented in the listed order
//	presence   every object with data is mentioned, and no object without
//	           data is shown with figures
const (
	StatementKind      = "statement"
	StatementOrder     = "order"
	StatementPresence  = "presence"
	StatementPresent   = "present"
	StatementAbsent    = "absent"
	MaxCardStatements  = 24
	MaxStatementObject = 12
	MaxStatementValues = 6
	MaxStatementWords  = 8
	MaxStatementCtx    = 8
)

// StatementAssertion is one check of the conclusion's wording. Objects are
// located in the dataset by their conditions; When, value expressions and
// condition values may use {字段}, {param:参数编码} and {ctx:名称}.
type StatementAssertion struct {
	ID          string            `json:"id,omitempty"`
	Kind        string            `json:"kind"`
	DatasetID   string            `json:"datasetId,omitempty"`
	Description string            `json:"description"`
	Disabled    bool              `json:"disabled,omitempty"`
	Objects     []StatementObject `json:"objects"`
	// When is an expression on the object's row; the statement applies only
	// when it holds (empty: always).
	When string `json:"when,omitempty"`
	// Group makes statements mutually exclusive per object: the applicable one
	// with the smallest Priority is the branch that must be written.
	Group    string `json:"group,omitempty"`
	Priority int    `json:"priority,omitempty"`
	// Expect is "present" (default) or "absent".
	Expect    string           `json:"expect,omitempty"`
	Keywords  []string         `json:"keywords,omitempty"`
	Forbidden []string         `json:"forbidden,omitempty"`
	Values    []StatementValue `json:"values,omitempty"`
}

// StatementObject is one object as the conclusion names it and how to find
// its row (conditions on the statement's dataset).
type StatementObject struct {
	Name       string               `json:"name"`
	Aliases    []string             `json:"aliases,omitempty"`
	Conditions []AssertionCondition `json:"conditions,omitempty"`
}

// StatementValue is a figure the statement shows: an expression on the
// object's row, its display unit (万, 亿 or % of an amount kept in that
// unit; empty for plain numbers), whether it is shown with its sign ("+" for
// positives) and whether it must be in red.
type StatementValue struct {
	// DatasetID, when set, takes the value from that dataset instead of the
	// statement's: the object is located there with the same conditions. It
	// lets one statement about an object show figures from several datasets
	// (revenue and profit, say) as the rule's one line of text does.
	DatasetID string `json:"datasetId,omitempty"`
	Label     string `json:"label,omitempty"`
	Expr      string `json:"expr"`
	Unit      string `json:"unit,omitempty"`
	Signed    bool   `json:"signed,omitempty"`
	Red       bool   `json:"red,omitempty"`
}

// StatementContextVar is a value the agent supplies with its conclusion.
type StatementContextVar struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// statementUnits are the display units a statement value may declare.
var statementUnits = map[string]string{"": "", "万": "万", "万元": "万", "亿": "亿", "亿元": "亿", "%": "%", "百分比": "%"}

// ctxRefPattern matches {ctx:名称}.
var ctxRefPattern = regexp.MustCompile(`\{ctx:([^{}]+)\}`)

// ContextRefs lists the {ctx:…} names the statement uses.
func (a StatementAssertion) ContextRefs() []string {
	var texts []string
	texts = append(texts, a.When)
	for _, o := range a.Objects {
		texts = append(texts, o.Name)
		texts = append(texts, o.Aliases...)
		for _, c := range o.Conditions {
			texts = append(texts, conditionText(c.Value)...)
		}
	}
	for _, v := range a.Values {
		texts = append(texts, v.Expr)
	}
	var out []string
	for _, t := range texts {
		for _, m := range ctxRefPattern.FindAllStringSubmatch(t, -1) {
			name := strings.TrimSpace(m[1])
			if !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}

// conditionText flattens a condition value into its strings.
func conditionText(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case []any:
		var out []string
		for _, item := range x {
			out = append(out, conditionText(item)...)
		}
		return out
	}
	return nil
}

// Normalize trims and canonicalizes the statement's fields in place.
func (a *StatementAssertion) Normalize() {
	a.Kind = strings.ToLower(strings.TrimSpace(a.Kind))
	a.Expect = strings.ToLower(strings.TrimSpace(a.Expect))
	if a.Expect == "" && a.Kind == StatementKind {
		a.Expect = StatementPresent
	}
	a.DatasetID = strings.TrimSpace(a.DatasetID)
	a.Group = strings.TrimSpace(a.Group)
	a.When = strings.TrimSpace(a.When)
	a.Keywords = trimmedWords(a.Keywords)
	a.Forbidden = trimmedWords(a.Forbidden)
	for i := range a.Values {
		a.Values[i].Expr = strings.TrimSpace(a.Values[i].Expr)
		a.Values[i].DatasetID = strings.TrimSpace(a.Values[i].DatasetID)
		if unit, ok := statementUnits[strings.TrimSpace(a.Values[i].Unit)]; ok {
			a.Values[i].Unit = unit
		}
	}
	for i := range a.Objects {
		a.Objects[i].Name = strings.TrimSpace(a.Objects[i].Name)
		a.Objects[i].Aliases = trimmedWords(a.Objects[i].Aliases)
		for j := range a.Objects[i].Conditions {
			c := &a.Objects[i].Conditions[j]
			c.Field, c.Op = strings.TrimSpace(c.Field), strings.ToLower(strings.TrimSpace(c.Op))
			c.Value = NormalizeConditionValue(c.Value)
		}
	}
}

// trimmedWords drops blank entries and surrounding spaces.
func trimmedWords(in []string) []string {
	var out []string
	for _, w := range in {
		if w = strings.TrimSpace(w); w != "" {
			out = append(out, w)
		}
	}
	return out
}

// Valid reports whether a normalized statement is structurally usable. The
// dataset may still be empty (it is bound to the card's only dataset when the
// field dictionary is checked); field names are checked there too.
func (a StatementAssertion) Valid() bool {
	if strings.TrimSpace(a.Description) == "" || len(a.Description) > 1200 ||
		len(a.Objects) == 0 || len(a.Objects) > MaxStatementObject ||
		len(a.Keywords) > MaxStatementWords || len(a.Forbidden) > MaxStatementWords || len(a.Values) > MaxStatementValues || a.Priority < 0 {
		return false
	}
	for _, o := range a.Objects {
		if o.Name == "" || len(o.Conditions) > MaxAssertionConditions || len(o.Aliases) > MaxStatementWords {
			return false
		}
		for _, c := range o.Conditions {
			if c.Field == "" || !slices.Contains(assertionOps, c.Op) {
				return false
			}
		}
	}
	for _, v := range a.Values {
		if _, ok := statementUnits[v.Unit]; !ok || v.Expr == "" {
			return false
		}
	}
	switch a.Kind {
	case StatementKind:
		switch a.Expect {
		case StatementPresent:
			return len(a.Keywords)+len(a.Values) > 0
		case StatementAbsent:
			return len(a.Keywords) > 0
		}
	case StatementOrder:
		return len(a.Objects) >= 2
	case StatementPresence:
		return true
	}
	return false
}

// MergeObjectStatements normalizes statements and merges those that differ
// only in their objects into one statement listing all of them, in first-seen
// order (at most MaxStatementObject objects each). Polishers tend to write a
// full branch set per object (「海尔海外收入完成率」「GEA收入完成率」…), which
// multiplies the count by the number of objects and lets MaxCardStatements
// cut off the last objects; the platform decides the branch per object
// anyway. A group or description that names the object counts as the same
// once the object's names are removed. Other kinds are kept as they are.
func MergeObjectStatements(in []StatementAssertion) []StatementAssertion {
	out := make([]StatementAssertion, 0, len(in))
	at := map[string]int{}
	for _, a := range in {
		a.Normalize()
		if a.Kind != StatementKind || len(a.Objects) == 0 {
			out = append(out, a)
			continue
		}
		var names []string
		for _, o := range a.Objects {
			names = append(names, o.Name)
			names = append(names, o.Aliases...)
		}
		group := withoutNames(a.Group, names)
		keywords, forbidden := wordsWithoutNames(a.Keywords, names), wordsWithoutNames(a.Forbidden, names)
		key := strings.Join([]string{a.DatasetID, a.When, group, strconv.Itoa(a.Priority), a.Expect,
			strings.Join(keywords, "\x1f"), strings.Join(forbidden, "\x1f"), statementValuesKey(a.Values, names)}, "\x1e")
		if i, ok := at[key]; ok && len(out[i].Objects)+len(a.Objects) <= MaxStatementObject {
			for _, o := range a.Objects {
				if !slices.ContainsFunc(out[i].Objects, func(x StatementObject) bool { return x.Name == o.Name }) {
					out[i].Objects = append(out[i].Objects, o)
				}
			}
			continue
		}
		// The first of a merged set keeps its own group and description,
		// rewritten without its object names when they named it.
		if g := withoutNames(a.Group, names); g != "" {
			a.Group = g
		}
		if d := withoutNames(a.Description, names); d != "" {
			a.Description = d
		}
		// Keywords such as 「海尔海外收入完成率仅」 become 「收入完成率仅」: the
		// object's segment of the text still contains it, for every object.
		a.Keywords, a.Forbidden = keywords, forbidden
		a.Values = slices.Clone(a.Values)
		for i := range a.Values {
			if l := withoutNames(a.Values[i].Label, names); l != "" {
				a.Values[i].Label = l
			}
		}
		at[key] = len(out)
		out = append(out, a)
	}
	return out
}

// emptyBrackets 匹配内容为空的成对括号。
var emptyBrackets = regexp.MustCompile(`【\s*】|\[\s*\]|「\s*」|『\s*』|《\s*》|（\s*）|\(\s*\)`)

// WithoutEmptyBrackets 去掉文字中内容为空的括号。
func WithoutEmptyBrackets(s string) string {
	return strings.TrimSpace(emptyBrackets.ReplaceAllString(s, ""))
}

// withoutNames 去掉文字中的对象名并整理首尾符号。「【国内】」去掉名称后剩下的空括号一并去掉，
// 否则「【】」会成为必须写出的关键词，结论只好照写。
func withoutNames(s string, names []string) string {
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" {
			s = strings.ReplaceAll(s, n, "")
		}
	}
	return strings.Trim(WithoutEmptyBrackets(s), "：:、，,-—_ ")
}

// wordsWithoutNames removes object names from each word, dropping words that
// were only a name.
func wordsWithoutNames(words, names []string) []string {
	var out []string
	for _, w := range words {
		if w = withoutNames(w, names); w != "" && !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// statementValuesKey is a comparable form of a statement's values, with the
// object names taken out of the labels.
func statementValuesKey(values []StatementValue, names []string) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = strings.Join([]string{withoutNames(v.Label, names), v.Expr, v.Unit, v.DatasetID, strconv.FormatBool(v.Signed), strconv.FormatBool(v.Red)}, "\x1f")
	}
	return strings.Join(parts, "\x1d")
}

// DropInvalidStatements normalizes the statements of every logic card,
// removes invalid ones, those bound to a dataset the card does not apply to
// and any on style cards, keeps at most MaxCardStatements per card and
// numbers the rest s1, s2… It also keeps at most MaxStatementCtx context
// variables with a name. It returns how many statements were dropped.
func (result *RuleOptimization) DropInvalidStatements() int {
	dropped := 0
	for i := range result.StyleCards {
		dropped += len(result.StyleCards[i].Statements)
		result.StyleCards[i].Statements = nil
	}
	for i := range result.LogicCards {
		card := &result.LogicCards[i]
		kept := make([]StatementAssertion, 0, len(card.Statements))
		for _, a := range MergeObjectStatements(card.Statements) {
			if !a.Valid() || len(kept) >= MaxCardStatements || a.DatasetID != "" && !card.AppliesToDataset(a.DatasetID) {
				dropped++
				continue
			}
			a.ID = "s" + strconv.Itoa(len(kept)+1)
			kept = append(kept, a)
		}
		if len(kept) == 0 {
			kept = nil
		}
		card.Statements = kept
	}
	var vars []StatementContextVar
	for _, v := range result.StatementContext {
		v.Name, v.Description = strings.TrimSpace(v.Name), strings.TrimSpace(v.Description)
		if v.Name != "" && len(vars) < MaxStatementCtx && !slices.ContainsFunc(vars, func(x StatementContextVar) bool { return x.Name == v.Name }) {
			vars = append(vars, v)
		}
	}
	result.StatementContext = vars
	return dropped
}
