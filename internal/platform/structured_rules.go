package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/design"
	"rulehub/internal/engine"
)

// 结构化规则到算子链路的映射。
//
// 作者在规则页用点选方式配置规则（engine.StructuredRule）：对象（指标或属性，可带聚合与四则运算）、维度、条件与动作。
// 本文件把这些规则确定性地编译成加工设计（design.Recipe 与 design.Output），交给与智能体编排相同的执行与核验流程，
// 因此不需要润色，也不需要模型设计步骤；之后的冻结、发布与重放都沿用原有机制。
//
// 映射规则：
//
//	逐行规则   没有聚合：在明细上先后执行，筛选或标记逐行生效，并作为后续汇总的输入
//	汇总规则   选择了聚合：维度相同的规则共用一次分组汇总，再按列表顺序逐条筛选或标记，结果每个维度组合一行
//	趋势规则   持续增长、持续下降：按维度与期间汇总，与上期比较后统计连续满足的期数，结果每个维度组合一行
//
// 带条件的指标、跨数据集与动态基准见 structured_related.go。
//
// 动作统一落到条件上：保留是按条件筛选，过滤是按相反的条件筛选（空值不算命中，予以保留），标记是新增一列「是」「否」。

// structuredDataset 是映射时的一个数据集：ID 为配置中的数据集标识，Ref 为步骤适用范围使用的编号（编排时为 d1…，
// 只展示映射时为空），Columns 为可用字段，Key 为唯一键字段名称。
type structuredDataset struct {
	ID      string
	Ref     string
	Name    string
	Columns []engine.Column
	Key     []string
}

// structuredRecipe 是映射出的一套加工步骤。Input 不为空时接在同一数据集的另一套步骤之后；
// Output 为真表示它是交付的结果，Grain 与 Fields 是结果的行粒度与字段。
type structuredRecipe struct {
	DatasetID string           `json:"datasetId"`
	Dataset   string           `json:"dataset"`
	Name      string           `json:"name"`
	Input     string           `json:"input,omitempty"`
	RuleIDs   []string         `json:"ruleIds"`
	Steps     []mcpProcessStep `json:"steps"`
	Output    bool             `json:"output"`
	Grain     []string         `json:"grain"`
	Fields    []string         `json:"fields"`
	ref       string
}

// structuredPlan 是一组结构化规则的映射结果：Sentences 是各规则的文字表述，Refs 是各规则在算子链路中的编号，
// Issues 是无法映射的规则及原因（Field 为配置路径）。
type structuredPlan struct {
	Recipes   []structuredRecipe
	Sentences map[string]string
	Refs      map[string]string
	// Columns 是各规则可以输出的全部结果字段（含设为不输出的），按结果中的先后排列，供页面点选。
	Columns map[string][]structuredColumn
	Issues  []engine.Issue
}

// structuredColumn 是一个可以输出的结果字段：Ref 的写法见 engine.StructuredOutput，Hidden 表示设为不输出。
type structuredColumn struct {
	Ref    string `json:"ref"`
	Name   string `json:"name"`
	Hidden bool   `json:"hidden,omitempty"`
}

var (
	structuredAggNames = map[string]string{engine.StructuredAggSum: "合计", engine.StructuredAggAvg: "平均值", engine.StructuredAggMax: "最大值",
		engine.StructuredAggMin: "最小值", engine.StructuredAggCount: "计数", engine.StructuredAggCountDistinct: "去重计数"}
	structuredArithmeticNames = map[string]string{"+": "加", "-": "减", "*": "乘", "/": "与"}
	structuredCompareNames    = map[string]string{engine.StructuredOpGT: "超过", engine.StructuredOpGTE: "不低于", engine.StructuredOpLT: "低于",
		engine.StructuredOpLTE: "不超过", engine.StructuredOpEQ: "等于", engine.StructuredOpNE: "不等于", engine.StructuredOpContains: "包含"}
	// structuredNegations 是各比较的相反条件，用于「过滤」动作。
	structuredNegations = map[string]string{engine.StructuredOpGT: "lte", engine.StructuredOpGTE: "lt", engine.StructuredOpLT: "gte", engine.StructuredOpLTE: "gt",
		engine.StructuredOpEQ: "ne", engine.StructuredOpNE: "eq", engine.StructuredOpIn: "not_in", engine.StructuredOpNotIn: "in",
		engine.StructuredOpContains: "not_contains", engine.StructuredOpIsNull: "is_not_null", engine.StructuredOpIsNotNull: "is_null"}
)

// structuredFrame 跟踪一套步骤执行到当前位置时的字段，用于给新增列取不重复的名称。
type structuredFrame struct {
	fields  []string
	derived map[string]string // 表达式 → 已派生的列名，相同的运算只派生一次
	helpers []string          // 只供后续判断使用的辅助列，不进入结果
}

// helper 加入一个辅助列，返回实际使用的名称。
func (f *structuredFrame) helper(name string) string {
	name = f.add(name)
	f.helpers = append(f.helpers, name)
	return name
}

// has 判断当前是否已有该字段。
func (f *structuredFrame) has(name string) bool { return slices.Contains(f.fields, name) }

// add 加入一个新字段；重名时在末尾加序号，返回实际使用的名称。
func (f *structuredFrame) add(name string) string {
	unique := name
	for i := 2; f.has(unique); i++ {
		unique = name + strconv.Itoa(i)
	}
	f.fields = append(f.fields, unique)
	return unique
}

// structuredMatch 是一条规则落到当前字段上的判定：hit 为命中条件，miss 为相反条件，各带匹配方式（all 或 any）。
type structuredMatch struct {
	hit, miss           []mcpDatasetFilter
	hitMatch, missMatch string
}

// structuredCompiler 编译一个数据集上的规则。
type structuredCompiler struct {
	ds     structuredDataset
	byID   map[string]engine.Column
	issues []engine.Issue
	// path 与 ref 是当前规则的配置路径与链路编号。
	path, ref string
	// links 是规则关联的数据集，helpers 是在其上汇总指标的步骤；wheres 是统计条件到简称的对应，names 是作者给汇总列起的名称。
	links   []structuredLink
	helpers []structuredRecipe
	wheres  map[string]string
	names   map[string]string
	// metrics 是当前规则已算出的指标，供其他指标的运算引用。
	metrics map[string]structuredTarget
}

// fail 记录当前规则无法映射的原因。
func (c *structuredCompiler) fail(suffix, format string, args ...any) {
	c.issues = append(c.issues, engine.Issue{Code: "INVALID_CONFIGURATION", Field: c.path + suffix, Message: fmt.Sprintf(format, args...)})
}

// column 按字段标识取字段；数据集没有该字段（已删除或当前账号不可读）时记录问题。
func (c *structuredCompiler) column(id, suffix, what string) (engine.Column, bool) {
	col, ok := c.byID[id]
	if !ok {
		c.fail(suffix, "%s在数据集「%s」中不存在或当前不可读，请重新选择", what, c.datasetName(id))
	}
	return col, ok
}

// compileStructuredRules 把启用的规则映射为加工步骤：每条规则一套步骤、一份结果。datasets 是可用的数据集；
// 规则引用的数据集不在其中时记入 Issues。规则的链路编号按启用且可映射的顺序为 L1、L2…，与由规则文字生成的规则卡片编号一致。
func compileStructuredRules(rules []engine.StructuredRule, datasets []structuredDataset) structuredPlan {
	plan := structuredPlan{Sentences: map[string]string{}, Refs: map[string]string{}, Columns: map[string][]structuredColumn{}}
	byDataset := map[string]*structuredDataset{}
	for i := range datasets {
		byDataset[datasets[i].ID] = &datasets[i]
	}
	used := map[string]bool{}
	multiple := map[string]bool{}
	for _, rule := range rules {
		if rule.Enabled {
			multiple[rule.DatasetID] = true
		}
	}
	for i, raw := range rules {
		if !raw.Enabled {
			continue
		}
		rule := raw.Normalized()
		path := fmt.Sprintf("/config/structuredRules/%d", i)
		ds := byDataset[rule.DatasetID]
		if ds == nil {
			plan.Issues = append(plan.Issues, engine.Issue{Code: "INVALID_CONFIGURATION", Field: path + "/datasetId", Message: "规则作用的数据集不存在或尚未配置结果表"})
			continue
		}
		if problems := rule.Problems(); len(problems) > 0 {
			for _, p := range problems {
				plan.Issues = append(plan.Issues, engine.Issue{Code: p.Code, Field: path + p.Field, Message: p.Message})
			}
			plan.Columns[rule.RuleID] = structuredDraftColumns(rule, *ds, byDataset)
			continue
		}
		c := newStructuredCompiler(*ds)
		c.path, c.ref = path, "L"+strconv.Itoa(len(plan.Refs)+1)
		c.relate(rule, byDataset)
		recipe := structuredRecipe{DatasetID: ds.ID, Dataset: ds.Name, ref: ds.Ref, RuleIDs: []string{rule.RuleID}, Output: true}
		var sentence, base string
		if len(c.issues) > 0 {
			// 关联的数据集不可用时，规则中的关联字段都无法解析，只报告关联本身的问题。
			plan.Issues = append(plan.Issues, c.issues...)
			plan.Columns[rule.RuleID] = structuredDraftColumns(rule, *ds, byDataset)
			continue
		}
		if rule.Kind == engine.StructuredKindTrend {
			sentence = c.sentence(rule)
			if len(c.issues) == 0 {
				period := c.byID[rule.Condition.PeriodFieldID]
				base = recipeNameText(c.subjectAlias(rule.Subject)) + "按" + recipeNameText(period.Field) + map[bool]string{true: "增长", false: "下降"}[rule.Condition.Operator == engine.StructuredOpRising] + "趋势"
				recipe.Steps, recipe.Fields = c.trendSteps(rule)
				recipe.Grain = c.dimensionNames(rule)
			}
		} else {
			recipe.Steps, recipe.Fields, recipe.Grain, sentence = c.analysis(rule)
			base = "明细结果"
			if rule.Grouped() {
				base = summaryRecipeName(c.dimensionNames(rule))
			}
			// 选了模板的规则按模板命名，如「按门店评分结果」，多条规则的结果一眼可分。
			// 有多条业务规则时，结果由它们共同决定，不按其中一条命名。
			if active := rule.ActiveParts(); len(active) == 1 && structuredResultNames[active[0].Template] != "" {
				kind := structuredResultNames[active[0].Template]
				base = strings.NewReplacer("汇总结果", kind, "明细结果", "明细"+kind).Replace(base)
			}
		}
		if len(c.issues) == 0 {
			plan.Columns[rule.RuleID] = c.outputs(rule, &recipe, &sentence)
		}
		if len(c.issues) > 0 {
			// 同一处问题在生成文字与步骤时各会发现一次，只报一次。
			for _, problem := range c.issues {
				if !slices.Contains(plan.Issues, problem) {
					plan.Issues = append(plan.Issues, problem)
				}
			}
			if plan.Columns[rule.RuleID] == nil {
				plan.Columns[rule.RuleID] = structuredDraftColumns(rule, *ds, byDataset)
			}
			continue
		}
		// 结果名称：作者起的名称优先；多个数据集都有规则时带上数据集名称；重名时加序号。
		name := recipeNameText(cmp.Or(rule.Name, base))
		if rule.Name == "" && len(multiple) > 1 {
			name = recipeNameText(ds.Name) + "：" + name
		}
		unique := func(name string) string {
			out := name
			for n := 2; used[out]; n++ {
				out = name + strconv.Itoa(n)
			}
			used[out] = true
			return out
		}
		recipe.Name = unique(name)
		c.nameHelpers(&recipe, unique)
		plan.Recipes = append(plan.Recipes, c.helpers...)
		plan.Sentences[rule.RuleID], plan.Refs[rule.RuleID] = sentence, c.ref
		plan.Recipes = append(plan.Recipes, recipe)
	}
	return plan
}

// draftRule 是推算输出字段时使用的规则副本，见 structuredDraftColumns。
type draftRule struct{ engine.StructuredRule }

// fillDraft 把各分支与评分项的条件换成占位条件：引用一个结果中必然存在的字段或指标并判断不为空。
func (r *draftRule) fillDraft(ds structuredDataset) {
	ref := cmp.Or(ds.Columns[0].FieldID, ds.Columns[0].Field)
	switch {
	case len(r.Dimensions) > 0:
		ref = r.Dimensions[0]
	case r.Grouped() && len(r.Metrics) > 0:
		ref = engine.StructuredMetricRef + r.Metrics[0].ID
	}
	always := engine.StructuredGroup{Conditions: []engine.StructuredTerm{{Ref: ref, Operator: engine.StructuredOpIsNotNull}}}
	for i := range r.Parts {
		part := &r.Parts[i]
		part.Tags = slices.Clone(part.Tags)
		for j := range part.Tags {
			part.Tags[j].Cases = []engine.StructuredCase{{Value: "是", StructuredGroup: always}}
		}
		if part.Scoring != nil {
			scoring := *part.Scoring
			scoring.Items = slices.Clone(scoring.Items)
			for j := range scoring.Items {
				scoring.Items[j].Points, scoring.Items[j].StructuredGroup = 1, always
			}
			part.Scoring = &scoring
		}
	}
}

// draftProblemPath 从问题的位置取出可以单独去掉的一项。
var draftProblemPath = regexp.MustCompile(`^/(metrics|dimensions|related|parts)/(\d+)(?:/tags/(\d+))?`)

// discard 去掉问题所在的一项，返回是否去掉了内容；位置不明确时不处理。
func (r *draftRule) discard(field string) bool {
	m := draftProblemPath.FindStringSubmatch(field)
	if m == nil {
		return false
	}
	i, _ := strconv.Atoi(m[2])
	switch {
	case m[1] == "metrics" && i < len(r.Metrics):
		r.Metrics = slices.Delete(r.Metrics, i, i+1)
	case m[1] == "dimensions" && i < len(r.Dimensions):
		r.Dimensions = slices.Delete(r.Dimensions, i, i+1)
	case m[1] == "related" && i < len(r.Related):
		r.Related = slices.Delete(r.Related, i, i+1)
	case m[1] == "parts" && i < len(r.Parts):
		// 一条规则有多列标记时只去掉有问题的一列。
		if j, err := strconv.Atoi(m[3]); err == nil && j < len(r.Parts[i].Tags) && len(r.Parts[i].Tags) > 1 {
			r.Parts[i].Tags = slices.Delete(r.Parts[i].Tags, j, j+1)
		} else {
			r.Parts = slices.Delete(r.Parts, i, i+1)
		}
	default:
		return false
	}
	return true
}

// structuredDraftColumns 给出尚未填写完整的规则可以输出的字段，使作者填写条件的同时就能选择输出，不必等到全部填完。
// 结果有哪些字段只取决于对象、指标与各条规则新增的列，与条件的内容无关：这里把条件换成必然成立的占位条件，
// 去掉过滤、取舍与排序，再逐个去掉仍有问题的指标、维度、关联或规则，直到可以编译。趋势规则的字段是固定的一组，不在此处理。
func structuredDraftColumns(rule engine.StructuredRule, ds structuredDataset, byDataset map[string]*structuredDataset) []structuredColumn {
	if rule.Kind == engine.StructuredKindTrend || len(ds.Columns) == 0 {
		return nil
	}
	draft := draftRule{rule}
	draft.Scope, draft.Sort, draft.Limit = nil, nil, 0
	draft.Dimensions, draft.Metrics, draft.Related = slices.Clone(rule.Dimensions), slices.Clone(rule.Metrics), slices.Clone(rule.Related)
	draft.Filters, draft.Tags, draft.Scoring, draft.HitsOnly, draft.Parts = nil, nil, nil, false, nil
	for i, part := range rule.ActiveParts() {
		if len(part.Tags) > 0 || part.Scoring != nil {
			draft.Parts = append(draft.Parts, engine.StructuredPart{ID: "draft" + strconv.Itoa(i), Template: cmp.Or(part.Template, engine.StructuredTemplateExpression), Tags: part.Tags, Scoring: part.Scoring})
		}
	}
	// 每次循环至少去掉一项，因此必然结束。
	for {
		draft.fillDraft(ds)
		problems := draft.Problems()
		if len(problems) == 0 {
			c := newStructuredCompiler(ds)
			if c.relate(draft.StructuredRule, byDataset); len(c.issues) == 0 {
				var recipe structuredRecipe
				var sentence string
				if recipe.Steps, recipe.Fields, recipe.Grain, _ = c.analysis(draft.StructuredRule); len(c.issues) == 0 {
					return c.outputs(draft.StructuredRule, &recipe, &sentence)
				}
			}
			problems = c.issues
		}
		if !slices.ContainsFunc(problems, func(p engine.Issue) bool { return draft.discard(p.Field) }) {
			return nil
		}
	}
}

// outputs 按规则的输出设置取舍并排列结果字段，返回全部可选的字段。排序与取前在此之前完成，因此可以引用不输出的字段。
// 隐藏了区分各行的字段（维度或唯一键）时，结果不再声明行粒度，每行按独立的记录处理，不会被当作重复。
// 设置与默认一致时不增加步骤；有字段不输出时在文字表述中写明结果包含哪些字段。
func (c *structuredCompiler) outputs(rule engine.StructuredRule, recipe *structuredRecipe, sentence *string) []structuredColumn {
	refs := map[string]string{} // 列名 → 引用
	for id, target := range c.metrics {
		// 两个指标算出同一列时取标识较小的一个，保证每次结果一致。
		if ref := engine.StructuredMetricRef + id; refs[target.column] == "" || ref < refs[target.column] {
			refs[target.column] = ref
		}
	}
	for id, col := range c.byID {
		if c.linkOf(id) == nil || refs[col.Field] == "" {
			refs[col.Field] = id
		}
	}
	order := map[string]int{}
	for i, o := range rule.Outputs {
		order[o.Ref] = i
	}
	columns := make([]structuredColumn, 0, len(recipe.Fields))
	for _, name := range recipe.Fields {
		ref := cmp.Or(refs[name], engine.StructuredColumnRef+name)
		i, listed := order[ref]
		columns = append(columns, structuredColumn{Ref: ref, Name: name, Hidden: listed && rule.Outputs[i].Hidden})
	}
	// 没有列出的字段排在最后，彼此保持原来的先后。
	slices.SortStableFunc(columns, func(a, b structuredColumn) int {
		at := func(col structuredColumn) int {
			if i, ok := order[col.Ref]; ok {
				return i
			}
			return len(rule.Outputs)
		}
		return cmp.Compare(at(a), at(b))
	})
	var fields []string
	for _, col := range columns {
		if !col.Hidden {
			fields = append(fields, col.Name)
		}
	}
	switch {
	case len(fields) == 0:
		c.fail("/outputs", "请至少选择一个输出字段")
		return columns
	case slices.Equal(fields, recipe.Fields):
		return columns
	}
	if len(fields) < len(recipe.Fields) {
		if len(fields) <= 8 {
			*sentence += "；结果只输出「" + strings.Join(fields, "、") + "」"
		} else {
			*sentence += fmt.Sprintf("；结果只输出 %d 个字段", len(fields))
		}
	}
	pick := c.step("select")
	pick.Fields = fields
	recipe.Steps, recipe.Fields = append(recipe.Steps, pick), fields
	if slices.ContainsFunc(recipe.Grain, func(name string) bool { return !slices.Contains(fields, name) }) {
		recipe.Grain = nil
	}
	return columns
}

// newStructuredCompiler 建立一个数据集的编译器，按字段标识索引字段。
func newStructuredCompiler(ds structuredDataset) *structuredCompiler {
	c := &structuredCompiler{ds: ds, byID: map[string]engine.Column{}, wheres: map[string]string{}, names: map[string]string{}}
	for _, col := range ds.Columns {
		c.byID[cmp.Or(col.FieldID, col.Field)] = col
	}
	return c
}

// structuredResultNames 是各模板未命名时的结果名称；条件表达式沿用「汇总结果」与「明细结果」。
var structuredResultNames = map[string]string{
	engine.StructuredTemplateClassify:  "分类结果",
	engine.StructuredTemplateTag:       "标签结果",
	engine.StructuredTemplateRisk:      "风险结果",
	engine.StructuredTemplateThreshold: "阈值结果",
	engine.StructuredTemplateScore:     "评分结果",
}

// recipeNameText 去掉步骤名称不允许的字符（@ 与分隔用的间隔号）。
func recipeNameText(s string) string {
	return strings.NewReplacer("@", "", "·", "", " ", "").Replace(s)
}

// summaryRecipeName 是按维度汇总的步骤名称。
func summaryRecipeName(dims []string) string {
	if len(dims) == 0 {
		return "整体汇总结果"
	}
	names := make([]string, len(dims))
	for i, d := range dims {
		names[i] = recipeNameText(d)
	}
	return "按" + strings.Join(names, "、") + "汇总结果"
}

// dimensionNames 返回规则维度的字段名称，顺序与作者选择的一致。
func (c *structuredCompiler) dimensionNames(rule engine.StructuredRule) []string {
	names := make([]string, 0, len(rule.Dimensions))
	for _, id := range rule.Dimensions {
		if col, ok := c.byID[id]; ok {
			names = append(names, col.Field)
		}
	}
	return names
}

// numericSubject 判断规则的对象经聚合与运算后是否为数值。
func (c *structuredCompiler) numericSubject(s engine.StructuredSubject) bool {
	switch {
	case s.Operator != "", s.Aggregation == engine.StructuredAggSum, s.Aggregation == engine.StructuredAggAvg,
		s.Aggregation == engine.StructuredAggCount, s.Aggregation == engine.StructuredAggCountDistinct:
		return true
	}
	return engine.NumericFieldType(c.byID[s.FieldID].Type)
}

// operandAlias 是一个字段聚合后的列名，如「销售额合计」，带统计条件时如「销售额合计（退货）」；不聚合时就是字段名称。
// 作者给只含这一项的指标起了名称时直接使用该名称。
func (c *structuredCompiler) operandAlias(o structuredOperand) string {
	if name := c.names[o.key()]; name != "" {
		return name
	}
	name := c.byID[o.field].Field + structuredAggNames[o.aggregation]
	if label := c.whereLabel(o.where); label != "" {
		name += "（" + label + "）"
	}
	return name
}

// sideColumn 是运算一侧所在的列：引用其他指标时是该指标的结果列，否则是字段聚合后的列。
func (c *structuredCompiler) sideColumn(o structuredOperand) string {
	if id, ok := strings.CutPrefix(o.field, engine.StructuredMetricRef); ok {
		return c.metrics[id].column
	}
	return c.operandAlias(o)
}

// subjectAlias 是规则对象在结果中的列名：单个字段为聚合后的列名，两项运算时如「销售额合计与成本合计之比」「成本合计乘10000」。
func (c *structuredCompiler) subjectAlias(s engine.StructuredSubject) string {
	name := c.sideColumn(structuredOperand{s.Aggregation, s.FieldID, s.Where})
	if s.Operator == "" {
		return name
	}
	if number, ok := s.Constant(); ok {
		if s.Operator == "/" {
			return name + "除以" + number
		}
		return name + structuredArithmeticNames[s.Operator] + number
	}
	name += structuredArithmeticNames[s.Operator] + c.sideColumn(structuredOperand{s.Aggregation, s.RightFieldID, s.RightWhere})
	if s.Operator == "/" {
		name += "之比"
	}
	return name
}

// subjectText 是对象的文字表述，并检查字段是否存在、类型是否与聚合及运算相符。suffix 是对象在规则中的路径。
func (c *structuredCompiler) subjectText(s engine.StructuredSubject, suffix string) (string, bool) {
	agg := structuredAggNames[s.Aggregation]
	counted := s.Aggregation == engine.StructuredAggCount || s.Aggregation == engine.StructuredAggCountDistinct
	// operand 是一侧的文字：关联数据集的字段注明数据集，带统计条件时在后面写明只统计哪些明细。
	operand := func(id string, col engine.Column, where *engine.StructuredGroup, at string) string {
		text := "「" + col.Field + "」" + agg
		if link := c.linkOf(id); link != nil && col.Field == link.raw[id] {
			text = "「" + link.ds.Name + "」的" + text
		}
		if where != nil {
			for i, t := range where.Terms() {
				refs := []string{t.Ref}
				if t.Base != nil {
					refs = append(refs, t.Base.Ref)
				}
				// 关联数据集的指标在该数据集上汇总，此时没有本数据集的字段可供判断。
				if link := c.linkOf(id); link != nil && slices.ContainsFunc(refs, func(ref string) bool { return ref != "" && c.linkOf(ref) != link }) {
					c.fail(fmt.Sprintf("%s/conditions/%d/ref", at, i), "「%s」的指标只能按该数据集自己的字段限定条件", link.ds.Name)
				}
			}
			_, _, _, condition, _ := c.group(rowState(), *where, at)
			text += "（仅统计" + strings.TrimSpace(condition) + "）"
		}
		return text
	}
	// side 是运算一侧的文字：引用其他指标时写它的结果列；尚未算出时（汇总前的检查）只确认写法，不检查类型。
	side := func(id string, where *engine.StructuredGroup, at, whereAt, what string) (string, bool) {
		if ref, ok := strings.CutPrefix(id, engine.StructuredMetricRef); ok {
			target, known := c.metrics[ref]
			if known && !target.numeric {
				c.fail(suffix+"/operator", "%s不是数值，不能参与运算", target.text)
			}
			return target.text, true
		}
		col, ok := c.column(id, at, what)
		if !ok {
			return "", false
		}
		switch {
		case engine.NumericFieldType(col.Type) || counted:
		case s.Aggregation == engine.StructuredAggSum || s.Aggregation == engine.StructuredAggAvg:
			c.fail(suffix+"/aggregation", "「%s」不是数值，不能求%s", col.Field, agg)
		case s.Operator != "":
			c.fail(suffix+"/operator", "「%s」不是数值，不能参与运算", col.Field)
		}
		return operand(id, col, where, whereAt), true
	}
	text, ok := side(s.FieldID, s.Where, suffix+"/fieldId", suffix+"/where", "所选的指标或属性")
	if !ok || s.Operator == "" {
		return text, ok
	}
	right, constant := s.Constant()
	if !constant {
		if right, ok = side(s.RightFieldID, s.RightWhere, suffix+"/rightFieldId", suffix+"/rightWhere", "参与运算的第二个指标"); !ok {
			return "", false
		}
	}
	return text + " " + s.Operator + " " + right, true
}

// termText 是一个条件的文字表述（不含对象），并检查条件是否适用于对象的类型。
func (c *structuredCompiler) termText(operator string, value, upper any, numeric bool, suffix string) string {
	switch op := operator; {
	case op == engine.StructuredOpTop || op == engine.StructuredOpBottom:
		if !numeric {
			c.fail(suffix+"/operator", "只有数值才能排名")
		}
		n, _ := engine.WholeNumber(value)
		return fmt.Sprintf("排名%s %d 名", map[bool]string{true: "前", false: "后"}[op == engine.StructuredOpTop], n)
	case op == engine.StructuredOpIsNull:
		return "为空"
	case op == engine.StructuredOpIsNotNull:
		return "不为空"
	case op == engine.StructuredOpIn || op == engine.StructuredOpNotIn:
		list, _ := value.([]any)
		texts := make([]string, len(list))
		for i, v := range list {
			texts[i] = fmt.Sprint(c.value(v, numeric, suffix+"/value"))
		}
		return map[bool]string{true: "属于", false: "不属于"}[op == engine.StructuredOpIn] + "「" + strings.Join(texts, "、") + "」"
	case op == engine.StructuredOpBetween:
		return fmt.Sprintf("介于 %v 与 %v 之间", c.value(value, numeric, suffix+"/value"), c.value(upper, numeric, suffix+"/upper"))
	case op == engine.StructuredOpContains:
		if numeric {
			c.fail(suffix+"/operator", "数值不能用「包含」判断")
		}
		return fmt.Sprintf("包含「%v」", value)
	}
	if v := c.value(value, numeric, suffix+"/value"); numeric {
		return fmt.Sprintf("%s %v ", structuredCompareNames[operator], v)
	} else {
		return fmt.Sprintf("%s「%v」", structuredCompareNames[operator], v)
	}
}

// sentence 生成趋势规则的文字表述，例如：「销售额」合计在「区域」下按「月份」持续增长时过滤。
func (c *structuredCompiler) sentence(rule engine.StructuredRule) string {
	cond := rule.Condition
	subject, ok := c.subjectText(rule.Subject, "/subject")
	if !ok {
		return ""
	}
	var b strings.Builder
	b.WriteString(subject)
	if len(rule.Dimensions) > 0 {
		names := make([]string, 0, len(rule.Dimensions))
		for i, id := range rule.Dimensions {
			if col, ok := c.column(id, fmt.Sprintf("/dimensions/%d", i), "所选的维度"); ok {
				names = append(names, col.Field)
			}
		}
		b.WriteString("在「" + strings.Join(names, "、") + "」下")
	} else {
		b.WriteString("（全部数据）")
	}
	period, ok := c.column(cond.PeriodFieldID, "/condition/periodFieldId", "所选的期间字段")
	if !ok {
		return ""
	}
	if !c.numericSubject(rule.Subject) {
		c.fail("/condition/operator", "只有数值才能判断持续增长或下降")
	}
	b.WriteString("按「" + period.Field + "」")
	if cond.Periods > 0 {
		fmt.Fprintf(&b, "最近 %d 期", cond.Periods)
	}
	b.WriteString(map[bool]string{true: "持续增长", false: "持续下降"}[cond.Operator == engine.StructuredOpRising])
	switch rule.Action.Type {
	case engine.StructuredActionKeep:
		b.WriteString("时保留")
	case engine.StructuredActionDrop:
		b.WriteString("时过滤")
	default:
		b.WriteString("时标记为「" + rule.Action.Label + "」")
	}
	text := b.String()
	if scope := c.scopeText(rule); scope != "" {
		text = scope + "；" + text
	}
	return text
}

// value 规范化比较值：对象是数值时比较值也须是数值，并转成 JSON 数值，避免按文字比较。
func (c *structuredCompiler) value(v any, numeric bool, suffix string) any {
	if !numeric {
		return v
	}
	text := strings.TrimSpace(fmt.Sprint(v))
	if _, err := strconv.ParseFloat(text, 64); err != nil {
		c.fail(suffix, "比较值须为数值")
		return v
	}
	return json.Number(text)
}

// step 建立一个标注了当前规则编号的步骤。
func (c *structuredCompiler) step(op string) mcpProcessStep {
	return mcpProcessStep{Op: op, RuleRef: c.ref}
}

// arithmetic 在当前字段上派生两项（字段、其他指标或固定数值）的运算结果，返回列名与需要追加的步骤；
// 同一运算只派生一次。name 不为空时用作列名。引用其他指标时代入它的算式一次算完（见 sideExpr）。
func (c *structuredCompiler) arithmetic(s engine.StructuredSubject, name string, frame *structuredFrame) (string, []mcpProcessStep) {
	if s.Operator == "" {
		return c.sideColumn(structuredOperand{s.Aggregation, s.FieldID, s.Where}), nil
	}
	expr := c.formula(s)
	if existing, ok := frame.derived[expr]; ok && name == "" {
		return existing, nil
	}
	column := frame.add(cmp.Or(name, c.subjectAlias(s)))
	frame.derived[expr] = column
	step := c.step("derive")
	step.Field, step.Expr = column, expr
	return column, []mcpProcessStep{step}
}

// formula 是两项运算的算式。
func (c *structuredCompiler) formula(s engine.StructuredSubject) string {
	right, constant := s.Constant()
	switch {
	case !constant:
		right = c.sideExpr(structuredOperand{s.Aggregation, s.RightFieldID, s.RightWhere})
	case strings.HasPrefix(right, "-"):
		// 负数加括号，避免与前面的运算符连在一起。
		right = "(" + right + ")"
	}
	return c.sideExpr(structuredOperand{s.Aggregation, s.FieldID, s.Where}) + " " + s.Operator + " " + right
}

// sideExpr 是运算一侧在算式中的写法。引用由运算得出的指标时代入它的算式：结果列只保留 6 位小数，
// 很小的比值（如 数量 ÷ 销售额）再参与运算会把误差放大到看得见。算式过长时改为引用结果列。
func (c *structuredCompiler) sideExpr(o structuredOperand) string {
	if id, ok := strings.CutPrefix(o.field, engine.StructuredMetricRef); ok {
		if expr := c.metrics[id].expr; expr != "" && len(expr) < structuredExprLimit {
			return "(" + expr + ")"
		}
	}
	return "{" + c.sideColumn(o) + "}"
}

// structuredExprLimit 是代入其他指标时算式的最大长度，防止层层引用使算式无限变长。
const structuredExprLimit = 600

// match 把一个条件落到字段 field 上。排名条件需要先写出名次，这一步随 pre 返回。suffix 是条件在规则中的路径。
func (c *structuredCompiler) match(operator string, value, upper any, numeric bool, field string, frame *structuredFrame, suffix string) (pre []mcpProcessStep, m structuredMatch) {
	one := func(op string, v any) mcpDatasetFilter { return mcpDatasetFilter{Field: field, Op: op, Value: v} }
	null := mcpDatasetFilter{Field: field, Op: "is_null"}
	m.hitMatch, m.missMatch = "all", "all"
	switch op := operator; {
	case op == engine.StructuredOpTop || op == engine.StructuredOpBottom:
		n, _ := engine.WholeNumber(value)
		rank := frame.add(field + map[bool]string{true: "名次", false: "倒数名次"}[op == engine.StructuredOpTop])
		pre = append(pre, c.rankSteps(field, rank, op == engine.StructuredOpTop, nil, frame)...)
		m.hit = []mcpDatasetFilter{{Field: rank, Op: "lte", Value: n}}
		m.miss = []mcpDatasetFilter{{Field: rank, Op: "gt", Value: n}}
	case op == engine.StructuredOpBetween:
		lower, high := c.value(value, numeric, suffix+"/value"), c.value(upper, numeric, suffix+"/upper")
		m.hit = []mcpDatasetFilter{one("gte", lower), one("lte", high)}
		m.miss, m.missMatch = []mcpDatasetFilter{one("lt", lower), one("gt", high), null}, "any"
	case op == engine.StructuredOpIsNull || op == engine.StructuredOpIsNotNull:
		m.hit = []mcpDatasetFilter{{Field: field, Op: op}}
		m.miss = []mcpDatasetFilter{{Field: field, Op: structuredNegations[op]}}
	case op == engine.StructuredOpIn || op == engine.StructuredOpNotIn:
		list, _ := value.([]any)
		values := make([]any, len(list))
		for i, v := range list {
			values[i] = c.value(v, numeric, suffix+"/value")
		}
		m.hit = []mcpDatasetFilter{one(op, values)}
		m.miss = []mcpDatasetFilter{one(structuredNegations[op], values)}
	default:
		v := c.value(value, numeric, suffix+"/value")
		m.hit = []mcpDatasetFilter{one(op, v)}
		m.miss = []mcpDatasetFilter{one(structuredNegations[op], v)}
		// 大小比较遇到空值不成立：过滤命中的行时，空值没有命中，应当保留。
		if op != engine.StructuredOpEQ && op != engine.StructuredOpNE && op != engine.StructuredOpContains {
			m.miss, m.missMatch = append(m.miss, null), "any"
		}
	}
	return pre, m
}

// rankSteps 在 partition 相同的行之间按 field 写出名次列 alias，descending 为真时最大的排第 1。
// 空值没有可比的数值：排在最后，不占名次，自己的名次也为空（先排到辅助列，再只取有数值的），因此「排名后 3 名」不会选出没有数据的对象。
func (c *structuredCompiler) rankSteps(field, alias string, descending bool, partition []string, frame *structuredFrame) []mcpProcessStep {
	window := c.step("window")
	window.PartitionBy = partition
	window.OrderBy = []mcpDatasetOrder{{Field: field, Direction: map[bool]string{true: "desc", false: "asc"}[descending], Nulls: "last"}}
	raw := frame.helper(alias + "计算")
	window.Windows = []mcpWindowFunc{{Alias: raw, Fn: "rank"}}
	blank := c.step("derive")
	blank.Field = alias
	blank.Cases = []mcpDeriveCase{{When: []mcpDatasetFilter{{Field: field, Op: "is_not_null"}}, Match: "all", Value: "{" + raw + "}"}}
	return []mcpProcessStep{window, blank}
}

// act 按动作生成步骤：保留按命中条件筛选，过滤按相反条件筛选，标记新增一列「是」「否」。
func (c *structuredCompiler) act(rule engine.StructuredRule, m structuredMatch, frame *structuredFrame) mcpProcessStep {
	switch rule.Action.Type {
	case engine.StructuredActionKeep:
		step := c.step("filter")
		step.Conditions, step.Match = m.hit, m.hitMatch
		return step
	case engine.StructuredActionDrop:
		step := c.step("filter")
		step.Conditions, step.Match = m.miss, m.missMatch
		return step
	}
	step := c.step("derive")
	if frame.has(rule.Action.Label) {
		c.fail("/action/label", "标记列「%s」与已有字段或其他规则的标记重名，请换一个名称", rule.Action.Label)
	}
	step.Field = frame.add(rule.Action.Label)
	step.Cases, step.Default = []mcpDeriveCase{{When: m.hit, Match: m.hitMatch, Value: "是"}}, "否"
	return step
}

// structuredTarget 是条件或排序引用的对象在当前结果中的列，以及它是否为数值、文字中怎样称呼。
type structuredTarget struct {
	column  string
	numeric bool
	text    string
	// kind 是字段类型，按时间范围筛选时据此确定日期的写法。
	kind string
	// expr 是指标由两项运算得出时的算式，供引用它的指标代入；没有运算或带变换时为空。
	expr string
}

// analysisState 是编译一条分析规则时的状态：当前字段、各指标的结果列，以及按字段标识可引用的列。
type analysisState struct {
	rule    engine.StructuredRule
	frame   *structuredFrame
	metrics map[string]structuredTarget
	grouped bool
	// bases 是已算好的动态基准到列名的对应。
	bases map[string]string
	// scores 是各条评分规则的总分列，键为引用总分的写法（见 engine.StructuredScoreRef）。
	scores map[string]structuredTarget
}

// target 解析条件或排序的引用：指标取它的结果列（带变换时为变换后的列），字段须在当前结果中（分组后只剩维度）。
func (c *structuredCompiler) target(st *analysisState, ref, suffix string) (structuredTarget, bool) {
	if id, ok := strings.CutPrefix(ref, engine.StructuredMetricRef); ok {
		t, found := st.metrics[id]
		return t, found
	}
	if strings.HasPrefix(ref, engine.StructuredScorePrefix) {
		t, found := st.scores[ref]
		return t, found
	}
	col, ok := c.column(ref, suffix, "条件或排序引用的字段")
	if !ok {
		return structuredTarget{}, false
	}
	if st.grouped && !slices.Contains(st.rule.Dimensions, ref) {
		c.fail(suffix, "分组统计后结果中没有明细字段「%s」：请把它加入维度，或把这个条件放到「过滤」中，在汇总前筛选明细", col.Field)
		return structuredTarget{}, false
	}
	return structuredTarget{column: col.Field, numeric: engine.NumericFieldType(col.Type), text: "「" + col.Field + "」", kind: col.Type}, true
}

// bracket 把括号内的条件落成一个判断：能并入外层的直接并入，否则先逐行标出括号是否成立（1 或 0），外层只看这一列。
func (c *structuredCompiler) bracket(st *analysisState, g engine.StructuredGroup, outer, at string) (pre []mcpProcessStep, hit []mcpDatasetFilter, text string, ok bool) {
	pre, hit, match, text, ok := c.group(st, g, at)
	if !ok {
		return nil, nil, "", false
	}
	if len(g.Conditions) > 1 {
		text = "（" + strings.TrimSpace(text) + "）"
	}
	if len(hit) < 2 || match == outer {
		return pre, hit, text, true
	}
	mark := c.step("derive")
	mark.Field = st.frame.helper("括号条件")
	mark.Cases, mark.Default = []mcpDeriveCase{{When: hit, Match: match, Value: 1}}, 0
	return append(pre, mark), []mcpDatasetFilter{{Field: mark.Field, Op: "eq", Value: 1}}, text, true
}

// group 把一组条件落到当前结果上：返回排名等前置步骤、命中条件与文字。条件之间为「或」时每个条件只能展开成一个判断。
func (c *structuredCompiler) group(st *analysisState, g engine.StructuredGroup, suffix string) (pre []mcpProcessStep, hit []mcpDatasetFilter, match, text string, ok bool) {
	match = cmp.Or(g.Match, "all")
	var texts []string
	for i, t := range g.Conditions {
		at := fmt.Sprintf("%s/conditions/%d", suffix, i)
		if t.Group != nil {
			steps, filters, words, valid := c.bracket(st, *t.Group, match, at+"/group")
			if !valid {
				return nil, nil, "", "", false
			}
			pre, hit, texts = append(pre, steps...), append(hit, filters...), append(texts, words)
			continue
		}
		target, found := c.target(st, t.Ref, at+"/ref")
		if !found {
			return nil, nil, "", "", false
		}
		if t.Base != nil {
			steps, filter, words, valid := c.baseTerm(st, t, target, at)
			if !valid {
				return nil, nil, "", "", false
			}
			pre = append(pre, steps...)
			hit, texts = append(hit, filter), append(texts, target.text+words)
			continue
		}
		if t.Operator == engine.StructuredOpWithin {
			filters, words := c.withinTerm(t, target, at)
			hit, texts = append(hit, filters...), append(texts, target.text+words)
			continue
		}
		steps, m := c.match(t.Operator, t.Value, t.Upper, target.numeric, target.column, st.frame, at)
		pre = append(pre, steps...)
		hit = append(hit, m.hit...)
		texts = append(texts, strings.TrimSpace(target.text+c.termText(t.Operator, t.Value, t.Upper, target.numeric, at)))
	}
	return pre, hit, match, strings.Join(texts, map[bool]string{true: " 或 ", false: " 且 "}[match == "any"]), true
}

// closeText 在条件文字后接上后缀；文字以数字或字母结尾时中间留一个空格，便于阅读。
func closeText(text, suffix string) string {
	if n := len(text); n > 0 && text[n-1] < 0x80 && text[n-1] != ' ' {
		return text + " " + suffix
	}
	return text + suffix
}

// scopeText 是过滤条件（汇总前对明细的筛选）的文字，没有范围条件时为空。
func (c *structuredCompiler) scopeText(rule engine.StructuredRule) string {
	if rule.Scope == nil || len(rule.Scope.Conditions) == 0 {
		return ""
	}
	st := &analysisState{rule: rule, frame: &structuredFrame{derived: map[string]string{}}}
	_, _, _, text, _ := c.group(st, *rule.Scope, "/scope")
	return "仅看" + closeText(text, "的数据")
}

// scopeSteps 是范围条件的步骤：在明细上筛选。
func (c *structuredCompiler) scopeSteps(rule engine.StructuredRule, frame *structuredFrame) []mcpProcessStep {
	if rule.Scope == nil || len(rule.Scope.Conditions) == 0 {
		return nil
	}
	st := &analysisState{rule: rule, frame: frame}
	issues := len(c.issues)
	pre, hit, match, _, ok := c.group(st, *rule.Scope, "/scope")
	// 文字与步骤各解析一次，问题只记一次。
	c.issues = c.issues[:issues]
	if !ok {
		return nil
	}
	step := c.step("filter")
	step.Conditions, step.Match = hit, match
	return append(pre, step)
}

var structuredTransformNames = map[string]string{engine.StructuredTransformShare: "占全部的比例", engine.StructuredTransformRank: "排名",
	engine.StructuredTransformCumulative: "累计", engine.StructuredTransformMoM: "环比", engine.StructuredTransformYoY: "同比"}

// analysis 编译一条分析规则，各子句按固定顺序落成步骤：
//
//	范围     filter（在明细上）
//	维度指标 aggregate，两个字段的运算再 derive；不分组时只 derive
//	变换     占比、排名、累计用 window，环比、同比用 compare_period
//	评分     每个评分项 derive 一列得分，再 derive 总分
//	取舍     保留为 filter；过滤先标出命中的行再去掉，使「且」「或」与空值的含义都与保留一致
//	标记     derive（多分支），只列出命中的结果时再 filter
//	排序取前 sort、limit
//
// 返回步骤、结果字段、行粒度与规则的文字表述。
func (c *structuredCompiler) analysis(rule engine.StructuredRule) (steps []mcpProcessStep, fields, grain []string, sentence string) {
	frame := &structuredFrame{derived: map[string]string{}}
	for _, col := range c.ds.Columns {
		frame.fields = append(frame.fields, col.Field)
	}
	st := &analysisState{rule: rule, frame: frame, metrics: map[string]structuredTarget{}, scores: map[string]structuredTarget{}, grouped: rule.Grouped()}
	// rounds 是把占比取整到两位小数的步骤，放在最后：条件、排序与其他指标都用未取整的数值，接近界限时不会因取整误判。
	var rounds []mcpProcessStep
	c.metrics = st.metrics
	var parts []string
	parts = append(parts, c.relatedText()...)
	if text := c.scopeText(rule); text != "" {
		parts = append(parts, text)
	}
	c.nameOperands(rule)
	steps = append(steps, c.lookupSteps(rule, frame)...)
	steps = append(steps, c.scopeSteps(rule, frame)...)

	dims := make([]string, 0, len(rule.Dimensions))
	for i, id := range rule.Dimensions {
		if col, ok := c.column(id, fmt.Sprintf("/dimensions/%d", i), "所选的维度"); ok {
			dims = append(dims, col.Field)
		}
	}
	period := c.byID[rule.PeriodFieldID].Field
	// others 是期间以外的维度：累计、环比与同比在这些维度内按期间先后计算。
	others := slices.DeleteFunc(slices.Clone(dims), func(name string) bool { return name == period })
	grain = c.ds.Key
	var metricTexts []string
	if st.grouped {
		aggregate := c.step("aggregate")
		aggregate.GroupBy = dims
		for i, m := range rule.Metrics {
			if _, ok := c.subjectText(m.StructuredSubject, fmt.Sprintf("/metrics/%d", i)); !ok {
				return nil, nil, nil, ""
			}
		}
		if len(c.issues) > 0 {
			return nil, nil, nil, ""
		}
		var own []structuredOperand
		for _, m := range rule.Metrics {
			own = append(own, slices.DeleteFunc(operands(m.StructuredSubject), func(o structuredOperand) bool { return c.linkOf(o.field) != nil })...)
		}
		if len(own) == 0 {
			c.fail("/metrics", "请至少保留一个来自「%s」的指标；只统计关联数据集时，请直接把它选为规则的数据集", c.ds.Name)
			return nil, nil, nil, ""
		}
		pre, metrics := c.aggregateOperands(own, frame, c.operandAlias)
		steps, aggregate.Metrics = append(steps, pre...), metrics
		frame.fields = slices.Clone(dims)
		for _, m := range aggregate.Metrics {
			if frame.has(m.Alias) {
				c.fail("/metrics", "汇总列「%s」与维度重名，请调整维度或指标", m.Alias)
			}
			frame.fields = append(frame.fields, m.Alias)
		}
		steps = append(steps, aggregate)
		steps = append(steps, c.relatedMetrics(rule, dims, frame)...)
		grain = dims
	}
	// 被引用的指标先算；循环引用已由规则检查报告。
	order, _ := rule.MetricOrder()
	for _, i := range order {
		m, at := rule.Metrics[i], fmt.Sprintf("/metrics/%d", i)
		text, ok := c.subjectText(m.StructuredSubject, at)
		if !ok {
			return nil, nil, nil, ""
		}
		// 单个字段的指标起了名称时，用一步派生把汇总列复制为该名称，原列保留供其他指标使用。
		column, derive := c.arithmetic(m.StructuredSubject, m.Name, frame)
		if m.Operator == "" && m.Name != "" && m.Name != column {
			if frame.has(m.Name) {
				c.fail(at+"/name", "指标名称「%s」与已有字段重名，请换一个名称", m.Name)
			}
			rename := c.step("derive")
			rename.Field = frame.add(m.Name)
			if c.numericSubject(m.StructuredSubject) {
				rename.Expr = "{" + column + "}"
			} else {
				// 算式只算数值，文字与日期（如「最近月份」）用算式复制会变成空值，改为有值时直接取原值。
				rename.Cases = []mcpDeriveCase{{When: []mcpDatasetFilter{{Field: column, Op: "is_not_null"}}, Match: "all", Value: "{" + column + "}"}}
			}
			derive, column = append(derive, rename), rename.Field
		}
		steps = append(steps, derive...)
		if m.Operator != "" && m.Name != "" {
			// 写明名称对应的算法，后面的条件与其他指标只引用名称。
			text = "「" + column + "」（" + text + "）"
		}
		numeric := c.numericSubject(m.StructuredSubject)
		target := structuredTarget{column: column, numeric: numeric, text: "「" + column + "」"}
		if m.Operator != "" && m.Transform == "" {
			target.expr = c.formula(m.StructuredSubject)
		}
		if m.Operator == "" && m.Transform == "" && (m.Aggregation == engine.StructuredAggMax || m.Aggregation == engine.StructuredAggMin) {
			target.kind = c.byID[m.FieldID].Type
		}
		if m.Transform != "" {
			if !numeric {
				c.fail(at+"/transform", "只有数值指标才能求%s", structuredTransformNames[m.Transform])
			}
			window := c.step("window")
			switch m.Transform {
			case engine.StructuredTransformShare, engine.StructuredTransformRank:
				// 有期间时在每个期间内比较，否则在全部结果中比较。
				if period != "" {
					window.PartitionBy = []string{period}
				}
				suffix := structuredTransformNames[m.Transform]
				if m.Transform == engine.StructuredTransformShare {
					suffix = shareSuffix(period != "")
				}
				target.column = frame.add(column + suffix)
				if m.Transform == engine.StructuredTransformRank {
					steps = append(steps, c.rankSteps(column, target.column, true, window.PartitionBy, frame)...)
				} else {
					window.Windows = []mcpWindowFunc{{Alias: target.column, Fn: "share", Field: column}}
					// 占比是百分数，保留两位小数便于阅读。
					round := c.step("derive")
					round.Field, round.Expr = target.column, "round({"+target.column+"}, 2)"
					steps, rounds = append(steps, window), append(rounds, round)
				}
			case engine.StructuredTransformCumulative:
				target.column = frame.add(column + "累计")
				window.PartitionBy, window.OrderBy = others, []mcpDatasetOrder{{Field: period, Direction: "asc"}}
				window.Windows = []mcpWindowFunc{{Alias: target.column, Fn: "cumsum", Field: column}}
				steps = append(steps, window)
			default:
				compare := c.step("compare_period")
				compare.Period, compare.Mode, compare.PartitionBy, compare.Fields = period, m.Transform, others, []string{column}
				base := column + map[bool]string{true: "_上期", false: "_同期"}[m.Transform == engine.StructuredTransformMoM]
				target.column = column + "_" + structuredTransformNames[m.Transform]
				if frame.has(base) || frame.has(target.column) {
					c.fail(at+"/transform", "同一个指标的%s只需添加一次", structuredTransformNames[m.Transform])
				}
				frame.fields = append(frame.fields, base, target.column)
				steps = append(steps, compare)
			}
			target.text = "「" + target.column + "」"
			if m.Transform == engine.StructuredTransformShare {
				text += shareSuffix(period != "")
			} else {
				text += "的" + structuredTransformNames[m.Transform]
			}
		}
		st.metrics[m.ID] = target
		metricTexts = append(metricTexts, text)
	}
	switch {
	case st.grouped && len(dims) > 0:
		parts = append(parts, "按「"+strings.Join(dims, "、")+"」统计"+strings.Join(metricTexts, "、"))
	case st.grouped:
		parts = append(parts, "对全部数据统计"+strings.Join(metricTexts, "、"))
	case len(metricTexts) > 0:
		parts = append(parts, "逐行计算"+strings.Join(metricTexts, "、"))
	}

	steps = append(steps, c.baselines(st)...)
	for _, part := range rule.ActiveParts() {
		more, texts := c.part(st, part)
		steps = append(steps, more...)
		if text := strings.Join(texts, "；"); part.Name != "" && text != "" {
			parts = append(parts, "「"+part.Name+"」规则："+text)
		} else {
			parts = append(parts, texts...)
		}
	}
	// 括号的判断列与名次的计算列只用于计算，不留在结果中。
	if slices.ContainsFunc(frame.fields, func(name string) bool { return slices.Contains(frame.helpers, name) }) {
		frame.fields = slices.DeleteFunc(frame.fields, func(name string) bool { return slices.Contains(frame.helpers, name) })
		keep := c.step("select")
		keep.Fields = slices.Clone(frame.fields)
		steps = append(steps, keep)
	}
	if len(rule.Sort) > 0 {
		sort := c.step("sort")
		var texts []string
		for i, o := range rule.Sort {
			target, ok := c.target(st, o.Ref, fmt.Sprintf("/sort/%d/ref", i))
			if !ok {
				continue
			}
			direction := cmp.Or(o.Direction, "desc")
			sort.OrderBy = append(sort.OrderBy, mcpDatasetOrder{Field: target.column, Direction: direction, Nulls: "last"})
			texts = append(texts, target.text+map[bool]string{true: "降序", false: "升序"}[direction == "desc"])
		}
		if len(sort.OrderBy) > 0 {
			steps = append(steps, sort)
			parts = append(parts, "按"+strings.Join(texts, "、")+"排列")
		}
	}
	if rule.Limit > 0 {
		limit := c.step("limit")
		limit.Count = rule.Limit
		steps = append(steps, limit)
		parts = append(parts, fmt.Sprintf("取前 %d 行", rule.Limit))
	}
	steps = append(steps, rounds...)
	if len(steps) > mcpProcessStepLimit {
		c.fail("/parts", "这个数据集的规则过多，超出一次可以计算的 %d 步：请减少规则，或再添加一次数据集分开配置", mcpProcessStepLimit)
	}
	if len(steps) == 0 && len(c.issues) == 0 {
		// 没有任何计算与判断时，结果就是数据集的明细，输出哪些字段由输出设置决定。
		all := c.step("select")
		all.Fields = slices.Clone(frame.fields)
		steps, parts = append(steps, all), append(parts, "列出「"+c.ds.Name+"」的明细")
	}
	return steps, frame.fields, grain, strings.Join(parts, "；")
}

// part 把一条业务规则落成步骤，依次为评分、取舍与标记。各规则在同一份结果上接续执行。返回步骤与各项的文字表述。
func (c *structuredCompiler) part(st *analysisState, part engine.PlacedPart) (steps []mcpProcessStep, parts []string) {
	if part.Scoring != nil {
		scored, text := c.scoring(st, *part.Scoring, part.Path)
		steps, parts = append(steps, scored...), append(parts, text)
		st.scores[engine.StructuredScorePrefix+part.ID] = st.scores[engine.StructuredScoreRef]
	}
	for i, f := range part.Filters {
		at := fmt.Sprintf("%s/filters/%d", part.Path, i)
		pre, hit, match, text, ok := c.group(st, f.StructuredGroup, at)
		if !ok {
			continue
		}
		steps = append(steps, pre...)
		if f.Action == engine.StructuredActionKeep {
			keep := c.step("filter")
			keep.Conditions, keep.Match = hit, match
			steps = append(steps, keep)
			parts = append(parts, "保留"+closeText(text, "的结果"))
			continue
		}
		// 过滤：先标出命中的行，再留下没有命中的，最后去掉这一辅助列。
		flag := st.frame.add("命中过滤条件")
		mark := c.step("derive")
		mark.Field, mark.Cases, mark.Default = flag, []mcpDeriveCase{{When: hit, Match: match, Value: 1}}, 0
		drop := c.step("filter")
		drop.Conditions, drop.Match = []mcpDatasetFilter{{Field: flag, Op: "eq", Value: 0}}, "all"
		st.frame.fields = slices.DeleteFunc(st.frame.fields, func(name string) bool { return name == flag })
		keep := c.step("select")
		keep.Fields = slices.Clone(st.frame.fields)
		steps = append(steps, mark, drop, keep)
		parts = append(parts, "过滤掉"+closeText(text, "的结果"))
	}
	for i, tag := range part.Tags {
		at := fmt.Sprintf("%s/tags/%d", part.Path, i)
		step := c.step("derive")
		var branches []string
		for j, branch := range tag.Cases {
			pre, hit, match, text, ok := c.group(st, branch.StructuredGroup, fmt.Sprintf("%s/cases/%d", at, j))
			if !ok {
				continue
			}
			steps = append(steps, pre...)
			step.Cases = append(step.Cases, mcpDeriveCase{When: hit, Match: match, Value: branch.Value})
			branches = append(branches, closeText(text, "时为「"+branch.Value+"」"))
		}
		if st.frame.has(tag.Label) {
			c.fail(at+"/label", "标记列「%s」与已有字段或指标重名，请换一个名称", tag.Label)
		}
		step.Field, step.Default = st.frame.add(tag.Label), tag.Default
		steps = append(steps, step)
		note := "标记「" + tag.Label + "」：" + strings.Join(branches, "，")
		if tag.Default != "" {
			note += "，其余为「" + tag.Default + "」"
		}
		parts = append(parts, note)
	}
	if part.HitsOnly && len(part.Tags) > 0 {
		// 命中任一列标记的分支即保留；取值与「其余」相同的分支不算命中。
		only := c.step("filter")
		only.Match = "any"
		for _, tag := range part.Tags {
			var values []any
			for _, branch := range tag.Cases {
				if branch.Value != tag.Default && !slices.Contains(values, any(branch.Value)) {
					values = append(values, branch.Value)
				}
			}
			if len(values) > 0 {
				only.Conditions = append(only.Conditions, mcpDatasetFilter{Field: tag.Label, Op: "in", Value: values})
			}
		}
		if len(only.Conditions) > 0 {
			steps, parts = append(steps, only), append(parts, "只列出命中的结果")
		}
	}
	return steps, parts
}

// scoring 把评分落成步骤：每个评分项派生一列得分（满足条件得分值，否则 0），再加总为总分列。
// 各项得分保留在结果中，便于核对总分的来历。返回步骤与文字，并登记总分供取舍、评级与排序引用。path 是所在业务规则的路径。
func (c *structuredCompiler) scoring(st *analysisState, s engine.StructuredScoring, path string) (steps []mcpProcessStep, text string) {
	number := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	label := cmp.Or(s.Label, "总分")
	if st.frame.has(label) {
		c.fail(path+"/scoring/label", "总分列「%s」与已有字段或指标重名，请换一个名称", label)
	}
	var terms, notes []string
	for i, item := range s.Items {
		pre, hit, match, words, ok := c.group(st, item.StructuredGroup, fmt.Sprintf("%s/scoring/items/%d", path, i))
		if !ok {
			continue
		}
		step := c.step("derive")
		step.Field = st.frame.add(cmp.Or(item.Name, "评分项"+strconv.Itoa(i+1)) + "得分")
		step.Cases, step.Default = []mcpDeriveCase{{When: hit, Match: match, Value: item.Points}}, 0
		steps = append(append(steps, pre...), step)
		terms = append(terms, "{"+step.Field+"}")
		change := "加 " + number(item.Points)
		if item.Points < 0 {
			change = "扣 " + number(-item.Points)
		}
		notes = append(notes, closeText(words, change+" 分"))
	}
	if s.Base != 0 {
		terms = append([]string{number(s.Base)}, terms...)
		notes = append([]string{"起始 " + number(s.Base) + " 分"}, notes...)
	}
	total := c.step("derive")
	total.Field, total.Expr = st.frame.add(label), strings.Join(terms, " + ")
	st.scores[engine.StructuredScoreRef] = structuredTarget{column: total.Field, numeric: true, text: "「" + total.Field + "」"}
	return append(steps, total), "评分「" + label + "」：" + strings.Join(notes, "，")
}

// shareSuffix 是占比列名与文字的后缀，写明分母：占比在结果条件之前计算，分母是范围内的全部结果，有期间时是同期的全部结果。
func shareSuffix(period bool) string {
	if period {
		return "占同期全部的比例"
	}
	return "占全部的比例"
}

// nameOperands 登记作者给单项指标起的名称，汇总列直接使用它，结果中不会多出一列默认名称。
// 名称与字段重名，或同一项汇总还被其他指标使用时不登记，仍按默认名称汇总后另行复制。
func (c *structuredCompiler) nameOperands(rule engine.StructuredRule) {
	uses, named := map[string]int{}, map[string]int{}
	for _, m := range rule.Metrics {
		named[m.Name]++
		for _, o := range operands(m.StructuredSubject) {
			uses[o.key()]++
		}
	}
	for _, m := range rule.Metrics {
		if m.Operator != "" {
			continue
		}
		o := structuredOperand{m.Aggregation, m.FieldID, m.Where}
		taken := false
		for _, col := range c.byID {
			taken = taken || col.Field == m.Name
		}
		if m.Name != "" && m.Aggregation != engine.StructuredAggNone && uses[o.key()] == 1 && named[m.Name] == 1 && !taken {
			c.names[o.key()] = m.Name
		}
	}
}

// trendSteps 是趋势规则的步骤：按维度与期间汇总，取上期值比较并标记，再按维度统计满足的期数后判断。返回步骤与结果字段。
//
// 「持续增长」指每一期都比上一期高：全部期间时要求增长期数等于期数减一且至少有两期；
// 指定最近 N 期时只看最近的 N-1 次比较，要求全部为增长。
func (c *structuredCompiler) trendSteps(rule engine.StructuredRule) ([]mcpProcessStep, []string) {
	s, cond := rule.Subject, rule.Condition
	rising := cond.Operator == engine.StructuredOpRising
	word := map[bool]string{true: "增长", false: "下降"}[rising]
	period := c.byID[cond.PeriodFieldID].Field
	dims := c.dimensionNames(rule)

	source := &structuredFrame{derived: map[string]string{}}
	for _, col := range c.ds.Columns {
		source.fields = append(source.fields, col.Field)
	}
	steps := c.scopeSteps(rule, source)
	aggregate := c.step("aggregate")
	aggregate.GroupBy = append(slices.Clone(dims), period)
	pre, metrics := c.aggregateOperands(operands(s), source, c.operandAlias)
	steps, aggregate.Metrics = append(steps, pre...), metrics
	frame := &structuredFrame{fields: slices.Clone(aggregate.GroupBy), derived: map[string]string{}}
	for _, m := range aggregate.Metrics {
		frame.fields = append(frame.fields, m.Alias)
	}
	steps = append(steps, aggregate)
	metric, derive := c.arithmetic(s, "", frame)
	steps = append(steps, derive...)

	previous, flag := frame.add("上期"+metric), frame.add(word+"标记")
	lag := c.step("window")
	lag.PartitionBy, lag.OrderBy = dims, []mcpDatasetOrder{{Field: period, Direction: "asc"}}
	lag.Windows = []mcpWindowFunc{{Alias: previous, Fn: "lag", Field: metric, Offset: 1}}
	mark := c.step("derive")
	mark.Field = flag
	mark.Cases = []mcpDeriveCase{{When: []mcpDatasetFilter{{Expr: "{" + metric + "} " + map[bool]string{true: ">", false: "<"}[rising] + " {" + previous + "}"}}, Value: 1}}
	mark.Default = 0
	steps = append(steps, lag, mark)

	if cond.Periods > 0 {
		recent := frame.add("倒序期次")
		number := c.step("window")
		number.PartitionBy, number.OrderBy = dims, []mcpDatasetOrder{{Field: period, Direction: "desc"}}
		number.Windows = []mcpWindowFunc{{Alias: recent, Fn: "row_number"}}
		latest := c.step("filter")
		latest.Conditions, latest.Match = []mcpDatasetFilter{{Field: recent, Op: "lte", Value: cond.Periods - 1}}, "all"
		steps = append(steps, number, latest)
	}

	counted, total := word+"期数", "比较期数"
	if cond.Periods == 0 {
		total = "期数"
	}
	summary := c.step("aggregate")
	summary.GroupBy = dims
	summary.Metrics = []mcpDatasetMetric{{Alias: total, Op: "count", Field: period}, {Alias: counted, Op: "sum", Field: flag}}
	steps = append(steps, summary)
	result := &structuredFrame{fields: append(slices.Clone(dims), total, counted), derived: map[string]string{}}

	m := structuredMatch{hitMatch: "all", missMatch: "any"}
	if cond.Periods > 0 {
		need := cond.Periods - 1
		m.hit = []mcpDatasetFilter{{Field: counted, Op: "gte", Value: need}}
		m.miss = []mcpDatasetFilter{{Field: counted, Op: "lt", Value: need}}
	} else {
		m.hit = []mcpDatasetFilter{{Expr: "{" + counted + "} >= {" + total + "} - 1"}, {Field: total, Op: "gte", Value: 2}}
		m.miss = []mcpDatasetFilter{{Expr: "{" + counted + "} < {" + total + "} - 1"}, {Field: total, Op: "lt", Value: 2}}
	}
	steps = append(steps, c.act(rule, m, result))
	return steps, result.fields
}

// design 把映射结果转成加工设计：每套步骤一个 Recipe，交付的结果各列一项 Output，用途写明它落实的规则。
func (p structuredPlan) design() ([]planRecipe, []design.Output) {
	recipes := make([]planRecipe, 0, len(p.Recipes))
	var outputs []design.Output
	for _, r := range p.Recipes {
		steps, _ := json.Marshal(r.Steps)
		recipe := planRecipe{Name: r.Name, Input: r.Input, Steps: steps}
		if r.ref != "" {
			recipe.Datasets = []string{r.ref}
		}
		recipes = append(recipes, recipe)
		if !r.Output {
			continue
		}
		focus := make([]string, 0, len(r.RuleIDs))
		for _, id := range r.RuleIDs {
			focus = append(focus, p.Sentences[id])
		}
		outputs = append(outputs, design.Output{From: r.Name, Grain: append([]string{}, r.Grain...), Fields: r.Fields,
			UsedBy: []design.Use{{Type: design.UseConclusion, Focus: strings.Join(focus, "\n")}}})
	}
	return recipes, outputs
}

// structuredConfigDatasets 按配置与登记的结果表列出可供规则使用的数据集，字段取自结果表。用于保存时生成规则文字与页面上的映射展示。
func (s *Server) structuredConfigDatasets(t *tenantState, cfg engine.Config) []structuredDataset {
	var out []structuredDataset
	for i, ds := range sceneDatasets(cfg) {
		binding, ok := s.resolveTable(t, ds.TableID)
		if !ok {
			continue
		}
		item := structuredDataset{ID: rulePreviewScope(cfg, ds.DatasetID), Name: effectDatasetName(ds, binding.Table.Name, i)}
		names := map[string]string{}
		for _, f := range binding.Table.Fields {
			name := cmp.Or(f.Alias, f.ID)
			names[f.ID] = name
			item.Columns = append(item.Columns, engine.Column{FieldID: f.ID, Field: name, Label: name, Type: f.Type})
		}
		for _, id := range ds.UniqueKey {
			if name := names[id]; name != "" {
				item.Key = append(item.Key, name)
			}
		}
		out = append(out, item)
	}
	return out
}

// structuredDraftRules 把结构化规则转成规则草稿：每条规则一条，内容是它的文字表述。无法映射的规则没有文字，不会进入链路。
// 下游的规则卡片、链路依据、发布快照与结论撰写都读取这些草稿，因此结构化规则无需另外适配。
func structuredDraftRules(rules []engine.StructuredRule, plan structuredPlan) []engine.AgentRule {
	out := make([]engine.AgentRule, 0, len(rules))
	for _, rule := range rules {
		sentence := plan.Sentences[rule.RuleID]
		out = append(out, engine.AgentRule{RuleID: rule.RuleID, Name: truncateRunes(cmp.Or(sentence, "结构化规则"), 100), Type: "other",
			Enabled: rule.Enabled && sentence != "", Instruction: sentence,
			RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: plan.relatedDatasets(rule)}})
	}
	return out
}

// withStructuredDrafts 在保存结构化配置的分析单元时，按结构化规则重新生成规则草稿，并清除旧版的样式草稿与润色结果：
// 结构化规则是唯一的来源，草稿只是它的派生内容。配置无法解析时原样返回，由校验给出问题。
func (s *Server) withStructuredDrafts(t *tenantState, raw json.RawMessage) (json.RawMessage, error) {
	cfg, err := engine.DecodeConfig(raw)
	if err != nil || !cfg.Structured() {
		return raw, nil
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, err
	}
	plan := compileStructuredRules(cfg.StructuredRules, s.structuredConfigDatasets(t, cfg))
	if document["agentLogicRules"], err = json.Marshal(structuredDraftRules(cfg.StructuredRules, plan)); err != nil {
		return nil, err
	}
	delete(document, "agentStyleRules")
	delete(document, "ruleOptimization")
	return json.Marshal(document)
}

// structuredRuleIssues 返回结构化规则中无法映射到算子链路的问题，随配置校验一并给出。
func (s *Server) structuredRuleIssues(t *tenantState, cfg engine.Config) []engine.Issue {
	if !cfg.Structured() {
		return nil
	}
	return compileStructuredRules(cfg.StructuredRules, s.structuredConfigDatasets(t, cfg)).Issues
}

// structuredRuleMapping 返回表单中结构化规则映射出的算子链路，供规则页在保存前实时展示：各规则的文字与编号、
// 每套步骤及其依据的规则，以及无法映射的规则与原因。只读取配置与结果表登记，不读取业务数据。
func (s *Server) structuredRuleMapping(rq *request) (any, int, error) {
	var input struct {
		Config json.RawMessage `json:"config"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	cfg, err := engine.DecodeConfig(input.Config)
	if err != nil {
		return nil, 0, badConfig("/config", "无法读取分析单元配置")
	}
	if !s.sceneConfigAccess(rq, cfg, false) {
		return nil, 0, denied()
	}
	datasets := s.structuredConfigDatasets(rq.tenant, cfg)
	plan := compileStructuredRules(cfg.StructuredRules, datasets)
	rules := make([]body, 0, len(cfg.StructuredRules))
	for _, rule := range cfg.StructuredRules {
		rules = append(rules, body{"ruleId": rule.RuleID, "ref": plan.Refs[rule.RuleID], "sentence": plan.Sentences[rule.RuleID],
			"columns": append([]structuredColumn{}, plan.Columns[rule.RuleID]...)})
	}
	return body{"rules": rules, "flow": plan.flow(cfg, datasets), "issues": append([]engine.Issue{}, plan.Issues...)}, 200, nil
}

// flow 把映射结果整理成与已发布链路相同的流程说明，页面用同一套流程图展示：数据集编号为 d1…，每套步骤一个结果 p1…，
// 规则按链路编号列为步骤的依据，交付的结果列入设计的输出。
func (p structuredPlan) flow(cfg engine.Config, datasets []structuredDataset) chainFlow {
	flow := chainFlow{Datasets: []chainFlowDataset{}, Names: map[string]string{}}
	source := map[string]string{}
	for i, ds := range datasets {
		id := "d" + strconv.Itoa(i+1)
		source[ds.ID], flow.Names[id] = id, ds.Name
	}
	results := map[string]string{}
	for i, r := range p.Recipes {
		id := nextProcessedID(i)
		results[r.Name] = id
		out := chainFlowDataset{ID: id, Name: r.Name + recipeSeparator + r.Dataset, Input: cmp.Or(results[r.Input], source[r.DatasetID]), Source: source[r.DatasetID],
			Columns: []processedColumn{}, Steps: make([]chainFlowStep, 0, len(r.Steps))}
		for j, step := range r.Steps {
			var detail body
			raw, _ := json.Marshal(step)
			_ = json.Unmarshal(raw, &detail)
			// 关联对象换成流程图中的编号：前面步骤的结果，或原始数据集。
			if step.With != "" {
				detail["with"] = cmp.Or(results[step.With], source[step.With], step.With)
			}
			out.Steps = append(out.Steps, chainFlowStep{Index: j + 1, Op: step.Op, RuleRef: step.RuleRef, Detail: detail})
		}
		flow.Datasets = append(flow.Datasets, out)
	}
	for _, rule := range cfg.StructuredRules {
		ref, ok := p.Refs[rule.RuleID]
		if !ok {
			continue
		}
		kind := engine.CardFilter
		if n := rule.Normalized(); len(n.Metrics) > 0 || slices.ContainsFunc(n.ActiveParts(), func(p engine.PlacedPart) bool { return len(p.Tags) > 0 || p.Scoring != nil }) {
			kind = engine.CardCalculation
		}
		flow.Rules = append(flow.Rules, chainFlowRule{Ref: ref, Title: "规则 " + strings.TrimPrefix(ref, "L"), Kind: kind, Instruction: p.Sentences[rule.RuleID]})
	}
	if recipes, outputs := p.design(); len(outputs) > 0 {
		flow.Design = designView(&design.Design{Unit: cfg.Name, Recipes: recipes, Outputs: outputs})
	}
	return flow
}

// pairInputs 把规则中逐行关联所用的对应字段登记到被关联的数据集上，作为作者指定的关联键。
// 没有声明唯一键的数据集按全部维度推断，不登记时「用门店编号带入区域」这类关联会被当作可能重复而拒绝。
func (p structuredPlan) pairInputs(job *unitAnalysisJob) {
	for _, r := range p.Recipes {
		for _, step := range r.Steps {
			i := slices.IndexFunc(job.inputs, func(in conclusionDatasetInput) bool { return step.Op == "join" && in.ID == step.With })
			if i < 0 {
				continue
			}
			key := make([]string, 0, len(step.On))
			for _, on := range step.On {
				key = append(key, cmp.Or(on.Right, on.Left))
			}
			if len(key) > 0 {
				job.inputs[i].paired = append(slices.Clip(job.inputs[i].paired), key)
			}
		}
	}
}

// structuredJobPlan 按本次编排实际读到的数据集与字段映射规则，并把规则编号换成规则卡片的编号。
// 没有读到的数据集（读取失败或未配置）上的规则会记入 Issues。
func structuredJobPlan(job *unitAnalysisJob, handler *ruleConfigMCPHandler) structuredPlan {
	byID := map[string]conclusionDatasetInput{}
	for _, in := range job.inputs {
		byID[in.ID] = in
	}
	var datasets []structuredDataset
	for scope, id := range job.ids {
		if in, ok := byID[id]; ok {
			datasets = append(datasets, structuredDataset{ID: scope, Ref: id, Name: in.Name, Columns: in.Columns, Key: in.key.Fields})
		}
	}
	slices.SortFunc(datasets, func(a, b structuredDataset) int {
		return cmp.Or(cmp.Compare(datasetOrdinal(a.Ref), datasetOrdinal(b.Ref)), cmp.Compare(a.ID, b.ID))
	})
	plan := compileStructuredRules(job.structured, datasets)
	plan.pairInputs(job)
	// 规则卡片由规则草稿生成，编号以卡片为准；两者顺序一致，这里只是防止草稿与规则不同步。
	cards := map[string]string{}
	for _, ref := range handler.logicCardRefs() {
		for _, id := range ref.Card.SourceRuleIDs {
			cards[id] = ref.ID
		}
	}
	renamed := map[string]string{}
	for id, ref := range plan.Refs {
		card, ok := cards[id]
		if !ok {
			plan.Issues = append(plan.Issues, engine.Issue{Code: "INVALID_CONFIGURATION", Message: "规则「" + plan.Sentences[id] + "」在保存后有改动，请保存后重新编排"})
			continue
		}
		renamed[ref], plan.Refs[id] = card, card
	}
	for i := range plan.Recipes {
		for j := range plan.Recipes[i].Steps {
			refs := strings.Split(plan.Recipes[i].Steps[j].RuleRef, "、")
			for k, ref := range refs {
				refs[k] = cmp.Or(renamed[ref], ref)
			}
			plan.Recipes[i].Steps[j].RuleRef = strings.Join(refs, "、")
		}
	}
	return plan
}

// runStructuredDesign 是结构化规则的加工设计：由平台按规则直接映射出步骤与输出，在本次数据上执行并核验，不调用智能体。
// 映射或执行失败时返回 422 并指出是哪条规则，由作者在规则页修正。
func (s *Server) runStructuredDesign(ctx context.Context, job *unitAnalysisJob, handler *ruleConfigMCPHandler) error {
	started := time.Now()
	mapped := structuredJobPlan(job, handler)
	if len(mapped.Issues) > 0 {
		reasons := make([]string, 0, len(mapped.Issues))
		for _, problem := range mapped.Issues {
			reasons = append(reasons, problem.Message)
		}
		return issue(422, "CALCULATION_INCOMPLETE", "结构化规则无法映射到算子链路："+strings.Join(slices.Compact(reasons), "；")+"。请在规则配置中修正后重新编排。", "/structuredRules")
	}
	if len(mapped.Recipes) == 0 {
		return issue(422, "CALCULATION_INCOMPLETE", "没有启用的结构化规则，无法生成算子链路。请先在规则配置中添加规则。", "/structuredRules")
	}
	if err := rulePreviewStep(ctx, "executing", "process", fmt.Sprintf("已按 %d 条结构化规则映射出 %d 套加工步骤，正在执行并核验。", len(mapped.Refs), len(mapped.Recipes))); err != nil {
		return err
	}
	plan := newProcessingPlanHandler(handler)
	plan.mu.Lock()
	plan.recipes, plan.outputs = mapped.design()
	plan.mu.Unlock()
	result := plan.run(ctx, json.RawMessage(`{}`))
	adopted := plan.settle()
	slog.InfoContext(ctx, "processing design finished", "request_id", job.requestID, "title", job.title, "source", "structured", "adopted", adopted, "passed", plan.passed,
		"recipes", len(plan.recipes), "outputs", len(plan.outputs), "datasets", len(job.inputs), "duration_ms", time.Since(started).Milliseconds())
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !adopted {
		return issue(422, "CALCULATION_INCOMPLETE", "结构化规则映射的算子链路没有执行成功："+structuredRunFailure(result)+"请检查规则所选的字段与取值后重新编排。", "/structuredRules")
	}
	message := "结构化规则已映射为算子链路，执行并通过核验。"
	if !plan.passed {
		message = "结构化规则已映射为算子链路并执行，部分核对项没有通过，将在结论中标明。"
	}
	return rulePreviewStep(ctx, "executing", "process", message)
}

// structuredRunFailure 从执行结果中取出各步骤的报错，合成一句说明；没有具体报错时为空。
func structuredRunFailure(result mcpToolResult) string {
	raw, _ := json.Marshal(result.StructuredContent)
	var out struct {
		Error  string `json:"error"`
		Errors []struct {
			Recipe  string `json:"recipe"`
			Name    string `json:"name"`
			Message string `json:"message"`
			Error   string `json:"error"`
		} `json:"errors"`
	}
	_ = json.Unmarshal(raw, &out)
	var reasons []string
	if out.Error != "" {
		reasons = append(reasons, out.Error)
	}
	for _, e := range out.Errors {
		reasons = append(reasons, strings.TrimSpace(cmp.Or(e.Recipe, e.Name)+" "+cmp.Or(e.Message, e.Error)))
	}
	if len(reasons) == 0 {
		return ""
	}
	return strings.Join(reasons, "；") + "。"
}

// structuredWritingNote 是交给撰写者的范围说明：点选式规则的结论只写规则的结果，不另行统计规则以外的内容。
const structuredWritingNote = "本单元的规则由作者逐项点选配置，结论只依据各加工结果（即规则的输出）撰写：按设计思路的结构逐条说明每条规则得到了什么，" +
	"先写满足规则的对象与数值，再写由这些结果可以直接得出的判断。不要查询原始数据集另行统计规则以外的整体概况、构成、排名或均值；" +
	"设计思路要求、而加工结果中没有的内容，写明目前没有对应的规则，不自行补算。"

// percentColumns 从加工步骤找出以百分数表示的列：占全部的比例，以及环比、同比。
// 结果只存数值，表头须注明单位；两个指标相除得到的是小数，不在其中。
func percentColumns(call json.RawMessage) map[string]bool {
	var args mcpProcessDatasetArgs
	_ = json.Unmarshal(call, &args)
	out := map[string]bool{}
	for _, step := range args.Steps {
		for _, w := range step.Windows {
			if w.Fn == "share" {
				out[w.Alias] = true
			}
		}
		if step.Op == "compare_period" {
			for _, field := range step.Fields {
				out[field+"_"+structuredTransformNames[step.Mode]] = true
			}
		}
	}
	return out
}

// structuredBrief 在没有设计思路时由平台直接成稿：每份规则结果一节，先写明依据的规则与结果行数，再列出结果表。
// 结论因此只包含规则的结果，不经过模型撰写；写了设计思路的单元仍由撰写者按设计思路成文（见 structuredWritingNote）。
// 不适用（不是点选式规则、有设计思路或加工核验有失败）时返回 nil。
func (h *ruleConfigMCPHandler) structuredBrief(ctx context.Context) *topicConclusionReport {
	job := h.job
	if len(job.structured) == 0 || !job.orchestrating || strings.TrimSpace(job.design) != "" || len(job.inputs) == 0 {
		return nil
	}
	verification := h.runVerification()
	if len(verification.Failures) > 0 {
		return nil
	}
	h.mu.Lock()
	processed, plan := slices.Clone(h.processed), h.design
	h.mu.Unlock()
	outputs, finals := replayedOutputs(processed)
	if len(finals) == 0 {
		return nil
	}
	opt := h.ruleOptimization()
	style := publishedAmountStyle("", opt)
	report := &topicConclusionReport{Title: job.title, Method: "unit-analysis", Verification: &verification, bound: true}
	h.attachChain(report)
	section := job.inputs[0].Section
	for _, i := range finals {
		d, p := outputs[i], processed[i]
		name := recipeOf(p.Name)
		var rules []string
		if o := plan.Output(name); o != nil {
			for _, use := range o.UsedBy {
				if use.Type == design.UseConclusion {
					rules = append(rules, strings.Split(use.Focus, "\n")...)
				}
			}
		}
		lead := topicConclusionBlock{Heading: name, Layout: "bullets"}
		// 规则的文字由各子句组成，逐条列出便于对照：范围、统计口径、取舍、标记与排序。
		for _, rule := range rules {
			for _, clause := range strings.Split(rule, "；") {
				lead.Items = append(lead.Items, "规则："+clause)
			}
		}
		source := cmp.Or(p.SourceName, p.Source)
		if d.Table.Total == 0 {
			lead.Items = append(lead.Items, "结果：「"+source+"」中没有符合规则的数据。")
			report.Sections = append(report.Sections, lead)
			continue
		}
		grain := "行"
		if o := plan.Output(name); o != nil && len(o.Grain) > 0 {
			grain = "个「" + strings.Join(o.Grain, "、") + "」"
		}
		lead.Items = append(lead.Items, fmt.Sprintf("结果：按规则处理「%s」后，得到 %d %s，明细见下表。", source, d.Table.Total, grain))
		d.Label = name
		table := detailSection(d, renderSetsFor(opt, d.Dataset), style)
		percents := percentColumns(p.Call)
		for j, title := range table.Columns {
			if percents[title] {
				table.Columns[j] = title + "（%）"
			}
		}
		report.Sections = append(report.Sections, lead, table)
		for _, f := range replayFacts(section, section+"/"+p.ID, d) {
			report.Evidence = append(report.Evidence, topicConclusionEvidence{ID: f.ID, SectionCode: f.Section, Values: map[string]string{"指标": f.Definition, "结果": f.DisplayValue}})
		}
	}
	_ = rulePreviewStep(ctx, "validating", "verifyText", fmt.Sprintf("已按 %d 份规则结果直接生成结论，内容只来自规则的输出。", len(finals)))
	slog.InfoContext(ctx, "structured brief composed", "title", job.title, "outputs", len(finals))
	return report
}
