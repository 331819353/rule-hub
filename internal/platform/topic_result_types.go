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

	"rulehub/internal/design"
	"rulehub/internal/engine"
)

// 对外的三种输出，各有独立接口：/conclusions、/data、/charts。数据与图形卡片直接取自各单元经规则加工后的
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
	// chartMeasureLimit 是一张图最多可选的指标数，与卡片样式中的配色数一致；chartDimensions 是一张图最多组合的维度数。
	chartMeasureLimit = 8
	// chartShownMeasures 与 chartShownRatios 是默认显示的数值与比率指标数，其余由阅读者自行勾选。
	chartShownMeasures = 3
	chartShownRatios   = 2
	chartDimensions    = 3
	// chartsPerDataset 是一个数据集合按类目统计时最多生成的图形卡片数。
	chartsPerDataset = 2
)

// resultTypes 是全部输出类型，按展示顺序排列。
var resultTypes = []string{resultConclusion, resultData, resultChart}

// resultTypeNames 是输出类型的中文名称。
var resultTypeNames = map[string]string{resultConclusion: "结论", resultData: "数据", resultChart: "图形卡片"}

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

// outputResultTypes 是对外接口路径末段对应的输出类型：结论、数据、图形卡片各有独立的接口。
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
	SectionCode  string         `json:"sectionCode,omitempty"`
	SectionTitle string         `json:"sectionTitle,omitempty"`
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

// resultSeries 是一个可选指标。Kind 与 Axis 说明它画成柱还是折线、读哪一侧坐标轴；量纲不同、不能共用坐标轴的指标
// 分在不同的 Panel，0 为主图。Selected 表示默认显示。
type resultSeries struct {
	Field string `json:"field,omitempty"`
	Name  string `json:"name"`
	// Group 是分组对比时所属的分组，如门店名称；同一指标在各分组中各有一项。
	Group    string `json:"group,omitempty"`
	Unit     string `json:"unit,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Axis     string `json:"axis,omitempty"`
	Panel    int    `json:"panel"`
	Selected bool   `json:"selected"`
	// Data 与 categories 一一对应，没有数值时为 null。
	Data []any `json:"data"`
}

// resultChartSpec 是与绘图库无关的图形卡片描述：类目轴加一至多个数值系列。
type resultChartSpec struct {
	SectionCode  string `json:"sectionCode"`
	SectionTitle string `json:"sectionTitle"`
	Dataset      string `json:"dataset"`
	Title        string `json:"title"`
	Kind         string `json:"kind"`
	// CardType 是卡片类型，见 chart_types.go；Kind 只区分柱与折线。
	CardType     string `json:"cardType"`
	CategoryName string `json:"categoryName"`
	// GroupName 是分组对比的分组维度，没有分组时为空。
	GroupName  string         `json:"groupName,omitempty"`
	Categories []string       `json:"categories"`
	Series     []resultSeries `json:"series"`
	Truncated  bool           `json:"truncated,omitempty"`
	// Note 说明图形卡片的口径或局限。
	Note string `json:"note,omitempty"`
	// MergedDatasets 是数据相同、已并入本图的其他数据集合。
	MergedDatasets []string `json:"mergedDatasets,omitempty"`
	// HTML 是可直接嵌入的完整卡片，见 chart_card.go。
	HTML string `json:"html,omitempty"`
	// use 是加工设计中这张图的用途；spare 表示单元设计了图形而没有安排这一张，只在主题点名时使用。
	use   *design.Use
	spare bool
}

// typedResult 生成平台内预览的数据或图形卡片，数据只带预览上限内的行。
func typedResult(kind, title string, units []topicUnitConclusion, names chartNames, design string, plan *outputPlan) body {
	out := body{"type": kind, "title": title}
	if kind == resultData {
		datasets := resultDatasets(units, names, resultRowsPerDataset, resultRowsTotal)
		plan.orderData(datasets)
		out["datasets"] = datasets
		return out
	}
	charts, notes := resultCharts(units, names, design, plan)
	out["charts"] = withCards(charts)
	if len(notes) > 0 {
		out["notes"] = notes
	}
	return out
}

// resultDatasets 列出各单元加工后的全部数据集合，行数受单个与合计上限约束。列名使用 names 中的中文名称，
// 字段编号不变；译名重复时附上原字段名。
func resultDatasets(units []topicUnitConclusion, names chartNames, perDataset, remaining int) []resultDataset {
	out := []resultDataset{}
	for _, unit := range units {
		if unit.material == nil {
			continue
		}
		for i, in := range unit.material.inputs {
			ds := resultDataset{ResultID: fmt.Sprintf("%s.%d", unit.SectionCode, i+1), Intermediate: in.intermediate, SectionCode: unit.SectionCode, SectionTitle: unit.Unit, Name: in.Name, Total: max(in.total, len(in.Rows)), Rows: []body{}, Columns: []resultColumn{}}
			used := map[string]bool{}
			for _, c := range in.Columns {
				name := names.label(c)
				if used[name] {
					name += "（" + c.Field + "）"
				}
				used[name] = true
				ds.Columns = append(ds.Columns, resultColumn{Field: c.Field, Name: name, Type: c.Type})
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
func completeDatasets(units []topicUnitConclusion, names chartNames) ([]resultDataset, error) {
	out := resultDatasets(units, names, math.MaxInt, math.MaxInt)
	for _, ds := range out {
		if ds.Truncated {
			return nil, blockedPlan("「" + ds.SectionTitle + " · " + ds.Name + "」的数据不完整，无法分页交付")
		}
	}
	return out, nil
}

var (
	// identifierColumn 匹配标识类字段：既不是可比较的数值，也不适合作为图形卡片类目。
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

// resultCharts 为各单元的最终结果生成图形卡片。中间结果会与最终结果重复，不绘制。每个有数据的结果至少有一张图；
// 卡片类型按数据选择，单元与主题（design）的设计思路可以指定；plan 为空时直接从文字中识别。notes 说明没有数据的结果、没有中文名称的字段与未能满足的要求。
func resultCharts(units []topicUnitConclusion, names chartNames, design string, plan *outputPlan) ([]resultChartSpec, []string) {
	charts, notes := candidateCharts(units, names, design, plan)
	return slices.DeleteFunc(charts, func(c resultChartSpec) bool { return c.spare }), notes
}

// candidateCharts 列出全部可用的卡片，含单元设计没有安排的（spare），供主题规划时选用。
// 有加工设计的单元按设计的图形用途绘制；设计完全没有安排图形时，与没有设计的旧链路一样按数据自动绘制。
func candidateCharts(units []topicUnitConclusion, names chartNames, design string, plan *outputPlan) ([]resultChartSpec, []string) {
	charts := []resultChartSpec{}
	var notes, missing []string
	named, unnamedOf := make([][]conclusionDatasetInput, len(units)), make([][]string, len(units))
	for i, unit := range units {
		if unit.material != nil {
			named[i], unnamedOf[i] = namedInputs(unit.material.inputs, names)
		}
	}
	shareTotalUnits(named)
	for i, unit := range units {
		unnamed := unnamedOf[i]
		planned := slices.ContainsFunc(named[i], func(in conclusionDatasetInput) bool { return in.output != nil && len(in.output.Charts()) > 0 })
		for _, in := range named[i] {
			var made []resultChartSpec
			if in.output != nil && len(in.output.Charts()) > 0 {
				made = designedCharts(in, in.output.Charts())
			} else {
				made = datasetCharts(in.outputColumns())
				for n := range made {
					made[n].spare = planned
				}
			}
			if len(made) == 0 && (!planned || in.output != nil && len(in.output.Charts()) > 0) {
				notes = append(notes, "「"+strings.TrimPrefix(unit.Unit+" · "+in.Name, " · ")+"」本次没有数据，未生成图形卡片")
			}
			var unitCharts []resultChartSpec
			for _, c := range made {
				c.SectionCode, c.SectionTitle, c.Dataset = unit.SectionCode, unit.Unit, in.Name
				if in.Partial || in.total > len(in.Rows) && c.Title != recordTotalTitle {
					c.addNote("数据未完整读取，卡片只反映已读取的部分")
				}
				if len(c.Categories) > chartCategoryLimit {
					c.Categories, c.Truncated = c.Categories[:chartCategoryLimit], true
					for i := range c.Series {
						c.Series[i].Data = c.Series[i].Data[:chartCategoryLimit]
					}
				}
				for _, series := range c.Series {
					if slices.Contains(unnamed, series.Field) && !slices.Contains(missing, series.Field) {
						missing = append(missing, series.Field)
					}
				}
				unitCharts = append(unitCharts, c)
			}
			if !slices.ContainsFunc(unitCharts, func(c resultChartSpec) bool { return c.use != nil }) {
				titleCharts(in, unitCharts)
			}
			charts = append(charts, unitCharts...)
		}
	}
	charts = mergeCharts(charts)
	distinctTitles(charts)
	designs := map[string]string{}
	for _, unit := range units {
		// 有加工设计的单元，图形要求已在设计时逐项落实，不再从文字中识别。
		if unit.material == nil || !slices.ContainsFunc(unit.material.inputs, func(in conclusionDatasetInput) bool { return in.output != nil }) {
			designs[unit.SectionCode] = unit.design
		}
	}
	notes = append(notes, chooseCardTypes(charts, designs, design, plan)...)
	if blank := missingUnits(charts); len(blank) > 0 {
		notes = append(notes, "指标 "+strings.Join(blank, "、")+" 没有登记单位，也无法由数据推算，可在数据集中补充单位")
	}
	if len(missing) > 0 {
		notes = append(notes, "字段 "+strings.Join(missing, "、")+" 没有登记中文名称，图形卡片暂用原字段名，可在数据集中补充名称")
	}
	return charts, notes
}

// datasetCharts 依次尝试各种画法，有数据时必有结果：指标表、分组比较、单个对象、明细汇总、按类目计数、逐行绘制，最后只给出记录数。
func datasetCharts(in conclusionDatasetInput) []resultChartSpec {
	if in.Name == compiledMetricDataset {
		if made := metricCharts(in); len(made) > 0 {
			return made
		}
	}
	for _, draw := range []func(conclusionDatasetInput) []resultChartSpec{groupedCharts, singleChart, summaryCharts, countCharts, rowCharts, totalChart} {
		if made := draw(in); len(made) > 0 {
			return made
		}
	}
	return nil
}

// withUnitCharts 为分析单元的预览响应附上图形卡片，规则与主题和对外接口相同。图形卡片由响应中的加工结果即时生成，
// 不写入预览历史，因此已有的历史预览也能直接显示。没有保存加工结果的预览改用结论中已核对的表格。
func (s *Server) withUnitCharts(rq *request, config json.RawMessage, result body) body {
	raw, _ := json.Marshal(result["unitConclusion"])
	var report *topicConclusionReport
	if json.Unmarshal(raw, &report) != nil || report == nil {
		return result
	}
	inputs := summaryInputs(report.ProcessedDatasets)
	markOutputs(inputs, report.Design)
	if len(inputs) == 0 {
		inputs = reportTables(report)
	}
	units := []topicUnitConclusion{{material: &unitAnalysisJob{inputs: inputs}}}
	var tables []string
	if cfg, err := engine.DecodeConfig(config); err == nil {
		units[0].design = rulePreviewAnalysis(cfg, config)
		for _, ds := range sceneDatasets(cfg) {
			tables = append(tables, ds.TableID)
		}
	}
	out := maps.Clone(result)
	charts, notes := resultCharts(units, s.chartNames(rq, tables, units), "", nil)
	if report.Design != nil {
		out["processingDesign"] = designView(report.Design)
		for _, gap := range report.Design.Unmet {
			notes = append(notes, "设计思路要求「"+truncateRunes(gap.Basis, 40)+"」："+gap.Reason)
		}
	}
	out["charts"] = withCards(charts)
	if len(notes) > 0 {
		out["chartNotes"] = notes
	}
	return out
}

var (
	// tableFigure 匹配结论表格中的数值单元格，如「1,523.69」「+22.48%」「384 万元」。
	tableFigure = regexp.MustCompile(`^([+\-−]?\d[\d,]*(?:\.\d+)?)\s*(%|[\p{Han}㎡/]{0,6})$`)
	// conclusionBadge 匹配附在对象名称前后的提醒标签，它不是名称的一部分。
	conclusionBadge = regexp.MustCompile(`<span class="badge[^>]*>.*?</span>`)
	// totalRow 匹配合计行，它与各分项一起绘制会压缩分项之间的差别。
	totalRow = regexp.MustCompile(`^(?:整体|全部|总体|汇总)$|(?:合计|总计|小计)$`)
)

// reportTables 把结论中的表格还原为数据集合：数值单元格去除千分位与单位，同一列单位一致时作为该列单位，合计行不计入。
func reportTables(report *topicConclusionReport) []conclusionDatasetInput {
	var out []conclusionDatasetInput
	for _, section := range report.Sections {
		if section.Layout != "table" || len(section.Columns) == 0 {
			continue
		}
		// 没有标题的表格沿用结论标题，图形卡片仍有名称。
		in := conclusionDatasetInput{Name: cmp.Or(strings.TrimSpace(stripConclusionInlineHTML(section.Heading)), stripConclusionInlineHTML(report.Title))}
		var rows [][]string
		for _, cells := range section.Rows {
			row := make([]string, len(section.Columns))
			for i := range min(len(cells), len(row)) {
				row[i] = strings.TrimSpace(stripConclusionInlineHTML(conclusionBadge.ReplaceAllString(cells[i], "")))
			}
			if !totalRow.MatchString(row[0]) || len(section.Rows) == 1 {
				rows = append(rows, row)
			}
		}
		in.Rows = make([]body, len(rows))
		for i := range in.Rows {
			in.Rows[i] = body{}
		}
		for i, header := range section.Columns {
			name, unit := splitUnit(stripConclusionInlineHTML(header))
			column := engine.Column{Field: fmt.Sprintf("c%d", i+1), Label: name, Unit: unit, Type: "string"}
			numeric, units := false, map[string]bool{}
			for _, row := range rows {
				if m := tableFigure.FindStringSubmatch(row[i]); m != nil {
					numeric, units[m[2]] = true, true
				} else if !blankCell(row[i]) {
					numeric = false
					break
				}
			}
			// 单位混用时数值不可比较，按文字处理。
			if numeric && len(units) == 1 {
				column.Type = "decimal"
				for u := range units {
					column.Unit = cmp.Or(u, unit)
				}
			}
			for r, row := range rows {
				value := any(row[i])
				if blankCell(row[i]) {
					value = nil
				} else if column.Type == "decimal" {
					value = json.Number(strings.NewReplacer(",", "", "+", "", "−", "-").Replace(tableFigure.FindStringSubmatch(row[i])[1]))
				}
				in.Rows[r][column.Field] = value
			}
			in.Columns = append(in.Columns, column)
		}
		out = append(out, in)
	}
	return out
}

// blankCell 判断表格单元格是否表示没有数值。
func blankCell(s string) bool {
	return s == "" || strings.Trim(s, "—–-") == "" || s == "无" || s == "（空）" || s == "N/A"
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
		in := conclusionDatasetInput{ID: p.ID, Name: cmp.Or(p.Name, defaultDatasetName), Partial: p.Partial, Rows: p.Rows, total: p.RowCount, intermediate: intermediate[p.ID], selection: selections[p.ID]}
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

// chartKind 单一时间类目用折线图，其余用柱状图。
func chartKind(in conclusionDatasetInput, dims ...engine.Column) string {
	if len(dims) == 1 && timeDimension(in, dims[0]) {
		return "line"
	}
	return "bar"
}

// categoryText 是类目的显示文字，空值显示为「（空）」。
func categoryText(v any) string {
	return cmp.Or(strings.TrimSpace(detailCell(v)), "（空）")
}

// groupedCharts 处理已分组的结果：以能区分每一行的最少维度为类目，全部指标放在同一张图中。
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
	in, categories = chronological(in, dims, categories)
	chart := measureChart(in, dims, categories, measures)
	if cross, ok := crossChart(in, dims, chart); ok {
		chart = cross
	}
	return []resultChartSpec{chart}
}

// chartRatio 判断指标是否为比率或增幅：它们画成折线、读右侧坐标轴。平均值与单价有自己的单位，不在此列。
func chartRatio(name string) bool {
	for _, w := range []string{"平均", "均值", "均价", "人均", "单价", "同比额", "环比额", "增长额", "增量", "周转"} {
		if strings.Contains(name, w) {
			return false
		}
	}
	for _, w := range []string{"同比", "环比", "增幅", "增速", "涨幅", "降幅"} {
		if strings.Contains(name, w) {
			return !strings.HasSuffix(name, "额") && !strings.HasSuffix(name, "量") && !strings.HasSuffix(name, "值")
		}
	}
	return nonAdditiveName(name)
}

// referenceName 匹配作为对照的指标。
var referenceName = regexp.MustCompile(`目标|预算|计划|同期|上期|基期`)

// 默认显示的比率按这三类依次选取。
var (
	completionName = regexp.MustCompile(`完成|达成`)
	growthName     = regexp.MustCompile(`同比|环比|增幅|增速|增长`)
	anyName        = regexp.MustCompile(``)
)

// percentName 匹配以百分数表示的指标名称。
var percentName = regexp.MustCompile(`(?:率|占比|比重|比例|同比|环比|增幅|增速)$`)

// moneyName 从「销售额万元」这类名称末尾取出单位；要求前面是金额用字，避免把「业务单元」「美元」拆开。
var moneyName = regexp.MustCompile(`^(.*[额入本利润标算费计款价用际值期])((?:百万|千万|万|亿|千)?元)$`)

// seriesUnit 返回指标的单位：优先登记的单位，其次名称末尾的单位；比率的数值明显是百分数时为 %。
func seriesUnit(c engine.Column, values []float64) string {
	if c.Unit != "" {
		return c.Unit
	}
	name := cmp.Or(c.Label, c.Field)
	if m := moneyName.FindStringSubmatch(name); m != nil {
		return m[2]
	}
	if chartRatio(name) && percentName.MatchString(name) && slices.ContainsFunc(values, func(v float64) bool { return math.Abs(v) > 5 }) {
		return "%"
	}
	return ""
}

// measureGroup 是指标的量纲类别，避免把件数与金额画在同一坐标轴。
func measureGroup(name, unit string) string {
	// 平均值与总额单位相同，但量级悬殊，不共用坐标轴。
	for _, w := range []string{"平均", "均值", "均价", "人均", "单价", "单均", "客单", "单件", "单店", "每"} {
		if strings.Contains(name, w) {
			return averageGroup
		}
	}
	if strings.HasSuffix(unit, "元") {
		return amountGroup
	}
	if unit != "" {
		return unit
	}
	for _, g := range [][]string{{"面积"}, {"数", "量", "次", "客流", "人"}} {
		for _, w := range g {
			if strings.Contains(name, w) {
				return g[0]
			}
		}
	}
	return amountGroup
}

// amountGroup 是金额类指标的类别前缀，主图优先选用。
const amountGroup = "金额"

// averageGroup 是平均值与单价的类别，它们不能相加。
const averageGroup = "平均"

// measureChart 把同一组对象的全部指标放在一张图中供阅读者选择：同量纲的数值并列为柱，比率叠加为折线、读右侧坐标轴；
// 其他量纲的数值各占一个附加绘图区，默认不显示。时间类目全部用折线。
func measureChart(in conclusionDatasetInput, dims []engine.Column, categories []string, measures []engine.Column) resultChartSpec {
	names := make([]string, len(dims))
	for i, c := range dims {
		names[i] = cmp.Or(c.Label, c.Field)
	}
	kind := chartKind(in, dims...)
	chart := resultChartSpec{Kind: kind, CategoryName: cmp.Or(strings.Join(names, " / "), "范围"), Categories: categories}
	type group struct {
		key    string
		unit   string
		peak   float64
		series []int
	}
	var groups []*group
	var ratios []int
	constant := map[int]bool{}
	for _, c := range measures[max(0, len(measures)-chartMeasureLimit):] {
		name := cmp.Or(c.Label, c.Field)
		series := resultSeries{Field: c.Field, Name: name, Data: make([]any, len(in.Rows)), Kind: kind, Axis: "left"}
		var values []float64
		peak := 0.0
		for i, row := range in.Rows {
			if v, ok := parseMCPRat(row[c.Field]); ok {
				series.Data[i] = chartNumber(v)
				f, _ := v.Float64()
				values = append(values, f)
				peak = max(peak, math.Abs(f))
			}
		}
		series.Unit = seriesUnit(c, values)
		at := len(chart.Series)
		// 各对象目标相同仍是有用的对照，不算作没有差别的指标。
		constant[at] = !referenceName.MatchString(name) && len(in.Rows) > 1 && len(values) == len(in.Rows) && slices.Min(values) == slices.Max(values)
		if chartRatio(name) || series.Unit == "%" {
			series.Kind, series.Axis = "line", "right"
			ratios = append(ratios, at)
		} else {
			key := measureGroup(name, series.Unit)
			i := slices.IndexFunc(groups, func(g *group) bool {
				if g.key != key || g.unit != "" && series.Unit != "" {
					return g.key == key && g.unit == series.Unit
				}
				// 计算得出的指标常没有登记单位（如实际有单位而预算没有），量级接近时仍共用坐标轴；
				// 相差上百倍说明单位不同，或者较小的一方会看不见。
				return peak == 0 || g.peak == 0 || max(peak, g.peak)/min(peak, g.peak) < 100
			})
			if i < 0 {
				groups = append(groups, &group{key: key})
				i = len(groups) - 1
			}
			groups[i].unit = cmp.Or(groups[i].unit, series.Unit)
			groups[i].peak = max(groups[i].peak, peak)
			groups[i].series = append(groups[i].series, at)
		}
		chart.Series = append(chart.Series, series)
	}
	// 金额类放在主图，其次是指标最多的量纲；相同时取靠后的，按规则算出的指标追加在来源字段之后。
	slices.Reverse(groups)
	amount := func(g *group) int {
		if strings.HasPrefix(g.key, amountGroup) {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(groups, func(a, b *group) int {
		return cmp.Or(cmp.Compare(amount(b), amount(a)), cmp.Compare(len(b.series), len(a.series)))
	})
	for panel, g := range groups {
		for _, i := range g.series {
			chart.Series[i].Panel = panel
		}
	}
	choose := func(from []int, limit int) {
		for _, i := range from {
			if limit > 0 && !constant[i] {
				chart.Series[i].Selected = true
				limit--
			}
		}
	}
	if len(groups) > 0 {
		choose(groups[0].series, chartShownMeasures)
	} else if kind == "bar" {
		// 只有比率时没有可叠加的柱形，比率本身画成柱。
		for _, i := range ratios {
			chart.Series[i].Kind, chart.Series[i].Axis = "bar", "left"
		}
	}
	// 比率较多时优先显示完成情况与同比，其余按原顺序。
	slices.SortStableFunc(ratios, func(a, b int) int {
		rank := func(i int) int {
			return slices.IndexFunc([]*regexp.Regexp{completionName, growthName, anyName}, func(r *regexp.Regexp) bool { return r.MatchString(chart.Series[i].Name) })
		}
		return cmp.Compare(rank(a), rank(b))
	})
	choose(ratios, chartShownRatios)
	if len(categories) == 1 || !slices.ContainsFunc(chart.Series, func(s resultSeries) bool { return s.Selected }) {
		for i := range chart.Series {
			chart.Series[i].Selected = true
		}
	}
	// 可选指标不止一个时，标题不列举指标，避免切换后与图形不符。
	subject := "各" + chart.CategoryName
	if len(categories) == 1 {
		subject = categories[0]
	}
	switch {
	case len(chart.Series) == 1:
		chart.Title = subject + "的" + chart.Series[0].Name
	case len(categories) == 1:
		chart.Title = subject + "的主要指标"
	default:
		chart.Title = subject + "的指标对比"
	}
	return chart
}

// splitColumns 把字段分为类目与数值；标识、编码也可作类目，整数时间戳两者都不是。
func splitColumns(in conclusionDatasetInput) (dims, measures []engine.Column) {
	for _, c := range in.Columns {
		switch {
		case epoch(c):
		case identifier(c) || codeColumn.MatchString(c.Label) || codeColumn.MatchString(c.Field) || !measureColumn(in, c):
			dims = append(dims, c)
		case !orderColumn.MatchString(c.Label) && !orderColumn.MatchString(c.Field):
			measures = append(measures, c)
		}
	}
	return dims, measures
}

// singleChart 处理只有一行的结果，如整体合计：列出各指标的数值。
func singleChart(in conclusionDatasetInput) []resultChartSpec {
	if len(in.Rows) != 1 {
		return nil
	}
	dims, measures := splitColumns(in)
	if len(measures) == 0 {
		return nil
	}
	dims = slices.DeleteFunc(dims, func(c engine.Column) bool { return isMCPNull(in.Rows[0][c.Field]) })
	dims = dims[:min(len(dims), chartDimensions)]
	label := make([]string, len(dims))
	for i, c := range dims {
		label[i] = categoryText(in.Rows[0][c.Field])
	}
	return []resultChartSpec{measureChart(in, dims, []string{cmp.Or(strings.Join(label, " / "), "整体")}, measures)}
}

// rowCharts 处理既不能分组也不能计数的明细：逐行绘制，名称重复的行加序号区分。
func rowCharts(in conclusionDatasetInput) []resultChartSpec {
	dims, measures := splitColumns(in)
	if len(in.Rows) < 2 || len(measures) == 0 {
		return nil
	}
	dims = dims[:min(len(dims), chartDimensions)]
	seen := map[string]int{}
	categories := make([]string, len(in.Rows))
	for i, row := range in.Rows {
		parts := make([]string, len(dims))
		for j, c := range dims {
			parts[j] = categoryText(row[c.Field])
		}
		name := cmp.Or(strings.Join(parts, " / "), fmt.Sprintf("第 %d 行", i+1))
		if seen[name]++; seen[name] > 1 {
			name = fmt.Sprintf("%s（%d）", name, seen[name])
		}
		categories[i] = name
	}
	if len(dims) == 0 {
		dims = []engine.Column{{Label: "记录"}}
	}
	chart := measureChart(in, dims, categories, measures)
	// 逐行绘制时类目不是连续的时间，不用折线连接。
	if chart.Kind == "line" {
		chart.Kind = "bar"
		for i := range chart.Series {
			if chart.Series[i].Axis == "left" {
				chart.Series[i].Kind = "bar"
			}
		}
	}
	return []resultChartSpec{chart}
}

// totalChart 是没有任何可比较内容时的画法：只给出记录数。
func totalChart(in conclusionDatasetInput) []resultChartSpec {
	total := max(in.total, len(in.Rows))
	if total == 0 {
		return nil
	}
	return []resultChartSpec{{Kind: "bar", Title: recordTotalTitle, CategoryName: "范围", Categories: []string{"整体"}, Series: []resultSeries{countSeries([]any{total})}}}
}

// recordTotalTitle 是只给出记录数的图形卡片标题，它取完整行数，不受保留行数影响。
const recordTotalTitle = "记录数"

// countSeries 是记录数指标。
func countSeries(data []any) resultSeries {
	return resultSeries{Name: recordTotalTitle, Unit: "条", Kind: "bar", Axis: "left", Selected: true, Data: data}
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

// usefulMeasures 去除没有比较价值的数值：排名序号，以及后面某列换算单位或复制展示的同一指标（如「销售额元」与「销售额万元」）。
// 不同指标恰好成比例时（如各月成本率相同的收入与成本）都保留。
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
	empty := func(vs []*big.Rat) bool {
		return !slices.ContainsFunc(vs, func(v *big.Rat) bool { return v != nil })
	}
	var out []engine.Column
	var kept [][]*big.Rat
	for i := len(measures) - 1; i >= 0; i-- {
		c := measures[i]
		vs := values(c)
		if orderColumn.MatchString(c.Label) || orderColumn.MatchString(c.Field) || empty(vs) {
			continue
		}
		// 占比等于数值除以总计，同样只差固定倍数，但与数值不是重复信息，分别绘制。
		// 各行相同的数值（如统一目标）彼此总是成比例，不据此判断重复。
		ratio := chartRatio(cmp.Or(c.Label, c.Field))
		same := -1
		for j, other := range kept {
			if chartRatio(cmp.Or(out[j].Label, out[j].Field)) == ratio && !constant(vs) && sameMetric(c, out[j]) && proportional(vs, other) {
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

// metricSuffix 匹配指标名称末尾的单位与展示用语，去掉后才是指标本身。
var metricSuffix = regexp.MustCompile(`(?:展示|显示|(?:百万|千万|万|亿|千|百)?(?:元|件|吨|人|个|台|米|克)|[（(][^（）()]*[)）]|_+)+$`)

// sameMetric 判断两列名称指同一指标：去掉单位与展示用语后，一个包含另一个。
func sameMetric(a, b engine.Column) bool {
	x := metricSuffix.ReplaceAllString(simplify(cmp.Or(a.Label, a.Field)), "")
	y := metricSuffix.ReplaceAllString(simplify(cmp.Or(b.Label, b.Field)), "")
	return x != "" && y != "" && (strings.Contains(x, y) || strings.Contains(y, x))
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

// countCharts 处理未分组的明细：选取值较少的字段，按取值统计记录数。只保留了部分行时统计会偏小，不绘制。
func countCharts(in conclusionDatasetInput) []resultChartSpec {
	if in.total > len(in.Rows) {
		return nil
	}
	var out, uniform []resultChartSpec
	for _, c := range in.Columns {
		name := cmp.Or(c.Label, c.Field)
		if !countableDimension(in, c) {
			continue
		}
		counts := map[string]int{}
		for _, row := range in.Rows {
			counts[categoryText(row[c.Field])]++
		}
		categories := make([]string, 0, len(counts))
		for key := range counts {
			categories = append(categories, key)
		}
		slices.SortFunc(categories, naturalCompare)
		series := countSeries(nil)
		for _, key := range categories {
			series.Data = append(series.Data, counts[key])
		}
		series.Kind = chartKind(in, c)
		chart := resultChartSpec{Kind: chartKind(in, c), Title: "各" + name + "的记录数", CategoryName: name, Categories: categories, Series: []resultSeries{series}}
		// 各类目记录数完全相同时没有比较价值，有其他维度可用就不选。
		if slices.ContainsFunc(series.Data, func(v any) bool { return v != series.Data[0] }) {
			out = append(out, chart)
		} else {
			uniform = append(uniform, chart)
		}
	}
	out = append(out, uniform...)
	return out[:min(len(out), chartsPerDataset)]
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
			chart = &resultChartSpec{Kind: "bar", CategoryName: "对象", Series: []resultSeries{{Name: name, Unit: m[2]}}}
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
	// 对象相同的指标合并到一张图，供阅读者选择；分组与坐标轴的规则与其他结果相同。
	var out []resultChartSpec
	for len(order) > 0 {
		categories := byMetric[order[0]].Categories
		merged := conclusionDatasetInput{Rows: make([]body, len(categories))}
		for i := range merged.Rows {
			merged.Rows[i] = body{}
		}
		var rest []string
		for _, key := range order {
			chart := byMetric[key]
			if !slices.Equal(chart.Categories, categories) || len(merged.Columns) == chartMeasureLimit {
				rest = append(rest, key)
				continue
			}
			c := engine.Column{Field: fmt.Sprintf("m%d", len(merged.Columns)+1), Label: chart.Series[0].Name, Unit: chart.Series[0].Unit}
			merged.Columns = append(merged.Columns, c)
			for i, v := range chart.Series[0].Data {
				merged.Rows[i][c.Field] = v
			}
		}
		out = append(out, measureChart(merged, []engine.Column{{Label: "对象"}}, categories, merged.Columns))
		order = rest
	}
	return out
}

// typedResultSchema 是数据或图形卡片接口响应的 OpenAPI 结构。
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
		}, "resultId", "name", "columns", "rows", "total", "page", "pageSize", "totalPages"))
		return schemaObject(fields, "requestId", "executionId", "expiresAt", "title", "datasets")
	}
	fields["notes"] = schemaArray(str)
	fields["charts"] = schemaArray(schemaObject(body{
		"sectionCode": str, "sectionTitle": str, "dataset": str, "title": str, "categoryName": str, "groupName": body{"type": "string", "description": "分组对比的分组维度，没有分组时省略"},
		"mergedDatasets": body{"type": "array", "items": str, "description": "数据相同、已并入本卡片的其他数据集合"},
		"kind":           body{"type": "string", "enum": []string{"bar", "line"}}, "cardType": body{"type": "string", "enum": cardTypeIDs(), "description": "卡片类型：combo 组合图、waterfall 瀑布图、pie 饼图、line 折线图、bar 条形图、column 柱状图、stat 指标卡"}, "categories": schemaArray(str), "truncated": body{"type": "boolean"},
		"note": body{"type": "string", "description": "图形卡片口径或局限的说明"},
		"html": body{"type": "string", "description": "可直接嵌入的完整卡片：含标题、指标选择、图形、数据表与内联样式，不含脚本和外部资源"},
		"series": schemaArray(schemaObject(body{"field": str, "name": str, "group": body{"type": "string", "description": "分组对比时所属的分组；同一指标在各分组中各有一项"}, "unit": str, "kind": body{"type": "string", "enum": []string{"bar", "line"}}, "axis": body{"type": "string", "enum": []string{"left", "right"}},
			"panel": body{"type": "integer", "description": "所在绘图区，0 为主图；量纲不同的指标分在不同绘图区"}, "selected": body{"type": "boolean", "description": "是否默认显示"}, "data": schemaArray(body{"type": []string{"number", "null"}})}, "name", "data")),
	}, "sectionCode", "dataset", "title", "kind", "cardType", "categoryName", "categories", "series", "html"))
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
