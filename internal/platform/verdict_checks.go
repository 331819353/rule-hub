package platform

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"rulehub/internal/engine"
)

// 本文件在编排阶段检查几类能执行、却与规则不符的判定写法，要求智能体改正后再提交：
//   - 用取整后的字段判断阈值：-0.49% 取整为 0，「同比小于 0」因此漏报；
//   - 文案中的数值没有单位：「利润同比-3」应为「利润同比-3%」；
//   - 关联一行也没有匹配：带入的字段全部为空，依赖它们的条件永远不成立；
//   - 未命中时的取值写成文字 "null"，会被当作文案输出；
//   - 把甲指标的计算套用到乙指标的数据集上：用材料毛利率算出「费用率降幅」，会误报费用率优化。
//   - 对名称取最大值：把前两名的名称汇总成一个时，留下的是字符顺序靠后的，而不是名次靠前的；
//   - 箭头后面带负号：「↓-1.95%」重复表达了方向，应为「↓1.95%」；
//   - 并列的各项中有一项只剩数值：「甲增量5800万、1.1亿、丙3100万」看不出 1.1 亿属于谁。
//
// 只检查新的编排，不参与已发布链路的运行核验，以免既有服务因此中断；重新编排时会一并改正。

var (
	// roundBeforeJudging 匹配规则明确要求先取整再计算或判断的写法，例如「取整后大于 0」「用两位小数的转化率相减」。
	// 只说展示时取整的（「四舍五入取整并保留正负号」「取整后的非负值」）不算。
	roundBeforeJudging = regexp.MustCompile(`(?:取整|舍入|四舍五入|位小数|展示精度)[^，。；;\n]{0,4}(?:后|再|的)[^。；;\n]{0,16}(?:判断|判定|比较|计算|相减|相除|大于|小于|等于|超过|低于|高于|不足|达到|为负|为正|≥|≤|>|<|减|除以)`)
	// percentFollows 匹配百分数后应有的单位。
	percentFollows = regexp.MustCompile(`^\s*(?:%|％|个?百分点|(?i:pct|pp)\b)`)
	// percentRule 匹配规则按百分数或百分点计量的说法。
	percentRule = regexp.MustCompile(`百分点|百分数`)
	// percentAhead 匹配写在数值前面的单位，例如「同比(%)：」。
	percentAhead = regexp.MustCompile(`[(（][^()（）]*(?:%|％|百分点)[^()（）]*[)）][^，。；]{0,4}$`)
	// unitAhead 匹配数值前已写明单位或本来就没有单位的情形，例如「金额（万元）：」「第3」「排名3」。
	unitAhead = regexp.MustCompile(`(?:[(（](?:千|百|万|百万|千万|亿)?元[)）][^，。；]{0,4}|第|排名|名次|编号|编码)$`)
	// unitDemanded 匹配规则要求金额写出单位的说法。
	unitDemanded = regexp.MustCompile(`单位[^，。；;\n]{0,6}(?:带出|写明|写出|标注|保留)|(?:须|需|应|要)?带(?:上|出)?(?:金额|数值)?单位|以(?:千|百|万|百万|千万|亿)?元为单位`)
	// unitDeclined 匹配规则要求不写单位的说法，此时不检查。
	unitDeclined = regexp.MustCompile(`(?:不|无需|不用|不要|禁止|省略)(?:再)?(?:带|加|写|标注|显示|展示|输出)?(?:出)?(?:单位|%|％|百分号)`)
)

var (
	// arrowEnd 匹配以箭头结尾的文字，数值紧跟其后。
	arrowEnd = regexp.MustCompile(`[↑↓]\s*$`)
	// arrowMinus 匹配箭头后紧跟负号的数值。
	arrowMinus = regexp.MustCompile(`([↑↓])(\s*(?:<[^<>]*>\s*)*)[-−－](\d)`)
)

// signedArrow 返回文案中写在箭头之后、却可能为负的字段。箭头已表示方向，数值须取绝对值。
// 同一步骤把同一数值分别写在「↑」「↓」之后时必有一方为负；其余按本次结果是否出现负号判断。
func signedArrow(step processedStepLog, p *processedDataset) string {
	values := []any{step.Detail["default"]}
	cases, _ := step.Detail["cases"].([]body)
	for _, one := range cases {
		values = append(values, one["value"])
	}
	after := map[string]string{}
	first := ""
	for _, value := range values {
		parts, err := parseCaseValue(value, func(name string) (string, bool) { return name, !strings.Contains(name, "{") })
		if err != nil {
			continue
		}
		for i := 1; i < len(parts); i++ {
			if parts[i].text != "" || !arrowEnd.MatchString(parts[i-1].text) {
				continue
			}
			name := parts[i].field
			if name == "" {
				name = "算式"
			}
			if first == "" {
				first = name
			}
			arrow := "↓"
			if strings.HasSuffix(strings.TrimSpace(parts[i-1].text), "↑") {
				arrow = "↑"
			}
			if !strings.Contains(after[name], arrow) {
				after[name] += arrow
			}
			// 算式各不相同，只按结果判断；已取绝对值的字段两个方向都可以用。
			if parts[i].field != "" && len(after[name]) > len("↑") && !absoluteField(p, name) {
				return name
			}
		}
	}
	field, _ := step.Detail["field"].(string)
	if first != "" && slices.ContainsFunc(p.Rows, func(row body) bool { return arrowMinus.MatchString(cellText(row[field])) }) {
		return first
	}
	return ""
}

// absoluteField 判断字段是否由取绝对值的算式得出。
func absoluteField(p *processedDataset, field string) bool {
	return slices.ContainsFunc(expandSteps(p.Steps), func(s processedStepLog) bool {
		expr, _ := s.Detail["expr"].(string)
		return s.Op == "derive" && s.Detail["field"] == field && strings.Contains(expr, "abs(")
	})
}

// nameSeparators 是数据集名称中分隔指标与范围的符号，例如「费用率-国内」。
var nameSeparators = regexp.MustCompile(`[-－—–·_/|\s]+`)

// fieldTrait 记录一个字段的数值性质。
type fieldTrait struct {
	rounded bool // 已取整，不再是原始精度
	percent bool // 以百分数计，例如乘过 100 的比率
	scaled  bool // 乘过 100 但看不出是比率，规则按百分点计时才算百分数
	number  bool // 由算式得出，一定是数值
	bare    bool // 文案字段：至少一个分支以数值开头，没有写明说的是什么
	labeled bool // 文案字段：至少一个分支在数值之前写了名称
}

// verdictProblems 逐份检查加工结果的步骤，返回需要改正的写法。同一套步骤用于多个数据集时只报告一次。
// processed 须按生成顺序排列，后面的结果可能引用前面的字段。inputs 是原始数据集，用来判断关联的一方是否本来就没有数据。
func verdictProblems(processed []*processedDataset, cards []logicCardRef, inputs []conclusionDatasetInput) []string {
	sizes := map[string]int{}
	for _, in := range inputs {
		sizes[in.ID] = len(in.Rows)
	}
	rules := map[string]string{}
	for _, card := range cards {
		rules[card.ID] = card.Card.Instruction
	}
	known := map[string]map[string]fieldTrait{}
	var out []string
	for _, p := range processed {
		// 接在另一份结果之后的步骤沿用其字段性质；数据集原有的字段只看登记的单位。
		traits := map[string]fieldTrait{}
		for field, trait := range known[p.Input] {
			traits[field] = trait
		}
		for _, c := range p.Columns {
			if _, ok := traits[c.Field]; !ok && c.Unit == "%" {
				traits[c.Field] = fieldTrait{percent: true}
			}
		}
		for _, step := range expandSteps(p.Steps) {
			var text []string
			for _, ref := range ruleRefs(step.RuleRef) {
				text = append(text, rules[ref])
			}
			rule := strings.Join(text, "\n")
			where := fmt.Sprintf("步骤「%s」第 %d 步", recipeOf(p.Name), step.Index)
			if !roundBeforeJudging.MatchString(rule) {
				if field := roundedCondition(step, p.Columns, traits); field != "" {
					out = append(out, fmt.Sprintf("%s用取整后的「%s」判断条件：接近界限的数值会因取整而误判，例如 -0.4 取整为 0 后不再小于 0。先用一个字段算出未取整的数值，条件引用它；取整后的字段只用于文案。", where, field))
				}
			}
			if keys := unmatchedJoin(step, sizes); keys != "" {
				out = append(out, fmt.Sprintf("%s按「%s」关联，%d 行没有一行匹配，带入的字段全部为空，依赖它们的条件永远不成立。去掉两边取值本来就不同的键（如指标编码、指标名称）；两边各只有一行时，只按相同的常量字段关联。", where, keys, step.InputRows))
			}
			if other := misappliedMetric(step, p, cards, inputs); other != "" {
				out = append(out, fmt.Sprintf("%s在数据集「%s」上计算「%v」，用的却是该数据集自己的数值，应取自「%s」。这套步骤的 datasets 只填「%s」这类数据集；两个指标都要用时，各写一套步骤再用 join 合并。",
					where, p.SourceName, step.Detail["field"], other, other))
			}
			if field := signedArrow(step, p); field != "" {
				out = append(out, fmt.Sprintf("%s的文案把「%s」写在箭头之后，数值为负时会写成「↓-3%%」。箭头已表示方向，先用 abs 取绝对值再写入文案。", where, field))
			}
			if names, _ := step.Detail[namePickKey].([]string); len(names) > 0 {
				out = append(out, fmt.Sprintf("%s对名称取最大或最小值得到「%s」，同一组内有多个不同名称，留下的只是字符顺序靠后或靠前的一个，会写错对象。需要第几名的名称时，先用 window 的 row_number 算名次，再为每个名次各写一个 cases 字段（名次等于 1 时取「{名称}」，否则为空），分别汇总后在文案中依次写出。", where, strings.Join(names, "、")))
			}
			for _, field := range unlabeledItems(step, p, traits) {
				out = append(out, fmt.Sprintf("%s的文案中，「%s」会只写出数值，前面没有说明是哪一项，读者看不出数值属于谁。按规则原文在每个分支都写上该项的名称，正值与负值的分支都要写，例如「甲贡献{金额}」「甲负贡献{金额}」；或在引用处的前面写上名称。", where, field))
			}
			if nullText(step) {
				out = append(out, where+"把取值写成了文字 null，会被当作文案输出。不需要文字时写空字符串，或省略 default。")
			}
			if !unitDeclined.MatchString(rule) {
				for _, miss := range unitMisses(step, traits, p, rule) {
					if miss.percent {
						out = append(out, fmt.Sprintf("%s的文案中，「%s」是百分数，后面没有写「%%」：写成「{%s}%%」。", where, miss.field, miss.field))
					} else {
						out = append(out, fmt.Sprintf("%s的文案中，「%s」后面没有单位，而规则要求带出单位：按规则写明的单位补在数值后面，不要另行换算。", where, miss.field))
					}
				}
			}
			applyTraits(step, p.Columns, traits, known)
		}
		known[p.ID], sizes[p.ID] = traits, len(p.Rows)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// unmatchedJoin 返回一行也没有匹配的关联所用的键。任一方本来就没有数据时不算写错，返回空串。
func unmatchedJoin(step processedStepLog, sizes map[string]int) string {
	if step.Op != "join" || step.InputRows == 0 {
		return ""
	}
	with, _ := step.Detail["with"].(string)
	matched, ok := step.Detail["matchedRows"].(int)
	if !ok || matched > 0 || sizes[with] == 0 {
		return ""
	}
	on, _ := step.Detail["on"].([]body)
	var keys []string
	for _, k := range on {
		keys = append(keys, fmt.Sprint(k["left"]))
	}
	return strings.Join(keys, "、")
}

// misappliedMetric 找出用错数据集的计算：新字段以另一个数据集的指标命名，数值却取自本数据集。返回应取数的数据集名称。
// 只在同一规则适用的两个数据集名称仅有一段不同时判断（「费用率-国内」与「材料毛利率-国内」），
// 已合并其他数据集的结果、不含数值的标签与关联键不检查。
func misappliedMetric(step processedStepLog, p *processedDataset, cards []logicCardRef, inputs []conclusionDatasetInput) string {
	field, _ := step.Detail["field"].(string)
	if step.Op != "derive" || field == "" || len(p.JoinedNames) > 0 || !readsNumber(step, p) {
		return ""
	}
	for _, ref := range ruleRefs(step.RuleRef) {
		at := slices.IndexFunc(cards, func(c logicCardRef) bool { return c.ID == ref })
		if at < 0 || !slices.Contains(cards[at].Datasets, p.Source) {
			continue
		}
		for _, in := range inputs {
			if in.ID == p.Source || !slices.Contains(cards[at].Datasets, in.ID) {
				continue
			}
			own, other := differingPart(p.SourceName, in.Name)
			if utf8.RuneCountInString(other) < 2 || !strings.Contains(field, other) || strings.Contains(field, own) || strings.Contains(own, other) {
				continue
			}
			// 本数据集自带该指标的列时，取数没有问题。
			if slices.ContainsFunc(p.Columns, func(c engine.Column) bool {
				return c.Field != field && strings.Contains(c.Label+"|"+c.Field, other) && !derivedIn(p, c.Field)
			}) {
				continue
			}
			return in.Name
		}
	}
	return ""
}

// differingPart 返回两个数据集名称中唯一不同的一段；段数不同或有多段不同时返回空串。
func differingPart(a, b string) (string, string) {
	left, right := nameSeparators.Split(a, -1), nameSeparators.Split(b, -1)
	if len(left) != len(right) || len(left) < 2 {
		return "", ""
	}
	var own, other string
	for i := range left {
		if left[i] == right[i] {
			continue
		}
		if own != "" {
			return "", ""
		}
		own, other = left[i], right[i]
	}
	return own, other
}

// derivedIn 判断字段是否由加工步骤算出，而不是数据集原有的列。
func derivedIn(p *processedDataset, field string) bool {
	return slices.ContainsFunc(expandSteps(p.Steps), func(s processedStepLog) bool { return s.Op == "derive" && s.Detail["field"] == field })
}

// readsNumber 判断一个派生步骤是否用到数值字段。结果没有行时不会产生文案，视为没有用到。
func readsNumber(step processedStepLog, p *processedDataset) bool {
	if len(p.Rows) == 0 {
		return false
	}
	raw, err := json.Marshal(step.Detail)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(p.Columns, func(c engine.Column) bool {
		if c.Field == step.Detail["field"] || !strings.Contains(string(raw), "{"+c.Field+"}") && !strings.Contains(string(raw), `"field":"`+c.Field+`"`) {
			return false
		}
		return slices.ContainsFunc(p.Rows, func(row body) bool {
			_, ok := new(big.Rat).SetString(fmt.Sprint(row[c.Field]))
			return ok
		})
	})
}

// itemList 匹配并列的各项中夹着一项只有数值、而它后面的一项写有名称的写法，例如「甲增量◆万、◆、丙◆万」。
// ◆ 代表引用的数值；前一项也须写有名称，「同比为◆、◆」这类统一在前面说明的写法不算。
var itemList = regexp.MustCompile(`\p{Han}[^、，。；：◆]*◆[^、，。；：◆]*、$`)

// nextLabeled 匹配同一并列中后面紧接着写有名称的一项。
var nextLabeled = regexp.MustCompile(`^[^、，。；：◆]*、\s*\p{Han}`)

// listedTogether 匹配在前面统一说明各项名称的写法，此时后面只列数值是正常的。
var listedTogether = regexp.MustCompile(`分别|依次|各为`)

// stepValues 返回分类步骤的全部取值模板，含未命中时的取值。解析失败的取值略过。
func stepValues(step processedStepLog) [][]casePart {
	values := []any{step.Detail["default"]}
	cases, _ := step.Detail["cases"].([]body)
	for _, one := range cases {
		values = append(values, one["value"])
	}
	var out [][]casePart
	for _, value := range values {
		if parts, err := parseCaseValue(value, func(name string) (string, bool) { return name, !strings.Contains(name, "{") }); err == nil && len(parts) > 0 {
			out = append(out, parts)
		}
	}
	return out
}

// numericField 判断字段是否为数值：由算式得出，或原始列登记为数值类型。
func numericField(name string, columns []engine.Column, traits map[string]fieldTrait) bool {
	return traits[name].number || slices.ContainsFunc(columns, func(c engine.Column) bool {
		return c.Field == name && slices.Contains([]string{"decimal", "number", "integer"}, c.Type)
	})
}

// labelTrait 判断文案字段的各分支在第一个数值之前是否写了名称。
// 分支以另一个文案字段开头时沿用那个字段的性质；开头引用的是名称等文字时视为已写名称。
func labelTrait(step processedStepLog, columns []engine.Column, traits map[string]fieldTrait) fieldTrait {
	var out fieldTrait
	for _, parts := range stepValues(step) {
		first := parts[0]
		if first.text != "" && !strings.ContainsFunc(first.text, unicode.IsLetter) && len(parts) > 1 {
			first = parts[1] // 开头只有「↑」「+」等符号
		}
		trait := traits[first.field]
		switch {
		case first.text != "":
			out.labeled = true
		case first.node != nil || numericField(first.field, columns, traits):
			out.bare = true
		case trait.bare || trait.labeled:
			out.bare, out.labeled = out.bare || trait.bare, out.labeled || trait.labeled
		default:
			out.labeled = true
		}
	}
	return out
}

// unlabeledItems 找出文案中会只剩数值、看不出属于哪一项的引用。两种情形：
//   - 引用的文案字段有的分支写了名称、有的没写，而引用处前面就是顿号、逗号或分号；
//   - 并列的各项中，前后两项都写有名称，夹在中间的一项只有数值。
func unlabeledItems(step processedStepLog, p *processedDataset, traits map[string]fieldTrait) []string {
	var out []string
	for _, parts := range stepValues(step) {
		// 数值统一记作 ◆，便于按标点判断各项的写法。
		var before strings.Builder
		for i, part := range parts {
			if part.text != "" {
				before.WriteString(part.text)
				continue
			}
			ahead := strings.TrimSpace(before.String())
			before.WriteString("◆")
			trait := traits[part.field]
			bare := part.node != nil || trait.bare || numericField(part.field, p.Columns, traits)
			clause := ahead[strings.LastIndexAny(ahead, "。；：\n")+1:]
			if !bare || listedTogether.MatchString(clause) {
				continue
			}
			mixed := trait.bare && trait.labeled && slices.ContainsFunc([]string{"、", "，", "；"}, func(mark string) bool { return strings.HasSuffix(ahead, mark) })
			after := ""
			for _, next := range parts[i+1:] {
				if after += next.text; next.text == "" {
					after += "◆"
				}
			}
			if name := cmp.Or(part.field, "算式"); (mixed || itemList.MatchString(ahead) && nextLabeled.MatchString(after)) && !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}

// nullText 判断分类步骤的取值是否写成了文字 null。
func nullText(step processedStepLog) bool {
	isNull := func(v any) bool {
		text, ok := v.(string)
		return ok && slices.Contains([]string{"null", "nil", "none"}, strings.ToLower(strings.TrimSpace(text)))
	}
	cases, _ := step.Detail["cases"].([]body)
	return len(cases) > 0 && (isNull(step.Detail["default"]) || slices.ContainsFunc(cases, func(c body) bool { return isNull(c["value"]) }))
}

// applyTraits 按一个步骤更新字段性质。
func applyTraits(step processedStepLog, columns []engine.Column, traits map[string]fieldTrait, known map[string]map[string]fieldTrait) {
	switch step.Op {
	case "derive":
		field, _ := step.Detail["field"].(string)
		if node := stepExpr(step, columns); node != nil {
			trait := exprTrait(node, traits)
			trait.number = true
			traits[field] = trait
		} else if field != "" {
			if trait := labelTrait(step, columns, traits); trait.bare || trait.labeled {
				traits[field] = trait
			}
		}
	case "aggregate":
		// 汇总后只剩分组列与指标列；取最大、最小或平均不改变百分数的性质。
		next := map[string]fieldTrait{}
		if groups, ok := step.Detail["groupBy"].([]string); ok {
			for _, f := range groups {
				next[f] = traits[f]
			}
		}
		metrics, _ := step.Detail["metrics"].([]body)
		for _, m := range metrics {
			alias, _ := m["alias"].(string)
			field, _ := m["field"].(string)
			switch m["op"] {
			case "max", "min":
				next[alias] = traits[field]
			case "avg":
				next[alias] = fieldTrait{percent: traits[field].percent}
			}
		}
		clear(traits)
		for f, t := range next {
			traits[f] = t
		}
	case "join":
		with, _ := step.Detail["with"].(string)
		if names, ok := step.Detail["fields"].(map[string]string); ok {
			for from, to := range names {
				traits[to] = known[with][from]
			}
		}
	}
}

// exprTrait 推断算式结果的性质：取整、取绝对值、变号与照搬保留性质，比率乘 100 得到百分数。
func exprTrait(node mcpExprNode, traits map[string]fieldTrait) fieldTrait {
	switch n := node.(type) {
	case mcpExprField:
		return traits[n.field]
	case mcpExprNegate:
		return exprTrait(n.inner, traits)
	case mcpExprBinary:
		left, right := exprTrait(n.left, traits), exprTrait(n.right, traits)
		switch n.op {
		case '+', '-':
			return fieldTrait{percent: left.percent && right.percent}
		case '*':
			if isHundred(n.right) {
				return fieldTrait{percent: dividesFields(n.left), scaled: true}
			}
			if isHundred(n.left) {
				return fieldTrait{percent: dividesFields(n.right), scaled: true}
			}
		case '/':
			// 「差额 * 100 / 同期」与先除后乘相同。
			if m, ok := n.left.(mcpExprBinary); ok && m.op == '*' && (isHundred(m.left) || isHundred(m.right)) && hasField(n.right) {
				return fieldTrait{percent: true}
			}
		}
	case mcpExprCall:
		switch n.name {
		case "pct", "growth":
			return fieldTrait{percent: true}
		case "abs", "round":
			if len(n.args) > 0 {
				trait := exprTrait(n.args[0], traits)
				trait.rounded = trait.rounded || n.name == "round" && hasField(n.args[0])
				return trait
			}
		case "if":
			if len(n.args) == 3 {
				a, b := exprTrait(n.args[1], traits), exprTrait(n.args[2], traits)
				return fieldTrait{rounded: a.rounded || b.rounded, percent: a.percent || b.percent, scaled: a.scaled || b.scaled}
			}
		}
	}
	return fieldTrait{}
}

// isHundred 判断节点是否为常数 100。
func isHundred(node mcpExprNode) bool {
	n, ok := node.(mcpExprNumber)
	return ok && n.value.Cmp(big.NewRat(100, 1)) == 0
}

// hasField 判断算式是否引用了字段。
func hasField(node mcpExprNode) bool {
	found := false
	walkExpr(node, func(n mcpExprNode) {
		if _, ok := n.(mcpExprField); ok {
			found = true
		}
	})
	return found
}

// dividesFields 判断算式中是否有以字段为除数的除法，即结果是比率。元换算为分这类乘 100 不含除法，不算百分数。
func dividesFields(node mcpExprNode) bool {
	found := false
	walkExpr(node, func(n mcpExprNode) {
		if b, ok := n.(mcpExprBinary); ok && b.op == '/' && hasField(b.right) {
			found = true
		}
	})
	return found
}

// roundedCondition 返回步骤条件中用来与界限比较的取整字段，没有时返回空串。
func roundedCondition(step processedStepLog, columns []engine.Column, traits map[string]fieldTrait) string {
	found := ""
	// side 查出比较一侧用到的取整结果：直接写在条件里的 round(...) 与已取整的字段都算。
	side := func(node mcpExprNode) {
		walkExpr(node, func(n mcpExprNode) {
			switch x := n.(type) {
			case mcpExprField:
				if found == "" && traits[x.field].rounded {
					found = x.field
				}
			case mcpExprCall:
				if found == "" && x.name == "round" && hasField(x) {
					found = "round(…)"
				}
			}
		})
	}
	expr := func(text string) {
		node := stepExpr(processedStepLog{Detail: body{"expr": text}}, columns)
		if node == nil {
			return
		}
		walkExpr(node, func(n mcpExprNode) {
			if c, ok := n.(mcpExprCompare); ok {
				side(c.left)
				side(c.right)
			}
		})
	}
	conditions := func(conds []body) {
		for _, c := range conds {
			if text, _ := c["expr"].(string); text != "" {
				expr(text)
				continue
			}
			field, _ := c["field"].(string)
			switch c["op"] {
			case "gt", "gte", "lt", "lte", "eq", "ne":
				if found == "" && traits[field].rounded {
					found = field
				}
			}
		}
	}
	conds, _ := step.Detail["conditions"].([]body)
	conditions(conds)
	cases, _ := step.Detail["cases"].([]body)
	for _, one := range cases {
		when, _ := one["when"].([]body)
		conditions(when)
	}
	if text, _ := step.Detail["expr"].(string); text != "" {
		expr(text)
	}
	return found
}

// unitMiss 是文案中一处缺少单位的数值。
type unitMiss struct {
	field   string
	percent bool
}

// unitMisses 找出文案中全部缺少单位的数值，一次报齐，避免逐处退回。
// 百分数一律须写单位；其他数值只在规则写明要带单位时检查，因为计数、分值等常常不需要。
func unitMisses(step processedStepLog, traits map[string]fieldTrait, p *processedDataset, rule string) []unitMiss {
	var out []unitMiss
	values := []any{step.Detail["default"]}
	cases, _ := step.Detail["cases"].([]body)
	for _, one := range cases {
		values = append(values, one["value"])
	}
	numeric := func(name string) bool {
		return traits[name].number || slices.ContainsFunc(p.Columns, func(c engine.Column) bool {
			return c.Field == name && slices.Contains([]string{"decimal", "number", "integer"}, c.Type)
		})
	}
	demanded := unitDemanded.MatchString(rule)
	for _, value := range values {
		parts, err := parseCaseValue(value, func(name string) (string, bool) { return name, !strings.Contains(name, "{") })
		if err != nil || !slices.ContainsFunc(parts, func(part casePart) bool { return strings.ContainsFunc(part.text, unicode.IsLetter) }) {
			continue // 整段引用另一字段，不是文案
		}
		for i, part := range parts {
			if part.text != "" {
				continue
			}
			before, after := "", ""
			if i > 0 {
				before = parts[i-1].text
			}
			if i+1 < len(parts) {
				after = parts[i+1].text
			}
			name, trait, number := part.field, traits[part.field], numeric(part.field)
			if part.node != nil {
				name, trait, number = "算式", exprTrait(part.node, traits), true
			}
			switch {
			case trait.percent || trait.scaled && percentRule.MatchString(rule):
				if !percentFollows.MatchString(after) && !percentAhead.MatchString(before) {
					out = append(out, unitMiss{name, true})
				}
			case number && demanded && !unitAhead.MatchString(before):
				// 数值之后紧跟标点或已到末尾，说明没有写单位。
				next, _ := utf8.DecodeRuneInString(strings.TrimLeft(after, " "))
				if after == "" || !unicode.IsLetter(next) && next != '%' && next != '％' {
					out = append(out, unitMiss{field: name})
				}
			}
		}
	}
	return out
}
