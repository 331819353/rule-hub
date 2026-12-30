package platform

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"rulehub/internal/engine"
)

// mcpExprMaxLength bounds a derive expression so a single step cannot carry
// an arbitrarily large program.
const mcpExprMaxLength = 1000

// 模型常会原样重交被拒的表达式，因此这两类错误须附上改法。具体改法取决于表达式用在哪里，由调用方按错误类型补充。
var (
	// errExprTooLong 表示表达式超过 mcpExprMaxLength。
	errExprTooLong = errors.New("expr exceeds the length limit")
	// errExprText 表示在需要数值的位置写了文字。
	errExprText = errors.New("quoted text can only be compared with a field by == or !=")
)

// exprRewriteHint 为加工步骤中的表达式错误补充可执行的改法，其他错误原样返回。
// condition 为 true 时表达式是筛选或分类条件，否则是 derive 的取值。
func exprRewriteHint(err error, condition bool) error {
	switch {
	case errors.Is(err, errExprTooLong) && condition:
		return fmt.Errorf("%w。原样重交仍会被拒绝，请改写：把条件拆成 conditions / when 中的多项，用 match 指明全部满足或任一满足；重复的计算先用 derive 步骤写成中间字段，再用 {中间字段} 引用", err)
	case errors.Is(err, errExprTooLong):
		return fmt.Errorf("%w。原样重交仍会被拒绝，请改写：拆成多个 derive 步骤，前面的步骤各写出一个中间字段，后面的步骤用 {中间字段} 引用；按条件分类或打标签时改用 cases + default，不要嵌套 if；对多列求和或逐月取值时先用 aggregate、window 或 compare_period", err)
	case errors.Is(err, errExprText) && !condition:
		return fmt.Errorf("%w。expr 只能算出数值，不能输出或拼接文字。要按条件得到文字时去掉 expr，改用 cases + default，例如 {\"op\":\"derive\",\"field\":\"评级\",\"cases\":[{\"when\":[{\"expr\":\"{达成率} >= 100\"}],\"value\":\"达成\"}],\"default\":\"未达成\"}", err)
	}
	return err
}

// mcpExprNode is one node of a compiled derive expression. Expressions are a
// small arithmetic language evaluated exactly with big.Rat, so derived values
// never depend on model arithmetic:
//
//	{字段}                    field reference (field name, label or id)
//	12.5                      numeric literal
//	+ - * / ( )               arithmetic with the usual precedence
//	round(x[, n])             round half away from zero to n decimals (default 0)
//	abs(x)                    absolute value
//	pct(a, b)                 a / b * 100 (share of a in b, in percent)
//	growth(a, b)              (a - b) / |b| * 100 (change of a over base b, in percent)
//	min(a, …) / max(a, …)     smallest / largest of the arguments
//	range_min(i, j, a1, …, an) smallest of a_i … a_j (1-based, inclusive),
//	range_max(i, j, a1, …, an) largest: e.g. the months before the current one
//	pick(i, a1, …, an)        the i-th value (1-based), e.g. the current month's column
//	if(cond, a, b)            a when cond holds, else b
//	> >= < <= == !=           comparisons, giving 1 (true) or 0 (false)
//	and  or  not              logic over comparisons
//	days_between(a, b)        (b - a) in days, fractional, from dates/timestamps
//	hours_between(a, b)       (b - a) in hours, fractional
//
// Any null operand (empty cell, unparsable number, division by zero) makes the
// whole expression null rather than inventing a value; a null comparison is
// null too, and conditions treat null as "does not hold". and/or treat a null
// operand as false, so "a or b" holds when either side holds.
type mcpExprNode interface {
	eval(row body) (*big.Rat, bool)
}

// mcpExprNumber is a numeric literal; text keeps how it was written so the
// compute tool can check it against the number ledger at its own precision.
type mcpExprNumber struct {
	value *big.Rat
	text  string
}

func (n mcpExprNumber) eval(body) (*big.Rat, bool) { return n.value, true }

type mcpExprField struct{ field string }

func (n mcpExprField) eval(row body) (*big.Rat, bool) {
	v := row[n.field]
	if isMCPNull(v) {
		return nil, false
	}
	return parseMCPRat(v)
}

// mcpExprString is a quoted text literal. It has no numeric value; it is only
// meaningful compared with a field by == or != (mcpExprTextCompare), e.g.
// {首亏判定} == "年内首次亏损" against a category a derive step produced.
type mcpExprString struct{ text string }

func (mcpExprString) eval(body) (*big.Rat, bool) { return nil, false }

// rejectText refuses quoted text where a number is needed (arithmetic,
// logic, function arguments): text only works in an == / != comparison.
func rejectText(nodes ...mcpExprNode) error {
	for _, n := range nodes {
		if _, ok := n.(mcpExprString); ok {
			return errExprText
		}
	}
	return nil
}

// mcpExprTextCompare compares a field's text with a literal; a null field
// makes the comparison null (false in conditions), like numeric comparisons.
type mcpExprTextCompare struct {
	equal bool
	field string
	text  string
}

func (n mcpExprTextCompare) eval(row body) (*big.Rat, bool) {
	v := row[n.field]
	if isMCPNull(v) {
		return nil, false
	}
	same := strings.TrimSpace(fmt.Sprint(v)) == n.text
	return mcpExprTruth(same == n.equal), true
}

type mcpExprNegate struct{ inner mcpExprNode }

func (n mcpExprNegate) eval(row body) (*big.Rat, bool) {
	v, ok := n.inner.eval(row)
	if !ok {
		return nil, false
	}
	return new(big.Rat).Neg(v), true
}

type mcpExprBinary struct {
	op          byte
	left, right mcpExprNode
}

func (n mcpExprBinary) eval(row body) (*big.Rat, bool) {
	l, ok := n.left.eval(row)
	if !ok {
		return nil, false
	}
	r, ok := n.right.eval(row)
	if !ok {
		return nil, false
	}
	switch n.op {
	case '+':
		return new(big.Rat).Add(l, r), true
	case '-':
		return new(big.Rat).Sub(l, r), true
	case '*':
		return new(big.Rat).Mul(l, r), true
	case '/':
		if r.Sign() == 0 {
			return nil, false
		}
		return new(big.Rat).Quo(l, r), true
	}
	return nil, false
}

// Truth values of comparisons and logic.
var (
	mcpExprTrue  = big.NewRat(1, 1)
	mcpExprFalse = new(big.Rat)
)

// mcpExprTruth converts a boolean into the expression's numeric truth value.
func mcpExprTruth(b bool) *big.Rat {
	if b {
		return mcpExprTrue
	}
	return mcpExprFalse
}

// mcpExprHolds reports whether a value is a non-null, non-zero truth value.
func mcpExprHolds(v *big.Rat, ok bool) bool { return ok && v.Sign() != 0 }

// mcpExprCompare compares two numbers exactly.
type mcpExprCompare struct {
	op          string
	left, right mcpExprNode
}

func (n mcpExprCompare) eval(row body) (*big.Rat, bool) {
	l, ok := n.left.eval(row)
	r, ok2 := n.right.eval(row)
	if !ok || !ok2 {
		// Two timestamp fields (妥投时间 <= 承诺时间) compare by instant.
		var lt, rt bool
		l, lt = timeOperand(n.left, row)
		r, rt = timeOperand(n.right, row)
		if !lt || !rt {
			return nil, false
		}
	}
	c := l.Cmp(r)
	switch n.op {
	case ">":
		return mcpExprTruth(c > 0), true
	case ">=":
		return mcpExprTruth(c >= 0), true
	case "<":
		return mcpExprTruth(c < 0), true
	case "<=":
		return mcpExprTruth(c <= 0), true
	case "==":
		return mcpExprTruth(c == 0), true
	case "!=":
		return mcpExprTruth(c != 0), true
	}
	return nil, false
}

// mcpExprLogic is "and" / "or"; a null operand counts as false.
type mcpExprLogic struct {
	or          bool
	left, right mcpExprNode
}

func (n mcpExprLogic) eval(row body) (*big.Rat, bool) {
	l := mcpExprHolds(n.left.eval(row))
	if n.or && l {
		return mcpExprTrue, true
	}
	if !n.or && !l {
		return mcpExprFalse, true
	}
	return mcpExprTruth(mcpExprHolds(n.right.eval(row))), true
}

// mcpExprNot negates a truth value; null stays null.
type mcpExprNot struct{ inner mcpExprNode }

func (n mcpExprNot) eval(row body) (*big.Rat, bool) {
	v, ok := n.inner.eval(row)
	if !ok {
		return nil, false
	}
	return mcpExprTruth(v.Sign() == 0), true
}

// mcpExprCall evaluates one whitelisted function.
// mcpExprNull is the literal null: an empty value, like a missing field or a
// division by zero.
type mcpExprNull struct{}

func (mcpExprNull) eval(body) (*big.Rat, bool) { return nil, false }

type mcpExprCall struct {
	name string
	args []mcpExprNode
	// fields holds the raw field names for the date functions, whose operands
	// are timestamps rather than numbers.
	fields []string
}

func (n mcpExprCall) eval(row body) (*big.Rat, bool) {
	switch n.name {
	case "abs":
		v, ok := n.args[0].eval(row)
		if !ok {
			return nil, false
		}
		return new(big.Rat).Abs(v), true
	case "round":
		v, ok := n.args[0].eval(row)
		if !ok {
			return nil, false
		}
		places := int64(0)
		if len(n.args) == 2 {
			p, ok := n.args[1].eval(row)
			if !ok || !p.IsInt() {
				return nil, false
			}
			places = p.Num().Int64()
		}
		return roundRat(v, places), true
	case "min", "max":
		return extremeRat(n.name == "max", n.args, row)
	case "range_min", "range_max":
		from, ok := n.args[0].eval(row)
		if !ok || !from.IsInt() {
			return nil, false
		}
		to, ok := n.args[1].eval(row)
		if !ok || !to.IsInt() {
			return nil, false
		}
		values := n.args[2:]
		i, j := from.Num().Int64(), to.Num().Int64()
		// An empty or out-of-bounds range has no extreme value.
		if i < 1 || j > int64(len(values)) || i > j {
			return nil, false
		}
		return extremeRat(n.name == "range_max", values[i-1:j], row)
	case "pick":
		i, ok := n.args[0].eval(row)
		if !ok || !i.IsInt() || i.Sign() <= 0 || i.Num().Int64() > int64(len(n.args)-1) {
			return nil, false
		}
		return n.args[i.Num().Int64()].eval(row)
	case "is_null", "is_not_null":
		// Emptiness test: 1 when the value is (not) empty, never itself empty.
		// 直接写字段时与筛选条件的 is_null 含义相同，文字也算有值；只按数值判断会把「-3%」这类文案当成空，误删整行。
		_, ok := n.args[0].eval(row)
		if f, bare := n.args[0].(mcpExprField); bare {
			ok = !matchMCPFilter(row[f.field], "is_null", nil)
		}
		if ok == (n.name == "is_not_null") {
			return big.NewRat(1, 1), true
		}
		return new(big.Rat), true
	case "if":
		if mcpExprHolds(n.args[0].eval(row)) {
			return n.args[1].eval(row)
		}
		return n.args[2].eval(row)
	case "pct", "growth":
		a, ok := n.args[0].eval(row)
		if !ok {
			return nil, false
		}
		b, ok := n.args[1].eval(row)
		if !ok || b.Sign() == 0 {
			return nil, false
		}
		if n.name == "growth" {
			// 除以基期的绝对值，与指标同环比、compare_period 一致：基期亏损时，减亏或扭亏为正，增亏为负。
			a, b = new(big.Rat).Sub(a, b), new(big.Rat).Abs(b)
		}
		out := new(big.Rat).Quo(a, b)
		return out.Mul(out, big.NewRat(100, 1)), true
	case "days_between", "hours_between":
		from, ok := mcpExprTime(row[n.fields[0]])
		if !ok {
			return nil, false
		}
		to, ok := mcpExprTime(row[n.fields[1]])
		if !ok {
			return nil, false
		}
		unit := int64(24 * 3600)
		if n.name == "hours_between" {
			unit = 3600
		}
		seconds := to.Unix() - from.Unix()
		return big.NewRat(seconds, unit), true
	}
	return nil, false
}

// extremeRat returns the smallest (or largest) argument; any null argument
// makes the result null, so a missing month never passes as "all ≥ 0".
func extremeRat(largest bool, args []mcpExprNode, row body) (*big.Rat, bool) {
	var best *big.Rat
	for _, arg := range args {
		v, ok := arg.eval(row)
		if !ok {
			return nil, false
		}
		if best == nil || (largest && v.Cmp(best) > 0) || (!largest && v.Cmp(best) < 0) {
			best = v
		}
	}
	return best, best != nil
}

// roundRat rounds half away from zero to the given number of decimal places.
func roundRat(v *big.Rat, places int64) *big.Rat {
	if places < 0 {
		places = 0
	}
	if places > 10 {
		places = 10
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(places), nil)
	scaled := new(big.Rat).Mul(v, new(big.Rat).SetInt(scale))
	num, den := new(big.Int).Set(scaled.Num()), scaled.Denom()
	neg := num.Sign() < 0
	num.Abs(num)
	// q = floor((2*num + den) / (2*den)) gives half-up on the magnitude.
	twice := new(big.Int).Mul(num, big.NewInt(2))
	twice.Add(twice, den)
	q := new(big.Int).Quo(twice, new(big.Int).Mul(den, big.NewInt(2)))
	if neg {
		q.Neg(q)
	}
	return new(big.Rat).SetFrac(q, scale)
}

// mcpExprTimeLayouts are the textual timestamp layouts accepted by the date
// functions, tried in order.
var mcpExprTimeLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05",
	"2006-01-02 15:04",
	"2006-01-02",
	"2006/01/02 15:04:05",
	"2006/01/02",
}

// mcpExprTime parses a cell into a time: time.Time values pass through, text is
// matched against the accepted layouts and interpreted in the platform zone.
func mcpExprTime(v any) (time.Time, bool) {
	switch x := v.(type) {
	case time.Time:
		return x, true
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return time.Time{}, false
		}
		loc := engine.TimestampLocation("")
		for _, layout := range mcpExprTimeLayouts {
			if t, err := time.ParseInLocation(layout, s, loc); err == nil {
				return t, true
			}
		}
	case json.Number:
		return time.Time{}, false
	}
	return time.Time{}, false
}

// timeOperand reads a field holding a timestamp as Unix seconds.
func timeOperand(n mcpExprNode, row body) (*big.Rat, bool) {
	f, ok := n.(mcpExprField)
	if !ok {
		return nil, false
	}
	t, ok := mcpExprTime(row[f.field])
	if !ok {
		return nil, false
	}
	return new(big.Rat).SetInt64(t.Unix()), true
}

// compileMCPExpr parses a derive expression, resolving every {field} against
// the current columns so unknown fields fail at compile time, not per row.
// It returns the root node and the referenced field names.
func compileMCPExpr(expr string, resolve func(string) (string, bool)) (mcpExprNode, []string, error) {
	return compileMCPExprWith(expr, resolve, false)
}

// compileStatementExpr parses an expression of a statement assertion, which
// may also use the object aggregates (sum, avg, count, min_of, max_of,
// sum_once): an object that spans several rows (a region over its stores'
// category rows) is judged on its totals.
func compileStatementExpr(expr string, resolve func(string) (string, bool)) (mcpExprNode, []string, error) {
	return compileMCPExprWith(expr, resolve, true)
}

// compileMCPExprWith parses an expression; aggregates enables the object
// aggregates, which only statement assertions evaluate over an object's rows.
func compileMCPExprWith(expr string, resolve func(string) (string, bool), aggregates bool) (mcpExprNode, []string, error) {
	if strings.TrimSpace(expr) == "" {
		return nil, nil, fmt.Errorf("expr must not be empty")
	}
	if n := len([]rune(expr)); n > mcpExprMaxLength {
		return nil, nil, fmt.Errorf("%w: %d characters, at most %d allowed", errExprTooLong, n, mcpExprMaxLength)
	}
	p := &mcpExprParser{src: []rune(expr), resolve: resolve, aggregates: aggregates}
	node, err := p.parseOr()
	if err != nil {
		return nil, nil, err
	}
	p.skipSpace()
	if p.pos < len(p.src) {
		// 「{字段} is null」「{字段} is_not_null」是常见的后置写法，报错时给出函数写法。
		if rest := strings.ToLower(string(p.src[p.pos:])); strings.HasPrefix(rest, "is ") || strings.HasPrefix(rest, "is_") {
			return nil, nil, fmt.Errorf("unexpected %q at position %d: write is_null({字段}) or is_not_null({字段}), with the field inside the parentheses, not after the field", string(p.src[p.pos]), p.pos+1)
		}
		return nil, nil, fmt.Errorf("unexpected %q at position %d", string(p.src[p.pos]), p.pos+1)
	}
	return node, p.fields, nil
}

// mcpExprParser is a recursive-descent parser over the expression grammar:
//
//	or      = and { "or" and }
//	and     = not { "and" not }
//	not     = "not" not | compare
//	compare = sum [ (">" | ">=" | "<" | "<=" | "==" | "=" | "!=" | "<>") sum ]
//	sum     = product { ("+" | "-") product }
//	product = unary { ("*" | "/") unary }
//	unary   = "-" unary | primary
//	primary = number | "{" field "}" | name "(" args ")" | "(" or ")"
type mcpExprParser struct {
	src     []rune
	pos     int
	resolve func(string) (string, bool)
	fields  []string
	depth   int
	// aggregates enables the object aggregates; inAggregate rejects nesting.
	aggregates  bool
	inAggregate bool
	// inRank rejects a rank inside another rank's arguments.
	inRank bool
}

func (p *mcpExprParser) skipSpace() {
	for p.pos < len(p.src) && unicode.IsSpace(p.src[p.pos]) {
		p.pos++
	}
}

func (p *mcpExprParser) peek() rune {
	p.skipSpace()
	if p.pos >= len(p.src) {
		return 0
	}
	return p.src[p.pos]
}

// keyword consumes the word w (and/or/not) when it stands alone at the
// current position.
func (p *mcpExprParser) keyword(w string) bool {
	p.skipSpace()
	end := p.pos + len(w)
	if end > len(p.src) || !strings.EqualFold(string(p.src[p.pos:end]), w) {
		return false
	}
	if end < len(p.src) && (unicode.IsLetter(p.src[end]) || unicode.IsDigit(p.src[end]) || p.src[end] == '_') {
		return false
	}
	p.pos = end
	return true
}

func (p *mcpExprParser) parseOr() (mcpExprNode, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.keyword("or") {
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		if err := rejectText(left, right); err != nil {
			return nil, err
		}
		left = mcpExprLogic{or: true, left: left, right: right}
	}
	return left, nil
}

func (p *mcpExprParser) parseAnd() (mcpExprNode, error) {
	left, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	for p.keyword("and") {
		right, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		if err := rejectText(left, right); err != nil {
			return nil, err
		}
		left = mcpExprLogic{left: left, right: right}
	}
	return left, nil
}

func (p *mcpExprParser) parseNot() (mcpExprNode, error) {
	if p.keyword("not") {
		inner, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		if err := rejectText(inner); err != nil {
			return nil, err
		}
		return mcpExprNot{inner: inner}, nil
	}
	return p.parseCompare()
}

// parseCompare reads one optional comparison; "=" and "<>" are accepted as
// spellings of "==" and "!=".
func (p *mcpExprParser) parseCompare() (mcpExprNode, error) {
	left, err := p.parseSum()
	if err != nil {
		return nil, err
	}
	p.skipSpace()
	rest := string(p.src[p.pos:min(p.pos+2, len(p.src))])
	op := ""
	switch {
	case strings.HasPrefix(rest, ">="), strings.HasPrefix(rest, "<="), strings.HasPrefix(rest, "=="), strings.HasPrefix(rest, "!="), strings.HasPrefix(rest, "<>"):
		op = rest[:2]
	case strings.HasPrefix(rest, ">"), strings.HasPrefix(rest, "<"), strings.HasPrefix(rest, "="):
		op = rest[:1]
	default:
		return left, nil
	}
	p.pos += len(op)
	switch op {
	case "=":
		op = "=="
	case "<>":
		op = "!="
	}
	right, err := p.parseSum()
	if err != nil {
		return nil, err
	}
	// Text literals compare a field's text, by equality only.
	ls, lIsText := left.(mcpExprString)
	rs, rIsText := right.(mcpExprString)
	if lIsText || rIsText {
		if op != "==" && op != "!=" {
			return nil, fmt.Errorf("text can only be compared with == or != (got %s)", op)
		}
		text, other := rs.text, left
		if lIsText {
			text, other = ls.text, right
		}
		field, ok := other.(mcpExprField)
		if !ok {
			return nil, fmt.Errorf("a quoted text can only be compared with a field, e.g. {分类} == \"值\"")
		}
		return mcpExprTextCompare{equal: op == "==", field: field.field, text: strings.TrimSpace(text)}, nil
	}
	return mcpExprCompare{op: op, left: left, right: right}, nil
}

func (p *mcpExprParser) parseSum() (mcpExprNode, error) {
	left, err := p.parseProduct()
	if err != nil {
		return nil, err
	}
	for {
		c := p.peek()
		if c != '+' && c != '-' {
			return left, nil
		}
		p.pos++
		right, err := p.parseProduct()
		if err != nil {
			return nil, err
		}
		if err := rejectText(left, right); err != nil {
			return nil, err
		}
		left = mcpExprBinary{op: byte(c), left: left, right: right}
	}
}

func (p *mcpExprParser) parseProduct() (mcpExprNode, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	for {
		c := p.peek()
		if c != '*' && c != '/' {
			return left, nil
		}
		p.pos++
		right, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		if err := rejectText(left, right); err != nil {
			return nil, err
		}
		left = mcpExprBinary{op: byte(c), left: left, right: right}
	}
}

func (p *mcpExprParser) parseUnary() (mcpExprNode, error) {
	if p.peek() == '-' {
		p.pos++
		inner, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		if err := rejectText(inner); err != nil {
			return nil, err
		}
		return mcpExprNegate{inner: inner}, nil
	}
	return p.parsePrimary()
}

func (p *mcpExprParser) parsePrimary() (mcpExprNode, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > 32 {
		return nil, fmt.Errorf("expr is nested too deeply")
	}
	c := p.peek()
	switch {
	case c == 0:
		return nil, fmt.Errorf("unexpected end of expr")
	case c == '(':
		p.pos++
		inner, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if p.peek() != ')' {
			return nil, fmt.Errorf("missing ')' at position %d", p.pos+1)
		}
		p.pos++
		return inner, nil
	case c == '"' || c == '\'' || c == '“' || c == '‘':
		closing := map[rune]rune{'"': '"', '\'': '\'', '“': '”', '‘': '’'}[c]
		p.pos++
		start := p.pos
		for p.pos < len(p.src) && p.src[p.pos] != closing {
			p.pos++
		}
		if p.pos >= len(p.src) {
			return nil, fmt.Errorf("unterminated text starting at position %d", start)
		}
		text := string(p.src[start:p.pos])
		p.pos++
		return mcpExprString{text: text}, nil
	case c == '{':
		field, err := p.parseFieldRef()
		if err != nil {
			return nil, err
		}
		return mcpExprField{field: field}, nil
	case unicode.IsDigit(c) || c == '.':
		start := p.pos
		for p.pos < len(p.src) && (unicode.IsDigit(p.src[p.pos]) || p.src[p.pos] == '.') {
			p.pos++
		}
		text := string(p.src[start:p.pos])
		r, ok := new(big.Rat).SetString(text)
		if !ok {
			return nil, fmt.Errorf("invalid number %q", text)
		}
		return mcpExprNumber{value: r, text: text}, nil
	case unicode.IsLetter(c) || c == '_':
		start := p.pos
		for p.pos < len(p.src) && (unicode.IsLetter(p.src[p.pos]) || unicode.IsDigit(p.src[p.pos]) || p.src[p.pos] == '_') {
			p.pos++
		}
		name := strings.ToLower(string(p.src[start:p.pos]))
		// null is the empty value, e.g. if({目标} == 0, null, {实际} / {目标}).
		if name == "null" && p.peek() != '(' {
			return mcpExprNull{}, nil
		}
		return p.parseCall(name)
	}
	return nil, fmt.Errorf("unexpected %q at position %d (reference fields as {字段})", string(c), p.pos+1)
}

// parseFieldRef reads "{name}" and resolves it to a current column field.
func (p *mcpExprParser) parseFieldRef() (string, error) {
	p.pos++ // consume '{'
	start := p.pos
	for p.pos < len(p.src) && p.src[p.pos] != '}' {
		p.pos++
	}
	if p.pos >= len(p.src) {
		return "", fmt.Errorf("missing '}' for field reference")
	}
	name := strings.TrimSpace(string(p.src[start:p.pos]))
	p.pos++ // consume '}'
	field, ok := p.resolve(name)
	if !ok {
		return "", fmt.Errorf("unknown field {%s}", name)
	}
	p.fields = append(p.fields, field)
	return field, nil
}

func (p *mcpExprParser) parseCall(name string) (mcpExprNode, error) {
	if p.peek() != '(' {
		return nil, fmt.Errorf("unknown identifier %q (reference fields as {字段}, functions: round, abs, pct, growth, min, max, range_min, range_max, if, is_null, is_not_null, days_between, hours_between; logic: and, or, not; empty value: null)", name)
	}
	p.pos++
	if mcpAggregateNames[name] {
		return p.parseAggregate(name)
	}
	if name == "rank_desc" || name == "rank_asc" {
		return p.parseRank(name)
	}
	switch name {
	case "days_between", "hours_between":
		var fields []string
		for i := 0; i < 2; i++ {
			if i == 1 {
				if p.peek() != ',' {
					return nil, fmt.Errorf("%s requires two field arguments", name)
				}
				p.pos++
			}
			if p.peek() != '{' {
				return nil, fmt.Errorf("%s arguments must be field references like {开始时间}", name)
			}
			field, err := p.parseFieldRef()
			if err != nil {
				return nil, err
			}
			fields = append(fields, field)
		}
		if p.peek() != ')' {
			return nil, fmt.Errorf("%s takes exactly two arguments", name)
		}
		p.pos++
		return mcpExprCall{name: name, fields: fields}, nil
	case "round", "abs", "pct", "growth", "min", "max", "range_min", "range_max", "if", "pick", "is_null", "is_not_null":
		var args []mcpExprNode
		for {
			arg, err := p.parseOr()
			if err != nil {
				return nil, err
			}
			args = append(args, arg)
			if p.peek() == ',' {
				p.pos++
				continue
			}
			break
		}
		if p.peek() != ')' {
			return nil, fmt.Errorf("missing ')' after %s arguments", name)
		}
		p.pos++
		if (name == "abs" || name == "is_null" || name == "is_not_null") && len(args) != 1 {
			return nil, fmt.Errorf("%s takes exactly one argument", name)
		}
		if name == "round" && (len(args) < 1 || len(args) > 2) {
			return nil, fmt.Errorf("round takes one or two arguments")
		}
		if (name == "pct" || name == "growth") && len(args) != 2 {
			return nil, fmt.Errorf("%s takes exactly two arguments", name)
		}
		if (name == "range_min" || name == "range_max") && len(args) < 3 {
			return nil, fmt.Errorf("%s takes a start, an end and at least one value", name)
		}
		if name == "pick" && len(args) < 2 {
			return nil, fmt.Errorf("pick takes an index and at least one value")
		}
		if name == "if" && len(args) != 3 {
			return nil, fmt.Errorf("if takes a condition and two values")
		}
		if err := rejectText(args...); err != nil {
			return nil, err
		}
		return mcpExprCall{name: name, args: args}, nil
	}
	return nil, fmt.Errorf("unsupported function %q (allowed: round, abs, pct, growth, min, max, range_min, range_max, pick, if, is_null, is_not_null, days_between, hours_between)", name)
}

// mcpGroupRowsKey is the reserved key under which a statement check attaches
// all rows of a multi-row object to the row it evaluates (see groupedRow).
// Field names never start with a NUL byte, so it cannot clash with a column.
const mcpGroupRowsKey = "\x00rows"

// mcpAggregateNames are the object aggregates of statement expressions.
// median is the middle value; nth_last(k, {排序字段}, x) is x on the k-th
// last of the object's rows ordered by that field (1 = the latest), which
// expresses "the last N periods" rules (连续 3 个月下降) when the object's
// conditions keep the periods up to the requested one.
// max_streak({排序字段}, 条件) is the length of the longest run of adjacent
// rows (ordered by that field) on which the condition holds — 连续重载 N
// 小时, 连续 N 期达标 — and streak_start / streak_end the ordering field's
// value on the first / last row of that run (the earliest run on ties);
// they are empty when no row qualifies or the field is not numeric.
var mcpAggregateNames = map[string]bool{"sum": true, "avg": true, "count": true, "min_of": true, "max_of": true, "sum_once": true, "median": true, "nth_last": true,
	"max_streak": true, "streak_start": true, "streak_end": true,
	"all_sum": true, "all_avg": true, "all_count": true, "all_median": true, "all_min": true, "all_max": true}

// mcpAllRowsKey carries every row of the statement's dataset (as fetched for
// the request) for the dataset-wide aggregates all_sum … all_max, which
// compare an object with the whole (高于全网中位数, 低于全院平均).
const mcpAllRowsKey = "\x00all"

// allAggregateBase maps a dataset-wide aggregate to its per-object form.
var allAggregateBase = map[string]string{"all_sum": "sum", "all_avg": "avg", "all_count": "count", "all_median": "median", "all_min": "min_of", "all_max": "max_of"}

// withAllRows returns row carrying the dataset's rows for the all_*
// aggregates; row itself (possibly a source row) is not modified.
func withAllRows(row body, all []body) body {
	out := make(body, len(row)+1)
	for k, v := range row {
		out[k] = v
	}
	out[mcpAllRowsKey] = all
	return out
}

// groupedRow returns the row a multi-row object is evaluated on: its first
// row (fields outside aggregates read it) carrying all rows for aggregates.
// A single row is returned unchanged.
func groupedRow(rows []body) body {
	if len(rows) == 1 {
		return rows[0]
	}
	out := make(body, len(rows[0])+1)
	for k, v := range rows[0] {
		out[k] = v
	}
	out[mcpGroupRowsKey] = rows
	return out
}

// mcpGroupRows returns the rows an aggregate runs over: the object's rows
// attached by groupedRow, or the row itself for a single-row object.
func mcpGroupRows(row body) []body {
	if rows, ok := row[mcpGroupRowsKey].([]body); ok {
		return rows
	}
	return []body{row}
}

// mcpExprAggregate aggregates a per-row expression over an object's rows:
// sum/avg/min_of/max_of over the non-empty values (empty when none), count of
// rows, and sum_once(key, x) summing x once per distinct key (an attribute
// such as a store's floor area repeated on each of its category rows).
type mcpExprAggregate struct {
	name  string
	key   string // sum_once: the field whose distinct values count once; nth_last and the streaks: the ordering field
	inner mcpExprNode
	k     int // nth_last: position from the end, 1 = last
}

// eval computes the aggregate over the rows of row's object.
func (n mcpExprAggregate) eval(row body) (*big.Rat, bool) {
	if base, ok := allAggregateBase[n.name]; ok {
		all, ok := row[mcpAllRowsKey].([]body)
		if !ok || len(all) == 0 {
			// Not evaluated against a dataset: unknown, not a guess.
			return nil, false
		}
		inner := n
		inner.name = base
		return inner.eval(groupedRow(all))
	}
	rows := mcpGroupRows(row)
	if n.name == "count" {
		if n.inner == nil {
			return new(big.Rat).SetInt64(int64(len(rows))), true
		}
		// count(x): the rows on which x has a value (缺考不计).
		c := 0
		for _, r := range rows {
			if _, ok := n.inner.eval(r); ok {
				c++
			}
		}
		return new(big.Rat).SetInt64(int64(c)), true
	}
	if n.name == "nth_last" {
		ordered := slices.Clone(rows)
		slices.SortStableFunc(ordered, func(a, b body) int { return compareMCPValues(a[n.key], b[n.key]) })
		if n.k > len(ordered) {
			return nil, false
		}
		return n.inner.eval(ordered[len(ordered)-n.k])
	}
	if n.name == "max_streak" || n.name == "streak_start" || n.name == "streak_end" {
		return n.streak(rows)
	}
	if n.name == "median" {
		var vals []*big.Rat
		for _, r := range rows {
			if v, ok := n.inner.eval(r); ok {
				vals = append(vals, v)
			}
		}
		return medianRat(vals)
	}
	var acc *big.Rat
	count := 0
	seen := map[string]bool{}
	for _, r := range rows {
		if n.name == "sum_once" {
			k := cellText(r[n.key])
			if seen[k] {
				continue
			}
			seen[k] = true
		}
		v, ok := n.inner.eval(r)
		if !ok {
			continue
		}
		count++
		switch {
		case acc == nil:
			acc = new(big.Rat).Set(v)
		case n.name == "min_of":
			if v.Cmp(acc) < 0 {
				acc.Set(v)
			}
		case n.name == "max_of":
			if v.Cmp(acc) > 0 {
				acc.Set(v)
			}
		default:
			acc.Add(acc, v)
		}
	}
	if acc == nil {
		return nil, false
	}
	if n.name == "avg" {
		acc.Quo(acc, new(big.Rat).SetInt64(int64(count)))
	}
	return acc, true
}

// mcpPeersKey carries the rows of every object the statement located (one
// slice per object) for rank_desc / rank_asc, which place an object among
// the others (班级总分前三名, 排名后 20% 的门店).
const mcpPeersKey = "\x00peers"

// withPeers returns row carrying the statement's objects for the ranks; row
// itself is not modified.
func withPeers(row body, peers [][]body) body {
	out := make(body, len(row)+1)
	for k, v := range row {
		out[k] = v
	}
	out[mcpPeersKey] = peers
	return out
}

// mcpExprRank is rank_desc(值, {分区字段}, 参与条件) / rank_asc: the
// competition rank of the object's value among the statement's objects
// with the same partition field value that meet the condition — 1 plus the
// number of those whose value is strictly higher (desc) or lower (asc), so
// ties share a rank and the next rank is skipped (1, 1, 3). The partition
// and the condition are optional. Peers whose value is empty do not take
// part; the rank is empty when the object's own value is empty or it does
// not meet the condition. Without attached objects (admission sampling)
// every dataset row counts as one object.
type mcpExprRank struct {
	desc  bool
	value mcpExprNode
	part  string
	cond  mcpExprNode
}

// eval computes the object's rank among its peers.
func (n mcpExprRank) eval(row body) (*big.Rat, bool) {
	mine, ok := n.value.eval(row)
	if !ok || n.cond != nil && !mcpExprHolds(n.cond.eval(row)) {
		return nil, false
	}
	peers, attached := row[mcpPeersKey].([][]body)
	all, _ := row[mcpAllRowsKey].([]body)
	if !attached {
		for _, r := range all {
			peers = append(peers, []body{r})
		}
	}
	if len(peers) == 0 {
		return nil, false
	}
	myPart := ""
	if n.part != "" {
		myPart = cellText(row[n.part])
	}
	better := 0
	for _, rows := range peers {
		if len(rows) == 0 {
			continue
		}
		pr := groupedRow(rows)
		if all != nil {
			pr = withAllRows(pr, all)
		}
		if n.part != "" && cellText(pr[n.part]) != myPart {
			continue
		}
		if n.cond != nil && !mcpExprHolds(n.cond.eval(pr)) {
			continue
		}
		v, ok := n.value.eval(pr)
		if !ok {
			continue
		}
		if c := v.Cmp(mine); n.desc && c > 0 || !n.desc && c < 0 {
			better++
		}
	}
	return new(big.Rat).SetInt64(int64(better + 1)), true
}

// parseRank parses rank_desc / rank_asc after "name(": a value (which may use
// the object aggregates), then optionally a partition field and a
// participation condition. A second argument that is a lone {字段} followed
// by ',' or ')' is the partition; anything else is the condition.
func (p *mcpExprParser) parseRank(name string) (mcpExprNode, error) {
	if !p.aggregates {
		return nil, fmt.Errorf("%s 只能用于表述断言（对象之间排名），加工步骤请用 window 的 rank", name)
	}
	if p.inAggregate || p.inRank {
		return nil, fmt.Errorf("%s 不能嵌套在汇总函数或另一个排名中", name)
	}
	p.inRank = true
	defer func() { p.inRank = false }()
	n := mcpExprRank{desc: name == "rank_desc"}
	value, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if err := rejectText(value); err != nil {
		return nil, err
	}
	n.value = value
	if p.peek() == ',' {
		p.pos++
		if p.peek() == '{' {
			save := p.pos
			field, err := p.parseFieldRef()
			if err == nil && (p.peek() == ',' || p.peek() == ')') {
				n.part = field
				if p.peek() == ',' {
					p.pos++
					if n.cond, err = p.parseOr(); err != nil {
						return nil, err
					}
				}
			} else {
				p.pos = save
				if n.cond, err = p.parseOr(); err != nil {
					return nil, err
				}
			}
		} else if n.cond, err = p.parseOr(); err != nil {
			return nil, err
		}
	}
	if p.peek() != ')' {
		return nil, fmt.Errorf("%s 的参数为 值、可选的分区字段与可选的参与条件，如 rank_desc(sum({成绩}), {班级}, count() == 3)", name)
	}
	p.pos++
	return n, nil
}

// streak finds the longest run of adjacent rows, ordered by n.key, on which
// n.inner holds (a non-zero value; an empty value breaks the run). The
// earliest run wins a tie. max_streak returns its length (0 when no row
// qualifies); streak_start / streak_end the ordering field on its first /
// last row, empty when there is no run or the field is not a number.
func (n mcpExprAggregate) streak(rows []body) (*big.Rat, bool) {
	ordered := slices.Clone(rows)
	slices.SortStableFunc(ordered, func(a, b body) int { return compareMCPValues(a[n.key], b[n.key]) })
	bestLen, bestStart, run, start := 0, -1, 0, 0
	for i, r := range ordered {
		if v, ok := n.inner.eval(r); ok && v.Sign() != 0 {
			if run == 0 {
				start = i
			}
			run++
			if run > bestLen {
				bestLen, bestStart = run, start
			}
		} else {
			run = 0
		}
	}
	switch n.name {
	case "max_streak":
		return new(big.Rat).SetInt64(int64(bestLen)), true
	case "streak_start":
		if bestStart < 0 {
			return nil, false
		}
		return parseMCPRat(ordered[bestStart][n.key])
	default:
		if bestStart < 0 {
			return nil, false
		}
		return parseMCPRat(ordered[bestStart+bestLen-1][n.key])
	}
}

// parseAggregate parses the arguments of an object aggregate after "name(":
// count() takes none, sum_once a key field and a value, the others a value.
func (p *mcpExprParser) parseAggregate(name string) (mcpExprNode, error) {
	if !p.aggregates {
		return nil, fmt.Errorf("%s 只能用于表述断言（按对象的多行汇总），加工步骤请用 aggregate", name)
	}
	if p.inAggregate {
		return nil, fmt.Errorf("%s 不能嵌套在另一个汇总函数中", name)
	}
	p.inAggregate = true
	defer func() { p.inAggregate = false }()
	n := mcpExprAggregate{name: name}
	if name == "all_count" || name == "count" && p.peek() == ')' {
		if p.peek() != ')' {
			return nil, fmt.Errorf("%s() takes no arguments", name)
		}
		p.pos++
		return n, nil
	}
	if name == "nth_last" {
		// nth_last(k, {排序字段}, 值): k is a positive integer literal.
		start := p.pos
		for p.pos < len(p.src) && unicode.IsDigit(p.src[p.pos]) {
			p.pos++
		}
		k, err := strconv.Atoi(strings.TrimSpace(string(p.src[start:p.pos])))
		p.skipSpace()
		if err != nil || k < 1 || p.peek() != ',' {
			return nil, fmt.Errorf("nth_last 的第一个参数须为正整数（1 表示最后一行），如 nth_last(2, {期间}, {准时率})")
		}
		p.pos++
		if p.peek() != '{' {
			return nil, fmt.Errorf("nth_last 的第二个参数须为排序字段，如 nth_last(2, {期间}, {准时率})")
		}
		key, err := p.parseFieldRef()
		if err != nil {
			return nil, err
		}
		if p.peek() != ',' {
			return nil, fmt.Errorf("nth_last takes a position, an ordering field and a value")
		}
		p.pos++
		n.key, n.k = key, k
	}
	if name == "max_streak" || name == "streak_start" || name == "streak_end" {
		// max_streak({排序字段}, 条件) and the start / end of that run.
		if p.peek() != '{' {
			return nil, fmt.Errorf("%s 的第一个参数须为排序字段，如 max_streak({小时}, {负荷} / {容量} >= 0.8)", name)
		}
		key, err := p.parseFieldRef()
		if err != nil {
			return nil, err
		}
		if p.peek() != ',' {
			return nil, fmt.Errorf("%s takes an ordering field and a condition", name)
		}
		p.pos++
		n.key = key
	}
	if name == "sum_once" {
		if p.peek() != '{' {
			return nil, fmt.Errorf("sum_once 的第一个参数须为字段，如 sum_once({门店编码}, {经营面积})")
		}
		key, err := p.parseFieldRef()
		if err != nil {
			return nil, err
		}
		if p.peek() != ',' {
			return nil, fmt.Errorf("sum_once takes a key field and a value")
		}
		p.pos++
		n.key = key
	}
	inner, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if err := rejectText(inner); err != nil {
		return nil, err
	}
	if p.peek() != ')' {
		return nil, fmt.Errorf("%s takes exactly one value", name)
	}
	p.pos++
	n.inner = inner
	return n, nil
}
