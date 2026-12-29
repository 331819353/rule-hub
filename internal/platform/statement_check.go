package platform

import (
	"errors"
	"fmt"
	"html"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"rulehub/internal/engine"
)

// Statement checks verify the delivered conclusion text, not the processing:
// for every object a logic rule covers (国内, 海尔海外, GEA…) the platform
// locates the object's row in the source dataset, decides which branch of the
// rule applies from the data, and checks that the conclusion says what that
// branch requires — the keywords, the figures (unit, sign, red) and no
// forbidden wording — that objects appear in the required order, and that
// objects without data are not given figures. The conclusion stays the
// agent's own writing; only its claims are checked.

// Statement result codes recorded in the verification report.
const (
	statementFailedCode   = "STATEMENT_FAILED"
	statementUncheckCode  = "STATEMENT_UNCHECKED"
	ruleWordingCode       = "RULE_WORDING"
	renderStyleCode       = "RENDER_STYLE_MISSING" // 规则要求的样式没有写出
	statementContextCode  = "STATEMENT_CONTEXT_MISSING"
	statementLeadRunes    = 16
	statementExcerptRunes = 90
)

// statementUnit is one piece of conclusion text that can carry a statement:
// a paragraph/bullet item or a table row (cells prefixed with their column
// labels). red marks the runes shown in red; lead is how many leading runes
// name the unit's subject (the first cell of a row, or the item's start).
type statementUnit struct {
	section int
	// place 是反馈中使用的板块下标，与智能体提交的次序一致。
	place   int
	heading string
	path    string
	text    []rune
	lower   []rune
	red     []bool
	lead    int
	// table marks a table row; its section heading says what the table
	// lists (「各班总分前三名」) and counts as every row's list lead-in.
	table bool
}

// statementMention is one occurrence of an object name in a unit.
type statementMention struct {
	start, end int
	key        string
}

// statementSegment is the part of a unit that talks about one object: from
// its name to the next other object's name.
type statementSegment struct {
	unit       *statementUnit
	start, end int
	// lead is the list lead-in the segment's object is listed under, when
	// there is one (「一班前三名：」 before 「张伟（275分）、刘洋…」); its
	// words count for the keyword checks, its numbers do not.
	lead []rune
}

// keywordText is the text keywords are looked for in: the lead-in and the
// segment itself.
func (s statementSegment) keywordText() string { return string(s.lead) + string(s.text()) }

// text returns the segment's runes.
func (s statementSegment) text() []rune { return s.unit.text[s.start:s.end] }

// excerpt returns a short quote of the segment for feedback.
func (s statementSegment) excerpt() string {
	t := s.text()
	if len(t) > statementExcerptRunes {
		return string(t[:statementExcerptRunes]) + "…"
	}
	return string(t)
}

// errMissingContext reports a {ctx:…} value the agent has not supplied.
type errMissingContext struct{ name string }

func (e errMissingContext) Error() string { return "缺少上下文「" + e.name + "」" }

// statementScope carries what statement checks resolve references with.
type statementScope struct {
	params  []unitParameter
	ctx     map[string]string
	ctxDefs []engine.StatementContextVar
	inputs  map[string]conclusionDatasetInput
}

var ctxPattern = regexp.MustCompile(`\{ctx:([^{}]+)\}`)

// substText replaces {param:…} and {ctx:…} in display text and condition
// values.
func (sc *statementScope) substText(s string) (string, error) {
	v, err := substituteParamValue(s, sc.params)
	if err != nil {
		return "", err
	}
	s = fmt.Sprint(v)
	var failure error
	out := ctxPattern.ReplaceAllStringFunc(s, func(m string) string {
		name := strings.TrimSpace(ctxPattern.FindStringSubmatch(m)[1])
		val, ok := sc.ctx[name]
		if !ok || strings.TrimSpace(val) == "" {
			failure = errMissingContext{name}
			return m
		}
		return val
	})
	return out, failure
}

// substValue applies substText to a condition value (strings and lists).
func (sc *statementScope) substValue(v any) (any, error) {
	switch x := v.(type) {
	case string:
		// A value that is exactly one parameter keeps the parameter's type.
		if m := paramRefPattern.FindStringSubmatch(x); m != nil && m[0] == strings.TrimSpace(x) {
			return paramValue(sc.params, m[1])
		}
		return sc.substText(x)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			sub, err := sc.substValue(item)
			if err != nil {
				return nil, err
			}
			out[i] = sub
		}
		return out, nil
	}
	return v, nil
}

// substExpr replaces {param:…} and {ctx:…} in an expression with numbers.
func (sc *statementScope) substExpr(expr string) (string, error) {
	expr, err := substituteParamExpr(expr, sc.params)
	if err != nil {
		return "", err
	}
	var failure error
	out := ctxPattern.ReplaceAllStringFunc(expr, func(m string) string {
		name := strings.TrimSpace(ctxPattern.FindStringSubmatch(m)[1])
		val, ok := sc.ctx[name]
		if !ok || strings.TrimSpace(val) == "" {
			failure = errMissingContext{name}
			return m
		}
		r, ok := parseMCPRat(val)
		if !ok {
			failure = fmt.Errorf("上下文「%s」= %s 不是数字", name, val)
			return m
		}
		return "(" + r.FloatString(ratDecimals(r)) + ")"
	})
	return out, failure
}

// compileExpr compiles an expression against a source dataset.
func (sc *statementScope) compileExpr(in conclusionDatasetInput, expr string) (mcpExprNode, error) {
	expr, err := sc.substExpr(expr)
	if err != nil {
		return nil, err
	}
	node, _, err := compileStatementExpr(expr, func(name string) (string, bool) {
		if ds, field, ok := sc.foreignRef(in, name); ok {
			return ds + ":" + field, true
		}
		return resolveDatasetColumn(in.Columns, firstRow(in.Rows), name)
	})
	return node, err
}

// foreignFieldRef matches {数据集ID:字段} in a statement expression; the
// param: and ctx: prefixes are substituted before and never reach it.
var foreignFieldRef = regexp.MustCompile(`\{([^{}:]+):([^{}]+)\}`)

// foreignRef resolves "数据集ID:字段" naming a column of another dataset of
// the analysis to that dataset and field. The key "d2:TARGETAMT" is what the
// evaluated row carries (see withLinkedFields).
func (sc *statementScope) foreignRef(in conclusionDatasetInput, name string) (string, string, bool) {
	ds, field, ok := strings.Cut(name, ":")
	ds, field = strings.TrimSpace(ds), strings.TrimSpace(field)
	if !ok || ds == in.ID {
		return "", "", false
	}
	other, found := sc.inputs[ds]
	if !found {
		return "", "", false
	}
	col, found := resolveDatasetColumn(other.Columns, firstRow(other.Rows), field)
	return ds, col, found
}

// withLinkedFields attaches to an object's rows the other-dataset fields its
// expressions reference ({d2:目标}): each such dataset's rows for the object
// (linkedRows) must agree on every referenced field, whose value is then set
// on each of the object's rows under "d2:目标". Without such references the
// rows are returned as they are.
func (sc *statementScope) withLinkedFields(in conclusionDatasetInput, obj engine.StatementObject, rows []body, exprs ...string) ([]body, error) {
	refs := map[string][]string{}
	var order []string
	for _, expr := range exprs {
		expr, err := sc.substExpr(expr)
		if err != nil {
			continue // reported when the expression itself is compiled
		}
		for _, m := range foreignFieldRef.FindAllStringSubmatch(expr, -1) {
			ds, field, ok := sc.foreignRef(in, m[1]+":"+m[2])
			if !ok {
				continue
			}
			if _, seen := refs[ds]; !seen {
				order = append(order, ds)
			}
			if !slices.Contains(refs[ds], field) {
				refs[ds] = append(refs[ds], field)
			}
		}
	}
	if len(order) == 0 {
		return rows, nil
	}
	extra := body{}
	for _, ds := range order {
		linked, err := sc.linkedRows(in, rows, sc.inputs[ds], obj.Conditions)
		if err != nil {
			return nil, err
		}
		if len(linked) == 0 {
			return nil, fmt.Errorf("在数据集 %s 中找不到与对象对应的行（按对象条件与两表共有的编码、名称、期间等字段对应）", ds)
		}
		for _, field := range refs[ds] {
			v := linked[0][field]
			for _, r := range linked[1:] {
				if cellText(r[field]) != cellText(v) {
					return nil, fmt.Errorf("在数据集 %s 中对应到 %d 行且「%s」取值不同，无法确定对象的取值", ds, len(linked), field)
				}
			}
			extra[ds+":"+field] = v
		}
	}
	out := make([]body, len(rows))
	for i, row := range rows {
		r := make(body, len(row)+len(extra))
		for k, v := range row {
			r[k] = v
		}
		for k, v := range extra {
			r[k] = v
		}
		out[i] = r
	}
	return out, nil
}

// linkedRows finds an object's rows in another dataset: rows meeting the
// object's conditions on the fields that dataset also has, and equal to the
// object on the text columns the two datasets share (by field or label,
// ignoring case and underscores) whose value is the same on all of the
// object's rows: its code, name, period and so on. The shared columns only
// narrow a match the conditions leave ambiguous, and a column that would
// leave no row is not a key (two tables can name different things alike).
// Numeric columns are not keys, so a shared amount never narrows the match.
func (sc *statementScope) linkedRows(in conclusionDatasetInput, rows []body, other conclusionDatasetInput, conds []engine.AssertionCondition) ([]body, error) {
	var usable []engine.AssertionCondition
	for _, c := range conds {
		if col := statementColumn(other, c.Field); col != "" {
			c.Field = col
			usable = append(usable, c)
		}
	}
	cand, err := sc.locate(other, usable)
	if err != nil {
		return nil, err
	}
	for _, col := range in.Columns {
		if len(cand) <= 1 {
			break
		}
		value, ok := rows[0][col.Field].(string)
		value = strings.TrimSpace(value)
		if !ok || value == "" {
			continue
		}
		same := true
		for _, r := range rows[1:] {
			if v, ok := r[col.Field].(string); !ok || !strings.EqualFold(strings.TrimSpace(v), value) {
				same = false
				break
			}
		}
		ocol := statementColumn(other, col.Field)
		if col.Label != "" && ocol == "" {
			ocol = statementColumn(other, col.Label)
		}
		if !same || ocol == "" {
			continue
		}
		kept := cand[:0:0]
		for _, r := range cand {
			if v, ok := r[ocol].(string); ok && strings.EqualFold(strings.TrimSpace(v), value) {
				kept = append(kept, r)
			}
		}
		if len(kept) > 0 {
			cand = kept
		}
	}
	return cand, nil
}

// locatedElsewhere reports whether conds locate at least one row in a
// cardScopedInput filters a source dataset by the card's own rows_match and
// rows_exclude assertions on that dataset, so statement assertions do not
// aggregate over cancelled/internal rows that the card's row assertions exclude.
func (sc *statementScope) cardScopedInput(card logicCardRef, ds string) (conclusionDatasetInput, bool) {
	in, ok := sc.inputs[ds]
	if !ok || len(in.Rows) == 0 || len(card.Assertions) == 0 {
		return in, ok
	}
	var clauses []selectionClause
	for _, a := range card.Assertions {
		if a.DatasetID != "" && a.DatasetID != ds {
			continue
		}
		if a.Kind != engine.AssertionRowsMatch && a.Kind != engine.AssertionRowsExclude {
			continue
		}
		conds := make([]engine.AssertionCondition, 0, len(a.Conditions))
		valid := true
		for _, c := range a.Conditions {
			val, err := sc.substValue(c.Value)
			if err != nil {
				valid = false
				break
			}
			c.Value = val
			conds = append(conds, c)
		}
		if !valid || len(conds) == 0 {
			continue
		}
		clauses = append(clauses, selectionClause{
			conds:  conds,
			any:    strings.EqualFold(strings.TrimSpace(a.Match), "any"),
			negate: a.Kind == engine.AssertionRowsExclude,
		})
	}
	if len(clauses) == 0 {
		return in, true
	}
	sel, err := clauseSelector(in, clauses)
	if err != nil {
		return in, true
	}
	var filtered []body
	for _, r := range in.Rows {
		if sel(r) {
			filtered = append(filtered, r)
		}
	}
	if len(filtered) == 0 {
		return in, true
	}
	scoped := in
	scoped.Rows = filtered
	return scoped, true
}

// dataset of the analysis other than skip. Unresolvable conditions (a missing
// context value, a field another dataset lacks) simply do not match there.
func (sc *statementScope) locatedElsewhere(skip string, conds []engine.AssertionCondition) bool {
	ids := make([]string, 0, len(sc.inputs))
	for id := range sc.inputs {
		if id != skip {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		if rows, err := sc.locate(sc.inputs[id], conds); err == nil && len(rows) > 0 {
			return true
		}
	}
	return false
}

// repairConditionField corrects a text condition written on the wrong one of
// two parallel columns (a name like "Haier-制冷" on the code column ENTITY
// instead of ENTITY_NAME), a mistake the rule polisher makes when a table
// carries both. It uses the analysis's actual rows: when no row has any of
// the condition's values in field, but exactly one other column holds every
// one of them, that column is returned; otherwise field is kept. Only eq /
// ne / in / not_in with resolved text values are considered.
func repairConditionField(in conclusionDatasetInput, c engine.AssertionCondition) string {
	switch c.Op {
	case "eq", "ne", "in", "not_in":
	default:
		return c.Field
	}
	var values []string
	switch v := c.Value.(type) {
	case string:
		values = []string{v}
	case []any:
		for _, item := range v {
			text, ok := item.(string)
			if !ok {
				return c.Field
			}
			values = append(values, text)
		}
	case []string:
		values = v
	}
	if len(values) == 0 || len(in.Rows) == 0 {
		return c.Field
	}
	for _, v := range values {
		// An unresolved placeholder cannot be matched; leave it to fail.
		if strings.Contains(v, "{") {
			return c.Field
		}
	}
	// holds reports whether column has, for every value, a row with it
	// (all) or for at least one value (any).
	holds := func(column string, all bool) bool {
		for _, v := range values {
			found := slices.ContainsFunc(in.Rows, func(r body) bool {
				x, ok := r[column]
				return ok && x != nil && strings.TrimSpace(fmt.Sprint(x)) == strings.TrimSpace(v)
			})
			if found && !all {
				return true
			}
			if !found && all {
				return false
			}
		}
		return all
	}
	if holds(c.Field, false) {
		return c.Field
	}
	var candidates []string
	for _, col := range in.Columns {
		if col.Field != c.Field && holds(col.Field, true) {
			candidates = append(candidates, col.Field)
		}
	}
	if len(candidates) == 1 {
		return candidates[0]
	}
	return c.Field
}

// repairConditionValue 把断言中的简称换成字段的实际取值：规则写「剔除工程渠道」，断言可能写成「工程」，而数据中是
// 「工程渠道」。这样的条件不会命中任何一行，核对会要求结果包含本应剔除的数据。只在读取了完整数据、该取值不存在、
// 且恰好只有一个实际取值与它互相包含时替换；编码一类的纯字母数字不猜。
func repairConditionValue(in conclusionDatasetInput, c engine.AssertionCondition) any {
	if in.Partial || len(in.Rows) == 0 {
		return c.Value
	}
	seen := map[string]bool{}
	var known []string
	for _, row := range in.Rows {
		text, _ := row[c.Field].(string)
		if text = strings.TrimSpace(text); text != "" && !seen[text] {
			seen[text] = true
			known = append(known, text)
		}
	}
	return vocabularyCondition(c.Op, c.Value, known, true)
}

func (sc *statementScope) locate(in conclusionDatasetInput, conds []engine.AssertionCondition) ([]body, error) {
	filters := make([]mcpDatasetFilter, 0, len(conds))
	for _, c := range conds {
		v, err := sc.substValue(c.Value)
		if err != nil {
			return nil, err
		}
		field := repairConditionField(in, engine.AssertionCondition{Field: c.Field, Op: c.Op, Value: v})
		filters = append(filters, mcpDatasetFilter{Field: field, Op: c.Op, Value: v})
	}
	compiled, err := compileFilterConditions(in.Columns, firstRow(in.Rows), filters)
	if err != nil {
		return nil, err
	}
	var out []body
	for _, row := range in.Rows {
		if matchConditions(row, compiled, false) {
			out = append(out, row)
		}
	}
	return out, nil
}

// statementRowObjectsMax caps how many rows one object may stand for.
const statementRowObjectsMax = 100

var rowFieldPattern = regexp.MustCompile(`\{([^{}:]+)\}`)

// rowObjectNames names each of rows as an object, or returns nil when that is
// not possible. A name with {字段} placeholders is filled from each row; a
// generic name (分行, 各科室) takes the row's name column: a column present on
// every row whose distinct values the conclusion mentions the most (name-like,
// then more specific columns first on a tie). Rows may share a name (a store
// on each of its category rows); the caller groups them.
func rowObjectNames(in conclusionDatasetInput, name string, rows []body, conclusion string) []string {
	if len(rows) > statementRowObjectsMax {
		return nil
	}
	out := make([]string, len(rows))
	if rowFieldPattern.MatchString(name) {
		for i, row := range rows {
			ok := true
			out[i] = rowFieldPattern.ReplaceAllStringFunc(name, func(m string) string {
				col := statementColumn(in, rowFieldPattern.FindStringSubmatch(m)[1])
				text := strings.TrimSpace(cellText(row[col]))
				if col == "" || text == "" {
					ok = false
				}
				return text
			})
			if !ok {
				return nil
			}
		}
		return out
	}
	best, bestScore, bestDistinct, bestNamed := "", 0, 0, false
	for _, col := range in.Columns {
		seen := map[string]bool{}
		score, complete := 0, true
		for _, row := range rows {
			v := strings.ToLower(strings.TrimSpace(cellText(row[col.Field])))
			if v == "" {
				complete = false
				break
			}
			if !seen[v] {
				seen[v] = true
				if strings.Contains(conclusion, v) {
					score++
				}
			}
		}
		if !complete || score == 0 || len(seen) < 2 {
			continue
		}
		named := nameLikeColumn(col)
		better := score > bestScore ||
			score == bestScore && named && !bestNamed ||
			score == bestScore && named == bestNamed && len(seen) > bestDistinct
		if better {
			best, bestScore, bestDistinct, bestNamed = col.Field, score, len(seen), named
		}
	}
	if best == "" {
		return nil
	}
	for i, row := range rows {
		out[i] = strings.TrimSpace(cellText(row[best]))
	}
	return out
}

// multiRowError explains why a multi-row object's statement is not checked.
func multiRowError(name string, rows int) error {
	return fmt.Errorf("对象「%s」在数据中有 %d 行，判定条件或数值直接引用了逐行不同的字段，需用 sum()/avg()/count()/sum_once() 等按对象汇总后才能判断，平台暂不核对这一条", name, rows)
}

// objectSpansRows reports whether an object is one entity spread over rows:
// some column holds the object's name (or an alias) on every row, as a
// region's name on each of its stores' category rows.
func objectSpansRows(in conclusionDatasetInput, names []string, rows []body) bool {
	for _, col := range in.Columns {
		match := true
		for _, row := range rows {
			v := strings.TrimSpace(cellText(row[col.Field]))
			hit := false
			for _, n := range names {
				if v != "" && strings.EqualFold(v, strings.TrimSpace(n)) {
					hit = true
					break
				}
			}
			if !hit {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// statementColumn resolves a {字段} placeholder to a column: its field, or
// the field or label equal to it ignoring case and underscores.
func statementColumn(in conclusionDatasetInput, ref string) string {
	key := func(s string) string { return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), "_", "")) }
	for _, col := range in.Columns {
		if col.Field == ref {
			return col.Field
		}
	}
	for _, col := range in.Columns {
		if key(col.Field) == key(ref) || col.Label != "" && key(col.Label) == key(ref) {
			return col.Field
		}
	}
	return ""
}

// sameOutcome reports whether a statement comes out the same whichever of an
// object's rows its fields outside aggregates read: its condition and each
// value it shows from its own dataset. Aggregates see all rows either way,
// so a statement written on totals (sum({销售额})) is the same; one reading
// a per-row figure directly is not. Expressions that do not compile count as
// the same, so the check reports them itself.
func (sc *statementScope) sameOutcome(in conclusionDatasetInput, a engine.StatementAssertion, rows []body) bool {
	exprs := []string{}
	if a.When != "" {
		exprs = append(exprs, a.When)
	}
	for _, v := range a.Values {
		if v.DatasetID == "" || v.DatasetID == a.DatasetID {
			exprs = append(exprs, v.Expr)
		}
	}
	for _, expr := range exprs {
		node, err := sc.compileExpr(in, expr)
		if err != nil {
			continue
		}
		// Each row in turn is the one fields outside aggregates read.
		first, firstOK := node.eval(withAllRows(groupedRow(rows), in.Rows))
		for i := 1; i < len(rows); i++ {
			order := append([]body{rows[i]}, rows[:i]...)
			order = append(order, rows[i+1:]...)
			r, ok := node.eval(withAllRows(groupedRow(order), in.Rows))
			if ok != firstOK || ok && r.Cmp(first) != 0 {
				return false
			}
		}
	}
	return true
}

// nameLikeColumn reports whether a column looks like an object's name.
func nameLikeColumn(col engine.Column) bool {
	text := strings.ToLower(col.Field + " " + col.Label)
	return strings.Contains(text, "name") || strings.Contains(text, "名称") || strings.Contains(text, "名")
}

// unitsText joins the conclusion's units, for finding which names it uses.
func unitsText(units []*statementUnit) string {
	var b strings.Builder
	for _, u := range units {
		b.WriteString(string(u.text))
		b.WriteByte('\n')
	}
	return b.String()
}

// objectNames resolves an object's name and aliases.
func (sc *statementScope) objectNames(o engine.StatementObject) (string, []string, error) {
	name, err := sc.substText(o.Name)
	if err != nil {
		return "", nil, err
	}
	names := []string{name}
	for _, a := range o.Aliases {
		alias, err := sc.substText(a)
		if err != nil {
			return "", nil, err
		}
		names = append(names, alias)
	}
	return name, names, nil
}

// contextHelp explains a missing context value to the agent.
func (sc *statementScope) contextHelp(name string) string {
	for _, d := range sc.ctxDefs {
		if d.Name == name {
			return fmt.Sprintf("请在 submit_unit_conclusion 的 context 中提供「%s」（%s）", name, d.Description)
		}
	}
	return fmt.Sprintf("请在 submit_unit_conclusion 的 context 中提供「%s」", name)
}

// toneRunes returns the visible text of sanitized inline HTML and, per rune,
// whether it is shown in red (a critical/below class or a red colour).
func toneRunes(input string) ([]rune, []bool) {
	clean := sanitizeConclusionInlineHTML(input)
	var text []rune
	var red []bool
	stack := []bool{false}
	for i := 0; i < len(clean); {
		if clean[i] == '<' {
			if end := findTagEnd(clean, i+1); end != -1 && i+1 < end && (isASCIILetter(clean[i+1]) || clean[i+1] == '/') {
				tag := clean[i+1 : end]
				switch {
				case strings.HasPrefix(tag, "/"):
					if len(stack) > 1 {
						stack = stack[:len(stack)-1]
					}
				case !strings.HasSuffix(tag, "/"):
					stack = append(stack, stack[len(stack)-1] || redTag(tag))
				}
				i = end + 1
				continue
			}
		}
		chunk := clean[i:]
		if next := strings.IndexByte(clean[i+1:], '<'); next != -1 {
			chunk = clean[i : i+1+next]
		}
		for _, r := range html.UnescapeString(chunk) {
			text = append(text, r)
			red = append(red, stack[len(stack)-1])
		}
		i += len(chunk)
	}
	return text, red
}

var (
	tagClassPattern = regexp.MustCompile(`class\s*=\s*"([^"]*)"`)
	tagColorPattern = regexp.MustCompile(`(?:^|[^-a-z])color\s*:\s*([^;"']+)`)
)

// redTag reports whether an opening tag shows its content in red.
func redTag(tag string) bool {
	lower := strings.ToLower(tag)
	if m := tagClassPattern.FindStringSubmatch(lower); m != nil {
		for _, c := range strings.Fields(m[1]) {
			if c == "critical" || c == "below" {
				return true
			}
		}
	}
	if m := tagColorPattern.FindStringSubmatch(lower); m != nil {
		return isRedColor(strings.TrimSpace(m[1]))
	}
	return false
}

// isRedColor reports whether a CSS colour reads as red: a red name, or a hex
// or rgb() value whose red channel clearly dominates.
func isRedColor(v string) bool {
	switch v {
	case "red", "crimson", "darkred", "maroon", "firebrick", "orangered":
		return true
	}
	var r, g, b int
	switch {
	case strings.HasPrefix(v, "#") && len(v) == 4:
		n, err := strconv.ParseUint(v[1:], 16, 16)
		if err != nil {
			return false
		}
		r, g, b = int(n>>8&0xf)*17, int(n>>4&0xf)*17, int(n&0xf)*17
	case strings.HasPrefix(v, "#") && len(v) >= 7:
		n, err := strconv.ParseUint(v[1:7], 16, 32)
		if err != nil {
			return false
		}
		r, g, b = int(n>>16&0xff), int(n>>8&0xff), int(n&0xff)
	default:
		m := conclusionRGBColor.FindStringSubmatch(v)
		if m == nil {
			return false
		}
		r, _ = strconv.Atoi(m[1])
		g, _ = strconv.Atoi(m[2])
		b, _ = strconv.Atoi(m[3])
	}
	return r >= 150 && g <= 120 && b <= 120 && r-max(g, b) >= 60
}

// styledRunes returns a text path's runes and red flags: from its styled
// runs when it has them (critical/below tones are red), else from its HTML.
func styledRunes(report *topicConclusionReport, path, text string) ([]rune, []bool) {
	if parts, ok := report.StyledText[path]; ok && len(parts) > 0 {
		var runes []rune
		var red []bool
		for _, p := range parts {
			isRed := p.Tone == "critical" || p.Tone == "below"
			for _, r := range stripConclusionInlineHTML(p.Text) {
				runes = append(runes, r)
				red = append(red, isRed)
			}
		}
		return runes, red
	}
	return toneRunes(text)
}

// conclusionStatementUnits splits the report body into statement units.
// The title and headings are summaries and are not used as statements.
func conclusionStatementUnits(report *topicConclusionReport) []*statementUnit {
	var out []*statementUnit
	add := func(u *statementUnit) {
		u.lower = make([]rune, len(u.text))
		for i, r := range u.text {
			u.lower[i] = unicode.ToLower(r)
		}
		out = append(out, u)
	}
	for i, s := range report.Sections {
		heading := stripConclusionInlineHTML(s.Heading)
		for j, item := range s.Items {
			path := fmt.Sprintf("/sections/%d/items/%d", i, j)
			text, red := styledRunes(report, path, item)
			add(&statementUnit{section: i, place: s.position(i), heading: heading, path: path, text: text, red: red, lead: min(len(text), statementLeadRunes)})
		}
		for r, row := range s.Rows {
			u := &statementUnit{section: i, place: s.position(i), heading: heading, path: fmt.Sprintf("/sections/%d/rows/%d", i, r), table: true}
			for c, cell := range row {
				if c > 0 {
					u.text = append(u.text, '；')
					u.red = append(u.red, false)
				}
				if c < len(s.Columns) {
					if label := strings.TrimSpace(stripConclusionInlineHTML(s.Columns[c])); label != "" {
						for _, ch := range label + "：" {
							u.text = append(u.text, ch)
							u.red = append(u.red, false)
						}
					}
				}
				text, red := styledRunes(report, fmt.Sprintf("/sections/%d/rows/%d/%d", i, r, c), cell)
				u.text = append(u.text, text...)
				u.red = append(u.red, red...)
				if c == 0 {
					u.lead = len(u.text)
				}
			}
			add(u)
		}
	}
	return out
}

// statementNames is the set of object names used to split units into
// per-object segments, keyed by the object's canonical (lower-case) name.
type statementNames map[string][][]rune

// add registers a name (and aliases) for an object key.
func (n statementNames) add(key string, names []string) {
	for _, name := range names {
		r := []rune(strings.ToLower(strings.TrimSpace(name)))
		if len(r) > 0 && !slices.ContainsFunc(n[key], func(x []rune) bool { return string(x) == string(r) }) {
			n[key] = append(n[key], r)
		}
	}
}

// mentions finds object names in a unit, longest match first at each
// position, without overlaps.
func (n statementNames) mentions(u *statementUnit) []statementMention {
	var out []statementMention
	for pos := 0; pos < len(u.lower); {
		best, bestKey := 0, ""
		for key, names := range n {
			for _, name := range names {
				if len(name) > best && pos+len(name) <= len(u.lower) && string(u.lower[pos:pos+len(name)]) == string(name) {
					best, bestKey = len(name), key
				}
			}
		}
		if best == 0 {
			pos++
			continue
		}
		out = append(out, statementMention{start: pos, end: pos + best, key: bestKey})
		pos += best
	}
	return out
}

// segments returns the parts of every unit that talk about an object: from
// each of its mentions to the next mention of a different object.
func (n statementNames) segments(units []*statementUnit, key string) []statementSegment {
	var out []statementSegment
	for _, u := range units {
		ms := n.mentions(u)
		for i := 0; i < len(ms); i++ {
			if ms[i].key != key {
				continue
			}
			end := len(u.text)
			j := i + 1
			for ; j < len(ms); j++ {
				if ms[j].key != key {
					end = ms[j].start
					break
				}
			}
			out = append(out, statementSegment{unit: u, start: ms[i].start, end: end})
			i = j - 1
		}
	}
	return out
}

// requiredSpans 在 segments 之外，补上不被自身关键词切断的片段。规则要求写「智家定制收入-3%，其中国内-9%」时，
// 「国内」同时是其他规则的核对对象，按对象名切分会在「其中」之后断开，把写对的句子判为缺少国内与海外。
// 因此落在关键词之内的其他对象名不作为边界。没有这种情形时不补，片段与原来相同。
func (n statementNames) requiredSpans(units []*statementUnit, key string, keywords []string) []statementSegment {
	var out []statementSegment
	for _, u := range units {
		inside := func(m statementMention) bool {
			for _, k := range keywords {
				word := []rune(strings.ToLower(strings.TrimSpace(k)))
				for from := max(0, m.end-len(word)); len(word) > 0 && from <= m.start && from+len(word) <= len(u.lower); from++ {
					if string(u.lower[from:from+len(word)]) == string(word) {
						return true
					}
				}
			}
			return false
		}
		ms := n.mentions(u)
		for i, m := range ms {
			if m.key != key {
				continue
			}
			end, crossed := len(u.text), false
			for _, next := range ms[i+1:] {
				if next.key == key {
					continue
				}
				if !inside(next) {
					end = next.start
					break
				}
				crossed = true
			}
			if crossed {
				out = append(out, statementSegment{unit: u, start: m.start, end: end})
			}
		}
	}
	return out
}

// sentenceBounded cuts each segment at the first sentence end (。！？!?)
// after its object's last mention, so a following sentence that names no
// object is not read as part of the object's statement.
func (n statementNames) sentenceBounded(segs []statementSegment, key string) []statementSegment {
	out := make([]statementSegment, len(segs))
	for i, seg := range segs {
		text := seg.unit.text
		from := seg.start
		for _, m := range n.mentions(seg.unit) {
			if m.key == key && m.start >= seg.start && m.start < seg.end {
				from = m.start
			}
		}
		for p := from; p < seg.end && p < len(text); p++ {
			if r := text[p]; r == '。' || r == '！' || r == '？' || r == '!' || r == '?' {
				seg.end = p + 1
				break
			}
		}
		out[i] = seg
	}
	return out
}

// withLeadIns attaches to each segment the lead-in of the list its object is
// part of. In a table row it starts with the section heading (the table
// lists its rows' objects under it). Within the text it is
// the text from the sentence start up to the last colon (：or :)
// before the object, when no sentence end or semicolon lies between that
// colon and the object (so 「华东未达标：准时率90%；华南：…」 gives 华南 no
// lead-in) and the lead-in names no object itself (so 「华东：准时率90%，
// 华南…」 does not hand 华东's words to 华南). Chinese reports list objects
// that way (「流失客户：北辰医疗（…）、远航货运（…）」), and the keyword
// that says why they are listed is in the lead-in, not next to each name.
func (n statementNames) withLeadIns(segs []statementSegment) []statementSegment {
	stops := func(r rune) bool { return strings.ContainsRune("。！？!?；;\n", r) }
	out := make([]statementSegment, len(segs))
	for i, seg := range segs {
		out[i] = seg
		text := seg.unit.text
		colon := -1
		for p := seg.start - 1; p >= 0; p-- {
			if stops(text[p]) {
				break
			}
			if text[p] == '：' || text[p] == ':' {
				colon = p
				break
			}
		}
		// A table's heading says why each row's objects are listed.
		var heading []rune
		if seg.unit.table && strings.TrimSpace(seg.unit.heading) != "" {
			heading = []rune(seg.unit.heading + "：")
			out[i].lead = heading
		}
		if colon < 0 {
			continue
		}
		from := 0
		for p := colon - 1; p >= 0; p-- {
			if stops(text[p]) {
				from = p + 1
				break
			}
		}
		named := false
		for _, m := range n.mentions(seg.unit) {
			if m.start >= from && m.start < colon {
				named = true
				break
			}
		}
		if !named {
			out[i].lead = append(slices.Clone(heading), text[from:colon+1]...)
		}
	}
	return out
}

// normalizedText lower-cases and drops whitespace for keyword matching.
func normalizedText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, s)
}

// unitScale is the multiplier of a statement value's unit.
func unitScale(unit string) float64 {
	switch unit {
	case "万":
		return 1e4
	case "亿":
		return 1e8
	}
	return 1
}

// statementNumberMatches reports whether a displayed number shows the value:
// a number written with 万/亿 is compared in base units, a bare number in the
// value's own unit; both within the display precision.
func statementNumberMatches(n displayedNumber, v *big.Rat, unit string) bool {
	fv, _ := new(big.Rat).Abs(v).Float64()
	half := 0.5*math.Pow10(-n.decimals) + 1e-9*math.Max(1, n.value)
	if n.scale != 1 {
		return math.Abs(n.value*n.scale-fv*unitScale(unit)) <= half*n.scale
	}
	return math.Abs(n.value-fv) <= half
}

// numberSign returns -1, +1 or 0 (no sign written) for a displayed number.
func numberSign(text []rune, start int) int {
	if start == 0 {
		return 0
	}
	switch text[start-1] {
	case '-', '−', '－':
		return -1
	case '+', '＋':
		return 1
	}
	return 0
}

// formatExpected renders an expected value for feedback.
func formatExpected(v *big.Rat, unit string) string {
	s := v.FloatString(2)
	s = strings.TrimSuffix(strings.TrimRight(s, "0"), ".")
	if unit == "%" {
		return s + "%"
	}
	return s + unit
}

// statementTarget is one statement applied to one object.
type statementTarget struct {
	card string
	a    engine.StatementAssertion
	// obj is the statement's object, kept to locate it in the datasets of
	// values that take their figure from another dataset.
	obj  engine.StatementObject
	name string
	key  string
	row  body
	// rows are the object's rows (several for a multi-row object), used to
	// find it in another dataset by the keys they share.
	rows    []body
	holds   bool
	result  *assertionResult
	dataset conclusionDatasetInput
}

// checkConclusionStatements evaluates every statement, order and presence
// assertion of the cards against the conclusion. It returns, per logic card,
// the results worth showing (passed, failed and unchecked) and the failures
// and warnings to add to the verification report.
func checkConclusionStatements(cards []logicCardRef, sc *statementScope, report *topicConclusionReport) (map[string][]assertionResult, []verificationIssue, []verificationIssue) {
	results := map[string][]assertionResult{}
	var failures, warnings []verificationIssue
	units := conclusionStatementUnits(report)
	names := statementNames{}

	record := func(card string, res assertionResult) {
		results[card] = append(results[card], res)
		msg := fmt.Sprintf("规则 %s 表述断言 %s「%s」", card, res.ID, res.Description)
		if res.Object != "" {
			msg += "（对象「" + res.Object + "」）"
		}
		switch res.Status {
		case assertionFailed:
			code := statementFailedCode
			if strings.HasPrefix(res.Detail, "缺少上下文") {
				code = statementContextCode
			}
			failures = append(failures, verificationIssue{Code: code, RuleRef: card, Dataset: res.Dataset, Assertion: res.ID, Message: msg + "未通过：" + res.Detail})
		case assertionUnchecked:
			warnings = append(warnings, verificationIssue{Code: statementUncheckCode, RuleRef: card, Dataset: res.Dataset, Assertion: res.ID, Message: msg + "无法检查：" + res.Detail})
		}
	}
	base := func(card logicCardRef, a engine.StatementAssertion, object string) assertionResult {
		return assertionResult{ID: a.ID, Kind: a.Kind, Description: a.Description, Source: card.StatementSource, Dataset: a.DatasetID, Object: object}
	}
	fail := func(res assertionResult, err error) assertionResult {
		res.Status = assertionFailed
		var missing errMissingContext
		if errors.As(err, &missing) {
			res.Detail = err.Error() + "：" + sc.contextHelp(missing.name)
		} else {
			res.Detail = err.Error()
		}
		return res
	}

	// Pass 1: resolve every object and register its names, so segments split
	// on every object any rule talks about.
	var targets []*statementTarget
	type located struct {
		card logicCardRef
		a    engine.StatementAssertion
		obj  engine.StatementObject
		name string
		key  string
		all  []string // name and aliases, registered once objects are final
		rows []body
		// grouped marks an object that spans all of rows (a region over its
		// stores' rows): it is evaluated on groupedRow(rows).
		grouped bool
		err     error
		input   conclusionDatasetInput
	}
	var objects []located
	for _, card := range cards {
		for _, a := range card.Statements {
			rawIn, ok := sc.inputs[a.DatasetID]
			scopedIn, _ := sc.cardScopedInput(card, a.DatasetID)
			for _, o := range a.Objects {
				name, all, err := sc.objectNames(o)
				l := located{card: card, a: a, obj: o, name: orText(name, o.Name), input: scopedIn}
				if err != nil {
					l.err = err
					objects = append(objects, l)
					continue
				}
				l.key, l.all = strings.ToLower(name), all
				if !ok {
					l.err = fmt.Errorf("数据集 %s 未纳入本次分析", a.DatasetID)
				} else {
					l.rows, l.err = sc.locate(scopedIn, o.Conditions)
					if l.err == nil && len(l.rows) == 0 && !strings.Contains(o.Name, "{") && len(scopedIn.Rows) != len(rawIn.Rows) {
						if fallbackRows, ferr := sc.locate(rawIn, o.Conditions); ferr == nil && len(fallbackRows) > 0 {
							l.input, l.rows = rawIn, fallbackRows
						}
					}
				}
				objects = append(objects, l)
			}
		}
	}

	// An object whose locator matches several rows (e.g. every row under the
	// industry code of a hierarchy table) is narrowed with the locator the
	// same object has in another statement, when its fields exist here (a
	// code or name column shared by the tables). Locators that pin one row
	// are tried first; one that finds no row (the object has no data this
	// period, like Kwikot outside 热水器) may narrow it to none.
	for i := range objects {
		l := &objects[i]
		if l.err != nil || len(l.rows) < 2 {
			continue
		}
	siblings:
		for _, want := range []int{1, 0} {
			for _, o := range objects {
				if o.err != nil || len(o.rows) != want || o.key != l.key || o.card.ID == l.card.ID && o.a.ID == l.a.ID {
					continue
				}
				conds := slices.Clone(l.obj.Conditions)
				for _, c := range o.obj.Conditions {
					if hasStatementField(l.input, c.Field) {
						conds = append(conds, c)
					}
				}
				if len(conds) == len(l.obj.Conditions) {
					continue
				}
				if rows, err := sc.locate(l.input, conds); err == nil && len(rows) <= 1 {
					l.rows = rows
					break siblings
				}
			}
		}
	}

	// An object of a per-object statement that still matches several rows
	// stands for each of them (「{LINENAME}」 over every production line,
	// 「分行」 over every branch row): it becomes one object per row, named
	// from the row. Order and presence lists keep their objects as written.
	// 名称写成 {字段} 时，只匹配到一行也要代入该行的名称，否则会要求结论写出「{entityName}」这几个字。
	allText := strings.ToLower(unitsText(units))
	expanded := make([]located, 0, len(objects))
	for _, l := range objects {
		if l.err != nil || l.a.Kind != engine.StatementKind || len(l.rows) == 0 || len(l.rows) == 1 && !rowFieldPattern.MatchString(l.name) {
			expanded = append(expanded, l)
			continue
		}
		// The object's own name on every row (「华东」 in REGION on each of
		// the region's rows) means one object spanning all of them.
		if objectSpansRows(l.input, l.all, l.rows) {
			l.grouped = true
			if !sc.sameOutcome(l.input, l.a, l.rows) {
				l.err = multiRowError(l.name, len(l.rows))
			}
			expanded = append(expanded, l)
			continue
		}
		rowNames := rowObjectNames(l.input, l.name, l.rows, allText)
		if rowNames == nil {
			expanded = append(expanded, l)
			continue
		}
		// Rows sharing a name (a store on each of its category rows) are one
		// object spanning them: its fields outside aggregates must be the
		// same on each row, totals come from sum()/avg()/… over its rows.
		var order []string
		groups := map[string][]body{}
		display := map[string]string{}
		for i, row := range l.rows {
			key := strings.ToLower(rowNames[i])
			if _, ok := groups[key]; !ok {
				order = append(order, key)
				display[key] = rowNames[i]
			}
			groups[key] = append(groups[key], row)
		}
		for _, key := range order {
			e := l
			e.rows, e.name, e.key, e.all, e.grouped = groups[key], display[key], key, []string{display[key]}, true
			if rows := groups[key]; len(rows) > 1 && !sc.sameOutcome(l.input, l.a, rows) {
				e.err = multiRowError(display[key], len(rows))
			}
			expanded = append(expanded, e)
		}
	}
	objects = expanded
	for _, l := range objects {
		if l.all != nil {
			names.add(l.key, l.all)
		}
	}

	// A statement none of whose objects locates any row, in a dataset that
	// has rows, most likely has a wrong locator (e.g. a code compared with a
	// name field). Skipping it silently would pass it, so warn instead.
	type stKey struct{ card, id string }
	found, seen := map[stKey]bool{}, map[stKey]bool{}
	for _, l := range objects {
		k := stKey{l.card.ID, l.a.ID}
		seen[k] = true
		if l.err != nil || len(l.rows) > 0 || len(l.input.Rows) == 0 {
			found[k] = true
		}
	}
	// Objects the card's order/presence roster lists and that roster found
	// others of are known to be absent this period (Kwikot outside 热水器):
	// a statement only about them has nothing to check, not a bad locator.
	rosterAbsent := map[string]bool{}
	for _, l := range objects {
		if l.a.Kind == engine.StatementKind || l.err != nil || len(l.rows) > 0 || !found[stKey{l.card.ID, l.a.ID}] {
			continue
		}
		rosterAbsent[l.card.ID+"|"+l.key] = true
	}
	onlyRosterAbsent := func(card logicCardRef, a engine.StatementAssertion) bool {
		for _, l := range objects {
			if l.card.ID == card.ID && l.a.ID == a.ID && !rosterAbsent[card.ID+"|"+l.key] {
				return false
			}
		}
		return true
	}
	for _, card := range cards {
		for _, a := range card.Statements {
			if k := (stKey{card.ID, a.ID}); seen[k] && !found[k] && !onlyRosterAbsent(card, a) {
				res := base(card, a, "")
				res.Status = assertionUnchecked
				res.Detail = locatorMissed + "（" + describeLocators(a) + "），可能是润色生成的定位条件与数据不符，请核对后重新润色规则"
				record(card.ID, res)
			}
		}
	}

	// The objects each statement located, for rank_desc / rank_asc.
	peers := map[stKey][][]body{}
	for _, l := range objects {
		if l.a.Kind == engine.StatementKind && l.err == nil && len(l.rows) > 0 {
			k := stKey{l.card.ID, l.a.ID}
			peers[k] = append(peers[k], l.rows)
		}
	}

	// Pass 2: statements — decide the branch per object, then check.
	for _, l := range objects {
		if l.a.Kind != engine.StatementKind {
			continue
		}
		res := base(l.card, l.a, l.name)
		switch {
		case l.err != nil:
			r := fail(res, l.err)
			if !errors.As(l.err, new(errMissingContext)) {
				r.Status, r.Detail = assertionUnchecked, "无法定位对象："+l.err.Error()
			}
			record(l.card.ID, r)
			continue
		case len(l.rows) == 0:
			continue // the object has no row this period: nothing to say
		case len(l.rows) > 1 && !l.grouped:
			res.Status, res.Detail = assertionUnchecked, fmt.Sprintf("对象条件定位到 %d 行，无法确定对象行", len(l.rows))
			record(l.card.ID, res)
			continue
		}
		exprs := []string{l.a.When}
		for _, v := range l.a.Values {
			if v.DatasetID == "" || v.DatasetID == l.input.ID {
				exprs = append(exprs, v.Expr)
			}
		}
		rows, err := sc.withLinkedFields(l.input, l.obj, l.rows, exprs...)
		if err != nil {
			res.Status, res.Detail = assertionUnchecked, "无法取对象在其他数据集中的数值："+err.Error()
			record(l.card.ID, res)
			continue
		}
		t := &statementTarget{card: l.card.ID, a: l.a, obj: l.obj, name: l.name, key: l.key, row: withPeers(withAllRows(groupedRow(rows), l.input.Rows), peers[stKey{l.card.ID, l.a.ID}]), rows: rows, dataset: l.input, holds: true}
		if l.a.When != "" {
			node, err := sc.compileExpr(l.input, l.a.When)
			if err != nil {
				r := fail(res, err)
				if !errors.As(err, new(errMissingContext)) {
					r.Status, r.Detail = assertionUnchecked, "判定条件无法计算："+err.Error()
				}
				record(l.card.ID, r)
				continue
			}
			t.holds = mcpExprHolds(node.eval(t.row))
		}
		t.result = &res
		targets = append(targets, t)
	}
	// Exclusive groups: per card, group and object only the applicable
	// statement with the smallest priority stays applicable.
	type groupKey struct{ card, group, key string }
	chosen := map[groupKey]*statementTarget{}
	for _, t := range targets {
		if t.a.Group == "" || !t.holds {
			continue
		}
		k := groupKey{t.card, t.a.Group, t.key}
		if c := chosen[k]; c == nil || t.a.Priority < c.a.Priority {
			chosen[k] = t
		}
	}
	required := map[string][]string{}
	for _, t := range targets {
		if t.a.Group != "" && t.holds && chosen[groupKey{t.card, t.a.Group, t.key}] != t {
			t.holds = false
		}
		if t.holds && t.a.Expect != engine.StatementAbsent {
			required[t.key] = append(required[t.key], t.a.Keywords...)
		}
	}
	for _, t := range targets {
		if !t.holds {
			continue
		}
		res := *t.result
		if t.a.Expect == engine.StatementAbsent {
			// What must not be said is looked for in the object's own
			// sentences: the next sentence of the same line may already be
			// about other objects without naming them (「…处于达标区间。
			// 未达标门店集中在华东」).
			res = checkAbsent(res, t, names.withLeadIns(names.sentenceBounded(names.segments(units, t.key), t.key)), required[t.key])
		} else {
			res = checkPresent(res, t, targets, sc, names.withLeadIns(append(names.segments(units, t.key), names.requiredSpans(units, t.key, t.a.Keywords)...)))
		}
		record(t.card, res)
	}

	// Pass 3: order and presence.
	done := map[string]bool{}
	for _, l := range objects {
		if l.a.Kind == engine.StatementKind || done[l.card.ID+"|"+l.a.ID] {
			continue
		}
		done[l.card.ID+"|"+l.a.ID] = true
		var present, absent []located
		var ctxErr error
		for _, o := range objects {
			if o.card.ID != l.card.ID || o.a.ID != l.a.ID {
				continue
			}
			switch {
			case o.err != nil:
				ctxErr = o.err
			case len(o.rows) > 0 || sc.locatedElsewhere(o.input.ID, o.obj.Conditions):
				// A roster can span datasets (domestic in one, the overseas
				// subsidiaries in another): an object found in any dataset of
				// the analysis exists this period.
				present = append(present, o)
			default:
				absent = append(absent, o)
			}
		}
		res := base(l.card, l.a, "")
		if ctxErr != nil {
			r := fail(res, ctxErr)
			if !errors.As(ctxErr, new(errMissingContext)) {
				r.Status, r.Detail = assertionUnchecked, "无法定位对象："+ctxErr.Error()
			}
			record(l.card.ID, r)
			continue
		}
		// Objects the rule lists but the period has no data for must not be
		// given figures (e.g. a Ferroli row outside 热水器). Both order and
		// presence list the rule's full roster, so both check this.
		var phantom []string
		for _, o := range absent {
			for _, seg := range names.segments(units, o.key) {
				if len(extractNumbers(string(seg.text()), true)) > 0 {
					phantom = append(phantom, fmt.Sprintf("本期数据中没有「%s」，结论却给出了它的数值：「%s」", o.name, seg.excerpt()))
					break
				}
			}
		}
		if l.a.Kind == engine.StatementOrder {
			r := checkOrder(res, present, func(o located) string { return o.key }, func(o located) string { return o.name }, names, units)
			if len(phantom) > 0 {
				r.Status = assertionFailed
				if r.Detail != "" && !strings.HasPrefix(r.Detail, "检查了") {
					phantom = append([]string{r.Detail}, phantom...)
				}
				r.Detail = strings.Join(phantom, "；")
			}
			record(l.card.ID, r)
			continue
		}
		problems := phantom
		for _, o := range present {
			if len(names.segments(units, o.key)) == 0 {
				problems = append(problems, "结论没有提到「"+o.name+"」")
			}
		}
		if len(problems) > 0 {
			res.Status, res.Detail = assertionFailed, strings.Join(problems, "；")
		} else {
			res.Status = assertionPassed
			res.Detail = fmt.Sprintf("%d 个有数据的对象均已提及", len(present))
		}
		record(l.card.ID, res)
	}
	failures = append(failures, checkRuleWording(units)...)
	failures = append(failures, checkTextComparisons(units)...)
	return results, failures, warnings
}

// orText returns a unless it is empty.
func orText(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// checkPresent requires one segment of the object that has every keyword,
// every figure (with sign and red where required) and no forbidden word.
// peers 是全部表述断言，用于区分同一对象上并列的其他判定（见 statement_parallel.go）。
func checkPresent(res assertionResult, t *statementTarget, peers []*statementTarget, sc *statementScope, segs []statementSegment) assertionResult {
	if len(segs) == 0 {
		res.Status, res.Detail = assertionFailed, "结论没有提到「"+t.name+"」"
		return res
	}
	type expected struct {
		v     *big.Rat
		value engine.StatementValue
		// scaled 是漏乘 100 的比率按百分数计的数值，见 unscaledRatio；其他情形为 nil。
		scaled *big.Rat
	}
	var values []expected
	for _, v := range t.a.Values {
		// A value from another dataset is computed on the object's row there.
		in, row := t.dataset, t.row
		if v.DatasetID != "" && v.DatasetID != t.dataset.ID {
			other, ok := sc.inputs[v.DatasetID]
			if !ok {
				res.Status, res.Detail = assertionUnchecked, fmt.Sprintf("数值「%s」的数据集 %s 未纳入本次分析", orText(v.Label, v.Expr), v.DatasetID)
				return res
			}
			rows, err := sc.locate(other, t.obj.Conditions)
			if err == nil && len(rows) != 1 && len(t.rows) > 0 {
				// A per-row or multi-row object: its rows there by shared keys.
				if linked, lerr := sc.linkedRows(t.dataset, t.rows, other, t.obj.Conditions); lerr == nil && len(linked) > 0 {
					rows = []body{withAllRows(groupedRow(linked), other.Rows)}
				}
			}
			if err != nil || len(rows) != 1 {
				detail := fmt.Sprintf("在数据集 %s 中定位到 %d 行", v.DatasetID, len(rows))
				if err != nil {
					detail = err.Error()
				}
				res.Status, res.Detail = assertionUnchecked, "数值「"+orText(v.Label, v.Expr)+"」无法取对象行："+detail
				return res
			}
			in, row = other, withAllRows(rows[0], other.Rows)
		}
		node, err := sc.compileExpr(in, v.Expr)
		if err != nil {
			res.Status, res.Detail = assertionUnchecked, "数值表达式无法计算："+err.Error()
			return res
		}
		r, ok := node.eval(row)
		if !ok {
			res.Status, res.Detail = assertionUnchecked, "数值「"+orText(v.Label, v.Expr)+"」在对象行上为空"
			return res
		}
		values = append(values, expected{r, v, sc.unscaledRatio(in, row, v)})
	}
	bestScore, bestDetail := -1, ""
	for _, seg := range segs {
		text := seg.text()
		norm := normalizedText(string(text))
		withLead := normalizedText(seg.keywordText())
		var problems []string
		score := 0
		for _, k := range t.a.Keywords {
			// 早先整理的规则可能留有只剩空括号的关键词，不要求写出。
			if k = engine.WithoutEmptyBrackets(k); k == "" {
				continue
			}
			if strings.Contains(withLead, normalizedText(k)) {
				score++
			} else {
				problems = append(problems, "缺少「"+k+"」")
			}
		}
		problems = append(problems, forbiddenProblems(t, peers, sc, norm, withLead)...)
		numbers := extractStatementNumbers(string(text))
		for _, e := range values {
			found, signOK, redOK := false, false, false
			for _, n := range numbers {
				if !statementNumberMatches(n, e.v, e.value.Unit) && (e.scaled == nil || !statementNumberMatches(n, e.scaled, e.value.Unit)) {
					continue
				}
				found = true
				sign := numberSign(seg.unit.text, seg.start+n.start)
				s := e.v.Sign()
				if e.scaled != nil {
					s = e.scaled.Sign()
				}
				ok := !e.value.Signed || s == 0 || sign == s
				red := !e.value.Red || slices.Contains(seg.unit.red[seg.start+n.start:seg.start+n.end], true)
				if ok && red {
					signOK, redOK = true, true
					break
				}
				signOK, redOK = signOK || ok, redOK || red
			}
			label := orText(e.value.Label, "数值")
			want := formatExpected(e.v, e.value.Unit)
			if e.scaled != nil && e.v.Sign() == 0 {
				want = formatExpected(e.scaled, e.value.Unit)
			}
			switch {
			case !found:
				problems = append(problems, fmt.Sprintf("%s应为 %s，未找到", label, want))
			case !signOK:
				problems = append(problems, fmt.Sprintf("%s %s 须带正负号（正数写「+」）", label, want))
			case !redOK:
				problems = append(problems, fmt.Sprintf("%s %s 须用红色字体", label, want))
			default:
				score++
			}
		}
		if len(problems) == 0 {
			res.Status, res.Detail = assertionPassed, "「"+seg.excerpt()+"」"
			return res
		}
		if score > bestScore {
			bestScore, bestDetail = score, strings.Join(problems, "；")+"（最接近的表述：「"+seg.excerpt()+"」）"
		}
	}
	res.Status, res.Detail = assertionFailed, bestDetail
	return res
}

var (
	// outerRound 匹配整个算式外层的取整，取出其中未取整的部分。
	outerRound = regexp.MustCompile(`^\s*round\((.*),\s*\d+\s*\)\s*$`)
	// percentScaled 匹配已按百分数计算的写法。
	percentScaled = regexp.MustCompile(`100|\bpct\(|\bgrowth\(`)
)

// unscaledRatio 处理单位为 % 而算式漏乘 100 的数值：源数据的 -0.0544 表示 -5.44%，核对式写成 round(abs({同比}), 0) 会得到 0，
// 据此退回会迫使结论把正确的「5%」改成「0%」。返回乘 100 后的数值，供与原值一并核对；算式已换算，或取整前的绝对值不小于 1
// （数据本身就以百分数存放）时返回 nil。
func (sc *statementScope) unscaledRatio(in conclusionDatasetInput, row body, value engine.StatementValue) *big.Rat {
	if value.Unit != "%" || percentScaled.MatchString(value.Expr) {
		return nil
	}
	expr := value.Expr
	if m := outerRound.FindStringSubmatch(expr); m != nil {
		expr = m[1]
	}
	node, err := sc.compileExpr(in, expr)
	if err != nil {
		return nil
	}
	v, ok := node.eval(row)
	if !ok || v.Sign() == 0 || new(big.Rat).Abs(v).Cmp(big.NewRat(1, 1)) >= 0 {
		return nil
	}
	return new(big.Rat).Mul(v, big.NewRat(100, 1))
}

// checkAbsent fails when any segment of the object has any of the keywords.
//
// required lists the wording other applicable branches require of the same
// object (e.g. 「当月亏损」 from the display rule); it is masked first, so a
// broad forbidden word such as 「亏损」 does not contradict another rule.
func checkAbsent(res assertionResult, t *statementTarget, segs []statementSegment, required []string) assertionResult {
	for _, seg := range segs {
		norm := normalizedText(seg.keywordText())
		for _, r := range required {
			if r = normalizedText(r); r != "" {
				norm = strings.ReplaceAll(norm, r, "\x00")
			}
		}
		for _, k := range t.a.Keywords {
			if strings.Contains(norm, normalizedText(k)) {
				res.Status = assertionFailed
				res.Detail = fmt.Sprintf("按数据本分支不应输出，但结论写了「%s」：「%s」", k, seg.excerpt())
				return res
			}
		}
	}
	res.Status, res.Detail = assertionPassed, "未输出"
	return res
}

// checkOrder requires, within each section, that units whose subject is one
// of the listed objects follow the listed order.
func checkOrder[T any](res assertionResult, present []T, keyOf, nameOf func(T) string, names statementNames, units []*statementUnit) assertionResult {
	rank := map[string]int{}
	label := map[string]string{}
	for i, o := range present {
		rank[keyOf(o)] = i
		label[keyOf(o)] = nameOf(o)
	}
	checked := 0
	for i := 0; i < len(units); {
		section := units[i].section
		last, lastKey := -1, ""
		for ; i < len(units) && units[i].section == section; i++ {
			u := units[i]
			ms := names.mentions(u)
			if len(ms) == 0 || ms[0].start >= u.lead {
				continue
			}
			r, ok := rank[ms[0].key]
			if !ok || ms[0].key == lastKey || mentionsSeveral(ms) {
				// A sentence naming several objects (「整体看，收入端仅国内落后，
				// 利润端则是 FPA、CANDY…」) is a summary, not an object's row.
				continue
			}
			checked++
			if r < last {
				res.Status = assertionFailed
				res.Detail = fmt.Sprintf("%s中「%s」排在「%s」之后（「%s」），应按 %s 的顺序", sectionName(u.heading, u.place), label[ms[0].key], label[lastKey], clipRunes(string(u.text), 40), orderList(present, nameOf))
				return res
			}
			last, lastKey = r, ms[0].key
		}
	}
	res.Status, res.Detail = assertionPassed, fmt.Sprintf("检查了 %d 处对象行", checked)
	return res
}

// mentionsSeveral reports whether mentions name more than one object.
func mentionsSeveral(ms []statementMention) bool {
	for _, m := range ms[1:] {
		if m.key != ms[0].key {
			return true
		}
	}
	return false
}

// clipRunes shortens s to at most n runes, marking a cut with "…".
func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// hasStatementField reports whether a dataset has a column with this field.
func hasStatementField(in conclusionDatasetInput, field string) bool {
	return slices.ContainsFunc(in.Columns, func(c engine.Column) bool { return c.Field == field })
}

// ruleWordingPattern matches rule-internal wording that a conclusion must
// not contain: the rule's 「不输出…文案」 means writing nothing about the
// object, not saying that nothing is output.
var ruleWordingPattern = regexp.MustCompile(`(不|按[^，。；]{0,12})输出[^，。；]{0,8}(文案|提示)|不(作|予)提示|^无(需)?提示$|不输出(本规则|相关|任何)?(内容|结论)`)

// checkRuleWording rejects conclusion sentences that repeat rule-internal
// wording, one issue per sentence.
func checkRuleWording(units []*statementUnit) []verificationIssue {
	var out []verificationIssue
	for _, u := range units {
		if m := ruleWordingPattern.FindString(string(u.text)); m != "" {
			out = append(out, verificationIssue{Code: ruleWordingCode, Message: fmt.Sprintf(
				"结论中出现了规则内部表述「%s」：「%s」。规则写「不输出」的对象应直接不写这部分内容，请删除这类说明，不要告诉读者某段文案未输出", m, clipRunes(string(u.text), 60))})
		}
	}
	return out
}

// orderList joins object names with arrows.
func orderList[T any](objects []T, nameOf func(T) string) string {
	parts := make([]string, len(objects))
	for i, o := range objects {
		parts[i] = nameOf(o)
	}
	return strings.Join(parts, " → ")
}

// addStatementResults merges statement results into the verification report
// and recomputes its status.
func (r *verificationReport) addStatementResults(results map[string][]assertionResult, failures, warnings []verificationIssue) {
	for i := range r.Rules {
		r.Rules[i].Statements = append(r.Rules[i].Statements, results[r.Rules[i].RuleRef]...)
	}
	summarizeCoverage(r)
	for _, f := range failures {
		r.fail(f.Code, f.RuleRef, f.Dataset, f.Assertion, f.Message)
	}
	for _, w := range warnings {
		r.warn(w.Code, w.RuleRef, w.Dataset, w.Assertion, w.Message)
	}
	switch {
	case len(r.Failures) > 0:
		r.Status = verificationFailed
	case len(r.Warnings) > 0:
		r.Status = verificationWarnings
	default:
		r.Status = verificationPassed
	}
}

// locatorMissed 是表述断言的定位条件一个对象也没有找到时的说明，重新润色据此识别（见 polish_evidence.go）。
const locatorMissed = "定位条件在本期数据中没有找到任何对象"

// describeLocators summarises a statement's object conditions for feedback.
func describeLocators(a engine.StatementAssertion) string {
	parts := make([]string, 0, 2)
	for _, o := range a.Objects {
		for _, c := range o.Conditions {
			parts = append(parts, fmt.Sprintf("%s %s %v", c.Field, c.Op, c.Value))
		}
		if len(parts) >= 2 {
			break
		}
	}
	return strings.Join(parts, "；")
}
