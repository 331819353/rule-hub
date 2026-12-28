package datafusion

import (
	"fmt"
	"math/big"
	"slices"
	"strings"
)

// 本文件是两条编译路径共用的数值规则。
//
// 平台用有理数计算，DataFusion 只有定点小数。每个数值以「分子 + 可选的分母」两段 SQL 表示，除法只交换分子分母，
// 从不在引擎内执行。每个数值带有整数位与小数位的上界，每次运算推出新的上界，超过 MaxDigits 即不支持。

// MaxDigits 是 DataFusion 的 DECIMAL 能承载的最大总位数。
const MaxDigits = 76

// Unsupported 表示无法生成符合预算或类型约束的查询。原因只含算子和类型，不含数据取值。
type Unsupported struct{ reason string }

// Error 返回可写入诊断的原因。
func (e Unsupported) Error() string { return e.reason }

// No 生成一个「暂不支持」的结果。
func No(format string, args ...any) error { return Unsupported{fmt.Sprintf(format, args...)} }

// Digits 是数值的位数上界：整数部分 I 位，小数部分 S 位。
type Digits struct{ I, S int }

// SQL 返回对应的定点类型。38 位以内为 128 位整数承载，更长为 256 位。
func (d Digits) SQL() string { return fmt.Sprintf("DECIMAL(%d,%d)", max(1, d.I+d.S), d.S) }

// Wide 返回同一小数位、至少 39 位的类型，使乘除在 256 位上进行，不受 38 位上限截断。
func (d Digits) Wide() string { return fmt.Sprintf("DECIMAL(%d,%d)", max(39, d.I+d.S), d.S) }

// Fits 判断能否由 DECIMAL 承载。
func (d Digits) Fits() bool { return d.I+d.S <= MaxDigits }

// Union 返回可同时容纳两者的位数。
func (d Digits) Union(o Digits) Digits { return Digits{max(d.I, o.I), max(d.S, o.S)} }

// Number 是一个数值表达式。SQL 为分子，Den 为分母（恒为正，空串表示 1），N 与 D 为各自的位数上界。
// 分子为空即整个数值为空。
type Number struct {
	SQL, Den string
	N, D     Digits
}

// Cast 转换到指定位数。上界由编译过程推出，转换不会舍入，也不会溢出。
func Cast(sql string, d Digits) string { return "CAST(" + sql + " AS " + d.SQL() + ")" }

// Text 生成文本字面量，单引号按 SQL 规则加倍。
func Text(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// Decimal 返回有限小数的精确文本与位数。循环小数返回 false。
func Decimal(n *big.Rat) (string, Digits, bool) {
	s, ok := Scale(n.Denom())
	if !ok {
		return "", Digits{}, false
	}
	text := n.FloatString(s)
	return text, Digits{len(strings.TrimPrefix(strings.SplitN(text, ".", 2)[0], "-")), s}, true
}

// Scale 返回以 1/den 为最小单位的数需要多少位小数。分母含 2、5 以外的因数时不是有限小数。
func Scale(den *big.Int) (int, bool) {
	if den.IsInt64() && den.Int64() == 1 {
		return 0, true
	}
	d := new(big.Int).Set(den)
	places := 0
	rest := new(big.Int)
	for _, base := range []int64{2, 5} {
		b := big.NewInt(base)
		for count := 1; ; count++ {
			q, r := new(big.Int).QuoRem(d, b, rest)
			if r.Sign() != 0 {
				break
			}
			d = q
			places = max(places, count)
			if places > MaxDigits {
				return 0, false
			}
		}
	}
	return places, d.IsInt64() && d.Int64() == 1
}

// Multiply 计算两个定点数的乘积。结果超过 38 位时在 256 位上相乘。空串表示乘以 1。
// 乘积的小数位等于两者之和，与返回的位数一致，不再套一层转换，原因见 Add。
func Multiply(a string, an Digits, b string, bn Digits) (string, Digits, error) {
	if b == "" {
		return a, an, nil
	}
	if a == "" {
		return b, bn, nil
	}
	n := Digits{an.I + bn.I, an.S + bn.S}
	if !n.Fits() {
		return "", n, No("乘积超过 %d 位", MaxDigits)
	}
	if n.I+n.S > 38 {
		a, b = "CAST("+a+" AS "+an.Wide()+")", "CAST("+b+" AS "+bn.Wide()+")"
	}
	return "(" + a + " * " + b + ")", n, nil
}

// Align 把两个数值化为可直接比较的形式。带分母时交叉相乘，分母恒为正，不改变大小关系。
func Align(a, b Number) (string, string, error) {
	x, xn, err := Multiply(a.SQL, a.N, b.Den, b.D)
	if err != nil {
		return "", "", err
	}
	y, yn, err := Multiply(b.SQL, b.N, a.Den, a.D)
	if err != nil {
		return "", "", err
	}
	if xn != yn {
		both := xn.Union(yn)
		if !both.Fits() {
			return "", "", No("比较值超过 %d 位", MaxDigits)
		}
		x, y = Cast(x, both), Cast(y, both)
	}
	return x, y, nil
}

// Unify 把多个分支统一为同一小数位；任一分支带分母时，其余分支以 1 作分母。
func Unify(vs []Number) ([]Number, error) {
	out := slices.Clone(vs)
	n, d, ratio := Digits{1, 0}, Digits{1, 0}, false
	for _, v := range out {
		n = n.Union(v.N)
		if v.Den != "" {
			ratio = true
			d = d.Union(v.D)
		}
	}
	if !n.Fits() || !d.Fits() {
		return nil, No("分支取值超过 %d 位", MaxDigits)
	}
	for i, v := range out {
		v.SQL, v.N = Cast(v.SQL, n), n
		if ratio {
			if v.Den == "" {
				v.Den = "1"
			}
			v.Den, v.D = Cast(v.Den, d), d
		}
		out[i] = v
	}
	return out, nil
}

// Negate 与 Abs 只改变分子的符号。
func (a Number) Negate() Number {
	a.SQL = Cast("(-"+a.SQL+")", a.N)
	return a
}

// Abs 返回绝对值。分母恒为正，不必处理。
func (a Number) Abs() Number {
	a.SQL = Cast("ABS("+a.SQL+")", a.N)
	return a
}

// Add 计算加减，op 为 + 或 -。两边先交叉相乘为同一分母，再各转换到能容纳结果的位数。
//
// 相加本身是精确运算，小数位不变，因此结果不再套一层转换，实际类型的整数位可能比 N 宽一位。
// DataFusion 排实体计划的耗时随「转换直接套转换」的层数成倍增长，套上之后十几项连加就要数十秒。
func (a Number) Add(op string, b Number) (out Number, err error) {
	x, xn, err := Multiply(a.SQL, a.N, b.Den, b.D)
	if err != nil {
		return out, err
	}
	y, yn, err := Multiply(b.SQL, b.N, a.Den, a.D)
	if err != nil {
		return out, err
	}
	out.N = xn.Union(yn)
	out.N.I++
	if !out.N.Fits() {
		return out, No("加减结果超过 %d 位", MaxDigits)
	}
	out.SQL = "(" + Cast(x, out.N) + " " + op + " " + Cast(y, out.N) + ")"
	out.Den, out.D, err = Multiply(a.Den, a.D, b.Den, b.D)
	return out, err
}

// Times 计算乘积。
func (a Number) Times(b Number) (out Number, err error) {
	if out.SQL, out.N, err = Multiply(a.SQL, a.N, b.SQL, b.N); err != nil {
		return out, err
	}
	out.Den, out.D, err = Multiply(a.Den, a.D, b.Den, b.D)
	return out, err
}

// Over 计算商。分子为 a.分子×b.分母，分母为 a.分母×|b.分子|，符号移到分子，保证分母为正。
// 除数为零时分母为零，由调用方决定报错或取空。
func (a Number) Over(b Number) (out Number, err error) {
	num, n, err := Multiply(a.SQL, a.N, b.Den, b.D)
	if err != nil {
		return out, err
	}
	out.N = n
	out.SQL = "CASE WHEN " + b.SQL + " < 0 THEN " + Cast("(-"+num+")", n) + " WHEN " + b.SQL + " IS NULL THEN NULL ELSE " + Cast(num, n) + " END"
	out.Den, out.D, err = Multiply(a.Den, a.D, Cast("ABS("+b.SQL+")", b.N), b.N)
	return out, err
}

// Constant 返回一个常数。循环小数以整数分子、分母表示。
func Constant(x *big.Rat) (Number, error) {
	if text, d, ok := Decimal(x); ok {
		if !d.Fits() {
			return Number{}, No("常数超过 %d 位", MaxDigits)
		}
		return Number{SQL: Cast(Text(text), d), N: d}, nil
	}
	num, den := x.Num().String(), x.Denom().String()
	out := Number{N: Digits{I: len(strings.TrimPrefix(num, "-"))}, D: Digits{I: len(den)}}
	if !out.N.Fits() || !out.D.Fits() {
		return Number{}, No("常数超过 %d 位", MaxDigits)
	}
	out.SQL, out.Den = Cast(Text(num), out.N), Cast(Text(den), out.D)
	return out, nil
}

// Round 按「远离零的四舍五入」保留 places 位小数，结果不再带分母。分母为空时结果为空。
//
// 令 x = 2·10^places·|分子| + 分母，y = 2·分母，则 floor(x / y) 就是取整后的整数。先用 x - x % y 取得 y 的整数倍，
// 再相除，商恰为整数。DataFusion 的除法会先把被除数放大 4 位小数和除数的小数位，因此这些位数也计入 76 位上限。
func (a Number) Round(places int) (Number, error) {
	if a.Den == "" && a.N.S <= places {
		return a, nil
	}
	den, dn := a.Den, a.D
	if den == "" {
		den, dn = "1", Digits{I: 1}
	}
	scale := max(a.N.S, dn.S)
	wide := Digits{I: max(a.N.I+places+1, dn.I+1) + 1, S: scale}
	count := Digits{I: a.N.I + dn.S + places + 1}
	if wide.I+2*scale+4 > MaxDigits || count.I+scale+4 > MaxDigits || count.I+places > MaxDigits {
		return Number{}, No("取整需要超过 %d 位", MaxDigits)
	}
	factor := new(big.Int).Mul(big.NewInt(2), Power(places)).String()
	x, _, err := Multiply("ABS("+a.SQL+")", a.N, Cast(factor, Digits{I: places + 1}), Digits{I: places + 1})
	if err != nil {
		return Number{}, err
	}
	as := func(sql string) string { return "CAST(" + sql + " AS " + wide.Wide() + ")" }
	x = as(as(x) + " + " + as(den))
	y := as("2 * " + as(den))
	q := Cast("(("+x+" - "+x+" % "+y+") / "+y+")", count)
	unit := Digits{I: 1, S: places}
	out, _, err := Multiply("CASE WHEN "+a.SQL+" < 0 THEN -"+q+" ELSE "+q+" END", count, Cast(Text(new(big.Rat).SetFrac(big.NewInt(1), Power(places)).FloatString(places)), unit), unit)
	if err != nil {
		return Number{}, err
	}
	result := Digits{I: a.N.I + dn.S + 1, S: places}
	return Number{SQL: Cast(out, result), N: result}, nil
}
