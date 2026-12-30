package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

type Field struct {
	ID         string `json:"fieldId"`
	Alias      string `json:"alias"`
	ColumnName string `json:"columnName"`
	Type       string `json:"type"`
	Nullable   bool   `json:"nullable"`
	Enum       []any  `json:"enum,omitempty"`
}

type Table struct {
	ID                  string   `json:"tableId"`
	SourceID            string   `json:"sourceId"`
	Name                string   `json:"name"`
	Kind                string   `json:"kind"`
	MetadataRevision    int      `json:"metadataRevision"`
	Fields              []Field  `json:"fields"`
	SortKeyFieldIDs     []string `json:"sortKeyFieldIds"`
	NonUniqueSortKey    bool     `json:"nonUniqueSortKey,omitempty"`
	OrganizationFieldID string   `json:"organizationFieldId,omitempty"`
}

type AnalysisNote struct {
	Title       string `json:"title"`
	Description string `json:"description"`
}

type Scope struct {
	TableID string `json:"tableId"`
	// Preserves the date boundaries of historical scene releases.
	BusinessTimeZone string     `json:"businessTimeZone,omitempty"`
	FixedFilter      *Condition `json:"fixedFilter,omitempty"`
}

type Dataset struct {
	DatasetID string     `json:"datasetId"`
	Name      string     `json:"name,omitempty"`
	SourceID  string     `json:"sourceId"`
	TableID   string     `json:"tableId"`
	Filter    *Condition `json:"filter,omitempty"`
	// UniqueKey 是作者指定的唯一键字段标识，合起来只对应一行；留空时由平台在编排前锁定。
	UniqueKey []string `json:"uniqueKey,omitempty"`
	// APIInputFilters are the request inputs an interface dataset always sends,
	// so its rows are narrowed before anything else reaches the unit.
	APIInputFilters []DatasetAPIInputFilter `json:"apiInputFilters,omitempty"`
	// APIInputParams bind a controllable input to parameters configured in the
	// parameter library. Several parameters are joined with commas into the one
	// value the input receives.
	APIInputParams []DatasetAPIInputParam `json:"apiInputParams,omitempty"`
	// Per-dataset structured derived fields, rules, and display columns (L-03).
	DerivedFields []DerivedField `json:"derivedFields,omitempty"`
	Columns       []ConfigColumn `json:"columns,omitempty"`
	LogicRules    []Rule         `json:"logicRules,omitempty"`
	StyleRules    []Rule         `json:"styleRules,omitempty"`
}

// DatasetAPIInputParam assigns library parameters to one controllable input.
type DatasetAPIInputParam struct {
	Input string `json:"input"`
	// ParameterIDs keep their configured order, which is the join order.
	ParameterIDs []string `json:"parameterIds"`
	// Defaults supply the value of a bound parameter when the caller omits it.
	// Keyed by parameter id; a parameter without an entry stays caller-only.
	// A dataset default is more specific than the parameter's own default.
	Defaults map[string]any `json:"defaults,omitempty"`
}

type DatasetAPIInputFilter struct {
	Input string `json:"input"`
	// Values combine fixed text and unified parameters. One input with several
	// values is sent as an array, which upstream reads as a multi-value filter.
	Values []DatasetAPIInputValue `json:"values"`
}

type DatasetAPIInputValue struct {
	Fixed            string `json:"fixed,omitempty"`
	ParameterID      string `json:"parameterId,omitempty"`
	LocalParameterID string `json:"localParameterId,omitempty"`
}

// LocalParameter stores the ordered filter values owned by one analysis unit version.
// Datasets reference its stable ID even when the author changes its name or values.
type LocalParameter struct {
	ID     string `json:"localParameterId"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Values []any  `json:"values"`
}

type Parameter struct {
	Name         string   `json:"name"`
	Type         string   `json:"type"`
	Required     bool     `json:"required"`
	Default      any      `json:"default,omitempty"`
	Enum         []any    `json:"enum,omitempty"`
	Min          any      `json:"min,omitempty"`
	Max          any      `json:"max,omitempty"`
	SceneCodes   []string `json:"sceneCodes,omitempty"`
	SectionCodes []string `json:"sectionCodes,omitempty"`
}

type ParameterBinding struct {
	Parameter
	FieldID   string `json:"fieldId"`
	Operator  string `json:"operator"`
	Transform string `json:"transform,omitempty"`
}

type UnifiedParameterBinding struct {
	ParameterID        string                         `json:"parameterId"`
	Bindings           []UnifiedParameterFieldBinding `json:"bindings"`
	ExcludedDatasetIDs []string                       `json:"excludedDatasetIds,omitempty"`
}

type UnifiedParameterFieldBinding struct {
	DatasetID     string                  `json:"datasetId,omitempty"`
	APIInput      string                  `json:"apiInput,omitempty"`
	FieldID       string                  `json:"fieldId"`
	Operator      string                  `json:"operator"`
	ValueSource   string                  `json:"valueSource,omitempty"`
	Transform     string                  `json:"transform"`
	ValueMap      []ParameterValueMapping `json:"valueMap,omitempty"`
	FallbackToRaw bool                    `json:"fallbackToRaw,omitempty"`
	// Default supplies the filter value for this dataset field when the caller
	// omits the parameter. A dataset default is more specific than the asset's
	// own default.
	Default any `json:"default,omitempty"`
}

func (b UnifiedParameterFieldBinding) UsesValueMap() bool {
	return b.ValueSource == "valueMap" || (b.ValueSource == "" && len(b.ValueMap) > 0)
}

type ParameterValueMapping struct {
	From any `json:"from"`
	To   any `json:"to"`

	targetMissing bool
}

func (p ParameterValueMapping) HasTargetValue() bool {
	return !p.targetMissing
}

func (p *ParameterValueMapping) UnmarshalJSON(data []byte) error {
	var wire struct {
		From any             `json:"from"`
		To   json.RawMessage `json:"to"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return err
	}
	*p = ParameterValueMapping{From: wire.From, targetMissing: len(wire.To) == 0}
	if p.targetMissing {
		return nil
	}
	decoder = json.NewDecoder(bytes.NewReader(wire.To))
	decoder.UseNumber()
	return decoder.Decode(&p.To)
}

type Constraint struct {
	Left     string `json:"left"`
	Operator string `json:"operator"`
	Right    string `json:"right"`
}

type Condition struct {
	All              []Condition `json:"all,omitempty"`
	Any              []Condition `json:"any,omitempty"`
	FieldID          string      `json:"fieldId,omitempty"`
	Operator         string      `json:"operator,omitempty"`
	Value            any         `json:"value,omitempty"`
	ValueSource      string      `json:"valueSource,omitempty"`
	Parameter        string      `json:"parameter,omitempty"`
	RightFieldID     string      `json:"rightFieldId,omitempty"`
	LocalParameterID string      `json:"localParameterId,omitempty"`
	// Populated on a projected literal so validation also checks the declared type.
	localParameterType string
	// OrderedDateText is set for runtime bounds formatted as fixed-width dates.
	OrderedDateText bool   `json:"-"`
	DateTextLayout  string `json:"-"`
}

type DerivedField struct {
	FieldID       string   `json:"fieldId"`
	Alias         string   `json:"alias"`
	Type          string   `json:"type"`
	Default       any      `json:"default"`
	AllowedValues []string `json:"allowedValues,omitempty"`
}

type ConfigColumn struct {
	FieldID string `json:"fieldId"`
	Label   string `json:"label"`
	Visible bool   `json:"visible"`
	Format  any    `json:"format,omitempty"`
}

type Rule struct {
	RuleID    string    `json:"ruleId"`
	Name      string    `json:"name"`
	Enabled   bool      `json:"enabled"`
	Order     int       `json:"order"`
	Condition Condition `json:"condition"`
	Action    Action    `json:"action"`
}

type RuleTestCase struct {
	Input    json.RawMessage `json:"input"`
	Expected string          `json:"expected"`
}

type AgentRule struct {
	RuleID string `json:"ruleId"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	RuleDatasetScope
	Weight      int            `json:"weight"`
	Enabled     bool           `json:"enabled"`
	Instruction string         `json:"instruction"`
	TestCases   []RuleTestCase `json:"testCases,omitempty"`
	Before      string         `json:"before,omitempty"`
	After       string         `json:"after,omitempty"`
}

type Action struct {
	Type    string    `json:"type"`
	FieldID string    `json:"fieldId,omitempty"`
	Value   any       `json:"value,omitempty"`
	Style   Highlight `json:"style,omitzero"`
}

type Config struct {
	AnalysisUnitCode          string             `json:"analysisUnitCode,omitempty"`
	AnalysisUnitVersion       int                `json:"analysisUnitVersion,omitempty"`
	AnalysisUnitFollowCurrent bool               `json:"analysisUnitFollowCurrent,omitempty"`
	AnalysisUnitUseDraft      bool               `json:"analysisUnitUseDraft,omitempty"` // Use the saved unit scope while drafting rules.
	Name                      string             `json:"name"`
	RuleName                  string             `json:"ruleName,omitempty"`
	Description               string             `json:"description"`
	RuleDescription           string             `json:"ruleDescription,omitempty"`
	AnalysisNotes             []AnalysisNote     `json:"analysisNotes"`
	AnalysisMarkdown          string             `json:"analysisMarkdown,omitempty"`
	Tags                      []string           `json:"tags"`
	Datasets                  []Dataset          `json:"datasets,omitzero"`
	LocalParameters           []LocalParameter   `json:"localParameters,omitempty"`
	DataScope                 Scope              `json:"dataScope"`
	ParameterBindings         []ParameterBinding `json:"parameterBindings"`
	ParameterConstraints      []Constraint       `json:"parameterConstraints,omitempty"`
	DerivedFields             []DerivedField     `json:"derivedFields"`
	Columns                   []ConfigColumn     `json:"columns"`
	LogicRules                []Rule             `json:"logicRules"`
	StyleRules                []Rule             `json:"styleRules"`
	AgentLogicRules           []AgentRule        `json:"agentLogicRules,omitempty"`
	AgentStyleRules           []AgentRule        `json:"agentStyleRules,omitempty"`
	RuleOptimization          *RuleOptimization  `json:"ruleOptimization,omitempty"`
	// RuleMode 为 structured 时规则以点选方式配置：StructuredRules 是规则本身，FieldRoles 记录作者调整过的字段角色
	// （数据集 → 字段 → 维度、指标或属性）。此时 AgentLogicRules 由平台按结构化规则生成，不由作者填写。
	RuleMode        string                       `json:"ruleMode,omitempty"`
	StructuredRules []StructuredRule             `json:"structuredRules,omitempty"`
	FieldRoles      map[string]map[string]string `json:"fieldRoles,omitempty"`

	UnifiedParameterBindings []UnifiedParameterBinding `json:"unifiedParameterBindings,omitempty"`
	// SearchConditions are the request's resolved physical-field predicates, also included in FixedFilter.
	SearchConditions []Condition `json:"-"`
	// APIInputValues contains only resolved bindings for the selected dataset and request.
	APIInputValues map[string]any `json:"-"`
	// ChainInputs 在原单元筛选组装后单独合入，避免把需要保留的 JSON 数组转换成逗号字符串。
	ChainInputs map[string]any `json:"-"`
	// APIParameterValues carries normalized caller values to dataset input bindings.
	// Local field conditions and API inputs consume separate subsets of the request.
	APIParameterValues map[string]any `json:"-"`
	// QueryValues 是 SQL 数据集本次请求已标准化的语句参数，只附在读取来源的配置副本上。
	QueryValues map[string]any `json:"-"`

	defaultDatasetColumns bool
}

func (cfg Config) Parameters() []Parameter {
	params := make([]Parameter, 0, len(cfg.ParameterBindings))
	for _, binding := range cfg.ParameterBindings {
		params = append(params, binding.Parameter)
	}
	return params
}

func DecodeConfig(raw json.RawMessage) (Config, error) {
	var cfg Config
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return cfg, errors.New("分析单元配置应为对象")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return cfg, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return cfg, errors.New("分析单元配置应为单个对象")
	}
	return cfg, nil
}

type RawRow map[string]any

type Column struct {
	// Unit 是已授权投影的业务计量单位，只在登记了单位时传递。
	Unit    string `json:"unit,omitempty"`
	FieldID string `json:"fieldId,omitempty"`
	Field   string `json:"field"`
	Label   string `json:"label"`
	Type    string `json:"type"`
	Format  any    `json:"format,omitempty"`
}

type Highlight struct {
	Highlight string `json:"highlight,omitempty"`
}

type RowStyle struct {
	Row   *Highlight           `json:"row,omitempty"`
	Cells map[string]Highlight `json:"cells,omitempty"`
}

type Hit struct {
	RuleID string `json:"ruleId"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
}

type Row struct {
	Data      map[string]any `json:"data"`
	Style     RowStyle       `json:"style"`
	Hits      []Hit          `json:"hits,omitempty"`
	SourceKey []any          `json:"-"`
}

type Options struct {
	SourceProjection  SourceProjection
	SourcePage        bool // external detail reads may continue from the last scanned key
	Limit             int
	ScanLimit         int
	After             []any
	OrganizationIDs   []string
	UsableFieldIDs    []string
	ReadableFieldIDs  []string
	PublicFieldIDs    []string
	IncludeSourceKeys bool
}

type Result struct {
	Examined      int            `json:"-"`
	AppliedParams map[string]any `json:"appliedParams"`
	Columns       []Column       `json:"columns"`
	Rows          []Row          `json:"rows"`
	ScanLimited   bool           `json:"scanLimited"`
	Truncated     bool           `json:"truncated"`
	LastKey       []any          `json:"-"`
}

type RulesView struct {
	Columns       []Column         `json:"columns"`
	DerivedFields []map[string]any `json:"derivedFields"`
	LogicRules    []map[string]any `json:"logicRules"`
	StyleRules    []map[string]any `json:"styleRules"`
}

type Issue struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Field   string `json:"field,omitempty"`
}

type Error struct {
	Code    string
	Message string
	Field   string
	Issues  []Issue
}

func (err *Error) Error() string { return err.Message }
