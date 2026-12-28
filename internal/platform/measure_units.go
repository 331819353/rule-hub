package platform

import (
	"cmp"
	"fmt"
	"math/big"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// measurementNotice 将单位和复用约束同步传达给加工、独立重算与结论撰写。
const measurementNotice = "每列的 unit 是源数据实际单位，规则写明实际单位的已按规则更正；接口中另有单位列或登记说明与 unit 不同时，以 unit 为准。金额按 unit 带出单位，换算为万或亿时须按 unit 折算（万元折亿除以 10000）。求和、平均、最大值和最小值保留该单位，目标单位与来源相同不可再缩放。按业务要求生成最短可重放链路，不要为了说明文字重复加工或另做未要求的派生列。用已有结果查询即可。"

// assetColumns 限于本版本实际授权投影，按稳定字段编号附上登记单位，不从同名表或其他版本猜测。
func assetColumns(columns []engine.Column, asset *businessAsset) []engine.Column {
	if asset == nil {
		return columns
	}
	units := map[string]string{}
	for _, f := range asset.Fields {
		if f.ID != "" {
			units[f.ID] = strings.TrimSpace(f.Unit)
		}
	}
	out := slices.Clone(columns)
	for i := range out {
		out[i].Unit = units[out[i].FieldID]
	}
	return out
}

// withUnits 保持读样本本身不变，预览和正式重放走同一个单位解析过程。
func (sample effectSample) withUnits(t *tenantState) effectSample {
	if t != nil {
		sample.Columns = assetColumns(sample.Columns, t.Datasets[sample.table.ID])
	}
	return sample
}

// fieldUnit 只取唯一解析后的列标识，防止同名展示标签误配。
func fieldUnit(cols []engine.Column, field string) string {
	for _, c := range cols {
		if c.Field == field {
			return c.Unit
		}
	}
	return ""
}

// columnContext 使用相同元数据向主编排、独立重算、查询和主题分析说明数值本身的单位。
func columnContext(c engine.Column) body {
	v := body{"field": c.Field, "label": c.Label, "type": c.Type}
	if c.Unit != "" {
		v["unit"] = c.Unit
	}
	return v
}

// moneyMagnitude 返回每个计量单位折合多少元。未知单位不参与隐式换算。
func moneyMagnitude(unit string) int64 {
	switch strings.TrimSpace(unit) {

	case "元":
		return 1
	case "千元":
		return 1000
	case "万元":
		return 10000
	case "百万元":
		return 1000000
	case "千万元":
		return 10000000
	case "亿元":
		return 100000000
	}
	return 0
}

// namedMoneyUnit 仅接受明确的量级后缀。业务名中的“单元”等普通文字没有换算含义。
func namedMoneyUnit(name string) string {
	name = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(name, "（", "("), "）", ")"))
	for _, u := range []string{"千万元", "百万元", "亿元", "万元", "千元", "元"} {
		if strings.HasSuffix(name, "("+u+")") || (u != "元" && strings.HasSuffix(name, u)) {
			return u
		}
	}
	return ""
}

// summedUnit 加总、极值与平均不改变单位；计数和比率不能沿用分子量纲。
func summedUnit(cols []engine.Column, op, source, alias string) (string, error) {
	switch op {
	case "sum", "avg", "min", "max", "median":
	default:
		return "", nil
	}
	unit := fieldUnit(cols, source)
	if target := namedMoneyUnit(alias); moneyMagnitude(unit) > 0 && target != "" && target != unit {
		return "", fmt.Errorf("「%s」登记为%s，汇总后仍为%s，不能直接标为%s。请保留原单位列，按实际量级换算后再命名", source, unit, unit, target)
	}
	return unit, nil
}

// unitExpression 只追踪可以从表达式树证明的线性单位换算。比例、分支、非线性运算不从结果大小猜单位。
func unitExpression(node mcpExprNode, cols []engine.Column) (string, *big.Rat) {
	switch n := node.(type) {
	case mcpExprField:
		return fieldUnit(cols, n.field), big.NewRat(1, 1)
	case mcpExprCall:
		if (n.name == "round" || n.name == "abs") && len(n.args) > 0 {
			return unitExpression(n.args[0], cols)
		}
	case mcpExprBinary:
		if n.op == '+' || n.op == '-' {
			a, ka := unitExpression(n.left, cols)
			b, kb := unitExpression(n.right, cols)
			if a != "" && a == b && ka != nil && kb != nil && ka.Cmp(kb) == 0 {
				return a, ka
			}
		}
		if n.op == '*' || n.op == '/' {
			value, constant := n.left, n.right
			if _, ok := value.(mcpExprNumber); ok && n.op == '*' {
				value, constant = constant, value
			}
			u, k := unitExpression(value, cols)
			if m, ok := constant.(mcpExprNumber); ok && k != nil && m.value.Sign() > 0 {
				if n.op == '*' {
					return u, k.Mul(k, m.value)
				}
				return u, k.Quo(k, m.value)
			}
		}
	}
	return "", nil
}

// mixedUnits 拒绝把单位不同的金额直接相加、相减、相除或计算同比：本期为万元、同期为元时，结果会差一万倍。
// 表达式中已写出相应换算倍数的不受限制。
func mixedUnits(node mcpExprNode, cols []engine.Column, alias string) error {
	var literals []mcpExprNumber
	exprLiterals(node, &literals)
	var visit func(mcpExprNode) error
	compare := func(left, right mcpExprNode) error {
		a, ka := unitExpression(left, cols)
		b, kb := unitExpression(right, cols)
		if ka == nil || kb == nil || ka.Sign() == 0 || kb.Sign() == 0 || moneyMagnitude(a) == 0 || moneyMagnitude(b) == 0 {
			return nil
		}
		// 每个数值折合多少元：来源单位除以表达式已乘的倍数。
		x := new(big.Rat).Quo(big.NewRat(moneyMagnitude(a), 1), ka)
		y := new(big.Rat).Quo(big.NewRat(moneyMagnitude(b), 1), kb)
		if x.Cmp(y) == 0 {
			return nil
		}
		ratio := new(big.Rat).Quo(x, y)
		inverse := new(big.Rat).Inv(ratio)
		if a != b && slices.ContainsFunc(literals, func(n mcpExprNumber) bool { return n.value.Cmp(ratio) == 0 || n.value.Cmp(inverse) == 0 }) {
			return nil
		}
		// 同一单位乘以一般系数（折扣、权重）不是换算。
		if a == b {
			return nil
		}
		return fmt.Errorf("「%s」把单位为%s与%s的金额直接计算，结果会相差 %s 倍。请先换算到同一单位", alias, a, b, largerRatio(ratio, inverse).RatString())
	}
	visit = func(node mcpExprNode) error {
		switch n := node.(type) {
		case mcpExprNegate:
			return visit(n.inner)
		case mcpExprBinary:
			if n.op == '+' || n.op == '-' || n.op == '/' {
				if err := compare(n.left, n.right); err != nil {
					return err
				}
			}
			return cmp.Or(visit(n.left), visit(n.right))
		case mcpExprCall:
			if (n.name == "pct" || n.name == "growth") && len(n.args) == 2 {
				if err := compare(n.args[0], n.args[1]); err != nil {
					return err
				}
			}
			for _, arg := range n.args {
				if err := visit(arg); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return visit(node)
}

// largerRatio 返回两个互为倒数的倍数中较大的一个。
func largerRatio(a, b *big.Rat) *big.Rat {
	if a.Cmp(b) >= 0 {
		return a
	}
	return b
}

// derivedUnit 比较表达式的实际倍数与来源、目标单位的比值，阻止重复缩放和反向换算。
// 折扣、权重等一般系数不冒充单位转换，只有明确量级的缩放才应用这项检查。
func derivedUnit(node mcpExprNode, cols []engine.Column, alias string) (string, error) {
	if err := mixedUnits(node, cols, alias); err != nil {
		return "", err
	}
	u, k := unitExpression(node, cols)
	if k == nil || moneyMagnitude(u) == 0 {
		return "", nil
	}
	target := namedMoneyUnit(alias)
	one := big.NewRat(1, 1)
	if target != "" {
		required := big.NewRat(moneyMagnitude(u), moneyMagnitude(target))
		if k.Cmp(required) != 0 && (u != target || k.Cmp(big.NewRat(1, 1000)) <= 0 || k.Cmp(big.NewRat(1000, 1)) >= 0) {
			return "", fmt.Errorf("「%s」的源数据单位是%s，目标单位是%s，所需倍数为%s，表达式使用了%s。请按登记单位计算，同单位直接取原值", alias, u, target, required.RatString(), k.RatString())
		}
		return target, nil
	}
	if k.Cmp(one) == 0 {
		return u, nil
	}
	for _, candidate := range []string{"元", "千元", "万元", "百万元", "千万元", "亿元"} {
		if k.Cmp(big.NewRat(moneyMagnitude(u), moneyMagnitude(candidate))) == 0 {
			return candidate, nil
		}
	}
	return "", nil
}

// unitAssertionDivisor 来源和目标均已登记时，以明确量级为准。二者相同时即使模型写了除数也不能缩小核对值。
func unitAssertionDivisor(a engine.RuleAssertion, from, to string) *big.Rat {
	if moneyMagnitude(from) > 0 && moneyMagnitude(to) > 0 && a.Metric != "count" {
		return big.NewRat(moneyMagnitude(to), moneyMagnitude(from))
	}
	return assertionDivisor(a)
}

// savedUnitIssue 只读旧链步骤与本版本的授权字段字典，沿依赖传递单位。发现可证明的错误时阻止
// 再次把该预览当成可发布成果。不重放脚本、不查业务行，也不改写历史内容。
func savedUnitIssue(report *topicConclusionReport, fields map[string]optimizationDataset) string {
	cols := map[string][]engine.Column{}
	for id, scope := range report.ChainInputs {
		for _, f := range fields[scope].Fields {
			cols[id] = append(cols[id], engine.Column{Field: f.Field, Label: f.Label, Unit: f.Unit, Type: f.Type})
		}
	}
	for _, p := range report.ProcessedDatasets {
		current := slices.Clone(cols[p.Input])
		if len(current) == 0 {
			continue
		}
		for _, step := range p.Steps {
			var problem error
			switch step.Op {
			case "aggregate":
				source := current
				current = nil
				for _, entry := range stepObjects(step.Detail["metrics"]) {
					alias, op, field := fmt.Sprint(entry["alias"]), fmt.Sprint(entry["op"]), fmt.Sprint(entry["field"])
					u, e := summedUnit(source, op, field, alias)
					if e != nil {
						problem = e
						break
					}
					current = append(current, engine.Column{Field: alias, Unit: u})
				}
			case "derive":
				expr, _ := step.Detail["expr"].(string)
				alias, _ := step.Detail["field"].(string)
				node, _, err := compileMCPExpr(expr, func(field string) (string, bool) { return field, true })
				if err == nil {
					var u string
					u, problem = derivedUnit(node, current, alias)
					current = append(current, engine.Column{Field: alias, Unit: u})
				}
			case "custom", "pivot", "sql":
				current = nil
			}
			if problem != nil && p.SupersededBy == "" {
				return "历史预览的金额单位与数据集登记不符，请重新编排后再发布。"
			}
		}
		cols[p.ID] = current
	}
	return ""
}
