package platform

import (
	"math/big"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"rulehub/internal/engine"
)

// 智能体撰写正文时，金额有时漏写「元」，小数位数也前后不一（82,878.6、135,859、41,988.80）。数值本身有出处，
// 不必退回重写：能与「元」列的数值精确对应的，由平台补上单位与小数，不改变数值。对不上或同时可能是其他指标的保持原样。

// moneyDerivedRows 是推算两两差额与合计的行数上限，超过时只收录单元格、整列合计与平均。
const moneyDerivedRows = 60

var (
	// moneyToken 依次匹配标签、字符实体与数字，标签和实体中的数字不处理。
	moneyToken = regexp.MustCompile(`<[^>]*>|&#?\w+;|` + numberPattern.String())
	// moneyEnds 匹配数字之后可以补单位的内容。后面是量词或其他单位时不补。
	moneyEnds = regexp.MustCompile(`^(?:$|[，。；、：！？,;:!?（()）】」』—–~～\-]|至|到|和|与|及|不等|居|位居|位列|为|的|最|占|区间|之间|左右|以上|以下|比|高于|低于)`)
	// moneyUnitNoted 表示文字中已另行注明单位。
	moneyUnitNoted = regexp.MustCompile(`[（(][^）)]*元[）)]|单位\s*[：:为]`)
	// moneyUnitHidden 与 moneyDecimalsSet 匹配作者对单位和小数位数的要求，此时以作者的要求为准。
	moneyUnitHidden  = regexp.MustCompile(`(?:不要|不用|不需要|不需|不必|无需|不得|不|省略|去掉)(?:再)?(?:带|写|标|加|显示|展示|注明|标注|出现)?(?:金额)?单位`)
	moneyDecimalsSet = regexp.MustCompile(`小数|取整|整数|(?:保留|精确)[^，。；\n]{0,8}(?:位|元|角|分)`)
	yuanHeader       = regexp.MustCompile(`(?:^|[^千万亿/／])元(?:$|[^/／每])`)
)

// moneyFigures 收录可识别为金额的数值，按保留 0、1、2 位小数的写法索引。
type moneyFigures struct {
	yuan, other [3]map[string]bool
	// places 是应统一的小数位数；金额都是整数时为 0。
	places int
	// unit 表示可以补写单位。
	unit bool
}

// newMoneyFigures 由正式结果的「元」列推出金额，其他数值列用于排除可能混淆的数值。texts 是作者写明的要求。
// 作者要求用万元、亿元展示，或没有金额列时返回 nil。
func newMoneyFigures(inputs []conclusionDatasetInput, texts []string) *moneyFigures {
	all := simplify(strings.Join(texts, "\n"))
	if largeUnitShown.MatchString(all) && !requiresYuan(texts...) {
		return nil
	}
	m := &moneyFigures{unit: !moneyUnitHidden.MatchString(all)}
	for d := range m.yuan {
		m.yuan[d], m.other[d] = map[string]bool{}, map[string]bool{}
	}
	inputs, _ = namedInputs(inputs, nil)
	fraction := false
	for _, in := range inputs {
		for _, c := range in.Columns {
			if identifier(c) || epoch(c) || !measureColumn(in, c) {
				continue
			}
			into := &m.other
			if moneyMagnitude(c.Unit) == 1 {
				into = &m.yuan
				fraction = fraction || slices.ContainsFunc(in.Rows, func(row body) bool {
					v, ok := parseMCPRat(row[c.Field])
					return ok && !v.IsInt()
				})
			}
			for _, v := range columnFigures(in, c) {
				for d := range into {
					into[d][new(big.Rat).Abs(v).FloatString(d)] = true
				}
			}
		}
	}
	if len(m.yuan[2]) == 0 {
		return nil
	}
	// 没有写明小数位数时，金额统一保留两位；写明「保留两位」同样适用，其他要求由智能体按原文执行。
	if fraction && (!moneyDecimalsSet.MatchString(all) || twoPlaces.MatchString(all)) {
		m.places = 2
	}
	return m
}

// columnFigures 列出一列的单元格、整体值、合计与平均，以及行间差额、两两合计、前几名合计和分组合计。
func columnFigures(in conclusionDatasetInput, c engine.Column) []*big.Rat {
	var cells []*big.Rat
	groups := map[string]map[string]*big.Rat{}
	for _, row := range in.Rows {
		v, ok := parseMCPRat(row[c.Field])
		if !ok {
			continue
		}
		cells = append(cells, v)
		for _, by := range in.Columns {
			if key, ok := row[by.Field].(string); ok && by.Field != c.Field {
				if groups[by.Field] == nil {
					groups[by.Field] = map[string]*big.Rat{}
				}
				if groups[by.Field][key] == nil {
					groups[by.Field][key] = new(big.Rat)
				}
				groups[by.Field][key].Add(groups[by.Field][key], v)
			}
		}
	}
	out := slices.Clone(cells)
	if v := in.overall[c.Field]; v != nil {
		out = append(out, v)
	}
	additive := additiveColumn(c.Field, c)
	// 单价、均价等不能相加，只比较差额。
	pairs := func(values []*big.Rat) {
		if len(values) > moneyDerivedRows {
			return
		}
		for i, a := range values {
			for _, b := range values[:i] {
				out = append(out, new(big.Rat).Sub(a, b))
				if additive {
					out = append(out, new(big.Rat).Add(a, b))
				}
			}
		}
	}
	pairs(cells)
	if !additive || len(cells) == 0 {
		return out
	}
	sorted := slices.SortedFunc(slices.Values(cells), func(a, b *big.Rat) int { return b.Cmp(a) })
	sum := new(big.Rat)
	for _, v := range sorted {
		sum = new(big.Rat).Add(sum, v)
		out = append(out, sum)
	}
	out = append(out, new(big.Rat).Quo(sum, big.NewRat(int64(len(cells)), 1)))
	for _, totals := range groups {
		if len(totals) == len(cells) {
			continue
		}
		var values []*big.Rat
		for _, v := range totals {
			values = append(values, v)
		}
		out = append(out, values...)
		pairs(values)
	}
	return out
}

// is 判断按 decimals 位小数写出的数值是否只可能是金额。
func (m *moneyFigures) is(v *big.Rat, decimals int) bool {
	key := v.FloatString(decimals)
	return m.yuan[decimals][key] && !m.other[decimals][key]
}

// apply 逐段整理结论中的金额。表格由表头说明单位，只统一小数；整段只有一种语气样式的文字照常整理并同步样式分段，
// 拆成多个样式分段的文字不处理。
func (m *moneyFigures) apply(report *topicConclusionReport) {
	if m == nil || report == nil {
		return
	}
	edit := func(path string, text *string, header string, cell bool) {
		if report.wholeTone(path) {
			*text = m.format(*text, header, cell)
			report.retone(path)
		}
	}
	edit("/title", &report.Title, "", false)
	for _, pt := range conclusionTexts(report) {
		switch {
		case strings.HasSuffix(pt[0], "/heading"), strings.Contains(pt[0], "/items/"):
			edit(pt[0], report.textAt(pt[0]), "", false)
		case strings.Contains(pt[0], "/rows/"):
			// 表头与单元格同列。
			parts := strings.Split(pt[0], "/")
			header := stripConclusionInlineHTML(*report.textAt("/sections/" + parts[2] + "/columns/" + parts[5]))
			edit(pt[0], report.textAt(pt[0]), header, true)
		}
	}
}

// format 整理一段文字（可含行内标签）中的金额。
func (m *moneyFigures) format(text, header string, cell bool) string {
	noted := moneyUnitNoted.MatchString(stripConclusionInlineHTML(text))
	var out strings.Builder
	last := 0
	for _, at := range moneyToken.FindAllStringIndex(text, -1) {
		raw := text[at[0]:at[1]]
		if raw[0] == '<' || raw[0] == '&' {
			continue
		}
		prev, _ := utf8.DecodeLastRuneInString(text[:at[0]])
		if at[0] > 0 && (prev < utf8.RuneSelf && unicode.IsLetter(prev) || strings.ContainsRune("_#./", prev)) {
			continue
		}
		digits := strings.ReplaceAll(raw, ",", "")
		value, ok := new(big.Rat).SetString(digits)
		if !ok {
			continue
		}
		_, decimalPart, _ := strings.Cut(digits, ".")
		decimals := len(decimalPart)
		next := strings.TrimSpace(stripConclusionInlineHTML(text[at[1]:]))
		marked := strings.HasPrefix(next, "元") || cell && next == "" && yuanHeader.MatchString(header)
		// 没有千分位和小数的整数可能是年份、数量，不据此补单位。
		bare := !marked && !cell && (decimals > 0 || strings.Contains(raw, ",")) && moneyEnds.MatchString(next)
		if decimals > 2 || !marked && !bare || !m.is(value, decimals) {
			continue
		}
		if decimals < m.places && m.is(value, m.places) {
			raw = briefNumber(value, m.places)
		}
		if bare && m.unit && !noted && !strings.ContainsRune("¥￥$", prev) {
			raw += " 元"
		}
		out.WriteString(text[last:at[0]])
		out.WriteString(raw)
		last = at[1]
	}
	out.WriteString(text[last:])
	return out.String()
}

// formatMoney 按各单元的正式结果整理主题结论中的金额，在核对数字之前执行，核对记录与交付文字保持一致。
func (h *analysisTopicMCPHandler) formatMoney(report *topicConclusionReport) {
	if h.data == nil || h.data.job == nil {
		return
	}
	h.moneyOnce.Do(func() { h.money = newMoneyFigures(h.data.job.inputs, h.amountTexts()) })
	h.money.apply(report)
}
