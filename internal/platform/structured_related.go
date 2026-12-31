package platform

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

// 本文件实现点选式规则中需要多步配合的能力：带条件的指标、跨数据集，以及与动态基准比较。
//
//	带条件的指标  先逐行标出满足条件的明细，再把不满足的行按 0 或空值计入汇总，因此各指标的条件互不影响
//	跨数据集      关联字段用作维度或条件时逐行带入；用作指标时先在关联数据集上按维度汇总，再与本数据集的汇总对齐
//	动态基准      平均值、最大值与最小值在结果条件之前按全部结果算好，取舍不会改变基准

// structuredOperand 是指标的一侧：对一个字段按条件汇总。
type structuredOperand struct {
	aggregation, field string
	where              *engine.StructuredGroup
}

// operands 列出对象两侧需要从数据中汇总的字段；固定数值与引用的其他指标不需要汇总，不在其中。
func operands(s engine.StructuredSubject) []structuredOperand {
	var out []structuredOperand
	if !strings.HasPrefix(s.FieldID, engine.StructuredMetricRef) {
		out = append(out, structuredOperand{s.Aggregation, s.FieldID, s.Where})
	}
	if s.Operator != "" && s.RightFieldID != "" && !strings.HasPrefix(s.RightFieldID, engine.StructuredMetricRef) {
		out = append(out, structuredOperand{s.RightAgg(), s.RightFieldID, s.RightWhere})
	}
	return out
}

// key 是汇总的唯一标识，内容相同的汇总只算一次。
func (o structuredOperand) key() string {
	return jsonFingerprint([]any{o.aggregation, o.field, o.where})
}

// structuredLink 是规则关联的一个数据集。prefix 是与已有字段重名时加在前面的文字，raw 是关联字段引用到原字段名称的对应。
type structuredLink struct {
	engine.StructuredRelated
	ds     structuredDataset
	prefix string
	raw    map[string]string
	at     string
}

// plainColumn 去掉列名不允许的字符，用于由数据集名称或条件文字拼出的列名。
func plainColumn(s string) string {
	return strings.NewReplacer("{", "", "}", "", "[", "", "]", "", "@", "", "·", "", "「", "", "」", "", " ", "").Replace(s)
}

// relate 登记规则关联的数据集，把它们的字段按「rel:数据集:字段」加入可引用的字段。与已有字段重名时冠以数据集名称。
func (c *structuredCompiler) relate(rule engine.StructuredRule, datasets map[string]*structuredDataset) {
	taken := map[string]bool{}
	for _, col := range c.ds.Columns {
		taken[col.Field] = true
	}
	for i, related := range rule.Related {
		at := fmt.Sprintf("/related/%d", i)
		ds := datasets[related.DatasetID]
		if ds == nil {
			c.fail(at+"/datasetId", "关联的数据集不存在或尚未配置结果表")
			continue
		}
		link := structuredLink{StructuredRelated: related, ds: *ds, raw: map[string]string{}, at: at}
		link.prefix = plainColumn(ds.Name) + "_"
		for n := 2; slices.ContainsFunc(ds.Columns, func(col engine.Column) bool { return taken[link.prefix+col.Field] }); n++ {
			link.prefix = plainColumn(ds.Name) + strconv.Itoa(n) + "_"
		}
		for _, col := range ds.Columns {
			id := col.FieldID
			if id == "" {
				id = col.Field
			}
			ref := engine.StructuredRelatedRef + related.DatasetID + ":" + id
			link.raw[ref] = col.Field
			if taken[col.Field] {
				col.Field = link.prefix + col.Field
			}
			taken[col.Field] = true
			c.byID[ref] = col
		}
		c.links = append(c.links, link)
		// 对应字段在此核对，之后生成文字与步骤时都可直接使用。
		for j, k := range link.Keys {
			c.column(k.Left, fmt.Sprintf("%s/keys/%d/left", at, j), "对应字段")
			c.column(engine.StructuredRelatedRef+link.DatasetID+":"+k.Right, fmt.Sprintf("%s/keys/%d/right", at, j), "对应字段")
		}
	}
}

// linkOf 返回字段所属的关联数据集，本数据集的字段返回 nil。
func (c *structuredCompiler) linkOf(ref string) *structuredLink {
	id, _, ok := engine.RelatedField(ref)
	if !ok {
		return nil
	}
	for i := range c.links {
		if c.links[i].DatasetID == id {
			return &c.links[i]
		}
	}
	return nil
}

// datasetName 是字段所属数据集的名称，用于问题说明。
func (c *structuredCompiler) datasetName(ref string) string {
	if link := c.linkOf(ref); link != nil {
		return link.ds.Name
	}
	return c.ds.Name
}

// rowReferences 列出须在明细上取得的字段：维度、范围条件，以及本数据集指标的统计条件；不分组时为规则引用的全部字段。
// 关联数据集自己的指标在该数据集上汇总，其字段与统计条件不需要带入明细。
func (c *structuredCompiler) rowReferences(rule engine.StructuredRule) []string {
	if !rule.Grouped() {
		// 对应字段不算在内：只有确实带入了字段的关联才需要它们（见 lookupSteps）。
		rule.Related = nil
		return rule.References()
	}
	row := engine.StructuredRule{Dimensions: rule.Dimensions, Scope: rule.Scope}
	for _, m := range rule.Metrics {
		for _, o := range operands(m.StructuredSubject) {
			if c.linkOf(o.field) == nil {
				row.Filters = append(row.Filters, engine.StructuredFilter{StructuredGroup: groupValue(o.where)})
			}
		}
	}
	return row.References()
}

// groupValue 取条件组的内容，没有条件时为空组。
func groupValue(g *engine.StructuredGroup) engine.StructuredGroup {
	if g == nil {
		return engine.StructuredGroup{}
	}
	return *g
}

// lookupSteps 把明细上用到的关联字段逐行带入。某个关联的对应字段来自前一个关联时，前一个关联也须带入该字段。
// 关联数据集中同一对应值有多行且取值不同时，执行会报错并指出是哪几行，不会任取一行。
func (c *structuredCompiler) lookupSteps(rule engine.StructuredRule, frame *structuredFrame) []mcpProcessStep {
	need := map[string]bool{}
	for _, ref := range c.rowReferences(rule) {
		need[ref] = true
	}
	uses := func(link structuredLink) []string {
		var out []string
		for _, col := range link.ds.Columns {
			id := col.FieldID
			if id == "" {
				id = col.Field
			}
			if ref := engine.StructuredRelatedRef + link.DatasetID + ":" + id; need[ref] {
				out = append(out, ref)
			}
		}
		return out
	}
	for i := len(c.links) - 1; i >= 0; i-- {
		if len(uses(c.links[i])) > 0 {
			for _, k := range c.links[i].Keys {
				need[k.Left] = true
			}
		}
	}
	var steps []mcpProcessStep
	for _, link := range c.links {
		refs := uses(link)
		if len(refs) == 0 {
			continue
		}
		var on []mcpJoinKey
		for j, k := range link.Keys {
			at := fmt.Sprintf("%s/keys/%d", link.at, j)
			ref := engine.StructuredRelatedRef + link.DatasetID + ":" + k.Right
			left, ok := c.column(k.Left, at+"/left", "对应字段")
			if _, found := c.column(ref, at+"/right", "对应字段"); ok && found {
				on = append(on, mcpJoinKey{Left: left.Field, Right: link.raw[ref]})
			}
		}
		// 与已有字段重名的字段冠以数据集名称，其余保持原名，因此最多分成两步关联。
		plain, renamed := c.step("join"), c.step("join")
		renamed.Prefix = link.prefix
		for _, ref := range refs {
			name := c.byID[ref].Field
			if name == link.raw[ref] {
				plain.Fields = append(plain.Fields, name)
			} else {
				renamed.Fields = append(renamed.Fields, link.raw[ref])
			}
			frame.fields = append(frame.fields, name)
		}
		for _, step := range []mcpProcessStep{plain, renamed} {
			if len(step.Fields) > 0 {
				step.With, step.On, step.How = link.source(), on, "left"
				steps = append(steps, step)
			}
		}
	}
	return steps
}

// source 是关联原始数据集时的写法：编排时为 d2 这样的编号，只展示映射时为数据集标识。
func (l structuredLink) source() string {
	if l.ds.Ref != "" {
		return l.ds.Ref
	}
	return l.ds.ID
}

// relatedText 是关联关系的文字，如 关联「月度目标」（门店 对应 门店编号）。
func (c *structuredCompiler) relatedText() []string {
	var out []string
	for _, link := range c.links {
		pairs := make([]string, 0, len(link.Keys))
		for _, k := range link.Keys {
			pairs = append(pairs, c.byID[k.Left].Field+" 对应 "+link.raw[engine.StructuredRelatedRef+link.DatasetID+":"+k.Right])
		}
		out = append(out, "关联「"+link.ds.Name+"」（"+strings.Join(pairs, "，")+"）")
	}
	return out
}

// whereLabel 是统计条件在列名中的简称：只判断一个取值时就是该取值，否则为条件的文字；不同条件的简称相同时加序号。
func (c *structuredCompiler) whereLabel(where *engine.StructuredGroup) string {
	if where == nil {
		return ""
	}
	key := jsonFingerprint(where)
	if label, ok := c.wheres[key]; ok {
		return label
	}
	text := ""
	if len(where.Conditions) == 1 && where.Conditions[0].Base == nil {
		switch t := where.Conditions[0]; t.Operator {
		case engine.StructuredOpEQ:
			text = fmt.Sprint(t.Value)
		case engine.StructuredOpIn:
			list, _ := t.Value.([]any)
			names := make([]string, len(list))
			for i, v := range list {
				names[i] = fmt.Sprint(v)
			}
			text = strings.Join(names, "、")
		case engine.StructuredOpWithin:
			name, _ := t.Value.(string)
			text = engine.RelativeLabel(name, t.Count)
		}
	}
	if text == "" {
		// 条件的问题在生成规则文字时已经记录，这里只取文字。
		issues := len(c.issues)
		_, _, _, text, _ = c.group(rowState(), *where, "")
		c.issues = c.issues[:issues]
	}
	text = truncateRunes(plainColumn(text), 16)
	label := text
	for n := 2; ; n++ {
		used := false
		for _, other := range c.wheres {
			used = used || other == label
		}
		if !used {
			break
		}
		label = text + strconv.Itoa(n)
	}
	c.wheres[key] = label
	return label
}

// rowState 是在明细上解析条件时的状态：不分组，也没有指标。
func rowState() *analysisState {
	return &analysisState{frame: &structuredFrame{derived: map[string]string{}}}
}

// aggregateOperands 生成一组汇总所需的逐行准备步骤与汇总指标。c 的字段名称须与 frame 一致；alias 给出各汇总的列名。
//
// 带条件的汇总先逐行标出是否满足条件，再按统计方式计入：合计把不满足的行计为 0，因此没有满足的明细时结果是 0；
// 其余方式把不满足的行计为空值，不参与计算，计数在没有满足的明细时自然是 0。
func (c *structuredCompiler) aggregateOperands(list []structuredOperand, frame *structuredFrame, alias func(structuredOperand) string) (pre []mcpProcessStep, metrics []mcpDatasetMetric) {
	flags := map[string]string{}
	for _, o := range list {
		name, column := alias(o), c.byID[o.field]
		if slices.ContainsFunc(metrics, func(m mcpDatasetMetric) bool { return m.Alias == name }) {
			continue
		}
		// 空文本与条件「为空」的含义一致，按没有数据处理：不计数，也不会成为最小值。
		filled := mcpDatasetFilter{Field: column.Field, Op: "is_not_null"}
		if o.where == nil && column.Type == "string" {
			value := c.step("derive")
			value.Field = frame.add("计入" + name)
			value.Cases = []mcpDeriveCase{{When: []mcpDatasetFilter{filled}, Match: "all", Value: "{" + column.Field + "}"}}
			pre, metrics = append(pre, value), append(metrics, mcpDatasetMetric{Alias: name, Op: o.aggregation, Field: value.Field})
			continue
		}
		if o.where == nil {
			metrics = append(metrics, mcpDatasetMetric{Alias: name, Op: o.aggregation, Field: column.Field})
			continue
		}
		key := jsonFingerprint(o.where)
		flag, ok := flags[key]
		if !ok {
			issues := len(c.issues)
			brackets, hit, match, _, found := c.group(&analysisState{frame: frame}, *o.where, "")
			c.issues = c.issues[:issues]
			if !found {
				continue
			}
			mark := c.step("derive")
			flag = frame.add("符合" + c.whereLabel(o.where))
			mark.Field, mark.Cases, mark.Default = flag, []mcpDeriveCase{{When: hit, Match: match, Value: 1}}, 0
			pre, flags[key] = append(append(pre, brackets...), mark), flag
		}
		value, op := c.step("derive"), o.aggregation
		value.Field = frame.add("计入" + name)
		counted := mcpDatasetFilter{Field: flag, Op: "eq", Value: 1}
		switch numeric := engine.NumericFieldType(column.Type); {
		case op == engine.StructuredAggSum:
			value.Expr = "if({" + flag + "} == 1, {" + column.Field + "}, 0)"
		case numeric && op != engine.StructuredAggCountDistinct:
			value.Expr = "if({" + flag + "} == 1, {" + column.Field + "}, null)"
		default:
			value.Cases = []mcpDeriveCase{{When: []mcpDatasetFilter{counted, filled}, Match: "all", Value: "{" + column.Field + "}"}}
		}
		pre = append(pre, value)
		metrics = append(metrics, mcpDatasetMetric{Alias: name, Op: op, Field: value.Field})
	}
	return pre, metrics
}

// structuredRelatedKey 是没有维度时对齐两份整体汇总所用的辅助列，对齐后去掉。
const structuredRelatedKey = "对齐键"

// relatedMetrics 在各关联数据集上按规则的维度汇总其指标，再与本数据集的汇总对齐。汇总在对齐之前完成，
// 因此两边都是一对多时也不会重复累加。以本数据集的分组为准：关联数据集没有对应行时指标为空，它独有的分组不出现。
// 每个维度都须能在关联数据集中找到对应字段。返回对齐步骤；各数据集的汇总步骤放入 c.helpers，由调用方命名。
func (c *structuredCompiler) relatedMetrics(rule engine.StructuredRule, dims []string, frame *structuredFrame) []mcpProcessStep {
	var steps []mcpProcessStep
	keyed := false
	for i := range c.links {
		link := &c.links[i]
		var list []structuredOperand
		for _, m := range rule.Metrics {
			for _, o := range operands(m.StructuredSubject) {
				if c.linkOf(o.field) == link {
					list = append(list, o)
				}
			}
		}
		if len(list) == 0 {
			continue
		}
		var groupBy []string
		var on []mcpJoinKey
		for j, id := range rule.Dimensions {
			right := link.raw[id]
			for _, k := range link.Keys {
				if right == "" && k.Left == id {
					right = link.raw[engine.StructuredRelatedRef+link.DatasetID+":"+k.Right]
				}
			}
			if right == "" {
				c.fail(link.at+"/keys", "维度「%s」在「%s」中没有对应字段，无法按它对齐指标：请在关联中补充这个维度的对应字段", dims[j], link.ds.Name)
				continue
			}
			groupBy, on = append(groupBy, right), append(on, mcpJoinKey{Left: dims[j], Right: right})
		}
		// 在关联数据集上执行时字段使用原名称，其余状态（条件简称、规则编号）与主编译器共用。
		inner := &structuredCompiler{ds: link.ds, byID: map[string]engine.Column{}, wheres: c.wheres, path: c.path, ref: c.ref}
		source := &structuredFrame{derived: map[string]string{}}
		for _, col := range link.ds.Columns {
			source.fields = append(source.fields, col.Field)
		}
		for ref, name := range link.raw {
			col := c.byID[ref]
			col.Field = name
			inner.byID[ref] = col
		}
		pre, metrics := inner.aggregateOperands(list, source, c.operandAlias)
		aggregate := c.step("aggregate")
		aggregate.GroupBy, aggregate.Metrics = groupBy, metrics
		helper := structuredRecipe{DatasetID: link.ds.ID, Dataset: link.ds.Name, ref: link.ds.Ref, RuleIDs: []string{rule.RuleID}, Steps: append(pre, aggregate), Grain: groupBy}
		align := func() mcpProcessStep {
			step := c.step("derive")
			step.Field, step.Expr = structuredRelatedKey, "1"
			return step
		}
		if len(on) == 0 {
			helper.Steps = append(helper.Steps, align())
			if !keyed {
				steps, keyed = append(steps, align()), true
			}
			on = []mcpJoinKey{{Left: structuredRelatedKey, Right: structuredRelatedKey}}
		}
		join := c.step("join")
		join.With, join.On, join.How = structuredHelperMark+strconv.Itoa(len(c.helpers)), on, "left"
		for _, m := range metrics {
			if frame.has(m.Alias) {
				c.fail("/metrics", "汇总列「%s」与已有的列重名，请给指标起一个名称", m.Alias)
			}
			join.Fields = append(join.Fields, m.Alias)
			frame.fields = append(frame.fields, m.Alias)
		}
		helper.Fields = append(slices.Clone(groupBy), join.Fields...)
		c.helpers, steps = append(c.helpers, helper), append(steps, join)
	}
	if keyed {
		keep := c.step("select")
		keep.Fields = slices.Clone(frame.fields)
		steps = append(steps, keep)
	}
	return steps
}

// structuredHelperMark 是关联汇总步骤命名之前的占位写法，后接它在 helpers 中的位置。
const structuredHelperMark = "\x00helper:"

// nameHelpers 给辅助步骤（关联汇总与趋势判断）命名，并把关联它们的步骤改为引用正式名称；编排时以「名称@编号」固定取该数据集上的结果。
// 趋势判断自己也可能用到关联汇总，因此排在后面的辅助步骤中的引用一并替换。
func (c *structuredCompiler) nameHelpers(recipe *structuredRecipe, unique func(string) string) {
	for i := range c.helpers {
		h := &c.helpers[i]
		h.Name = unique(recipe.Name + "：" + cmp.Or(h.label, recipeNameText(h.Dataset)+"汇总"))
		name := h.Name
		if h.ref != "" {
			name += "@" + h.ref
		}
		rename := func(steps []mcpProcessStep) {
			for j := range steps {
				if steps[j].With == structuredHelperMark+strconv.Itoa(i) {
					steps[j].With = name
				}
			}
		}
		rename(recipe.Steps)
		for j := i + 1; j < len(c.helpers); j++ {
			rename(c.helpers[j].Steps)
		}
	}
}

// structuredBaseNames 是动态基准的名称。
var structuredBaseNames = map[string]string{engine.StructuredBaseAvg: "平均值", engine.StructuredBaseMax: "最大值", engine.StructuredBaseMin: "最小值"}

// structuredBaseSigns 是与带倍数的基准比较时，条件在表达式中的写法。
var structuredBaseSigns = map[string]string{engine.StructuredOpGT: ">", engine.StructuredOpGTE: ">=", engine.StructuredOpLT: "<", engine.StructuredOpLTE: "<=",
	engine.StructuredOpEQ: "==", engine.StructuredOpNE: "!="}

// basePartition 是统计基准的范围：指定了期间时在每个期间内统计（与占比、排名一致），另指定维度时再按它划分。
func (c *structuredCompiler) basePartition(st *analysisState, b *engine.StructuredBase) (fields []string, label string) {
	if period, ok := c.byID[st.rule.PeriodFieldID]; ok && st.rule.PeriodFieldID != "" {
		fields, label = append(fields, period.Field), "同期"
	}
	if col, ok := c.byID[b.Within]; ok && b.Within != "" && b.Within != st.rule.PeriodFieldID {
		fields, label = append(fields, col.Field), label+"同"+col.Field
	}
	return fields, label
}

// baselines 在取舍与标记之前算好各条件要比较的平均值、最大值与最小值，写成结果中的一列，便于对照。
// 同一列的同一种基准只算一次。
func (c *structuredCompiler) baselines(st *analysisState) []mcpProcessStep {
	st.bases = map[string]string{}
	var steps []mcpProcessStep
	add := func(g engine.StructuredGroup) {
		for _, t := range g.Terms() {
			if t.Base == nil || t.Base.Type == engine.StructuredBaseRef {
				continue
			}
			issues := len(c.issues)
			target, ok := c.target(st, t.Ref, "")
			c.issues = c.issues[:issues] // 引用的问题由条件本身报告
			if !ok || !target.numeric {
				continue
			}
			partition, label := c.basePartition(st, t.Base)
			key := jsonFingerprint([]any{target.column, t.Base.Type, partition})
			if st.bases[key] != "" {
				continue
			}
			window := c.step("window")
			window.PartitionBy = partition
			column := st.frame.add(label + target.column + structuredBaseNames[t.Base.Type])
			window.Windows = []mcpWindowFunc{{Alias: column, Fn: "partition_" + t.Base.Type, Field: target.column}}
			st.bases[key], steps = column, append(steps, window)
		}
	}
	for _, placed := range resultGroups(st.rule) {
		add(placed.group)
	}
	return steps
}

// placedGroup 是业务规则中的一个条件组及其在配置中的路径。
type placedGroup struct {
	group engine.StructuredGroup
	path  string
}

// resultGroups 按执行的先后列出各条业务规则在结果上判断的条件组：评分项、取舍与标记的各个分支。
func resultGroups(rule engine.StructuredRule) []placedGroup {
	var out []placedGroup
	for _, part := range rule.ActiveParts() {
		if part.Scoring != nil {
			for i, item := range part.Scoring.Items {
				out = append(out, placedGroup{item.StructuredGroup, fmt.Sprintf("%s/scoring/items/%d", part.Path, i)})
			}
		}
		for i, f := range part.Filters {
			out = append(out, placedGroup{f.StructuredGroup, fmt.Sprintf("%s/filters/%d", part.Path, i)})
		}
		for i, tag := range part.Tags {
			for j, branch := range tag.Cases {
				out = append(out, placedGroup{branch.StructuredGroup, fmt.Sprintf("%s/tags/%d/cases/%d", part.Path, i, j)})
			}
		}
	}
	return out
}

// baseTerm 把与动态基准比较的条件落成判断，返回所需的准备步骤、判断与文字，如 超过全部结果平均值的 1.2 倍。
func (c *structuredCompiler) baseTerm(st *analysisState, t engine.StructuredTerm, target structuredTarget, at string) ([]mcpProcessStep, mcpDatasetFilter, string, bool) {
	b := t.Base
	column, text := "", ""
	if b.Type == engine.StructuredBaseRef {
		other, ok := c.target(st, b.Ref, at+"/base/ref")
		if !ok {
			return nil, mcpDatasetFilter{}, "", false
		}
		if other.numeric != target.numeric {
			c.fail(at+"/base/ref", "%s与%s的类型不同，不能比较", target.text, other.text)
			return nil, mcpDatasetFilter{}, "", false
		}
		column, text = other.column, other.text
	} else {
		if !target.numeric {
			c.fail(at+"/base/type", "只有数值才能与%s比较", structuredBaseNames[b.Type])
			return nil, mcpDatasetFilter{}, "", false
		}
		partition, label := c.basePartition(st, b)
		column = st.bases[jsonFingerprint([]any{target.column, b.Type, partition})]
		if label == "" {
			label = "全部结果"
		} else {
			label += "结果"
		}
		text = label + "的" + structuredBaseNames[b.Type]
	}
	filter := mcpDatasetFilter{Field: target.column, Op: t.Operator, Value: "{" + column + "}"}
	if b.Factor > 0 && b.Factor != 1 {
		if !target.numeric {
			c.fail(at+"/base/factor", "只有数值才能按倍数比较")
			return nil, mcpDatasetFilter{}, "", false
		}
		factor := strconv.FormatFloat(b.Factor, 'f', -1, 64)
		text += "的 " + factor + " 倍"
		if t.Operator == engine.StructuredOpEQ || t.Operator == engine.StructuredOpNE {
			// 是否相等须与不带倍数时一样对待空值（空值不等于任何数值），因此先把基准的倍数写成辅助列再比较。
			scaled := c.step("derive")
			scaled.Field, scaled.Expr = st.frame.helper("基准倍数"), "{"+column+"} * "+factor
			filter.Value = "{" + scaled.Field + "}"
			return []mcpProcessStep{scaled}, filter, structuredCompareNames[t.Operator] + text, true
		}
		filter = mcpDatasetFilter{Expr: "{" + target.column + "} " + structuredBaseSigns[t.Operator] + " {" + column + "} * " + factor}
	}
	return nil, filter, structuredCompareNames[t.Operator] + text, true
}

// withinTerm 把相对时间条件落成起止两个判断。起止日期保留为相对写法，每次执行时按当天换算，冻结的链路重放时也是如此。
func (c *structuredCompiler) withinTerm(t engine.StructuredTerm, target structuredTarget, at string) ([]mcpDatasetFilter, string) {
	switch target.kind {
	case "date":
		t.Format = engine.DateFormatISO
	case "timestamp":
		t.Format = engine.DateFormatTimestamp
	case "string", "integer":
	default:
		c.fail(at+"/ref", "%s不是日期，不能按时间范围筛选", target.text)
	}
	name, _ := t.Value.(string)
	return []mcpDatasetFilter{{Field: target.column, Op: "gte", Value: engine.RelativeDateRef(t, "start")},
		{Field: target.column, Op: "lt", Value: engine.RelativeDateRef(t, "end")}}, "在" + engine.RelativeLabel(name, t.Count) + "内"
}

// relatedDatasets 列出规则涉及的数据集：本数据集，以及在其上汇总了指标的关联数据集。只带入字段的关联数据集不单独加工，不列入。
func (p structuredPlan) relatedDatasets(rule engine.StructuredRule) []string {
	out := []string{rule.DatasetID}
	for _, r := range p.Recipes {
		if slices.Contains(r.RuleIDs, rule.RuleID) && !slices.Contains(out, r.DatasetID) {
			out = append(out, r.DatasetID)
		}
	}
	return out
}
