package platform

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"

	"rulehub/internal/engine"
)

// 只有一维、完整且可枚举的结果才能直接从算子终表组织默认简报。规则要求自由撰写、特殊
// 结构、复杂样式，或者对象与指标不唯一时，仍走原撰写与逐句复核流程。两条路径共用发布门禁。
type briefSource struct {
	title         string
	table         chainTable
	input         conclusionDatasetInput
	dim           string
	metrics       []briefMeasure
	scope, period string
	periods       []int
	limited       bool
	block         topicConclusionBlock
}

// briefMeasure 的归属为固定的单元、列和有序行。比例、均价、排名不进入通用求和。
type briefMeasure struct {
	col        engine.Column
	name, unit string
	places     int
	values     []*big.Rat
	total      *big.Rat
}

// briefPlan 只登记从原值实际算出的差额与加权值。核对程序不从生成后的文字反向填充台账。
type briefPlan struct {
	sources []briefSource
	ledger  numberLedger
	checked int
}

// 当前按明确的金额字段与计量单位展示，小数位按原规则指定。没有单位信息时保留源值精度。
var monetaryName = regexp.MustCompile("收入|成本|金额|销售额|费用|预算|单价|均价|利润|毛利|货值|支出|余额|价款")
var countName = regexp.MustCompile("笔数|件数|次数|人数|户数|家数|数量|订单量|订单数|销量|记录数")
var customBrief = regexp.MustCompile("撰写|撰寫|解释|解釋|归因|原因|建议|建議|措辞|固定格式|段落|逐条说明|预测|预警|分别说明|文字描述|同比增|环比增|变动率|变化率|占比|百分比|占总|中位数|标准差|置信|保留[一三四五六九十013-9]位")
var twoPlaces = regexp.MustCompile("(?:保留|精确到|小数点后)\\s*[两二2]\\s*位")
var monthKey = regexp.MustCompile("^[0-9]{4}-(?:0[1-9]|1[0-2])$")

// briefNumber 采用有理数按展示精度一次舍入，插入千分位不改变符号、尾零或实际值。
func briefNumber(v *big.Rat, places int) string {
	raw := formatRatValue(v)
	if places >= 0 {
		raw = v.FloatString(places)
	}
	whole, fraction, ok := strings.Cut(raw, ".")
	start := 0
	if strings.HasPrefix(whole, "-") {
		start = 1
	}
	for i := len(whole) - 3; i > start; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	if ok {
		return whole + "." + fraction
	}
	return whole
}

// format 将单位与数值一同用于文字引用。表格用列头标明单位。
func (m briefMeasure) format(n *big.Rat) string {
	return strings.TrimSpace(briefNumber(n, m.places) + " " + m.unit)
}

// briefFields 只选最终表并沿同一来源回看步骤，恢复被拆成数段的分组、过滤和截取元数据。
func briefFields(data []*processedDataset) (*processedDataset, bool) {
	summaries := make([]processedDatasetSummary, len(data))
	byID := map[string]*processedDataset{}
	for i, p := range data {
		summaries[i] = p.summary(0)
		byID[p.ID] = p
	}
	skip := intermediateIDs(summaries)
	var selected *processedDataset
	for _, p := range data {
		if p.SupersededBy != "" || skip[p.ID] {
			continue
		}
		if selected != nil || p.Partial || p.LimitTie != nil || len(p.Rows) < 2 || len(p.Rows) > 24 || len(p.Columns) > 10 {
			return nil, false
		}
		clone := *p
		selected = &clone
	}
	if selected == nil {
		return nil, false
	}
	current := selected
	for depth := 0; byID[current.Input] != nil; depth++ {
		current = byID[current.Input]
		if depth >= len(data) || current.Source != selected.Source || current.LimitTie != nil {
			return nil, false
		}
		selected.Steps = slices.Concat(current.Steps, selected.Steps)
	}
	return selected, true
}

// briefScope 把过滤条件绑定到来源。只有明确等值筛选的单个期间可以参加跨粒度对账。
func (b *briefSource) briefScope() bool {
	filters, groups := 0, 0
	var names []string
	for _, step := range b.table.data.Steps {
		switch step.Op {
		case "aggregate":
			groups++
		case "limit":
			b.limited = true
		case "filter":
			conditions := stepObjects(step.Detail["conditions"])
			if len(conditions) != 1 {
				return false
			}
			for _, f := range conditions {
				if f["op"] != "eq" || f["value"] == nil {
					return false
				}
				filters++
				field, value := fmt.Sprint(f["field"]), fmt.Sprint(f["value"])
				names = append(names, field+" "+value)
				if monthKey.MatchString(value) && timeColumn.MatchString(field) {
					b.period = value
				}
			}
		case "derive", "select", "sort":
		default:
			return false
		}
	}
	if groups > 1 {
		return false
	}
	if filters != 1 || b.limited {
		b.period = ""
	}
	if b.limited {
		names = append(names, "仅统计入选对象")
	}
	b.scope = strings.Join(names, "，")
	return true
}

// buildBriefSource 检查精度、维度、列单位和行的完整性。遇到空值或含混单位时不做排名推断。
func buildBriefSource(job *unitAnalysisJob, data []*processedDataset, in conclusionDatasetInput) (briefSource, bool) {
	b := briefSource{title: job.title, input: in}
	p, ok := briefFields(data)
	if !ok || job.design != "" || len(job.missing) > 0 || in.Partial || len(in.Rows) != len(p.Rows) {
		return b, false
	}
	t, ok := newChainTable(p)
	if !ok || len(t.dimensions) != 1 || len(t.measures) == 0 || len(t.measures) > 6 {
		return b, false
	}
	b.table = t
	b.dim = t.dimensions[0]
	if !b.briefScope() {
		return b, false
	}
	texts := strings.Join(job.unitTexts(), "\n")
	if customBrief.MatchString(texts) {
		return b, false
	}
	for _, rule := range job.style {
		if rule.Enabled {
			return b, false
		}
	}
	if job.optimization != nil {
		for _, card := range job.optimization.StyleCards {
			if !card.Rendered() {
				return b, false
			}
		}
	}
	// 只在明确的日历月份上做跨期比较。普通文本顺序或数值大小都不是时间证据。
	for i, row := range p.Rows {
		label := categoryText(row[b.dim])
		if isMCPNull(row[b.dim]) || strings.TrimSpace(label) == "" || len([]rune(label)) > 80 {
			return b, false
		}
		if timeColumn.MatchString(b.dim) && monthKey.MatchString(label) {
			b.periods = append(b.periods, i)
		}
	}
	if len(b.periods) != len(p.Rows) {
		b.periods = nil
	}
	slices.SortFunc(b.periods, func(i, j int) int { return strings.Compare(b.label(i), b.label(j)) })
	for _, c := range t.measures {
		if t.annotations[c.Field] {
			continue
		}
		name, unit := measureParts(c)
		if name == "" || unit == "%" || nonAdditiveName(name) && strings.Contains(name, "率") {
			return b, false
		}
		if slices.ContainsFunc(b.metrics, func(m briefMeasure) bool { return m.name == name }) {
			return b, false
		}
		if c.Unit != "" && unit != "" && unit != c.Unit {
			return b, false
		}
		if unit == "" && monetaryName.MatchString(name) && !countName.MatchString(name) {
			if strings.Contains(texts, "万元") && !strings.Contains(texts, "换算") {
				unit = "万元"
			} else if strings.Contains(texts, "元") && !strings.Contains(texts, "万元") {
				unit = "元"
			}
		}
		m := briefMeasure{col: c, name: name, unit: unit, places: -1}
		if twoPlaces.MatchString(texts) && !countName.MatchString(name) {
			m.places = 2
		}
		if t.aggregates[c.Field][0] == "sum" && additiveColumn(c.Field, c) {
			m.total = new(big.Rat)
		}
		for _, r := range p.Rows {
			v, valid := parseMCPRat(r[c.Field])
			if !valid {
				return b, false
			}
			if m.total != nil {
				m.total.Add(m.total, v)
			}
			m.values = append(m.values, v)
		}
		b.metrics = append(b.metrics, m)
	}
	if len(b.metrics) == 0 {
		return b, false
	}
	return b, b.buildTable(job)
}

// label 按终态行索引取对象，完全不依赖模型写出的名称或行序。
func (b *briefSource) label(i int) string { return categoryText(b.table.data.Rows[i][b.dim]) }

// buildTable 使用每个终表自身的条件与字段。无法完整表现样式或表述要求时放弃快捷路径。
func (b *briefSource) buildTable(job *unitAnalysisJob) bool {
	p := b.table.data
	block := topicConclusionBlock{Heading: b.title, Layout: "table", markup: markupAll}
	if b.scope != "" {
		block.Heading += "（" + b.scope + "）"
	}
	block.Heading = escapeInlineHTMLText(block.Heading)
	var columns []engine.RelColumn
	var raw [][]any
	cols := map[string]briefMeasure{}
	for _, m := range b.metrics {
		cols[m.col.Field] = m
	}
	for _, c := range p.Columns {
		name := cmp.Or(c.Label, c.Field)
		if m, ok := cols[c.Field]; ok {
			name = m.name
			if m.unit != "" {
				name += "（" + m.unit + "）"
			}
		} else if c.Field != b.dim && !b.table.annotations[c.Field] {
			return false
		}
		columns = append(columns, engine.RelColumn{ID: c.Field, Name: cmp.Or(c.Label, c.Field), Type: c.Type})
		block.Columns = append(block.Columns, escapeInlineHTMLText(name))
	}
	for i, r := range p.Rows {
		var values []any
		var cells []string
		for _, c := range p.Columns {
			v := r[c.Field]
			values = append(values, v)
			text := detailCell(v)
			if m, ok := cols[c.Field]; ok {
				text = briefNumber(m.values[i], m.places)
			}
			cells = append(cells, cmp.Or(text, "—"))
		}
		raw = append(raw, values)
		block.Rows = append(block.Rows, cells)
	}
	opt := engine.RuleOptimization{}
	if job.optimization != nil {
		opt = *job.optimization
	}
	sets := renderSetsFor(opt, "")
	for _, card := range statementBadgeCards(opt) {
		sets = append(sets, renderRuleSet{Rules: card.Renders})
	}
	block.Rows = renderDetailRows(columns, block.Rows, raw, sets)
	one := &topicConclusionReport{Sections: []topicConclusionBlock{block}}
	if conditionalBadgeIssue(one, &opt, nil) != "" || len(checkConclusionRenders(one, renderSetsFor(opt, ""), nil)) > 0 {
		return false
	}
	b.block = block
	return true
}

// extremes 先按精确值找全并列集合，再通过独立的声明求值器按主键逐一验算名次。
// 两个原值舍入后无法区分时不以显示精度宣称唯一名次。
func (p *briefPlan) extremes(h *ruleConfigMCPHandler, b *briefSource, m briefMeasure, order string) (string, bool) {
	best := m.values[0]
	for _, v := range m.values {
		if order == "desc" && v.Cmp(best) > 0 || order == "asc" && v.Cmp(best) < 0 {
			best = v
		}
	}
	var names []string
	for i, v := range m.values {
		if v.Cmp(best) != 0 {
			if m.format(v) == m.format(best) {
				return "", false
			}
			continue
		}
		c := conclusionClaim{Dataset: b.input.ID, Kind: claimRank, Measure: m.col.Field, Subject: body{b.dim: b.input.Rows[i][b.dim]}, Order: order, Position: 1}
		verdict, err := h.evaluateRank(c)
		if err != nil || !verdict.OK {
			return "", false
		}
		names = append(names, b.label(i))
		p.checked++
	}
	who := strings.Join(names, "、")
	if len(names) == len(b.input.Rows) {
		return "各项均为 " + m.format(best), true
	}
	rank := map[string]string{"desc": "最高", "asc": "最低"}[order]
	if len(names) > 1 {
		rank = "并列" + rank
	}
	return who + rank + "（" + m.format(best) + "）", true
}

// changes 严格按日历顺序比较相邻观测。只写真实两期的差额，不假定缺失月份，也不把横截面称为趋势。
func (p *briefPlan) changes(b *briefSource, m briefMeasure) string {
	var parts []string
	for j, i := range b.periods {
		if j == 0 {
			continue
		}
		base := b.periods[j-1]
		delta := new(big.Rat).Sub(m.values[i], m.values[base])
		action := "持平"
		if delta.Sign() != 0 {
			action = map[bool]string{true: "增加 ", false: "减少 "}[delta.Sign() > 0]
			amount := new(big.Rat).Abs(delta)
			p.ledger.add(amount, ledgerCompute, b.title+" "+m.name+" "+b.label(i)+" 与 "+b.label(base)+" 的绝对差额")
			action += m.format(amount)
		}
		parts = append(parts, b.label(i)+" 比 "+b.label(base)+" "+action)
		p.checked++
	}
	return strings.Join(parts, "，")
}

// connections 仅对齐同一月份、同一指标、同一明确单位的完整金额。相等不意味着范围可互换。
// 只取一种分组对另一种分组的交叉核验，绝不累加同一业务值的两个视图。
func (p *briefPlan) connections() []string {
	var lines []string
	for i, a := range p.sources {
		if a.period == "" || len(a.periods) > 0 || a.limited {
			continue
		}
		for j, b := range p.sources {
			if i == j || len(b.periods) == 0 || b.limited {
				continue
			}
			for _, at := range b.periods {
				if b.label(at) != a.period {
					continue
				}
				for _, m := range a.metrics {
					if m.total == nil || moneyMagnitude(m.unit) == 0 {
						continue
					}
					for _, n := range b.metrics {
						if m.unit != n.unit || strings.TrimPrefix(m.name, "本期") != n.name {
							continue
						}
						relation := "数值相符"
						if m.total.Cmp(n.values[at]) != 0 {
							relation = "数值不一致，请先核对统计范围"
						}
						lines = append(lines, fmt.Sprintf("%s 的%s，%s按%s汇总为 %s，%s列示为 %s。两处%s，分别保留各自口径。", a.period, n.name, a.title, a.dim, m.format(m.total), b.title, n.format(n.values[at]), relation))
						p.checked++
					}
				}
			}
		}
	}
	return lines
}

// render 按列生成概况、明细、分布与差额，逐个验证数字、样式和来源。未能证明完整性就不返回候选稿。
func (p *briefPlan) render(h *ruleConfigMCPHandler, title string, topic bool) *topicConclusionReport {
	if len(p.sources) == 0 || len(p.sources) > 5 {
		return nil
	}
	started := time.Now()
	var overview, findings, risks, actions []string
	candidate := processedReportCandidate{Title: escapeInlineHTMLText(title)}
	for i := range p.sources {
		b := &p.sources[i]
		var totals []string
		prefix := ""
		if len(p.sources) > 1 {
			prefix = "「" + b.title + "」"
		}
		for _, m := range b.metrics {
			if m.total != nil {
				totals = append(totals, m.name+"合计 "+m.format(m.total))
			} else if avg := overallPriceValue(b.input, m.name); avg != nil {
				p.ledger.add(avg, ledgerCompute, b.title+" "+m.name+" 按总额与总数量计算")
				totals = append(totals, "整体"+m.name+" "+m.format(avg))
			}
			hi, ok := p.extremes(h, b, m, "desc")
			if !ok {
				return nil
			}
			lo, ok := p.extremes(h, b, m, "asc")
			if !ok {
				return nil
			}
			line := prefix + m.name + "以" + b.dim + "比较，" + hi
			if hi != lo {
				line += "，" + lo
			}
			findings = append(findings, line+"。")
			if len(b.periods) > 0 {
				findings = append(findings, prefix+m.name+"，"+p.changes(b, m)+"。")
			}
		}
		rangeText := "按" + b.dim + "列示"
		if b.scope != "" {
			rangeText = b.scope + "，" + rangeText
		}
		if len(totals) > 0 {
			rangeText += "。" + strings.Join(totals, "，")
		}
		overview = append(overview, prefix+rangeText+"。")
		for row := range b.input.Rows {
			candidate.References = append(candidate.References, processedCitation{Dataset: b.input.ID, Row: row + 1})
		}
		m := b.metrics[0]
		if len(b.periods) > 0 {
			risks = append(risks, prefix+"月份之间的差额只覆盖表中所列期间，无法据此确定变化的原因。")
			actions = append(actions, prefix+"按月复核"+m.name+"变动较大的明细，补齐对应业务记录后再判断原因。")
		} else {
			risks = append(risks, prefix+"本表按"+b.dim+"分组，各项名次只适用于所列对象。")
			actions = append(actions, prefix+"按相同统计范围核查"+m.name+"的构成，结合"+b.dim+"明细评估差异。")
		}
	}
	add := func(heading string, lines []string) {
		if len(lines) == 0 {
			return
		}
		clean := make([]string, len(lines))
		for i, line := range lines {
			clean[i] = escapeInlineHTMLText(line)
		}
		candidate.Sections = append(candidate.Sections, topicConclusionBlock{Heading: heading, Layout: "bullets", Items: clean})
	}
	add(map[bool]string{true: "总体判断", false: "经营概况"}[topic], overview)
	for _, b := range p.sources {
		candidate.Sections = append(candidate.Sections, b.block)
	}
	add("关键发现", findings)
	if topic {
		links := p.connections()
		if len(links) == 0 && len(p.sources) > 1 {
			links = []string{"各单元分别展示，缺少可直接对齐的完整期间、指标或计量单位，不合并计算。"}
		}
		add("关联与对比", links)
	}
	add("风险与关注点", risks)
	add("建议", actions)
	if len(candidate.Sections) > 10 || len(findings) > 24 || conclusionTableIssue(candidate.Sections) != "" {
		return nil
	}
	report, err := candidate.finish(h.groundingInputs())
	if err != nil || report == nil || len(report.Sections) != len(candidate.Sections) || len(report.Evidence) != len(candidate.References) {
		return nil
	}
	if len(interpretationIssues(report, h.job.inputs, h.job.statedText()...)) != 0 {
		return nil
	}
	check := h.checkNumbersWithEvidence(report, numberCheckEnforce, p.ledger.entries)
	if check.Status != numberCheckPassed || len(check.Unclear) > 0 {
		slog.Info("brief numerical verification failed", "unmatched", len(check.Unmatched), "unclear", len(check.Unclear), "misattributed", len(check.Misattributed))
		return nil
	}
	report.NumberCheck = check
	report.ClaimCheck = &claimCheckReport{Status: claimsPassed, Checked: p.checked, Millis: time.Since(started).Milliseconds()}
	return report
}

// boundUnitBrief 保留全部链路和加工核验记录，只在新内容通过同一套业务声明、样式、范围检查后采用。
func (h *ruleConfigMCPHandler) boundUnitBrief(ctx context.Context, original *topicConclusionReport) *topicConclusionReport {
	if h.job.design != "" || !h.job.orchestrating || original.Verification == nil || len(original.Verification.Failures) > 0 {
		return nil
	}
	h.mu.Lock()
	data := slices.Clone(h.processed)
	h.mu.Unlock()
	selected, ok := briefFields(data)
	if !ok {
		return nil
	}
	b, ok := buildBriefSource(h.job, data, selected.asInput())
	if !ok {
		return nil
	}
	brief := &briefPlan{sources: []briefSource{b}}
	report := brief.render(h, h.job.title, false)
	if report == nil || h.limitedOutputProblem(report) != "" || moneyUnitFeedback(report, h.job.unitTexts()) != "" {
		return nil
	}
	opt := h.ruleOptimization()
	if conditionalBadgeIssue(report, &opt, h.renderAliases()) != "" || len(checkConclusionRenders(report, renderSetsFor(opt, ""), h.renderAliases())) > 0 {
		return nil
	}
	results, failures, warnings := checkConclusionStatements(h.scopedCardRefs(), h.statementScope(), report)
	if len(failures) > 0 {
		return nil
	}
	verification := h.runVerification()
	verification.addStatementResults(results, failures, warnings)
	verification.GateRejections = original.Verification.GateRejections
	if len(verification.Failures) > 0 {
		return nil
	}
	report.Verification = &verification
	report.ProcessedDatasets, report.ChainInputs, report.ChainOperators = original.ProcessedDatasets, original.ChainInputs, original.ChainOperators
	report.ChainKeys = original.ChainKeys
	report.Recompute, report.ChainRecompute, report.Unverified = original.Recompute, original.ChainRecompute, original.Unverified
	if original.NumberCheck != nil {
		report.NumberCheck.Rejections = original.NumberCheck.Rejections
	}
	_ = rulePreviewStep(ctx, "validating", "verifyText", fmt.Sprintf("已逐行核对 %d 条结果及 %d 项比较。", len(b.input.Rows), brief.checked))
	slog.InfoContext(ctx, "bound unit brief", "title", h.job.title, "comparisons", brief.checked)
	return report
}

// boundTopicBrief 只在所有单元已重放成功、均无自定义设计且每个单元恰有一张完整终表时使用。
// 每张表独立绑定本单元，保留章节与证据编号，避免多个单元的 d1 或同名字段互相覆盖。
func (h *analysisTopicMCPHandler) boundTopicBrief(ctx context.Context) *topicConclusionReport {
	if h.topicDesign != "" || h.data == nil || len(h.units) != len(h.data.job.inputs) {
		return nil
	}
	p := &briefPlan{}
	for i, u := range h.units {
		in := h.data.job.inputs[i]
		if u.material == nil || u.analysis != nil || u.Report == nil || u.Status != unitStatusComplete || len(u.Failures) > 0 || len(u.Report.Unverified) > 0 || h.owners[in.ID] != fmt.Sprintf("u%d", i+1) {
			return nil
		}
		b, ok := buildBriefSource(u.material, u.material.replayed, in)
		if !ok {
			return nil
		}
		p.sources = append(p.sources, b)
	}
	report := p.render(h.data, h.title, true)
	if report == nil || h.topicBadgeIssue(report) != "" || moneyUnitFeedback(report, h.amountTexts()) != "" {
		return nil
	}
	report.Method = "unit-conclusions"
	report.Evidence = nil
	for _, u := range h.units {
		report.Evidence = append(report.Evidence, u.Report.Evidence...)
	}
	_ = rulePreviewStep(ctx, "validating", "verifyText", fmt.Sprintf("已核对 %d 个单元的终表及 %d 项比较。", len(h.units), p.checked))
	slog.InfoContext(ctx, "bound topic brief", "title", h.title, "units", len(h.units), "comparisons", p.checked)
	return report
}

// briefOffer 只描述当前任务刚通过加工核验的结果。编号仅用于绑定，终稿不能从请求正文或历史缓存取得。
func (h *ruleConfigMCPHandler) briefOffer() body {
	h.mu.Lock()
	data := slices.Clone(h.processed)
	waived := len(h.waivers) != 0
	h.mu.Unlock()
	selected, ok := briefFields(data)
	if !ok || waived {
		return nil
	}
	b, ok := buildBriefSource(h.job, data, selected.asInput())
	if !ok {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(data) != len(h.processed) || selected.SupersededBy != "" {
		return nil
	}
	h.offered = selected.ID
	return body{"columns": b.block.Columns, "rows": len(b.block.Rows), "scope": b.scope,
		"submit": body{"title": h.job.title, "sections": []any{}, "references": []any{}, "verifiedResult": selected.ID}}
}

// submitBrief 只接受已核验的本次终表。签收前重新查活动标识、权限内数据、规则与上下文，
// 用真实行生成结论和引用，保留独立重算。客户端提供的任意正文和引用均不参与这条路径。
func (h *ruleConfigMCPHandler) submitBrief(ctx context.Context, id string) mcpToolResult {
	reject := func() mcpToolResult {
		return mcpToolError(body{"accepted": false, "feedback": "这份结果不能直接引用（加工结果已更新，或规则需要自行撰写）。请去掉 verifiedResult，填写完整的 title 与 sections 后重新提交；已算出的数字可以直接使用，不必重新加工。"})
	}
	if !h.job.orchestrating || h.stage != unitStageSingle || h.job.design != "" || h.recomputeMode != "" && h.recomputeMode != recomputeOff {
		return reject()
	}
	h.mu.Lock()
	allowed := id == h.offered && h.offered != "" && len(h.waivers) == 0
	h.mu.Unlock()
	if !allowed {
		return reject()
	}
	v := h.runVerification()
	if v.Status != verificationPassed {
		return reject()
	}
	original := &topicConclusionReport{Verification: &v, ProcessedDatasets: h.processedSummaries(), ChainInputs: h.chainInputs(), ChainKeys: h.chainKeys(), ChainOperators: h.usedScripts()}
	if unsupportedCalculation(h.job.optimization, original) != "" {
		return reject()
	}
	report := h.boundUnitBrief(ctx, original)
	if report == nil || applyDesignRule(report, h.job.design, 0, false) != "" {
		return reject()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.offered != id || h.accepted != nil {
		return reject()
	}
	report.bound = true
	report.Verification.GateRejections = h.gateRejections
	report.NumberCheck.Rejections = h.numberRejections
	h.accepted = report
	slog.InfoContext(ctx, "verified brief accepted", "title", h.job.title)
	return mcpToolOK(body{"accepted": true, "conclusion": body{"title": report.Title, "sections": report.Sections, "evidence": report.Evidence}})
}
