package platform

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/engine"
)

type topicSearchParameter struct {
	ParameterID string       `json:"parameterId,omitempty"`
	Name        string       `json:"name"`
	Label       string       `json:"label,omitempty"`
	Description string       `json:"description"`
	Type        string       `json:"type"`
	Shape       string       `json:"shape,omitempty"`
	Required    bool         `json:"required"`
	InputFormat string       `json:"inputFormat,omitempty"`
	limits      *chainLimits // 从已核验的单元版本计算，调用方不能自行指定范围。
	// chainDefaults 按章节保存算子所引用参数的默认值，省略该参数时数据读取与算子使用同一个值。
	chainDefaults map[string]json.RawMessage
	Bindings      []topicSearchBinding `json:"bindings"`
}

type topicSearchBinding struct {
	Chain          bool                           `json:"chain,omitempty"`
	SectionCode    string                         `json:"sectionCode"`
	DatasetID      string                         `json:"datasetId"`
	APIInput       string                         `json:"apiInput,omitempty"`
	JoinPosition   int                            `json:"joinPosition,omitempty"`
	FilterPosition int                            `json:"filterPosition,omitempty"`
	FieldID        string                         `json:"fieldId"`
	Operator       string                         `json:"operator"`
	ValueSource    string                         `json:"valueSource,omitempty"`
	Transform      string                         `json:"transform"`
	TimeZone       string                         `json:"timeZone,omitempty"`
	ValueMap       []engine.ParameterValueMapping `json:"valueMap,omitempty"`
	FallbackToRaw  bool                           `json:"fallbackToRaw,omitempty"`
	Default        any                            `json:"default,omitempty"`
	autoFieldType  string
	autoDateFormat automaticDateFormat
}

// Dataset-owned members are one-based positions in the unit's ordered input or
// filter. The dataset reader assembles these together after request normalization.
func (b topicSearchBinding) datasetInputMember() bool {
	return b.JoinPosition > 0 || b.FilterPosition > 0
}

func (p topicSearchParameter) inputShape() string {
	if p.ParameterID != "" && p.Shape == "" && p.Type == "string" && slices.ContainsFunc(p.Bindings, func(binding topicSearchBinding) bool {
		return isSearchListOperator(binding.Operator)
	}) {
		return "list"
	}
	return p.Shape
}

func (b topicSearchBinding) unitBinding() engine.UnifiedParameterFieldBinding {
	return engine.UnifiedParameterFieldBinding{
		DatasetID: b.DatasetID, FieldID: b.FieldID, Operator: b.Operator, APIInput: b.APIInput,
		ValueSource: b.ValueSource, Transform: b.Transform, ValueMap: b.ValueMap, FallbackToRaw: b.FallbackToRaw,
		Default: b.Default,
	}
}

var topicDateFormats = map[string]string{"YYYYMMDD": "20060102", "YYYY-MM-DD": time.DateOnly, "YYYY/MM/DD": "2006/01/02"}

func (p topicSearchParameter) dateFormat() string {
	if p.InputFormat == "" {
		return "YYYYMMDD"
	}
	return p.InputFormat
}

func (p topicSearchParameter) declaration() engine.Parameter {
	return engine.Parameter{Name: p.Name, Type: p.Type, Required: p.Required}
}

func (topic topicConfig) hasSearchParameters() bool {
	return len(topic.SearchParameters) != 0 || (topic.AutomaticSearch != nil && len(topic.AutomaticSearch.UnitParameters) != 0)
}

func (topic topicConfig) normalizeSearch(fallback []engine.Parameter, constraints []engine.Constraint, input map[string]any) (map[string]any, error) {
	return topic.normalizeSearchWithPreviewDefaults(fallback, constraints, input, nil)
}

// normalizeSearchWithPreviewDefaults uses catalog values for omitted parameters,
// in previews and in released calls. Explicit inputs still use the topic's configured wire format.
func (topic topicConfig) normalizeSearchWithPreviewDefaults(fallback []engine.Parameter, constraints []engine.Constraint, input map[string]any, assets map[string]parameterAsset) (map[string]any, error) {
	var defs []engine.Parameter
	if topic.AutomaticSearch != nil {
		fallback = topic.AutomaticSearch.UnitParameters
		defs = slices.Clone(fallback)
	}
	if len(topic.SearchParameters) == 0 {
		return engine.NormalizeParams(fallback, constraints, input)
	}
	values := make(map[string]any, len(input))
	maps.Copy(values, input)
	unified := make(map[string]any)
	for _, p := range topic.SearchParameters {
		value, present := values[p.Name]
		field := "params." + p.Name
		if p.ParameterID != "" {
			var normalized any
			var err error
			asset := assets[p.ParameterID]
			switch {
			case present:
				normalized, err = p.normalizeInput(value, field)
			case len(asset.Default) > 0 && !slices.ContainsFunc(p.Bindings, func(b topicSearchBinding) bool { return b.Chain }):
				normalized, err = asset.normalizeDefault(asset.Default, p.inputShape(), field)
			default:
				if p.Required {
					return nil, issue(400, "INVALID_PARAMETERS", "缺少必填参数 "+p.Name, field)
				}
				continue
			}
			if err != nil {
				return nil, err
			}
			if err = p.limits.validate(&engine.ChainParam{Name: p.Name}, normalized); err != nil {
				return nil, err
			}
			if topic.AutomaticSearch != nil && slices.ContainsFunc(defs, func(unit engine.Parameter) bool { return unit.Name == p.Name }) {
				values[p.Name] = normalized
			} else {
				unified[p.Name] = normalized
				delete(values, p.Name)
			}
			continue
		}
		defs = append(defs, p.declaration())
		if present && p.Type == "date" {
			normalized, err := p.normalizeScalar(value, field, false)
			if err != nil {
				return nil, err
			}
			values[p.Name] = normalized
		}
	}
	params, err := engine.NormalizeParams(defs, nil, values)
	if err == nil {
		maps.Copy(params, unified)
	}
	return params, err
}

func (b topicSearchBinding) condition(p topicSearchParameter, value any, timezone string) engine.Condition {
	condition := engine.Condition{FieldID: b.FieldID, Operator: b.Operator, Value: value}
	if p.Type != "date" {
		return condition
	}
	day, _ := time.Parse(time.DateOnly, value.(string))
	if layout := topicDateFormats[b.Transform]; layout != "" {
		condition.Value = day.Format(layout)
	}
	if b.Transform == "dateAsInteger" {
		condition.Value, _ = strconv.ParseInt(day.Format(topicDateFormats["YYYYMMDD"]), 10, 64)
	}
	if b.Transform != "dayTimestamp" {
		return condition
	}
	location := engine.TimestampLocation(timezone)
	start := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, location)
	next := start.AddDate(0, 0, 1)
	at := func(op string, t time.Time) engine.Condition {
		return engine.Condition{FieldID: b.FieldID, Operator: op, Value: t.UTC().Format(time.RFC3339Nano)}
	}
	switch b.Operator {
	case "eq":
		return engine.Condition{All: []engine.Condition{at("gte", start), at("lt", next)}}
	case "neq":
		return engine.Condition{Any: []engine.Condition{at("lt", start), at("gte", next)}}
	case "gt":
		return at("gte", next)
	case "lte":
		return at("lt", next)
	default:
		return at(b.Operator, start)
	}
}

func (b topicSearchBinding) supports(p topicSearchParameter, field engine.Field) bool {
	if !slices.Contains([]string{"eq", "neq", "gt", "gte", "lt", "lte"}, b.Operator) {
		return false
	}
	if b.Operator != "eq" && b.Operator != "neq" && !slices.Contains([]string{"date", "timestamp", "integer", "decimal"}, field.Type) {
		return false
	}
	if p.Type == "date" {
		switch b.Transform {
		case "dayTimestamp":
			return field.Type == "timestamp"
		case "dateAsInteger":
			return field.Type == "integer"
		case "identity":
			return field.Type == "date"
		default:
			return field.Type == "string" && topicDateFormats[b.Transform] != ""
		}
	}
	return b.Transform == "identity" && p.Type == field.Type
}

func (s *Server) validateTopicSearch(rq *request, topic topicConfig) error {
	if len(topic.SearchParameters) == 0 {
		return nil
	}
	type target struct {
		section string
		dataset string
	}
	configs := map[target]engine.Config{}
	for _, unit := range topic.Sections {
		v := unit.reference().snapshot(rq.tenant)
		if v == nil {
			return badConfig("/config/sections", "检索条件引用的单元版本不可用")
		}
		cfg, err := engine.DecodeConfig(v.Config)
		if err != nil {
			return err
		}
		for _, dataset := range sceneDatasets(cfg) {
			selected, _ := cfg.ForDataset(dataset.DatasetID)
			configs[target{unit.Code, dataset.DatasetID}] = selected
		}
	}
	seen := map[string]bool{}
	seenInputs := map[[3]string]bool{}
	required := map[target]map[string]bool{}
	for i, p := range topic.SearchParameters {
		path := fmt.Sprintf("/config/searchParameters/%d", i)
		if !codePattern.MatchString(p.Name) || seen[p.Name] || strings.TrimSpace(p.Description) == "" {
			return badConfig(path, "检索参数须有唯一有效的名称和描述")
		}
		seen[p.Name] = true
		if !slices.Contains([]string{"string", "date", "timestamp", "integer", "decimal", "boolean"}, p.Type) ||
			(p.Type == "date" && topicDateFormats[p.dateFormat()] == "") ||
			(p.Type == "timestamp" && (!slices.Contains([]string{"RFC3339", "epochSeconds", "epochMilliseconds"}, p.wireFormat()) || p.ParameterID == "" && p.InputFormat != "")) ||
			(p.Type != "date" && p.Type != "timestamp" && p.InputFormat != "") || (p.ParameterID == "" && p.Shape != "") {
			return badConfig(path, "检索参数类型或传入格式无效")
		}
		if len(p.Bindings) == 0 {
			return badConfig(path, "请为检索参数至少关联一个数据集字段或 API 入参")
		}
		promotedList := p.Shape == "" && p.inputShape() == "list"
		bindings := map[[5]string]bool{}
		for j, b := range p.Bindings {
			bindingPath := fmt.Sprintf("%s/bindings/%d", path, j)
			key := target{b.SectionCode, b.DatasetID}
			cfg, exists := configs[key]
			table, found := s.resolveTable(rq.tenant, cfg.DataScope.TableID)
			bindingKey := [5]string{b.SectionCode, b.DatasetID, b.FieldID, b.Operator, b.Transform}
			if !exists || !found || table.Disabled {
				return badConfig(bindingPath, "请选择有效的主题单元和数据集，每条映射只能配置一次")
			}
			access, ok := rq.userDataGrants()[table.Table.ID]
			if !ok {
				return denied()
			}
			if b.Chain {
				if p.ParameterID == "" || fingerprint(b) != fingerprint(topicSearchBinding{SectionCode: b.SectionCode, DatasetID: b.DatasetID, Chain: true}) {
					return badConfig(bindingPath, "算子参数只能由已发布链生成")
				}
				continue
			}
			if b.APIInput != "" {
				inputKey := [3]string{b.SectionCode, b.DatasetID, b.APIInput}
				if p.ParameterID == "" || b.TimeZone != "" {
					return badConfig(bindingPath, "API 入参须引用统一参数")
				}
				if !b.datasetInputMember() && seenInputs[inputKey] {
					return badConfig(bindingPath, "同一数据集的 API 入参只能由一个统一参数绑定一次")
				}
				if err := validateAPIInputBinding(s, rq, table.Table, b.unitBinding(), bindingPath); err != nil {
					return err
				}
				if !b.datasetInputMember() {
					seenInputs[inputKey] = true
				}
				continue
			}
			if bindings[bindingKey] {
				return badConfig(bindingPath, "每条字段映射只能配置一次")
			}
			bindings[bindingKey] = true
			field := slices.IndexFunc(table.Table.Fields, func(field engine.Field) bool { return field.ID == b.FieldID })
			if field < 0 {
				return badConfig(bindingPath, "请选择有效字段，并匹配比较方式及转换格式")
			}
			if p.ParameterID == "" {
				if b.TimeZone != "" || b.ValueSource != "" || len(b.ValueMap) != 0 || b.Default != nil || !b.supports(p, table.Table.Fields[field]) {
					return badConfig(bindingPath, "请选择有效字段，并匹配比较方式及转换格式")
				}
			} else if suffix, message := unitParameterShapeIssue(b.unitBinding(), p.Type, p.Shape, table.Table.Fields[field]); message != "" {
				return sectionError(badConfig(bindingPath+suffix, message), key.section, false)
			} else if b.Default != nil {
				if _, err := normalizeTopicBindingDefault(p, b, bindingPath+"/default"); err != nil {
					return sectionError(badConfig(bindingPath+"/default", "数据集默认值无效："+err.Error()), key.section, false)
				}
			}
			if promotedList {
				if isOrderedParameterComparison(b.Operator) {
					return sectionError(badConfig(bindingPath+"/operator", "同一参数启用多选后不支持大小比较"), key.section, false)
				}
				if slices.ContainsFunc(cfg.ParameterBindings, func(old engine.ParameterBinding) bool { return old.Name == p.Name }) {
					return sectionError(badConfig(bindingPath, "同名旧参数只支持单值，不能用于多选"), key.section, false)
				}
			}
			if access.Usable != nil && !slices.Contains(access.Usable, b.FieldID) {
				return denied()
			}
			if p.Required {
				if required[key] == nil {
					required[key] = map[string]bool{}
				}
				for _, old := range cfg.ParameterBindings {
					if b.matchesUnitParameter(p, old) {
						required[key][old.Name] = true
					}
				}
			}
		}
	}
	if topic.AutomaticSearch != nil {
		return nil
	}
	for key, cfg := range configs {
		for _, p := range cfg.ParameterBindings {
			if p.Required && p.Default == nil && !required[key][p.Name] {
				return sectionError(badConfig("/config/searchParameters", "请为单元必填参数 "+p.Name+" 配置必填检索条件，字段、类型及比较方式须一致"), key.section, false)
			}
		}
	}
	return nil
}

func (b topicSearchBinding) matchesUnitParameter(topic topicSearchParameter, unit engine.ParameterBinding) bool {
	if topic.inputShape() != "" {
		return false
	}
	if b.FieldID != unit.FieldID || b.Operator != unit.Operator || topic.Type != unit.Type {
		return false
	}
	if topic.ParameterID == "" {
		return true
	}
	if b.unitBinding().UsesValueMap() {
		return false
	}
	return b.Transform == "identity" && unit.Transform == "" ||
		b.Transform == "dayTimestamp" && unit.Transform == "dateStartOfDay" && (b.Operator == "gte" || b.Operator == "lt")
}

// Resolve upstream inputs before sampling any fields for automatic date conversion.
func (topic topicConfig) datasetAPIInputs(section, dataset string, normalized map[string]any) map[string]any {
	var inputs map[string]any
	for _, p := range topic.SearchParameters {
		value, ok := normalized[p.Name]
		if !ok || p.ParameterID == "" {
			continue
		}
		for _, binding := range p.Bindings {
			if binding.SectionCode == section && binding.DatasetID == dataset && binding.APIInput != "" && !binding.datasetInputMember() {
				if inputs == nil {
					inputs = make(map[string]any)
				}
				inputs[binding.APIInput] = p.apiInputValue(value)
			}
		}
	}
	return inputs
}

func (topic topicConfig) datasetSearch(cfg engine.Config, section, dataset string, normalized, legacy map[string]any, automatic *automaticParameterContext) (engine.Config, map[string]any, error) {
	return topic.datasetSearchWithExplicit(cfg, section, dataset, normalized, nil, legacy, automatic)
}

// releasedDefaults 返回对外执行时可用于省略参数的参数库默认值。必填参数仍须由调用方传入，
// 与单元原有参数同名的沿用单元自己的必填设置和默认值，这两类都不取参数库。
func (topic topicConfig) releasedDefaults(assets map[string]parameterAsset) map[string]parameterAsset {
	out := map[string]parameterAsset{}
	for _, p := range topic.SearchParameters {
		asset, ok := assets[p.ParameterID]
		if !ok || p.Required || topic.AutomaticSearch != nil &&
			slices.ContainsFunc(topic.AutomaticSearch.UnitParameters, func(unit engine.Parameter) bool { return unit.Name == p.Name }) {
			continue
		}
		out[p.ParameterID] = asset
	}
	return out
}

// datasetValues 返回某个章节读取数据时使用的参数值。算子引用的参数省略时不进入 normalized，以便算子沿用
// 引用处的默认值；但同一参数也筛选数据时不能因此放开筛选，这里补上该章节封存的默认值。
func (topic topicConfig) datasetValues(section string, normalized map[string]any) (map[string]any, error) {
	values := normalized
	for _, p := range topic.SearchParameters {
		raw := p.chainDefaults[section]
		if _, given := normalized[p.Name]; given || len(raw) == 0 {
			continue
		}
		value, err := (parameterAsset{Type: p.Type, Shape: p.Shape}).normalizeDefault(raw, p.inputShape(), "params."+p.Name)
		if err != nil {
			return nil, err
		}
		if len(values) == len(normalized) {
			values = maps.Clone(normalized)
			if values == nil {
				values = map[string]any{}
			}
		}
		values[p.Name] = value
	}
	return values, nil
}

// requestValues 选出数据集接口入参可用的参数值：数据集自己声明了默认值的参数，省略时由数据集决定，不用参数库的值；
// 仅由章节默认值补上的参数只交给确实引用它的数据集，避免覆盖加工流程引用处的默认值。
func (topic topicConfig) requestValues(cfg engine.Config, dataset string, values, normalized map[string]any, explicit map[string]bool) map[string]any {
	ds, _ := datasetByID(cfg, dataset)
	if explicit == nil && len(values) == len(normalized) {
		return values
	}
	own, used, out := datasetAPIDefaults(ds), ds.APIParameterIDs(), maps.Clone(values)
	for _, p := range topic.SearchParameters {
		_, given := normalized[p.Name]
		if explicit != nil && !explicit[p.Name] && own[p.ParameterID] || !given && !slices.Contains(used, p.ParameterID) {
			delete(out, p.Name)
		}
	}
	return out
}

// datasetSearchWithExplicit applies caller values, dataset-level defaults, and
// preview asset defaults in priority order: caller value > dataset default > asset default.
// When explicit is nil, every key in normalized is treated as caller-supplied.
func (topic topicConfig) datasetSearchWithExplicit(cfg engine.Config, section, dataset string, normalized map[string]any, explicit map[string]bool, legacy map[string]any, automatic *automaticParameterContext) (engine.Config, map[string]any, error) {
	// Local fields consume the legacy subset. Dataset request inputs use the
	// normalized values of their own referenced parameters on the final read.
	values, err := topic.datasetValues(section, normalized)
	if err != nil {
		return cfg, nil, err
	}
	cfg.APIParameterValues = topic.requestValues(cfg, dataset, values, normalized, explicit)
	if topic.AutomaticSearch != nil {
		legacy = subsetParams(normalized, cfg.Parameters())
	}
	if len(topic.SearchParameters) == 0 {
		return cfg, legacy, nil
	}
	params := map[string]any{}
	if topic.AutomaticSearch != nil {
		params = legacy
	}
	var conditions []engine.Condition
	cfg.APIInputValues = topic.datasetAPIInputs(section, dataset, values)
	for _, p := range topic.SearchParameters {
		callerValue, hasNormalized := values[p.Name]
		_, given := normalized[p.Name]
		callerExplicit := given && (explicit == nil || explicit[p.Name])
		for _, binding := range p.Bindings {
			if binding.SectionCode != section || binding.DatasetID != dataset || binding.APIInput != "" || binding.Chain {
				continue
			}
			var value any
			var hasValue bool
			switch {
			case callerExplicit:
				value, hasValue = callerValue, true
			case binding.Default != nil:
				resolved, err := normalizeTopicBindingDefault(p, binding, "params."+p.Name)
				if err != nil {
					return cfg, nil, err
				}
				if resolved != nil {
					value, hasValue = resolved, true
				}
			case hasNormalized:
				value, hasValue = callerValue, true
			}
			if !hasValue {
				continue
			}
			binding, err := automatic.bind(binding, p, value, cfg.APIInputValues)
			if err != nil {
				return cfg, nil, err
			}
			condition, err := binding.searchCondition(p, value, cfg.DataScope.BusinessTimeZone)
			if err != nil {
				return cfg, nil, err
			}
			conditions = append(conditions, condition)
			if topic.AutomaticSearch != nil {
				continue
			}
			for _, unit := range cfg.ParameterBindings {
				if binding.matchesUnitParameter(p, unit) {
					params[unit.Name] = value
				}
			}
		}
	}
	return withSearchConditions(cfg, conditions), params, nil
}

func (b topicSearchBinding) searchCondition(p topicSearchParameter, value any, timezone string) (engine.Condition, error) {
	if p.ParameterID == "" {
		return b.condition(p, value, timezone), nil
	}
	condition, err := b.resolvedCondition(p, value, b.effectiveTimeZone(timezone))
	if err != nil {
		return engine.Condition{}, issue(400, "INVALID_PARAMETERS", err.Error(), "params."+p.Name)
	}
	return condition, nil
}

func withSearchConditions(cfg engine.Config, conditions []engine.Condition) engine.Config {
	if len(conditions) == 0 {
		return cfg
	}
	cfg.SearchConditions = conditions
	if cfg.DataScope.FixedFilter != nil {
		conditions = append(conditions, *cfg.DataScope.FixedFilter)
	}
	cfg.DataScope.FixedFilter = &engine.Condition{All: conditions}
	return cfg
}

func (cfg serviceConfig) usesTopicParameters() bool {
	return cfg.ManagedByTopic || cfg.UseTopicParameters
}

func (cfg serviceConfig) serviceSearchTopic(t *tenantState, raw json.RawMessage) (topicConfig, error) {
	topic, err := configDecode[topicConfig](cfg.lockedTopicConfig(raw))
	if err != nil {
		return topic, err
	}
	if !cfg.usesTopicParameters() {
		topic.SearchParameters = nil
		topic.AutomaticSearch = nil
	} else if err := topic.validatePublishedUnifiedSearch(t); err != nil {
		return topic, issue(409, "CONFIGURATION_UNAVAILABLE", "统一参数的已发布映射不可用", "")
	}
	return topic, nil
}

func (topic topicConfig) publicSearchContract() []body {
	out := make([]body, 0, len(topic.SearchParameters))
	unitParameters := map[string]body{}
	if topic.AutomaticSearch != nil {
		for _, p := range topic.AutomaticSearch.UnitParameters {
			item := body{"name": p.Name, "type": p.Type, "required": p.Required}
			if p.Type == "date" {
				item["inputFormat"] = "YYYY-MM-DD"
			}
			if p.Default != nil {
				item["default"] = p.Default
			}
			if len(p.Enum) != 0 {
				item["enum"] = p.Enum
			}
			if p.Min != nil {
				item["min"] = p.Min
			}
			if p.Max != nil {
				item["max"] = p.Max
			}
			unitParameters[p.Name] = item
		}
	}
	for _, p := range topic.SearchParameters {
		item := body{"name": p.Name, "type": p.Type, "description": p.Description, "required": p.Required}
		if p.Label != "" {
			item["label"] = p.Label
		}
		if unit, ok := unitParameters[p.Name]; ok {
			maps.Copy(item, unit)
			if p.Required {
				item["required"] = true
			}
			delete(unitParameters, p.Name)
		}
		p.limits.addLimits(item)
		if slices.ContainsFunc(p.Bindings, func(b topicSearchBinding) bool { return b.Chain }) {
			item["nullable"] = false
		}
		if format := p.wireFormat(); format != "" {
			item["inputFormat"] = format
		}
		if shape := p.inputShape(); shape != "" {
			item["shape"] = shape
		}
		out = append(out, item)
	}
	if topic.AutomaticSearch != nil {
		for _, p := range topic.AutomaticSearch.UnitParameters {
			if item, found := unitParameters[p.Name]; found {
				out = append(out, item)
			}
		}
	}
	return out
}

func (s *Server) serviceSearchContract(rq *request, service *object, allowed []int, explicit int, code string) (body, error) {
	release, err := serviceSnapshot(service, allowed, explicit, nil)
	if err != nil {
		return nil, err
	}
	if err := rq.useReleaseManifest(release); err != nil {
		return nil, err
	}
	cfg, err := configDecode[serviceConfig](release.Config)
	if err != nil {
		return nil, err
	}
	topicVersion := cfg.topicReference().snapshot(rq.tenant)
	if cfg.Topic != code || topicVersion == nil {
		return nil, missing()
	}
	topic, err := cfg.serviceSearchTopic(rq.tenant, topicVersion.Config)
	if err != nil {
		return nil, err
	}
	var parameters any = cfg.Parameters
	if cfg.usesTopicParameters() {
		parameters = topic.publicSearchContract()
	}
	return body{"serviceVersion": release.Version, "topicCode": code, "topicVersion": topicVersion.Version, "parameters": parameters}, nil
}

func (s *Server) addRuleSearchContract(rq *request, c *caller, cfg serviceConfig, ref ruleBinding, datasetID string, raw json.RawMessage, out body) error {
	release := cfg.topicReference().snapshot(rq.tenant)
	if release == nil {
		return missing()
	}
	topic, err := cfg.serviceSearchTopic(rq.tenant, release.Config)
	if err != nil {
		return err
	}
	out["topicCode"], out["topicVersion"], out["sectionCode"], out["ruleConfigurationCode"] =
		cfg.Topic, release.Version, ref.SectionCode, ref.Scene
	out["parameters"] = topic.publicSearchContract()
	var applied map[string]any
	if len(raw) != 0 {
		values, err := configDecode[map[string]any](raw)
		if err != nil {
			return issue(400, "INVALID_PARAMETERS", "参数须为对象", "params")
		}
		applied, err = topic.normalizeSearch(nil, nil, values)
		if err != nil {
			return err
		}
		out["appliedParams"] = applied
	}
	var bindings []body
	for _, p := range topic.SearchParameters {
		for _, b := range p.Bindings {
			if b.SectionCode != ref.SectionCode || (datasetID != "" && datasetID != b.DatasetID) {
				continue
			}
			selected, table, opts, err := s.sceneForDataset(rq.tenant, c, ref.reference(), b.DatasetID)
			if b.Chain {
				if err == nil {
					bindings = append(bindings, body{"name": p.Name, "datasetId": b.DatasetID, "chain": true})
				}
				continue
			}
			if b.APIInput != "" {
				if err == nil && permitsAPIInput(s, rq, table, b.APIInput) {
					item := body{"name": p.Name, "datasetId": b.DatasetID, "apiInput": b.APIInput}
					if b.JoinPosition > 0 {
						item["joinPosition"] = b.JoinPosition
					}
					if b.FilterPosition > 0 {
						item["filterPosition"] = b.FilterPosition
					}
					bindings = append(bindings, item)
				}
				continue
			}
			if err == nil && (opts.UsableFieldIDs == nil || slices.Contains(opts.UsableFieldIDs, b.FieldID)) {
				item := body{"name": p.Name, "datasetId": b.DatasetID, "fieldId": b.FieldID, "operator": b.Operator, "transform": b.Transform}
				if b.ValueSource != "" {
					item["valueSource"] = b.ValueSource
				}
				if b.Default != nil {
					item["default"] = b.Default
				}
				if usesParameterBusinessTimeZone(b.Transform) {
					item["timeZone"] = b.effectiveTimeZone(selected.DataScope.BusinessTimeZone)
				}
				if b.unitBinding().UsesValueMap() {
					item["usesValueMap"] = true
					if b.FallbackToRaw {
						item["fallbackToRaw"] = true
					}
					if includes(opts.ReadableFieldIDs, b.FieldID) {
						item["valueMap"] = b.ValueMap
					}
				}
				if slices.ContainsFunc(table.Fields, func(field engine.Field) bool { return field.ID == b.FieldID }) {
					if value, present := applied[p.Name]; present {
						inputs := topic.datasetAPIInputs(b.SectionCode, b.DatasetID, applied)
						b, err := s.automaticParameters(rq, selected, c.Data).bind(b, p, value, inputs)
						if err != nil {
							return err
						}
						if _, err := b.searchCondition(p, value, selected.DataScope.BusinessTimeZone); err != nil {
							return err
						}
					}
					bindings = append(bindings, item)
				}
			}
		}
	}
	out["searchBindings"] = bindings
	return nil
}
