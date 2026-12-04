package platform

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

// The plan stores typed column references and postfix arithmetic, so every
// consumer uses the same decimal operations and the same authorization inputs.
type formulaToken struct {
	Field   string `json:"field,omitempty"`
	Literal string `json:"literal,omitempty"`
	Op      string `json:"op,omitempty"`
}
type calculation struct {
	Alias       string         `json:"alias"`
	Expr        []formulaToken `json:"expression"`
	Window      string         `json:"window,omitempty"`
	Size        int            `json:"size,omitempty"`
	Order       planField      `json:"order,omitzero"`
	Partition   []planField    `json:"partition,omitempty"`
	AfterFilter bool           `json:"afterFilter,omitempty"`
}

// ruleSpelling normalizes control words and field comparisons, leaving original
// aliases and custom rank values intact in the compiled plan and result.
func ruleSpelling(text string) string { return groupSpelling.Replace(ruleWords.Replace(text)) }

var ruleWords = strings.NewReplacer("然後", "然后", "資料集", "数据集", "资料集", "数据集", "張", "张", "彙", "汇", "從", "从", "順", "顺", "遞", "递", "訂", "订", "義", "义", "條", "条", "顯", "显", "輸", "输", "後", "后", "銷", "销", "單", "单", "價", "价", "動", "动", "權", "权", "過", "过", "萬", "万", "級", "级", "層", "层", "資", "资", "佔", "占", "內", "内", "於", "于", "僅", "仅", "則", "则", "異", "异", "篩", "筛", "選", "选", "門", "门", "檻", "槛", "據", "据", "間", "间", "們", "们", "這", "这", "產", "产", "營", "营", "結", "结", "開", "开", "為", "为", "錄", "录")
var assignedFormula = regexp.MustCompile(`^(?:计算\s*|計算\s*)?([\p{L}_][\p{L}\p{N}_]*)\s*[=＝]\s*(.+)$`)
var expressionSpelling = strings.NewReplacer("×", "*", "÷", "/", "−", "-", "（", "(", "）", ")", "，", ",", "＋", "+", "／", "/", "＊", "*")

// Unsupported operators are valid script work. Syntax errors and invalid
// business operands still need their original configuration diagnostics.
var errScriptExpression = errors.New("公式需要由分析脚本执行")

// invalidCalculation exposes a field-specific error consistently in previews and releases.
func invalidCalculation(path, message string) *problem {
	p := badConfig(path, message)
	p.Details = body{"reason": "INVALID_CALCULATION_RULE"}
	return p
}

// formulaDefinition recognizes a named expression; group output expressions
// are explicitly prefixed so an aggregate cannot be mistaken for a row input.
func formulaDefinition(instruction string) (alias, rhs string, afterGroup bool) {
	for _, prefix := range []string{"分组后", "分組後", "汇总后", "彙總後", "匯總後"} {
		if strings.HasPrefix(instruction, prefix) {
			afterGroup = true
			instruction = strings.TrimSpace(strings.TrimPrefix(instruction, prefix))
			break
		}
	}
	m := assignedFormula.FindStringSubmatch(instruction)
	if m == nil {
		return "", "", false
	}
	return m[1], expressionSpelling.Replace(m[2]), afterGroup
}

// column gives a computed value a stable plan-local identity, distinct from all
// physical field IDs. Release permissions continue to pin each input column.
func (c calculation) column() engine.Column {
	return engine.Column{FieldID: "$calc:" + c.Alias, Field: c.Alias, Label: c.Alias, Type: "decimal"}
}

// formulaField resolves identifiers and quoted display labels against one stage.
func formulaField(expr ast.Expr, columns []engine.Column) (planField, error) {
	var name string
	switch v := expr.(type) {
	case *ast.Ident:
		name = v.Name
	case *ast.BasicLit:
		if v.Kind == token.STRING {
			name, _ = strconv.Unquote(v.Value)
		}
	}
	if name != "" {
		if f, ok := resolveGroupField(ruleSpelling(name), columns); ok {
			return f, nil
		}
		if c, ok := namedAggregate(name, columns); ok {
			return planField{c.FieldID, c.Field, c.Type}, nil
		}
	}
	return planField{}, fmt.Errorf("字段「%s」须唯一对应一个可见列", name)
}

// compileArithmetic walks the expression tree once, rejecting unsupported syntax
// and nonnumeric operands before the rule is published.
func compileArithmetic(node ast.Expr, cols []engine.Column, tokens *[]formulaToken, depth int) error {
	if depth > 64 || len(*tokens) >= 256 {
		return fmt.Errorf("公式过长，请拆分为多个命名公式")
	}
	switch expr := node.(type) {
	case *ast.ParenExpr:
		return compileArithmetic(expr.X, cols, tokens, depth+1)
	case *ast.UnaryExpr:
		if expr.Op != token.SUB && expr.Op != token.ADD {
			break
		}
		if err := compileArithmetic(expr.X, cols, tokens, depth+1); err != nil {
			return err
		}
		if expr.Op == token.SUB {
			*tokens = append(*tokens, formulaToken{Op: "negate"})
		}
		return nil
	case *ast.BinaryExpr:
		if expr.Op != token.ADD && expr.Op != token.SUB && expr.Op != token.MUL && expr.Op != token.QUO {
			break
		}
		if err := compileArithmetic(expr.X, cols, tokens, depth+1); err != nil {
			return err
		}
		if err := compileArithmetic(expr.Y, cols, tokens, depth+1); err != nil {
			return err
		}
		*tokens = append(*tokens, formulaToken{Op: expr.Op.String()})
		return nil
	case *ast.BasicLit:
		if (expr.Kind == token.INT || expr.Kind == token.FLOAT) && len(expr.Value) <= 80 && exactDecimal.MatchString(expr.Value) {
			*tokens = append(*tokens, formulaToken{Literal: expr.Value})
			return nil
		}
		if expr.Kind == token.STRING {
			return appendFormulaField(node, cols, tokens)
		}
	case *ast.Ident:
		return appendFormulaField(node, cols, tokens)
	default:
		return errScriptExpression
	}
	return errScriptExpression
}

// appendFormulaField validates a numeric input and stores its bound alias.
func appendFormulaField(node ast.Expr, cols []engine.Column, tokens *[]formulaToken) error {
	f, err := formulaField(node, cols)
	if err != nil {
		return err
	}
	if f.Type != "integer" && f.Type != "decimal" {
		return fmt.Errorf("公式字段「%s」须为数值", f.Alias)
	}
	*tokens = append(*tokens, formulaToken{Field: f.Alias})
	return nil
}

// compileCalculation binds arithmetic or a window function. Moving averages use
// an explicit ordering key, and partitions are optional for both window types.
func compileCalculation(alias, rhs string, cols []engine.Column, previous []calculation) (calculation, error) {
	c := calculation{Alias: alias}
	if len([]rune(alias)) > 80 || len(rhs) > 4096 {
		return c, fmt.Errorf("公式名称或表达式过长")
	}
	for _, col := range cols {
		if strings.EqualFold(ruleSpelling(col.Field), ruleSpelling(alias)) || strings.EqualFold(ruleSpelling(col.Label), ruleSpelling(alias)) || col.FieldID == alias {
			return c, fmt.Errorf("公式名「%s」与已有字段重复", alias)
		}
	}
	node, err := parser.ParseExpr(rhs)
	if err != nil {
		return c, fmt.Errorf("公式括号、字段或运算符有误")
	}
	if call, ok := node.(*ast.CallExpr); ok {
		name, ok := call.Fun.(*ast.Ident)
		if !ok {
			return c, errScriptExpression
		}
		args := call.Args
		switch strings.ToLower(ruleSpelling(name.Name)) {
		case "share", "占比", "组内占比":
			if len(args) < 1 {
				return c, fmt.Errorf("SHARE 需要数值表达式，可选分组字段")
			}
			c.Window = "share"
		case "moving_avg", "移动平均":
			if len(args) < 3 {
				return c, fmt.Errorf("MOVING_AVG 需要数值、窗口行数、排序字段，可选分组字段")
			}
			size, ok := args[1].(*ast.BasicLit)
			if !ok {
				return c, fmt.Errorf("窗口行数须为正整数")
			}
			c.Size, err = strconv.Atoi(size.Value)
			if err != nil || c.Size <= 0 {
				return c, fmt.Errorf("窗口行数须为正整数")
			}
			c.Order, err = formulaField(args[2], cols)
			if err != nil {
				return c, err
			}
			if c.Order.Type == "stringList" {
				return c, fmt.Errorf("窗口排序须使用标量字段")
			}
			c.Window = "moving_avg"
		default:
			return c, fmt.Errorf("%w：%s", errScriptExpression, name.Name)
		}
		node = args[0]
		start := 1
		if c.Window == "moving_avg" {
			start = 3
		}
		for _, arg := range args[start:] {
			f, err := formulaField(arg, cols)
			if err != nil {
				return c, err
			}
			// A grouping_level array is a valid partition key; partitionKey encodes
			// its ordered elements just as it encodes a scalar or null.
			c.Partition = append(c.Partition, f)
		}
		c.AfterFilter = true
	}
	if err := compileArithmetic(node, cols, &c.Expr, 0); err != nil {
		return c, err
	}
	for _, prev := range previous {
		if prev.AfterFilter && c.uses(prev.Alias) {
			c.AfterFilter = true
		}
	}
	return c, nil
}

// uses traces all operands, including window dimensions, for projection checks.
func (c calculation) uses(alias string) bool {
	return c.Order.Alias == alias || slices.ContainsFunc(c.Expr, func(t formulaToken) bool { return t.Field == alias }) || slices.ContainsFunc(c.Partition, func(f planField) bool { return f.Alias == alias })
}

// value evaluates a validated postfix expression exactly. Null operands and zero
// divisors yield null, and decimal rounding occurs once at the output boundary.
func (c calculation) value(row body) *big.Rat {
	stack := make([]*big.Rat, 0, len(c.Expr))
	for _, t := range c.Expr {
		if t.Op == "" {
			var v any = t.Literal
			if t.Field != "" {
				v = row[t.Field]
			}
			n, ok := sortDecimal(v)
			if !ok {
				return nil
			}
			stack = append(stack, n)
			continue
		}
		i := len(stack) - 1
		if t.Op == "negate" {
			stack[i].Neg(stack[i])
			continue
		}
		a, b := stack[i-1], stack[i]
		stack = stack[:i]
		switch t.Op {
		case "+":
			a.Add(a, b)
		case "-":
			a.Sub(a, b)
		case "*":
			a.Mul(a, b)
		case "/":
			if b.Sign() == 0 {
				return nil
			}
			a.Quo(a, b)
		}
	}
	return stack[0]
}

// storeNumber converts exact results to the existing lossless decimal wire type.
func storeNumber(row body, alias string, n *big.Rat) {
	if n == nil {
		row[alias] = nil
		return
	}
	row[alias] = decimalResult(n)
}

// partitionKey canonicalizes typed dimensions, keeping null and empty distinct.
func partitionKey(row body, keys []planField) string {
	values := make([]any, len(keys))
	for i, key := range keys {
		values[i] = canonicalGroupValue(key.Type, row[key.Alias])
	}
	data, _ := json.Marshal(values)
	return string(data)
}

// apply calculates one stage without changing the presentation order. An explicit
// stable ordering within each partition determines the trailing N-row window.
func (c calculation) apply(rows []body) {
	if c.Window == "" {
		for _, row := range rows {
			storeNumber(row, c.Alias, c.value(row))
		}
		return
	}
	groups := make(map[string][]body)
	for _, row := range rows {
		k := partitionKey(row, c.Partition)
		groups[k] = append(groups[k], row)
	}
	for _, group := range groups {
		if c.Window == "moving_avg" {
			order := []sortStep{{Alias: c.Order.Alias, Type: c.Order.Type, Direction: "asc"}}
			slices.SortStableFunc(group, func(a, b body) int { return compareOrder(a, b, order) })
		}
		values := make([]*big.Rat, len(group))
		var sum big.Rat
		for i, row := range group {
			values[i] = c.value(row)
			if c.Window == "share" && values[i] != nil {
				sum.Add(&sum, values[i])
			}
		}
		count := int64(0)
		for i, row := range group {
			var result *big.Rat
			if c.Window == "share" {
				if values[i] != nil && sum.Sign() != 0 {
					result = new(big.Rat).Quo(values[i], &sum)
				}
			} else {
				if i >= c.Size && values[i-c.Size] != nil {
					sum.Sub(&sum, values[i-c.Size])
					count--
				}
				if values[i] != nil {
					sum.Add(&sum, values[i])
					count++
				}
				if count > 0 {
					result = new(big.Rat).Quo(&sum, big.NewRat(count, 1))
				}
			}
			storeNumber(row, c.Alias, result)
		}
	}
}
