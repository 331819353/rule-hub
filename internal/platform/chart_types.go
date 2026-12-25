package platform

import (
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// 图形卡片的类型按数据选择，也可在设计思路中指定，例如「各品牌的实际、同比、完成率用组合图」「费用构成用饼图」。
// 指定的类型与数据不符时（如用饼图表示负数）按数据另选，并在卡片中说明原因。

const (
	cardColumn    = "column"
	cardBar       = "bar"
	cardLine      = "line"
	cardCombo     = "combo"
	cardPie       = "pie"
	cardWaterfall = "waterfall"
	cardStat      = "stat"

	// pieAutoLimit 是自动选用饼图的类目数上限，再多时扇形难以比较；pieSlices 是一张饼图最多的扇形数，其余并入「其他」。
	pieAutoLimit = 6
	pieSlices    = 8
)

// cardTypes 按识别顺序列出卡片类型的名称与设计思路中的写法，简繁皆可；更具体的写法在前。
var cardTypes = []struct {
	ID, Name string
	words    *regexp.Regexp
}{
	{cardCombo, "组合图", regexp.MustCompile(`组合图|組合圖|柱线图|柱線圖|柱状折线图|柱狀折線圖|柱折图|双轴图|雙軸圖`)},
	{cardWaterfall, "瀑布图", regexp.MustCompile(`瀑布图|瀑布圖`)},
	{cardPie, "饼图", regexp.MustCompile(`饼图|餅圖|饼状图|餅狀圖|环形图|環形圖|环图|圆环图`)},
	{cardLine, "折线图", regexp.MustCompile(`折线图|折線圖|曲线图|曲線圖|趋势图|趨勢圖`)},
	{cardBar, "条形图", regexp.MustCompile(`条形图|條形圖|横向柱状图|橫向柱狀圖|长条图|長條圖`)},
	{cardColumn, "柱状图", regexp.MustCompile(`柱状图|柱狀圖|柱形图|柱形圖|柱图`)},
	{cardStat, "指标卡", regexp.MustCompile(`指标卡|指標卡|数字卡|數字卡`)},
}

// cardTypeIDs 返回全部类型编号，供接口契约使用。
func cardTypeIDs() []string {
	var out []string
	for _, t := range cardTypes {
		out = append(out, t.ID)
	}
	return out
}

// cardTypeName 返回类型的中文名称。
func cardTypeName(id string) string {
	for _, t := range cardTypes {
		if t.ID == id {
			return t.Name
		}
	}
	return id
}

// cardRequest 是设计思路中的一项类型要求。text 是所在的句子，heading 是其上最近的标题；deny 表示写明不要使用。
type cardRequest struct {
	kind, text, heading string
	deny                bool
}

var (
	designSentence = regexp.MustCompile(`[。；;！!\n]+`)
	designClause   = regexp.MustCompile(`[，,]`)
	designToken    = regexp.MustCompile("[、，,\\s和与與及的以在用按各「」『』“”\"'`*：:（）()/|]+")
	deniedPhrase   = regexp.MustCompile(`(?:不要|不用|不使用|不采用|不需要|不得|禁止|避免|无需|無需|勿)[^，,]{0,8}$`)
	// requestFiller 是不指明对象的用语，去掉后没有剩余文字的要求适用于全部卡片。
	requestFiller = regexp.MustCompile(`[请請需要须須应應可使用以采用展示显示呈现现画成做为為的都均所有全部统一尽量优先默认图形圖卡片类型表结果数据分析一律每张个和与，,、：:\s\-*#>。.\d]+`)
	dimSuffix     = regexp.MustCompile(`(?:名称|编码|编号|代码)$`)
)

// genericHeading 匹配不指明对象的标题用语，例如「展示要求」。
var genericHeading = regexp.MustCompile(`要求|方式|说明|輸出|输出|格式|排版|样式|设计|思路|整体|规范|内容|呈现`)

// aimless 判断文字去掉类型名称与通用用语后没有剩余内容，即没有指明对象。
func aimless(text string) bool {
	if _, at, end := findCardType(text); at >= 0 {
		text = text[:at] + text[end:]
	}
	text = genericHeading.ReplaceAllString(simplify(text), "")
	return requestFiller.ReplaceAllString(text, "") == ""
}

// everyCard 匹配写明适用于全部卡片的用语。
var everyCard = regexp.MustCompile(`所有|全部|统一|一律|每张|都用|均用`)

// findCardType 返回文字中最先出现的类型及其位置，没有时位置为 -1。横条的写法包含「柱状图」，同一位置取先列出的类型。
func findCardType(text string) (kind string, at, end int) {
	at = -1
	for _, t := range cardTypes {
		if m := t.words.FindStringIndex(text); m != nil && (at < 0 || m[0] < at) {
			kind, at, end = t.ID, m[0], m[1]
		}
	}
	return kind, at, end
}

// cardRequests 从设计思路中找出类型要求。一句话提到多种类型时按逗号分开，没有类型的部分归入其后一项。
func cardRequests(design string) []cardRequest {
	var out []cardRequest
	heading := ""
	add := func(text string) bool {
		kind, at, _ := findCardType(text)
		if at < 0 {
			return false
		}
		out = append(out, cardRequest{kind: kind, text: text, heading: heading, deny: deniedPhrase.MatchString(text[:at])})
		return true
	}
	for _, sentence := range designSentence.Split(design, -1) {
		sentence = strings.TrimSpace(sentence)
		if strings.HasPrefix(sentence, "#") {
			heading = strings.TrimSpace(strings.TrimLeft(sentence, "#"))
			add(heading)
			continue
		}
		_, at, end := findCardType(sentence)
		if at < 0 {
			continue
		}
		if _, more, _ := findCardType(sentence[end:]); more < 0 {
			add(sentence)
			continue
		}
		pending := ""
		for _, clause := range designClause.Split(sentence, -1) {
			if add(pending + clause) {
				pending = ""
			} else {
				pending += clause + "，"
			}
		}
	}
	return out
}

// namedSeries 返回文字中点名的指标序号：先认完整名称，再认简称（「完成率」对应「月累计完成率」）。
func namedSeries(c resultChartSpec, text string) []int {
	text = simplify(text)
	titles := make([]string, len(c.Series))
	for i, s := range c.Series {
		titles[i] = simplify(s.Name)
	}
	category := simplify(c.CategoryName + " / " + c.GroupName)
	order := make([]int, len(c.Series))
	for i := range order {
		order[i] = i
	}
	// 较长的名称先认，避免「去年同期营业收入」同时算作点名「营业收入」。
	slices.SortStableFunc(order, func(a, b int) int { return len(titles[b]) - len(titles[a]) })
	var found []int
	for _, i := range order {
		if name := titles[i]; utf8.RuneCountInString(name) > 1 && strings.Contains(text, name) {
			found = append(found, i)
			text = strings.ReplaceAll(text, name, "、")
		}
	}
	for _, token := range designToken.Split(text, -1) {
		if utf8.RuneCountInString(token) < 2 || strings.Contains(category, token) {
			continue
		}
		for i, title := range titles {
			if strings.Contains(title, token) && !slices.Contains(found, i) {
				found = append(found, i)
			}
		}
	}
	return found
}

// requestScore 衡量一段文字与卡片的对应程度：类目、数据名称与所属单元比指标更能指明是哪一张。
func requestScore(c resultChartSpec, text string) int {
	distinct := map[string]bool{}
	for _, i := range namedSeries(c, text) {
		distinct[c.Series[i].Name] = true
	}
	score := min(len(distinct), 2)
	text = simplify(text)
	for _, dim := range strings.Split(simplify(c.CategoryName+" / "+c.GroupName), " / ") {
		if core := dimSuffix.ReplaceAllString(dim, ""); utf8.RuneCountInString(core) > 1 && strings.Contains(text, core) {
			score += 3
		}
	}
	for _, name := range append([]string{c.Dataset, c.SectionTitle}, c.MergedDatasets...) {
		if name != "" && strings.Contains(text, simplify(name)) {
			score += 4
		}
	}
	return score
}

// requestTargets 返回要求所指的卡片：先看该句文字，再看所在标题；没有指明对象时为空。
func requestTargets(charts []resultChartSpec, scope []int, request cardRequest) []int {
	for _, text := range []string{request.text, request.heading} {
		var targets []int
		best := 1
		for _, i := range scope {
			switch score := requestScore(charts[i], text); {
			case score > best:
				best, targets = score, []int{i}
			case score == best:
				targets = append(targets, i)
			}
		}
		if len(targets) > 0 {
			return targets
		}
	}
	return nil
}

// chooseCardTypes 先按数据为每张图选定类型，再应用设计思路中的要求；主题的要求优先于单元，点名对象的优先于笼统的。
// designs 以章节编号为键。plan 是编排时核对过的计划，有计划时不再从文字中识别。返回没有找到对应数据的要求。
func chooseCardTypes(charts []resultChartSpec, designs map[string]string, topicDesign string, plan *outputPlan) []string {
	for i := range charts {
		charts[i].setType(autoCardType(charts[i]))
		charts[i].applyUse()
	}
	if plan != nil {
		if notes, ok := plan.chooseCards(charts); ok {
			return notes
		}
	}
	type match struct {
		request cardRequest
		targets []int
		named   bool
	}
	var general, specific []match
	var notes []string
	resolve := func(design string, scope []int) {
		for _, request := range cardRequests(design) {
			targets := requestTargets(charts, scope, request)
			// 笼统的要求适用于全部卡片；标题指明了对象却找不到数据时不能扩大到其他卡片。
			whole := aimless(request.text) && (aimless(request.heading) || everyCard.MatchString(simplify(request.text)))
			switch {
			case len(targets) > 0:
				specific = append(specific, match{request, targets, true})
			case len(scope) > 0 && (request.deny || whole || len(scope) == 1):
				general = append(general, match{request, scope, false})
			case len(scope) > 0:
				notes = append(notes, "设计思路要求「"+truncateRunes(request.text, 40)+"」，没有找到对应的数据，已按数据选择图形")
			}
		}
	}
	var sections []string
	bySection := map[string][]int{}
	all := make([]int, len(charts))
	for i, c := range charts {
		all[i] = i
		if bySection[c.SectionCode] == nil {
			sections = append(sections, c.SectionCode)
		}
		bySection[c.SectionCode] = append(bySection[c.SectionCode], i)
	}
	for _, section := range sections {
		resolve(designs[section], bySection[section])
	}
	resolve(topicDesign, all)
	for _, m := range append(general, specific...) {
		for _, i := range m.targets {
			charts[i].spare = charts[i].spare && (m.request.deny || !m.named)
			charts[i].request(m.request, m.named)
		}
	}
	return notes
}

// request 把一项要求应用到图上。写明不要的类型改用柱状图或条形图；数据不适合时保留原类型并说明。
func (c *resultChartSpec) request(r cardRequest, named bool) {
	if r.deny {
		if c.CardType == r.kind {
			c.setType(plainCardType(*c, r.kind))
		}
		return
	}
	if reason := c.unsuitable(r.kind); reason != "" {
		// 笼统的要求本来就不会适合每一份数据，不逐张说明。
		if named {
			c.addNote("设计思路指定" + cardTypeName(r.kind) + "，" + reason + "，改用" + cardTypeName(c.CardType))
		}
		return
	}
	if named {
		if chosen := namedSeries(*c, r.text); len(chosen) > 0 {
			for i := range c.Series {
				// 分组对比时同一指标在各分组中同时显示。
				c.Series[i].Selected = slices.ContainsFunc(chosen, func(j int) bool { return c.Series[j].Name == c.Series[i].Name })
			}
		}
	}
	c.setType(r.kind)
}

// addNote 追加一条说明。
func (c *resultChartSpec) addNote(note string) {
	if c.Note != "" {
		note = c.Note + "；" + note
	}
	c.Note = note
}

// isRatio 判断指标读右侧坐标轴，即比率或增幅。
func (s resultSeries) isRatio() bool { return s.Unit == "%" || chartRatio(s.Name) }

// numbers 返回指标的全部数值，complete 表示没有缺失。
func (s resultSeries) numbers() (values []float64, complete bool) {
	for _, v := range s.Data {
		if n, ok := plotValue(v); ok {
			values = append(values, n)
		}
	}
	return values, len(values) == len(s.Data)
}

// shareName 匹配占整体的比重。
var shareName = regexp.MustCompile(`占|比重|份额|构成`)

// fullShare 判断指标是各部分占整体的比重，合计约为 100%。
func (s resultSeries) fullShare() bool {
	values, complete := s.numbers()
	total := 0.0
	for _, v := range values {
		total += v
	}
	return complete && shareName.MatchString(s.Name) && math.Abs(total-100) <= 1
}

// canStack 判断指标可以相加：比率与平均值相加没有意义。
func (s resultSeries) canStack() bool {
	return !s.isRatio() && measureGroup(s.Name, s.Unit) != averageGroup
}

// canPie 判断指标能否画成饼图：可相加或本身就是占比，没有负数，合计大于零。
func (s resultSeries) canPie() bool {
	values, _ := s.numbers()
	total := 0.0
	for _, v := range values {
		if v < 0 {
			return false
		}
		total += v
	}
	return total > 0 && (s.canStack() || s.fullShare())
}

// changeName 匹配表示变动的指标，正负相抵后才是总变动，适合瀑布图。
var changeName = regexp.MustCompile(`差额|差异|增量|增减|增长额|变动|变化|影响|贡献|同比额|环比额`)

// runsToTotal 判断一列数是否为「期初、各项变动、期末」：首项加上中间各项等于末项，且中间有减少。
func runsToTotal(values []float64) bool {
	if len(values) < 4 {
		return false
	}
	last := len(values) - 1
	sum, peak, drop := 0.0, 0.0, false
	for i, v := range values[:last] {
		sum += v
		peak = max(peak, math.Abs(v))
		drop = drop || i > 0 && v < 0
	}
	return drop && math.Abs(sum-values[last]) <= peak*0.001
}

// mixedSigns 判断有增有减。
func mixedSigns(values []float64) bool {
	return len(values) > 0 && slices.Min(values) < 0 && slices.Max(values) > 0
}

// plainCardType 在柱状图与条形图之间选择：类目较多或名称较长时用条形图，保证名称可读；except 是不能使用的类型。
func plainCardType(c resultChartSpec, except string) string {
	longest := 0
	for _, name := range c.Categories {
		longest = max(longest, utf8.RuneCountInString(name))
	}
	fits := len(c.Categories) <= chartColumnLimit && longest <= chartColumnName && !c.crowded()
	if fits && except != cardColumn || except == cardBar {
		return cardColumn
	}
	return cardBar
}

// autoCardType 按数据选择类型：单个对象用指标卡，时间用折线图，变动分解用瀑布图，少量类目的完整构成用饼图，
// 数值与比率并存用组合图，其余为柱状图或条形图。
func autoCardType(c resultChartSpec) string {
	if len(c.Categories) == 1 {
		return cardStat
	}
	// 只有两期时折线看不出走势，与其他类目一样比较大小。
	if c.Kind == "line" && len(c.Categories) >= chartTrendPoints {
		return cardLine
	}
	if c.GroupName != "" {
		return plainCardType(c, "")
	}
	var amounts, ratios []resultSeries
	for _, s := range c.Series {
		if s.isRatio() {
			ratios = append(ratios, s)
		} else {
			amounts = append(amounts, s)
		}
	}
	plain := plainCardType(c, "")
	if len(amounts) == 1 && plain == cardColumn && amounts[0].canStack() {
		values, complete := amounts[0].numbers()
		if complete && (runsToTotal(values) || len(values) > 2 && changeName.MatchString(amounts[0].Name) && mixedSigns(values)) {
			return cardWaterfall
		}
		// 占比合计为 100% 或统计记录数时，各类目合起来才是整体。
		whole := len(ratios) == 1 && ratios[0].fullShare() || len(ratios) == 0 && amounts[0].Name == recordTotalTitle
		if whole && complete && !c.Truncated && len(c.Categories) <= pieAutoLimit && amounts[0].canPie() {
			return cardPie
		}
	}
	if len(amounts) > 0 && len(ratios) > 0 && plain == cardColumn {
		return cardCombo
	}
	return plain
}

// unsuitable 返回数据不能画成指定类型的原因，可以时为空。
func (c resultChartSpec) unsuitable(kind string) string {
	if kind == cardStat {
		if len(c.Categories) > 1 {
			return "但数据包含多个对象"
		}
		return ""
	}
	if len(c.Categories) == 1 {
		return "但数据只有一个对象"
	}
	if c.GroupName != "" && (kind == cardCombo || kind == cardPie || kind == cardWaterfall) {
		return "但数据按" + c.GroupName + "分组对比"
	}
	switch kind {
	case cardCombo:
		if len(c.Series) < 2 {
			return "但数据只有一个指标"
		}
	case cardPie:
		if c.Truncated {
			return "但类目过多，未包含全部数据"
		}
		if !slices.ContainsFunc(c.Series, resultSeries.canPie) {
			return "但没有可表示构成的指标（须可相加且没有负数）"
		}
	case cardWaterfall:
		if !slices.ContainsFunc(c.Series, resultSeries.canStack) {
			return "但没有可以累加的指标"
		}
	}
	return ""
}

// drawable 返回该类型能够绘制的指标，饼图与瀑布图不提供其余指标的选项。
func (c resultChartSpec) drawable(i int) bool {
	switch c.CardType {
	case cardPie:
		return c.Series[i].canPie()
	case cardWaterfall:
		return c.Series[i].canStack()
	}
	return true
}

// setType 设定类型，并相应调整各指标画成柱还是折线。
func (c *resultChartSpec) setType(kind string) {
	c.CardType = kind
	// 分组对比时各指标分别占一个绘图区，都读左侧坐标轴。
	if c.GroupName != "" {
		c.Kind = "bar"
		if kind == cardLine {
			c.Kind = "line"
		}
		for i := range c.Series {
			c.Series[i].Kind, c.Series[i].Axis = c.Kind, "left"
		}
		return
	}
	ratios := 0
	for i := range c.Series {
		s := &c.Series[i]
		if s.isRatio() {
			ratios++
		}
		s.Kind, s.Axis = "bar", "left"
		if s.isRatio() {
			s.Axis = "right"
		}
		if kind == cardLine || kind == cardCombo && s.isRatio() {
			s.Kind = "line"
		}
	}
	c.Kind = "bar"
	if kind == cardLine {
		c.Kind = "line"
	}
	switch {
	case ratios == len(c.Series):
		// 只有比率时读左侧坐标轴；组合图以第一个为柱。
		for i := range c.Series {
			c.Series[i].Axis = "left"
		}
		if kind == cardCombo {
			c.Series[0].Kind = "bar"
		}
	case ratios == 0 && kind == cardCombo:
		// 没有比率时，主图中第一个指标为柱，其余为折线。
		first := true
		for i := range c.Series {
			if c.Series[i].Panel == 0 && !first {
				c.Series[i].Kind = "line"
			}
			first = first && c.Series[i].Panel != 0
		}
	}
	if kind != cardPie && kind != cardWaterfall {
		return
	}
	// 每个指标各成一图，默认只显示一个：优先已选中的数值，其次是占比。
	best := -1
	for i, s := range c.Series {
		if !c.drawable(i) {
			continue
		}
		if best < 0 || s.Selected && !c.Series[best].Selected || s.Selected == c.Series[best].Selected && !s.isRatio() && c.Series[best].isRatio() {
			best = i
		}
	}
	for i := range c.Series {
		c.Series[i].Selected = i == best
	}
}
