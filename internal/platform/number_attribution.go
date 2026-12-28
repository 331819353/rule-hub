package platform

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"rulehub/internal/engine"
)

// 数字溯源（number_ledger.go）只确认数字在本次数据中出现过，不能发现「数字对、对象错」：
// 某对象的数量是 7（占 46.67%），却写成另一项指标恰好有的 40.00%。这里用完整数据重新计算，核对五类可以证明的矛盾：
//  1. 「N 个、占 P%」中的 N 与 P 对应不到任何总数；
//  2. 能认出对象且 N 正是它的数量时，P 不是它在任何指标上的占比；
//  3. 「两个各占 P%，合计占 Q%」中的 Q 不是 P 的相应倍数（number_attribution_sum.go）；
//  4. 「占华南收入 P%」写明了基数对象，P 却是对总计的占比；
//  5. 只谈一个对象的句子或表格行里，数字只属于同一维度的其他对象。
// 无法确定对象或基数的写法只要求写清楚，不据此判定结论未通过。

const (
	attributionMaxEntities = 400 // 取值更多的文本列视为明细编号，不当作对象
	attributionMinRunes    = 2
)

// attributionMeasure 是一个对象在某个指标上的值与该指标的总计。
type attributionMeasure struct {
	name         string
	value, total float64
}

// share 返回百分数形式的占比；总计不为正时没有意义。
func (m attributionMeasure) share() (float64, bool) {
	if m.total <= 0 || m.value < 0 {
		return 0, false
	}
	return m.value / m.total * 100, true
}

// attributionEntity 是数据中的一个对象（文本列的一个取值）。
type attributionEntity struct {
	name     string
	dims     []string             // 所在的列，同列的取值互为「其他对象」
	measures []attributionMeasure // 行数与各可加列的合计
	cells    []float64            // 所在行的原始数值
	// details 是很长的明细中的原始数值，只用来说明数字可能属于本对象，不能据此断定数字属于它而不属于别人：
	// 明细的流水号覆盖了大量整数，几乎总能碰巧对上。
	details []float64
}

// attributionIndex 汇总本次可用数据中的对象。totals 是各数据集的行数、列合计与去重数，可作为占比的基数。
type attributionIndex struct {
	entities []*attributionEntity
	byName   map[string]*attributionEntity
	totals   []float64
	groups   []attributionGroup
}

// add 登记一个完整读取的数据集。
func (x *attributionIndex) add(columns []engine.Column, rows []body) {
	if len(rows) == 0 {
		return
	}
	if x.byName == nil {
		x.byName = map[string]*attributionEntity{}
	}
	type numeric struct {
		field, name string
		additive    bool
		values      []float64
		valid       []bool
		total       float64
	}
	var numbers []numeric
	var texts []engine.Column
	for _, col := range columns {
		if strings.HasPrefix(col.Field, "_") {
			continue
		}
		n := numeric{field: col.Field, name: col.Field, additive: additiveColumn(col.Field, col), values: make([]float64, len(rows)), valid: make([]bool, len(rows))}
		if col.Label != "" {
			n.name = col.Label
		}
		isNumeric, seen := true, false
		for i, row := range rows {
			v := row[col.Field]
			if isMCPNull(v) {
				continue
			}
			r, ok := parseMCPRat(v)
			if _, isBool := v.(bool); !ok || isBool {
				isNumeric = false
				break
			}
			f, _ := r.Float64()
			n.values[i], n.valid[i], seen = f, true, true
			n.total += f
		}
		switch strings.ToLower(col.Type) {
		case "string", "text":
			isNumeric = false
		}
		if isNumeric && seen {
			numbers = append(numbers, n)
			if n.additive {
				x.totals = append(x.totals, n.total)
			}
		} else if !isNumeric {
			texts = append(texts, col)
		}
	}
	x.totals = append(x.totals, float64(len(rows)))
	for _, col := range texts {
		groups := map[string][]int{}
		for i, row := range rows {
			if s, ok := row[col.Field].(string); ok && strings.TrimSpace(s) != "" {
				groups[strings.TrimSpace(s)] = append(groups[strings.TrimSpace(s)], i)
			}
		}
		x.totals = append(x.totals, float64(len(groups)))
		if len(groups) > attributionMaxEntities {
			continue
		}
		dim := col.Field
		if col.Label != "" {
			dim = col.Label
		}
		group := attributionGroup{dim: dim, totals: []float64{float64(len(rows))}, values: [][]float64{nil}}
		for _, n := range numbers {
			if n.additive {
				group.totals, group.values = append(group.totals, n.total), append(group.values, nil)
			}
		}
		for name, members := range groups {
			group.values[0] = append(group.values[0], float64(len(members)))
			measure := 1
			for _, n := range numbers {
				if !n.additive {
					continue
				}
				sum := 0.0
				for _, i := range members {
					sum += n.values[i]
				}
				group.values[measure] = append(group.values[measure], sum)
				measure++
			}
			if len([]rune(name)) < attributionMinRunes || numberPattern.FindString(name) == name {
				continue
			}
			e := x.byName[name]
			if e == nil {
				e = &attributionEntity{name: name}
				x.byName[name] = e
				x.entities = append(x.entities, e)
			}
			if !slices.Contains(e.dims, dim) {
				e.dims = append(e.dims, dim)
			}
			e.measures = append(e.measures, attributionMeasure{name: "记录数", value: float64(len(members)), total: float64(len(rows))})
			for _, n := range numbers {
				sum := 0.0
				for _, i := range members {
					if n.valid[i] {
						sum += n.values[i]
						if len(rows) > ledgerWholeRows {
							e.details = append(e.details, n.values[i])
						} else {
							e.cells = append(e.cells, n.values[i])
						}
					}
				}
				if n.additive {
					e.measures = append(e.measures, attributionMeasure{name: n.name, value: sum, total: n.total})
				}
			}
		}
		x.groups = append(x.groups, group)
	}
}

// displays 判断显示的数字能否由 value 按显示精度得到；百分数同时接受比率写法。
func displays(n displayedNumber, value float64) bool {
	for _, c := range n.candidates() {
		if math.Abs(math.Abs(value)-c.center) <= c.half {
			return true
		}
	}
	return false
}

// owns 判断数字是否属于该对象：原始数值、数量、合计或占比。
func (e *attributionEntity) owns(n displayedNumber) bool {
	if slices.ContainsFunc(e.cells, func(v float64) bool { return displays(n, v) }) {
		return true
	}
	return slices.ContainsFunc(e.measures, func(m attributionMeasure) bool {
		if displays(n, m.value) {
			return true
		}
		share, ok := m.share()
		return ok && n.percent && displays(n, share)
	})
}

// entityMention 是文字中提到的一个对象，位置以 rune 计。
type entityMention struct {
	entity     *attributionEntity
	start, end int
}

// longToken 匹配编号、哈希等长标识，结论中常只写开头几位。
var longToken = regexp.MustCompile(`[0-9A-Za-z][0-9A-Za-z_-]{5,}`)

// mentions 找出文字中提到的对象；名称互相包含时取最长的，长标识可以只写唯一的开头。
func (x *attributionIndex) mentions(text string) []entityMention {
	var out []entityMention
	taken := make([]bool, len(text))
	claim := func(e *attributionEntity, start, end int) {
		if slices.Contains(taken[start:end], true) {
			return
		}
		for i := start; i < end; i++ {
			taken[i] = true
		}
		out = append(out, entityMention{entity: e, start: len([]rune(text[:start])), end: len([]rune(text[:end]))})
	}
	word := func(i int) bool {
		return i >= 0 && i < len(text) && (text[i] == '_' || text[i] < 0x80 && (unicode.IsLetter(rune(text[i])) || unicode.IsDigit(rune(text[i]))))
	}
	candidates := []*attributionEntity{}
	for _, e := range x.entities {
		if strings.Contains(text, e.name) {
			candidates = append(candidates, e)
		}
	}
	slices.SortFunc(candidates, func(a, b *attributionEntity) int { return len(b.name) - len(a.name) })
	for _, e := range candidates {
		for from := 0; ; {
			at := strings.Index(text[from:], e.name)
			if at < 0 {
				break
			}
			start, end := from+at, from+at+len(e.name)
			from = end
			// 英文数字编号须是完整的词：S1 不应匹配 S10。
			if word(start) && word(start-1) || word(end-1) && word(end) {
				continue
			}
			claim(e, start, end)
		}
	}
	for _, loc := range longToken.FindAllStringIndex(text, -1) {
		token := text[loc[0]:loc[1]]
		var found *attributionEntity
		unique := true
		for _, e := range x.entities {
			if len(e.name) > len(token) && strings.HasPrefix(e.name, token) {
				unique = found == nil
				found = e
				if !unique {
					break
				}
			}
		}
		if found != nil && unique {
			claim(found, loc[0], loc[1])
		}
	}
	slices.SortFunc(out, func(a, b entityMention) int { return a.start - b.start })
	return out
}

var (
	// shareLink 匹配数量与占比之间的文字：「个任务、占 」「个（」「笔（占比 」。
	// 「3 个档位各占 33.33%」的 3 是对象个数而不是数量，没有顿号时不接受「各占」。
	shareLink = regexp.MustCompile(`^\s*(\p{Han}{0,6}?)\s*(?:(?:[、，,]\s*各?)?(占比|占)\s*(?:各|约为|约|为|达)?|[（(]\s*各?\s*(占比|占)?\s*约?)\s*$`)
	// shareUnitStop 出现在数量与占比之间时，两者说的不是同一件事。
	shareUnitStop = regexp.MustCompile(`[占率比增降升减同环各]`)
	// countUnit 是数量后的量词。没有量词的数字多半是标签（「代次 2 至 4 占 60%」），不是数量。
	countUnit = regexp.MustCompile(`^(?:[个笔件家条元台次人项户种套辆吨万亿千名份]|单$)`)
	// differenceLead 表示数量是与其他对象的差额（「比华东少 34,101.00 元」），后面的占比不以它为分子。
	differenceLead = regexp.MustCompile(`[比较差][^。；;，,、]{0,12}$|[多少高低]\s*$`)
	// groupWords 表示数字属于若干对象的合计或剩余部分，不归到前面提到的单个对象。
	groupWords = regexp.MustCompile(`合计|共计|总计|两者|三者|二者|其余|其他|除|之外|剩余|前[一二两三四五六七八九十\d]`)
	// compareWords 表示句中会引用其他对象的数字。
	compareWords = regexp.MustCompile(`比|较|低于|高于|相差|差距|差额|超过|超出|不及|倍|第一|首位|最高|最低|最大|最小|平均|均值|合计|总计|整体|全部|领先|落后|其余|其他|除|而|至|到|对比|相同|持平|并列|介于|目标|阈值|同比|环比`)
)

// attributionFinding 是一处归属问题。hard 为可以证明的错误，否则只是写得不清楚。
type attributionFinding struct {
	numberFinding
	hard bool
}

// sharePair 是文字中的「数量 + 占比」。
type sharePair struct {
	count, share displayedNumber
	explicit     bool // 写明了「占」
}

// sharePairs 找出文字中相邻的数量与占比。占比后面接「的销售额」等时基数已另外写明，不核对。
func sharePairs(text string, numbers []displayedNumber) []sharePair {
	runes := []rune(text)
	var out []sharePair
	for i := 0; i+1 < len(numbers); i++ {
		count, share := numbers[i], numbers[i+1]
		if count.percent || count.permille || !share.percent || share.value <= 0 || share.value > 100 || count.value <= 0 {
			continue
		}
		m := shareLink.FindStringSubmatch(string(runes[count.end:share.start]))
		if m == nil || !countUnit.MatchString(m[1]) || shareUnitStop.MatchString(m[1]) || differenceLead.MatchString(string(runes[:count.start])) {
			continue
		}
		after := strings.TrimSpace(string(runes[share.end:]))
		after = strings.TrimSpace(strings.TrimLeft(after, "%％"))
		if r := []rune(after); len(r) > 0 && unicode.Is(unicode.Han, r[0]) {
			continue
		}
		out = append(out, sharePair{count: count, share: share, explicit: m[2] != "" || m[3] != ""})
	}
	return out
}

// supported 判断是否存在一个总数使 count/总数 显示为 share。strict 时不接受加工结果中的普通单元格作总数：
// 对象已确定时，基数应是行数、列合计、查询或计算结果，否则某个无关单元格会碰巧使错误成立。
// 数据可能本来就以「万元」登记，因此数量既按换算后的量级、也按原样写出的数值各核对一次。
func (p sharePair) supported(l *numberLedger, x *attributionIndex, strict bool) bool {
	if p.count.scale != 1 {
		unscaled := p
		unscaled.count.scale = 1
		if unscaled.supported(l, x, strict) {
			return true
		}
	}
	value := p.count.value * p.count.scale
	halfCount, halfShare := 0.5*math.Pow10(-p.count.decimals)*p.count.scale, 0.5*math.Pow10(-p.share.decimals)
	if p.count.decimals == 0 && p.count.scale == 1 && p.count.value < 1000 {
		halfCount = 0
	}
	low, high := (value-halfCount)/(p.share.value+halfShare)*100, math.Inf(1)
	if p.share.value > halfShare {
		high = (value + halfCount) / (p.share.value - halfShare) * 100
	}
	low, high = low*(1-1e-9), high*(1+1e-9)
	if slices.ContainsFunc(x.totals, func(t float64) bool { return t >= low && t <= high }) {
		return true
	}
	return l.any(low, high, func(e ledgerEntry) bool {
		return e.kind != ledgerRule && (!strict || !e.cell || e.kind == ledgerQuery)
	})
}

// segmentEntities 返回一处数字所说的对象：从上一句或上一处数字之后算起，提到一个对象，或以「各」并列多个对象。
func segmentEntities(runes []rune, mentions []entityMention, from, at int) []*attributionEntity {
	for i := at - 1; i >= from; i-- {
		if strings.ContainsRune("。；;\n！？", runes[i]) {
			from = i + 1
			break
		}
	}
	segment := string(runes[from:at])
	if groupWords.MatchString(segment) {
		return nil
	}
	var out []*attributionEntity
	for _, m := range mentions {
		if m.start >= from && m.end <= at && !slices.Contains(out, m.entity) {
			out = append(out, m.entity)
		}
	}
	if len(out) > 1 && !strings.Contains(segment, "各") {
		return nil
	}
	return out
}

// checkAttribution 核对结论中数字与对象的归属。
func checkAttribution(report *topicConclusionReport, l *numberLedger, x *attributionIndex) []attributionFinding {
	if x == nil || len(x.totals) == 0 {
		return nil
	}
	var out []attributionFinding
	for _, pt := range conclusionTexts(report) {
		path, text := pt[0], pt[1]
		runes := []rune(text)
		numbers := extractNumbers(text, false)
		header, isCell := cellColumnHeader(report, path)
		mentions := x.mentions(text)
		var rowEntities []*attributionEntity
		if isCell {
			rowEntities = x.cellEntities(report, path, header)
		}
		report := func(n displayedNumber, start, end int, hard bool, message string) {
			out = append(out, attributionFinding{hard: hard, numberFinding: numberFinding{Path: path, Text: n.text, Context: numberContext(runes, start, end), Source: message}})
		}
		// 一、数量与占比。
		last := 0
		for _, p := range sharePairs(text, numbers) {
			from := last
			last = p.share.end
			// 括号中的百分数可能是增幅；同一段文字写了「占」，才把它当作占比。
			if !p.explicit && !strings.Contains(text, "占") && !strings.Contains(header, "占") {
				continue
			}
			entities := segmentEntities(runes, mentions, from, p.count.start)
			if len(entities) == 0 && len(rowEntities) == 1 {
				entities = rowEntities
			}
			wrong := ""
			for _, e := range entities {
				if message := e.shareProblem(p); message != "" {
					wrong = message
					break
				}
			}
			switch {
			case wrong != "" && !p.supported(l, x, true):
				report(p.share, p.count.start, p.share.end, true, wrong)
			case wrong == "" && !p.supported(l, x, false) && !slices.ContainsFunc(entities, func(e *attributionEntity) bool { return e.ownsShare(p.share) }):
				report(p.share, p.count.start, p.share.end, false, "找不到与这个数量对应的总数；如果占比说的是另一项指标（例如金额），请写明是哪项指标的占比")
			}
		}
		x.checkShareSums(runes, numbers, report)
		x.checkNamedBase(runes, numbers, mentions, report)
		// 二、数字只属于其他对象。
		subjects := rowEntities
		if !isCell {
			if strings.HasSuffix(path, "/heading") || path == "/title" {
				continue
			}
			subjects = nil
		} else if compareWords.MatchString(header) {
			continue
		}
		for _, n := range numbers {
			if !distinctive(n) {
				continue
			}
			who := subjects
			if !isCell {
				start, end := clauseAround(runes, n.start)
				if compareWords.MatchString(string(runes[start:end])) {
					continue
				}
				who = nil
				for _, m := range mentions {
					if m.start >= start && m.end <= end && !slices.Contains(who, m.entity) {
						who = append(who, m.entity)
					}
				}
				if len(who) != 1 || who[0].lastMention(mentions, start, end) > n.start {
					continue
				}
			}
			if isCell {
				if scale := headerUnitScale(header); n.scale == 1 && !n.percent && scale > 1 {
					n.scale = scale
				}
			}
			if other := x.otherOwner(n, who); other != nil && !l.computedFor(n, who, other) {
				names := make([]string, len(who))
				for i, e := range who {
					names[i] = "「" + e.name + "」"
				}
				report(n, n.start, n.end, true, fmt.Sprintf("这个数字属于「%s」，不属于%s", other.name, strings.Join(names, "、")))
			}
		}
	}
	return out
}

// shareProblem 在 N 正是该对象的数量、而 P 不是它在任何指标上的占比时，给出正确的占比。
func (e *attributionEntity) shareProblem(p sharePair) string {
	var match *attributionMeasure
	for i, m := range e.measures {
		if share, ok := m.share(); ok && displays(p.share, share) {
			return ""
		} else if ok && match == nil && m.total > m.value && displays(p.count, m.value) {
			match = &e.measures[i]
		}
	}
	if match == nil || slices.ContainsFunc(slices.Concat(e.cells, e.details), func(v float64) bool { return displays(p.share, v) }) {
		return ""
	}
	share, _ := match.share()
	format := func(v float64) string {
		return strings.TrimSuffix(strings.TrimRight(strconv.FormatFloat(v, 'f', 2, 64), "0"), ".")
	}
	return fmt.Sprintf("「%s」的%s为 %s，总计 %s，占比应为 %.2f%%", e.name, match.name, format(match.value), format(match.total), share)
}

// ownsShare 判断占比是否为该对象在某个指标上的占比。
func (e *attributionEntity) ownsShare(n displayedNumber) bool {
	return slices.ContainsFunc(e.measures, func(m attributionMeasure) bool {
		share, ok := m.share()
		return ok && displays(n, share)
	})
}

// lastMention 返回对象在 [start, end) 内最后一次出现的起点。
func (e *attributionEntity) lastMention(mentions []entityMention, start, end int) int {
	last := -1
	for _, m := range mentions {
		if m.entity == e && m.start >= start && m.end <= end {
			last = m.start
		}
	}
	return last
}

// distinctive 判断数字是否足够独特：至少四位有效数字，才不会与其他对象的数值碰巧相同。
func distinctive(n displayedNumber) bool {
	digits := strings.TrimLeft(strconv.FormatFloat(n.value*math.Pow10(n.decimals), 'f', 0, 64), "0")
	return len(strings.TrimRight(digits, "0")) >= 4 || n.percent && n.decimals >= 2 && len(digits) >= 4
}

// clauseAround 返回包含 at 的分句范围。
func clauseAround(runes []rune, at int) (int, int) {
	isEnd := func(i int) bool { return strings.ContainsRune("。；;\n！？", runes[i]) }
	start, end := at, at
	for start > 0 && !isEnd(start-1) {
		start--
	}
	for end < len(runes) && !isEnd(end) {
		end++
	}
	return start, end
}

// rowEntities 返回表格行中整格就是对象名称的对象。
func (x *attributionIndex) rowEntities(report *topicConclusionReport, path string) []*attributionEntity {
	var s, r, c int
	if n, err := fmt.Sscanf(path, "/sections/%d/rows/%d/%d", &s, &r, &c); err != nil || n != 3 {
		return nil
	}
	var out []*attributionEntity
	for _, cell := range report.Sections[s].Rows[r] {
		text := strings.TrimRight(strings.TrimSpace(stripConclusionInlineHTML(cell)), "….")
		if e := x.byName[text]; e != nil {
			out = append(out, e)
		} else if m := x.mentions(text); len(m) == 1 && m[0].start == 0 && m[0].end == len([]rune(text)) {
			out = append(out, m[0].entity)
		}
	}
	return out
}

// cellEntities 返回一个单元格说的是哪些对象。横向表把对象写在表头（列为冰箱、空调……），此时以表头为准；
// 同一行其他格中同一维度的对象是别的内容（如末列「数量最多产品线」填的冰箱），不是这个数字的主语。首列是行的名称，始终保留。
func (x *attributionIndex) cellEntities(report *topicConclusionReport, path, header string) []*attributionEntity {
	row := x.rowEntities(report, path)
	var named []*attributionEntity
	for _, m := range x.mentions(header) {
		if !slices.Contains(named, m.entity) {
			named = append(named, m.entity)
		}
	}
	if len(named) == 0 {
		return row
	}
	var s, r, c int
	_, _ = fmt.Sscanf(path, "/sections/%d/rows/%d/%d", &s, &r, &c)
	label := strings.TrimSpace(stripConclusionInlineHTML(report.Sections[s].Rows[r][0]))
	out := slices.Clone(named)
	for _, e := range row {
		sameDim := slices.ContainsFunc(named, func(n *attributionEntity) bool {
			return slices.ContainsFunc(n.dims, func(d string) bool { return slices.Contains(e.dims, d) })
		})
		if (!sameDim || e.name == label) && !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	return out
}

// otherOwner 在数字不属于 who 中任何对象、却属于同一维度的另一个对象时返回后者。
func (x *attributionIndex) otherOwner(n displayedNumber, who []*attributionEntity) *attributionEntity {
	if len(who) == 0 || slices.ContainsFunc(who, func(e *attributionEntity) bool {
		return e.owns(n) || slices.ContainsFunc(e.details, func(v float64) bool { return displays(n, v) })
	}) {
		return nil
	}
	if slices.ContainsFunc(x.totals, func(t float64) bool { return displays(n, t) }) {
		return nil
	}
	for _, e := range x.entities {
		if !slices.Contains(who, e) && slices.ContainsFunc(who, func(w *attributionEntity) bool {
			return slices.ContainsFunc(w.dims, func(d string) bool { return slices.Contains(e.dims, d) })
		}) && e.owns(n) {
			return e
		}
	}
	return nil
}

// any 判断 [lo, hi] 内是否有满足条件的台账数字。
func (l *numberLedger) any(lo, hi float64, accept func(ledgerEntry) bool) bool {
	l.seal()
	i, _ := slices.BinarySearchFunc(l.entries, lo, func(e ledgerEntry, t float64) int {
		if e.abs < t {
			return -1
		}
		return 1
	})
	for ; i < len(l.entries) && l.entries[i].abs <= hi; i++ {
		if accept(l.entries[i]) {
			return true
		}
	}
	return false
}

// computedFor 判断数字是否另有计算依据：计算或查询得到同一数值，且标签没有指明属于 other。
// 例如该对象与基准的差额恰好等于另一个对象的值。
func (l *numberLedger) computedFor(n displayedNumber, who []*attributionEntity, other *attributionEntity) bool {
	for _, c := range n.candidates() {
		if l.any(c.center-c.half, c.center+c.half, func(e ledgerEntry) bool {
			if e.kind != ledgerCompute {
				return e.kind == ledgerRule
			}
			return !strings.Contains(e.label, other.name) ||
				slices.ContainsFunc(who, func(w *attributionEntity) bool { return strings.Contains(e.label, w.name) })
		}) {
			return true
		}
	}
	return false
}

// attributionIndex 登记本次可用的完整数据：授权数据集与在用的加工结果。只读取了一部分的数据集不参与，避免以局部总数判错。
func (h *ruleConfigMCPHandler) attributionIndex() *attributionIndex {
	x := &attributionIndex{}
	for _, in := range h.job.inputs {
		if !in.Partial {
			x.add(in.Columns, in.Rows)
		}
	}
	h.mu.Lock()
	processed := slices.Clone(h.processed)
	h.mu.Unlock()
	for _, p := range processed {
		if p.SupersededBy == "" && !p.Partial {
			x.add(p.Columns, p.Rows)
		}
	}
	return x
}

// checkNumbersAndOwners 在数字溯源之后核对归属。可以证明的错误使结论不通过，写法不清的只列出供修改。
func (h *ruleConfigMCPHandler) checkNumbersAndOwners(report *topicConclusionReport, mode string) *numberCheckReport {
	return h.checkNumbersWithEvidence(report, mode, nil)
}

// checkNumbersWithEvidence 仅加入本次从终表算出的有理数依据，数字溯源、对象归属及趋势照常核验。
func (h *ruleConfigMCPHandler) checkNumbersWithEvidence(report *topicConclusionReport, mode string, values []ledgerEntry) *numberCheckReport {
	ledger := h.numberLedger()
	ledger.entries = append(ledger.entries, values...)
	inputs := h.deliverableInputs()
	ledger.prove = figureProver(inputs)
	ledger.markComputed(inputs)
	// 先改正可以唯一确定的单位与格式，核对记录与交付文字保持一致。
	ledger.style = amountStyleOf(h.job.amountTexts())
	tidyAmounts(report, ledger, ledger.style)
	check := checkConclusionNumbers(report, ledger, mode)
	index := h.attributionIndex()
	for _, f := range append(checkAttribution(report, ledger, index), h.checkTrendClaims(report, index)...) {
		list := &check.Unclear
		if f.hard {
			list = &check.Misattributed
			check.Status = numberCheckUnmatched
		}
		if len(*list) < numberCheckMaxFindings {
			*list = append(*list, f.numberFinding)
		}
	}
	return check
}
