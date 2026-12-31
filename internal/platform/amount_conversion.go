package platform

import (
	"fmt"
	"math"
	"math/big"
	"strings"
)

// compute 的结果过去只登记数值，换算后的单位随之丢失：10219600 元除以 10000 得 1021.96，应为 1,021.96 万元，
// 写成「1,021.96 亿元」时因数字相同仍被当作有出处。这里让单位随表达式传递，核对时才能发现所写单位与换算过程不符。

// figureKind 是表达式中一个数值的单位状态。
type figureKind int

const (
	figureUnknown figureKind = iota // 比率、数量、混合单位等，不作判断
	figureScalar                    // 直接书写的常数，如换算用的 10000
	figureMoney                     // 金额，单位已知
	figureRaw                       // 取自没有登记单位的列，可能是元，也可能是万元
)

// figureUnit 是一个数值的单位。
type figureUnit struct {
	kind figureKind
	// money 是单位折合的元数，只用于 figureMoney。
	money int64
	// factor 是原值与当前值之比（除以 10000 后为 10000），只用于 figureRaw；monetary 表示来源列名是金额。
	factor   float64
	monetary bool
}

// conversionFactors 是金额单位之间换算使用的倍数。
var conversionFactors = map[float64]bool{1e3: true, 1e4: true, 1e6: true, 1e7: true, 1e8: true}

// divided 返回除以常数 k 之后的单位。换算倍数改变单位；12 以内的整数用于求均值，单位不变；其余常数含义不明，不作判断。
// 乘以 k 时传入 1/k。
func (u figureUnit) divided(k float64) figureUnit {
	size, up := k, true
	if k > 0 && k < 1 {
		size, up = math.Round(1/k), false
	}
	if !conversionFactors[size] {
		if size >= 1 && size <= 12 {
			return u
		}
		return figureUnit{}
	}
	switch u.kind {
	case figureMoney:
		money := u.money * int64(size)
		if !up {
			money = 0
			if u.money%int64(size) == 0 {
				money = u.money / int64(size)
			}
		}
		if moneyUnitNames[money] == "" {
			return figureUnit{}
		}
		u.money = money
	case figureRaw:
		if up {
			u.factor *= size
		} else {
			u.factor /= size
		}
	}
	return u
}

// sameUnit 合并相加、相减或取最值的两个数值：单位一致时沿用，否则不作判断。
func sameUnit(a, b figureUnit) figureUnit {
	if a.kind != b.kind || a.money != b.money || a.factor != b.factor {
		return figureUnit{}
	}
	a.monetary = a.monetary && b.monetary
	return a
}

// literalUnit 从台账中查出表达式里一个数字的单位。label 是计算项的名称：同一数字也出现在数量列时，名称写明是金额才按金额处理。
func (l *numberLedger) literalUnit(lit mcpExprNumber, label string) figureUnit {
	if computeLiteralAllowed(lit.value) {
		return figureUnit{kind: figureScalar}
	}
	n := literalNumber(lit)
	tiny := 1e-9 * math.Max(1, n.value)
	found := l.between(n.value-tiny, n.value+tiny)
	if len(found) == 0 {
		half := 0.5*math.Pow10(-n.decimals) + tiny
		found = l.between(n.value-half, n.value+half)
	}
	var money int64
	raw, monetary, plain, mixed := false, false, false, false
	for _, e := range found {
		switch {
		case e.kind == ledgerRule || e.quoted || e.percent || e.fraction:
		case e.money != 0:
			mixed = mixed || money != 0 && money != e.money
			money = e.money
		default:
			raw, monetary, plain = true, monetary || e.monetary, plain || e.plain
		}
	}
	switch {
	case mixed || money != 0 && plain && !monetaryName.MatchString(label):
		return figureUnit{}
	case money != 0:
		return figureUnit{kind: figureMoney, money: money}
	case raw:
		return figureUnit{kind: figureRaw, factor: 1, monetary: monetary}
	}
	return figureUnit{}
}

// expressionUnit 沿表达式推断结果的单位。values 与 units 是之前各项结果（c1、c2…）的数值与单位。
// 金额相除、pct 与 growth 得到比率，不带金额单位。
func (l *numberLedger) expressionUnit(node mcpExprNode, values body, units map[string]figureUnit, label string) figureUnit {
	unit := func(n mcpExprNode) figureUnit { return l.expressionUnit(n, values, units, label) }
	switch n := node.(type) {
	case mcpExprNumber:
		return l.literalUnit(n, label)
	case mcpExprField:
		return units[n.field]
	case mcpExprNegate:
		return unit(n.inner)
	case mcpExprCall:
		switch n.name {
		case "round", "abs":
			return unit(n.args[0])
		case "min", "max":
			out := unit(n.args[0])
			for _, arg := range n.args[1:] {
				out = sameUnit(out, unit(arg))
			}
			return out
		}
	case mcpExprBinary:
		left, right := unit(n.left), unit(n.right)
		if left.kind == figureScalar && right.kind == figureScalar {
			return left
		}
		constant := func(side mcpExprNode) float64 {
			v, ok := side.eval(values)
			if !ok {
				return 0
			}
			f, _ := v.Float64()
			return f
		}
		switch {
		case n.op == '+' || n.op == '-':
			return sameUnit(left, right)
		case n.op == '/' && right.kind == figureScalar:
			return left.divided(constant(n.right))
		case n.op == '*' && right.kind == figureScalar:
			return left.divided(1 / constant(n.right))
		case n.op == '*' && left.kind == figureScalar:
			return right.divided(1 / constant(n.left))
		}
	}
	return figureUnit{}
}

// statedMoney 读出计算项名称中写明的金额单位，如「收入（亿元）」「收入亿元」；没有写明时返回 0。
func statedMoney(label string) int64 {
	if m := unitPattern.FindStringSubmatch(label); m != nil {
		if money := moneyMagnitude(normalizedUnit(m[1])); money != 0 {
			return money
		}
	}
	return moneyMagnitude(strings.Trim(moneyTitleUnit.FindString(label), " （()）"))
}

// computedEntry 生成一项计算结果的台账条目，附上推断出的单位。
//
// 来源列登记了单位时以推断为准，名称写错也不影响。来源列没有登记单位而又做过换算时，采用名称中写明的单位；
// 名称也没有写明时标记 unstated，按金额写入结论前须先补上单位。比率与数量不处理。
func computedEntry(v *big.Rat, id, label string, unit figureUnit) []ledgerEntry {
	l := &numberLedger{}
	l.add(v, ledgerCompute, fmt.Sprintf("计算 %s「%s」", id, label))
	if ratePattern.MatchString(label) || countName.MatchString(label) && !monetaryName.MatchString(label) {
		return l.entries
	}
	for i := range l.entries {
		e := &l.entries[i]
		switch {
		case unit.kind == figureMoney:
			e.money, e.derived = unit.money, true
		case unit.kind == figureRaw && unit.factor != 1:
			e.money = statedMoney(label)
			e.derived = e.money != 0
			e.unstated = e.money == 0
			e.monetary = unit.monetary || monetaryName.MatchString(label)
		}
	}
	return l.entries
}

// unstatedConversion 判断一笔金额是否只能对应到单位不明的换算结果：来源列没有登记单位，计算名称也没有写明换算后的单位。
// 此时无从核对所写单位，返回两种读法与改正方法；另有出处或不是金额时返回空文本。
func (l *numberLedger) unstatedConversion(n displayedNumber) string {
	if !n.amount() || n.scale == 1 {
		return ""
	}
	center, half := n.total()
	if _, ok := l.amounts.find(center-half, center+half); ok || len(l.between(center-half, center+half)) > 0 {
		return ""
	}
	rawHalf := 0.5*math.Pow10(-n.decimals) + 1e-12*math.Max(1, n.value)
	found := l.between(n.value-rawHalf, n.value+rawHalf)
	if len(found) == 0 {
		return ""
	}
	amount := n.yuan
	for _, e := range found {
		if !e.unstated {
			return ""
		}
		amount = amount || e.monetary
	}
	if !amount {
		return ""
	}
	return fmt.Sprintf("数值取自%s，但来源列没有登记金额单位，名称中也没有写明换算后的单位，无法确认是不是 %s：原值以元存放时除以 10000 得到的是万元，以万元存放时除以 10000 得到的才是亿元。"+
		"请按作者说明的单位与量级判断，在名称（label）中写明换算后的单位（如「华东收入（万元）」）重新 compute，并按该单位写入", found[0].label, n.text)
}
