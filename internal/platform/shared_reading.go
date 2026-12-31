package platform

import (
	"cmp"
	"math"
	"regexp"
	"slices"
	"strings"
)

// 接口常不登记金额单位，甚至单位字段写「元」而实际以万元存放，平台不能自行推定。智能体按作者说明逐个用 compute 换算，
// 几十个金额里漏算一两个时，漏算的那几个找不到出处，退回次数用完后整句被删，正确的内容随之丢失。
//
// 这里只沿用智能体已经写明的口径：同一列或同一行的另一个数值已换算并注明单位（265684.61 / 10000，名称写明「亿元」，
// 说明该列以万元存放），其余数值按同一口径核对。口径互相矛盾、数值大到可能以元存放时不沿用，仍须逐个换算。

const (
	// sharedReadingLimit 是可以沿用口径的原值上限：7 位及以上的整数可能以元存放，125 亿与 125 万无从区分。
	sharedReadingLimit = 1e6
	// yuanColumnFloor 是一列以元存放的迹象：以万元存放时该值已达一万亿元。
	yuanColumnFloor = 1e8
	// sharedRowSpread 是同一行两个金额可以相差的倍数。单位不同的两列相差约一万倍，远在此范围之外。
	sharedRowSpread = 10
)

// cellColumn 说明台账条目取自哪份数据的哪一列。
type cellColumn struct {
	table, field, name string
	// unit 是登记的单位；不是金额单位时（人、%），该列不参与金额口径的沿用。
	unit string
	// block 标识一次登记的各行，同一 block 内行号相同即同一行。
	block *int
}

// columnID 是跨多次登记识别同一列的键。查询结果中自拟的汇总别名没有 table，只在本次查询内有效。
type columnID struct {
	table, field string
	block        *int
}

func (c *cellColumn) id() columnID {
	if c.table == "" {
		return columnID{field: c.field, block: c.block}
	}
	return columnID{table: c.table, field: c.field}
}

// rowID 标识一次登记中的一行。
type rowID struct {
	block *int
	row   int
}

// amountReading 是一项换算表明的来源口径：values 各原值以 money（折合元数）为单位存放。
type amountReading struct {
	money  int64
	values []float64
}

// statedReadings 汇总各列、各行已经表明的口径；money 为 0 表示互相矛盾，不可沿用。
type statedReadings struct {
	columns map[columnID]int64
	rows    map[rowID]rowReading
	largest map[columnID]float64
}

type rowReading struct {
	money  int64
	values []float64
}

// readingOf 从一项已写明单位的换算中得出来源口径；无法确定时返回 nil。
func readingOf(node mcpExprNode, unit figureUnit, stated int64) *amountReading {
	if unit.kind != figureRaw || unit.factor == 1 || stated == 0 {
		return nil
	}
	source := float64(stated) / unit.factor
	money := int64(math.Round(source))
	if money < 1 || math.Abs(source-float64(money)) > 1e-6 || moneyUnitNames[money] == "" {
		return nil
	}
	var literals []mcpExprNumber
	exprLiterals(node, &literals)
	out := &amountReading{money: money}
	for _, lit := range literals {
		if !computeLiteralAllowed(lit.value) {
			out.values = append(out.values, math.Abs(literalNumber(lit).value))
		}
	}
	return out
}

// moneyCell 判断条目能否参与口径沿用：取自没有登记单位的数值单元格，且不是比率或数量。
func (e *ledgerEntry) moneyCell() bool {
	return e.cell && e.column != nil && e.column.unit == "" && e.money == 0 && !e.fraction && !e.percent && !e.quoted &&
		!countName.MatchString(e.column.name)
}

// shareUnits 由各项换算得出列与行的口径，封存台账时调用。同一数值出现在多个列时不知取自哪一列，不作依据；
// 换算的原值本身大到可能以元存放时也不作依据，避免一次误标影响整列。
func (l *numberLedger) shareUnits() {
	l.shared = nil
	var readings []*amountReading
	for i := range l.entries {
		if r := l.entries[i].reading; r != nil {
			readings = append(readings, r)
		}
	}
	if len(readings) == 0 {
		return
	}
	s := &statedReadings{columns: map[columnID]int64{}, rows: map[rowID]rowReading{}, largest: map[columnID]float64{}}
	for i := range l.entries {
		if e := &l.entries[i]; e.cell && e.column != nil {
			s.largest[e.column.id()] = max(s.largest[e.column.id()], e.abs)
		}
	}
	for _, r := range readings {
		for _, v := range r.values {
			if v >= sharedReadingLimit {
				continue
			}
			tiny := 1e-9 * math.Max(1, v)
			var cells []ledgerEntry
			for _, e := range l.between(v-tiny, v+tiny) {
				if e.moneyCell() {
					cells = append(cells, e)
				}
			}
			if len(cells) == 0 || slices.ContainsFunc(cells, func(e ledgerEntry) bool { return e.column.id() != cells[0].column.id() }) {
				continue
			}
			column := cells[0].column.id()
			if known, ok := s.columns[column]; ok && known != r.money {
				s.columns[column] = 0
			} else {
				s.columns[column] = r.money
			}
			for _, e := range cells {
				at := rowID{e.column.block, e.row}
				row, ok := s.rows[at]
				if ok && row.money != r.money {
					row.money = 0
				} else {
					row.money = r.money
				}
				row.values = append(row.values, e.abs)
				s.rows[at] = row
			}
		}
	}
	l.shared = s
}

// sharedReading 按同列或同行已写明的口径为一笔金额找出处。只有原值按该口径折合后与所写金额一致时才成立，
// 单位或量级写错的金额仍然找不到。
func (l *numberLedger) sharedReading(n displayedNumber) (ledgerEntry, bool) {
	l.seal()
	if l.shared == nil || !n.amount() || n.scale == 1 || n.digits() < 2 {
		return ledgerEntry{}, false
	}
	center, half := n.total()
	for _, money := range []int64{1e3, 1e4, 1e6} {
		for _, e := range l.between((center-half)/float64(money), (center+half)/float64(money)) {
			if l.shared.unitOf(e) == money {
				e.label += "，单位与已换算的同列或同行金额相同，为" + moneyUnitNames[money]
				return e, true
			}
		}
	}
	return ledgerEntry{}, false
}

// unitOf 返回一个单元格按同列或同行口径得出的单位，无法确定或互相矛盾时为 0。
func (s *statedReadings) unitOf(e ledgerEntry) int64 {
	if !e.moneyCell() || e.abs < 1 || e.abs >= sharedReadingLimit || s.largest[e.column.id()] >= yuanColumnFloor {
		return 0
	}
	column, known := s.columns[e.column.id()]
	row, beside := s.rows[rowID{e.column.block, e.row}]
	switch {
	case known && beside && column != row.money:
		return 0
	case known:
		return column
	case beside && slices.ContainsFunc(row.values, func(v float64) bool {
		return v > 0 && e.abs <= v*sharedRowSpread && v <= e.abs*sharedRowSpread
	}):
		return row.money
	}
	return 0
}

// misreadAmount 找出照抄原值却写错单位的金额：同列已表明以万元存放，92078.44 写成「92,078.44 亿元」。
// 没有登记单位的列原先只比对数字，这种写法会通过。相同数字另有不能判断单位的出处，或按所写单位折合后另有出处时不作判断。
func (l *numberLedger) misreadAmount(n displayedNumber) (ledgerEntry, bool) {
	l.seal()
	if l.shared == nil || !n.amount() || n.digits() < amountMinDigits {
		return ledgerEntry{}, false
	}
	center, half := n.total()
	if _, ok := l.amounts.find(center-half, center+half); ok || n.scale != 1 && len(l.between(center-half, center+half)) > 0 {
		return ledgerEntry{}, false
	}
	if _, ok := l.sharedReading(n); ok {
		return ledgerEntry{}, false
	}
	half = 0.5*math.Pow10(-n.decimals) + 1e-12*math.Max(1, n.value)
	var hit ledgerEntry
	for _, e := range l.between(n.value-half, n.value+half) {
		if e.column == nil && e.cell || e.kind == ledgerContext && !e.cell {
			continue // 同一单元格按文字重复登记的条目
		}
		money := l.shared.unitOf(e)
		if money == 0 || float64(money) == n.scale || hit.money != 0 && hit.money != money {
			return ledgerEntry{}, false
		}
		hit = e
		hit.money = money
	}
	return hit, hit.money != 0
}

// digitRun 匹配连续的数字、小数点与千分位。
var digitRun = regexp.MustCompile(`[0-9][0-9,.]*`)

// findingForm 概括一处数字问题的类别、写法与来源列名，供日志排查。不含任何数值与正文。
func findingForm(kind string, f numberFinding) string {
	form := kind + ":" + digitRun.ReplaceAllString(strings.Join(strings.Fields(f.Text), ""), "#")
	if f.column != "" {
		form += "@" + digitRun.ReplaceAllString(clipBytes(f.column, 60), "#")
	}
	return form
}

// findingForms 按问题类别列出一次核对中的各处问题：unregistered_unit 是来源列没有登记单位，unstated_conversion 是换算后没有
// 写明单位，no_source 是没有相近的数值，conflict 是与数据不符。
func findingForms(check *numberCheckReport) []string {
	var out []string
	for _, f := range check.Unmatched {
		out = append(out, findingForm(cmp.Or(f.reason, "no_source"), f))
	}
	for _, f := range check.Misattributed {
		out = append(out, findingForm("conflict", f))
	}
	return out
}
