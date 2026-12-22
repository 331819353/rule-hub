package platform

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"html"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// 每张图随附一张完整的 HTML 卡片：标题、指标选择、图形、数据表与样式都在同一段 HTML 中，不含脚本，也不引用外部资源，
// 下游可直接插入页面或放进 iframe。平台内预览显示的是同一张卡片。指标切换与悬停提示由 CSS 完成。

//go:embed chart_card.css
var chartCardCSS string

const (
	// chartIntervals 是坐标轴的目标间隔数。
	chartIntervals = 4
	// chartColumnLimit 与 chartColumnName 是直立柱状图的类目数与名称字数上限，超出时改用横条，保证名称可读。
	chartColumnLimit = 16
	chartColumnName  = 8
	// chartLabelLimit 是直接标出数值的柱或点的数量上限，更多时互相遮挡，改由悬停提示给出。
	chartLabelLimit = 12
	// chartLabelLines 是分组折线直接标出数值的最多条数，更多时只在悬停提示中给出。
	chartLabelLines = 3
	// chartTickLabels 是类目轴最多显示的名称数。
	chartTickLabels = 12
)

// withCards 返回附上卡片的图表，不改动原切片；执行记录只保存数据，读取时再生成卡片。
func withCards(charts []resultChartSpec) []resultChartSpec {
	out := slices.Clone(charts)
	for i := range out {
		out[i].HTML = chartCard(out[i])
	}
	return out
}

// plotValue 把图表数值转为浮点数用于定位；没有数值时第二个返回值为假。
func plotValue(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	case int:
		return float64(n), true
	}
	return 0, false
}

// groupDigits 为数值加千分位，小数至多两位；绝对值小于 1 时保留四位，避免显示为 0。
func groupDigits(v float64) string {
	precision := 2
	if math.Abs(v) < 1 {
		precision = 4
	}
	text := strconv.FormatFloat(v, 'f', precision, 64)
	if strings.Contains(text, ".") {
		text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
	}
	sign := ""
	if strings.HasPrefix(text, "-") {
		sign, text = "-", text[1:]
	}
	whole, fraction, _ := strings.Cut(text, ".")
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	if fraction != "" {
		whole += "." + fraction
	}
	if whole == "0" {
		return whole
	}
	return sign + whole
}

// labelNumber 是柱顶与折线点上的数值，只留四位左右有效数字，避免相邻数值重叠；精确值见提示与数据表。
func labelNumber(v float64) string {
	scale, suffix := 1.0, ""
	switch size := math.Abs(v); {
	case size >= 1e8:
		scale, suffix = 1e8, "亿"
	case size >= 1e4:
		scale, suffix = 1e4, "万"
	}
	v /= scale
	digits := 100.0
	if math.Abs(v) >= 1000 {
		digits = 1
	} else if math.Abs(v) >= 100 {
		digits = 10
	}
	return groupDigits(math.Round(v*digits)/digits) + suffix
}

// shortNumber 是坐标轴刻度，一万以上改用「万」「亿」。
func shortNumber(v float64) string {
	switch size := math.Abs(v); {
	case size >= 1e8:
		return groupDigits(math.Round(v/1e6)/100) + "亿"
	case size >= 1e4:
		return groupDigits(math.Round(v/1e2)/100) + "万"
	}
	return groupDigits(v)
}

// fullNumber 是提示与表格中的数值，附单位。
func fullNumber(v any, unit string) string {
	n, ok := plotValue(v)
	if !ok {
		return "—"
	}
	if unit != "" && unit != "%" {
		unit = " " + unit
	}
	return groupDigits(n) + unit
}

// chartScale 是一条坐标轴：step 为刻度间隔，below 与 above 为零点两侧的间隔数。
type chartScale struct {
	step         float64
	below, above int
}

// newScale 计算含零点的整齐刻度，间隔取 1、2、5 的十进倍数。
func newScale(values []float64) chartScale {
	low, high := 0.0, 0.0
	for _, v := range values {
		low, high = min(low, v), max(high, v)
	}
	if low == high {
		high = 1
	}
	raw := (high - low) / chartIntervals
	power := math.Pow(10, math.Floor(math.Log10(raw)))
	step := 10 * power
	for _, unit := range []float64{1, 2, 5} {
		if unit*power >= raw*(1-1e-9) {
			step = unit * power
			break
		}
	}
	return chartScale{step, int(math.Ceil(-low/step - 1e-9)), int(math.Ceil(high/step - 1e-9))}
}

// percent 返回数值距绘图区底部的百分比。
func (s chartScale) percent(v float64) float64 {
	return (v/s.step + float64(s.below)) / float64(s.below+s.above) * 100
}

// cardWriter 拼接卡片；全部文字经 text 转义。
type cardWriter struct{ strings.Builder }

func (w *cardWriter) raw(format string, args ...any) { fmt.Fprintf(&w.Builder, format, args...) }
func (w *cardWriter) text(s string)                  { w.WriteString(html.EscapeString(s)) }

// seriesTitle 是指标的显示名称，附单位。
func seriesTitle(s resultSeries) string {
	if s.Unit == "" {
		return s.Name
	}
	return s.Name + "（" + s.Unit + "）"
}

// chartCard 生成一张图的完整卡片。
func chartCard(c resultChartSpec) string {
	c.Series = slices.Clone(c.Series)
	// 早期保存的图表没有类型，按数据选定。
	if c.CardType == "" {
		c.setType(autoCardType(c))
	}
	// 早期保存的图表没有选中标记，全部显示。
	if !slices.ContainsFunc(c.Series, func(s resultSeries) bool { return s.Selected }) {
		for i := range c.Series {
			c.Series[i].Selected = true
		}
	}
	var w cardWriter
	w.raw(`<section class="rh-chart-card" lang="zh-CN"><style>%s</style>`, chartCardCSS)
	w.WriteString(`<header><h3>`)
	w.text(c.Title)
	w.WriteString(`</h3><p>`)
	w.text(c.subtitle())
	w.WriteString(`</p></header>`)
	if c.GroupName != "" {
		cardChoices(&w, c)
	} else if len(c.Series) > 1 {
		w.WriteString(`<div class="rh-metrics" role="group" aria-label="选择指标">`)
		for i, s := range c.Series {
			checked := ""
			if s.Selected {
				checked = " checked"
			}
			if !c.drawable(i) {
				continue
			}
			w.raw(`<label class="rh-c%d"><input type="checkbox" data-s="%d" data-p="%d" data-a="%s"%s><i aria-hidden="true"></i>`, i, i, s.Panel, cmp.Or(s.Axis, "left"), checked)
			w.text(seriesTitle(s))
			w.WriteString(`</label>`)
		}
		w.WriteString(`</div><p class="rh-none">请至少选择一个指标。</p>`)
	}
	switch c.CardType {
	case cardStat:
		cardTiles(&w, c)
	case cardPie:
		cardPies(&w, c)
	case cardWaterfall:
		cardWaterfalls(&w, c)
	case cardColumn, cardLine, cardCombo:
		last := 0
		for _, s := range c.Series {
			last = max(last, s.Panel)
		}
		for panel := range last + 1 {
			cardPlot(&w, c, panel)
		}
	default:
		cardBars(&w, c)
	}
	if c.Truncated {
		w.raw(`<p class="rh-note">类目较多，只绘制前 %d 项。</p>`, len(c.Categories))
	}
	if c.Note != "" {
		w.WriteString(`<p class="rh-note">`)
		w.text(c.Note)
		w.WriteString(`</p>`)
	}
	cardTable(&w, c)
	w.WriteString(`</section>`)
	return w.String()
}

// cardChoices 是分组对比的选择项：上一行选择指标，每个指标一个绘图区；下一行选择分组，兼作图例。
func cardChoices(w *cardWriter, c resultChartSpec) {
	var measures []resultSeries
	groups := []string{}
	for _, s := range c.Series {
		if !slices.ContainsFunc(measures, func(m resultSeries) bool { return m.Panel == s.Panel }) {
			measures = append(measures, s)
		}
		if !slices.Contains(groups, s.Group) {
			groups = append(groups, s.Group)
		}
	}
	if len(measures) > 1 {
		w.WriteString(`<div class="rh-metrics" role="group" aria-label="选择指标">`)
		for _, s := range measures {
			checked := ""
			if s.Selected {
				checked = " checked"
			}
			w.raw(`<label class="rh-sum"><input type="checkbox" data-s="%d" data-p="%d" data-a="left"%s><i aria-hidden="true"></i>`, s.Panel, s.Panel, checked)
			w.text(seriesTitle(s))
			w.WriteString(`</label>`)
		}
		w.WriteString(`</div><p class="rh-none">请至少选择一个指标。</p>`)
	}
	w.WriteString(`<div class="rh-metrics rh-groups" role="group" aria-label="`)
	w.text("选择" + c.GroupName)
	w.WriteString(`">`)
	for g, name := range groups {
		w.raw(`<label class="rh-c%d"><input type="checkbox" data-g="%d" checked><i aria-hidden="true"></i>`, g, g)
		w.text(name)
		w.WriteString(`</label>`)
	}
	w.WriteString(`</div>`)
}

// cardTiles 显示只有一个对象的结果：每个指标一个数值。
func cardTiles(w *cardWriter, c resultChartSpec) {
	w.WriteString(`<div class="rh-tiles">`)
	for i, s := range c.Series {
		w.raw(`<div class="rh-tile rh-s%d rh-c%d"><span>`, i, i)
		w.text(s.Name)
		w.WriteString(`</span><strong>`)
		n, ok := plotValue(s.Data[0])
		if ok {
			w.text(groupDigits(n))
		} else {
			w.WriteString("—")
		}
		w.WriteString(`</strong><small>`)
		w.text(s.Unit)
		w.WriteString(`</small></div>`)
	}
	w.WriteString(`</div>`)
}

// labelHeight 是一个数值标签在绘图区中所占的高度，以百分比计，含少量留白。
const labelHeight = 8.0

// span 是绘图区中的一段高度，以百分比计。
type span struct{ low, high float64 }

// free 判断一段高度没有被占用。
func (s span) free(taken []span) bool {
	return !slices.ContainsFunc(taken, func(o span) bool { return s.low < o.high && o.low < s.high })
}

// placeLineLabels 决定同一类目上各折线数值的位置：优先在点的上方，被占用时放在下方，都没有空位时不显示，
// 由悬停提示与数据表给出。heights 是各点的高度；返回各点的样式类（"" 上方、"rh-below" 下方、"none" 不显示）与已占用的高度。
func placeLineLabels(heights map[int]float64) (map[int]string, []span) {
	var order []int
	var taken []span
	for i, y := range heights {
		order = append(order, i)
		taken = append(taken, span{y - 1, y + 1})
	}
	slices.SortFunc(order, func(a, b int) int { return cmp.Or(cmp.Compare(heights[b], heights[a]), cmp.Compare(a, b)) })
	places := map[int]string{}
	for _, i := range order {
		y := heights[i]
		above, below := span{y + 1, y + 1 + labelHeight}, span{y - 1 - labelHeight, y - 1}
		switch {
		case above.free(taken):
			taken = append(taken, above)
		case below.low >= 0 && below.free(taken):
			places[i] = "rh-below"
			taken = append(taken, below)
		default:
			places[i] = "none"
		}
	}
	return places, taken
}

// cardPlot 绘制一个绘图区：柱形按类目并列，折线叠加其上；左右两轴的零点与网格线对齐。
func cardPlot(w *cardWriter, c resultChartSpec, panel int) {
	var chosen []int
	values := map[string][]float64{}
	bars := 0
	for i, s := range c.Series {
		if s.Panel != panel {
			continue
		}
		chosen = append(chosen, i)
		if cmp.Or(s.Kind, c.Kind) == "bar" {
			bars++
		}
		for _, v := range s.Data {
			if n, ok := plotValue(v); ok {
				axis := cmp.Or(s.Axis, "left")
				values[axis] = append(values[axis], n)
			}
		}
	}
	if len(chosen) == 0 {
		return
	}
	scales := map[string]chartScale{"left": newScale(values["left"]), "right": newScale(values["right"])}
	if len(values["left"]) > 0 && len(values["right"]) > 0 {
		l, r := scales["left"], scales["right"]
		below, above := max(l.below, r.below), max(l.above, r.above)
		scales["left"], scales["right"] = chartScale{l.step, below, above}, chartScale{r.step, below, above}
	} else if len(values["left"]) == 0 {
		scales["left"] = scales["right"]
	}
	axisUnit := func(axis string) string {
		unit := ""
		for n, i := range slices.DeleteFunc(slices.Clone(chosen), func(i int) bool { return cmp.Or(c.Series[i].Axis, "left") != axis }) {
			if n > 0 && c.Series[i].Unit != unit {
				return ""
			}
			unit = c.Series[i].Unit
		}
		return unit
	}
	count := len(c.Categories)
	width := 0
	if bars > 0 {
		longest := 0
		for _, name := range c.Categories {
			longest = max(longest, utf8.RuneCountInString(name))
		}
		width = count * max(40, 18*bars+16, 13*min(longest, 6))
	}
	w.raw(`<div class="rh-panel rh-p%d"><div class="rh-units"><span class="rh-left">`, panel)
	if c.GroupName != "" {
		w.text(seriesTitle(c.Series[chosen[0]]))
	} else {
		w.text(axisUnit("left"))
	}
	w.WriteString(`</span><span class="rh-right">`)
	w.text(axisUnit("right"))
	w.WriteString(`</span></div><div class="rh-frame">`)
	axis := func(name, class string) {
		if len(values[name]) == 0 {
			return
		}
		scale := scales[name]
		w.raw(`<div class="rh-axis %s" aria-hidden="true">`, class)
		for i := -scale.below; i <= scale.above; i++ {
			v := float64(i) * scale.step
			w.raw(`<span style="bottom:%.2f%%">%s</span>`, scale.percent(v), shortNumber(v))
		}
		w.WriteString(`</div>`)
	}
	axis("left", "rh-left")
	w.raw(`<div class="rh-scroll"><div class="rh-area" style="min-width:%dpx"><div class="rh-canvas">`, width)
	base := scales["left"]
	for i := -base.below; i <= base.above; i++ {
		zero := ""
		if i == 0 {
			zero = ` class="rh-zero"`
		}
		w.raw(`<hr%s style="bottom:%.2f%%">`, zero, base.percent(float64(i)*base.step))
	}
	labels := count*max(1, bars) <= chartLabelLimit
	// 先确定折线数值的位置，柱内数值再避开折线及其数值。heights 是各折线在各类目上的高度。
	heights := make([]map[int]float64, count)
	curves := map[int]smoothCurve{}
	for _, i := range chosen {
		if s := c.Series[i]; cmp.Or(s.Kind, c.Kind) == "line" {
			points := make([]curvePoint, count)
			for x, v := range s.Data {
				if n, ok := plotValue(v); ok {
					points[x] = curvePoint{scales[cmp.Or(s.Axis, "left")].percent(n), true}
				}
			}
			curves[i] = newSmoothCurve(points)
		}
	}
	places := make([]map[int]string, count)
	taken := make([][]span, count)
	for x := range heights {
		heights[x] = map[int]float64{}
		for i, curve := range curves {
			if p := curve.points[x]; p.ok {
				heights[x][i] = p.y
			}
		}
		places[x], taken[x] = placeLineLabels(heights[x])
	}
	for x := range heights {
		for i, y := range heights[x] {
			// 折线在本类目的柱宽范围内约走过相邻两点间距的四成。
			for _, next := range []int{x - 1, x + 1} {
				if next >= 0 && next < count {
					if _, ok := heights[next][i]; ok {
						end := curves[i].height(x, next, 0.4)
						taken[x] = append(taken[x], span{min(y, end) - 1, max(y, end) + 1})
					}
				}
			}
		}
	}
	w.WriteString(`<div class="rh-cols">`)
	for x, name := range c.Categories {
		w.WriteString(`<div class="rh-col" tabindex="0"><div class="rh-bars">`)
		for _, i := range chosen {
			s := c.Series[i]
			if cmp.Or(s.Kind, c.Kind) != "bar" {
				continue
			}
			w.raw(`<span class="rh-slot %s">`, c.class(i))
			if v, ok := plotValue(s.Data[x]); ok {
				scale := scales[cmp.Or(s.Axis, "left")]
				zero, tip := scale.percent(0), scale.percent(v)
				class, show, offset := "", labels, ""
				if v < 0 {
					class = ` class="rh-neg"`
				}
				if bars < len(chosen) {
					// 与折线同图时数值写在柱内最靠下的空位；柱太矮或没有空位时写在柱外，仍被占用则不显示。
					show = false
					for low := zero + 1; v > 0 && low+labelHeight <= tip; low += 2 {
						if (span{low, low + labelHeight}).free(taken[x]) {
							class, show = ` class="rh-in"`, labels
							offset = fmt.Sprintf(` style="bottom:%.1f%%"`, (low-zero)/(tip-zero)*100)
							break
						}
					}
					outside := span{tip, tip + labelHeight}
					if v < 0 {
						outside = span{tip - labelHeight, tip}
					}
					if !show && outside.free(taken[x]) {
						show = labels
					}
				}
				w.raw(`<i%s style="bottom:%.2f%%;height:%.2f%%">`, class, min(zero, tip), math.Abs(tip-zero))
				if show {
					w.raw(`<b%s>%s</b>`, offset, labelNumber(v))
				}
				w.WriteString(`</i>`)
			}
			w.WriteString(`</span>`)
		}
		// 提示靠近边缘时向内对齐，避免被截断。
		side := ""
		if x*3 < count {
			side = " rh-start"
		} else if (x+1)*3 > count*2 {
			side = " rh-end"
		}
		w.raw(`</div><div class="rh-tip%s"><strong>`, side)
		w.text(name)
		w.WriteString(`</strong>`)
		for _, i := range chosen {
			w.raw(`<span class="%s"><i></i>`, c.class(i))
			w.text(c.label(i))
			w.WriteString(`<em>`)
			w.text(fullNumber(c.Series[i].Data[x], c.Series[i].Unit))
			w.WriteString(`</em></span>`)
		}
		w.WriteString(`</div></div>`)
	}
	w.WriteString(`</div>`)
	for _, i := range chosen {
		s := c.Series[i]
		if cmp.Or(s.Kind, c.Kind) != "line" {
			continue
		}
		scale := scales[cmp.Or(s.Axis, "left")]
		var dots strings.Builder
		for x, v := range s.Data {
			n, ok := plotValue(v)
			if !ok {
				continue
			}
			y := scale.percent(n)
			fmt.Fprintf(&dots, `<i style="left:%.2f%%;bottom:%.2f%%">`, (float64(x)+.5)/float64(count)*100, y)
			if place := places[x][i]; count <= chartLabelLimit && place != "none" && (c.GroupName == "" || len(chosen) <= chartLabelLines) {
				suffix := ""
				if s.Unit == "%" {
					suffix = "%"
				}
				fmt.Fprintf(&dots, `<b class="rh-value %s">%s%s</b>`, place, labelNumber(n), suffix)
			}
			dots.WriteString("</i>")
		}
		w.raw(`<div class="rh-line %s" aria-hidden="true"><svg viewBox="0 0 %d 100" preserveAspectRatio="none"><path d="%s"/></svg>%s</div>`, c.class(i), count, curves[i].path(), dots.String())
	}
	w.WriteString(`</div><div class="rh-names" aria-hidden="true">`)
	every := 1
	if bars == 0 {
		every = (count + chartTickLabels - 1) / chartTickLabels
	}
	for x, name := range c.Categories {
		w.WriteString(`<span>`)
		if x%every == 0 {
			w.WriteString(`<em>`)
			w.text(name)
			w.WriteString(`</em>`)
		}
		w.WriteString(`</span>`)
	}
	w.WriteString(`</div></div></div>`)
	axis("right", "rh-right")
	w.WriteString(`</div></div>`)
}

// cardPies 为每个可表示构成的指标绘制一张环形饼图，图例写明数值与占比；类目过多时较小的并入「其他」。
func cardPies(w *cardWriter, c resultChartSpec) {
	type slice struct {
		name  string
		value float64
	}
	for i, s := range c.Series {
		if !c.drawable(i) {
			continue
		}
		var parts []slice
		total := 0.0
		for x, v := range s.Data {
			if n, ok := plotValue(v); ok && n > 0 {
				parts = append(parts, slice{c.Categories[x], n})
				total += n
			}
		}
		if len(parts) > pieSlices {
			slices.SortStableFunc(parts, func(a, b slice) int { return cmp.Compare(b.value, a.value) })
			rest := slice{name: "其他"}
			for _, item := range parts[pieSlices-1:] {
				rest.value += item.value
			}
			parts = append(parts[:pieSlices-1:pieSlices-1], rest)
		}
		w.raw(`<div class="rh-pie rh-s%d"><div class="rh-ring"><svg viewBox="0 0 100 100" role="img" aria-label="`, i)
		w.text(s.Name + "构成")
		w.WriteString(`">`)
		start := 0.0
		for j, item := range parts {
			share := item.value / total
			if len(parts) == 1 {
				w.raw(`<circle class="rh-c%d" cx="50" cy="50" r="%g" stroke-width="%g"><title>`, j, (ringOuter+ringInner)/2, ringOuter-ringInner)
			} else {
				// 扇形之间留出细缝；极小的扇形少留一些，保证可见。
				gap := min(0.012, share/2)
				w.raw(`<path class="rh-c%d" d="%s"><title>`, j, ringSlice(start+gap/2, start+share-gap/2))
			}
			w.text(item.name + "：" + fullNumber(item.value, s.Unit))
			w.WriteString(`</title>`)
			if len(parts) == 1 {
				w.WriteString(`</circle>`)
			} else {
				w.WriteString(`</path>`)
			}
			start += share
		}
		w.WriteString(`</svg><div class="rh-total"><span>`)
		w.text(s.Name)
		w.WriteString(`</span>`)
		if !s.isRatio() {
			w.raw(`<strong>%s</strong><span>`, labelNumber(total))
			w.text(s.Unit)
			w.WriteString(`</span>`)
		}
		w.WriteString(`</div></div><ul>`)
		for j, item := range parts {
			w.raw(`<li class="rh-c%d"><i></i><span>`, j)
			w.text(item.name)
			w.WriteString(`</span>`)
			// 指标本身就是占比时不重复换算。
			if !s.isRatio() {
				w.WriteString(`<em>`)
				w.text(fullNumber(item.value, s.Unit))
				w.WriteString(`</em>`)
			}
			w.raw(`<strong>%s%%</strong></li>`, groupDigits(math.Round(item.value/total*10000)/100))
		}
		w.WriteString(`</ul></div>`)
	}
}

// cardWaterfalls 为每个可累加的指标绘制瀑布图：各柱从上一项的终点起算。数据本身是「期初、变动、期末」时首末两项为总量，
// 否则在最后补上合计。
func cardWaterfalls(w *cardWriter, c resultChartSpec) {
	for i, s := range c.Series {
		if !c.drawable(i) {
			continue
		}
		type step struct {
			name           string
			from, to, show float64
			class          string
		}
		values, complete := s.numbers()
		closed := complete && runsToTotal(values)
		var steps []step
		running := 0.0
		for x, v := range s.Data {
			n, ok := plotValue(v)
			if !ok {
				continue
			}
			item := step{c.Categories[x], running, running + n, n, "rh-up"}
			if n < 0 {
				item.class = "rh-down"
			}
			if closed && (x == 0 || x == len(s.Data)-1) {
				item.from, item.to, item.class = 0, n, "rh-sum"
			}
			running = item.to
			steps = append(steps, item)
		}
		if !closed && !c.Truncated {
			steps = append(steps, step{"合计", 0, running, running, "rh-sum"})
		}
		ends := []float64{}
		for _, item := range steps {
			ends = append(ends, item.from, item.to)
		}
		scale := newScale(ends)
		w.raw(`<div class="rh-panel rh-s%d"><div class="rh-units"><span>`, i)
		w.text(seriesTitle(s))
		w.WriteString(`</span><span class="rh-legend"><i class="rh-up"></i>增加<i class="rh-down"></i>减少<i class="rh-sum"></i>总量</span></div><div class="rh-frame"><div class="rh-axis rh-left" aria-hidden="true">`)
		for t := -scale.below; t <= scale.above; t++ {
			v := float64(t) * scale.step
			w.raw(`<span style="bottom:%.2f%%">%s</span>`, scale.percent(v), shortNumber(v))
		}
		w.raw(`</div><div class="rh-scroll"><div class="rh-area" style="min-width:%dpx"><div class="rh-canvas">`, len(steps)*52)
		for t := -scale.below; t <= scale.above; t++ {
			zero := ""
			if t == 0 {
				zero = ` class="rh-zero"`
			}
			w.raw(`<hr%s style="bottom:%.2f%%">`, zero, scale.percent(float64(t)*scale.step))
		}
		w.WriteString(`<div class="rh-cols">`)
		for x, item := range steps {
			low, high := scale.percent(min(item.from, item.to)), scale.percent(max(item.from, item.to))
			w.raw(`<div class="rh-col" tabindex="0"><div class="rh-bars"><span class="rh-slot"><i class="%s" style="bottom:%.2f%%;height:%.2f%%">`, item.class, low, high-low)
			if len(steps) <= chartLabelLimit {
				w.raw(`<b>%s</b>`, labelNumber(item.show))
			}
			side := ""
			if x*3 < len(steps) {
				side = " rh-start"
			} else if (x+1)*3 > len(steps)*2 {
				side = " rh-end"
			}
			w.raw(`</i></span></div><div class="rh-tip%s"><strong>`, side)
			w.text(item.name)
			w.WriteString(`</strong><span>`)
			w.text(s.Name)
			w.WriteString(`<em>`)
			w.text(fullNumber(item.show, s.Unit))
			w.WriteString(`</em></span></div></div>`)
		}
		w.WriteString(`</div></div><div class="rh-names" aria-hidden="true">`)
		for _, item := range steps {
			w.WriteString(`<span><em>`)
			w.text(item.name)
			w.WriteString(`</em></span>`)
		}
		w.WriteString(`</div></div></div></div></div>`)
	}
}

// cardBars 绘制横条：类目较多或名称较长时使用。各指标按自己所在坐标轴的范围确定长度，数值标在条后。
func cardBars(w *cardWriter, c resultChartSpec) {
	type side struct {
		panel int
		axis  string
	}
	bounds := map[side][2]float64{}
	for _, s := range c.Series {
		key := side{s.Panel, cmp.Or(s.Axis, "left")}
		b := bounds[key]
		for _, v := range s.Data {
			if n, ok := plotValue(v); ok {
				b = [2]float64{min(b[0], n), max(b[1], n)}
			}
		}
		bounds[key] = b
	}
	// 各坐标轴的零点对齐到同一位置：negative 是负值一侧占的最大比例。
	negative := 0.0
	for _, b := range bounds {
		if b[1] > b[0] {
			negative = max(negative, -b[0]/(b[1]-b[0]))
		}
	}
	for key, b := range bounds {
		full := 1.0
		if negative < 1 {
			full = b[1] / (1 - negative)
		}
		if negative > 0 {
			full = max(full, -b[0]/negative)
		}
		if full == 0 {
			full = 1
		}
		bounds[key] = [2]float64{-negative * full, (1 - negative) * full}
	}
	w.WriteString(`<ol class="rh-list" tabindex="0">`)
	for x, name := range c.Categories {
		w.WriteString(`<li><span class="rh-name">`)
		w.text(name)
		w.WriteString(`</span><div>`)
		for i, s := range c.Series {
			b := bounds[side{s.Panel, cmp.Or(s.Axis, "left")}]
			span := b[1] - b[0]
			if c.GroupName != "" {
				// 分组对比时每个指标为一段，隐藏指标时整段隐藏。
				if i == 0 || c.Series[i-1].Panel != s.Panel {
					w.raw(`<div class="rh-p%d"><small>`, s.Panel)
					w.text(s.Name)
					w.WriteString(`</small>`)
				}
			}
			w.raw(`<div class="rh-row %s" title="`, c.class(i))
			w.text(c.label(i))
			w.WriteString(`"><span class="rh-track">`)
			if n, ok := plotValue(s.Data[x]); ok {
				class := ""
				if n < 0 {
					class = ` class="rh-neg"`
				}
				w.raw(`<i%s style="left:%.2f%%;width:%.2f%%"></i>`, class, (min(0, n)-b[0])/span*100, math.Abs(n)/span*100)
			}
			w.WriteString(`</span><strong>`)
			w.text(fullNumber(s.Data[x], s.Unit))
			w.WriteString(`</strong></div>`)
			if c.GroupName != "" && (i == len(c.Series)-1 || c.Series[i+1].Panel != s.Panel) {
				w.WriteString(`</div>`)
			}
		}
		w.WriteString(`</div></li>`)
	}
	w.WriteString(`</ol>`)
}

// cardTable 附上全部指标的数据表，数值不依赖悬停也能读到。
func cardTable(w *cardWriter, c resultChartSpec) {
	if c.GroupName != "" {
		c = c.ungrouped()
	}
	w.WriteString(`<details><summary>查看数据表</summary><div class="rh-table"><table><thead><tr><th scope="col">`)
	w.text(c.CategoryName)
	w.WriteString(`</th>`)
	for _, s := range c.Series {
		w.WriteString(`<th scope="col">`)
		w.text(seriesTitle(s))
		w.WriteString(`</th>`)
	}
	w.WriteString(`</tr></thead><tbody>`)
	for x, name := range c.Categories {
		w.WriteString(`<tr><th scope="row">`)
		w.text(name)
		w.WriteString(`</th>`)
		for _, s := range c.Series {
			w.WriteString(`<td>`)
			w.text(fullNumber(s.Data[x], ""))
			w.WriteString(`</td>`)
		}
		w.WriteString(`</tr>`)
	}
	w.WriteString(`</tbody></table></div></details>`)
}
