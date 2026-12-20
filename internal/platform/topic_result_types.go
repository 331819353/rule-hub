package platform

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// 对外的三种输出，各有独立接口：/conclusions、/data、/charts。数据与图表直接取自各单元经规则加工后的
// 数据集合，由 Go 确定性生成，不调用模型；结论仍由智能体按设计思路撰写。

const (
	resultConclusion = "conclusion"
	resultData       = "data"
	resultChart      = "chart"

	// resultRowsPerDataset 与 resultRowsTotal 是平台内预览一次返回的行数上限，超出时标记 truncated 并给出总行数；
	// 对外数据接口按页返回完整结果，不受此限制，见 topic_result_pages.go。
	resultRowsPerDataset = 5000
	resultRowsTotal      = 20000
	// chartCategoryLimit 是一张图最多的类目数。
	chartCategoryLimit = 200
	// chartCountCategories 是按类目统计行数时，字段允许的最多取值数。
	chartCountCategories = 30
	// chartMeasureLimit 是一张图最多的数值系列数，chartDimensions 是一张图最多组合的维度数。
	chartMeasureLimit = 4
	chartDimensions   = 3
	// chartsPerDataset 是一个数据集合按类目统计时最多生成的图表数。
	chartsPerDataset = 2
)

// resultTypes 是全部输出类型，按展示顺序排列。
var resultTypes = []string{resultConclusion, resultData, resultChart}

// resultTypeNames 是输出类型的中文名称。
var resultTypeNames = map[string]string{resultConclusion: "结论", resultData: "数据", resultChart: "图表"}

// allowed 返回已发布主题开放的输出类型。旧版本没有声明，只开放结论，避免已有调用方在未重新发布时读到数据。
func (o *topicOutputs) allowed() []string {
	out := []string{resultConclusion}
	if o == nil {
		return out
	}
	for _, t := range resultTypes[1:] {
		if slices.Contains(o.Types, t) {
			out = append(out, t)
		}
	}
	return out
}

// outputResultTypes 是对外接口路径末段对应的输出类型：结论、数据、图表各有独立的接口。
var outputResultTypes = map[serviceOutput]string{outputConclusions: resultConclusion, outputData: resultData, outputCharts: resultChart}

// outputs 返回已发布主题开放的接口路径末段，顺序与 resultTypes 一致；没有执行计划的旧主题只有结论。
func (topic topicConfig) outputs() []serviceOutput {
	out := []serviceOutput{outputConclusions}
	if topic.Compiled == nil {
		return out
	}
	for _, output := range []serviceOutput{outputData, outputCharts} {
		if slices.Contains(topic.Outputs.allowed(), outputResultTypes[output]) {
			out = append(out, output)
		}
	}
	return out
}

// requireOutput 确认该发行版开放了所调用的接口，未开放返回 409。
func (topic topicConfig) requireOutput(output serviceOutput) error {
	if !slices.Contains(topic.outputs(), output) {
		return issue(409, "OUTPUT_TYPE_UNAVAILABLE", "该发行版未开放「"+resultTypeNames[outputResultTypes[output]]+"」接口，请在发行管理中发布包含该类型的发行版", "")
	}
	return nil
}

type resultColumn struct {
	Field string `json:"field"`
	Name  string `json:"name"`
	Type  string `json:"type"`
}

// resultDataset 是一个加工后的数据集合。Rows 以 field 为键，Total 为完整行数；ResultID 在同一发行版内固定，
// 翻页时用它指定数据集合。Intermediate 表示它还被后续步骤使用，不是最终输出。
type resultDataset struct {
	ResultID     string         `json:"resultId"`
	SectionCode  string         `json:"sectionCode"`
	SectionTitle string         `json:"sectionTitle"`
	Name         string         `json:"name"`
	Columns      []resultColumn `json:"columns"`
	Rows         []body         `json:"rows"`
	Total        int            `json:"total"`
	Page         int            `json:"page,omitempty"`
	PageSize     int            `json:"pageSize,omitempty"`
	TotalPages   int            `json:"totalPages,omitempty"`
	Intermediate bool           `json:"intermediate,omitempty"`
	Truncated    bool           `json:"truncated,omitempty"`
}

type resultSeries struct {
	Name string `json:"name"`
	Unit string `json:"unit,omitempty"`
	// Data 与 categories 一一对应，没有数值时为 null。
	Data []any `json:"data"`
}

// resultChartSpec 是与绘图库无关的图表描述：类目轴加一至多个数值系列。
type resultChartSpec struct {
	SectionCode  string         `json:"sectionCode"`
	SectionTitle string         `json:"sectionTitle"`
	Dataset      string         `json:"dataset"`
	Title        string         `json:"title"`
	Kind         string         `json:"kind"`
	CategoryName string         `json:"categoryName"`
	Categories   []string       `json:"categories"`
	Series       []resultSeries `json:"series"`
	Truncated    bool           `json:"truncated,omitempty"`
}

// typedResult 生成平台内预览的数据或图表，数据只带预览上限内的行。
func typedResult(kind, title string, units []topicUnitConclusion) body {
	out := body{"type": kind, "title": title}
	if kind == resultData {
		out["datasets"] = resultDatasets(units, resultRowsPerDataset, resultRowsTotal)
		return out
	}
	charts, notes := resultCharts(units)
	out["charts"] = charts
	if len(notes) > 0 {
		out["notes"] = notes
	}
	return out
}

// resultDatasets 列出各单元加工后的全部数据集合，行数受单个与合计上限约束。
func resultDatasets(units []topicUnitConclusion, perDataset, remaining int) []resultDataset {
	out := []resultDataset{}
	for _, unit := range units {
		if unit.material == nil {
			continue
		}
		for i, in := range unit.material.inputs {
			ds := resultDataset{ResultID: fmt.Sprintf("%s.%d", unit.SectionCode, i+1), Intermediate: in.intermediate, SectionCode: unit.SectionCode, SectionTitle: unit.Unit, Name: in.Name, Total: max(in.total, len(in.Rows)), Rows: []body{}, Columns: []resultColumn{}}
			for _, c := range in.Columns {
				ds.Columns = append(ds.Columns, resultColumn{Field: c.Field, Name: cmp.Or(c.Label, c.Field), Type: c.Type})
			}
			for _, row := range in.Rows[:min(len(in.Rows), perDataset, remaining)] {
				item := body{}
				for _, c := range in.Columns {
					item[c.Field] = transportScalar(row[c.Field])
				}
				ds.Rows = append(ds.Rows, item)
			}
			remaining -= len(ds.Rows)
			ds.Truncated = len(ds.Rows) < ds.Total
			out = append(out, ds)
		}
	}
	return out
}

// completeDatasets 列出各单元加工后的完整数据集合供对外分页；任何一个不完整都报错，不把部分行当作全部交付。
func completeDatasets(units []topicUnitConclusion) ([]resultDataset, error) {
	out := resultDatasets(units, math.MaxInt, math.MaxInt)
	for _, ds := range out {
		if ds.Truncated {
			return nil, blockedPlan("「" + ds.SectionTitle + " · " + ds.Name + "」的数据不完整，无法分页交付")
		}
	}
	return out, nil
}

var (
	// identifierColumn 匹配标识类字段：既不是可比较的数值，也不适合作为图表类目。
	identifierColumn = regexp.MustCompile(`(?i)(?:^|_)(?:id|uuid|hash|key)$|标识|標識|哈希|主键|主鍵|单号|單號`)
	// codeColumn 匹配编码类字段：可作类目，但有名称时优先用名称。
	codeColumn = regexp.MustCompile(`(?i)code$|编码|編碼|编号|編號`)
	// orderColumn 匹配排名、序号类字段，绘成数值没有意义。
	orderColumn = regexp.MustCompile(`排名|名次|排序|序号|序號`)
	// timeColumn 匹配时间类字段，作类目时使用折线图。
	timeColumn = regexp.MustCompile(`(?i)日期|时间|時間|年月|月份|期间|期間|(?:^|_)(?:date|time|month|day|year)$`)
	// epochColumn 匹配以整数保存的时间戳，逐个取值计数没有意义。
	epochColumn = regexp.MustCompile(`(?i)时间|時間|time`)
	// displayedMetric 从指标表的结果文字中取数值与单位，如「完成率 95.2%」「1,234.50 万元」。
	// 指标名称中夹带的数值（如「当月收入 1250000.00万元」）逐行不同，归组前去除。
	metricFigure    = regexp.MustCompile(`\s*[+-]?\d[\d,]*(?:\.\d+)?[^\s\d]*`)
	displayedMetric = regexp.MustCompile(`([+-]?\d[\d,]*(?:\.\d+)?)\s*([^\s\d]*)\s*$`)
)

// resultCharts 为各单元的最终结果生成图表。中间结果会与最终结果重复，不绘制；没有合适分组的在 notes 中说明。
func resultCharts(units []topicUnitConclusion) ([]resultChartSpec, []string) {
	charts := []resultChartSpec{}
	var notes []string
	for _, unit := range units {
		if unit.material == nil {
			continue
		}
		for _, in := range unit.material.inputs {
			if in.intermediate {
				continue
			}
			var made []resultChartSpec
			if in.Name == compiledMetricDataset {
				made = metricCharts(in)
			} else if made = groupedCharts(in); len(made) == 0 {
				made = countCharts(in)
			}
			if len(made) == 0 {
				notes = append(notes, "「"+strings.TrimPrefix(unit.Unit+" · "+in.Name, " · ")+"」没有适合绘图的分组数据")
			}
			for _, c := range made {
				c.SectionCode, c.SectionTitle, c.Dataset = unit.SectionCode, unit.Unit, in.Name
				if len(c.Categories) > chartCategoryLimit {
					c.Categories, c.Truncated = c.Categories[:chartCategoryLimit], true
					for i := range c.Series {
						c.Series[i].Data = c.Series[i].Data[:chartCategoryLimit]
					}
				}
				charts = append(charts, c)
			}
		}
	}
	return charts, notes
}

// withUnitCharts 为分析单元的预览响应附上图表，规则与主题和对外接口相同。图表由响应中的加工结果即时生成，
// 不写入预览历史，因此已有的历史预览也能直接显示。
func withUnitCharts(result body) body {
	raw, _ := json.Marshal(result["unitConclusion"])
	var report *topicConclusionReport
	if json.Unmarshal(raw, &report) != nil || report == nil || len(report.ProcessedDatasets) == 0 {
		return result
	}
	out := maps.Clone(result)
	charts, notes := resultCharts([]topicUnitConclusion{{material: &unitAnalysisJob{inputs: summaryInputs(report.ProcessedDatasets)}}})
	out["charts"] = charts
	if len(notes) > 0 {
		out["chartNotes"] = notes
	}
	return out
}

// summaryInputs 把预览保存的在用加工结果还原为数据集合，并标出仍被其他结果使用的中间结果。
func summaryInputs(items []processedDatasetSummary) []conclusionDatasetInput {
	intermediate := intermediateIDs(items)
	var out []conclusionDatasetInput
	selections := map[string]string{}
	for _, p := range items {
		// 结果按产生顺序排列，上游的入选说明先于下游得出；已被替换的也要经过，以免中断传递。
		grouped := slices.ContainsFunc(items, func(o processedDatasetSummary) bool { return o.ID == p.Input && o.computes() })
		selections[p.ID] = selectionOf(p.Steps, selections[p.Input], grouped)
		if p.SupersededBy != "" {
			continue
		}
		in := conclusionDatasetInput{ID: p.ID, Name: cmp.Or(p.Name, "加工结果"), Partial: p.Partial, Rows: p.Rows, total: p.RowCount, intermediate: intermediate[p.ID], selection: selections[p.ID]}
		for _, c := range p.Columns {
			in.Columns = append(in.Columns, engine.Column{Unit: c.Unit, Field: c.Field, Label: c.Label, Type: c.Type})
		}
		out = append(out, in)
	}
	return out
}

// chartNumber 把有理数转为 JSON 数值，至多六位小数。
func chartNumber(v *big.Rat) json.Number {
	if v.IsInt() {
		return json.Number(v.Num().String())
	}
	return json.Number(strings.TrimRight(strings.TrimRight(v.FloatString(6), "0"), "."))
}

// identifier 判断字段是否为标识。
func identifier(c engine.Column) bool {
	return identifierColumn.MatchString(c.Label) || identifierColumn.MatchString(c.Field)
}

// epoch 判断字段是否为以整数保存的时间戳。
func epoch(c engine.Column) bool {
	return (c.Type == "integer" || c.Type == "decimal") && (epochColumn.MatchString(c.Label) || epochColumn.MatchString(c.Field))
}

// distinctValues 判断一列的取值是否逐行不同。
func distinctValues(in conclusionDatasetInput, c engine.Column) bool {
	seen := map[string]bool{}
	for _, row := range in.Rows {
		key := categoryText(row[c.Field])
		if seen[key] {
			return false
		}
		seen[key] = true
	}
	return true
}

// measureColumn 判断字段是否为可绘制的数值：至少一个值且全部为数字，不是时间。标识须先行排除。
func measureColumn(in conclusionDatasetInput, c engine.Column) bool {
	name := cmp.Or(c.Label, c.Field)
	if timeColumn.MatchString(name) || timeColumn.MatchString(c.Field) || c.Type == "string" || c.Type == "boolean" || c.Type == "date" || c.Type == "timestamp" {
		return false
	}
	found := false
	for _, row := range in.Rows {
		if isMCPNull(row[c.Field]) {
			continue
		}
		if _, ok := parseMCPRat(row[c.Field]); !ok {
			return false
		}
		found = true
	}
	return found
}

// chartKind 时间类目用折线图，其余用柱状图。
func chartKind(names ...string) string {
	if len(names) == 1 && timeColumn.MatchString(names[0]) {
		return "line"
	}
	return "bar"
}

// categoryText 是类目的显示文字，空值显示为「（空）」。
func categoryText(v any) string {
	return cmp.Or(strings.TrimSpace(detailCell(v)), "（空）")
}

// groupedCharts 处理已分组的结果：以能区分每一行的最少维度为类目，绘制有比较价值的数值；
// 比率类与可相加的数值量纲不同，分为两张图。
func groupedCharts(in conclusionDatasetInput) []resultChartSpec {
	if len(in.Rows) < 2 {
		return nil
	}
	var dims, codes, measures, ids []engine.Column
	detail := false
	for _, c := range in.Columns {
		switch {
		case identifier(c):
			ids = append(ids, c)
			detail = detail || distinctValues(in, c)
		case epoch(c):
			// 整数时间戳既不是类目也不是数值。
		case codeColumn.MatchString(c.Label) || codeColumn.MatchString(c.Field):
			codes = append(codes, c)
		case measureColumn(in, c):
			measures = append(measures, c)
		default:
			dims = append(dims, c)
		}
	}
	// 标识逐行不同说明是逐条明细，不是分组结果；只有一个标识加数值列时，是按该标识分组的汇总。
	if detail {
		if len(ids) != 1 || 1+len(measures) != len(in.Columns) {
			return nil
		}
		dims = ids
	}
	dims = append(dims, codes...)
	// 按数值字段分组（如代次）时没有文本维度，以第一列为类目。
	if len(dims) == 0 && len(measures) > 1 && measures[0].Field == in.Columns[0].Field {
		dims, measures = measures[:1], measures[1:]
	}
	dims, categories := keyDimensions(in, dims)
	measures = usefulMeasures(in, measures)
	if len(dims) == 0 || len(measures) == 0 {
		return nil
	}
	names := make([]string, len(dims))
	for i, c := range dims {
		names[i] = cmp.Or(c.Label, c.Field)
	}
	var out []resultChartSpec
	for _, ratio := range []bool{false, true} {
		// 数值过多时只画靠后的几个：来源字段在前，按规则算出的指标追加在后。
		measures := slices.DeleteFunc(slices.Clone(measures), func(c engine.Column) bool { return nonAdditiveName(cmp.Or(c.Label, c.Field)) != ratio })
		measures = measures[max(0, len(measures)-chartMeasureLimit):]
		chart := resultChartSpec{Kind: chartKind(names...), CategoryName: strings.Join(names, " / "), Categories: categories}
		var titles []string
		for _, c := range measures {
			name := cmp.Or(c.Label, c.Field)
			series := resultSeries{Name: name, Unit: c.Unit, Data: make([]any, len(in.Rows))}
			for i, row := range in.Rows {
				if v, ok := parseMCPRat(row[c.Field]); ok {
					series.Data[i] = chartNumber(v)
				}
			}
			chart.Series = append(chart.Series, series)
			titles = append(titles, name)
		}
		if len(chart.Series) > 0 {
			chart.Title = "各" + chart.CategoryName + "的" + strings.Join(titles, "、")
			out = append(out, chart)
		}
	}
	return out
}

// keyDimensions 选出能区分每一行的最少维度（至多 chartDimensions 个），并返回各行的类目文字；
// 其余维度只是附属属性，写进类目会让名称冗长。没有这样的组合时返回空。
func keyDimensions(in conclusionDatasetInput, dims []engine.Column) ([]engine.Column, []string) {
	label := func(chosen []engine.Column) []string {
		seen := map[string]bool{}
		out := make([]string, 0, len(in.Rows))
		for _, row := range in.Rows {
			parts := make([]string, len(chosen))
			for i, c := range chosen {
				parts[i] = categoryText(row[c.Field])
			}
			key := strings.Join(parts, " / ")
			if seen[key] {
				return nil
			}
			seen[key] = true
			out = append(out, key)
		}
		return out
	}
	var search func(size, from int, chosen []engine.Column) ([]engine.Column, []string)
	search = func(size, from int, chosen []engine.Column) ([]engine.Column, []string) {
		if size == 0 {
			if categories := label(chosen); categories != nil {
				return chosen, categories
			}
			return nil, nil
		}
		for i := from; i <= len(dims)-size; i++ {
			if found, categories := search(size-1, i+1, append(slices.Clone(chosen), dims[i])); found != nil {
				return found, categories
			}
		}
		return nil, nil
	}
	for size := 1; size <= min(chartDimensions, len(dims)); size++ {
		if found, categories := search(size, 0, nil); found != nil {
			return found, categories
		}
	}
	return nil, nil
}

// usefulMeasures 去除没有比较价值的数值：排名序号、各行相同的，以及与后面某列只差固定倍数的（如「元」与「万元」）。
func usefulMeasures(in conclusionDatasetInput, measures []engine.Column) []engine.Column {
	values := func(c engine.Column) []*big.Rat {
		out := make([]*big.Rat, len(in.Rows))
		for i, row := range in.Rows {
			out[i], _ = parseMCPRat(row[c.Field])
		}
		return out
	}
	constant := func(vs []*big.Rat) bool {
		return !slices.ContainsFunc(vs, func(v *big.Rat) bool { return v == nil || vs[0] == nil || v.Cmp(vs[0]) != 0 })
	}
	var out []engine.Column
	var kept [][]*big.Rat
	for i := len(measures) - 1; i >= 0; i-- {
		c := measures[i]
		vs := values(c)
		if orderColumn.MatchString(c.Label) || orderColumn.MatchString(c.Field) || constant(vs) {
			continue
		}
		// 占比等于数值除以总计，同样只差固定倍数，但与数值不是重复信息，分别绘制。
		ratio := nonAdditiveName(cmp.Or(c.Label, c.Field))
		same := -1
		for j, other := range kept {
			if nonAdditiveName(cmp.Or(out[j].Label, out[j].Field)) == ratio && proportional(vs, other) {
				same = j
				break
			}
		}
		if same >= 0 {
			// 取值完全相同时是同一指标的展示副本，保留在前的原始字段名。
			if slices.EqualFunc(vs, kept[same], func(a, b *big.Rat) bool { return a == b || a != nil && b != nil && a.Cmp(b) == 0 }) {
				out[same] = c
			}
			continue
		}
		out, kept = append(out, c), append(kept, vs)
	}
	slices.Reverse(out)
	return out
}

// proportional 判断两列是否只差一个固定倍数，允许千分之一以内的舍入差异。
func proportional(a, b []*big.Rat) bool {
	var ratio float64
	for i := range a {
		if (a[i] == nil) != (b[i] == nil) {
			return false
		}
		if a[i] == nil {
			continue
		}
		x, _ := a[i].Float64()
		y, _ := b[i].Float64()
		if (x == 0) != (y == 0) {
			return false
		}
		if y == 0 {
			continue
		}
		if ratio == 0 {
			ratio = x / y
		} else if diff := x/y/ratio - 1; diff > 0.001 || diff < -0.001 {
			return false
		}
	}
	return ratio != 0
}

// countCharts 处理未分组的明细：选取值较少的字段，按取值统计记录数。数据不完整时统计会偏小，不绘制。
func countCharts(in conclusionDatasetInput) []resultChartSpec {
	if in.Partial || in.total > len(in.Rows) {
		return nil
	}
	var out []resultChartSpec
	for _, c := range in.Columns {
		name := cmp.Or(c.Label, c.Field)
		if len(out) >= chartsPerDataset || identifier(c) || epoch(c) || c.Type == "decimal" {
			continue
		}
		counts := map[string]int{}
		for _, row := range in.Rows {
			counts[categoryText(row[c.Field])]++
			if len(counts) > chartCountCategories {
				break
			}
		}
		if len(counts) < 2 || len(counts) > chartCountCategories || len(counts) == len(in.Rows) {
			continue
		}
		categories := make([]string, 0, len(counts))
		for key := range counts {
			categories = append(categories, key)
		}
		slices.SortFunc(categories, compareGroupKey)
		series := resultSeries{Name: "记录数", Unit: "条"}
		for _, key := range categories {
			series.Data = append(series.Data, counts[key])
		}
		out = append(out, resultChartSpec{Kind: chartKind(name), Title: "各" + name + "的记录数", CategoryName: name, Categories: categories, Series: []resultSeries{series}})
	}
	return out
}

// metricCharts 处理旧计算包的指标表：同一指标的各对象绘成一张图，数值与单位取自已核对的结果文字。
func metricCharts(in conclusionDatasetInput) []resultChartSpec {
	var order []string
	byMetric := map[string]*resultChartSpec{}
	// 期间都相同时不写进类目，避免每个名称重复同一段文字。
	periods := map[string]bool{}
	for _, row := range in.Rows {
		periods[fmt.Sprint(row["期间"])] = true
	}
	for _, row := range in.Rows {
		text := func(field string) string { return strings.TrimSpace(fmt.Sprint(row[field])) }
		m := displayedMetric.FindStringSubmatch(text("结果"))
		if m == nil {
			continue
		}
		v, ok := new(big.Rat).SetString(strings.ReplaceAll(m[1], ",", ""))
		if !ok {
			continue
		}
		metric := strings.TrimSpace(metricFigure.ReplaceAllString(text("指标"), ""))
		name, _, _ := strings.Cut(metric, " · ")
		if prefix := strings.TrimSpace(strings.TrimSuffix(text("结果"), m[0])); prefix != "" && !strings.Contains(name, prefix) {
			name += prefix
		}
		key := metric + "\x00" + name + "\x00" + m[2]
		chart := byMetric[key]
		if chart == nil {
			chart = &resultChartSpec{Kind: "bar", Title: "各对象的" + name, CategoryName: "对象", Series: []resultSeries{{Name: name, Unit: m[2]}}}
			byMetric[key] = chart
			order = append(order, key)
		}
		category := text("对象")
		if len(periods) > 1 {
			category = strings.TrimSpace(category + " " + text("期间"))
		}
		chart.Categories = append(chart.Categories, category)
		chart.Series[0].Data = append(chart.Series[0].Data, chartNumber(v))
	}
	var out []resultChartSpec
	for _, key := range order {
		if chart := byMetric[key]; len(chart.Categories) > 1 {
			out = append(out, *chart)
		}
	}
	return out
}

// typedResultSchema 是数据或图表接口响应的 OpenAPI 结构。
func typedResultSchema(output serviceOutput) body {
	str, num := body{"type": "string"}, body{"type": "integer"}
	fields := body{"requestId": str, "executionId": str, "expiresAt": body{"type": "string", "format": "date-time"}, "serviceVersion": num, "topicVersion": num, "title": str}
	if output == outputData {
		fields["datasets"] = schemaArray(schemaObject(body{
			"resultId": body{"type": "string", "description": "数据集合编号，翻页时传入"}, "sectionCode": str, "sectionTitle": str, "name": str,
			"total": body{"type": "integer", "description": "完整行数"}, "page": num, "pageSize": num, "totalPages": num,
			"intermediate": body{"type": "boolean", "description": "为真表示它是中间结果，后续步骤还会使用"},
			"columns":      schemaArray(schemaObject(body{"field": str, "name": str, "type": str}, "field", "name", "type")),
			"rows":         schemaArray(body{"type": "object", "description": "以 columns[].field 为键的一行数据"}),
		}, "resultId", "sectionCode", "name", "columns", "rows", "total", "page", "pageSize", "totalPages"))
		return schemaObject(fields, "requestId", "executionId", "expiresAt", "title", "datasets")
	}
	fields["notes"] = schemaArray(str)
	fields["charts"] = schemaArray(schemaObject(body{
		"sectionCode": str, "sectionTitle": str, "dataset": str, "title": str, "categoryName": str,
		"kind": body{"type": "string", "enum": []string{"bar", "line"}}, "categories": schemaArray(str), "truncated": body{"type": "boolean"},
		"series": schemaArray(schemaObject(body{"name": str, "unit": str, "data": schemaArray(body{"type": []string{"number", "null"}})}, "name", "data")),
	}, "sectionCode", "dataset", "title", "kind", "categoryName", "categories", "series"))
	return schemaObject(fields, "requestId", "executionId", "expiresAt", "title", "charts")
}

// executionResultSchema 是执行结果接口的 JSON 结构：只开放结论时保持原有结构，否则为各类型之一。
func executionResultSchema(outputs []serviceOutput) body {
	if len(outputs) == 1 {
		return conclusionPayloadSchema()
	}
	options := []body{conclusionPayloadSchema()}
	for _, output := range outputs[1:] {
		options = append(options, typedResultSchema(output))
	}
	return body{"oneOf": options}
}
