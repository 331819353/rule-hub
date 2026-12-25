package platform

import (
	"cmp"
	_ "embed"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"rulehub/internal/engine"
)

// 图形卡片的整理规则，全部依据数据的结构而不是具体业务：多维度结果分组对比、明细先汇总、按算式关系补出单位、
// 合并数据相同的卡片、以数据名称作标题。没有把握时退回更保守的画法，不猜测。

//go:embed chart_hans.txt
var hansPairs string

// hansRunes 是繁体到简体的单字对照，由系统字形转换表生成，繁简字依次相邻。
var hansRunes = sync.OnceValue(func() map[rune]rune {
	out := map[rune]rune{}
	pairs := []rune(strings.TrimSpace(hansPairs))
	for i := 0; i+1 < len(pairs); i += 2 {
		out[pairs[i]] = pairs[i+1]
	}
	return out
})

// simplify 把繁体字换成简体，使设计思路与字段名称的简繁写法可以对应。
func simplify(text string) string {
	table := hansRunes()
	return strings.Map(func(r rune) rune {
		if to, ok := table[r]; ok {
			return to
		}
		return r
	}, text)
}

const (
	// chartGroupLimit 是分组对比最多同时绘制的分组数，与配色数一致。
	chartGroupLimit = 8
	// chartTrendPoints 是按时间绘制趋势所需的最少时间点；只有两期时改为各对象的两期对比。
	chartTrendPoints = 3
	// chartFillRate 是分组对比要求的最低填充率。过于稀疏说明两个维度是从属关系（如城市与门店），不宜交叉。
	chartFillRate = 0.5
)

// naturalCompare 比较两段文字，其中的数字按大小比较，使「9月」排在「10月」之前。
func naturalCompare(a, b string) int {
	x, y := []rune(a), []rune(b)
	i, j := 0, 0
	for i < len(x) && j < len(y) {
		if unicode.IsDigit(x[i]) && unicode.IsDigit(y[j]) {
			si, sj := i, j
			for i < len(x) && unicode.IsDigit(x[i]) {
				i++
			}
			for j < len(y) && unicode.IsDigit(y[j]) {
				j++
			}
			m, n := strings.TrimLeft(string(x[si:i]), "0"), strings.TrimLeft(string(y[sj:j]), "0")
			if c := cmp.Or(cmp.Compare(len(m), len(n)), cmp.Compare(m, n)); c != 0 {
				return c
			}
			continue
		}
		if x[i] != y[j] {
			return cmp.Compare(x[i], y[j])
		}
		i, j = i+1, j+1
	}
	return cmp.Compare(len(x)-i, len(y)-j)
}

// timeValue 匹配表示日期或期间的取值，如 2026-11、2026/11/03、202611、2026年11月、2026Q3、2026-W05、11月、第3周。
var timeValue = regexp.MustCompile(`(?i)^(?:(?:19|20)\d{2}(?:(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])?|[-/.年](?:0?[1-9]|1[0-2])(?:[-/.月](?:0?[1-9]|[12]\d|3[01])日?)?月?(?:[T ]\d{1,2}:\d{2}.*)?|年|[-\s年]*(?:q[1-4]|[1-4]季度|第[一二三四1-4]季度|w\d{1,2}|第?\d{1,2}周|h[12]|[上下]半年))|(?:0?[1-9]|1[0-2])月(?:\d{1,2}日)?|q[1-4]|第[一二三四1-4]季度|第?\d{1,2}周)$`)

// timeDimension 判断字段是否为时间类目：类型或名称表明是时间，或者全部取值都是日期、期间的写法。
func timeDimension(in conclusionDatasetInput, c engine.Column) bool {
	if c.Type == "date" || c.Type == "timestamp" || timeColumn.MatchString(cmp.Or(c.Label, c.Field)) || timeColumn.MatchString(c.Field) {
		return true
	}
	if c.Type == "integer" || c.Type == "decimal" || c.Type == "boolean" {
		return false
	}
	found := false
	for _, row := range in.Rows {
		if isMCPNull(row[c.Field]) {
			continue
		}
		if !timeValue.MatchString(strings.TrimSpace(detailCell(row[c.Field]))) {
			return false
		}
		found = true
	}
	return found
}

// chronological 在类目是单一时间维度时按时间先后排列各行，使折线不受结果排序（如按金额降序）影响。不改动原数据。
func chronological(in conclusionDatasetInput, dims []engine.Column, categories []string) (conclusionDatasetInput, []string) {
	if len(dims) != 1 || !timeDimension(in, dims[0]) {
		return in, categories
	}
	order := make([]int, len(categories))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return naturalCompare(categories[a], categories[b]) })
	rows, names := make([]body, len(order)), make([]string, len(order))
	for i, from := range order {
		rows[i], names[i] = in.Rows[from], categories[from]
	}
	in.Rows = rows
	return in, names
}

// joinedValues 返回各行在给定维度上的文字，以及按出现顺序排列的不同取值。
func joinedValues(in conclusionDatasetInput, dims []engine.Column) (values, distinct []string) {
	seen := map[string]bool{}
	for _, row := range in.Rows {
		parts := make([]string, len(dims))
		for i, c := range dims {
			parts[i] = categoryText(row[c.Field])
		}
		value := strings.Join(parts, " / ")
		values = append(values, value)
		if !seen[value] {
			seen[value] = true
			distinct = append(distinct, value)
		}
	}
	return values, distinct
}

// columnNames 返回维度的显示名称。
func columnNames(dims []engine.Column) string {
	names := make([]string, len(dims))
	for i, c := range dims {
		names[i] = cmp.Or(c.Label, c.Field)
	}
	return strings.Join(names, " / ")
}

// crossChart 处理由两个以上维度区分的结果：一个维度作类目，另一个作分组。时间不少于 chartTrendPoints 期时以时间为类目，
// 每个对象一条折线；否则以取值最少的维度分组。各指标分别占一个绘图区，由阅读者选择。
// 维度取值过多或组合稀疏时返回假，沿用逐行绘制。flat 是已按量纲整理好指标的逐行图。
func crossChart(in conclusionDatasetInput, dims []engine.Column, flat resultChartSpec) (resultChartSpec, bool) {
	if len(dims) < 2 {
		return flat, false
	}
	split := -1
	trend := false
	fewest := chartGroupLimit + 1
	for i, c := range dims {
		_, distinct := joinedValues(in, []engine.Column{c})
		if timeDimension(in, c) && len(distinct) >= chartTrendPoints {
			split, trend = i, true
			break
		}
		// 取值同样少时，时间优先作分组，其次取靠后的维度。
		if len(distinct) < fewest || len(distinct) == fewest && !timeDimension(in, dims[split]) {
			split, fewest = i, len(distinct)
		}
	}
	if split < 0 {
		return flat, false
	}
	rest := slices.Delete(slices.Clone(dims), split, split+1)
	categoryDims, groupDims := rest, dims[split:split+1]
	if trend {
		categoryDims, groupDims = groupDims, rest
	}
	rowCategory, categories := joinedValues(in, categoryDims)
	rowGroup, groups := joinedValues(in, groupDims)
	if len(groups) < 2 || len(categories) < 2 || float64(len(in.Rows)) < chartFillRate*float64(len(categories)*len(groups)) {
		return flat, false
	}
	if trend {
		slices.SortStableFunc(categories, naturalCompare)
	}
	if len(groupDims) == 1 && timeDimension(in, groupDims[0]) {
		slices.SortStableFunc(groups, naturalCompare)
	}
	chart := resultChartSpec{Kind: "bar", CategoryName: columnNames(categoryDims), GroupName: columnNames(groupDims), Categories: categories}
	if trend {
		chart.Kind = "line"
	}
	// 主指标是默认显示的第一个，各指标量纲可能不同，默认只显示它。
	main := max(0, slices.IndexFunc(flat.Series, func(s resultSeries) bool { return s.Selected && s.Panel == 0 }))
	if len(groups) > chartGroupLimit {
		totals := map[string]float64{}
		for i, group := range rowGroup {
			v, _ := plotValue(flat.Series[main].Data[i])
			totals[group] += math.Abs(v)
		}
		total := len(groups)
		slices.SortStableFunc(groups, func(a, b string) int { return cmp.Compare(totals[b], totals[a]) })
		groups = groups[:chartGroupLimit]
		chart.addNote(fmt.Sprintf("共 %d 个%s，只绘制%s最高的 %d 个", total, chart.GroupName, flat.Series[main].Name, chartGroupLimit))
	}
	at := map[string]int{}
	for i, category := range categories {
		at[category] = i
	}
	for m, measure := range flat.Series {
		first := len(chart.Series)
		for _, group := range groups {
			s := measure
			s.Group, s.Panel, s.Axis, s.Kind, s.Selected, s.Data = group, m, "left", chart.Kind, m == main, make([]any, len(categories))
			chart.Series = append(chart.Series, s)
		}
		for i, group := range rowGroup {
			if g := slices.Index(groups, group); g >= 0 {
				chart.Series[first+g].Data[at[rowCategory[i]]] = measure.Data[i]
			}
		}
	}
	chart.Title = "各" + chart.GroupName + "的" + chart.CategoryName + "对比"
	if trend {
		chart.Title = "各" + chart.GroupName + "的变化趋势"
	}
	return chart, true
}

var (
	// flowName 匹配可以逐条相加的发生额与发生量。
	flowName = regexp.MustCompile(`额|收入|支出|成本|费|利润|毛利|销量|产量|数量|件数|笔数|单数|单量|人次|次数|重量`)
	// stateName 匹配某一时点的状态或特征值，逐条相加没有意义。
	stateName = regexp.MustCompile(`库存|余额|结余|存量|累计|期末|期初|时点|面积|最高|最低|最大|最小|中位|指数|限额|额度|定额|标准|单位`)
	// flowUnit 匹配金额与计件的单位。
	flowUnit = regexp.MustCompile(`元$|^(?:件|台|套|单|笔|次|人次|吨|个)$`)
)

// additiveMeasures 返回明细中可以逐条相加的数值：名称或单位表明是发生额或发生量，不是比率、平均值或时点值，
// 也不是随某个维度重复出现的属性（如关联后每行都带着的门店目标），否则合计会重复计算。
func additiveMeasures(in conclusionDatasetInput) []engine.Column {
	var keys, out []engine.Column
	for _, c := range in.Columns {
		if !measureColumn(in, c) || identifier(c) || codeColumn.MatchString(c.Label) || codeColumn.MatchString(c.Field) {
			keys = append(keys, c)
		}
	}
	for _, c := range in.Columns {
		name := simplify(cmp.Or(c.Label, c.Field))
		if slices.ContainsFunc(keys, func(k engine.Column) bool { return k.Field == c.Field }) || epoch(c) || orderColumn.MatchString(name) ||
			chartRatio(name) || nonAdditiveName(name) || measureGroup(name, c.Unit) == averageGroup || stateName.MatchString(name) ||
			!flowName.MatchString(name) && !flowUnit.MatchString(c.Unit) || repeatedAttribute(in, keys, c) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// repeatedAttribute 判断数值是否由一至两个维度决定并在多行中重复。
func repeatedAttribute(in conclusionDatasetInput, keys []engine.Column, c engine.Column) bool {
	depends := func(dims []engine.Column) bool {
		values, distinct := joinedValues(in, dims)
		if repeats := len(in.Rows) - len(distinct); repeats < max(2, len(in.Rows)/5) {
			return false
		}
		held := map[string]string{}
		for i, row := range in.Rows {
			value := detailCell(row[c.Field])
			if old, ok := held[values[i]]; ok && old != value {
				return false
			}
			held[values[i]] = value
		}
		return true
	}
	for i := range keys {
		if depends(keys[i : i+1]) {
			return true
		}
		for j := i + 1; j < len(keys); j++ {
			if depends([]engine.Column{keys[i], keys[j]}) {
				return true
			}
		}
	}
	return false
}

// countableDimension 判断字段能否作为明细的汇总维度：取值有重复且种类不多。
func countableDimension(in conclusionDatasetInput, c engine.Column) bool {
	if identifier(c) || epoch(c) || c.Type == "decimal" {
		return false
	}
	_, distinct := joinedValues(in, []engine.Column{c})
	return len(distinct) >= 2 && len(distinct) <= chartCountCategories && len(distinct) < len(in.Rows)
}

// summaryCharts 处理带有发生额的明细：按取值较少的维度汇总后绘制，同时给出记录数。只保留了部分行时合计会偏小，不绘制。
func summaryCharts(in conclusionDatasetInput) []resultChartSpec {
	if in.total > len(in.Rows) {
		return nil
	}
	measures := additiveMeasures(in)
	if len(measures) == 0 {
		return nil
	}
	var out []resultChartSpec
	for _, dim := range in.Columns {
		if len(out) >= chartsPerDataset || slices.ContainsFunc(measures, func(m engine.Column) bool { return m.Field == dim.Field }) || !countableDimension(in, dim) {
			continue
		}
		values, categories := joinedValues(in, []engine.Column{dim})
		slices.SortFunc(categories, naturalCompare)
		grouped := conclusionDatasetInput{Name: in.Name, Columns: []engine.Column{{Field: dim.Field, Label: dim.Label, Type: "string"}}}
		index := map[string]body{}
		for _, category := range categories {
			row := body{dim.Field: category}
			index[category] = row
			grouped.Rows = append(grouped.Rows, row)
		}
		for _, m := range measures {
			label := cmp.Or(m.Label, m.Field)
			if !strings.HasSuffix(label, "合计") {
				label += "合计"
			}
			grouped.Columns = append(grouped.Columns, engine.Column{Field: m.Field, Label: label, Unit: seriesUnit(m, nil), Type: "decimal"})
			for i, row := range in.Rows {
				v, ok := parseMCPRat(row[m.Field])
				if !ok {
					continue
				}
				total := index[values[i]]
				if sum, ok := parseMCPRat(total[m.Field]); ok {
					v.Add(v, sum)
				}
				total[m.Field] = v.FloatString(6)
			}
		}
		counts := map[string]int{}
		for _, value := range values {
			counts[value]++
		}
		const countField = "__rows"
		grouped.Columns = append(grouped.Columns, engine.Column{Field: countField, Label: recordTotalTitle, Unit: "条", Type: "integer"})
		for category, n := range counts {
			index[category][countField] = n
		}
		for _, c := range groupedCharts(grouped) {
			c.Title = "各" + cmp.Or(dim.Label, dim.Field) + "的汇总"
			c.addNote(fmt.Sprintf("由 %d 条明细按%s汇总", len(in.Rows), cmp.Or(dim.Label, dim.Field)))
			out = append(out, c)
		}
	}
	return out
}

// inferUnits 为没有登记单位的数值补出单位，只采用数据能够证明的关系：各行都满足「甲 = 乙 ± 丙（± 丁）」的几列单位相同；
// 金额与另一列相除恰好等于表中某个比率时，两列单位相同。known 是同一单元其他结果中已有单位的数据。不改动原数据。
func inferUnits(in conclusionDatasetInput, known []knownUnit) conclusionDatasetInput {
	in.Columns = slices.Clone(in.Columns)
	type column struct {
		at     int
		values []float64
		ratio  bool
	}
	var columns []column
	for i, c := range in.Columns {
		if c.Unit == "" {
			in.Columns[i].Unit = unitFrom(known, in, c)
		}
		if identifier(c) || epoch(c) || !measureColumn(in, c) {
			continue
		}
		item := column{at: i, ratio: chartRatio(cmp.Or(c.Label, c.Field))}
		for _, row := range in.Rows {
			v, ok := parseMCPRat(row[c.Field])
			f := math.NaN()
			if ok {
				f, _ = v.Float64()
			}
			item.values = append(item.values, f)
		}
		if in.Columns[i].Unit == "" {
			in.Columns[i].Unit = seriesUnit(c, item.values)
		}
		// 各行相同的列能偶然满足许多关系，不参与推算。
		if len(item.values) > 1 && slices.ContainsFunc(item.values, func(v float64) bool { return v != item.values[0] }) {
			columns = append(columns, item)
		}
	}
	if len(columns) > 16 {
		return in
	}
	// share 把一组同量纲列中已知的单位赋给其余列；已知单位不一致时不处理。
	changed := false
	share := func(items ...column) {
		unit := ""
		for _, item := range items {
			u := in.Columns[item.at].Unit
			if u == "" {
				continue
			}
			if u == "%" || unit != "" && u != unit {
				return
			}
			unit = u
		}
		for _, item := range items {
			if unit != "" && in.Columns[item.at].Unit == "" {
				in.Columns[item.at].Unit, changed = unit, true
			}
		}
	}
	// holds 判断关系在每一行都成立，允许两位小数的舍入；数值太小时舍入误差会掩盖差别，不作判断。
	holds := func(target []float64, tolerance float64, f func(row int) float64) bool {
		peak := 0.0
		for i, v := range target {
			got := f(i)
			if math.IsNaN(v) || math.IsNaN(got) || math.IsInf(got, 0) || math.Abs(got-v) > tolerance+math.Abs(v)*1e-9 {
				return false
			}
			peak = max(peak, math.Abs(v))
		}
		return peak > tolerance*200
	}
	const cent = 0.0151
	for range columns {
		changed = false
		for ai, a := range columns {
			for bi, b := range columns {
				if ai == bi {
					continue
				}
				for ci, c := range columns {
					if ci == ai || ci == bi {
						continue
					}
					if a.ratio || b.ratio {
						continue
					}
					if c.ratio {
						money := strings.HasSuffix(in.Columns[a.at].Unit, "元") || strings.HasSuffix(in.Columns[b.at].Unit, "元")
						quotient := func(scale, shift float64) func(int) float64 {
							return func(i int) float64 { return (a.values[i]/b.values[i] - shift) * scale }
						}
						if money && (holds(c.values, 0.0051, quotient(100, 0)) || holds(c.values, 0.0051, quotient(100, 1)) || holds(c.values, 0.000051, quotient(1, 0)) || holds(c.values, 0.000051, quotient(1, 1))) {
							share(a, b)
						}
						continue
					}
					difference := func(i int) float64 { return a.values[i] - b.values[i] }
					if holds(c.values, cent, difference) {
						share(a, b, c)
					}
					for di, d := range columns {
						if ci < bi || di == ai || di == bi || di == ci || d.ratio {
							continue
						}
						if holds(d.values, cent, func(i int) float64 { return difference(i) - c.values[i] }) {
							share(a, b, c, d)
						}
					}
				}
			}
		}
		if !changed {
			break
		}
	}
	return in
}

// knownUnit 是一个已有单位的字段及其全部取值，用于为其他结果中的同一数据提供单位。
type knownUnit struct {
	field, label, unit string
	values             map[string]bool
}

// columnValues 返回一列去除小数尾零后的各数值；含有不是数值的内容时返回假。
func columnValues(in conclusionDatasetInput, c engine.Column) ([]string, bool) {
	var out []string
	for _, row := range in.Rows {
		if isMCPNull(row[c.Field]) {
			continue
		}
		v, ok := parseMCPRat(row[c.Field])
		if !ok {
			return nil, false
		}
		out = append(out, v.RatString())
	}
	return out, true
}

// sharedUnits 收集一个单元各结果中已有单位的数值字段。
func sharedUnits(inputs []conclusionDatasetInput) []knownUnit {
	var out []knownUnit
	for _, in := range inputs {
		for _, c := range in.Columns {
			if c.Unit == "" {
				continue
			}
			if values, ok := columnValues(in, c); ok && len(values) > 0 {
				item := knownUnit{c.Field, c.Label, c.Unit, map[string]bool{}}
				for _, v := range values {
					item.values[v] = true
				}
				out = append(out, item)
			}
		}
	}
	return out
}

// unitFrom 沿用其他结果中同一数据的单位。同名字段可能经过换算（如万元换为元），因此要求取值也都出自那一列，
// 且至少有两个不同的非零值；来源的单位不一致时不采用。
func unitFrom(known []knownUnit, in conclusionDatasetInput, c engine.Column) string {
	values, ok := columnValues(in, c)
	distinct := map[string]bool{}
	for _, v := range values {
		if v != "0" {
			distinct[v] = true
		}
	}
	if !ok || len(distinct) < 2 {
		return ""
	}
	unit := ""
	for _, k := range known {
		if k.field != c.Field || k.label != c.Label || slices.ContainsFunc(values, func(v string) bool { return !k.values[v] }) {
			continue
		}
		if unit != "" && unit != k.unit {
			return ""
		}
		unit = k.unit
	}
	return unit
}

// shareTotalUnits 在不同单元之间补出单位：同名指标的合计完全相等，说明是同一数值的不同拆分，单位相同。
// 只比较读取完整、至少两行且合计不为零的数据；比率与平均值不能相加，不参与。已知单位不一致时不处理。
func shareTotalUnits(units [][]conclusionDatasetInput) {
	type total struct{ name, sum string }
	type place struct {
		column *engine.Column
		key    total
	}
	known, blank := map[total]map[string]bool{}, []place{}
	for _, inputs := range units {
		for _, in := range inputs {
			if in.Partial || in.total > len(in.Rows) || len(in.Rows) < 2 {
				continue
			}
			for i := range in.Columns {
				c := &in.Columns[i]
				name := cmp.Or(c.Label, c.Field)
				if identifier(*c) || epoch(*c) || !measureColumn(in, *c) || chartRatio(name) || c.Unit == "%" || measureGroup(name, c.Unit) == averageGroup {
					continue
				}
				sum := new(big.Rat)
				for _, row := range in.Rows {
					if v, ok := parseMCPRat(row[c.Field]); ok {
						sum.Add(sum, v)
					}
				}
				if sum.Sign() == 0 {
					continue
				}
				key := total{name, sum.RatString()}
				if c.Unit == "" {
					blank = append(blank, place{c, key})
					continue
				}
				if known[key] == nil {
					known[key] = map[string]bool{}
				}
				known[key][c.Unit] = true
			}
		}
	}
	for _, p := range blank {
		if len(known[p.key]) == 1 {
			for unit := range known[p.key] {
				p.column.Unit = unit
			}
		}
	}
}

// namedInputs 返回一个单元用于绘图的最终结果：字段译为中文并补出单位。中间结果只用来提供单位。
func namedInputs(inputs []conclusionDatasetInput, names chartNames) (out []conclusionDatasetInput, unnamed []string) {
	all := make([]conclusionDatasetInput, len(inputs))
	for i, in := range inputs {
		var missing []string
		all[i], missing = names.named(in)
		if !in.intermediate {
			unnamed = append(unnamed, missing...)
		}
	}
	// 第二遍使用第一遍在其他结果中推算出的单位。
	for range 2 {
		known := sharedUnits(all)
		for i, in := range all {
			all[i] = inferUnits(in, known)
		}
	}
	return slices.DeleteFunc(all, func(in conclusionDatasetInput) bool { return in.intermediate }), unnamed
}

// defaultDatasetName 是没有命名的加工结果的名称。
const defaultDatasetName = "加工结果"

// titleCharts 确定同一数据集合各图的标题：只有一张时用数据名称，它比按字段拼出的标题更能说明内容；
// 数据没有中文名称或一份数据有多张图时用字段拼出的标题。
func titleCharts(in conclusionDatasetInput, charts []resultChartSpec) {
	name := strings.TrimSpace(in.Name)
	if len(charts) == 1 && hasHan(name) && name != defaultDatasetName && name != compiledMetricDataset {
		charts[0].Title = name
	}
}

// distinctTitles 使同一单元内的标题互不相同：先附上数据名称，仍相同时加序号。
func distinctTitles(charts []resultChartSpec) {
	key := func(c resultChartSpec) string { return c.SectionCode + "\x00" + c.Title }
	count := func() map[string]int {
		out := map[string]int{}
		for _, c := range charts {
			out[key(c)]++
		}
		return out
	}
	same := count()
	for i, c := range charts {
		if same[key(c)] > 1 && c.Dataset != "" && c.Dataset != c.Title {
			charts[i].Title = c.Dataset + " · " + c.Title
		}
	}
	same = count()
	seen := map[string]int{}
	for i, c := range charts {
		if k := key(c); same[k] > 1 {
			seen[k]++
			charts[i].Title = fmt.Sprintf("%s（%d）", c.Title, seen[k])
		}
	}
}

// covers 判断 c 包含 other 的全部内容：类目与分组相同（不计顺序），other 的每个指标在 c 中都有同名且数值相同的一项。
func (c resultChartSpec) covers(other resultChartSpec) bool {
	// 设计安排的图各有用途，数据相同也不并入其他图。
	if other.use != nil || c.SectionCode != other.SectionCode || c.CategoryName != other.CategoryName || c.GroupName != other.GroupName || c.Note != other.Note ||
		c.Truncated || other.Truncated || len(c.Categories) != len(other.Categories) {
		return false
	}
	at := make([]int, len(other.Categories))
	for i, name := range other.Categories {
		if at[i] = slices.Index(c.Categories, name); at[i] < 0 {
			return false
		}
	}
	return !slices.ContainsFunc(other.Series, func(o resultSeries) bool {
		return !slices.ContainsFunc(c.Series, func(s resultSeries) bool {
			if s.Name != o.Name || s.Group != o.Group || s.Unit != o.Unit {
				return false
			}
			for i, v := range o.Data {
				x, okX := plotValue(v)
				y, okY := plotValue(s.Data[at[i]])
				// 保留小数位数不同的同一数值视为相同。
				if okX != okY || math.Abs(x-y) > 1e-4*max(math.Abs(x), math.Abs(y)) {
					return false
				}
			}
			return true
		})
	})
}

// mergeCharts 合并同一单元内数据相同的卡片（如同一结果的汇总与排序），保留内容较全的一张，并记下并入的数据名称。
func mergeCharts(charts []resultChartSpec) []resultChartSpec {
	out := []resultChartSpec{}
	for _, c := range charts {
		if i := slices.IndexFunc(out, func(kept resultChartSpec) bool { return kept.covers(c) }); i >= 0 {
			out[i].MergedDatasets = append(out[i].MergedDatasets, c.Dataset)
			continue
		}
		if i := slices.IndexFunc(out, func(kept resultChartSpec) bool { return c.covers(kept) }); i >= 0 {
			c.MergedDatasets = append(slices.Clone(out[i].MergedDatasets), out[i].Dataset)
			out[i] = c
			continue
		}
		out = append(out, c)
	}
	return out
}

// groupIndex 返回指标所属分组的序号，用于配色与切换；没有分组时为 -1。
func (c resultChartSpec) groupIndex(i int) int {
	if c.GroupName == "" {
		return -1
	}
	return slices.IndexFunc(c.Series, func(s resultSeries) bool { return s.Group == c.Series[i].Group })
}

// class 返回指标的样式类：分组对比时按分组配色，否则按指标配色。
func (c resultChartSpec) class(i int) string {
	if g := c.groupIndex(i); g >= 0 {
		return fmt.Sprintf("rh-g%d rh-c%d", g, g)
	}
	return fmt.Sprintf("rh-s%d rh-c%d", i, i)
}

// label 是图中区分各柱与折线的名称：分组对比时为分组名称。
func (c resultChartSpec) label(i int) string { return cmp.Or(c.Series[i].Group, c.Series[i].Name) }

// crowded 判断分组后的柱是否过多，直立柱状图放不下。
func (c resultChartSpec) crowded() bool {
	groups := map[string]bool{}
	for _, s := range c.Series {
		groups[s.Group] = true
	}
	return c.GroupName != "" && len(c.Categories)*len(groups) > 2*chartColumnLimit
}

// subtitle 说明卡片所属单元、数据名称与对比方式，不重复标题。
func (c resultChartSpec) subtitle() string {
	parts := []string{c.SectionTitle}
	if !strings.HasPrefix(c.Title, c.Dataset) {
		parts = append(parts, c.Dataset)
	}
	if len(c.Categories) > 1 {
		by := "按" + c.CategoryName
		if c.GroupName != "" {
			by += "、" + c.GroupName
		}
		if utf8.RuneCountInString(by) <= 30 {
			parts = append(parts, by)
		}
	}
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), " · ")
}

// ungrouped 把分组对比还原为每行一个「类目 / 分组」组合、每列一个指标，供数据表使用；没有数据的组合不列出。
func (c resultChartSpec) ungrouped() resultChartSpec {
	out := resultChartSpec{CategoryName: c.CategoryName + " / " + c.GroupName}
	var groups []string
	for _, s := range c.Series {
		if !slices.Contains(groups, s.Group) {
			groups = append(groups, s.Group)
		}
	}
	for i := 0; i < len(c.Series); i += len(groups) {
		out.Series = append(out.Series, resultSeries{Name: c.Series[i].Name, Unit: c.Series[i].Unit})
	}
	for x, category := range c.Categories {
		for g, group := range groups {
			row := make([]any, len(out.Series))
			for m := range row {
				row[m] = c.Series[m*len(groups)+g].Data[x]
			}
			if !slices.ContainsFunc(row, func(v any) bool { return v != nil }) {
				continue
			}
			out.Categories = append(out.Categories, category+" / "+group)
			for m, v := range row {
				out.Series[m].Data = append(out.Series[m].Data, v)
			}
		}
	}
	return out
}

// missingUnits 列出没有单位的金额类指标；件数、人数等没有单位也能看懂，不提示。
func missingUnits(charts []resultChartSpec) []string {
	var out []string
	for _, c := range charts {
		for _, s := range c.Series {
			if s.Unit == "" && !s.isRatio() && flowName.MatchString(s.Name) && measureGroup(s.Name, "") == amountGroup && !slices.Contains(out, s.Name) {
				out = append(out, s.Name)
			}
		}
	}
	return out
}
