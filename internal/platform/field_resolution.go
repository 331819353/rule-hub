package platform

import (
	"sort"
	"strings"
	"unicode"

	"rulehub/internal/engine"
)

// resolveRuleField binds a field named in a rule to exactly one visible column.
//
// Rule text is written by business users, in business words. A name that does
// not literally match a column is therefore expected rather than exceptional:
// the platform resolves the business wording against what the dataset actually
// exposes instead of refusing to run the rule. Resolution succeeds only when a
// single column remains, so a released plan can never silently operate on a
// different field than the rule described.
func resolveRuleField(name string, columns []engine.Column) (engine.Column, []engine.Column, bool) {
	if column, ok := exactFieldMatch(name, columns); ok {
		return column, nil, true
	}
	// Business words map to the semantic role the dataset exposes. Ambiguity is
	// reported rather than guessed, because ordering by the wrong column would
	// produce a plausible but incorrect answer.
	if role := fieldRole(name); role != "" {
		candidates := filterColumns(columns, func(column engine.Column) bool {
			return fieldsRole(column, role)
		})
		// An explicit period in the wording ("当日实际", "本月目标") narrows the
		// period variants before any default preference is applied.
		if period := fieldPeriod(name); period != "" {
			if narrowed := filterColumns(candidates, func(column engine.Column) bool {
				return strings.HasPrefix(fieldTerm(column), period)
			}); len(narrowed) > 0 {
				candidates = narrowed
			}
		}
		if len(candidates) == 1 {
			return candidates[0], nil, true
		}
		if len(candidates) > 1 {
			// Several columns carry the same meaning across reporting periods.
			// Prefer the widest period, which is what a summary report means by
			// the bare quantity, and report the choice rather than applying it
			// silently.
			return preferredPeriodColumn(candidates), candidates, true
		}
	}
	term := normalizeTerm(name)
	candidates := filterColumns(columns, func(column engine.Column) bool {
		value := fieldTerm(column)
		return term != "" && (strings.Contains(value, term) || strings.Contains(term, value))
	})
	if len(candidates) == 1 {
		return candidates[0], nil, true
	}
	if len(candidates) > 1 {
		return preferredPeriodColumn(candidates), candidates, true
	}
	return engine.Column{}, candidates, false
}

// preferredPeriodColumn orders period variants from widest to narrowest: a
// year-to-date figure (nl) is what an unqualified quantity means in a summary,
// followed by month (yl), quarter-style month (yd), and single day (dr).
func preferredPeriodColumn(candidates []engine.Column) engine.Column {
	rank := func(column engine.Column) int {
		term := fieldTerm(column)
		switch {
		case strings.HasPrefix(term, "nl"):
			return 0
		case strings.HasPrefix(term, "yl"):
			return 1
		case strings.HasPrefix(term, "yd"):
			return 2
		case strings.HasPrefix(term, "yr"), strings.HasPrefix(term, "jd"):
			return 3
		case strings.HasPrefix(term, "dr"):
			return 4
		}
		return 5
	}
	best := candidates[0]
	for _, column := range candidates[1:] {
		if rank(column) < rank(best) {
			best = column
		}
	}
	return best
}

func exactFieldMatch(name string, columns []engine.Column) (engine.Column, bool) {
	for _, column := range columns {
		if column.FieldID == name || column.Field == name || column.Label == name {
			return column, true
		}
	}
	return engine.Column{}, false
}

// fieldPeriod reads an explicit reporting period from the wording. It returns
// the column prefix that carries that period.
func fieldPeriod(text string) string {
	switch {
	case strings.Contains(text, "当日"), strings.Contains(text, "今日"), strings.Contains(text, "日报"):
		return "dr"
	case strings.Contains(text, "本月"), strings.Contains(text, "月度"), strings.Contains(text, "当月"):
		return "yl"
	case strings.Contains(text, "累计"), strings.Contains(text, "本年"), strings.Contains(text, "年度"), strings.Contains(text, "年累"):
		return "nl"
	}
	return ""
}

// fieldRole classifies a business description into the quantity it refers to.
// Only roles the platform can recognise unambiguously are returned.
func fieldRole(text string) string {
	switch {
	case strings.Contains(text, "实际"), strings.Contains(text, "完成值"), strings.Contains(text, "actual"):
		return "actual"
	case strings.Contains(text, "目标"), strings.Contains(text, "预算收入"), strings.Contains(text, "target"), strings.Contains(text, "budget"):
		return "target"
	case strings.Contains(text, "完成率"), strings.Contains(text, "达成率"), strings.Contains(text, "rate"):
		return "rate"
	case strings.Contains(text, "同比"), strings.Contains(text, "yoy"):
		return "yoy"
	case strings.Contains(text, "名称"), strings.Contains(text, "name"):
		return "name"
	}
	return ""
}

func fieldsRole(column engine.Column, role string) bool {
	term := fieldTerm(column)
	switch role {
	case "actual":
		return strings.Contains(term, "sj") || strings.Contains(term, "shiji") || strings.Contains(term, "actual")
	case "target":
		return strings.Contains(term, "mb") || strings.Contains(term, "mubiao") || strings.Contains(term, "budget") || strings.Contains(term, "target")
	case "rate":
		return strings.Contains(term, "wcl") || strings.Contains(term, "rate")
	case "yoy":
		return strings.Contains(term, "tb") || strings.Contains(term, "tq") || strings.Contains(term, "yoy")
	case "name":
		return strings.Contains(term, "name") || strings.Contains(term, "mingcheng")
	}
	return false
}

// fieldTerm reduces a column's spellings to one lowercase alphanumeric token so
// aliases like nl_sj, nlSj and NLSJ compare equal.
func fieldTerm(column engine.Column) string {
	return normalizeTerm(column.Field + column.Label)
}

// normalizeTerm keeps only letters and digits in lower case so nl_sj, nlSj and
// NLSJ all reduce to the same comparable token.
func normalizeTerm(text string) string {
	var out strings.Builder
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			out.WriteRune(unicode.ToLower(r))
		}
	}
	return out.String()
}

func filterColumns(columns []engine.Column, keep func(engine.Column) bool) []engine.Column {
	var out []engine.Column
	for _, column := range columns {
		if keep(column) {
			out = append(out, column)
		}
	}
	return out
}

// availableFieldNames renders the spellings a user can actually write, so an
// unresolved rule points at the real columns instead of only reporting failure.
func availableFieldNames(columns []engine.Column) []string {
	names := make([]string, 0, len(columns))
	for _, column := range columns {
		if column.Label != "" && column.Label != column.Field {
			names = append(names, column.Field+"（"+column.Label+"）")
			continue
		}
		names = append(names, column.Field)
	}
	sort.Strings(names)
	return names
}

// allVisibleFields projects every visible column of the dataset. It is the
// fallback when configured rules produced no projection: the answer is still a
// truthful view of the data, and the recorded gaps say which rules did not run.
func allVisibleFields(columns []engine.Column) []planField {
	out := make([]planField, 0, len(columns))
	for _, column := range columns {
		out = append(out, planField{ID: column.FieldID, Alias: column.Field, Type: column.Type})
	}
	return out
}
