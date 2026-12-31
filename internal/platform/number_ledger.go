package platform

import (
	"cmp"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"rulehub/internal/engine"
)

// Number check modes (RULEHUB_NUMBER_CHECK). off skips reconciliation; audit
// records untraceable numbers without blocking; enforce sends a conclusion
// with untraceable numbers back to the agent, at most numberGateMaxRejects
// times, then delivers it marked unverified.
const (
	numberCheckOff     = "off"
	numberCheckAudit   = "audit"
	numberCheckEnforce = "enforce"
)

// Number check statuses.
const (
	numberCheckPassed     = "passed"     // every checked number has a source
	numberCheckUnmatched  = "unmatched"  // some numbers have no source (audit)
	numberCheckUnverified = "unverified" // enforce gave up after its retries
)

// Limits of the ledger, the check report and the compute tool.
const (
	numberGateMaxRejects   = 2
	numberLedgerMaxEntries = 200000
	// 一次查询能整体读完的结果（ledgerWholeRows 行以内）逐格登记；更长的明细只登记开头 ledgerDetailRows 行，
	// 其余行经查询读取时由 recordQuery 登记。明细的流水号会让大量编造的整数也「有出处」，还会占满台账。
	ledgerWholeRows        = mcpQueryMaxLimit
	ledgerDetailRows       = processedSummaryRowLimit
	numberCheckMaxFindings = 300
	numberContextRunes     = 14
	computeMaxItems        = 100
	computeMaxResults      = 500
)

// Ledger source kinds, from most to least preferred when a conclusion number
// matches several entries.
const (
	ledgerCompute   = "compute"   // compute tool results
	ledgerProcessed = "processed" // cells and row counts of processed datasets
	ledgerQuery     = "query"     // query_dataset results
	ledgerContext   = "context"   // row counts and sample rows get_unit_context showed
	ledgerRule      = "rule"      // thresholds written in the design or rules
)

var ledgerKindRank = map[string]int{ledgerCompute: 0, ledgerProcessed: 1, ledgerQuery: 2, ledgerContext: 3, ledgerRule: 4}

// ledgerEntry is one number the agent legitimately saw or computed in this
// execution, with a human-readable label saying where it came from.
type ledgerEntry struct {
	abs   float64
	kind  string
	label string
	// cell 表示来自结果行中的单元格，而不是行数、合计或计算结果。
	cell bool
	// fraction 表示该单元格是以小数存放的比值（毛利率 0.26 表示 26%），写成百分数时须乘 100。
	fraction bool
	// percent 表示该单元格是以百分数存放的比率（毛利率 26 表示 26%）。
	percent bool
	// money 是所在列的金额单位折合多少元，0 表示不是金额或单位未知；monetary 表示列名是金额。
	money    int64
	monetary bool
	// plain 表示取自确定不是金额的数值列（数量、比率等）。
	plain bool
	// quoted 表示取自单元结论的文字，其单位可能有误，不能证明另一处的单位正确。
	quoted bool
	// derived 表示计算结果的单位由换算过程或名称得出；unstated 表示做过换算，但换算后的单位无从得知。
	derived, unstated bool
	// column 与 row 说明单元格取自哪一列、哪一行，非单元格为空；reading 是换算项表明的来源口径，见 shared_reading.go。
	column  *cellColumn
	row     int
	reading *amountReading
}

// columnMark 是一列数值登记到台账时附带的单位信息。
type columnMark struct {
	fraction, percent, monetary, plain bool
	money                              int64
}

// columnMarks 按列定义与取值形态得出各列的单位信息。
func columnMarks(shape []body, columns []engine.Column) map[string]columnMark {
	fractions := fractionColumns(shape, columns)
	out := make(map[string]columnMark, len(columns))
	for _, c := range columns {
		name := c.Field + " " + c.Label
		ratio := ratioColumnPattern.MatchString(name) || ratePattern.MatchString(name) || percentMarkPattern.MatchString(c.Unit)
		m := columnMark{fraction: fractions[c.Field], money: moneyMagnitude(c.Unit), monetary: !ratio && monetaryName.MatchString(name)}
		m.percent = ratio && !m.fraction && m.money == 0
		m.plain = m.money == 0 && !m.monetary
		out[c.Field] = m
	}
	return out
}

// mark 为 from 之后登记的条目附上单位信息。
func (l *numberLedger) mark(from int, m columnMark) {
	for i := from; i < len(l.entries); i++ {
		e := &l.entries[i]
		e.fraction, e.percent, e.money, e.monetary, e.plain = m.fraction, m.percent, m.money, m.monetary, m.plain
	}
}

// numberLedger holds every number a conclusion may cite. Matching compares
// absolute values, since conclusions write signs in words ("下降 5%").
type numberLedger struct {
	entries []ledgerEntry
	sealed  bool
	// amounts 收录单位已知的金额，取值折合为元，封存时生成；magnitude 是这些金额共同的单位，不一致时为 0。
	amounts   *numberLedger
	magnitude int64
	// shared 是各列、各行已由换算写明的口径，封存时生成。
	shared *statedReadings
	// dropped 是因台账已满而没有登记的数字个数。不为 0 时正确的数字也可能找不到出处，须写入日志。
	dropped int
	// datasets 是单元实际纳入的数据集数量，只用于核对「12 个数据集」这种写法，不作为其他数字的出处。
	datasets int
	// prove 在台账中找不到数字时，按句中点名的对象与运算用语验算，返回依据说明；见 derived_figures.go。
	prove func(text string, n displayedNumber) string
	// style 是作者对金额写法的要求，用于给出正确写法。
	style amountStyle
}

// add records one exact value.
func (l *numberLedger) add(v *big.Rat, kind, label string) {
	if v == nil {
		return
	}
	if len(l.entries) >= numberLedgerMaxEntries {
		l.dropped++
		return
	}
	f, _ := new(big.Rat).Abs(v).Float64()
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return
	}
	l.entries = append(l.entries, ledgerEntry{abs: f, kind: kind, label: label})
	l.sealed = false
}

// addValue records a cell when it is numeric; text, dates and nulls are skipped.
func (l *numberLedger) addValue(v any, kind, label string) {
	if _, isBool := v.(bool); isBool || isMCPNull(v) {
		return
	}
	if r, ok := parseMCPRat(v); ok {
		l.add(r, kind, label)
	}
}

// addRows records every numeric cell of rows, labelled with the row number
// and the column label. The internal lineage column _src is not a number a
// conclusion should cite, and _row is an index.
func (l *numberLedger) addRows(rows []body, labels map[string]string, kind, prefix string) {
	l.addMarkedRows(rows, labels, nil, kind, prefix)
}

// addColumnRows 与 addRows 相同，并按列定义标出以小数存放的比值列。shape 是判断列形态所用的
// 行（通常是完整数据），rows 是实际登记的行（可能只是展示过的样例）。
func (l *numberLedger) addColumnRows(rows, shape []body, columns []engine.Column, kind, prefix string) {
	labels := map[string]string{}
	for _, c := range columns {
		labels[c.Field] = c.Label
	}
	from := len(l.entries)
	l.addMarkedRows(rows, labels, columnMarks(shape, columns), kind, prefix)
	// 补上所在列的登记单位与数据集。同一数据集的样例、查询与完整结果只差前后缀，去掉后视为同一份数据。
	units := map[string]string{}
	for _, c := range columns {
		units[c.Field] = strings.TrimSpace(c.Unit)
	}
	table := strings.TrimSuffix(strings.TrimPrefix(prefix, "查询 "), "样例")
	for i := from; i < len(l.entries); i++ {
		if c := l.entries[i].column; c != nil {
			c.table, c.unit = table, units[c.field]
		}
	}
}

// addMarkedRows 登记各行的数值单元格；marks 是各列的单位信息，供核对百分数与金额单位。
func (l *numberLedger) addMarkedRows(rows []body, labels map[string]string, marks map[string]columnMark, kind, prefix string) {
	block, cells := new(int), map[string]*cellColumn{}
	for i, row := range rows {
		for field, v := range row {
			if field == "_src" || field == "_row" {
				continue
			}
			name := field
			if label := labels[field]; label != "" {
				name = label
			}
			before := len(l.entries)
			l.addValue(v, kind, fmt.Sprintf("%s 第 %d 行「%s」", prefix, i+1, name))
			if len(l.entries) > before {
				if cells[field] == nil {
					cells[field] = &cellColumn{field: field, name: field + " " + name, block: block}
				}
				l.entries[before].cell, l.entries[before].column, l.entries[before].row = true, cells[field], i
				l.mark(before, marks[field])
			}
		}
	}
}

// ledgerRows 返回一份加工结果中逐格登记的行：汇总结果为全部行，明细只取展示过的开头部分。
func ledgerRows(rows []body) []body {
	if len(rows) <= ledgerWholeRows {
		return rows
	}
	return rows[:ledgerDetailRows]
}

// ratioColumnPattern 匹配比率类列名；percentMarkPattern 匹配已写明百分数的列名或单位。
var (
	ratioColumnPattern = regexp.MustCompile(`(?i)率|占比|比重|比例|比值|ratio|rate|share`)
	percentMarkPattern = regexp.MustCompile(`(?i)[%％‰]|百分|pct|percent`)
)

// fractionColumns 找出以小数存放的比值列：列名是比率、列名与单位都没有写明百分数，且所有数值都在
// [-1, 1] 内并至少有一个非整数。这样的列写成百分数时须乘 100，「0.26」不能直接写成「0.26%」。
// 单位为 % 或数值超出 ±1 的列视为已是百分数，不作标记，宁可漏判也不误退正确的写法。
func fractionColumns(rows []body, columns []engine.Column) map[string]bool {
	out := map[string]bool{}
	for _, c := range columns {
		name := c.Field + " " + c.Label
		if !ratioColumnPattern.MatchString(name) || percentMarkPattern.MatchString(name+" "+c.Unit) {
			continue
		}
		fraction, numbers := false, 0
		for _, row := range rows {
			v, present := row[c.Field]
			if !present || isMCPNull(v) {
				continue
			}
			if _, isBool := v.(bool); isBool {
				numbers = -1
				break
			}
			r, ok := parseMCPRat(v)
			if !ok || new(big.Rat).Abs(r).Cmp(big.NewRat(1, 1)) > 0 {
				numbers = -1
				break
			}
			numbers++
			fraction = fraction || !r.IsInt()
		}
		if numbers > 0 && fraction {
			out[c.Field] = true
		}
	}
	return out
}

// bareRatioPercent 判断百分数是否只是在比值后加了百分号：数字本身只能对上以小数存放的比值单元格，
// 除以 100 后又找不到出处。返回该比值的来源，用于提示改写。
func (l *numberLedger) bareRatioPercent(n displayedNumber) (ledgerEntry, bool) {
	if !n.percent {
		return ledgerEntry{}, false
	}
	c := n.candidates()
	if _, ok := l.find(c[1].center-c[1].half, c[1].center+c[1].half); ok {
		return ledgerEntry{}, false
	}
	l.seal()
	lo, hi := c[0].center-c[0].half, c[0].center+c[0].half
	i, _ := slices.BinarySearchFunc(l.entries, lo, func(e ledgerEntry, t float64) int {
		return cmpFloat(e.abs, t)
	})
	var hit ledgerEntry
	found := false
	for ; i < len(l.entries) && l.entries[i].abs <= hi; i++ {
		if !l.entries[i].fraction {
			return ledgerEntry{}, false
		}
		if !found {
			hit, found = l.entries[i], true
		}
	}
	return hit, found
}

// cmpFloat 比较两个浮点数，供二分查找使用。
func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// nonAdditiveWords mark columns whose sum means nothing (rates, shares,
// averages, ranks, codes); their totals are not recorded, so a coincidental
// match cannot vouch for a wrong number.
var nonAdditiveWords = []string{"率", "占比", "比重", "比例", "比值", "平均", "均值", "均价", "单价", "人均", "店均", "名次", "排名", "序号",
	"编码", "代码", "编号", "%", "指数", "得分", "分数", "rate", "ratio", "pct", "percent", "avg", "mean", "rank", "code", "_id"}

// additiveColumn reports whether a column's values may be added up: not
// typed as text or time, and not named like a rate, average, rank or code.
func additiveColumn(field string, col engine.Column) bool {
	switch strings.ToLower(col.Type) {
	case "string", "text", "date", "datetime", "timestamp", "time", "boolean", "bool":
		return false
	}
	name := strings.ToLower(field + " " + col.Label)
	for _, w := range nonAdditiveWords {
		if strings.Contains(name, w) {
			return false
		}
	}
	return true
}

// addColumnTotals records the total of every additive numeric column of rows,
// labelled 「prefix列「X」合计」. A column with fewer than two numbers adds
// nothing beyond its cell, and one holding any non-numeric value (codes,
// periods written as text) is skipped. Columns are summed exactly.
func (l *numberLedger) addColumnTotals(rows []body, columns []engine.Column, kind, prefix string) {
	for _, col := range columns {
		if col.Field == "_src" || col.Field == "_row" || !additiveColumn(col.Field, col) {
			continue
		}
		total, count, numeric := new(big.Rat), 0, true
		for _, row := range rows {
			v, present := row[col.Field]
			if !present || isMCPNull(v) {
				continue
			}
			if _, isBool := v.(bool); isBool {
				numeric = false
				break
			}
			r, ok := parseMCPRat(v)
			if !ok {
				numeric = false
				break
			}
			total.Add(total, r)
			count++
		}
		if !numeric || count < 2 {
			continue
		}
		name := col.Field
		if col.Label != "" {
			name = col.Label
		}
		before := len(l.entries)
		l.add(total, kind, fmt.Sprintf("%s列「%s」合计", prefix, name))
		l.mark(before, columnMarks(rows, []engine.Column{col})[col.Field])
	}
}

// unitHint names a ledger value the literal equals after a power-of-ten unit
// conversion (元↔万元, 个↔千), so a compute error can show the expression to
// write instead; "" when there is none.
func (l *numberLedger) unitHint(v *big.Rat) string {
	f, _ := new(big.Rat).Abs(v).Float64()
	if f == 0 || math.IsInf(f, 0) || math.IsNaN(f) {
		return ""
	}
	for _, k := range []int{4, 8, 3, 2, 6} {
		scale := math.Pow10(k)
		for _, candidate := range []struct {
			value float64
			op    string
		}{{f * scale, "/"}, {f / scale, "*"}} {
			tol := candidate.value * 1e-9
			if e, ok := l.find(candidate.value-tol, candidate.value+tol); ok {
				return fmt.Sprintf("账中有 %s（%s），如需换算单位请写 %s %s %s",
					strconv.FormatFloat(candidate.value, 'f', -1, 64), e.label, strconv.FormatFloat(candidate.value, 'f', -1, 64), candidate.op, strconv.FormatFloat(scale, 'f', -1, 64))
			}
		}
	}
	return ""
}

// addText records the numbers written in design or rule text (thresholds
// such as 28% or 90%), in every scale a conclusion may restate them.
func (l *numberLedger) addText(text, kind, label string) {
	for _, n := range extractNumbers(text, false) {
		for _, c := range n.candidates() {
			l.add(new(big.Rat).SetFloat64(c.center), kind, label)
		}
	}
}

// seal sorts the entries by value, then by source preference.
func (l *numberLedger) seal() {
	if l.sealed {
		return
	}
	slices.SortFunc(l.entries, func(a, b ledgerEntry) int {
		if a.abs != b.abs {
			if a.abs < b.abs {
				return -1
			}
			return 1
		}
		return ledgerKindRank[a.kind] - ledgerKindRank[b.kind]
	})
	l.sealed = true
	l.amounts, l.magnitude = &numberLedger{sealed: true}, 0
	mixed := false
	for _, e := range l.entries {
		if e.money == 0 {
			continue
		}
		// 换算结果的单位与来源列不同属于正常情形，不影响数据共同单位的判断，否则差额与合计会失去按单位验算的依据。
		if !e.derived {
			mixed = mixed || l.magnitude != 0 && l.magnitude != e.money
			l.magnitude = e.money
		}
		e.abs *= float64(e.money)
		l.amounts.entries = append(l.amounts.entries, e)
	}
	if mixed {
		l.magnitude = 0
	}
	slices.SortStableFunc(l.amounts.entries, func(a, b ledgerEntry) int { return cmpFloat(a.abs, b.abs) })
	l.shareUnits()
}

// lowerBound 返回第一个不小于 lo 的条目位置。
func lowerBound(entries []ledgerEntry, lo float64) int {
	i, _ := slices.BinarySearchFunc(entries, lo, func(e ledgerEntry, t float64) int { return cmpFloat(e.abs, t) })
	return i
}

// find returns the most preferred entry whose value lies in [lo, hi].
func (l *numberLedger) find(lo, hi float64) (ledgerEntry, bool) {
	l.seal()
	i, _ := slices.BinarySearchFunc(l.entries, lo, func(e ledgerEntry, t float64) int {
		if e.abs < t {
			return -1
		}
		if e.abs > t {
			return 1
		}
		return 0
	})
	// i is the first entry not below lo; scan up to hi.
	var best ledgerEntry
	found := false
	for ; i < len(l.entries) && l.entries[i].abs <= hi; i++ {
		if !found || ledgerKindRank[l.entries[i].kind] < ledgerKindRank[best.kind] {
			best, found = l.entries[i], true
		}
	}
	return best, found
}

// match finds the ledger source of a displayed number, if any.
// 写成金额的数字先按折合为元的取值匹配：-1.2亿 对应以万元存放的 -11719。
func (l *numberLedger) match(n displayedNumber) (ledgerEntry, bool) {
	if n.amount() {
		l.seal()
		center, half := n.total()
		if e, ok := l.amounts.find(center-half, center+half); ok {
			return e, true
		}
	}
	for _, c := range n.candidates() {
		if e, ok := l.find(c.center-c.half, c.center+c.half); ok {
			return e, true
		}
	}
	return ledgerEntry{}, false
}

// unmarkedAmount 查找一笔没有出处的金额是否只是把没有登记单位的列按万元读取：4.3 亿元对应存放值 43012.3。没有时返回 nil。
func (l *numberLedger) unmarkedAmount(n displayedNumber) *ledgerEntry {
	if !n.amount() || n.scale == 1e4 {
		return nil
	}
	center, half := n.total()
	center, half = center/1e4, half/1e4
	var best *ledgerEntry
	for _, e := range l.between(center-half, center+half) {
		if e.money != 0 || e.fraction || e.percent || e.quoted || e.abs < 1 || e.kind == ledgerRule || e.kind == ledgerCompute {
			continue
		}
		if best == nil || math.Abs(e.abs-center) < math.Abs(best.abs-center) || e.abs == best.abs && best.column == nil {
			best = &e
		}
	}
	return best
}

// unmarkedAmountHint 说明 unmarkedAmount 找到的原值、两种读法与换算写法。
//
// 没有登记单位时平台无法判断该列是元还是万元（同一单元常两者并存），因此不放行，由智能体按作者说明的口径选定。
// 只写「换算后写入」时，模型常不调用 compute 就原样重交，因此给出可以照抄的计算项，并说明文字正确时不必改动。
func unmarkedAmountHint(n displayedNumber, best *ledgerEntry) string {
	raw := strconv.FormatFloat(best.abs, 'f', -1, 64)
	convert := raw + " * 10000"
	if n.scale > 1e4 {
		convert = raw + " / " + strconv.FormatFloat(n.scale/1e4, 'f', -1, 64)
	}
	name := "指标名称（" + cmp.Or(moneyUnitNames[int64(n.scale)], "万亿元") + "）"
	yuan, _ := amountStyle{}.amountText(best.abs, 2, false)
	_, unit := amountStyle{}.amountText(best.abs, 2, false)
	return fmt.Sprintf("数据中有相近的 %s（%s），该列没有登记金额单位。以万元存放时才是 %s，以元存放时是 %s%s；请先确认它就是要写的对象与指标，再按作者说明的单位与量级判断，以万元存放时先调用 compute 计算 {\"label\":\"%s\",\"expr\":\"%s\"}，算出后这处文字可以保持不变；没有计算就重交仍会退回",
		raw, best.label, n.text, yuan, unit, name, convert)
}

// displayedNumber is one number as written in conclusion or rule text.
type displayedNumber struct {
	text     string  // as written, with its unit: "1.6亿", "23.5%"
	value    float64 // the digits' value
	decimals int     // digits after the decimal point, the display precision
	percent  bool    // followed by % (or ‰ with permille)
	permille bool
	scale    float64 // unit multiplier: 1, or 1e3/1e4/1e6/1e7/1e8/1e12
	start    int     // rune offset in the text
	end      int
	yuan     bool // 单位以「元」结尾，如 867.8万元、1,200元
	counted  bool // 单位后面是量词，如 3万台
	// base 是验算时所用数据的金额单位折合多少元；不为 0 时只按该单位折算，不再接受未换算的数字。
	base float64
}

type numberCandidate struct{ center, half float64 }

// candidates lists the source values the displayed number may stand for,
// each with the rounding window its display precision allows: the digits
// themselves, the ratio behind a percent (23.5% ↔ 0.235), and the base value
// behind a unit (1.6亿 ↔ 160,000,000).
func (n displayedNumber) candidates() []numberCandidate {
	half := 0.5 * math.Pow10(-n.decimals)
	// A bare small integer (no decimals, unit or percent) is a count: it must
	// equal a ledger value rather than round from one, or "12 个组合" would
	// trace to any 12.x figure by coincidence.
	if n.decimals == 0 && !n.percent && !n.permille && n.scale == 1 && n.value < 1000 {
		half = 0
	}
	half += 1e-12 * math.Max(1, n.value) // float64 slack only, far below any display unit
	if n.base > 0 {
		center, wide := n.total()
		return []numberCandidate{{center / n.base, wide / n.base}}
	}
	out := []numberCandidate{{n.value, half}}
	switch {
	case n.percent:
		out = append(out, numberCandidate{n.value / 100, half / 100})
	case n.permille:
		out = append(out, numberCandidate{n.value / 1000, half / 1000})
	case n.scale != 1:
		out = append(out, numberCandidate{n.value * n.scale, half * n.scale})
	}
	return out
}

var numberPattern = regexp.MustCompile(`\d{1,3}(?:,\d{3})+(?:\.\d+)?|\d+(?:\.\d+)?`)

// Units that scale a number, longest first so 万亿 wins over 万.
var numberUnits = []struct {
	word  string
	scale float64
}{{"万亿", 1e12}, {"千万", 1e7}, {"百万", 1e6}, {"亿", 1e8}, {"万", 1e4}, {"千", 1e3}}

// Words after a number that make it a date, time, rank or version rather
// than a quantity.
var numberNonQuantitySuffixes = []string{"个月", "年", "月", "日", "号", "名", "季", "周", "时", "点", "期", "级", "版", "星"}

// Words before a number that make it an ordinal or rank (第 3、前 5、后 2).
// Totals such as 共 36021 单 stay checked.
var numberNonQuantityPrefixes = []rune{'第', '前', '后'}

// extractNumbers finds the quantities in text. Dates, times, ordinals and
// ranks, identifiers (L1, p2, Q3, TOP5) and — when skipSmall is set — bare
// integers from 0 to 10 are left out: they are wording, not figures.
func extractNumbers(text string, skipSmall bool) []displayedNumber {
	return extractNumbersWith(text, skipSmall, false)
}

// extractStatementNumbers finds the numbers a statement value may be written
// as: the quantities, plus the hours, months, ranks and periods that
// extractNumbers leaves out as wording (18时、第3名、11月) — a statement
// asking for 起始小时 18 or 名次 3 is answered by exactly those. Identifiers
// and dates stay out.
func extractStatementNumbers(text string) []displayedNumber {
	return extractNumbersWith(text, false, true)
}

// extractNumbersWith is extractNumbers; keepLabelled keeps numbers that only
// an ordinal prefix (第、前、后) or a date/time/rank suffix (时、月、名…)
// would leave out.
func extractNumbersWith(text string, skipSmall, keepLabelled bool) []displayedNumber {
	runes := []rune(text)
	// Map byte offsets of the regexp to rune offsets.
	byteToRune := make([]int, len(text)+1)
	r := 0
	for i := range text {
		byteToRune[i] = r
		r++
	}
	byteToRune[len(text)] = r

	var out []displayedNumber
	for _, loc := range numberPattern.FindAllStringIndex(text, -1) {
		start, end := byteToRune[loc[0]], byteToRune[loc[1]]
		raw := strings.ReplaceAll(text[loc[0]:loc[1]], ",", "")
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			continue
		}
		decimals := 0
		if dot := strings.IndexByte(raw, '.'); dot >= 0 {
			decimals = len(raw) - dot - 1
		}
		prev, next := rune(0), rune(0)
		if start > 0 {
			prev = runes[start-1]
		}
		if end < len(runes) {
			next = runes[end]
		}
		// Identifiers and codes: L1, p2, Q3, TOP5, v1.2, #d93025.
		if prev < utf8.RuneSelf && (unicode.IsLetter(prev) || prev == '_' || prev == '#') {
			continue
		}
		if next < utf8.RuneSelf && (unicode.IsLetter(next) || next == '_') && next != 'k' && next != 'K' {
			continue
		}
		// Dates and times: 2026-11-01, 2026/11, 11-01, 09:30.
		if (next == '-' || next == '/' || next == ':') && end+1 < len(runes) && unicode.IsDigit(runes[end+1]) {
			continue
		}
		if (prev == '-' || prev == '/' || prev == ':') && start >= 2 && unicode.IsDigit(runes[start-2]) {
			continue
		}
		// 第 13、前 5: the ordinal word may be followed by a space.
		lead := start - 1
		for lead >= 0 && unicode.IsSpace(runes[lead]) {
			lead--
		}
		if !keepLabelled && lead >= 0 && slices.Contains(numberNonQuantityPrefixes, runes[lead]) {
			continue
		}
		rest := strings.TrimLeft(string(runes[end:]), "  ")
		if !keepLabelled && slices.ContainsFunc(numberNonQuantitySuffixes, func(s string) bool { return strings.HasPrefix(rest, s) }) {
			continue
		}
		n := displayedNumber{value: value, decimals: decimals, scale: 1, start: start, end: end}
		suffix := ""
		switch {
		case strings.HasPrefix(rest, "%"), strings.HasPrefix(rest, "％"):
			n.percent, suffix = true, "%"
		case strings.HasPrefix(rest, "‰"):
			n.permille, suffix = true, "‰"
		case strings.HasPrefix(rest, "个百分点"):
			suffix = "个百分点"
		default:
			for _, u := range numberUnits {
				if strings.HasPrefix(rest, u.word) {
					n.scale, suffix = u.scale, u.word
					break
				}
			}
			if n.scale == 1 && (strings.HasPrefix(rest, "k") || strings.HasPrefix(rest, "K")) {
				n.scale, suffix = 1e3, "k"
			}
		}
		n.text = string(runes[start:end]) + suffix
		if !n.percent && !n.permille && suffix != "个百分点" {
			after := strings.TrimSpace(strings.TrimPrefix(rest, suffix))
			n.yuan = strings.HasPrefix(after, "元")
			n.counted = !n.yuan && suffix != "" && countedNoun.MatchString(after)
		}
		if skipSmall && decimals == 0 && suffix == "" && value <= 10 {
			continue
		}
		out = append(out, n)
	}
	return out
}

// numberCheckReport is the reconciliation of a conclusion's numbers against
// the ledger: how many were checked, which have a source and which do not.
type numberCheckReport struct {
	Mode       string          `json:"mode"`
	Status     string          `json:"status"`
	Total      int             `json:"total"`
	Matched    int             `json:"matched"`
	Unmatched  []numberFinding `json:"unmatched,omitempty"`
	Traced     []numberFinding `json:"traced,omitempty"`
	Rejections int             `json:"rejections,omitempty"`
	// Misattributed 是有出处但用在了错误对象上的数字，Source 说明原因；Unclear 是占比基数不清、建议写明的数字。
	Misattributed []numberFinding `json:"misattributed,omitempty"`
	Unclear       []numberFinding `json:"unclear,omitempty"`
}

// numberFinding is one number in the conclusion, where it appears and, when
// traced, its source.
type numberFinding struct {
	Path    string `json:"path"`
	Text    string `json:"text"`
	Context string `json:"context"`
	Source  string `json:"source,omitempty"`
	// hint 是找不到出处时给智能体的改法，只用于退回说明，见 unmarkedAmountHint。
	hint string
	// reason 与 column 是找不到出处的原因类别与来源列名，只写入日志。
	reason, column string
}

// conclusionTexts lists the visible plain text of a report by JSON path.
func conclusionTexts(report *topicConclusionReport) [][2]string {
	out := [][2]string{{"/title", report.Title}}
	for i, s := range report.Sections {
		base := fmt.Sprintf("/sections/%d", i)
		out = append(out, [2]string{base + "/heading", s.Heading})
		for j, item := range s.Items {
			out = append(out, [2]string{fmt.Sprintf("%s/items/%d", base, j), item})
		}
		for j, col := range s.Columns {
			out = append(out, [2]string{fmt.Sprintf("%s/columns/%d", base, j), col})
		}
		for r, row := range s.Rows {
			for c, cell := range row {
				out = append(out, [2]string{fmt.Sprintf("%s/rows/%d/%d", base, r, c), cell})
			}
		}
	}
	for i := range out {
		out[i][1] = stripConclusionInlineHTML(out[i][1])
	}
	return out
}

// unitConversion 匹配计量单位之间的换算说明。
var unitConversion = regexp.MustCompile(`1\s*(?:千|万|亿)元\s*(?:[=＝]|等于|即|合)\s*(?:10,?000|1,?000|100,?000,?000)\s*元`)

// datasetCountUnit 匹配数字之后的「个数据集」「个主题数据集」。
var datasetCountUnit = regexp.MustCompile(`^\s*个\s*(主题|业务|指标|授权)?数据集`)

// countsDatasets 判断数字是否在说明单元的数据集数量，且与实际数量相同。
func (l *numberLedger) countsDatasets(runes []rune, n displayedNumber) bool {
	return l.datasets > 0 && n.value == float64(l.datasets) && n.scale == 1 && !n.percent && datasetCountUnit.MatchString(string(runes[n.end:]))
}

// checkConclusionNumbers reconciles every quantity in the report's visible
// text against the ledger.
func checkConclusionNumbers(report *topicConclusionReport, ledger *numberLedger, mode string) *numberCheckReport {
	check := &numberCheckReport{Mode: mode, Status: numberCheckPassed}
	for _, pt := range conclusionTexts(report) {
		path, text := pt[0], pt[1]
		runes := []rune(text)
		header, isCell := cellColumnHeader(report, path)
		for _, n := range extractNumbers(text, true) {
			if unitConversion.MatchString(numberContext(runes, n.start, n.end)) && (n.value == 10000 || n.value == 1000 || n.value == 100000000) {
				continue // 「1 万元 = 10,000 元」是单位换算说明，不是数据
			}
			if isCell {
				// A rank or sequence column numbers rows; it cites nothing.
				if rankColumn(header) && n.decimals == 0 && !n.percent && n.scale == 1 {
					continue
				}
				// A bare cell takes the unit its column header states: 1813.00
				// under 「销售额（万元）」 stands for 18,130,000.
				if n.scale == 1 && !n.percent {
					if scale := headerUnitScale(header); scale > 1 {
						n.scale = scale
						n.yuan = n.yuan || strings.Contains(headerUnitPattern.FindString(header), "元")
						n.counted = !n.yuan && countedHeader.MatchString(header)
					} else if yuanHeader.MatchString(header) {
						n.yuan = true
					}
				}
			}
			check.Total++
			finding := numberFinding{Path: path, Text: n.text, Context: numberContext(runes, n.start, n.end)}
			// 比值直接加百分号（0.26 写成 0.26%）数字虽有出处，量级却错了 100 倍：列为不符并给出正确写法。
			if e, ok := ledger.bareRatioPercent(n); ok {
				check.Matched++
				check.Status = numberCheckUnmatched
				shown := strconv.FormatFloat(n.value*100, 'f', max(n.decimals-2, 0), 64)
				finding.Source = fmt.Sprintf("%s 是以小数存放的比值（%s），直接加百分号小了 100 倍；写成百分数须乘 100，应为 %s%%", strconv.FormatFloat(n.value, 'f', -1, 64), e.label, shown)
				if len(check.Misattributed) < numberCheckMaxFindings {
					check.Misattributed = append(check.Misattributed, finding)
				}
				continue
			}
			// 数字取自结果而单位写错（867.8 万元写成 867.8亿）：列为不符并给出正确写法。
			conflict, _, wrong := ledger.amountConflict(n)
			if wrong && ledger.prove != nil && !isCell && ledger.magnitude > 0 {
				scaled := n
				scaled.base = float64(ledger.magnitude)
				wrong = ledger.prove(text, scaled) == ""
			}
			if wrong {
				check.Matched++
				check.Status = numberCheckUnmatched
				finding.Source = amountConflictNote(n, conflict, ledger.style)
				if len(check.Misattributed) < numberCheckMaxFindings {
					check.Misattributed = append(check.Misattributed, finding)
				}
				continue
			}
			if e, ok := ledger.misreadAmount(n); ok {
				check.Matched++
				check.Status = numberCheckUnmatched
				finding.Source = amountConflictNote(n, e, ledger.style)
				if len(check.Misattributed) < numberCheckMaxFindings {
					check.Misattributed = append(check.Misattributed, finding)
				}
				continue
			}
			// 换算结果的单位不明时不能只凭数字相同放行，说明如何补上单位。
			if hint := ledger.unstatedConversion(n); hint != "" {
				finding.hint, finding.reason = hint, "unstated_conversion"
				if len(check.Unmatched) < numberCheckMaxFindings {
					check.Unmatched = append(check.Unmatched, finding)
				}
				continue
			}
			source := ""
			if ledger.countsDatasets(runes, n) {
				source = "本单元数据集数量"
			} else if e, ok := ledger.match(n); ok {
				source = e.label
			} else if e, ok := ledger.sharedReading(n); ok {
				source = e.label
			} else if ledger.prove != nil && !isCell {
				// 金额单位已知时按该单位验算推算值，单位写错的差额、合计不能通过。
				if n.amount() && ledger.magnitude > 0 {
					n.base = float64(ledger.magnitude)
				}
				source = ledger.prove(text, n)
			}
			if source != "" {
				check.Matched++
				finding.Source = source
				if len(check.Traced) < numberCheckMaxFindings {
					check.Traced = append(check.Traced, finding)
				}
				continue
			}
			if e := ledger.unmarkedAmount(n); e != nil {
				finding.hint, finding.reason = unmarkedAmountHint(n, e), "unregistered_unit"
				if e.column != nil {
					finding.column = e.column.name
				}
			}
			if len(check.Unmatched) < numberCheckMaxFindings {
				check.Unmatched = append(check.Unmatched, finding)
			}
		}
	}
	if check.Total > check.Matched {
		check.Status = numberCheckUnmatched
	}
	return check
}

// cellColumnHeader returns the column header of a table cell path
// (/sections/i/rows/r/c); false for any other path.
func cellColumnHeader(report *topicConclusionReport, path string) (string, bool) {
	var i, r, c int
	if n, err := fmt.Sscanf(path, "/sections/%d/rows/%d/%d", &i, &r, &c); err != nil || n != 3 {
		return "", false
	}
	if i < 0 || i >= len(report.Sections) || c < 0 || c >= len(report.Sections[i].Columns) {
		return "", true
	}
	return stripConclusionInlineHTML(report.Sections[i].Columns[c]), true
}

// rankColumnPattern matches headers of columns that number rows.
var rankColumnPattern = regexp.MustCompile(`(?i)^\s*(排名|名次|排序|序号|编号|行号|no\.?|#|rank)\s*$`)

// rankColumn reports whether a header names a rank or sequence column.
func rankColumn(header string) bool { return rankColumnPattern.MatchString(header) }

// headerUnitPattern finds the magnitude unit a header states at its end,
// bracketed or not: 「销售额（万元）」「客流 (万人次)」「营收亿元」.
var headerUnitPattern = regexp.MustCompile(`(万亿|千万|百万|亿|万|千)\s*(元|人次|人|件|个|台|户|笔|吨|次|辆|套|单)?\s*[)）]?\s*$`)

// countedHeader 匹配表头末尾带量词的单位，如「客流（万人次）」。
var countedHeader = regexp.MustCompile(`(?:人次|人|件|个|台|户|笔|吨|次|辆|套|单)\s*[)）]?\s*$`)

// headerUnitScales maps the units headerUnitPattern finds to multipliers.
var headerUnitScales = map[string]float64{"万亿": 1e12, "千万": 1e7, "百万": 1e6, "亿": 1e8, "万": 1e4, "千": 1e3}

// headerUnitScale returns the multiplier of the unit a column header states,
// or 1 when it states none.
func headerUnitScale(header string) float64 {
	m := headerUnitPattern.FindStringSubmatch(header)
	if m == nil {
		return 1
	}
	return headerUnitScales[m[1]]
}

// numberContext is the text around a number, for locating it in feedback.
func numberContext(runes []rune, start, end int) string {
	from, to := max(0, start-numberContextRunes), min(len(runes), end+numberContextRunes)
	prefix, suffix := "", ""
	if from > 0 {
		prefix = "…"
	}
	if to < len(runes) {
		suffix = "…"
	}
	return prefix + strings.TrimSpace(string(runes[from:to])) + suffix
}

// gateFeedback tells the agent which numbers lack a source and how to fix it.
func (c *numberCheckReport) gateFeedback() string {
	var b strings.Builder
	if c.Total > c.Matched {
		c.untracedFeedback(&b)
	}
	c.ownerFeedback(&b, c.Misattributed, "处表述与数据不符，结论暂不交付：", "请按数据改正，并检查引用它的标题、小结与合计是否需要一并修改。")
	c.ownerFeedback(&b, c.Unclear, "处占比与数量对应不上：", "请更正，或写明占比的基数。")
	return b.String()
}

// ownerFeedback 逐条列出归属问题及其依据。
func (c *numberCheckReport) ownerFeedback(b *strings.Builder, items []numberFinding, title, advice string) {
	if len(items) == 0 {
		return
	}
	if b.Len() > 0 {
		b.WriteString("\n")
	}
	fmt.Fprintf(b, "结论中有 %d %s", len(items), title)
	for i, f := range items {
		if i == 10 {
			fmt.Fprintf(b, "\n…另有 %d 处", len(items)-10)
			break
		}
		fmt.Fprintf(b, "\n- 「%s」中的 %s：%s", f.Context, f.Text, f.Source)
	}
	b.WriteString("\n" + advice)
}

// untracedFeedback 列出找不到出处的数字。
func (c *numberCheckReport) untracedFeedback(b *strings.Builder) {
	fmt.Fprintf(b, "结论中有 %d 个数字无法在本次加工结果集、查询结果或 compute 计算结果中找到出处，结论暂不交付：", c.Total-c.Matched)
	for i, f := range c.Unmatched {
		if i == 10 {
			fmt.Fprintf(b, "\n…另有 %d 个", len(c.Unmatched)-10)
			break
		}
		fmt.Fprintf(b, "\n- 「%s」中的 %s", f.Context, f.Text)
		if f.hint != "" {
			b.WriteString("：" + f.hint)
		}
	}
	b.WriteString("\n请从加工结果集或查询结果取数；占比、差额、增速、均值等派生数字先用 compute 计算再写入（展示时可四舍五入）；无法溯源的数字请删除或改写后重新提交。")
}

// computeLiteralAllowed reports whether a literal may appear in a compute
// expression without a ledger source: small integers (round places, simple
// multipliers) and powers of ten (unit conversion).
func computeLiteralAllowed(v *big.Rat) bool {
	if !v.IsInt() || v.Sign() < 0 {
		return false
	}
	n := v.Num()
	if n.Cmp(big.NewInt(12)) <= 0 {
		return true
	}
	ten := big.NewInt(10)
	p := new(big.Int).Set(n)
	for p.Cmp(big.NewInt(1)) > 0 {
		q, m := new(big.Int).QuoRem(p, ten, new(big.Int))
		if m.Sign() != 0 {
			return false
		}
		p = q
	}
	return n.Cmp(big.NewInt(1_000_000_000_000)) <= 0
}

// exprLiterals collects the numeric literals of a compiled expression; the
// decimal places of round and the bounds of range_min/range_max are settings,
// not figures, and are skipped.
func exprLiterals(n mcpExprNode, out *[]mcpExprNumber) {
	switch x := n.(type) {
	case mcpExprNumber:
		*out = append(*out, x)
	case mcpExprNegate:
		exprLiterals(x.inner, out)
	case mcpExprBinary:
		exprLiterals(x.left, out)
		exprLiterals(x.right, out)
	case mcpExprCompare:
		exprLiterals(x.left, out)
		exprLiterals(x.right, out)
	case mcpExprLogic:
		exprLiterals(x.left, out)
		exprLiterals(x.right, out)
	case mcpExprNot:
		exprLiterals(x.inner, out)
	case mcpExprAggregate:
		if x.inner != nil {
			exprLiterals(x.inner, out)
		}
	case mcpExprCall:
		for i, arg := range x.args {
			// Decimal places and range bounds are settings, not figures.
			if (x.name == "round" && i == 1) || (strings.HasPrefix(x.name, "range_") && i < 2) || (x.name == "pick" && i == 0) {
				continue
			}
			exprLiterals(arg, out)
		}
	}
}

// literalNumber reads a literal as a displayed number at its written precision.
func literalNumber(lit mcpExprNumber) displayedNumber {
	f, _ := lit.value.Float64()
	decimals := 0
	if dot := strings.IndexByte(lit.text, '.'); dot >= 0 {
		decimals = len(lit.text) - dot - 1
	}
	return displayedNumber{text: lit.text, value: math.Abs(f), decimals: decimals, scale: 1}
}
