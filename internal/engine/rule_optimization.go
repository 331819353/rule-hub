package engine

import (
	"math"
	"slices"
	"strconv"
	"strings"
)

// 润色后规则的四种类别。数据加工阶段：计算规则定义指标、分组与公式；过滤规则决定哪些数据或对象参与；
// 展示规则决定加工结果的排序、取前几项、保留字段、单位与精度。结论输出阶段：样式渲染规则按条件
// 给结论中的行或字段套用颜色、加粗与标签。样式草稿只能润色为展示规则或样式渲染规则。
const (
	CardCalculation = "calculation"
	CardFilter      = "filter"
	CardDisplay     = "display"
	CardRender      = "render"
)

type RuleCard struct {
	Title       string `json:"title"`
	Instruction string `json:"instruction"`
	// Category 是卡片的规则类别（calculation、filter、display、render）。旧版润色没有类别，按所在分组展示。
	Category string `json:"category,omitempty"`
	// Renders 是样式渲染规则（仅 render 类别）的结构化条件与样式，结论输出时由平台确定性套用。
	Renders []RenderRule `json:"renders,omitempty"`
	RuleDatasetScope
	SourceRuleIDs []string           `json:"sourceRuleIds"`
	FieldBindings []RuleFieldBinding `json:"fieldBindings,omitempty"`
	// Assertions are checks the polisher derived from a logic rule. They are
	// evaluated against the processed datasets that implement the card, so the
	// agent that processes the data is checked by rules it did not write.
	Assertions []RuleAssertion `json:"assertions,omitempty"`
	// Statements are checks of what the conclusion says about each object the
	// rule covers: the wording a branch requires, the figures it shows, their
	// colour, which branch applies, object order and presence.
	Statements []StatementAssertion `json:"statements,omitempty"`
}

// Assertion kinds. Each is evaluated on the original source rows behind a
// processed dataset (its lineage), so it holds through aggregation:
//
//	rows_match    every contributing source row satisfies the conditions
//	rows_exclude  no contributing source row satisfies the conditions
//	covers        every input row satisfying the conditions contributes
//	total         the sum of resultField over result rows equals the same
//	              metric recomputed independently over the input rows that
//	              satisfy the conditions (sum of sourceField, or a row count)
const (
	AssertionRowsMatch   = "rows_match"
	AssertionRowsExclude = "rows_exclude"
	AssertionCovers      = "covers"
	AssertionTotal       = "total"
)

// Assertion limits keep a polish result and its checks bounded.
const (
	MaxCardAssertions      = 8
	MaxAssertionConditions = 10
)

// RuleAssertion is one declarative check of a logic rule on one dataset.
type RuleAssertion struct {
	ID          string               `json:"id,omitempty"`
	Kind        string               `json:"kind"`
	DatasetID   string               `json:"datasetId,omitempty"`
	Description string               `json:"description"`
	Disabled    bool                 `json:"disabled,omitempty"`
	Conditions  []AssertionCondition `json:"conditions,omitempty"`
	Match       string               `json:"match,omitempty"`
	ResultField string               `json:"resultField,omitempty"`
	SourceField string               `json:"sourceField,omitempty"`
	Metric      string               `json:"metric,omitempty"`
	// DivideBy converts the source sum of a total assertion into the result's
	// unit before comparing, e.g. 10000 when the source is in 元 and the result
	// in 万元. Zero means no conversion; only total sums may set it.
	DivideBy float64 `json:"divideBy,omitempty"`
}

// AssertionCondition compares one source field with a value using the same
// operators as dataset filters.
type AssertionCondition struct {
	Field string `json:"field"`
	Op    string `json:"op"`
	Value any    `json:"value,omitempty"`
}

// assertionOps are the condition operators an assertion may use.
var assertionOps = []string{"eq", "ne", "gt", "gte", "lt", "lte", "in", "not_in", "contains", "not_contains",
	"starts_with", "ends_with", "is_null", "is_not_null"}

// Valid reports whether the assertion is structurally usable: a known kind,
// a description, conditions where the kind needs them and a result field for
// totals. Field names are checked against the dataset elsewhere.
func (a RuleAssertion) Valid() bool {
	if strings.TrimSpace(a.Description) == "" || len(a.Description) > 1200 || len(a.Conditions) > MaxAssertionConditions {
		return false
	}
	// A unit divisor must be a finite positive number, and only a summed
	// total has a unit to convert.
	if a.DivideBy != 0 {
		if !(a.DivideBy > 0) || math.IsInf(a.DivideBy, 0) || a.Kind != AssertionTotal || a.Metric == "count" {
			return false
		}
	}
	switch strings.ToLower(strings.TrimSpace(a.Match)) {
	case "", "all", "any":
	default:
		return false
	}
	for _, c := range a.Conditions {
		if strings.TrimSpace(c.Field) == "" || !slices.Contains(assertionOps, strings.ToLower(strings.TrimSpace(c.Op))) {
			return false
		}
	}
	switch a.Kind {
	case AssertionRowsMatch, AssertionRowsExclude:
		return len(a.Conditions) > 0
	case AssertionCovers:
		return true
	case AssertionTotal:
		if strings.TrimSpace(a.ResultField) == "" {
			return false
		}
		switch a.Metric {
		case "count":
			return true
		case "", "sum":
			return strings.TrimSpace(a.SourceField) != ""
		}
	}
	return false
}

// DropInvalidAssertions removes structurally invalid assertions, assertions on
// style cards and assertions bound to a dataset the card does not apply to,
// keeps at most MaxCardAssertions per dataset and numbers the rest a1, a2, ...
// It returns how many were dropped. 上限与 validAssertions 一致按数据集计算：跨数据集的规则每个数据集都需要自己的
// 核对项，按整张卡片计算会截掉排在后面的数据集，合计从此无法核对，而且没有任何提示。
func (result *RuleOptimization) DropInvalidAssertions() int {
	dropped := 0
	for i := range result.StyleCards {
		dropped += len(result.StyleCards[i].Assertions)
		result.StyleCards[i].Assertions = nil
	}
	for i := range result.LogicCards {
		card := &result.LogicCards[i]
		kept := make([]RuleAssertion, 0, len(card.Assertions))
		counts := map[string]int{}
		for _, a := range card.Assertions {
			a.Kind = strings.ToLower(strings.TrimSpace(a.Kind))
			a.Metric = strings.ToLower(strings.TrimSpace(a.Metric))
			for j := range a.Conditions {
				a.Conditions[j].Value = NormalizeConditionValue(a.Conditions[j].Value)
			}
			if !a.Valid() || counts[a.DatasetID] >= MaxCardAssertions || a.DatasetID != "" && !card.AppliesToDataset(a.DatasetID) {
				dropped++
				continue
			}
			counts[a.DatasetID]++
			a.ID = "a" + strconv.Itoa(len(kept)+1)
			kept = append(kept, a)
		}
		if len(kept) == 0 {
			kept = nil
		}
		card.Assertions = kept
	}
	return dropped
}

// NormalizeConditionValue turns a placeholder written as a JSON object —
// {"param": "month"} or {"ctx": "产业名称"} — into the text form the
// checks substitute ("{param:month}"), in lists too. A model may write
// either; left as an object it matches no row and every check fails.
func NormalizeConditionValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		if len(x) == 1 {
			for k, inner := range x {
				name, ok := inner.(string)
				key := strings.ToLower(strings.TrimSpace(k))
				if ok && (key == "param" || key == "ctx") && strings.TrimSpace(name) != "" {
					return "{" + key + ":" + strings.TrimSpace(name) + "}"
				}
			}
		}
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = NormalizeConditionValue(e)
		}
		return out
	}
	return v
}

// RuleFieldBinding records Pi's interpretation of a business term for one
// dataset. An aggregation is only needed for a metric with an implicit operation.
type RuleFieldBinding struct {
	DatasetID   string `json:"datasetId"`
	Term        string `json:"term"`
	FieldID     string `json:"fieldId,omitempty"`
	Aggregation string `json:"aggregation,omitempty"`
}

// AcceptsType checks the operations supported by the aggregate executor.
// Ordinary bindings and counts may reference any visible scalar column.
func (b RuleFieldBinding) AcceptsType(kind string) bool {
	switch b.Aggregation {
	case "", "count", "distinct":
		return kind != "" && kind != "stringList"
	case "sum", "avg", "min", "max", "median":
		return kind == "integer" || kind == "decimal"
	}
	return false
}

type RuleConflict struct {
	SourceRuleIDs []string `json:"sourceRuleIds"`
	Message       string   `json:"message"`
	Ignored       bool     `json:"ignored,omitempty"`
}

// RuleFieldNote is an advisory finding from comparing rule wording with the
// registered fields: a term without a matching field, a measure the dataset
// cannot support, or a condition an interface input already applies. Unlike a
// conflict it never blocks preview or publishing.
type RuleFieldNote struct {
	SourceRuleIDs []string `json:"sourceRuleIds"`
	DatasetIDs    []string `json:"datasetIds,omitempty"`
	Message       string   `json:"message"`
	// Action 写明在哪里、怎样修改；Example 是可以直接使用的草稿文字。旧结果没有这两项。
	Action  string `json:"action,omitempty"`
	Example string `json:"example,omitempty"`
}

// 修改建议的紧要程度：不改会影响结果、补充后更完整、已按默认口径处理只需确认。
const (
	AdviceRequired    = "required"
	AdviceRecommended = "recommended"
	AdviceConfirm     = "confirm"
)

// 修改建议指向的位置：逻辑规则草稿、样式规则草稿、设计思路、关联的数据集、参数。
const (
	AdviceLogic      = "logic"
	AdviceStyle      = "style"
	AdviceDesign     = "design"
	AdviceDatasets   = "datasets"
	AdviceParameters = "parameters"

	MaxRuleAdvice = 20
)

// RuleAdvice 是润色后给作者的一条修改建议：有什么问题（Issue）、到哪里（Target）怎样改（Action）。
// Example 是写给逻辑或样式草稿的完整文字，页面可以一键加入草稿。建议只作提示，不阻断发布。
type RuleAdvice struct {
	Level   string `json:"level"`
	Target  string `json:"target"`
	Title   string `json:"title"`
	Issue   string `json:"issue"`
	Action  string `json:"action"`
	Example string `json:"example,omitempty"`
	// SourceRuleIDs 是需要修改的草稿；为空表示应新增草稿，或修改位置不在草稿中。
	SourceRuleIDs []string `json:"sourceRuleIds,omitempty"`
	DatasetIDs    []string `json:"datasetIds,omitempty"`
}

// valid 检查一条建议是否写明了问题与改法。
func (a RuleAdvice) valid() bool {
	for _, text := range []string{a.Title, a.Issue, a.Action} {
		if strings.TrimSpace(text) == "" || len(text) > 2000 {
			return false
		}
	}
	return len(a.Example) <= 4000 && len(a.SourceRuleIDs) <= 40 && len(a.DatasetIDs) <= 200 &&
		slices.Contains([]string{AdviceRequired, AdviceRecommended, AdviceConfirm}, a.Level) &&
		slices.Contains([]string{AdviceLogic, AdviceStyle, AdviceDesign, AdviceDatasets, AdviceParameters}, a.Target)
}

// AddAdvice 追加一条建议；数量已满或内容不完整时忽略，不影响润色结果。
func (result *RuleOptimization) AddAdvice(items ...RuleAdvice) {
	for _, item := range items {
		if len(result.Advice) < MaxRuleAdvice && item.valid() {
			result.Advice = append(result.Advice, item)
		}
	}
}

// DropInvalidAdvice 去掉没有写明问题或改法的建议。它们只是辅助信息，不应让整份润色作废。
func (result *RuleOptimization) DropInvalidAdvice() {
	submitted := result.Advice
	result.Advice = nil
	result.AddAdvice(submitted...)
}

// 数据集写法的核对状态：润色技能自动对应、需要作者确认、作者已确认。
const (
	MentionMapped    = "mapped"
	MentionUnclear   = "unclear"
	MentionConfirmed = "confirmed"

	MaxDatasetMentions     = 40
	MaxDatasetMentionRunes = 100
)

// DatasetMention 是设计思路或规则草稿中与实际数据集名称不一致的一处写法，以及它对应的数据集。
// 待确认时 DatasetIDs 是可能的候选，Note 说明为什么无法确定。
type DatasetMention struct {
	Text       string   `json:"text"`
	DatasetIDs []string `json:"datasetIds,omitempty"`
	Status     string   `json:"status"`
	Note       string   `json:"note,omitempty"`
	// InDesign / RuleIDs 是写法的出处，由平台按原文填写。
	InDesign bool     `json:"inDesign,omitempty"`
	RuleIDs  []string `json:"ruleIds,omitempty"`
}

// DropInvalidMentions 去掉结构不完整的数据集写法。它们只是辅助信息，不应让整份润色作废。
func (result *RuleOptimization) DropInvalidMentions() {
	kept := result.DatasetMentions[:0:0]
	for _, m := range result.DatasetMentions {
		if m.Status == "" && len(m.DatasetIDs) > 0 {
			m.Status = MentionMapped
		} else if m.Status == "" {
			m.Status = MentionUnclear
		}
		if m.valid() && len(kept) < MaxDatasetMentions {
			kept = append(kept, m)
		}
	}
	result.DatasetMentions = kept
}

// valid 检查一处写法的结构；数据集之后可能被移除，因此不在这里核对是否存在。
func (m DatasetMention) valid() bool {
	return strings.TrimSpace(m.Text) != "" && len(m.Text) <= 4*MaxDatasetMentionRunes && len(m.Note) <= 2000 &&
		slices.Contains([]string{MentionMapped, MentionUnclear, MentionConfirmed}, m.Status) &&
		(m.Status == MentionUnclear || len(m.DatasetIDs) > 0)
}

// RuleChain 记录经授权字典解析的指标建议。只保存可读调用，发布时重新绑定输入及确切算子版本。
type RuleChain struct {
	Rules        []string `json:"rules"`
	Label        string   `json:"label"`
	Unit         string   `json:"unit,omitempty"`
	Precision    int      `json:"precision"`
	SameSnapshot bool     `json:"sameSnapshot,omitempty"`
	Chain        string   `json:"chain"`
}

type RuleOptimization struct {
	// OperatorChains / ChainNote 是旧版润色附带的算子链，仅为读取已保存的草稿与版本而保留。
	// 润色不再生成算子链，发布时由规则独立编制，平台不再读取这两个字段。
	OperatorChains   []RuleChain `json:"operatorChains,omitempty"`
	ChainNote        string      `json:"chainNote,omitempty"`
	DraftFingerprint string      `json:"draftFingerprint,omitempty"`
	// SourceLogicRules / SourceStyleRules 记录生成本次润色时的草稿。润色结果一经生成即持续生效，
	// 之后修改草稿不会让它失效，直到再次润色；校验与执行都以这份来源草稿为准。
	SourceLogicRules []AgentRule `json:"sourceLogicRules,omitempty"`
	SourceStyleRules []AgentRule `json:"sourceStyleRules,omitempty"`
	Summary          string      `json:"summary,omitempty"`
	// Suggestion 是用户对这份润色结果写下的修改建议。再次润色时，平台把已生成的规则、这份建议与
	// 原始草稿一起交给润色技能，在已生成规则的基础上增强；新的润色结果不再携带建议（已被采纳）。
	Suggestion string     `json:"suggestion,omitempty"`
	LogicCards []RuleCard `json:"logicCards"`
	StyleCards []RuleCard `json:"styleCards"`
	// Flows 是按数据集整理的加工步骤，见 dataset_flow.go；旧润色与整理失败时为空，页面按规则类别展示。
	Flows []DatasetFlow `json:"flows,omitempty"`
	// FlowSkips 说明个别规则在某些数据集上用不到的原因。
	FlowSkips  []FlowSkip      `json:"flowSkips,omitempty"`
	Changes    []string        `json:"changes"`
	Conflicts  []RuleConflict  `json:"conflicts"`
	FieldNotes []RuleFieldNote `json:"fieldNotes,omitempty"`
	// Advice 是写明改哪里、怎么改的修改建议。ValidationNotes 是旧版润色的纯文字意见，仅为读取已保存的结果而保留。
	Advice          []RuleAdvice `json:"advice,omitempty"`
	ValidationNotes []string     `json:"validationNotes,omitempty"`
	// DatasetMentions 是设计思路与草稿中同实际名称不一致的数据集写法及其对应，编排时据此定位数据集。
	DatasetMentions []DatasetMention `json:"datasetMentions,omitempty"`
	// Metrics 是从设计思路整理出的指标需求；SourceDesign 记录整理时的设计思路，之后修改会提示重新润色。
	Metrics      []MetricDemand `json:"metrics,omitempty"`
	SourceDesign string         `json:"sourceDesign,omitempty"`
	// StatementContext lists values the analysing agent must work out from
	// the data (e.g. the current industry's name from the code/parent-code
	// hierarchy) and pass with its conclusion; statements use them as {ctx:名称}.
	StatementContext []StatementContextVar `json:"statementContext,omitempty"`
	// AssertionQualification records how each logic card's row assertions
	// were admitted: written independently from the rule text alone, tested
	// against generated boundary data and mutated implementations, compared
	// with the polisher's reading, and rewritten when they fell short.
	AssertionQualification []AssertionQualification `json:"assertionQualification,omitempty"`
	// StatementQualification records the same admission for each logic
	// card's statement assertions: an independent reading of the branch
	// logic compared on sampled data, branch gaps, wrong-branch mutants and
	// the revisions it led to.
	StatementQualification []StatementQualification `json:"statementQualification,omitempty"`
}

// StatementQualification is the admission record of one logic card's
// statement assertions. Status uses the Qualification* values.
type StatementQualification struct {
	Card      string `json:"card"`
	CardTitle string `json:"cardTitle,omitempty"`
	Status    string `json:"status"`
	// Rounds counts revisions requested; Revised reports whether one was
	// adopted (it must score better and keep every object).
	Rounds     int  `json:"rounds"`
	Revised    bool `json:"revised,omitempty"`
	SampleRows int  `json:"sampleRows"`
	Branches   int  `json:"branches"`
	// Mutants are wrong-branch outputs (branch B written where branch A is
	// due); Killed counts those the statement checks would catch.
	Mutants       int      `json:"mutants"`
	Killed        int      `json:"killed"`
	Gaps          []string `json:"gaps,omitempty"`
	Survivors     []string `json:"survivors,omitempty"`
	Disagreements []string `json:"disagreements,omitempty"`
	Note          string   `json:"note,omitempty"`
}

// Assertion qualification statuses.
const (
	QualificationQualified   = "qualified"   // passes the reference, kills the mutants, readings agree
	QualificationWeak        = "weak"        // passes, but some mutated implementations go unnoticed
	QualificationDisputed    = "disputed"    // the two readings of the rule select different rows
	QualificationInvalid     = "invalid"     // fails its own reference implementation
	QualificationUnavailable = "unavailable" // no independent reading could be obtained
)

// AssertionQualification is the admission record of one logic card's
// assertions on one dataset.
type AssertionQualification struct {
	Card      string `json:"card"` // L1, L2… in card order
	CardTitle string `json:"cardTitle,omitempty"`
	DatasetID string `json:"datasetId"`
	// Source is "independent" (the rule-text-only author) or "polisher".
	Source string `json:"source"`
	Status string `json:"status"`
	// Rounds counts the independent author's attempts (1 = no rewrite).
	Rounds       int `json:"rounds"`
	BoundaryRows int `json:"boundaryRows"`
	Mutants      int `json:"mutants"`
	Killed       int `json:"killed"`
	// Equivalent counts mutants that select the same boundary rows as the
	// reference (they cannot be told apart and are left out of the score).
	Equivalent    int      `json:"equivalent,omitempty"`
	Survivors     []string `json:"survivors,omitempty"`
	Disagreements []string `json:"disagreements,omitempty"`
	Note          string   `json:"note,omitempty"`
}

// ValidateRuleOptimization accepts the original scope or an explicit narrowing
// within the unit's datasets. Reading a saved candidate never rewrites its cards.
func ValidateRuleOptimization(result RuleOptimization, logic, style []AgentRule, datasetIDs ...string) bool {
	enabled := map[string]bool{}
	for _, rule := range slices.Concat(logic, style) {
		enabled[rule.RuleID] = rule.Enabled
	}
	return result.validMetrics(enabled, datasetIDs) && checkRuleOptimization(result, logic, style, func(card *RuleCard, source RuleDatasetScope) bool {
		for _, b := range card.FieldBindings {
			if len(datasetIDs) != 0 && !slices.Contains(datasetIDs, b.DatasetID) {
				return false
			}
		}
		if card.sameAs(source) {
			return len(datasetIDs) == 0 || len(card.DatasetIssues(datasetIDs, "")) == 0
		}
		return card.isInferredSubset(source, datasetIDs)
	})
}

// InheritDatasetScopes uses the source drafts as the authority for generated cards.
func (result RuleOptimization) InheritDatasetScopes(logic, style []AgentRule) bool {
	return checkRuleOptimization(result, logic, style, func(card *RuleCard, source RuleDatasetScope) bool {
		card.RuleDatasetScope = source
		return true
	})
}

// ResolveDatasetScopes keeps the scope a card explicitly proposes when it only
// narrows the scope its source drafts already applied to, and falls back to the
// source draft otherwise. An inference may drop a dataset but never add one the
// author did not bind.
func (result *RuleOptimization) ResolveDatasetScopes(allowed []string, logic, style []AgentRule) bool {
	return checkRuleOptimization(*result, logic, style, func(card *RuleCard, source RuleDatasetScope) bool {
		if !card.isInferredSubset(source, allowed) {
			card.RuleDatasetScope = source
		}
		return true
	})
}

// isInferredSubset checks explicit references and effective coverage, including
// exclusions-only proposals that could otherwise add a previously excluded dataset.
func (scope RuleDatasetScope) isInferredSubset(source RuleDatasetScope, allowed []string) bool {
	bound := scope.BoundDatasetIDs()
	if len(bound)+len(scope.ExcludedDatasetIDs) == 0 || len(scope.DatasetIssues(allowed, "")) != 0 {
		return false
	}
	for _, id := range bound {
		if !source.AppliesToDataset(id) {
			return false
		}
	}
	return !slices.ContainsFunc(allowed, func(id string) bool {
		return scope.AppliesToDataset(id) && !source.AppliesToDataset(id)
	})
}

// validCategory 检查卡片类别：可以省略（旧版润色），填写时须为四类之一，样式卡片只能是展示或渲染规则。
func (card RuleCard) validCategory(style bool) bool {
	switch card.Category {
	case "":
		return true
	case CardDisplay, CardRender:
		return true
	case CardCalculation, CardFilter:
		return !style
	}
	return false
}

// Categorized 判断全部卡片都已标注类别；润色技能提交的结果须满足这一点。
func (result RuleOptimization) Categorized() bool {
	for _, group := range [][]RuleCard{result.LogicCards, result.StyleCards} {
		for _, card := range group {
			if card.Category == "" {
				return false
			}
		}
	}
	return true
}

// checkRuleOptimization checks coverage and grouping before applying the caller's
// scope policy to each card. Sources merged into one card must still have identical scopes.
func checkRuleOptimization(result RuleOptimization, logic, style []AgentRule, checkScope func(*RuleCard, RuleDatasetScope) bool) bool {
	if result.LogicCards == nil || result.StyleCards == nil || result.Changes == nil || result.Conflicts == nil ||
		len(result.Summary) > 12000 || result.Summary != "" && strings.TrimSpace(result.Summary) == "" ||
		len(result.Changes) > 40 || len(result.ValidationNotes) > 20 {
		return false
	}
	for _, change := range result.Changes {
		if strings.TrimSpace(change) == "" || len(change) > 2000 {
			return false
		}
	}
	for _, note := range result.ValidationNotes {
		if strings.TrimSpace(note) == "" || len(note) > 2000 {
			return false
		}
	}
	if len(result.Advice) > MaxRuleAdvice || slices.ContainsFunc(result.Advice, func(a RuleAdvice) bool { return !a.valid() }) {
		return false
	}
	type scope struct {
		style    bool
		datasets RuleDatasetScope
	}
	drafts := map[string]scope{}
	for kind, group := range [][]AgentRule{logic, style} {
		for _, rule := range group {
			if rule.Enabled {
				if _, exists := drafts[rule.RuleID]; exists || strings.TrimSpace(rule.RuleID) == "" {
					return false
				}
				drafts[rule.RuleID] = scope{style: kind == 1, datasets: rule.RuleDatasetScope}
			}
		}
	}
	covered := map[string]bool{}
	for kind, group := range [][]RuleCard{result.LogicCards, result.StyleCards} {
		// One source may need several steps or dataset-specific cards. Each
		// card still needs its own valid source, scope and field bindings.
		for i := range group {
			card := &group[i]
			if strings.TrimSpace(card.Title) == "" || len(card.Title) > 400 || strings.TrimSpace(card.Instruction) == "" ||
				len(card.Instruction) > 8000 || len(card.SourceRuleIDs) == 0 || len(card.SourceRuleIDs) > len(drafts) ||
				!card.validCategory(kind == 1) {
				return false
			}
			source := drafts[card.SourceRuleIDs[0]].datasets
			for _, id := range card.SourceRuleIDs {
				if draft, found := drafts[id]; !found || draft.style != (kind == 1) || !draft.datasets.sameAs(source) {
					return false
				}
				covered[id] = true
			}
			if !checkScope(card, source) || !card.validFieldBindings(kind == 1) || !card.validAssertions(kind == 1) || !card.validRenders() {
				return false
			}
		}
	}
	// Field notes are advisory, but each must still trace to enabled drafts.
	if len(result.FieldNotes) > 40 {
		return false
	}
	for _, note := range result.FieldNotes {
		if strings.TrimSpace(note.Message) == "" || len(note.Message) > 2000 || len(note.Action) > 2000 || len(note.Example) > 4000 || len(note.SourceRuleIDs) == 0 {
			return false
		}
		for _, id := range note.SourceRuleIDs {
			if _, found := drafts[id]; !found {
				return false
			}
		}
	}
	if len(result.DatasetMentions) > MaxDatasetMentions || slices.ContainsFunc(result.DatasetMentions, func(m DatasetMention) bool { return !m.valid() }) {
		return false
	}
	for _, conflict := range result.Conflicts {
		if strings.TrimSpace(conflict.Message) == "" || len(conflict.Message) > 2000 || len(conflict.SourceRuleIDs) == 0 || len(conflict.SourceRuleIDs) > len(drafts) {
			return false
		}
		for _, id := range conflict.SourceRuleIDs {
			if _, found := drafts[id]; !found {
				return false
			}
			covered[id] = true
		}
	}
	return len(covered) == len(drafts)
}

// validFieldBindings keeps saved and generated bindings in their originating
// logic card, rejects ambiguous terms, and preserves cards from older versions.
func (card RuleCard) validFieldBindings(style bool) bool {
	if len(card.FieldBindings) > 128 || style && len(card.FieldBindings) > 0 {
		return false
	}
	seen := map[[2]string]bool{}
	for _, b := range card.FieldBindings {
		key := [2]string{b.DatasetID, strings.ToLower(strings.TrimSpace(b.Term))}
		validSource := b.Aggregation == "rows" && b.FieldID == "" || b.FieldID != "" && b.AcceptsType("decimal")
		if b.DatasetID == "" || !validSource || key[1] == "" || len(b.Term) > 400 || seen[key] || !card.AppliesToDataset(b.DatasetID) {
			return false
		}
		seen[key] = true
	}
	return true
}

// validAssertions accepts saved assertions only on logic cards and within the
// card's datasets. 上限按数据集分别计算：独立复核逐个数据集采纳核对项，适用于多个数据集的卡片
// 合计可以超过 MaxCardAssertions；按整张卡片计算会让复核后的润色在保存时被当作失效内容去掉。
func (card RuleCard) validAssertions(style bool) bool {
	if style && len(card.Assertions) > 0 {
		return false
	}
	counts := map[string]int{}
	for _, a := range card.Assertions {
		counts[a.DatasetID]++
		if !a.Valid() || counts[a.DatasetID] > MaxCardAssertions || a.DatasetID != "" && !card.AppliesToDataset(a.DatasetID) {
			return false
		}
	}
	return true
}

func (result RuleOptimization) CardsForDataset(datasetID string) (logic, style []RuleCard) {
	otherDataset := func(card RuleCard) bool { return !card.AppliesToDataset(datasetID) }
	return slices.DeleteFunc(slices.Clone(result.LogicCards), otherDataset), slices.DeleteFunc(slices.Clone(result.StyleCards), otherDataset)
}

func (result RuleOptimization) HasConflictForDataset(datasetID string, logic, style []AgentRule) bool {
	conflicted := make(map[string]bool)
	for _, conflict := range result.Conflicts {
		if conflict.Ignored {
			continue
		}
		for _, id := range conflict.SourceRuleIDs {
			conflicted[id] = true
		}
	}
	applies := func(rule AgentRule) bool {
		return rule.Enabled && conflicted[rule.RuleID] && rule.AppliesToDataset(datasetID)
	}
	return slices.ContainsFunc(logic, applies) || slices.ContainsFunc(style, applies)
}

func (result RuleOptimization) ActiveConflicts() []RuleConflict {
	var out []RuleConflict
	for _, conflict := range result.Conflicts {
		if !conflict.Ignored {
			out = append(out, conflict)
		}
	}
	return out
}
