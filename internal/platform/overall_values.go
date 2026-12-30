package platform

import (
	"fmt"
	"math/big"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// 结论常把各对象与「整体」相比，而终表只有分组后的行。整体金额是各行之和，整体毛利率、客单价、同比却不是各行的
// 平均，须由同一口径在未分组的数据上重算。过去由智能体自行换算：漏算时整份结论被退回，核对时也没有可比的依据。
// 这里用同一条链路去掉分组重算一次，结果随加工返回、登记为可引用的数字，并供比较用语核对使用。

const (
	overallMaxSourceRows = 50_000
	// overallShareRows 以内的终表才给出各行占整体的比例，更多的行不适合逐个写进结论。
	overallShareRows = 24
)

// overallValues 求出结果集各数值列的整体值。结果只含部分对象（截取、汇总后再筛选）时「整体」指代不明，返回 nil；
// 依赖窗口、关联等无法在一行上成立的列不给出。input 是本次加工的输入，args 的参数与算子须已代入。
func overallValues(input conclusionDatasetInput, args mcpProcessDatasetArgs, p *processedDataset) map[string]*big.Rat {
	if p.Partial || len(p.Rows) < 2 || len(input.Rows) > overallMaxSourceRows {
		return nil
	}
	op := func(s mcpProcessStep) string { return strings.ToLower(strings.TrimSpace(s.Op)) }
	last := -1
	for i, s := range args.Steps {
		if op(s) == "aggregate" {
			if last >= 0 {
				return nil // 多级汇总的整体口径取决于业务含义，不推断
			}
			last = i
		}
	}
	var row processedRow
	var columns []engine.Column
	if last < 0 {
		// 只整理已汇总结果的步骤沿用上游的整体值。
		if len(input.overall) == 0 {
			return nil
		}
		columns, row.data = input.Columns, body{}
		for field, v := range input.overall {
			row.data[field] = formatRatValue(v)
		}
	} else {
		steps := slices.Clone(args.Steps[:last+1])
		steps[last].GroupBy = nil
		// 上游已经汇总过时，只有求和与比率之和仍可直接累加。
		steps[last].Metrics = slices.DeleteFunc(slices.Clone(steps[last].Metrics), func(m mcpDatasetMetric) bool {
			return input.lineageSource != "" && m.Op != "sum" && m.Op != "ratio_of_sums"
		})
		if len(args.Steps[last].GroupBy) == 0 || len(steps[last].Metrics) == 0 ||
			slices.ContainsFunc(steps[:last], func(s mcpProcessStep) bool { return op(s) != "filter" && op(s) != "derive" && op(s) != "select" }) {
			return nil
		}
		total, err := executeMCPProcess("", input, mcpProcessDatasetArgs{Dataset: args.Dataset, Steps: steps, ctx: args.ctx})
		if err != nil || len(total.Rows) != 1 {
			return nil
		}
		columns, row.data = total.Columns, total.Rows[0]
	}
	for _, s := range args.Steps[last+1:] {
		switch op(s) {
		case "sort", "select", "window", "join":
		case "derive":
			if s.Expr == "" {
				continue
			}
			if out, next, _, err := processSingle(args.ctx, []processedRow{row}, columns, s); err == nil {
				row, columns = out[0], next
			}
		default:
			return nil
		}
	}
	out := map[string]*big.Rat{}
	for _, c := range p.Columns {
		if v, ok := parseMCPRat(row.data[c.Field]); ok && row.data[c.Field] != nil {
			out[c.Field] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// shareBases 是计算占比的基数：有整体值时用整体值；结果只含入选对象时用入选合计，此时占比不代表全部范围。
func shareBases(in conclusionDatasetInput) map[string]*big.Rat {
	if len(in.overall) > 0 || in.selection == "" || in.Partial {
		return in.overall
	}
	out := map[string]*big.Rat{}
	for _, c := range in.Columns {
		if !measureColumn(in, c) || identifier(c) || !additiveColumn(c.Field, c) {
			continue
		}
		sum := new(big.Rat)
		for _, row := range in.Rows {
			if v, ok := parseMCPRat(row[c.Field]); ok {
				sum.Add(sum, v)
			}
		}
		out[c.Field] = sum
	}
	return out
}

// configuredShares 找出规则已求出的占比列（列名以 shareSuffix 结尾）。它们的分母是结果筛选之前的全部对象。
func configuredShares(columns []engine.Column) []string {
	var out []string
	for _, c := range columns {
		if strings.HasSuffix(c.Field, shareSuffix(false)) || strings.HasSuffix(c.Field, shareSuffix(true)) {
			out = append(out, c.Field)
		}
	}
	return out
}

// overallShares 给出可相加的列中各行占整体的百分比，行序与结果一致。整体不等于各行之和的列（去重计数、均值）不给出。
func overallShares(in conclusionDatasetInput) map[string][]*big.Rat {
	bases := shareBases(in)
	if len(bases) == 0 || len(in.Rows) > overallShareRows {
		return nil
	}
	// 规则已按筛选之前的全部对象求出占比时，不再给出占入选合计的比例：两份占比分母不同，撰写时会用错（只剩一个对象时总是 100%）。
	if len(in.overall) == 0 && len(configuredShares(in.Columns)) > 0 {
		return nil
	}
	out := map[string][]*big.Rat{}
	for _, c := range in.Columns {
		whole := bases[c.Field]
		if whole == nil || whole.Sign() <= 0 || !additiveColumn(c.Field, c) {
			continue
		}
		sum, shares := new(big.Rat), make([]*big.Rat, 0, len(in.Rows))
		for _, row := range in.Rows {
			v, ok := parseMCPRat(row[c.Field])
			if !ok || v.Sign() < 0 {
				break
			}
			sum.Add(sum, v)
			shares = append(shares, new(big.Rat).Mul(new(big.Rat).Quo(v, whole), big.NewRat(100, 1)))
		}
		if len(shares) == len(in.Rows) && ratClose(sum, whole) {
			out[c.Field] = shares
		}
	}
	return out
}

// addOverall 把整体值与占比登记为可引用的数字，注明含义，核对归属时不会与某个对象的取值混淆。
func (l *numberLedger) addOverall(in conclusionDatasetInput, kind, prefix string) {
	name := func(c engine.Column) string {
		if c.Label != "" {
			return c.Label
		}
		return c.Field
	}
	shares := overallShares(in)
	if len(shares) > 0 {
		l.add(big.NewRat(100, 1), kind, prefix+"整体占比合计")
	}
	for _, c := range in.Columns {
		if v := in.overall[c.Field]; v != nil {
			before := len(l.entries)
			l.add(v, kind, fmt.Sprintf("%s整体「%s」", prefix, name(c)))
			l.mark(before, columnMarks(in.Rows, []engine.Column{c})[c.Field])
		}
		for i, v := range shares[c.Field] {
			l.add(v, kind, fmt.Sprintf("%s第 %d 行「%s」占合计的百分比", prefix, i+1, name(c)))
		}
	}
}

// configuredShareNotice 说明规则求出的占比列以什么为分母、撰写时如何引用。
func configuredShareNotice(columns []string) string {
	return "「" + strings.Join(columns, "」「") + "」是规则求出的占比，分母是筛选之前的全部对象：写占比时引用这些列并照列名写明基数，不要改算成占入选对象的比例。"
}

// overallContext 是返回给智能体的整体值与占比，数值按两位小数以内展示。没有可用值时返回 nil。
func overallContext(in conclusionDatasetInput) body {
	bases := shareBases(in)
	if len(bases) == 0 {
		return nil
	}
	values := body{}
	for field, v := range bases {
		values[field] = formatRatValue(roundRat(v, 4))
	}
	out := body{"values": values, "notice": "各对象合并后按同一口径重算的整体值，已登记为可引用的数字：写「整体」「合计」或与整体比较时直接使用，不要用各行平均代替，也无需再用 compute 计算。"}
	if len(in.overall) == 0 {
		out["notice"] = "values 只是入选对象的合计，不是全部范围的总数；已登记为可引用的数字，写「入选对象合计」及其占比时直接使用，无需再用 compute 计算。"
		if list := configuredShares(in.Columns); len(list) > 0 {
			out["notice"] = "values 只是入选对象的合计，不是全部范围的总数。" + configuredShareNotice(list)
		}
	}
	if shares := overallShares(in); len(shares) > 0 {
		shown := map[string][]string{}
		for field, list := range shares {
			for _, v := range list {
				shown[field] = append(shown[field], v.FloatString(2))
			}
		}
		out["sharePercent"] = shown
		out["shareNotice"] = "sharePercent 是各行占 values 的百分比，顺序与 rows 一致，同样可以直接引用。"
	}
	return out
}
