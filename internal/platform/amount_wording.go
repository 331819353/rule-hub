package platform

import (
	"fmt"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"rulehub/internal/engine"
)

// 智能体写金额时会把「867.8 万元」写成「867.8亿」，或漏写百分号、忘记取整。数值本身取自结果，错的只是单位与格式，
// 退回重写既慢又不稳定。能由结果唯一确定正确写法的，平台直接改正；不能确定的仍列为问题退回。

// moneyUnitNames 由单位折合的元数取得单位名称。
var moneyUnitNames = map[int64]string{1: "元", 1e3: "千元", 1e4: "万元", 1e6: "百万元", 1e7: "千万元", 1e8: "亿元"}

// amountMinDigits 是判断单位写错所需的最少数字位数；「3万」这类概数容易与其他数值偶然相同。
const amountMinDigits = 3

var (
	// amountTail 匹配数字之后的单位，中间可以隔着行内标签。
	amountTail = regexp.MustCompile(`^((?:\s|<[^>]*>)*)(万亿|千万|百万|亿|万)?(元)?`)
	// countedNoun 匹配「万台」「万人次」中的量词，此时不是金额。
	countedNoun = regexp.MustCompile(`^\s*(?:台|人|件|个|单|套|户|家|次|吨|辆|条|笔|份|平|公|亩|只|张|页)`)
	// foldRule 匹配要求折亿的说法，「亿」可以带引号。
	foldRule = regexp.MustCompile(`折(?:算)?(?:成|为|合)?\s*["“'「]?亿`)
	// foldDecimals 取出折亿后的小数位数，如「折亿保留1位小数」「折"亿"（1位小数）」；foldWhole 匹配满 10 亿不留小数。
	foldDecimals = regexp.MustCompile(`折(?:算)?(?:成|为|合)?\s*["“'「]?亿["”'」]?[^0-9，,。；;\n]{0,8}([0-4一二两三四])\s*位小数`)
	foldWhole    = regexp.MustCompile(`(?:≥|>=|＞=|大于等于|不小于|不低于|达到|满)\s*10\s*亿?(?:元)?(?:[^0-9万千百%％，,。；;\n]{0,4})(?:不(?:保留|带|留|要)小数|无小数|禁小数|取整|(?:保留|显示)(?:为)?整数)`)
	noCommas     = regexp.MustCompile(`(?:不要|不用|不使用|不加|不带|无需|取消|去掉|禁止|禁用|禁)(?:使用|加|带)?\s*千分位`)
	growthWhole  = regexp.MustCompile(`(?:增幅|降幅|同比|环比|增速|增长率|变动率)[^，。；;\n]{0,12}(?:取整|(?:保留|显示)(?:为)?整数|到整数|不保留小数|不带小数|无小数)`)
	ratioWhole   = regexp.MustCompile(`(?:百分比|百分数|比率)[^，。；;\n]{0,12}(?:取整|(?:保留|显示)(?:为)?整数|到整数|不保留小数|不带小数|无小数)`)
	// rateWhole 匹配完成率取整的要求。中间写明小数位数的（完成率保留2位小数、增幅取整）说的是另一项指标，由 amountStyleOf 排除。
	rateWhole = regexp.MustCompile(`(?:完成率|达成率)([^，,。；;\n]{0,24}?)(?:取整|(?:保留|显示)(?:为)?整数|到整数|不保留小数|不带小数|无小数)`)
	notWhole  = regexp.MustCompile(`(?:不|勿|禁止|无需)(?:要|得|需)?取整`)
	// ratioWord 找出数字之前最近的比率用语，growthWord 判断它是否为增幅类。
	ratioWord  = regexp.MustCompile(`同比|环比|增幅|降幅|增速|增长率|变动率|增长|下降|提升|下滑|上升|回落|达成率|完成率|毛利率|利润率|占比|比重|率`)
	growthWord = regexp.MustCompile(`^(?:同比|环比|增幅|降幅|增速|增长率|变动率|增长|下降|提升|下滑|上升|回落)$`)
	// ratioBefore 匹配紧挨数字之前的比率用语，ratioAfter 匹配其后没有任何单位。
	ratioBefore = regexp.MustCompile(`(?:同比|环比|增幅|降幅|增速|增长率|变动率|达成率|完成率|毛利率|利润率|占比)(?:增长|下降|提升|下滑|上升|回落|为|是|约|达|[:：\s])*[+＋\-−–]?$`)
	ratioAfter  = regexp.MustCompile(`^\s*(?:$|[，。；、,;）)】」！!])`)
	// pairedAfter 与 pairedBefore 匹配原文已在括号中并列写出的折算值，如「133,569.20 万元（约 13.36 亿元）」。
	pairedAfter  = regexp.MustCompile(`^\s*[（(]\s*(?:约|即|合|折合|折算|约合|约为|为|≈|=)*\s*[+＋\-−–]?[\d,.]+\s*(?:万亿|[万亿元])`)
	pairedBefore = regexp.MustCompile(`[\d.]\s*(?:万亿|[万亿])?元?\s*[（(]\s*(?:约|即|合|折合|折算|约合|约为|为|≈|=)*\s*[+＋\-−–]?$`)
	// moneyTitleUnit 匹配列名末尾的金额单位，如「利润（万元）」「利润万元」。
	moneyTitleUnit  = regexp.MustCompile(`\s*(?:[（(]\s*[千百万亿]*元\s*[）)]|[千百万亿]+元)\s*$`)
	amountClauseEnd = "，。；;！？\n"
)

// amountStyle 是作者对金额与比率写法的要求。
type amountStyle struct {
	// yuan 要求统一写元；fold 要求满 1 亿时折算为亿；commas 表示金额使用千分位。
	yuan, fold, commas bool
	// growth、rates 与 ratios 分别要求增幅类、完成率类、全部百分比取整。
	growth, rates, ratios bool
	// places 是折亿后的小数位数，没有写明时为 nil；whole 要求满 10 亿时不留小数。
	places *int
	whole  bool
}

// amountStyleOf 从规则与设计思路中读出写法要求。
func amountStyleOf(texts []string) amountStyle {
	all := simplify(strings.Join(texts, "\n"))
	whole := !notWhole.MatchString(all)
	style := amountStyle{yuan: requiresYuan(texts...), fold: foldRule.MatchString(all), commas: !noCommas.MatchString(all),
		growth: whole && growthWhole.MatchString(all), ratios: whole && ratioWhole.MatchString(all)}
	for _, m := range rateWhole.FindAllStringSubmatch(all, -1) {
		style.rates = style.rates || whole && !strings.Contains(m[1], "小数")
	}
	if style.fold {
		style.whole = foldWhole.MatchString(all)
		if m := foldDecimals.FindStringSubmatch(all); m != nil {
			places := strings.Index("01234", m[1])
			if places < 0 {
				places = map[string]int{"一": 1, "二": 2, "两": 2, "三": 3, "四": 4}[m[1]]
			}
			style.places = &places
		}
	}
	return style
}

// number 按要求写出数字：places 为小数位数，-1 表示保留原有精度；要求不用千分位时去掉逗号。
func (style amountStyle) number(v *big.Rat, places int) string {
	text := briefNumber(v, places)
	if !style.commas {
		text = strings.ReplaceAll(text, ",", "")
	}
	return text
}

// foldPlaces 返回折亿后应保留的小数位数。规则没有写明时沿用原文的位数，但至少一位，避免 1.2 亿写成 1 亿。
func (style amountStyle) foldPlaces(yuan float64, decimals int) int {
	switch {
	case style.whole && math.Abs(yuan) >= 1e9:
		return 0
	case style.places != nil:
		return *style.places
	}
	return max(decimals, 1)
}

// amountTexts 是核对本单元或本主题金额写法时依据的作者文字。
func (job *unitAnalysisJob) amountTexts() []string {
	texts := append(job.unitTexts(), job.amountRules...)
	if job.optimization != nil {
		for _, card := range append(append(job.optimization.LogicCards[:0:0], job.optimization.LogicCards...), job.optimization.StyleCards...) {
			texts = append(texts, card.Instruction)
		}
	}
	return texts
}

// amount 判断数字是否写成了金额：带万、亿或元，且后面不是量词。
func (n displayedNumber) amount() bool {
	return !n.percent && !n.permille && !n.counted && (n.scale >= 1e4 || n.yuan)
}

// digits 是数字的位数，不含前导零与小数点。
func (n displayedNumber) digits() int {
	return len(strings.TrimLeft(fmt.Sprintf("%.0f", n.value*math.Pow10(n.decimals)), "0"))
}

// total 返回按所写单位折合的元及其取整误差。
func (n displayedNumber) total() (center, half float64) {
	center = n.value * n.scale
	return center, 0.5*math.Pow10(-n.decimals)*n.scale + 1e-12*math.Max(1, center)
}

// amountConflict 判断金额是否写错了单位：数字与某个已知单位的金额相同，而按所写单位折合后对不上任何结果。
// 同样的数字也属于非金额指标，或由规则给出时不作判断。返回的 sure 表示正确写法唯一。
// 位数很少的数字容易偶然相同，只在相同数字全部来自单位已知的换算结果时才判断。
func (l *numberLedger) amountConflict(n displayedNumber) (hit ledgerEntry, sure, found bool) {
	if !n.amount() {
		return ledgerEntry{}, false, false
	}
	l.seal()
	center, half := n.total()
	if _, ok := l.amounts.find(center-half, center+half); ok {
		return ledgerEntry{}, false, false
	}
	if n.scale != 1 {
		for _, e := range l.between(center-half, center+half) {
			if e.money == 0 && !e.monetary && !e.quoted {
				return ledgerEntry{}, false, false
			}
		}
	}
	rawHalf := 0.5*math.Pow10(-n.decimals) + 1e-12*math.Max(1, n.value)
	sure = true
	for _, e := range l.between(n.value-rawHalf, n.value+rawHalf) {
		switch {
		case e.plain || e.kind == ledgerRule || n.digits() < amountMinDigits && !e.derived:
			return ledgerEntry{}, false, false
		case e.money == 0:
			continue
		case !found:
			hit, found = e, true
		case e.money != hit.money:
			sure = false
		}
	}
	return hit, sure && found, found
}

// between 列出取值在 [lo, hi] 内的台账条目。
func (l *numberLedger) between(lo, hi float64) []ledgerEntry {
	l.seal()
	from := lowerBound(l.entries, lo)
	to := from
	for to < len(l.entries) && l.entries[to].abs <= hi {
		to++
	}
	return l.entries[from:to]
}

// amountText 按要求写出一笔以元计的金额，返回数字与单位。decimals 是原文的小数位数。
func (style amountStyle) amountText(yuan float64, decimals int, suffix bool) (digits, unit string) {
	scale, unit := 1.0, "元"
	if !style.yuan {
		switch {
		case yuan >= 1e8:
			scale, unit, decimals = 1e8, "亿", style.foldPlaces(yuan, decimals)
		case yuan >= 1e4:
			scale, unit = 1e4, "万"
		}
	}
	if scale > 1 && suffix {
		unit += "元"
	}
	v := new(big.Rat).SetFloat64(yuan)
	v.Quo(v, new(big.Rat).SetFloat64(scale))
	return style.number(v, decimals), unit
}

// markComputed 为计算工具得出的金额补上单位，否则「157,655.40 万元」写成「157,655.40 元」时无从识别。
// 优先由结果推断：数值等于某个金额列的合计、差额或平均时，单位与该列相同；智能体写的标签可能有误或省略单位，
// 只在推断不出时采用。比率与数量不处理。
func (l *numberLedger) markComputed(inputs []conclusionDatasetInput) {
	key := func(v float64) string { return fmt.Sprintf("%.4f", math.Abs(v)) }
	var units map[string]int64
	for i := range l.entries {
		e := &l.entries[i]
		if e.kind != ledgerCompute || e.money != 0 || e.unstated || ratePattern.MatchString(e.label) || countName.MatchString(e.label) && !monetaryName.MatchString(e.label) {
			continue
		}
		if units == nil {
			units = map[string]int64{}
			for _, in := range inputs {
				for _, c := range in.Columns {
					money := moneyMagnitude(c.Unit)
					if money == 0 {
						continue
					}
					for _, v := range columnFigures(in, c) {
						f, _ := v.Float64()
						if known, ok := units[key(f)]; ok && known != money {
							// 不同单位的列得出相同数值，不能据此判断。
							units[key(f)] = 0
						} else {
							units[key(f)] = money
						}
					}
				}
			}
		}
		if e.money = units[key(e.abs)]; e.money == 0 {
			if m := unitPattern.FindStringSubmatch(e.label); m != nil {
				e.money = moneyMagnitude(normalizedUnit(m[1]))
			}
		}
		l.sealed = false
	}
}

// tidyHeaders 改正表头写错的金额单位：表头写「元」而整列都是万元原值时，把表头改为万元，数值保持不变。
// 作者要求统一写元时不改表头，由 tidyCell 换算数值。
func (l *numberLedger) tidyHeaders(report *topicConclusionReport, style amountStyle) {
	if style.yuan {
		return
	}
	for i := range report.Sections {
		section := &report.Sections[i]
		for c, header := range section.Columns {
			plain := stripConclusionInlineHTML(header)
			if len(report.StyledText[fmt.Sprintf("/sections/%d/columns/%d", i, c)]) > 0 || !yuanHeader.MatchString(plain) {
				continue
			}
			money, same := int64(0), true
			for _, row := range section.Rows {
				if c >= len(row) {
					continue
				}
				for _, n := range extractNumbersWith(stripConclusionInlineHTML(row[c]), false, false) {
					if n.scale != 1 || n.percent {
						same = false
						continue
					}
					n.yuan = true
					// 位数太少的数字无法判断，不影响其余单元格得出的结论。
					if n.digits() < amountMinDigits {
						continue
					}
					e, sure, _ := l.amountConflict(n)
					if !sure || money != 0 && money != e.money {
						same = false
						continue
					}
					money = e.money
				}
			}
			if unit := moneyUnitNames[money]; same && unit != "" {
				at := strings.LastIndex(header, "元")
				section.Columns[c] = header[:at] + unit + header[at+len("元"):]
			}
		}
	}
}

// wholeTone 判断一处文字能否由平台改写：没有样式，或整段只有一种语气样式（如整条标红的亏损提示）。
// 一段文字拆成多个样式分段时，数字可能跨分段，改写后无法对回各分段，不改。
func (report *topicConclusionReport) wholeTone(path string) bool {
	parts := report.StyledText[path]
	text := report.textAt(path)
	return len(parts) == 0 || len(parts) == 1 && text != nil && parts[0].Text == *text
}

// retone 在平台改写一处文字后同步它的样式分段，否则页面按分段显示的仍是旧文字。只用于 wholeTone 成立的位置。
func (report *topicConclusionReport) retone(path string) {
	if parts := report.StyledText[path]; len(parts) == 1 {
		parts[0].Text = *report.textAt(path)
	}
}

// tidyAmounts 改正结论中可以唯一确定的单位、千分位、折亿、百分号与取整问题。整段只有一种语气样式的文字照常改正，
// 并同步样式分段；拆成多个样式分段的文字不改，仍由核对退回。
func tidyAmounts(report *topicConclusionReport, l *numberLedger, style amountStyle) {
	l.tidyHeaders(report, style)
	for _, pt := range conclusionTexts(report) {
		path := pt[0]
		if strings.Contains(path, "/columns/") || !report.wholeTone(path) {
			continue
		}
		header, cell := cellColumnHeader(report, path)
		if text := report.textAt(path); text != nil {
			// 向下的箭头已表示减少，「↓-1.95%」改为「↓1.95%」；向上的箭头带负号时方向矛盾，无从判断，不改。
			*text = arrowMinus.ReplaceAllStringFunc(l.tidyText(*text, header, cell, style), func(m string) string {
				if !strings.HasPrefix(m, "↓") {
					return m
				}
				return arrowMinus.ReplaceAllString(m, "$1$2$3")
			})
			// 空的方头括号没有内容，不会是作者要的写法。
			if rest := strings.ReplaceAll(*text, "【】", ""); strings.TrimSpace(rest) != "" {
				*text = rest
			}
			report.retone(path)
		}
	}
}

// tidyText 整理一段可含行内标签的文字。
func (l *numberLedger) tidyText(text, header string, cell bool, style amountStyle) string {
	var out strings.Builder
	last := 0
	for _, at := range moneyToken.FindAllStringIndex(text, -1) {
		raw := text[at[0]:at[1]]
		if at[0] < last || raw[0] == '<' || raw[0] == '&' {
			continue
		}
		prev, _ := utf8.DecodeLastRuneInString(text[:at[0]])
		if at[0] > 0 && (prev < utf8.RuneSelf && unicode.IsLetter(prev) || strings.ContainsRune("_#./", prev)) {
			continue
		}
		tail := amountTail.FindStringSubmatchIndex(text[at[1]:])
		gap := text[at[1] : at[1]+tail[3]]
		unit, yuan := "", tail[6] >= 0
		if tail[4] >= 0 {
			unit = text[at[1]+tail[4] : at[1]+tail[5]]
		}
		end := at[1] + tail[1]
		if unit == "" && !yuan {
			gap, end = "", at[1]
		}
		rest := stripConclusionInlineHTML(text[end:])
		// 解析与核对用同一套规则，保证改写后的文字能通过核对。
		parsed := extractNumbersWith(raw+unit+map[bool]string{true: "元"}[yuan]+rest, false, false)
		if len(parsed) == 0 || parsed[0].start != 0 {
			continue
		}
		n := parsed[0]
		before := stripConclusionInlineHTML(text[:at[0]])
		// 原文已并列写出折算值时不再折算，否则括号内外会变成同一个数。
		paired := pairedAfter.MatchString(rest) || pairedBefore.MatchString(before)
		digits, shown := raw, unit+map[bool]string{true: "元"}[yuan]
		if cell && unit == "" && !yuan && !n.percent {
			digits = l.tidyCell(n, raw, header, strings.TrimSpace(before+rest) == "" || strings.Trim(before+rest, "+-−– ") == "")
			if digits == raw && l.missingPercent(n, header, rest) && !percentMarkPattern.MatchString(header) {
				digits += "%"
			}
		} else if e, sure, _ := l.amountConflict(n); sure {
			if source := strings.TrimSuffix(moneyUnitNames[e.money], "元"); paired && !style.yuan && (source != "" || e.money == 1) {
				shown = source
				if yuan || source == "" {
					shown += "元"
				}
			} else {
				digits, shown = style.amountText(e.abs*float64(e.money), n.decimals, yuan)
			}
		} else if n.amount() {
			if total, _ := n.total(); style.fold && !paired && !style.yuan && n.scale == 1e4 && total >= 1e8 {
				digits, shown = style.amountText(total, n.decimals, yuan)
			} else if places := style.foldPlaces(total, n.decimals); style.fold && !paired && !style.yuan && n.scale == 1e8 && n.decimals > places {
				// 已写成亿而小数位多于规则要求的，只收短小数。
				if v, ok := new(big.Rat).SetString(strings.ReplaceAll(raw, ",", "")); ok {
					digits = style.number(v, places)
				}
			} else if !style.commas && strings.Contains(raw, ",") {
				digits = strings.ReplaceAll(raw, ",", "")
			} else if style.commas && !strings.Contains(raw, ",") && n.value >= 1000 {
				if v, ok := new(big.Rat).SetString(raw); ok {
					digits = briefNumber(v, n.decimals)
				}
			}
		} else if n.percent {
			digits = style.wholePercent(raw, before, header)
		} else if !cell && l.missingPercent(n, before, rest) {
			digits += "%"
		}
		if digits == raw && shown == unit+map[bool]string{true: "元"}[yuan] {
			continue
		}
		out.WriteString(text[last:at[0]])
		out.WriteString(digits + gap + shown)
		last = end
	}
	out.WriteString(text[last:])
	return out.String()
}

// tidyCell 改正表头已写明单位的单元格：表头为亿元而单元格照抄万元数值时，换算到表头的单位。
func (l *numberLedger) tidyCell(n displayedNumber, raw, header string, alone bool) string {
	scale := headerUnitScale(header)
	if !alone || scale < 1e4 && !yuanHeader.MatchString(header) {
		return raw
	}
	n.scale, n.yuan = scale, scale == 1
	e, sure, _ := l.amountConflict(n)
	if !sure {
		return raw
	}
	v := new(big.Rat).SetFloat64(e.abs * float64(e.money))
	return briefNumber(v.Quo(v, new(big.Rat).SetFloat64(scale)), max(n.decimals, map[bool]int{true: 2}[scale >= 1e8]))
}

// missingPercent 判断「同比-3」这类写法是否漏了百分号：前面紧挨比率用语，后面没有单位，且数值能对上比率列。
func (l *numberLedger) missingPercent(n displayedNumber, before, rest string) bool {
	if n.percent || n.permille || n.scale != 1 || n.yuan || !ratioBefore.MatchString(before) || !ratioAfter.MatchString(rest) {
		return false
	}
	half := 0.5*math.Pow10(-n.decimals) + 1e-12
	percent := false
	for _, e := range l.between(n.value-half, n.value+half) {
		if e.percent {
			percent = true
		} else if e.cell && !e.fraction && e.abs == n.value {
			return false
		}
	}
	for _, e := range l.between((n.value-half)/100, (n.value+half)/100) {
		percent = percent || e.fraction
	}
	return percent
}

// wholePercent 按要求把百分数取整。增幅取整后变成 0 的保留原值，否则会把有变化写成没有变化；完成率没有这层含义，照常写 0。
func (style amountStyle) wholePercent(raw, before, header string) string {
	if !style.growth && !style.rates && !style.ratios {
		return raw
	}
	clause := header + before[strings.LastIndexAny(before, amountClauseEnd)+1:]
	word := ""
	if words := ratioWord.FindAllString(clause, -1); len(words) > 0 {
		word = words[len(words)-1]
	}
	rate := word == "完成率" || word == "达成率"
	if !style.ratios && !(style.growth && growthWord.MatchString(word)) && !(style.rates && rate) {
		return raw
	}
	v, ok := new(big.Rat).SetString(strings.ReplaceAll(raw, ",", ""))
	if !ok {
		return raw
	}
	if !strings.Contains(raw, ".") {
		if !style.commas {
			return strings.ReplaceAll(raw, ",", "")
		}
		return raw
	}
	negative := strings.HasSuffix(strings.TrimSpace(before), "-") || strings.HasSuffix(strings.TrimSpace(before), "−")
	if whole := style.number(v, 0); whole != "0" || v.Sign() == 0 || rate && !negative {
		return whole
	}
	return raw
}

// publishedAmountStyle 取出已发布单元对金额与比率写法的要求，依据与 compiledWritingJob 相同：设计思路与各张规则卡片。
func publishedAmountStyle(design string, opt engine.RuleOptimization) amountStyle {
	texts := []string{design}
	for _, group := range [][]engine.RuleCard{opt.LogicCards, opt.StyleCards} {
		for _, card := range group {
			texts = append(texts, card.Instruction)
		}
	}
	return amountStyleOf(texts)
}

// tidyMetrics 按规则整理指标表的「结果」列，返回新的各行，原表不变。各行依次为对象、期间、指标、结果、业务提示，
// 结果自带单位（1212500.84万元、95.2%），指标名用来判断百分数是增幅还是完成率。
func (style amountStyle) tidyMetrics(rows [][]string) [][]string {
	out := make([][]string, len(rows))
	for i, row := range rows {
		out[i] = slices.Clone(row)
		out[i][3] = (&numberLedger{}).tidyText(row[3], row[2], true, style)
	}
	return out
}

// moneyCells 按规则的写法整理结果表中的一列金额，返回表头与各单元格文字。规则要求折亿且列中有满 1 亿的数值时，
// 单位随每个数值写出，表头不再注明；否则单位写在表头。撰写未通过而改用结果表时，写法须与结论一致。
func (style amountStyle) moneyCells(title, unit string, cells []string) (string, []string) {
	money := new(big.Rat).SetInt64(moneyMagnitude(unit))
	values := make([]*big.Rat, len(cells))
	fold := false
	for i, text := range cells {
		if v, ok := new(big.Rat).SetString(text); ok {
			values[i] = v
			yuan, _ := new(big.Rat).Mul(v, money).Float64()
			fold = fold || style.fold && !style.yuan && math.Abs(yuan) >= 1e8
		}
	}
	named := namedMoneyUnit(title)
	switch {
	case fold && named != "":
		// 列名自带「（万元）」时去掉，避免与数值后的「亿元」矛盾。
		title = strings.TrimSpace(moneyTitleUnit.ReplaceAllString(title, ""))
	case !fold && named == "":
		title += "（" + unit + "）"
	}
	out := slices.Clone(cells)
	for i, v := range values {
		if v == nil {
			continue
		}
		if !fold {
			out[i] = style.number(v, -1)
			continue
		}
		total := new(big.Rat).Mul(v, money)
		yuan, _ := total.Float64()
		if math.Abs(yuan) < 1e8 {
			out[i] = style.number(v, -1) + unit
			continue
		}
		// 没有写明位数时最多两位，避免把来源的长小数带进表格。
		_, fraction, _ := strings.Cut(formatRatValue(v), ".")
		out[i] = style.number(total.Quo(total, big.NewRat(1e8, 1)), style.foldPlaces(yuan, min(len(fraction), 2))) + "亿元"
	}
	return title, out
}

// amountConflictNote 说明单位写错的数字及其正确写法。
func amountConflictNote(n displayedNumber, e ledgerEntry, style amountStyle) string {
	digits, unit := style.amountText(e.abs*float64(e.money), n.decimals, true)
	source := moneyUnitNames[e.money]
	return fmt.Sprintf("该数值取自%s，单位是%s，所写单位不对，应为 %s%s", e.label, source, digits, unit)
}
