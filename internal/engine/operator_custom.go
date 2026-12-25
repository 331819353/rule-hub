package engine

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"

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

// parseExpression 将受限的公式语法编译成 DataFusion 标量调用，禁止把用户文本作为 SQL 执行。
func parseExpression(text string) (string, error) {
	invalid := errors.New("公式只允许 value、十进制数、括号、四则运算和 abs、min、max")
	if len(text) > 240 || strings.Contains(text, "/*") || strings.Contains(text, "//") || strings.Trim(text, "valuebsminx0123456789. +-*/(),") != "" {
		return "", invalid
	}
	expr, err := parser.ParseExpr(text)
	if err != nil {
		return "", invalid
	}
	nodes, used := 0, false
	var compile func(ast.Expr) (string, error)
	compile = func(e ast.Expr) (string, error) {
		nodes++
		if nodes > 48 {
			return "", errors.New("公式最多 48 个语法节点")
		}
		switch v := e.(type) {
		case *ast.ParenExpr:
			return compile(v.X)
		case *ast.Ident:
			if v.Name == "value" {
				used = true
				return "v", nil
			}
		case *ast.BasicLit:
			if n := decimalOperand(v.Value); n != nil {
				return dfText(n.RatString()), nil
			}
		case *ast.UnaryExpr:
			if v.Op == token.ADD || v.Op == token.SUB {
				a, e := compile(v.X)
				if v.Op == token.SUB {
					a = dfScalar("neg", a)
				}
				return a, e
			}
		case *ast.BinaryExpr:
			switch v.Op {
			case token.ADD, token.SUB, token.MUL, token.QUO:
				a, e := compile(v.X)
				if e != nil {
					return "", e
				}
				b, e := compile(v.Y)
				return dfScalar(v.Op.String(), a, b), e
			}
		case *ast.CallExpr:
			fn, ok := v.Fun.(*ast.Ident)
			if !ok || v.Ellipsis.IsValid() {
				return "", invalid
			}
			if fn.Name == "abs" && len(v.Args) == 1 {
				a, e := compile(v.Args[0])
				return dfScalar("abs", a), e
			}
			if (fn.Name == "min" || fn.Name == "max") && len(v.Args) == 2 {
				a, e := compile(v.Args[0])
				if e != nil {
					return "", e
				}
				b, e := compile(v.Args[1])
				return dfScalar(map[string]string{"min": "least", "max": "greatest"}[fn.Name], a, b), e
			}
		}
		return "", invalid
	}
	sql, err := compile(expr)
	if err != nil {
		return "", err
	}
	if !used {
		return "", errors.New("公式须引用上一步的 value")
	}
	return sql, nil
}
