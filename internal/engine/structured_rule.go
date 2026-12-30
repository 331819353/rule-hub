package engine

import (
	"fmt"
	"slices"
	"strings"
)

// 结构化规则：业务人员用点选方式配置的规则，由「对象（指标或属性，可带聚合与四则运算）+ 维度 + 条件 + 动作」组成，
// 例如「销售额」合计在「区域」下超过 1000 时保留。平台把它确定性地映射为算子链路（见 platform/structured_rules.go），
// 不经过自然语言润色，也不由模型编排。

// RuleModeStructured 表示分析单元的规则以结构化方式配置。为空时沿用旧版的自然语言草稿。
const RuleModeStructured = "structured"

// 字段在规则中的角色：维度用于分组，指标用于聚合与数值比较，属性用于逐行判断。
const (
	FieldRoleDimension = "dimension"
	FieldRoleMetric    = "metric"
	FieldRoleAttribute = "attribute"
)

// 结构化规则的聚合方式。StructuredAggNone 表示不聚合，逐行判断。
const (
	StructuredAggNone          = ""
	StructuredAggSum           = "sum"
	StructuredAggAvg           = "avg"
	StructuredAggMax           = "max"
	StructuredAggMin           = "min"
	StructuredAggCount         = "count"
	StructuredAggCountDistinct = "count_distinct"
)

// 结构化规则的条件。top、bottom 取排名前、后几名；rising、falling 判断按期间持续增长、持续下降。
const (
	StructuredOpGT        = "gt"
	StructuredOpGTE       = "gte"
	StructuredOpLT        = "lt"
	StructuredOpLTE       = "lte"
	StructuredOpEQ        = "eq"
	StructuredOpNE        = "ne"
	StructuredOpBetween   = "between"
	StructuredOpIn        = "in"
	StructuredOpNotIn     = "not_in"
	StructuredOpContains  = "contains"
	StructuredOpIsNull    = "is_null"
	StructuredOpIsNotNull = "is_not_null"
	StructuredOpTop       = "top"
	StructuredOpBottom    = "bottom"
	StructuredOpRising    = "rising"
	StructuredOpFalling   = "falling"
	// StructuredOpWithin 判断日期是否落在相对时间范围内（如本月、最近 30 天），范围在每次执行时按当天换算。
	StructuredOpWithin = "within"
)

// 结构化规则的动作：保留命中的行、过滤（去掉）命中的行，或新增一列标记命中与否。
const (
	StructuredActionKeep = "keep"
	StructuredActionDrop = "drop"
	StructuredActionTag  = "tag"
)

// StructuredSubject 是规则判断的对象：一个字段，或两个字段的四则运算（如 指标/指标），可先按 Aggregation 聚合。
// Where 与 RightWhere 分别限定两个字段各自统计哪些明细行，例如 退货率 = 金额合计（状态为退货）÷ 金额合计。
// 字段可以来自关联数据集（见 StructuredRelatedRef），此时在该数据集上单独汇总后再按维度对齐。
type StructuredSubject struct {
	Aggregation  string           `json:"aggregation,omitempty"`
	FieldID      string           `json:"fieldId"`
	Where        *StructuredGroup `json:"where,omitempty"`
	Operator     string           `json:"operator,omitempty"`
	RightFieldID string           `json:"rightFieldId,omitempty"`
	RightWhere   *StructuredGroup `json:"rightWhere,omitempty"`
}

// StructuredCondition 是规则的条件。Value 为比较值（in、not_in 时为数组，top、bottom 时为名次数）；
// Upper 仅用于 between 的上限；PeriodFieldID 与 Periods 仅用于 rising、falling：按该期间字段排序，
// Periods 大于 0 时只看最近的这么多期，否则要求全部期间都满足。
type StructuredCondition struct {
	Operator      string `json:"operator"`
	Value         any    `json:"value,omitempty"`
	Upper         any    `json:"upper,omitempty"`
	PeriodFieldID string `json:"periodFieldId,omitempty"`
	Periods       int    `json:"periods,omitempty"`
}

// StructuredAction 是命中条件后的动作。Label 仅用于标记：新增列的名称。
type StructuredAction struct {
	Type  string `json:"type"`
	Label string `json:"label,omitempty"`
}

// 规则的类型。分析规则由若干子句组成，产出一份结果；趋势规则判断指标按期间是否持续增长或下降。
// 没有写明类型的是早期的单句规则，读取时按内容归入这两类（见 Normalized）。
const (
	StructuredKindAnalysis = "analysis"
	StructuredKindTrend    = "trend"
)

// 业务规则的模板。模板决定页面上显示哪些内容，执行只取决于规则的子句：
// 分类、标签与风险落成标记，阈值落成取舍或一列标记，评分落成 Scoring，条件表达式可以自由组合。
const (
	StructuredTemplateClassify   = "classify"
	StructuredTemplateTag        = "tag"
	StructuredTemplateRisk       = "risk"
	StructuredTemplateThreshold  = "threshold"
	StructuredTemplateScore      = "score"
	StructuredTemplateExpression = "expression"
)

// 指标的变换：在算出的指标上再求占比、排名、累计、环比或同比。累计、环比与同比需要规则指定期间字段。
const (
	StructuredTransformShare      = "share"
	StructuredTransformRank       = "rank"
	StructuredTransformCumulative = "cumulative"
	StructuredTransformMoM        = "mom"
	StructuredTransformYoY        = "yoy"
)

// StructuredMetricRef 是条件与排序引用指标时 Ref 的前缀，后接指标标识；没有前缀的 Ref 是字段标识。
const StructuredMetricRef = "metric:"

// StructuredRelatedRef 是引用关联数据集字段的前缀，完整写法为「rel:数据集标识:字段标识」。
const StructuredRelatedRef = "rel:"

// StructuredScoreRef 是引用评分总分的 Ref，用于按总分评级、取舍与排序。
const StructuredScoreRef = "score:total"

// RelatedField 拆开关联字段的引用，返回数据集标识与字段标识；不是关联字段时 ok 为假。
func RelatedField(ref string) (dataset, field string, ok bool) {
	rest, ok := strings.CutPrefix(ref, StructuredRelatedRef)
	if !ok {
		return "", "", false
	}
	dataset, field, ok = strings.Cut(rest, ":")
	return dataset, field, ok
}

// StructuredKey 是一组对应字段：Left 是本数据集（或排在前面的关联数据集）的字段，Right 是关联数据集的字段标识。
type StructuredKey struct {
	Left  string `json:"left"`
	Right string `json:"right"`
}

// StructuredRelated 是规则关联的另一个数据集及两边的对应字段。关联字段用作维度或条件时逐行带入；
// 用作汇总指标时先在关联数据集上按维度汇总再对齐，因此不会因一对多而重复累加。
type StructuredRelated struct {
	DatasetID string          `json:"datasetId"`
	Keys      []StructuredKey `json:"keys,omitempty"`
}

// 动态基准的种类：与另一个指标或字段比较，或与全部结果的平均值、最大值、最小值比较。
const (
	StructuredBaseRef = "ref"
	StructuredBaseAvg = "avg"
	StructuredBaseMax = "max"
	StructuredBaseMin = "min"
)

// StructuredBase 是条件的动态基准，代替固定的比较值。Type 为 ref 时基准是 Ref 指向的指标或字段；
// 否则是被判断的那一列在全部结果中的统计值，Within 不为空时只在该维度取值相同的结果中统计。
// Factor 是基准的倍数（如平均值的 1.2 倍），为 0 时按 1 倍。
type StructuredBase struct {
	Type   string  `json:"type"`
	Ref    string  `json:"ref,omitempty"`
	Within string  `json:"within,omitempty"`
	Factor float64 `json:"factor,omitempty"`
}

// StructuredTerm 是一个条件：Ref 指向字段或指标，Operator 为比较、取值或排名，Value 与 Upper 的含义同 StructuredCondition。
// Base 不为空时与动态基准比较，不使用 Value。Operator 为 within 时 Value 是相对时间范围，Count 是「最近 N 天、N 个月」的 N，
// Format 是字段中日期的写法。
type StructuredTerm struct {
	Ref      string          `json:"ref"`
	Operator string          `json:"operator"`
	Value    any             `json:"value,omitempty"`
	Upper    any             `json:"upper,omitempty"`
	Base     *StructuredBase `json:"base,omitempty"`
	Count    int             `json:"count,omitempty"`
	Format   string          `json:"format,omitempty"`
	// Group 不为空时这一项是括号：括号内的条件先按自己的「且」「或」得出结果，再与外层条件组合；其余各项不使用。
	Group *StructuredGroup `json:"group,omitempty"`
}

// StructuredGroup 是一组条件。Match 为 any 时满足任一即可，否则须全部满足。
type StructuredGroup struct {
	Match      string           `json:"match,omitempty"`
	Conditions []StructuredTerm `json:"conditions,omitempty"`
}

// structuredGroupDepth 是括号最多可以嵌套的层数。
const structuredGroupDepth = 2

// Terms 按顺序列出条件组中的全部条件，括号展开为其中的条件，用于查找引用的字段与基准。
func (g StructuredGroup) Terms() []StructuredTerm {
	var out []StructuredTerm
	for _, t := range g.Conditions {
		if t.Group != nil {
			out = append(out, t.Group.Terms()...)
			continue
		}
		out = append(out, t)
	}
	return out
}

// StructuredMetric 是规则要算出的一个指标：字段的聚合或两个字段的运算，可再做一种变换。Name 为空时由平台按内容取名。
type StructuredMetric struct {
	ID   string `json:"metricId"`
	Name string `json:"name,omitempty"`
	StructuredSubject
	Transform string `json:"transform,omitempty"`
}

// StructuredFilter 是对结果的一次取舍：保留或过滤满足条件组的行，多个取舍按顺序执行。
type StructuredFilter struct {
	StructuredGroup
	Action string `json:"action"`
}

// StructuredCase 是标记的一个分支：满足条件组时取 Value。
type StructuredCase struct {
	StructuredGroup
	Value string `json:"value"`
}

// StructuredTag 是一列标记：按顺序取第一个满足的分支的值，都不满足时为 Default。
type StructuredTag struct {
	Label   string           `json:"label"`
	Cases   []StructuredCase `json:"cases"`
	Default string           `json:"default,omitempty"`
}

// StructuredScoreItem 是一个评分项：满足条件组时计入 Points（负数为扣分），否则计 0 分。
type StructuredScoreItem struct {
	Name string `json:"name,omitempty"`
	StructuredGroup
	Points float64 `json:"points"`
}

// StructuredScoring 是规则的评分：总分 = 起始分 Base + 各评分项得分之和。Label 是总分列的名称，为空时为「总分」。
type StructuredScoring struct {
	Label string                `json:"label,omitempty"`
	Base  float64               `json:"base,omitempty"`
	Items []StructuredScoreItem `json:"items"`
}

// StructuredSort 是一项排序依据，Direction 为 asc 或 desc。
type StructuredSort struct {
	Ref       string `json:"ref"`
	Direction string `json:"direction,omitempty"`
}

// StructuredRule 是一条结构化规则，作用于一个数据集，产出一份结果。
//
// 分析规则（Kind 为 analysis）由可增减的子句组成，按固定顺序执行：
//
//	Scope       范围：只看满足条件的明细行
//	Dimensions  维度：按这些字段分组；没有维度且没有聚合指标时结果保持明细
//	Metrics     指标：每组要算的数，可带占比、排名、累计、环比、同比
//	Scoring     评分：逐项判断后加总，在取舍之前按全部结果计算
//	Filters     取舍：保留或过滤满足条件的结果行
//	Tags        标记：按分支给每行贴一个值；HitsOnly 为真时只留下命中任一分支的行
//	Sort、Limit 排序与取前几行
//
// 趋势规则（Kind 为 trend）使用 Subject、Dimensions、Condition 与 Action，也可带 Scope。
type StructuredRule struct {
	RuleID    string `json:"ruleId"`
	Enabled   bool   `json:"enabled"`
	DatasetID string `json:"datasetId"`
	// Related 是关联的其他数据集，仅用于分析规则。
	Related []StructuredRelated `json:"related,omitempty"`
	Kind    string              `json:"kind,omitempty"`
	// Template 是作者选择的业务规则模板，为空时由页面按内容推断。
	Template string `json:"template,omitempty"`
	// Name 是结果的名称，为空时由平台按维度取名。
	Name          string             `json:"name,omitempty"`
	Scope         *StructuredGroup   `json:"scope,omitempty"`
	Dimensions    []string           `json:"dimensions,omitempty"`
	PeriodFieldID string             `json:"periodFieldId,omitempty"`
	Metrics       []StructuredMetric `json:"metrics,omitempty"`
	Filters       []StructuredFilter `json:"filters,omitempty"`
	Tags          []StructuredTag    `json:"tags,omitempty"`
	HitsOnly      bool               `json:"hitsOnly,omitempty"`
	Scoring       *StructuredScoring `json:"scoring,omitempty"`
	Sort          []StructuredSort   `json:"sort,omitempty"`
	Limit         int                `json:"limit,omitempty"`

	Subject   StructuredSubject   `json:"subject,omitzero"`
	Condition StructuredCondition `json:"condition,omitzero"`
	Action    StructuredAction    `json:"action,omitzero"`
}

// Normalized 返回按类型整理后的规则：早期的单句规则中，趋势判断归为趋势规则，其余改写成等价的分析规则
// （对象成为一个指标，条件与动作成为一次取舍或一列标记）。
func (r StructuredRule) Normalized() StructuredRule {
	switch {
	case r.Kind != "":
		return r
	case r.Subject.FieldID == "":
		r.Kind = StructuredKindAnalysis
		return r
	case r.Condition.Trend():
		r.Kind = StructuredKindTrend
		return r
	}
	r.Kind = StructuredKindAnalysis
	ref := r.Subject.FieldID
	if r.Subject.Aggregation != StructuredAggNone || r.Subject.Operator != "" {
		r.Metrics = []StructuredMetric{{ID: "m1", StructuredSubject: r.Subject}}
		ref = StructuredMetricRef + "m1"
	}
	group := StructuredGroup{Conditions: []StructuredTerm{{Ref: ref, Operator: r.Condition.Operator, Value: r.Condition.Value, Upper: r.Condition.Upper}}}
	if r.Action.Type == StructuredActionTag {
		r.Tags = []StructuredTag{{Label: r.Action.Label, Cases: []StructuredCase{{StructuredGroup: group, Value: "是"}}, Default: "否"}}
	} else {
		r.Filters = []StructuredFilter{{StructuredGroup: group, Action: r.Action.Type}}
	}
	r.Subject, r.Condition, r.Action = StructuredSubject{}, StructuredCondition{}, StructuredAction{}
	return r
}

// Grouped 判断分析规则是否先分组汇总：选了维度，或有指标选择了聚合方式。
func (r StructuredRule) Grouped() bool {
	return len(r.Dimensions) > 0 || slices.ContainsFunc(r.Metrics, func(m StructuredMetric) bool { return m.Aggregation != StructuredAggNone })
}

// Metric 按标识取指标。
func (r StructuredRule) Metric(id string) (StructuredMetric, bool) {
	i := slices.IndexFunc(r.Metrics, func(m StructuredMetric) bool { return m.ID == id })
	if i < 0 {
		return StructuredMetric{}, false
	}
	return r.Metrics[i], true
}

// Structured 判断分析单元是否以结构化方式配置规则。
func (cfg Config) Structured() bool { return cfg.RuleMode == RuleModeStructured }

// Trend 判断条件是否为按期间的趋势判断。
func (c StructuredCondition) Trend() bool {
	return c.Operator == StructuredOpRising || c.Operator == StructuredOpFalling
}

// Ranked 判断条件是否为排名取前、后几名。
func (c StructuredCondition) Ranked() bool {
	return c.Operator == StructuredOpTop || c.Operator == StructuredOpBottom
}

// Aggregated 判断规则是否先汇总再判断：选择了聚合方式即为汇总规则，否则逐行判断。
func (r StructuredRule) Aggregated() bool { return r.Subject.Aggregation != StructuredAggNone }

var (
	structuredAggregations = []string{StructuredAggNone, StructuredAggSum, StructuredAggAvg, StructuredAggMax, StructuredAggMin, StructuredAggCount, StructuredAggCountDistinct}
	structuredOperators    = []string{StructuredOpGT, StructuredOpGTE, StructuredOpLT, StructuredOpLTE, StructuredOpEQ, StructuredOpNE, StructuredOpBetween, StructuredOpIn,
		StructuredOpNotIn, StructuredOpContains, StructuredOpIsNull, StructuredOpIsNotNull, StructuredOpTop, StructuredOpBottom, StructuredOpRising, StructuredOpFalling, StructuredOpWithin}
	// structuredBaseOperators 是可以与动态基准比较的条件。
	structuredBaseOperators = []string{StructuredOpGT, StructuredOpGTE, StructuredOpLT, StructuredOpLTE, StructuredOpEQ, StructuredOpNE}
	structuredArithmetic    = []string{"", "+", "-", "*", "/"}
	structuredTransforms    = []string{"", StructuredTransformShare, StructuredTransformRank, StructuredTransformCumulative, StructuredTransformMoM, StructuredTransformYoY}
	structuredActions       = []string{StructuredActionKeep, StructuredActionDrop, StructuredActionTag}
	structuredTemplates     = []string{"", StructuredTemplateClassify, StructuredTemplateTag, StructuredTemplateRisk, StructuredTemplateThreshold, StructuredTemplateScore, StructuredTemplateExpression}
	fieldRoles              = []string{FieldRoleDimension, FieldRoleMetric, FieldRoleAttribute}
)

// NumericFieldType 判断字段类型是否为数值。
func NumericFieldType(kind string) bool { return kind == "integer" || kind == "decimal" }

// StructuredRuleIssues 检查结构化规则的形状：编号唯一、数据集存在、枚举值有效，以及各类条件必需的内容是否齐全。
// 字段是否存在、类型是否匹配取决于登记的结果表，由平台在映射算子链路时检查。
// 规则在点选过程中会自动保存，因此未启用的规则只检查编号。
func (cfg Config) StructuredRuleIssues() []Issue {
	var issues []Issue
	if cfg.RuleMode != "" && cfg.RuleMode != RuleModeStructured {
		issues = append(issues, issue("/config/ruleMode", "规则配置方式无效"))
	}
	datasets := cfg.RuleDatasetIDs()
	for dataset, roles := range cfg.FieldRoles {
		for field, role := range roles {
			if !slices.Contains(fieldRoles, role) {
				issues = append(issues, issue(fmt.Sprintf("/config/fieldRoles/%s/%s", dataset, field), "字段角色只能是维度、指标或属性"))
			}
		}
	}
	seen := map[string]bool{}
	for i, rule := range cfg.StructuredRules {
		path := fmt.Sprintf("/config/structuredRules/%d", i)
		if !configuredID(rule.RuleID) || seen[rule.RuleID] {
			issues = append(issues, issue(path+"/ruleId", "规则标识须有效且唯一"))
		}
		seen[rule.RuleID] = true
		if !rule.Enabled {
			continue
		}
		if !slices.Contains(datasets, rule.DatasetID) {
			issues = append(issues, issue(path+"/datasetId", "请选择规则作用的数据集"))
		}
		for j, related := range rule.Related {
			if !slices.Contains(datasets, related.DatasetID) {
				issues = append(issues, issue(fmt.Sprintf("%s/related/%d/datasetId", path, j), "请选择要关联的数据集"))
			}
		}
		for _, problem := range rule.Problems() {
			issues = append(issues, issue(path+problem.Field, problem.Message))
		}
	}
	return issues
}

// Problems 返回规则自身不完整或自相矛盾之处，Field 是相对规则的路径。
func (r StructuredRule) Problems() []Issue {
	r = r.Normalized()
	var out []Issue
	fail := func(path, message string) {
		out = append(out, Issue{Code: "INVALID_CONFIGURATION", Field: path, Message: message})
	}
	if slices.Index(r.Dimensions, "") >= 0 || len(slices.Compact(slices.Sorted(slices.Values(r.Dimensions)))) != len(r.Dimensions) {
		fail("/dimensions", "维度不能为空或重复")
	}
	// group 检查一组条件：引用、条件与取值是否齐全；ranked 表示这里能否使用排名条件。
	var group func(path string, g StructuredGroup, ranked bool)
	group = func(path string, g StructuredGroup, ranked bool) {
		if g.Match != "" && g.Match != "all" && g.Match != "any" {
			fail(path+"/match", "条件之间只能是「且」或「或」")
		}
		if len(g.Conditions) == 0 {
			fail(path+"/conditions", "请至少添加一个条件")
		}
		for i, t := range g.Conditions {
			at := fmt.Sprintf("%s/conditions/%d", path, i)
			if t.Group != nil {
				// 括号逐层检查；路径中已有的括号数就是当前深度。
				if strings.Count(at, "/group") >= structuredGroupDepth {
					fail(at+"/group", fmt.Sprintf("括号最多嵌套 %d 层", structuredGroupDepth))
					continue
				}
				group(at+"/group", *t.Group, ranked)
				continue
			}
			c := StructuredCondition{Operator: t.Operator, Value: t.Value, Upper: t.Upper}
			if id, metric := strings.CutPrefix(t.Ref, StructuredMetricRef); t.Ref == "" {
				fail(at+"/ref", "请选择条件判断的字段或指标")
			} else if _, ok := r.Metric(id); metric && !ok {
				fail(at+"/ref", "条件引用的指标已不存在，请重新选择")
			}
			if t.Ref == StructuredScoreRef && (r.Scoring == nil || strings.HasPrefix(path, "/scoring")) {
				fail(at+"/ref", "这里不能按总分判断，请选择字段或指标")
			}
			if t.Base != nil && (t.Ref == StructuredScoreRef || t.Base.Ref == StructuredScoreRef) {
				fail(at+"/base/type", "总分只能与固定数值比较")
				continue
			}
			switch {
			case !slices.Contains(structuredOperators, t.Operator) || c.Trend():
				fail(at+"/operator", "请选择条件")
			case t.Operator == StructuredOpWithin:
				if problem := relativeTimeProblem(t); problem != "" {
					fail(at+"/value", problem)
				}
				if g.Match == "any" && len(g.Conditions) > 1 {
					fail(at+"/operator", "用「或」相连时不能直接使用相对时间，请点「＋ 括号」把它单独放进括号")
				}
			case t.Base != nil:
				r.baseProblems(t, at, ranked, fail)
			case c.Ranked():
				if n, ok := wholeNumber(t.Value); !ok || n < 1 {
					fail(at+"/value", "名次须为不小于 1 的整数")
				}
				if !ranked {
					fail(at+"/operator", "范围条件不能使用排名，请把它放到结果条件中")
				}
			case t.Operator == StructuredOpIsNull || t.Operator == StructuredOpIsNotNull:
			case t.Operator == StructuredOpIn || t.Operator == StructuredOpNotIn:
				if list, ok := t.Value.([]any); !ok || len(list) == 0 {
					fail(at+"/value", "请至少填写一个取值")
				}
			case t.Operator == StructuredOpBetween:
				if blankValue(t.Value) || blankValue(t.Upper) {
					fail(at+"/value", "请填写区间的下限与上限")
				}
				if g.Match == "any" && len(g.Conditions) > 1 {
					fail(at+"/operator", "用「或」相连时不能直接使用「介于」，请点「＋ 括号」把它单独放进括号")
				}
			default:
				if blankValue(t.Value) {
					fail(at+"/value", "请填写比较值")
				}
			}
		}
	}
	// rows 检查在明细上判断的条件组：只能引用字段，不能引用指标。
	rows := func(path string, g StructuredGroup) {
		group(path, g, false)
		for i, t := range g.Terms() {
			if t.Ref == StructuredScoreRef || strings.HasPrefix(t.Ref, StructuredMetricRef) || t.Base != nil && strings.HasPrefix(t.Base.Ref, StructuredMetricRef) {
				fail(fmt.Sprintf("%s/conditions/%d/ref", path, i), "范围条件只能判断数据集的字段")
			}
		}
	}
	// wheres 检查对象两侧各自的统计条件。
	wheres := func(path string, s StructuredSubject) {
		for _, side := range []struct {
			name  string
			group *StructuredGroup
		}{{"/where", s.Where}, {"/rightWhere", s.RightWhere}} {
			if side.group == nil {
				continue
			}
			rows(path+side.name, *side.group)
			if s.Aggregation == StructuredAggNone {
				fail(path+side.name, "只有汇总的指标才能限定统计条件，请选择聚合方式")
			}
		}
	}
	if r.Scope != nil && len(r.Scope.Conditions) > 0 {
		rows("/scope", *r.Scope)
	}
	if !slices.Contains(structuredTemplates, r.Template) {
		fail("/template", "业务规则模板无效")
	}
	r.relatedProblems(fail)
	if r.Kind == StructuredKindAnalysis {
		r.analysisProblems(fail, group)
		for i, m := range r.Metrics {
			wheres(fmt.Sprintf("/metrics/%d", i), m.StructuredSubject)
		}
		return out
	}
	if r.Kind != StructuredKindTrend {
		fail("/kind", "规则类型无效")
		return out
	}
	s, c := r.Subject, r.Condition
	wheres("/subject", s)
	if !slices.Contains(structuredAggregations, s.Aggregation) {
		fail("/subject/aggregation", "聚合方式无效")
	}
	if s.FieldID == "" {
		fail("/subject/fieldId", "请选择指标或属性")
	}
	if !slices.Contains(structuredArithmetic, s.Operator) {
		fail("/subject/operator", "运算符只能是加、减、乘、除")
	}
	if (s.Operator == "") != (s.RightFieldID == "") {
		fail("/subject/rightFieldId", "两个指标运算时须同时选择运算符与第二个指标")
	}
	if len(r.Dimensions) > 0 && !r.Aggregated() {
		fail("/subject/aggregation", "在维度下判断时须选择聚合方式（如合计、平均值）")
	}
	if !slices.Contains(structuredOperators, c.Operator) {
		fail("/condition/operator", "请选择条件")
	}
	switch {
	case c.Trend():
		if !r.Aggregated() {
			fail("/subject/aggregation", "判断持续增长或下降时须选择聚合方式")
		}
		if c.PeriodFieldID == "" || slices.Contains(r.Dimensions, c.PeriodFieldID) {
			fail("/condition/periodFieldId", "请选择用于排列先后的期间字段，且不能与维度相同")
		}
		if c.Periods != 0 && c.Periods < 2 {
			fail("/condition/periods", "连续期数至少为 2")
		}
	case c.Ranked():
		if n, ok := wholeNumber(c.Value); !ok || n < 1 {
			fail("/condition/value", "名次须为不小于 1 的整数")
		}
	case c.Operator == StructuredOpIsNull || c.Operator == StructuredOpIsNotNull:
	case c.Operator == StructuredOpIn || c.Operator == StructuredOpNotIn:
		if list, ok := c.Value.([]any); !ok || len(list) == 0 {
			fail("/condition/value", "请至少填写一个取值")
		}
	case c.Operator == StructuredOpBetween:
		if blankValue(c.Value) || blankValue(c.Upper) {
			fail("/condition/value", "请填写区间的下限与上限")
		}
	default:
		if blankValue(c.Value) {
			fail("/condition/value", "请填写比较值")
		}
	}
	if !slices.Contains(structuredActions, r.Action.Type) {
		fail("/action/type", "请选择动作")
	}
	if label := r.Action.Label; r.Action.Type == StructuredActionTag &&
		(strings.TrimSpace(label) == "" || label != strings.TrimSpace(label) || strings.HasPrefix(label, "_") || strings.ContainsAny(label, "{}[]@") || len([]rune(label)) > 20) {
		fail("/action/label", "请填写标记列的名称：最多 20 个字符，不以下划线开头，不含 {}[]@")
	}
	return out
}

// References 列出规则引用的全部字段（不含指标引用），供检查关联数据集与收集需要带入的字段使用。
func (r StructuredRule) References() []string {
	var out []string
	add := func(ref string) {
		if ref != "" && ref != StructuredScoreRef && !strings.HasPrefix(ref, StructuredMetricRef) {
			out = append(out, ref)
		}
	}
	group := func(g *StructuredGroup) {
		if g == nil {
			return
		}
		for _, t := range g.Terms() {
			add(t.Ref)
			if t.Base != nil {
				add(t.Base.Ref)
				add(t.Base.Within)
			}
		}
	}
	subject := func(s StructuredSubject) {
		add(s.FieldID)
		add(s.RightFieldID)
		group(s.Where)
		group(s.RightWhere)
	}
	for _, id := range r.Dimensions {
		add(id)
	}
	group(r.Scope)
	subject(r.Subject)
	add(r.Condition.PeriodFieldID)
	for _, m := range r.Metrics {
		subject(m.StructuredSubject)
	}
	for _, f := range r.Filters {
		group(&f.StructuredGroup)
	}
	for _, t := range r.Tags {
		for _, c := range t.Cases {
			group(&c.StructuredGroup)
		}
	}
	if r.Scoring != nil {
		for _, item := range r.Scoring.Items {
			group(&item.StructuredGroup)
		}
	}
	for _, s := range r.Sort {
		add(s.Ref)
	}
	for _, related := range r.Related {
		for _, k := range related.Keys {
			add(k.Left)
		}
	}
	return out
}

// relatedProblems 检查关联数据集：不重复、与主数据集不同、对应字段齐全，且引用的关联字段所属的数据集已经关联。
func (r StructuredRule) relatedProblems(fail func(path, message string)) {
	if len(r.Related) > 0 && r.Kind == StructuredKindTrend {
		fail("/related", "趋势判断暂不支持关联数据集，请改用统计分析")
		return
	}
	known := map[string]bool{}
	for i, related := range r.Related {
		at := fmt.Sprintf("/related/%d", i)
		if related.DatasetID == "" || related.DatasetID == r.DatasetID || known[related.DatasetID] {
			fail(at+"/datasetId", "关联的数据集不能为空、重复或与规则的数据集相同")
		}
		if len(related.Keys) == 0 {
			fail(at+"/keys", "请选择两个数据集之间的对应字段")
		}
		for j, k := range related.Keys {
			if k.Left == "" || k.Right == "" {
				fail(fmt.Sprintf("%s/keys/%d", at, j), "请选择两边的对应字段")
			}
			// 对应字段只能来自本数据集或排在前面的关联数据集，保证关联有先后。
			if dataset, _, ok := RelatedField(k.Left); ok && !known[dataset] {
				fail(fmt.Sprintf("%s/keys/%d/left", at, j), "对应字段只能来自本数据集或排在前面的关联数据集")
			}
		}
		known[related.DatasetID] = true
	}
	for _, ref := range r.References() {
		if dataset, _, ok := RelatedField(ref); ok && !known[dataset] {
			fail("/related", "规则引用了没有关联的数据集的字段，请重新选择字段或添加关联")
			return
		}
	}
}

// baseProblems 检查条件的动态基准。ranked 为真表示在结果上判断，此时才有可供统计的全部结果。
func (r StructuredRule) baseProblems(t StructuredTerm, at string, ranked bool, fail func(path, message string)) {
	b := t.Base
	if !slices.Contains(structuredBaseOperators, t.Operator) {
		fail(at+"/operator", "与指标或平均值比较时，条件只能是大小或是否相等")
	}
	if b.Factor < 0 {
		fail(at+"/base/factor", "倍数须大于 0")
	}
	switch b.Type {
	case StructuredBaseRef:
		if id, metric := strings.CutPrefix(b.Ref, StructuredMetricRef); b.Ref == "" {
			fail(at+"/base/ref", "请选择用来比较的指标或字段")
		} else if _, ok := r.Metric(id); metric && !ok {
			fail(at+"/base/ref", "用来比较的指标已不存在，请重新选择")
		} else if b.Ref == t.Ref {
			fail(at+"/base/ref", "不能与自己比较，请选择另一个指标或字段")
		}
	case StructuredBaseAvg, StructuredBaseMax, StructuredBaseMin:
		if !ranked {
			fail(at+"/base/type", "平均值、最大值与最小值按结果统计，请把这个条件放到结果条件中")
		}
		if b.Within != "" && r.Grouped() && !slices.Contains(r.Dimensions, b.Within) {
			fail(at+"/base/within", "统计平均值的范围须是维度之一")
		}
	default:
		fail(at+"/base/type", "请选择比较的基准")
	}
}

// structuredLabelProblem 检查新增列的名称：结果名称、指标名称与标记列都按它检查。
func structuredLabelProblem(label string) bool {
	return label != strings.TrimSpace(label) || strings.HasPrefix(label, "_") || strings.ContainsAny(label, "{}[]@·") || len([]rune(label)) > 20
}

// analysisProblems 检查分析规则的各个子句。fail 与 group 由 Problems 提供。
func (r StructuredRule) analysisProblems(fail func(path, message string), group func(string, StructuredGroup, bool)) {
	grouped := r.Grouped()
	if structuredLabelProblem(r.Name) {
		fail("/name", "结果名称最多 20 个字符，不以下划线开头，不含 {}[]@·")
	}
	if len(r.Metrics) == 0 && len(r.Filters) == 0 && len(r.Tags) == 0 && r.Scoring == nil && len(r.Sort) == 0 && r.Limit == 0 && (r.Scope == nil || len(r.Scope.Conditions) == 0) {
		fail("/metrics", "规则还没有内容：请添加范围条件、指标、结果条件、标记或排序")
	}
	if len(r.Dimensions) > 0 && len(r.Metrics) == 0 {
		fail("/metrics", "选了维度后请至少添加一个指标")
	}
	if r.PeriodFieldID != "" && !slices.Contains(r.Dimensions, r.PeriodFieldID) {
		fail("/periodFieldId", "期间字段须是维度之一")
	}
	seen := map[string]bool{}
	for i, m := range r.Metrics {
		at := fmt.Sprintf("/metrics/%d", i)
		if m.ID == "" || seen[m.ID] || strings.ContainsAny(m.ID, ": ") {
			fail(at+"/metricId", "指标标识须有效且唯一")
		}
		seen[m.ID] = true
		if m.FieldID == "" {
			fail(at+"/fieldId", "请选择指标的字段")
		}
		if !slices.Contains(structuredAggregations, m.Aggregation) || !slices.Contains(structuredArithmetic, m.Operator) || !slices.Contains(structuredTransforms, m.Transform) {
			fail(at, "指标的聚合方式、运算或变换无效")
		}
		if (m.Operator == "") != (m.RightFieldID == "") {
			fail(at+"/rightFieldId", "两个字段运算时须同时选择运算符与第二个字段")
		}
		if grouped && m.Aggregation == StructuredAggNone {
			fail(at+"/aggregation", "分组统计时每个指标都须选择聚合方式（如合计、平均值）")
		}
		if !grouped && m.Operator == "" && m.Transform == "" {
			fail(at+"/operator", "不汇总时指标须是两个字段的运算，或带有占比、排名等变换")
		}
		if (m.Transform == StructuredTransformCumulative || m.Transform == StructuredTransformMoM || m.Transform == StructuredTransformYoY) && r.PeriodFieldID == "" {
			fail(at+"/transform", "累计、环比与同比需要先把一个维度指定为期间")
		}
		if structuredLabelProblem(m.Name) {
			fail(at+"/name", "指标名称最多 20 个字符，不以下划线开头，不含 {}[]@·")
		}
	}
	if s := r.Scoring; s != nil {
		if structuredLabelProblem(s.Label) {
			fail("/scoring/label", "总分列的名称最多 20 个字符，不以下划线开头，不含 {}[]@·")
		}
		if len(s.Items) == 0 {
			fail("/scoring/items", "请至少添加一个评分项")
		}
		for i, item := range s.Items {
			at := fmt.Sprintf("/scoring/items/%d", i)
			group(at, item.StructuredGroup, true)
			if structuredLabelProblem(item.Name) {
				fail(at+"/name", "评分项名称最多 20 个字符，不以下划线开头，不含 {}[]@·")
			}
			if item.Points == 0 {
				fail(at+"/points", "请填写评分项的分值，扣分填负数")
			}
		}
	}
	if r.HitsOnly && len(r.Tags) == 0 {
		fail("/hitsOnly", "没有分类、标签或风险等级时，不能只列出命中的结果")
	}
	for i, f := range r.Filters {
		at := fmt.Sprintf("/filters/%d", i)
		group(at, f.StructuredGroup, true)
		if f.Action != StructuredActionKeep && f.Action != StructuredActionDrop {
			fail(at+"/action", "请选择保留或过滤")
		}
	}
	labels := map[string]bool{}
	for i, t := range r.Tags {
		at := fmt.Sprintf("/tags/%d", i)
		if strings.TrimSpace(t.Label) == "" || structuredLabelProblem(t.Label) || labels[t.Label] {
			fail(at+"/label", "请填写标记列的名称：不重复，最多 20 个字符，不以下划线开头，不含 {}[]@·")
		}
		labels[t.Label] = true
		if len(t.Cases) == 0 {
			fail(at+"/cases", "请至少添加一个标记分支")
		}
		for j, c := range t.Cases {
			group(fmt.Sprintf("%s/cases/%d", at, j), c.StructuredGroup, true)
			if strings.TrimSpace(c.Value) == "" {
				fail(fmt.Sprintf("%s/cases/%d/value", at, j), "请填写这个分支的标记值")
			}
		}
	}
	for i, o := range r.Sort {
		at := fmt.Sprintf("/sort/%d", i)
		if id, metric := strings.CutPrefix(o.Ref, StructuredMetricRef); o.Ref == "" {
			fail(at+"/ref", "请选择排序依据")
		} else if _, ok := r.Metric(id); metric && !ok {
			fail(at+"/ref", "排序引用的指标已不存在，请重新选择")
		} else if o.Ref == StructuredScoreRef && r.Scoring == nil {
			fail(at+"/ref", "规则没有评分，不能按总分排序")
		}
		if o.Direction != "" && o.Direction != "asc" && o.Direction != "desc" {
			fail(at+"/direction", "排序方向只能是升序或降序")
		}
	}
	if r.Limit < 0 || r.Limit > 10000 {
		fail("/limit", "取前几行须在 1 到 10000 之间")
	}
}

// blankValue 判断比较值是否没有填写。
func blankValue(v any) bool {
	if v == nil {
		return true
	}
	s, ok := v.(string)
	return ok && strings.TrimSpace(s) == ""
}

// wholeNumber 把 JSON 数值读成整数，不是整数时返回假。
func wholeNumber(v any) (int, bool) {
	var n int
	if _, err := fmt.Sscanf(fmt.Sprint(v), "%d", &n); err != nil || fmt.Sprint(n) != fmt.Sprint(v) {
		return 0, false
	}
	return n, true
}

// WholeNumber 把 JSON 数值读成整数，供映射算子链路时取名次数使用。
func WholeNumber(v any) (int, bool) { return wholeNumber(v) }
