package platform

import (
	"fmt"
	"maps"
	"math/big"
	"reflect"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// 本文件检查会让结果恒为 0 或整批为空的加工写法。它们都能正常执行，结果却与规则无关：
//   - 跨数据集的同名字段没有合并，写成同一字段自己减自己；
//   - 把比率当作金额取整，全部舍入为 0；
//   - 用名称去筛选编码列，全部行都被筛掉。

// walkExpr 依次访问公式的每个节点。
func walkExpr(node mcpExprNode, visit func(mcpExprNode)) {
	visit(node)
	switch n := node.(type) {
	case mcpExprNegate:
		walkExpr(n.inner, visit)
	case mcpExprNot:
		walkExpr(n.inner, visit)
	case mcpExprBinary:
		walkExpr(n.left, visit)
		walkExpr(n.right, visit)
	case mcpExprCompare:
		walkExpr(n.left, visit)
		walkExpr(n.right, visit)
	case mcpExprLogic:
		walkExpr(n.left, visit)
		walkExpr(n.right, visit)
	case mcpExprCall:
		for _, arg := range n.args {
			walkExpr(arg, visit)
		}
	}
}

// copiedFields 列出只照搬另一列的派生字段，返回到最初来源的对应。先另起名字再相减（本期 = {利润}，对比 = {利润}）
// 与直接自减没有区别，核对时须还原。
func copiedFields(steps []processedStepLog, columns []engine.Column) map[string]string {
	out := map[string]string{}
	for _, step := range steps {
		if step.Op != "derive" {
			continue
		}
		field, _ := step.Detail["field"].(string)
		if from, ok := stepExpr(step, columns).(mcpExprField); ok && from.field != field {
			origin := from.field
			if first, ok := out[origin]; ok {
				origin = first
			}
			out[field] = origin
		}
	}
	return out
}

// sameSource 判断两个算式取的是不是同一份数据：字段先还原为照搬之前的来源，再逐节点比较。
func sameSource(a, b mcpExprNode, copies map[string]string) bool {
	switch x := a.(type) {
	case mcpExprField:
		y, ok := b.(mcpExprField)
		if !ok {
			return false
		}
		origin := func(f string) string {
			if from, ok := copies[f]; ok {
				return from
			}
			return f
		}
		return origin(x.field) == origin(y.field)
	case mcpExprNegate:
		y, ok := b.(mcpExprNegate)
		return ok && sameSource(x.inner, y.inner, copies)
	case mcpExprBinary:
		y, ok := b.(mcpExprBinary)
		return ok && x.op == y.op && sameSource(x.left, y.left, copies) && sameSource(x.right, y.right, copies)
	case mcpExprCall:
		y, ok := b.(mcpExprCall)
		return ok && x.name == y.name && slices.EqualFunc(x.args, y.args, func(p, q mcpExprNode) bool { return sameSource(p, q, copies) })
	}
	return reflect.DeepEqual(a, b)
}

// stepExpr 编译一个派生步骤的公式。字段名按列解析，已被删去的列沿用原名。没有公式时返回 nil。
func stepExpr(step processedStepLog, columns []engine.Column) mcpExprNode {
	expr, _ := step.Detail["expr"].(string)
	if expr == "" {
		return nil
	}
	node, _, err := compileMCPExpr(expr, func(name string) (string, bool) {
		if field, ok := resolveDatasetColumn(columns, nil, name); ok {
			return field, true
		}
		return name, true
	})
	if err != nil {
		return nil
	}
	return node
}

// checkSelfDifference 找出两侧完全相同的减法、除法与增幅。它们恒为 0 或固定值，通常是规则要求「甲表的利润 − 乙表的利润」，
// 两张表字段同名，步骤却没有先关联，两侧取到了同一份数据。
//
// 写法不同但取到同一份数据的（各自汇总同一字段、关联了自己），从算式看不出来，改按结果判断：每一行相减的两侧都不为零且相等时提示。
func checkSelfDifference(p *processedDataset, step processedStepLog, columns []engine.Column, report *verificationReport) {
	node := stepExpr(step, columns)
	if node == nil {
		return
	}
	copies := copiedFields(expandSteps(p.Steps), columns)
	found, equal := false, false
	walkExpr(node, func(n mcpExprNode) {
		var a, b mcpExprNode
		switch x := n.(type) {
		case mcpExprBinary:
			if x.op == '-' || x.op == '/' {
				a, b = x.left, x.right
			}
		case mcpExprCall:
			if (x.name == "pct" || x.name == "growth") && len(x.args) == 2 {
				a, b = x.args[0], x.args[1]
			}
		}
		if a == nil {
			return
		}
		if !sameSource(a, b, copies) {
			if x, ok := n.(mcpExprBinary); ok && x.op == '-' {
				equal = equal || alwaysEqual(p.Rows, a, b)
			}
			return
		}
		// 两侧都是常数时与取数无关。
		walkExpr(a, func(inner mcpExprNode) {
			if _, ok := inner.(mcpExprField); ok {
				found = true
			}
		})
	})
	if found {
		report.fail(invariantSelfDiff, step.RuleRef, p.ID, "", fmt.Sprintf("%s 第 %d 步「%v」的算式 %v 两侧是同一个字段，结果恒为 0 或固定值。规则若要求两个数据集的同名字段相减或相除，先用 join 并入另一数据集并写 prefix，再用带前缀的字段计算；两边都只有一行而编码、名称不同时，各先写一个相同的常量字段再按它关联。",
			p.ID, step.Index, step.Detail["field"], step.Detail["expr"]))
	} else if equal {
		report.warn(invariantAllEqual, step.RuleRef, p.ID, "", fmt.Sprintf("%s 第 %d 步「%v」的算式 %v 相减的两侧在全部 %d 行都相等，差额恒为 0。请核对两侧是否取自同一数据集、同一期间或同一字段；确实没有差异时在结论中说明。",
			p.ID, step.Index, step.Detail["field"], step.Detail["expr"], len(p.Rows)))
	}
}

// alwaysEqual 判断两个算式在每一行都有值、不为零且相等。至少两行才判断，单行相等可能是巧合。
func alwaysEqual(rows []body, a, b mcpExprNode) bool {
	return len(rows) > 1 && !slices.ContainsFunc(rows, func(row body) bool {
		x, ok := a.eval(row)
		y, known := b.eval(row)
		return !ok || !known || x.Sign() == 0 || x.Cmp(y) != 0
	})
}

// checkRoundedToZero 提示取整后全部变成 0 的字段：取整之前都不为零，多为把比率（-0.35 表示 -35%）当成金额，
// 或单位换算多除了一次。个别行取整为 0 属于正常，因此要求全部行如此；数值本身确实很小时也会出现，只提示不阻止。
func checkRoundedToZero(p *processedDataset, step processedStepLog, report *verificationReport) {
	node := stepExpr(step, p.Columns)
	if node == nil {
		return
	}
	var inner []mcpExprNode
	walkExpr(node, func(n mcpExprNode) {
		if call, ok := n.(mcpExprCall); ok && call.name == "round" && len(call.args) > 0 {
			inner = append(inner, n)
		}
	})
	for _, n := range inner {
		call := n.(mcpExprCall)
		seen, sample := 0, new(big.Rat)
		zero := !slices.ContainsFunc(p.Rows, func(row body) bool {
			before, ok := call.args[0].eval(row)
			if !ok {
				return false
			}
			after, ok := call.eval(row)
			if !ok {
				return false
			}
			seen++
			sample = before
			return before.Sign() == 0 || after.Sign() != 0
		})
		if zero && seen > 0 {
			report.warn(invariantRoundZero, step.RuleRef, p.ID, "", fmt.Sprintf("%s 第 %d 步「%v」取整后 %d 行全部为 0，取整前并不为零（例如 %s）。请核对该字段是比率还是金额：比率要先乘 100 再按百分数展示，金额要核对单位换算。",
				p.ID, step.Index, step.Detail["field"], seen, sample.FloatString(4)))
			return
		}
	}
}

// checkFilterFields 找出筛选用错列的条件：源数据中该列没有任何一行符合，另一列却有，且两列的取值完全不同（编码列与名称列）。
// 两列取值有重合时（发货地区与收货地区）本期没有符合的行属于正常情况，不判断。排除条件写错列时不会排除任何行，同样检查；
// 写在 expr 中的文字比较与字段条件一并核对。
func checkFilterFields(p *processedDataset, src conclusionDatasetInput, report *verificationReport) {
	seen := map[string]bool{}
	check := func(step processedStepLog, cond body) {
		field, _ := cond["field"].(string)
		op, _ := cond["op"].(string)
		value := cond["value"]
		// 排除条件按对应的命中条件查找取值。
		if positive, ok := map[string]string{"ne": "eq", "not_in": "in", "not_contains": "contains"}[op]; ok {
			op = positive
		}
		switch op {
		case "eq", "in", "starts_with", "ends_with", "contains":
		default:
			return
		}
		key := fmt.Sprint(field, "|", op, "|", value)
		if strings.Contains(key, "{") || seen[key] || !slices.ContainsFunc(src.Columns, func(c engine.Column) bool { return c.Field == field }) {
			return
		}
		seen[key] = true
		own, hit := columnMatches(src.Rows, field, op, value)
		if hit || len(own) < 2 {
			return
		}
		for _, col := range src.Columns {
			if col.Field == field {
				continue
			}
			other, ok := columnMatches(src.Rows, col.Field, op, value)
			if !ok || slices.ContainsFunc(slices.Collect(maps.Keys(other)), func(v string) bool { return own[v] }) {
				continue
			}
			names := slices.Sorted(maps.Keys(own))
			report.fail(invariantWrongField, step.RuleRef, p.ID, "", fmt.Sprintf("%s 第 %d 步按「%s」筛选「%v」，但该列的取值是 %s 等，没有一行符合；「%s」列中有这个取值，请改用该列。",
				p.ID, step.Index, field, value, strings.Join(names[:min(3, len(names))], "、"), col.Field))
			return
		}
	}
	columns := append(slices.Clone(src.Columns), p.Columns...)
	// each 核对一个条件；expr 条件逐一取出其中的文字比较。
	each := func(step processedStepLog, cond body) {
		expr, _ := cond["expr"].(string)
		if expr == "" {
			check(step, cond)
			return
		}
		node := stepExpr(processedStepLog{Detail: body{"expr": expr}}, columns)
		if node == nil {
			return
		}
		walkExpr(node, func(n mcpExprNode) {
			if text, ok := n.(mcpExprTextCompare); ok {
				check(step, body{"field": text.field, "op": "eq", "value": text.text})
			}
		})
	}
	for _, step := range expandSteps(p.Steps) {
		if step.Op == "derive" && step.Detail["expr"] != nil {
			each(step, body{"expr": step.Detail["expr"]})
		}
		conds, _ := step.Detail["conditions"].([]body)
		for _, c := range conds {
			each(step, c)
		}
		cases, _ := step.Detail["cases"].([]body)
		for _, one := range cases {
			conds, _ := one["when"].([]body)
			for _, c := range conds {
				each(step, c)
			}
		}
	}
}

// columnMatches 汇总一列的不同文字取值，并判断有没有符合条件的行。
func columnMatches(rows []body, field, op string, value any) (map[string]bool, bool) {
	values, hit := map[string]bool{}, false
	for _, row := range rows {
		if text := cellText(row[field]); text != "" {
			values[text] = true
		}
		hit = hit || matchMCPFilter(row[field], op, value)
	}
	return values, hit
}
