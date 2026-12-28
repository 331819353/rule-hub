package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// 输出计划：主智能体在编排（主题预览）时读一次设计思路，列明要交付哪些结论板块、数据集合与图形卡片。
// 平台逐项核对后保存，发布时冻结在发行版中；之后结论按计划撰写，数据与图形卡片直接按计划执行，不再调用模型。
// 计划只含结构与设计思路摘录，不含业务数据。没有计划时（旧发行版、未启用智能体、规划失败）沿用原有的判断方式。

const (
	// mcpOutputPlanPath / mcpOutputPlanDomain 是输出计划技能的 MCP 入口与会话域。
	mcpOutputPlanPath   = "/internal/v1/mcp/output-plan"
	mcpOutputPlanDomain = "output-plan"
	// outputPlanFormat 随计划的含义变化而更新，使旧计划不再命中。
	outputPlanFormat = "output-plan/v2"
	// outputPlanBudget 是单次规划的时限，outputPlanWait 是含重试在内的总时限，超过后本次不使用计划。
	outputPlanBudget = 40 * time.Second
	outputPlanWait   = 60 * time.Second
	// outputPlanRetryAfter 是规划失败后，同一内容再次尝试前的间隔，避免每次预览都等待。
	outputPlanRetryAfter = time.Minute
	// maxPlannedSections 是一份计划最多的结论板块数，focusLimit 是板块要点的字数上限。
	maxPlannedSections = 12
	focusLimit         = 200
)

// outputPlan 是核对通过的计划，各项以章节编号与数据集合名称指明对象，在同一组单元版本与链路上固定。
type outputPlan struct {
	Format   string           `json:"format"`
	Sections []plannedSection `json:"sections,omitempty"`
	Charts   []plannedChart   `json:"charts,omitempty"`
	Data     []plannedData    `json:"data,omitempty"`
	Unmet    []plannedGap     `json:"unmet,omitempty"`
	// Partial 表示规划时有最终结果没有数据，缺少对应的卡片：板块与数据安排照常使用，图形改按设计思路文字判断，
	// 之后有完整数据时重新规划并替换。
	Partial bool `json:"partial,omitempty"`
}

// plannedSection 是一个结论板块：Focus 说明要回答什么，Units 是依据的单元（章节编号）。
type plannedSection struct {
	Heading string   `json:"heading"`
	Focus   string   `json:"focus"`
	Units   []string `json:"units"`
	Basis   string   `json:"basis,omitempty"`
}

// plannedChart 是对一张图形卡片的要求。Avoid 表示设计思路写明不要使用 Type；Metrics 是默认显示的指标。
type plannedChart struct {
	Section  string `json:"sectionCode"`
	Dataset  string `json:"dataset"`
	Category string `json:"category,omitempty"`
	// Title 区分同一份数据按设计绘制的多张图，没有设计的图为空。
	Title   string   `json:"title,omitempty"`
	Type    string   `json:"type"`
	Avoid   bool     `json:"avoid,omitempty"`
	Metrics []string `json:"metrics,omitempty"`
	Basis   string   `json:"basis"`
}

// plannedData 是设计思路点名要求的数据集合。
type plannedData struct {
	Section string `json:"sectionCode"`
	Dataset string `json:"dataset"`
	Basis   string `json:"basis"`
}

// plannedGap 是设计思路要求、但现有加工结果无法满足的内容。Output 为 conclusion、data 或 chart。
type plannedGap struct {
	Output string `json:"output"`
	Basis  string `json:"basis"`
	Reason string `json:"reason"`
}

// outputPlanDraft 是智能体提交的计划，以本次上下文中的编号（u1、r1、c1）指明对象。
type outputPlanDraft struct {
	Sections []plannedSection `json:"sections"`
	Charts   []struct {
		Chart   string   `json:"chart"`
		Type    string   `json:"type"`
		Avoid   bool     `json:"avoid"`
		Metrics []string `json:"metrics"`
		Basis   string   `json:"basis"`
	} `json:"charts"`
	Data []struct {
		Result string `json:"result"`
		Basis  string `json:"basis"`
	} `json:"data"`
	Unmet []plannedGap `json:"unmet"`
}

// outputCatalog 是规划可用的材料：单元、加工后的数据集合与可绘制的卡片，只有名称与字段，没有取值。
type outputCatalog struct {
	design  string
	units   []topicUnitConclusion
	results []resultDataset
	charts  []resultChartSpec
	// partial 表示有最终结果本次没有数据，因此缺少它们的卡片。
	partial bool
}

// newOutputCatalog 整理规划材料。单元没有加工结果或没有任何最终结果时返回假，不能规划；
// 最终结果只是本次没有数据时仍可规划，由 partial 标明图形安排不完整。
func newOutputCatalog(design string, units []topicUnitConclusion, names chartNames) (outputCatalog, bool) {
	out := outputCatalog{design: design}
	for _, unit := range units {
		if unit.material == nil {
			return out, false
		}
		for _, in := range unit.material.inputs {
			if !in.intermediate && len(in.Rows) == 0 {
				out.partial = true
			}
		}
		out.units = append(out.units, topicUnitConclusion{SectionCode: unit.SectionCode, Unit: unit.Unit, design: unit.design, designed: slices.ContainsFunc(unit.material.inputs, func(in conclusionDatasetInput) bool { return in.output != nil })})
	}
	for _, ds := range resultDatasets(units, names, 0, 0) {
		if !ds.Intermediate {
			out.results = append(out.results, ds)
		}
	}
	out.charts, _ = candidateCharts(units, names, "", nil)
	return out, len(out.results) > 0
}

// designFor 返回可作为某个单元卡片依据的设计思路：主题与该单元。
func (c outputCatalog) designFor(section string) string {
	text := c.design
	for _, unit := range c.units {
		if unit.SectionCode == section {
			text += "\n" + unit.design
		}
	}
	return text
}

// allDesigns 是主题与全部单元的设计思路。
func (c outputCatalog) allDesigns() string {
	text := c.design
	for _, unit := range c.units {
		text += "\n" + unit.design
	}
	return text
}

// unitID 返回章节在本次上下文中的编号。
func (c outputCatalog) unitID(section string) string {
	return fmt.Sprintf("u%d", slices.IndexFunc(c.units, func(u topicUnitConclusion) bool { return u.SectionCode == section })+1)
}

// request 是 get_output_request 返回的内容。
func (c outputCatalog) request() body {
	units, results, charts := []body{}, []body{}, []body{}
	for i, unit := range c.units {
		units = append(units, body{"id": fmt.Sprintf("u%d", i+1), "title": unit.Unit, "design": unit.design})
	}
	for i, ds := range c.results {
		columns := make([]string, len(ds.Columns))
		for n, column := range ds.Columns {
			columns[n] = column.Name
		}
		results = append(results, body{"id": fmt.Sprintf("r%d", i+1), "unit": c.unitID(ds.SectionCode), "name": ds.Name, "columns": columns})
	}
	for i, chart := range c.charts {
		charts = append(charts, body{"id": fmt.Sprintf("c%d", i+1), "unit": c.unitID(chart.SectionCode), "dataset": chart.Dataset, "category": chart.CategoryName,
			"group": chart.GroupName, "metrics": chart.metricNames(), "defaultType": chart.CardType, "title": chart.Title, "spare": chart.spare})
	}
	types := []body{}
	for _, t := range cardTypes {
		types = append(types, body{"id": t.ID, "name": t.Name})
	}
	requirement, _, _ := designStructureRequirement(c.design)
	out := body{"topicDesign": c.design, "structureRequirement": requirement, "units": units, "results": results, "charts": charts, "chartTypes": types}
	// 单元很多时省去结果的列名，保留名称、卡片与指标；规划只需要以编号指明对象。
	if encodedSize(out) > topicContextInlineBudget {
		for _, item := range results {
			delete(item, "columns")
		}
	}
	return out
}

// metricNames 返回图中不重复的指标名称；分组对比时同一指标在各分组中各有一项。
func (c resultChartSpec) metricNames() []string {
	var out []string
	for _, s := range c.Series {
		if !slices.Contains(out, s.Name) {
			out = append(out, s.Name)
		}
	}
	return out
}

// quotes 判断 basis 是否逐字出自 design，忽略空白与标点。
func quotes(design, basis string) bool {
	key := designKey(basis)
	return utf8.RuneCountInString(key) >= 2 && strings.Contains(designKey(design), key)
}

// overlaps 判断两段摘录是否指向同一处要求。
func overlaps(a, b string) bool {
	a, b = designKey(a), designKey(b)
	return a != "" && b != "" && (strings.Contains(a, b) || strings.Contains(b, a))
}

// indexOf 把上下文编号（如 r2）换成下标，无效时为 -1。
func indexOf(prefix, id string, count int) int {
	for i := range count {
		if id == fmt.Sprintf("%s%d", prefix, i+1) {
			return i
		}
	}
	return -1
}

// resolve 核对提交并换成固定的名称。problems 逐项列出问题，非空时计划不能采用。
func (c outputCatalog) resolve(draft outputPlanDraft) (outputPlan, []string) {
	plan := outputPlan{Format: outputPlanFormat, Partial: c.partial}
	var problems []string
	fail := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	if strings.TrimSpace(c.design) == "" {
		if len(draft.Sections) > 0 {
			fail("主题没有设计思路，sections 须为空数组")
		}
	} else {
		c.resolveSections(&plan, draft.Sections, fail)
	}

	for i, item := range draft.Charts {
		name := fmt.Sprintf("charts 第 %d 项", i+1)
		at := indexOf("c", item.Chart, len(c.charts))
		if at < 0 {
			fail("%s的 chart「%s」不存在", name, item.Chart)
			continue
		}
		chart := c.charts[at]
		if !slices.Contains(cardTypeIDs(), item.Type) {
			fail("%s的 type「%s」不在 chartTypes 中", name, item.Type)
		}
		for _, metric := range item.Metrics {
			if !slices.Contains(chart.metricNames(), metric) {
				fail("%s的指标「%s」不在 %s 的 metrics 中", name, metric, item.Chart)
			}
		}
		if !quotes(c.designFor(chart.SectionCode), item.Basis) {
			fail("%s的 basis 不是主题或该单元设计思路的原文", name)
		}
		planned := plannedChart{Section: chart.SectionCode, Dataset: chart.Dataset, Category: chart.CategoryName, Title: chart.useTitle(), Type: item.Type, Avoid: item.Avoid, Metrics: item.Metrics, Basis: item.Basis}
		if !item.Avoid && slices.ContainsFunc(plan.Charts, func(p plannedChart) bool {
			return !p.Avoid && p.Section == planned.Section && p.Dataset == planned.Dataset && p.Category == planned.Category && p.Title == planned.Title
		}) {
			fail("%s重复指定了 %s 的类型，每张图只能指定一种；主题的要求优先于单元", name, item.Chart)
		}
		plan.Charts = append(plan.Charts, planned)
	}

	for i, item := range draft.Data {
		at := indexOf("r", item.Result, len(c.results))
		if at < 0 {
			fail("data 第 %d 项的 result「%s」不存在", i+1, item.Result)
			continue
		}
		if !quotes(c.allDesigns(), item.Basis) {
			fail("data 第 %d 项的 basis 不是设计思路的原文", i+1)
		}
		plan.Data = append(plan.Data, plannedData{Section: c.results[at].SectionCode, Dataset: c.results[at].Name, Basis: item.Basis})
	}

	for i, gap := range draft.Unmet {
		if !slices.Contains(resultTypes, gap.Output) || strings.TrimSpace(gap.Reason) == "" || !quotes(c.allDesigns(), gap.Basis) {
			fail("unmet 第 %d 项须写明 output（%s）、reason，且 basis 为设计思路原文", i+1, strings.Join(resultTypes, "、"))
		}
		gap.Reason = truncateRunes(gap.Reason, focusLimit)
		plan.Unmet = append(plan.Unmet, gap)
	}

	problems = append(problems, c.enforceRequests(&plan)...)
	return plan, problems
}

// enforceRequests 核对能从文字中直接认出的图形要求。指定的类型一项都不能漏：或者安排到卡片，或者说明为什么无法满足。
// 写明不要的类型总能做到，由平台直接写入适用的卡片，不依赖智能体；与之冲突的安排退回修正。
func (c outputCatalog) enforceRequests(plan *outputPlan) []string {
	var problems []string
	fail := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	// matches 判断摘录是否对应一项已认出的要求；kind 为空时不限类型。
	var requests []cardRequest
	matches := func(basis, kind string, deny bool) bool {
		return slices.ContainsFunc(requests, func(r cardRequest) bool {
			return r.deny == deny && (kind == "" || r.kind == kind) && overlaps(basis, r.text)
		})
	}
	topicRequests := cardRequests(c.design)
	requests = slices.Clone(topicRequests)
	for _, unit := range c.units {
		requests = append(requests, cardRequests(unit.design)...)
	}
	for _, item := range plan.Charts {
		if !item.Avoid && matches(item.Basis, "", true) && !matches(item.Basis, "", false) {
			fail("「%s」是不要使用的类型，不能作为指定 %s 的依据", truncateRunes(item.Basis, 60), item.Type)
		}
	}
	for _, gap := range plan.Unmet {
		if gap.Output == resultChart && matches(gap.Basis, "", true) && !matches(gap.Basis, "", false) {
			fail("「%s」由平台直接执行，请从 unmet 中删去", truncateRunes(gap.Basis, 60))
		}
	}

	seen := map[string]bool{}
	missing := func(design string) {
		for _, request := range cardRequests(design) {
			if text := designKey(request.text); !request.deny && !seen[text] && !plan.covers(request) {
				seen[text] = true
				fail("没有安排图形要求「%s」：请写入 charts，现有卡片都不对应时写入 unmet", truncateRunes(request.text, 60))
			}
		}
	}
	// deny 把一段设计思路中不要的类型写入 scope 内适用的卡片。主题的要求优先于单元，主题内点名指定的优先于笼统的排除。
	deny := func(design string, scope []int, topic bool) {
		for _, request := range cardRequests(design) {
			if !request.deny {
				continue
			}
			targets := requestTargets(c.charts, scope, request)
			if len(targets) == 0 {
				targets = scope
			}
			for _, at := range targets {
				chart, listed := c.charts[at], false
				for _, item := range plan.Charts {
					if item.Section != chart.SectionCode || item.Dataset != chart.Dataset || item.Category != chart.CategoryName || item.Title != chart.useTitle() || item.Type != request.kind {
						continue
					}
					if item.Avoid {
						listed = true
						continue
					}
					allowed := quotes(c.design, item.Basis)
					if topic {
						allowed = slices.ContainsFunc(topicRequests, func(r cardRequest) bool { return !r.deny && r.kind == item.Type && overlaps(item.Basis, r.text) })
					}
					if !allowed {
						fail("c%d 不能使用 %s：设计思路写明「%s」", at+1, request.kind, truncateRunes(request.text, 60))
					}
				}
				if !listed {
					plan.Charts = append(plan.Charts, plannedChart{Section: chart.SectionCode, Dataset: chart.Dataset, Category: chart.CategoryName, Title: chart.useTitle(), Type: request.kind, Avoid: true, Basis: request.text})
				}
			}
		}
	}
	var all []int
	bySection := map[string][]int{}
	for i, chart := range c.charts {
		all = append(all, i)
		bySection[chart.SectionCode] = append(bySection[chart.SectionCode], i)
	}
	missing(c.design)
	deny(c.design, all, true)
	for _, unit := range c.units {
		// 有加工设计的单元已在编排时逐项落实图形要求，或写明为什么做不到。
		if !unit.designed {
			missing(unit.design)
		}
		deny(unit.design, bySection[unit.SectionCode], false)
	}
	return problems
}

// resolveSections 核对结论板块：与提交结论时使用同一套设计思路约束，因此按计划撰写不会再因板块不符被退回。
func (c outputCatalog) resolveSections(plan *outputPlan, sections []plannedSection, fail func(string, ...any)) {
	if len(sections) == 0 || len(sections) > maxPlannedSections {
		fail("sections 须有 1 至 %d 个板块", maxPlannedSections)
		return
	}
	rule := designRuleOf(c.design)
	covered := map[string]bool{}
	blocks := make([]topicConclusionBlock, len(sections))
	for i, section := range sections {
		blocks[i] = topicConclusionBlock{Heading: section.Heading, DesignBasis: section.Basis}
		name := sectionName(section.Heading, i)
		if isLayoutHeading(section.Heading) && len(rule.Titles) == 0 {
			fail("%s的标题只说明版式，请留空或改为业务标题", name)
		}
		if focus := strings.TrimSpace(section.Focus); focus == "" || utf8.RuneCountInString(focus) > focusLimit {
			fail("%s的 focus 须为 1 至 %d 字", name, focusLimit)
		}
		if section.Basis != "" && !quotes(c.design, section.Basis) {
			fail("%s的 basis 不是主题设计思路的原文", name)
		}
		planned := plannedSection{Heading: section.Heading, Focus: section.Focus, Basis: section.Basis}
		for _, id := range section.Units {
			at := indexOf("u", id, len(c.units))
			if at < 0 {
				fail("%s的单元「%s」不存在", name, id)
				continue
			}
			covered[id] = true
			planned.Units = append(planned.Units, c.units[at].SectionCode)
		}
		plan.Sections = append(plan.Sections, planned)
	}
	split := c.orderedParts(rule)
	for _, part := range split {
		// 每一段须有只引用它的板块；合并引用整句的不算。
		if !slices.ContainsFunc(sections, func(s plannedSection) bool {
			return overlaps(s.Basis, part) && !slices.ContainsFunc(split, func(o string) bool { return o != part && overlaps(s.Basis, o) })
		}) {
			fail("「%s」须单独成为一个板块，basis 只摘录这一段，不要与前后的要求合并", part)
		}
	}
	if problems := rule.problems(c.design, blocks); rule.Cited && len(problems) > 0 {
		// 提交结论时的反馈会建议并入其他板块；规划时应当拆分摘录，否则作者分开写的要求会被合并。
		fail("每个板块的 basis 须逐字摘录设计思路中各自的一段，不能重复或互相包含。一句话有多项要求时按逗号拆开，例如「先看甲，再看乙」分别摘录「先看甲」与「再看乙」；不要因此合并板块，设计思路没有要求的板块才删去")
	} else {
		for _, problem := range problems {
			fail("%s", problem)
		}
	}
	for i, unit := range c.units {
		if id := fmt.Sprintf("u%d", i+1); !covered[id] && c.needsSection(rule, unit.Unit) {
			fail("没有板块使用单元「%s」（%s）：设计思路的每项内容都要有对应的板块", unit.Unit, id)
		}
	}
}

// orderedStep 匹配「先…，再…，最后…」中每一步的开头。
var orderedStep = regexp.MustCompile(`(?:^|[，,])\s*(?:首先|先|其次|再|然后|然後|接着|接著|最后|最後)`)

// orderedParts 找出设计思路中按先后写明、并且分别点名不同单元的各段要求，它们须各成一个板块。
// 「先按金额排序，再列出前十」没有点名不同的单元，说明的是同一块内容，不拆分。限定了标题或数量时以限定为准。
func (c outputCatalog) orderedParts(rule designRule) []string {
	if len(rule.Titles) > 0 || rule.Count > 0 {
		return nil
	}
	var out []string
	for _, sentence := range designSentence.Split(c.design, -1) {
		sentence = strings.TrimSpace(sentence)
		if _, at, _ := findCardType(sentence); at >= 0 {
			continue
		}
		steps := orderedStep.FindAllStringIndex(sentence, -1)
		var parts []string
		named := map[string]bool{}
		for i, step := range steps {
			end := len(sentence)
			if i+1 < len(steps) {
				end = steps[i+1][0]
			}
			part := strings.TrimSpace(strings.TrimLeft(sentence[step[0]:end], "，, "))
			for _, unit := range c.units {
				if unit.Unit != "" && strings.Contains(part, unit.Unit) && !named[unit.Unit] {
					named[unit.Unit] = true
					parts = append(parts, part)
					break
				}
			}
		}
		if len(parts) > 1 {
			out = append(out, parts...)
		}
	}
	return out
}

// needsSection 判断主题结论是否必须用到一个单元。作者限定了标题、数量或范围时，只要求用到点名的单元；
// 否则主题引用的单元都要用到。「先…再…」只说明顺序，不是限定范围；对图形的要求不影响结论的范围。
func (c outputCatalog) needsSection(rule designRule, unit string) bool {
	limited := len(rule.Titles) > 0 || rule.Count > 0
	for _, sentence := range designSentence.Split(c.design, -1) {
		if _, at, _ := findCardType(sentence); at >= 0 {
			continue
		}
		if at := strings.Index(sentence, unit); at >= 0 && unit != "" && !deniedPhrase.MatchString(sentence[:at]) {
			return true
		}
		limited = limited || limitingWords.MatchString(sentence)
	}
	return !limited
}

// covers 判断一项指定类型的要求已写入计划。
func (p outputPlan) covers(request cardRequest) bool {
	return slices.ContainsFunc(p.Charts, func(c plannedChart) bool {
		return c.Type == request.kind && !c.Avoid && overlaps(c.Basis, request.text)
	}) || slices.ContainsFunc(p.Unmet, func(g plannedGap) bool { return g.Output == resultChart && overlaps(g.Basis, request.text) })
}

// outputPlanHandler 为一次规划提供读取材料与提交两个工具，问题逐条退回修正。
type outputPlanHandler struct {
	catalog outputCatalog
	result  chan outputPlan
	plan    *outputPlan
}

// newOutputPlanHandler 建立处理器；result 只接收第一份通过核对的计划。
func newOutputPlanHandler(catalog outputCatalog) *outputPlanHandler {
	return &outputPlanHandler{catalog: catalog, result: make(chan outputPlan, 1)}
}

// accepted 返回通过核对的计划，尚未提交时为 nil。只由发起规划的协程调用。
func (h *outputPlanHandler) accepted() *outputPlan {
	if h.plan == nil {
		select {
		case plan := <-h.result:
			h.plan = &plan
		default:
		}
	}
	return h.plan
}

// tools 列出规划域的工具。
func (h *outputPlanHandler) tools() []mcpToolDefinition {
	text := func(description string) body { return body{"type": "string", "description": description} }
	list := func(description string, required []string, properties body) body {
		return body{"type": "array", "description": description, "items": body{"type": "object", "properties": properties, "required": required}}
	}
	basis := text("设计思路原文，逐字摘录")
	return []mcpToolDefinition{
		{
			Name: "get_output_request",
			Description: "读取规划材料：topicDesign（主题设计思路）、structureRequirement（板块约束）、units（单元与其设计思路）、results（加工后的数据集合与字段）、" +
				"charts（可绘制的卡片、指标与默认类型）、chartTypes（可选的图形类型）。",
			InputSchema: body{"type": "object", "properties": body{}, "additionalProperties": false},
		},
		{
			Name:        "submit_output_plan",
			Description: "一次性提交完整的输出计划。平台核对编号、指标、原文摘录与板块约束，未通过时按反馈修正后重新提交全部内容。",
			InputSchema: body{"type": "object", "properties": body{
				"sections": list("主题结论的板块，按展示顺序；主题没有设计思路时为空数组", []string{"heading", "focus", "units"}, body{
					"heading": text(sectionHeadingGuide), "focus": text("这个板块要回答什么、用哪些指标，不超过 200 字，不写具体数值"),
					"units": body{"type": "array", "items": body{"type": "string"}, "description": "依据的单元编号，如 u1"}, "basis": text("对应的主题设计思路原文，逐字摘录；structureRequirement 要求 designBasis 时必填")}),
				"charts": list("设计思路对图形的要求；没有提到的卡片不要列出，平台按数据选择", []string{"chart", "type", "basis"}, body{
					"chart": text("卡片编号，如 c1"), "type": body{"type": "string", "enum": cardTypeIDs()}, "avoid": body{"type": "boolean", "description": "设计思路排除该类型时为 true；直接写明「不要用某图」的由平台处理，不必列出"},
					"metrics": body{"type": "array", "items": body{"type": "string"}, "description": "设计思路点名的指标，取自该卡片的 metrics；没有点名时为空"}, "basis": basis}),
				"data":  list("设计思路点名要求的数据集合", []string{"result", "basis"}, body{"result": text("数据集合编号，如 r1"), "basis": basis}),
				"unmet": list("设计思路要求、但现有材料无法满足的内容", []string{"output", "basis", "reason"}, body{"output": body{"type": "string", "enum": resultTypes}, "basis": basis, "reason": text("缺少什么")}),
			}, "required": []string{"sections", "charts", "data", "unmet"}},
		},
	}
}

// call 分派一次工具调用。计划有问题时即使是最后一次提交也不采用：沿用原有的判断方式比执行错误的计划可靠。
func (h *outputPlanHandler) call(_ context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	switch name {
	case "get_output_request":
		return mcpToolOK(h.catalog.request())
	case "submit_output_plan":
		var draft outputPlanDraft
		if err := json.Unmarshal(rawArgs, &draft); err != nil {
			return mcpToolError(body{"accepted": false, "feedback": "参数格式错误：" + err.Error()})
		}
		plan, problems := h.catalog.resolve(draft)
		if len(problems) > 0 {
			return mcpToolError(body{"accepted": false, "errors": problems, "feedback": "输出计划未通过核对，请只修正以下问题，其余内容保持不变，重新提交完整计划：\n- " + strings.Join(problems, "\n- ")})
		}
		select {
		case h.result <- plan:
		default:
		}
		return mcpToolOK(body{"accepted": true, "conclusion": body{"sections": len(plan.Sections), "charts": len(plan.Charts), "data": len(plan.Data), "unmet": len(plan.Unmet)}})
	}
	return mcpToolError(body{"error": "unknown tool: " + name})
}

// outputPlanKey 标识一份计划的全部依据：设计思路、各单元的版本配置与链路。任何一项变化都会重新规划。
// 主题按入参分支时各分支的内容不同，一份计划不能通用。主题没有深度分析计划，或主题与单元都没有设计思路时返回空，不需要规划。
func outputPlanKey(t *tenantState, topic topicConfig, design string) string {
	if topic.Compiled == nil || topic.Compiled.Format != topicPlanDeep || topic.conditional() {
		return ""
	}
	inputs := []any{outputPlanFormat, design}
	designed := strings.TrimSpace(design) != ""
	for _, unit := range topic.Sections {
		v := unit.reference().snapshot(t)
		if v == nil {
			return ""
		}
		var config struct {
			Analysis string `json:"analysisMarkdown"`
		}
		_ = json.Unmarshal(v.Config, &config)
		designed = designed || strings.TrimSpace(config.Analysis) != ""
		inputs = append(inputs, unit.Code, unit.Title, jsonDigest(v.Config), topic.Compiled.Bindings[unit.Code])
	}
	if !designed {
		return ""
	}
	return jsonFingerprint(inputs)
}

// frozenOutputPlan 读取发行版中冻结的计划，没有时为 nil。
func (topic topicConfig) frozenOutputPlan() *outputPlan {
	if topic.Compiled == nil {
		return nil
	}
	return decodeOutputPlan(topic.Compiled.Output)
}

// decodeOutputPlan 解析保存的计划；格式不符时视为没有计划。
func decodeOutputPlan(raw json.RawMessage) *outputPlan {
	var plan outputPlan
	if len(raw) == 0 || json.Unmarshal(raw, &plan) != nil || plan.Format != outputPlanFormat {
		return nil
	}
	return &plan
}

// storedOutputPlan 按依据读取已保存的计划，没有或读取失败时为 nil。
func (s *Server) storedOutputPlan(ctx context.Context, tenantID, key string) json.RawMessage {
	if key == "" || s.store.db == nil {
		return nil
	}
	var raw json.RawMessage
	if s.store.db.QueryRow(ctx, "SELECT plan FROM rulehub_output_plans WHERE tenant_id=$1 AND plan_key=$2", tenantID, key).Scan(&raw) != nil {
		return nil
	}
	return raw
}

// freezeOutputPlan 把编排时保存的计划写入待发布的主题配置。没有设计思路的主题不需要计划，原样返回；
// 需要计划却没有时返回假，由发布检查拦下，避免发行版在没有计划的情况下悄悄改用文字判断。
// 没有启用智能体时无法规划，不作此要求。
func (s *Server) freezeOutputPlan(rq *request, code string, raw json.RawMessage) (json.RawMessage, bool) {
	topic, err := configDecode[topicConfig](raw)
	if err != nil || topic.Compiled == nil || s.store.db == nil || s.skillAgent() == nil {
		return raw, true
	}
	ctx := rq.r.Context()
	key := outputPlanKey(rq.tenant, topic, s.effectiveTopicDesign(ctx, rq.tenant.ID, code, topic))
	if key == "" {
		return raw, true
	}
	plan := s.storedOutputPlan(ctx, rq.tenant.ID, key)
	if decodeOutputPlan(plan) == nil {
		return raw, false
	}
	topic.Compiled.Output = plan
	frozen, err := json.Marshal(topic)
	if err != nil {
		return raw, false
	}
	return frozen, true
}

// previewOutputPlan 返回本次预览使用的计划。已保存的直接采用；没有时在后台规划，因此可与单元结论的撰写同时进行，
// 调用返回的函数等待结果。规划失败时返回 nil 并照常交付。names 只在需要规划时取用，为 nil 时只读取已保存的计划。
func (s *Server) previewOutputPlan(ctx context.Context, rq *request, topic topicConfig, design string, units []topicUnitConclusion, meta mcpSessionMeta, names func() chartNames) func() *outputPlan {
	none := func() *outputPlan { return nil }
	// 计划在各次入参之间共用，不受本次分支说明影响。
	design, _ = splitBranchDesign(design)
	if plan := topic.frozenOutputPlan(); plan != nil {
		return func() *outputPlan { return plan }
	}
	key := outputPlanKey(rq.tenant, topic, design)
	if key == "" || len(units) != len(topic.Sections) {
		return none
	}
	tenant := rq.tenant.ID
	stored := decodeOutputPlan(s.storedOutputPlan(ctx, tenant, key))
	if stored != nil && !stored.Partial {
		return func() *outputPlan { return stored }
	}
	// 已保存的计划缺少部分图形时继续使用；本次数据完整才重新规划，见下。
	none = func() *outputPlan { return stored }
	flight := tenant + "/" + key
	if at, ok := s.outputPlanFailures.Load(flight); names == nil || s.skillAgent() == nil || ok && time.Since(at.(time.Time)) < outputPlanRetryAfter {
		return none
	}
	// 材料在此处取齐：之后各单元的结论会并行改写 units。
	catalog, usable := newOutputCatalog(design, units, names())
	if usable && stored != nil && catalog.partial {
		return none
	}
	if size := encodedSize(catalog.request()); !usable || size > topicContextInlineBudget {
		slog.WarnContext(ctx, "output planning skipped", "topic", topic.Name, "usable", usable, "size", size)
		_ = rulePreviewStep(ctx, "reviewing", "read", "本次没有可用于输出规划的加工结果，或内容过多，未生成输出计划；发布发行版前需要重新编排。")
		return none
	}
	_ = rulePreviewStep(ctx, "executing", "read", "正在按设计思路规划要交付的结论、数据与图形。")
	// 同一内容只规划一次；发起的请求中途断开时仍完成并保存，供下次使用。
	done := s.outputPlanning.DoChan(flight, func() (any, error) {
		planCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), outputPlanWait)
		defer cancel()
		// 查询已保存的计划之后、登记执行之前，另一个请求可能刚好完成规划，此时直接采用，不重复规划。
		if saved := decodeOutputPlan(s.storedOutputPlan(planCtx, tenant, key)); saved != nil && !saved.Partial {
			return saved, nil
		}
		handler := newOutputPlanHandler(catalog)
		runner := &skillReviewer{s: s, meta: meta, title: topic.Name}
		if err := runner.run(planCtx, mcpOutputPlanDomain, handler, outputPlanBudget, func() bool { return handler.accepted() != nil }); err != nil {
			s.outputPlanFailures.Store(flight, time.Now())
			return nil, err
		}
		s.outputPlanFailures.Delete(flight)
		return s.saveOutputPlan(planCtx, tenant, key, handler.accepted()), nil
	})
	return func() *outputPlan {
		select {
		case <-ctx.Done():
			return nil
		case result := <-done:
			plan, _ := result.Val.(*outputPlan)
			if result.Err != nil || plan == nil {
				slog.WarnContext(ctx, "output planning failed, using the default selection", "topic", topic.Name, "error", result.Err)
				_ = rulePreviewStep(ctx, "reviewing", "read", "本次未能完成输出规划，按设计思路文字与数据选择；发布发行版前需要重新编排。")
				return stored
			}
			_ = rulePreviewStep(ctx, "reviewing", "read", plan.summary())
			return plan
		}
	}
}

// saveOutputPlan 保存计划并返回实际生效的一份：另一个实例先保存时采用已有的，使同一内容始终只有一份计划；只有图形不完整的计划会被完整的替换。
func (s *Server) saveOutputPlan(ctx context.Context, tenant, key string, plan *outputPlan) *outputPlan {
	if s.store.db == nil {
		return plan
	}
	raw, _ := json.Marshal(plan)
	if _, err := s.store.db.Exec(ctx, "INSERT INTO rulehub_output_plans(tenant_id,plan_key,plan) VALUES($1,$2,$3) ON CONFLICT (tenant_id,plan_key) DO UPDATE SET plan=EXCLUDED.plan WHERE rulehub_output_plans.plan->>'partial'='true' AND NOT COALESCE((EXCLUDED.plan->>'partial')::boolean,false)", tenant, key, raw); err != nil {
		slog.WarnContext(ctx, "output plan not saved", "error", err)
		return plan
	}
	if saved := decodeOutputPlan(s.storedOutputPlan(ctx, tenant, key)); saved != nil {
		return saved
	}
	return plan
}

// summary 是显示在预览进度中的计划摘要，列出无法满足的要求。
func (p outputPlan) summary() string {
	text := fmt.Sprintf("输出规划完成：%d 个结论板块、%d 项图形要求、%d 项数据要求。", len(p.Sections), len(p.Charts), len(p.Data))
	for _, gap := range p.Unmet {
		text += "「" + truncateRunes(gap.Basis, 40) + "」暂无法满足：" + gap.Reason + "。"
	}
	return text
}

// chooseCards 按计划设定各图的类型与默认指标，返回未能满足的图形要求。
// 计划中的卡片一张都对不上时返回假，由调用方改按设计思路文字判断。
func (p *outputPlan) chooseCards(charts []resultChartSpec) ([]string, bool) {
	// 规划时缺少部分卡片，图形安排不完整，按设计思路文字判断。
	if p.Partial {
		return nil, false
	}
	matched := false
	// 先处理写明不要的类型，再应用指定的类型。
	for _, avoid := range []bool{true, false} {
		for _, item := range p.Charts {
			if item.Avoid != avoid {
				continue
			}
			for i := range charts {
				if !item.fits(charts, i) {
					continue
				}
				matched = true
				charts[i].spare = charts[i].spare && avoid
				charts[i].request(cardRequest{kind: item.Type, text: strings.Join(item.Metrics, "、"), deny: avoid}, true)
			}
		}
	}
	if !matched && len(p.Charts) > 0 {
		return nil, false
	}
	var notes []string
	for _, gap := range p.Unmet {
		if gap.Output == resultChart {
			notes = append(notes, "设计思路要求「"+truncateRunes(gap.Basis, 40)+"」："+gap.Reason)
		}
	}
	return notes, true
}

// fits 判断第 i 张图是否就是计划所指的卡片。类目随数据变化（如期数不足改为分组对比）时，只要该数据集合只有一张图仍然对应。
func (c plannedChart) fits(charts []resultChartSpec, i int) bool {
	same := func(o resultChartSpec) bool {
		return o.SectionCode == c.Section && (c.Title == "" || c.Title == o.useTitle()) && (o.Dataset == c.Dataset || slices.Contains(o.MergedDatasets, c.Dataset))
	}
	if !same(charts[i]) {
		return false
	}
	if charts[i].CategoryName == c.Category {
		return true
	}
	count := 0
	for _, o := range charts {
		if same(o) {
			count++
		}
	}
	return count == 1
}

// orderData 把设计思路点名的数据集合排在前面，其余保持原有顺序；resultId 已固定，不受顺序影响。
func (p *outputPlan) orderData(all []resultDataset) {
	if p == nil || len(p.Data) == 0 {
		return
	}
	rank := func(ds resultDataset) int {
		if i := slices.IndexFunc(p.Data, func(d plannedData) bool { return d.Section == ds.SectionCode && d.Dataset == ds.Name }); i >= 0 {
			return i
		}
		return len(p.Data)
	}
	slices.SortStableFunc(all, func(a, b resultDataset) int { return rank(a) - rank(b) })
}

type outputPlanKeyCtx struct{}

// withOutputPlan 把计划交给主题综合；没有计划时原样返回。
func withOutputPlan(ctx context.Context, plan *outputPlan) context.Context {
	if plan == nil {
		return ctx
	}
	return context.WithValue(ctx, outputPlanKeyCtx{}, plan)
}

// outputPlanNotice 说明计划在主题综合中的用法。
const outputPlanNotice = "outputPlan 是已按设计思路核对过的板块安排：依次撰写这些板块，focus 是要回答的问题，units 是依据的单元；basis 可直接用作 designBasis。要求说明或分析的板块用 paragraphs 或 bullets 写出判断与关键数值，不能只给表格。数据没有支撑的板块如实注明暂缺，unmet 列出已知无法满足的要求。" +
	"设计思路对图形的要求已由平台另行生成图形卡片：结论中不要画图，不要用色块、符号或逐行文字模拟图形，也不要注明图形类型；点名要列出的明细仍可用表格板块给出。"

// fillBasis 为没有填写 designBasis 的板块补上计划中同名板块的依据，使设计思路没有限定板块时也能核对形式。
func (p *outputPlan) fillBasis(sections []topicConclusionBlock) {
	if p == nil {
		return
	}
	for i := range sections {
		key := designKey(sections[i].Heading)
		if key == "" || strings.TrimSpace(sections[i].DesignBasis) != "" {
			continue
		}
		if at := slices.IndexFunc(p.Sections, func(s plannedSection) bool { return designKey(s.Heading) == key }); at >= 0 {
			sections[i].DesignBasis = p.Sections[at].Basis
		}
	}
}

// topicOutline 把计划中的板块与点名的明细（见 topic_listings.go）换成主题上下文的单元编号；没有板块安排时返回 nil。
func (p *outputPlan) topicOutline(design string, units []topicUnitConclusion) body {
	if p == nil || len(p.Sections) == 0 {
		return nil
	}
	planned := slices.Clone(p.Sections)
	for _, item := range p.listings(design) {
		planned = append(planned, item.plannedSection)
	}
	sections := []body{}
	for _, section := range planned {
		ids := []string{}
		for i, unit := range units {
			if slices.Contains(section.Units, unit.SectionCode) {
				ids = append(ids, fmt.Sprintf("u%d", i+1))
			}
		}
		sections = append(sections, body{"heading": section.Heading, "focus": section.Focus, "units": ids, "basis": section.Basis})
	}
	out := body{"notice": outputPlanNotice, "sections": sections}
	var gaps []plannedGap
	for _, gap := range p.Unmet {
		if gap.Output != resultChart {
			gaps = append(gaps, gap)
		}
	}
	if len(gaps) > 0 {
		out["unmet"] = gaps
	}
	return out
}
