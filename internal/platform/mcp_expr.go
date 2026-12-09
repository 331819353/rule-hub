package platform

import (
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
	"time"
	"unicode"

	"rulehub/internal/engine"
)

// mcpExprMaxLength bounds a derive expression so a single step cannot carry
// an arbitrarily large program.
const mcpExprMaxLength = 500

// mcpExprNode is one node of a compiled derive expression. Expressions are a
// small arithmetic language evaluated exactly with big.Rat, so derived values
// never depend on model arithmetic:
//
//	{字段}                    field reference (field name, label or id)
//	12.5                      numeric literal
//	+ - * / ( )               arithmetic with the usual precedence
//	round(x[, n])             round half away from zero to n decimals (default 0)
//	abs(x)                    absolute value
//	days_between(a, b)        (b - a) in days, fractional, from dates/timestamps
//	hours_between(a, b)       (b - a) in hours, fractional
//
// Any null operand (empty cell, unparsable number, division by zero) makes the
// whole expression null rather than inventing a value.
type mcpExprNode interface {
	eval(row body) (*big.Rat, bool)
}

type mcpExprNumber struct{ value *big.Rat }

func (n mcpExprNumber) eval(body) (*big.Rat, bool) { return n.value, true }

type mcpExprField struct{ field string }

func (n mcpExprField) eval(row body) (*big.Rat, bool) {
	v := row[n.field]
	if isMCPNull(v) {
		return nil, false
	}
	return parseMCPRat(v)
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

// mcpExprCall evaluates one whitelisted function.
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

// compileMCPExpr parses a derive expression, resolving every {field} against
// the current columns so unknown fields fail at compile time, not per row.
// It returns the root node and the referenced field names.
func compileMCPExpr(expr string, resolve func(string) (string, bool)) (mcpExprNode, []string, error) {
	if strings.TrimSpace(expr) == "" {
		return nil, nil, fmt.Errorf("expr must not be empty")
	}
	if len([]rune(expr)) > mcpExprMaxLength {
		return nil, nil, fmt.Errorf("expr exceeds %d characters", mcpExprMaxLength)
	}
	p := &mcpExprParser{src: []rune(expr), resolve: resolve}
	node, err := p.parseSum()
	if err != nil {
		return nil, nil, err
	}
	p.skipSpace()
	if p.pos < len(p.src) {
		return nil, nil, fmt.Errorf("unexpected %q at position %d", string(p.src[p.pos]), p.pos+1)
	}
	return node, p.fields, nil
}

// mcpExprParser is a recursive-descent parser over the expression grammar:
//
//	sum     = product { ("+" | "-") product }
//	product = unary { ("*" | "/") unary }
//	unary   = "-" unary | primary
//	primary = number | "{" field "}" | name "(" args ")" | "(" sum ")"
type mcpExprParser struct {
	src     []rune
	pos     int
	resolve func(string) (string, bool)
	fields  []string
	depth   int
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
		inner, err := p.parseSum()
		if err != nil {
			return nil, err
		}
		if p.peek() != ')' {
			return nil, fmt.Errorf("missing ')' at position %d", p.pos+1)
		}
		p.pos++
		return inner, nil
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
		return mcpExprNumber{value: r}, nil
	case unicode.IsLetter(c) || c == '_':
		start := p.pos
		for p.pos < len(p.src) && (unicode.IsLetter(p.src[p.pos]) || unicode.IsDigit(p.src[p.pos]) || p.src[p.pos] == '_') {
			p.pos++
		}
		name := strings.ToLower(string(p.src[start:p.pos]))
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
		return nil, fmt.Errorf("unknown identifier %q (reference fields as {字段}, functions: round, abs, days_between, hours_between)", name)
	}
	p.pos++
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
	case "round", "abs":
		var args []mcpExprNode
		for {
			arg, err := p.parseSum()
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
		if name == "abs" && len(args) != 1 {
			return nil, fmt.Errorf("abs takes exactly one argument")
		}
		if name == "round" && (len(args) < 1 || len(args) > 2) {
			return nil, fmt.Errorf("round takes one or two arguments")
		}
		return mcpExprCall{name: name, args: args}, nil
	}
	return nil, fmt.Errorf("unsupported function %q (allowed: round, abs, days_between, hours_between)", name)
}
