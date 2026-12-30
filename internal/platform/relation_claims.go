package platform

import (
	"cmp"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// 结论常概括两个指标的关系（「单均收入随订单规模扩大而递减」「毛利率与收入反向」）。每个数字都对，方向仍可能说反。
// 这里按完整结果逐对比较两列的方向，不依赖智能体的判断。

var (
	inverseRelation = regexp.MustCompile(`反向|负相关|反比|此消彼长|越[大高多][^，。；]{0,10}越[低小少]|越[低小少][^，。；]{0,10}越[高大多]|随[^，。；]{0,20}(?:扩大|增加|上升|提高|增多|变大|递增)而?(?:递减|下降|降低|减少|走低)|随[^，。；缩减降]{0,16}递减`)
	directRelation  = regexp.MustCompile(`同向|正相关|成正比|越[大高多][^，。；]{0,10}越[高大多]|随[^，。；]{0,20}(?:扩大|增加|上升|提高|增多|变大|递增)而?(?:递增|上升|提高|增加|走高)|随[^，。；缩减降]{0,16}递增`)
	strictRelation  = regexp.MustCompile(`依次|逐级|阶梯|递减|递增|完全|严格|越[大高多低小少][^，。；]{0,10}越`)
	scaleWord       = regexp.MustCompile(`规模|体量`)
	averageWord     = regexp.MustCompile(`均|单价|客单`)
	measureSuffix   = regexp.MustCompile(`(?:笔数|件数|数量|数|量|金额|额)$`)
)

// mentionedMeasures 找出句中提到的数值列。先匹配全名，再匹配去掉「数、量、额」的词干（「订单规模」对应「订单数」），
// 已匹配的文字不重复使用，避免「单均收入」同时算作「收入」。
func mentionedMeasures(in conclusionDatasetInput, line string) []engine.Column {
	type candidate struct {
		word string
		col  engine.Column
	}
	var words []candidate
	for _, c := range in.Columns {
		name := measureName(c)
		if name == "" || identifier(c) || !measureColumn(in, c) {
			continue
		}
		words = append(words, candidate{name, c})
		if stem := measureSuffix.ReplaceAllString(name, ""); stem != name && len([]rune(stem)) >= 2 {
			words = append(words, candidate{stem, c})
		}
	}
	slices.SortStableFunc(words, func(a, b candidate) int { return cmp.Compare(len(b.word), len(a.word)) })
	var out []engine.Column
	for _, w := range words {
		if !strings.Contains(line, w.word) {
			continue
		}
		line = strings.ReplaceAll(line, w.word, strings.Repeat("\x00", len(w.word)))
		if !slices.ContainsFunc(out, func(c engine.Column) bool { return c.Field == w.col.Field }) {
			out = append(out, w.col)
		}
	}
	return out
}

// relationMismatch 核对两个指标同向或反向的说法。写明「递减、越大越低」等严格关系时每一对都须符合；
// 笼统说「反向」时至少多数成对比较须符合。无法唯一确定两个指标时不判断。
func relationMismatch(inputs []conclusionDatasetInput, line string) string {
	inverse, direct := inverseRelation.MatchString(line), directRelation.MatchString(line)
	if inverse == direct || contraryRelation.MatchString(line) {
		return ""
	}
	for _, in := range inputs {
		if in.Partial || in.intermediate || len(in.Rows) < 3 || in.total > len(in.Rows) {
			continue
		}
		cols := mentionedMeasures(in, line)
		// 「规模」「体量」没有对应列名，可能指收入、销量等任一可相加的指标：逐个核对，只要有一个成立就不判错。
		pairs := [][2]engine.Column{}
		if len(cols) == 2 {
			pairs = append(pairs, [2]engine.Column{cols[0], cols[1]})
		} else if len(cols) == 1 && scaleWord.MatchString(line) {
			for _, c := range in.Columns {
				if measureColumn(in, c) && !identifier(c) && additiveColumn(c.Field, c) && c.Field != cols[0].Field && !averageWord.MatchString(measureName(c)) {
					pairs = append(pairs, [2]engine.Column{cols[0], c})
				}
			}
		}
		problem := ""
		for _, p := range pairs {
			agree, against, ok := relationPairs(in, p[0].Field, p[1].Field, inverse)
			if !ok || against < agree && !(strictRelation.MatchString(line) && against > 0) {
				problem = ""
				break
			}
			if problem == "" {
				problem = fmt.Sprintf("「%s」与「%s」并不符合所写的%s关系：%d 组两两比较中有 %d 组方向相反。请对照各对象的实际数值改写，或只说明最高、最低的对象。",
					measureName(p[0]), measureName(p[1]), map[bool]string{true: "反向", false: "同向"}[inverse], agree+against, against)
			}
		}
		if len(pairs) > 0 {
			return problem
		}
	}
	return ""
}

// relationPairs 逐对比较两列的方向，返回符合与不符合所称关系的对数；取值相同的对象不计。有空值时 ok 为假。
func relationPairs(in conclusionDatasetInput, x, y string, inverse bool) (agree, against int, ok bool) {
	var a, b []*big.Rat
	for _, r := range in.Rows {
		v, okV := parseMCPRat(r[x])
		w, okW := parseMCPRat(r[y])
		if !okV || !okW {
			return 0, 0, false
		}
		a, b = append(a, v), append(b, w)
	}
	for i := range a {
		for j := i + 1; j < len(a); j++ {
			product := a[i].Cmp(a[j]) * b[i].Cmp(b[j])
			if inverse {
				product = -product
			}
			if product > 0 {
				agree++
			} else if product < 0 {
				against++
			}
		}
	}
	return agree, against, true
}

// evaluateRelation 核对「某指标随另一指标递增或递减」的声明，判定标准与 relationMismatch 相同。
func (h *ruleConfigMCPHandler) evaluateRelation(c conclusionClaim) (claimVerdict, error) {
	if c.Op != "same" && c.Op != "opposite" || c.Measure == "" || c.AgainstMeasure == "" {
		return claimVerdict{}, fmt.Errorf("relation 须给出 measure、againstMeasure 两个字段与 op（same 同向，opposite 反向）")
	}
	in, err := h.claimRows(c)
	if err != nil {
		return claimVerdict{}, err
	}
	x, err := claimColumn(in, c.Measure)
	if err != nil {
		return claimVerdict{}, err
	}
	y, err := claimColumn(in, c.AgainstMeasure)
	if err != nil {
		return claimVerdict{}, err
	}
	if x.Field == y.Field || len(in.Rows) < 3 {
		return claimVerdict{}, fmt.Errorf("relation 须比较两个不同字段，且至少有 3 个对象")
	}
	agree, against, ok := relationPairs(in, x.Field, y.Field, c.Op == "opposite")
	if !ok {
		return claimVerdict{}, fmt.Errorf("两个字段须在每一行都有数值")
	}
	var rows []string
	for _, r := range in.Rows[:min(len(in.Rows), claimFactRows)] {
		rows = append(rows, fmt.Sprintf("%v／%v", r[x.Field], r[y.Field]))
	}
	return claimVerdict{OK: against == 0 && agree > 0 || agree > against && !strictRelation.MatchString(c.Quote),
		Fact: fmt.Sprintf("「%s」与「%s」各对象取值：%s；%d 组两两比较中 %d 组与「%s」不符", c.Measure, c.AgainstMeasure, strings.Join(rows, "，"), agree+against, against, map[string]string{"same": "同向", "opposite": "反向"}[c.Op])}, nil
}

// contraryRelation 排除否定与建议。
var contraryRelation = regexp.MustCompile(`并非|不是|没有|未呈|不存在|无法|不能|并不|是否|如果|假设`)

// selectionOf 说明一份结果只包含按规则入选的对象，供下游撰写与核对使用；包含全部对象时返回空串。
// upstream 是输入数据集已有的说明，grouped 表示输入的行已经是汇总后的对象。
func selectionOf(steps []processedStepLog, upstream string, grouped bool) string {
	var notes []string
	if upstream != "" {
		notes = append(notes, upstream)
	}
	for _, s := range expandSteps(steps) {
		switch {
		case s.Op == "aggregate":
			grouped = true
		case (s.Op == "limit" || s.Op == "filter" && grouped) && s.OutputRows < s.InputRows:
			how := "按汇总结果筛选（" + filterText(s) + "）"
			if s.Op == "limit" {
				how = "按排序截取"
			}
			notes = append(notes, fmt.Sprintf("%s，从 %d 个对象中保留 %d 个", how, s.InputRows, s.OutputRows))
		}
	}
	return strings.Join(notes, "；")
}

// filterText 用业务语言写出一步筛选的条件。
func filterText(s processedStepLog) string {
	join := "、"
	if s.Detail["match"] == "any" {
		join = " 或 "
	}
	var parts []string
	for _, c := range stepObjects(s.Detail["conditions"]) {
		if expr, ok := c["expr"].(string); ok {
			parts = append(parts, expr)
			continue
		}
		op := fmt.Sprint(c["op"])
		word := cmp.Or(opWords[op], op)
		if c["value"] == nil {
			parts = append(parts, fmt.Sprintf("%v %s", c["field"], word))
			continue
		}
		parts = append(parts, fmt.Sprintf("%v %s %s", c["field"], word, scopeValue(c["value"])))
	}
	return strings.Join(parts, join)
}

// scopeValue 写出条件取值，列表以顿号分隔。
func scopeValue(v any) string {
	items, ok := v.([]any)
	if !ok {
		return fmt.Sprint(v)
	}
	parts := make([]string, len(items))
	for i, item := range items {
		parts[i] = fmt.Sprint(item)
	}
	return strings.Join(parts, "、")
}

// scopeOf 汇总一份结果的取数范围：汇总之前的筛选条件，如期间与排除的渠道。结果表里往往已没有这些字段，
// 不随数据交给下游时，主题只能写成「未标注期间」，或把不同范围的数字放在一起比较。
func scopeOf(steps []processedStepLog, upstream string, grouped bool) string {
	var notes []string
	if upstream != "" {
		notes = append(notes, upstream)
	}
	for _, s := range expandSteps(steps) {
		if s.Op == "aggregate" {
			grouped = true
		}
		if s.Op != "filter" || grouped {
			continue
		}
		if text := filterText(s); text != "" {
			notes = append(notes, text)
		}
	}
	return strings.Join(notes, "，")
}

// selectionNotice 是随数据集合交给撰写者的说明。规则已求出占比时指明引用该列，它的分母不是入选对象。
func selectionNotice(note string, columns []engine.Column) string {
	if list := configuredShares(columns); len(list) > 0 {
		return note + "。行合计只代表入选对象。" + configuredShareNotice(list)
	}
	return note + "。行合计与占比只代表入选对象，写占比时须说明基数是入选对象，不能写成全部范围。"
}

var (
	shareBase      = regexp.MustCompile(`占([^，。；（）()%]{2,24}?)(?:的)?(?:约|近)?\s*([0-9]+(?:\.[0-9]+)?)\s*[%％]`)
	shareBaseAfter = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)\s*[%％]\s*的([^，。；（）()%]{2,24}?)(?:收入|金额|销售额|销量|费用|成本|利润|预算|订单)`)
	// selectedWords 表示文字已说明基数只是入选对象。
	selectedWords = regexp.MustCompile(`入选|上榜|重点|保留|达标|上述|以上|这些|前[0-9一二两三四五六七八九十]|[0-9一二两三四五六七八九十]+\s*[个大条类]|组合|名单`)
	// plainBase 去掉后为空，说明基数只写了「合计」「总收入」一类泛称，沿用上文范围，不算写错。
	plainBase = regexp.MustCompile(`合计|总计|总|营业|收入|销售额|金额|费用|利润|订单|其|的|比|\s`)
)

// partialShareProblem 找出把「入选对象合计」当成全部总数的占比：数值等于某些对象占入选合计的比例，基数却写成整体范围。
func partialShareProblem(inputs []conclusionDatasetInput, line string) string {
	check := func(base, figure string) string {
		if selectedWords.MatchString(base) || plainBase.ReplaceAllString(base, "") == "" {
			return ""
		}
		n := extractNumbers(figure+"%", false)
		if len(n) != 1 {
			return ""
		}
		partial := ""
		for _, t := range derivedTables(inputs) {
			rows, groups := t.named(line)
			for _, i := range rows {
				groups = append(groups, []int{i})
			}
			groups = append(groups, subsets(rows)...)
			for _, c := range t.measures {
				if !additiveColumn(c.Field, c) {
					continue
				}
				total := new(big.Rat)
				for i := range t.in.Rows {
					if v, ok := t.value(i, c); ok {
						total.Add(total, v)
					}
				}
				if total.Sign() <= 0 {
					continue
				}
				for _, pick := range groups {
					sum := new(big.Rat)
					for _, i := range pick {
						if v, ok := t.value(i, c); ok {
							sum.Add(sum, v)
						}
					}
					share, _ := new(big.Rat).Mul(new(big.Rat).Quo(sum, total), big.NewRat(100, 1)).Float64()
					if !displays(n[0], share) {
						continue
					}
					if t.in.selection == "" {
						return "" // 另一份完整结果也支持这个占比
					}
					partial = t.in.selection
				}
			}
		}
		if partial == "" {
			return ""
		}
		return fmt.Sprintf("「%s%%」的基数只是入选对象的合计（%s），不是「%s」的全部。请把基数写成入选的这些对象，或改用完整范围的总数重新计算。", figure, partial, strings.TrimSpace(base))
	}
	for _, m := range shareBase.FindAllStringSubmatch(line, -1) {
		if problem := check(m[1], m[2]); problem != "" {
			return problem
		}
	}
	for _, m := range shareBaseAfter.FindAllStringSubmatch(line, -1) {
		if problem := check(m[2], m[1]); problem != "" {
			return problem
		}
	}
	return ""
}
