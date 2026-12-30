package platform

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"rulehub/internal/design"
	"rulehub/internal/engine"
)

// 加工设计中的输出与用途：哪些步骤的结果交付使用，一行代表什么，用在哪张图形或结论的哪个问题上。
// 平台在执行后核对它们与实际结果一致，之后最终结果、图形卡片与撰写材料都以此为准，不再从步骤中推断。

const (
	// recipeSeparator 连接步骤名称与数据集名称，构成展开后的结果名称；步骤名称中不能出现。
	recipeSeparator = " · "

	// 加工结果的角色，由设计的输出决定。没有设计的旧链路为空，仍按步骤推断（见 intermediateIDs）。
	roleOutput       = "output"
	roleIntermediate = "intermediate"
)

// recipeOf 从结果名称取出步骤名称。
func recipeOf(name string) string {
	recipe, _, _ := strings.Cut(name, recipeSeparator)
	return recipe
}

// outputsSchema 是 run_processing_plan 的 outputs 参数声明。
func outputsSchema() body {
	return body{
		"type":        "array",
		"description": "输出清单：交付图形或结论使用的结果，每套步骤至多一项。没有被其他步骤使用的步骤都要列出；只作中间计算的不要列",
		"items": body{"type": "object", "properties": body{
			"from":   body{"type": "string", "description": "步骤名称"},
			"grain":  body{"type": "array", "items": body{"type": "string"}, "description": "一行代表什么：能唯一确定一行的字段；只有一行整体结果时为空数组"},
			"fields": body{"type": "array", "items": body{"type": "string"}, "minItems": 1, "description": "用途需要的字段，含 grain"},
			"usedBy": body{"type": "array", "minItems": 1, "description": "用途，一份输出可有多处", "items": body{"type": "object", "properties": body{
				"type":   body{"type": "string", "enum": []string{design.UseChart, design.UseConclusion}},
				"intent": body{"type": "string", "description": "chart：这张图要表达什么，作为卡片标题，例如「各门店每日金额走势」"},
				"card":   body{"type": "string", "enum": cardTypeIDs(), "description": "chart：图形类型。设计思路指定了类型时必填；没有指定时省略，由平台按数据选择"},
				"focus":  body{"type": "string", "description": "conclusion：结论要用它回答什么问题"},
				"basis":  body{"type": "string", "description": "要求这处用途的设计思路原文，逐字摘录；设计思路没有写明时省略"},
			}, "required": []string{"type"}}},
		}, "required": []string{"from", "grain", "fields", "usedBy"}},
	}
}

// unmetSchema 是 run_processing_plan 的 unmet 参数声明。
func unmetSchema() body {
	return body{
		"type":        "array",
		"description": "设计思路要求、但现有字段确实算不出的内容。能通过增加步骤得到的不要写入",
		"items": body{"type": "object", "properties": body{
			"basis":  body{"type": "string", "description": "设计思路原文，逐字摘录"},
			"reason": body{"type": "string", "description": "缺少哪些字段或数据"},
		}, "required": []string{"basis", "reason"}},
	}
}

// chartRequests 列出设计思路中指定了类型的图形要求，不含写明不要使用的类型。
func chartRequests(text string) []body {
	var out []body
	for _, r := range cardRequests(text) {
		if !r.deny {
			out = append(out, body{"card": r.kind, "text": r.text})
		}
	}
	return out
}

// snapshot 返回当前的设计。调用方须持有 h.mu。
func (h *processingPlanHandler) snapshot() *design.Design {
	scopes := map[string]string{}
	for scope, id := range h.inner.job.ids {
		scopes[id] = scope
	}
	out := &design.Design{Unit: h.inner.job.title, Recipes: slices.Clone(h.recipes), Outputs: slices.Clone(h.outputs), Unmet: slices.Clone(h.unmet), Waivers: slices.Clone(h.waivers)}
	for _, class := range h.classes {
		input := design.Input{ID: class.ID, Rules: class.Rules}
		for _, id := range class.Datasets {
			in, _ := h.inner.resolveDataset(id)
			input.Datasets = append(input.Datasets, design.Dataset{ID: id, Scope: scopes[id], Name: in.Name})
			input.Grain = in.key.Fields
		}
		out.Inputs = append(out.Inputs, input)
	}
	return out
}

// assignRoles 按设计标出最终结果与中间结果，供核验、冻结、图形与撰写共同使用。
func assignRoles(processed []*processedDataset, d *design.Design) {
	if d == nil || len(d.Outputs) == 0 {
		return
	}
	for _, p := range processed {
		p.Role = roleIntermediate
		if d.Output(recipeOf(p.Name)) != nil {
			p.Role = roleOutput
		}
	}
}

// markOutputs 为数据集合附上设计中的输出说明，图形卡片据此生成。
func markOutputs(inputs []conclusionDatasetInput, d *design.Design) {
	for i := range inputs {
		inputs[i].output = d.Output(recipeOf(inputs[i].Name))
	}
}

// outputProblems 对照实际结果核对输出：结构完整，字段存在，粒度能唯一确定一行，图形类型适合数据，
// 并且设计思路中的图形要求都有对应的图形或说明。调用方须持有 h.mu。
func (h *processingPlanHandler) outputProblems(scratch *ruleConfigMCPHandler, plan []planStep, built map[string]map[string]string) []string {
	d := h.snapshot()
	problems := d.Problems(cardTypeIDs())
	fail := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	byID := map[string]*processedDataset{}
	for _, p := range scratch.processed {
		byID[p.ID] = p
	}
	for _, step := range plan {
		o := d.Output(step.Name)
		if o == nil {
			continue
		}
		var results []*processedDataset
		for _, source := range step.scope {
			if p := byID[built[step.Name][source]]; p != nil {
				results = append(results, p)
			}
		}
		// 点选式规则不分组时一行就是数据集的一条明细。数据集没有登记唯一键时无从写明粒度，内容相同的明细也是各自独立的记录。
		detail := len(h.inner.job.structured) > 0 && len(o.Grain) == 0
		if problem := outputShape(*o, results, detail); problem != "" {
			fail("输出「%s」%s", o.From, problem)
			continue
		}
		for _, use := range o.Charts() {
			if reason := cardProblem(*o, use, results); reason != "" {
				fail("输出「%s」的图形「%s」不能用%s，%s：换一种 card，或调整步骤使数据适合这种图形", o.From, use.Intent, cardTypeName(use.Card), strings.TrimPrefix(reason, "但"))
			}
		}
	}
	return append(problems, h.requestProblems(d)...)
}

// outputShape 核对一份输出的字段与粒度，返回第一项问题。detail 为真时每行是一条明细，不要求有字段区分各行。
func outputShape(o design.Output, results []*processedDataset, detail bool) string {
	if len(o.Fields) == 0 {
		return "没有写明 fields"
	}
	for _, field := range o.Grain {
		if !slices.Contains(o.Fields, field) {
			return fmt.Sprintf("的 grain 字段「%s」不在 fields 中", field)
		}
	}
	var repeated []string
	for _, p := range results {
		have := columnFields(p)
		for _, field := range o.Fields {
			if !slices.Contains(have, field) {
				return fmt.Sprintf("没有字段「%s」，可用字段：%s", field, strings.Join(have, "、"))
			}
		}
		seen := map[string]bool{}
		for _, row := range p.Rows {
			key := make([]any, len(o.Grain))
			for i, field := range o.Grain {
				key[i] = transportScalar(row[field])
			}
			digest := jsonFingerprint(key)
			if seen[digest] {
				repeated = append(repeated, p.Source)
				break
			}
			seen[digest] = true
		}
	}
	switch {
	case len(repeated) == 0 || detail:
		return ""
	case len(o.Grain) == 0:
		return "有多行，须在 grain 中写明一行代表什么（" + strings.Join(repeated, "、") + "）"
	}
	return fmt.Sprintf("按「%s」有重复的行（%s）：补上区分各行的字段，或先汇总到这一粒度", strings.Join(o.Grain, "、"), strings.Join(repeated, "、"))
}

// cardProblem 判断指定的图形类型是否适合数据。数据随时间变化，只要有一个数据集适合就不退回。
func cardProblem(o design.Output, use design.Use, results []*processedDataset) string {
	if use.Card == "" || !slices.Contains(cardTypeIDs(), use.Card) {
		return ""
	}
	reason := ""
	for _, p := range results {
		in := p.asInput()
		in.output = &o
		for _, c := range datasetCharts(in.outputColumns()) {
			if reason = c.unsuitable(use.Card); reason == "" {
				return ""
			}
		}
	}
	return reason
}

// requestProblems 核对设计思路中的图形要求与摘录。指定的类型须有同类型的图形，或说明现有数据为什么做不到；
// 每项 unmet 第一次出现时退回一次，请智能体确认确实无法通过增加步骤得到。
func (h *processingPlanHandler) requestProblems(d *design.Design) []string {
	var problems []string
	fail := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	text := h.inner.job.design
	var charts []design.Use
	for _, o := range d.Outputs {
		for _, use := range o.UsedBy {
			if use.Basis != "" && !quotes(text, use.Basis) {
				fail("输出「%s」用途中的 basis 不是设计思路的原文：逐字摘录，没有对应原文时省略", o.From)
			}
		}
		charts = append(charts, o.Charts()...)
	}
	for _, r := range cardRequests(text) {
		covered := slices.ContainsFunc(charts, func(use design.Use) bool { return use.Card == r.kind && overlaps(use.Basis, r.text) })
		switch {
		case r.deny && covered:
			fail("设计思路写明「%s」，不能安排%s", truncateRunes(r.text, 60), cardTypeName(r.kind))
		case !r.deny && !covered && !slices.ContainsFunc(d.Unmet, func(g design.Gap) bool { return overlaps(g.Basis, r.text) }):
			fail("没有安排设计思路要求的%s「%s」：在对应输出的 usedBy 中加入 card 为 %s 的图形，并在 basis 中摘录这段原文", cardTypeName(r.kind), truncateRunes(r.text, 60), r.kind)
		}
	}
	for _, gap := range d.Unmet {
		if strings.TrimSpace(gap.Reason) == "" || !quotes(text, gap.Basis) {
			fail("unmet「%s」须写明 reason，且 basis 为设计思路原文", truncateRunes(gap.Basis, 60))
			continue
		}
		if key := designKey(gap.Basis); !h.confirmed[key] {
			h.confirmed[key] = true
			fail("请再确认一次「%s」确实无法得到：对照各类数据集的 columns，能用现有字段汇总、关联或计算出来的，补上步骤并删去这项 unmet；确实缺少数据时原样重新执行即可", truncateRunes(gap.Basis, 60))
		}
	}
	return problems
}

// repairOutputs 在设计没有全部通过而仍予采用时，把输出整理为可用的形式：去掉无效的来源、字段与用途，
// 并把没有列出的末端步骤补为结论依据，使后续环节不会用到不存在的内容。调用方须持有 h.mu。
func (h *processingPlanHandler) repairOutputs() {
	d := h.ran
	fields := map[string][]string{}
	for _, p := range h.last.processed {
		if name := recipeOf(p.Name); fields[name] == nil {
			fields[name] = columnFields(p)
		}
	}
	var outputs []design.Output
	listed, used := map[string]bool{}, map[string]bool{}
	for _, o := range d.Outputs {
		have := fields[o.From]
		if have == nil || listed[o.From] {
			continue
		}
		listed[o.From] = true
		absent := func(field string) bool { return !slices.Contains(have, field) }
		o.Fields = slices.DeleteFunc(slices.Clone(o.Fields), absent)
		o.Grain = slices.DeleteFunc(slices.Clone(o.Grain), absent)
		if len(o.Fields) == 0 {
			o.Fields = have
		}
		uses := []design.Use{}
		for _, use := range o.UsedBy {
			switch {
			case use.Type == design.UseChart && strings.TrimSpace(use.Intent) != "":
				if !slices.Contains(cardTypeIDs(), use.Card) {
					use.Card = ""
				}
				uses = append(uses, use)
			case use.Type == design.UseConclusion:
				uses = append(uses, use)
			}
		}
		if len(uses) == 0 {
			uses = append(uses, design.Use{Type: design.UseConclusion, Focus: o.From})
		}
		o.UsedBy = uses
		outputs = append(outputs, o)
	}
	for _, r := range d.Recipes {
		used[r.Input] = true
		for _, name := range r.Joined() {
			used[name] = true
		}
	}
	for _, r := range d.Recipes {
		if !used[r.Name] && !listed[r.Name] && fields[r.Name] != nil {
			outputs = append(outputs, design.Output{From: r.Name, Grain: []string{}, Fields: fields[r.Name], UsedBy: []design.Use{{Type: design.UseConclusion, Focus: r.Name}}})
		}
	}
	d.Outputs = outputs
	assignRoles(h.last.processed, d)
}

// inheritedDesign 返回可沿用的上次设计、变化说明，以及能否不经智能体直接采用。没有可沿用的设计时第一个返回值为 nil。
// 没有任何变化时也不沿用：作者再次点击编排，是希望重新得到一份结果。
func (job *unitAnalysisJob) inheritedDesign() (*design.Design, string, bool) {
	before := job.previous
	if !job.orchestrating || !before.reusable() || before.report.Design == nil || job.ruleState == nil {
		return nil, "", false
	}
	now, old := job.ruleState, before.state
	if maps.Equal(now.Datasets, old.Datasets) && now.Design == old.Design {
		return nil, "", false
	}
	next := before.report.Design.Rebind(job.ids, now.renumbered(old))
	if len(next.Recipes) == 0 {
		return nil, "", false
	}
	// 设计思路改过或增加了数据集时，已有的步骤可能都能通过核验，却没有反映新的要求，须由智能体检查。
	settled := now.Design == old.Design
	var added, changed []string
	for _, in := range job.inputs {
		switch digest, known := old.Datasets[in.Dataset]; {
		case !known:
			added = append(added, in.ID)
			settled = false
		case digest != now.Datasets[in.Dataset]:
			changed = append(changed, in.ID)
		}
	}
	var notes strings.Builder
	if len(added) > 0 {
		notes.WriteString("新增的数据集：" + strings.Join(added, "、") + "。")
	}
	if len(changed) > 0 {
		notes.WriteString("规则、字段或参数有变化的数据集：" + strings.Join(changed, "、") + "。")
	}
	if now.Design != old.Design {
		notes.WriteString("设计思路有改动，请重新核对 outputs 与 unmet。")
	}
	return &next, notes.String(), settled
}

// outputColumns 返回只含输出字段的数据集合；没有输出说明时原样返回。
func (in conclusionDatasetInput) outputColumns() conclusionDatasetInput {
	if in.output == nil || len(in.output.Fields) == 0 {
		return in
	}
	columns := slices.Clone(in.Columns)
	columns = slices.DeleteFunc(columns, func(c engine.Column) bool { return !slices.Contains(in.output.Fields, c.Field) })
	if len(columns) > 0 {
		in.Columns = columns
	}
	return in
}

// designedCharts 按设计中的图形用途绘制：每处用途一张，取与意图最相符、且适合指定类型的画法，标题写明意图。
func designedCharts(in conclusionDatasetInput, uses []design.Use) []resultChartSpec {
	var out []resultChartSpec
	made := datasetCharts(in.outputColumns())
	for i := range uses {
		best, top := -1, -1
		for at, c := range made {
			score := 2 * requestScore(c, uses[i].Intent)
			if uses[i].Card == "" || c.unsuitable(uses[i].Card) == "" {
				score += 100
			}
			if score > top {
				best, top = at, score
			}
		}
		if best < 0 {
			continue
		}
		c := made[best]
		c.Series, c.Title, c.use = slices.Clone(c.Series), uses[i].Intent, &uses[i]
		out = append(out, c)
	}
	return out
}

// applyUse 把设计指定的类型与意图点名的指标应用到图上；数据已不适合该类型时按数据选择并说明。
func (c *resultChartSpec) applyUse() {
	if c.use == nil || c.use.Card == "" {
		return
	}
	c.request(cardRequest{kind: c.use.Card, text: c.use.Intent}, true)
}

// useTitle 返回设计为这张图写明的意图，没有设计时为空。它不含为避免重名而附加的文字，可用来固定指明一张图。
func (c resultChartSpec) useTitle() string {
	if c.use == nil {
		return ""
	}
	return c.use.Intent
}
