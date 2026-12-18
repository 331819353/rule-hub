package engine

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"math/big"
	"regexp"
	"strings"
)

// CustomOperator 把 Agent 设计的一段链封装成可重复串接的一步。版本 0 只供试算。
// 引用时将定义随计划一起封存，已发布规则不受目录新增、停用或后续版本影响。
type CustomOperator struct {
	Description string         `json:"description,omitempty"`
	Code        string         `json:"code"`
	Name        string         `json:"name"`
	Version     int            `json:"version"`
	Unit        string         `json:"unit,omitempty"`
	Steps       []OperatorStep `json:"steps"`
	// 以下字段只用于以 Python 脚本实现的算子（Script 非空），此时 Steps 为空。旧定义没有这些字段，指纹保持不变。
	Category   string            `json:"category,omitempty"`
	Parameters []ScriptParameter `json:"parameters,omitempty"`
	// Example 是在算子链中的写法，由平台按编码与参数生成，例如 .order_grade("金额", 500)。
	Example string `json:"example,omitempty"`
	Script  string `json:"script,omitempty"`
	// Output 说明输出结果：行数怎样变化，新增或移除哪些字段，取值的含义。
	Output string `json:"output,omitempty"`
	// Origin 为 agent 表示内容由 Agent 编写。
	Origin string `json:"origin,omitempty"`
	// Source 说明来源，编排时自动开发的算子会注明所属的分析单元。
	Source string `json:"source,omitempty"`
	// Flow 是组合算子的加工步骤（此时 Script 为空），取值中以 {input:名称} 引用统一入参；Operators 封存其中用到的自订算子版本。
	Flow      []map[string]any `json:"flow,omitempty"`
	Operators []CustomOperator `json:"operators,omitempty"`
}

// ScriptParameter 是脚本算子的一个参数。Type 为 field（数据中的字段名称）、text、number、boolean 或 date。
type ScriptParameter struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Required    bool   `json:"required,omitempty"`
	Default     any    `json:"default,omitempty"`
	Description string `json:"description,omitempty"`
}

var operatorCode = regexp.MustCompile("^[a-z][a-z0-9_]{2,47}$")

// ValidOperatorIdentity 在发起设计请求及读取旧定义时验证同一命名规则。
func ValidOperatorIdentity(code, name string) bool {
	return operatorCode.MatchString(code) && strings.TrimSpace(name) != "" && len([]rune(name)) <= 60
}

// checkChain 展开一层已封存的组合算子验证输入单位、步骤和顺序。
// 每步只能接收紧邻的上一步输出。修改数值或窗口会消除旧排名，截取之前必须重新排序。
func checkChain(steps []OperatorStep, ordered, monthly bool, unit string, nested bool) (bool, error) {
	for _, s := range steps {
		if s.Op == "custom" {
			d := s.Custom
			if nested || d == nil || s != (OperatorStep{Op: "custom", Custom: d, Arguments: s.Arguments}) || d.Version < 0 || !ValidOperatorIdentity(d.Code, d.Name) || len(d.Steps) < 1 || len(d.Steps) > 8 {
				return false, errors.New("自定义算子定义无效，不支持嵌套或空算子")
			}
			if unit != d.Unit {
				return false, errors.New("自定义算子的输入单位与目标指标不一致")
			}
			var e error
			ordered, e = checkChain(d.Steps, ordered, monthly, unit, true)
			if e != nil {
				return false, e
			}
			continue
		}
		if e := checkStep(s, ordered, monthly); e != nil {
			return false, e
		}
		switch s.Op {
		case "sort", "rank", "rowNumber", "denseRank":
			ordered = true
		case "compute", "lag", "lead":
			ordered = false
		}
	}
	return ordered, nil
}

// numericExpression 是十进制公式的只读计算函数。调用只接收当前精确值，无权访问行、环境、文件或网络。
type numericExpression func(*big.Rat) (*big.Rat, error)

// parseExpression 仅借用表达式语法解析器。限制字符、长度和节点数，不执行源码，不加载用户程序。
func parseExpression(text string) (numericExpression, error) {
	invalid := errors.New("公式只允许 value、十进制数、括号、四则运算和 abs、min、max")
	if len(text) > 240 || strings.Contains(text, "/*") || strings.Contains(text, "//") || strings.Trim(text, "valuebsminx0123456789. +-*/(),") != "" {
		return nil, invalid
	}
	expr, err := parser.ParseExpr(text)
	if err != nil {
		return nil, invalid
	}
	nodes := 0
	usesValue := false
	var compile func(ast.Expr) (numericExpression, error)
	compile = func(e ast.Expr) (numericExpression, error) {
		nodes++
		if nodes > 48 {
			return nil, errors.New("公式最多 48 个语法节点")
		}
		switch q := e.(type) {
		case *ast.ParenExpr:
			return compile(q.X)
		case *ast.Ident:
			if q.Name == "value" {
				usesValue = true
				return func(v *big.Rat) (*big.Rat, error) { return new(big.Rat).Set(v), nil }, nil
			}
		case *ast.BasicLit:
			n := decimalOperand(q.Value)
			if n != nil {
				return func(*big.Rat) (*big.Rat, error) { return new(big.Rat).Set(n), nil }, nil
			}
		case *ast.UnaryExpr:
			if q.Op != token.SUB && q.Op != token.ADD {
				return nil, invalid
			}
			arg, e := compile(q.X)
			if e != nil {
				return nil, e
			}
			return func(v *big.Rat) (*big.Rat, error) {
				n, e := arg(v)
				if e == nil && q.Op == token.SUB {
					n.Neg(n)
				}
				return n, e
			}, nil
		case *ast.BinaryExpr:
			switch q.Op {
			case token.ADD, token.SUB, token.MUL, token.QUO:
			default:
				return nil, invalid
			}
			a, e := compile(q.X)
			if e != nil {
				return nil, e
			}
			b, e := compile(q.Y)
			if e != nil {
				return nil, e
			}
			return func(v *big.Rat) (*big.Rat, error) {
				l, e := a(v)
				if e != nil {
					return nil, e
				}
				r, e := b(v)
				if e != nil {
					return nil, e
				}
				switch q.Op {
				case token.ADD:
					l.Add(l, r)
				case token.SUB:
					l.Sub(l, r)
				case token.MUL:
					l.Mul(l, r)
				case token.QUO:
					if r.Sign() == 0 {
						return nil, errors.New("自定义公式的分母为零")
					}
					l.Quo(l, r)
				}
				if l.Num().BitLen() > 768 || l.Denom().BitLen() > 768 {
					return nil, errors.New("公式精度超过预算")
				}
				return l, nil
			}, nil
		case *ast.CallExpr:
			name, ok := q.Fun.(*ast.Ident)
			if !ok || q.Ellipsis.IsValid() || len(q.Args) < 1 {
				return nil, invalid
			}
			a, e := compile(q.Args[0])
			if e != nil {
				return nil, e
			}
			if name.Name == "abs" && len(q.Args) == 1 {
				return func(v *big.Rat) (*big.Rat, error) {
					n, e := a(v)
					if e != nil {
						return nil, e
					}
					return n.Abs(n), nil
				}, nil
			}
			if (name.Name == "min" || name.Name == "max") && len(q.Args) == 2 {
				b, e := compile(q.Args[1])
				if e != nil {
					return nil, e
				}
				return func(v *big.Rat) (*big.Rat, error) {
					l, e := a(v)
					if e != nil {
						return nil, e
					}
					r, e := b(v)
					if e != nil {
						return nil, e
					}
					if name.Name == "min" && l.Cmp(r) > 0 || name.Name == "max" && l.Cmp(r) < 0 {
						return r, nil
					}
					return l, nil
				}, nil
			}
		}
		return nil, invalid
	}
	fn, e := compile(expr)
	if e != nil {
		return nil, e
	}
	if !usesValue {
		return nil, errors.New("公式须引用上一步的 value")
	}
	return fn, nil
}
