package platform

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/engine"
)

var unitParameterTypeConversions = map[string][2]string{
	"integerToDecimal":         {"integer", "decimal"},
	"decimalToInteger":         {"decimal", "integer"},
	"stringToInteger":          {"string", "integer"},
	"stringToDecimal":          {"string", "decimal"},
	"stringToBoolean":          {"string", "boolean"},
	"stringToTimestamp":        {"string", "timestamp"},
	"stringEpochSeconds":       {"string", "timestamp"},
	"stringEpochMilliseconds":  {"string", "timestamp"},
	"stringDateToDayTimestamp": {"string", "timestamp"},
	"integerToString":          {"integer", "string"},
	"decimalToString":          {"decimal", "string"},
	"booleanToString":          {"boolean", "string"},
}

var integerParameterPattern = regexp.MustCompile(`^-?[0-9]+$`)

// Only text associations may create or edit a value map. Historical mappings may be kept as-is.
func (s *Server) validateNewValueSources(t *tenantState, raw, previous json.RawMessage) error {
	next, err := engine.DecodeConfig(raw)
	if err != nil {
		return err
	}
	var old engine.Config
	if len(previous) > 0 {
		old, _ = engine.DecodeConfig(previous)
	}
	datasets := sceneDatasets(next)
	for i, param := range next.UnifiedParameterBindings {
		asset := t.ParameterAssets[param.ParameterID]
		for j, binding := range param.Bindings {
			if !binding.UsesValueMap() {
				continue
			}
			key := fingerprint(binding)
			if slices.ContainsFunc(old.UnifiedParameterBindings, func(before engine.UnifiedParameterBinding) bool {
				return before.ParameterID == param.ParameterID && slices.ContainsFunc(before.Bindings, func(candidate engine.UnifiedParameterFieldBinding) bool {
					return candidate.UsesValueMap() && fingerprint(candidate) == key
				})
			}) {
				continue
			}
			if s.permitsTextValueMap(t, datasets, asset, binding) {
				continue
			}
			return badConfig(fmt.Sprintf("/config/unifiedParameterBindings/%d/bindings/%d/valueSource", i, j), "按值映射仅适用于文本参数关联文本字段")
		}
	}
	return nil
}

func (s *Server) permitsTextValueMap(t *tenantState, datasets []engine.Dataset, asset parameterAsset, binding engine.UnifiedParameterFieldBinding) bool {
	if asset.Type != "string" || asset.Shape == "range" {
		return false
	}
	index := slices.IndexFunc(datasets, func(dataset engine.Dataset) bool { return dataset.DatasetID == binding.DatasetID })
	if index < 0 {
		return false
	}
	table, found := s.resolveTable(t, datasets[index].TableID)
	return found && slices.ContainsFunc(table.Table.Fields, func(f engine.Field) bool { return f.ID == binding.FieldID && f.Type == "string" })
}

func normalizeUnitParameterValue(kind string, value any) (any, bool) {
	const name = "value"
	values, err := engine.NormalizeParams([]engine.Parameter{{Name: name, Type: kind, Required: true}}, nil, map[string]any{name: value})
	return values[name], err == nil
}

func parseUnitParameterInteger(text string) (any, bool) {
	if !integerParameterPattern.MatchString(text) {
		return nil, false
	}
	value, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return nil, false
	}
	return normalizeUnitParameterValue("integer", value)
}

func isOrderedParameterComparison(operator string) bool {
	switch operator {
	case "gt", "gte", "lt", "lte":
		return true
	}
	return false
}

func usesParameterBusinessTimeZone(transform string) bool {
	return transform == "auto" || transform == "dayTimestamp" || transform == "stringDateToDayTimestamp"
}

func unitParameterShapeIssue(binding engine.UnifiedParameterFieldBinding, paramType, shape string, field engine.Field) (string, string) {
	switch shape {
	case "":
		if isSearchListOperator(binding.Operator) {
			if paramType != "string" || field.Type != "string" {
				return "/operator", "单值参数仅在文本字段上可启用多选"
			}
			binding.Operator = "eq"
		}
	case "list":
		if !isSearchListOperator(binding.Operator) {
			return "/operator", "清单须选择属于或不属于"
		}
		binding.Operator = "eq"
	case "range":
		textDate := paramType == "date" && field.Type == "string" && (binding.Transform == "auto" || topicDateFormats[binding.Transform] != "")
		if !rangeParameterType(paramType) || !rangeParameterType(field.Type) && !textDate || binding.UsesValueMap() || binding.Operator != "between" {
			return "/operator", "区间须使用原值和可排序的字段格式"
		}
		binding.Operator = "eq"
	}
	return unitParameterBindingIssue(binding, paramType, field)
}

func textUsesList(asset parameterAsset, bindings []engine.UnifiedParameterFieldBinding) bool {
	return asset.Type == "string" && asset.Shape == "" && slices.ContainsFunc(bindings, func(binding engine.UnifiedParameterFieldBinding) bool {
		return isSearchListOperator(binding.Operator)
	})
}

func unitParameterBindingIssue(binding engine.UnifiedParameterFieldBinding, paramType string, field engine.Field) (string, string) {
	if binding.FallbackToRaw && (binding.ValueSource != "valueMap" || paramType != "string" || field.Type != "string") {
		return "/fallbackToRaw", "原值回退仅适用于文本字段的按值映射"
	}
	if binding.ValueSource != "" && binding.ValueSource != "raw" && binding.ValueSource != "valueMap" {
		return "/valueSource", "请选择原值或按值映射"
	}
	if !binding.UsesValueMap() {
		if len(binding.ValueMap) > 0 {
			return "/valueMap", "使用原值时请清除值映射"
		}
		if binding.Transform == "auto" {
			if !supportsAutomaticParameter(paramType, field.Type) {
				return "/fieldId", "参数类型与目标字段不支持自动转换"
			}
			ordered := isOrderedParameterComparison(binding.Operator) && (rangeParameterType(field.Type) || paramType == "date" && field.Type == "string")
			if binding.Operator != "eq" && binding.Operator != "neq" && !ordered {
				return "/operator", "比较方式与目标字段类型不匹配"
			}
			return "", ""
		}
		target := topicSearchBinding{Operator: binding.Operator, Transform: binding.Transform}
		if conversion, ok := unitParameterTypeConversions[binding.Transform]; ok && conversion == [2]string{paramType, field.Type} {
			paramType, target.Transform = field.Type, "identity"
		}
		if isOrderedParameterComparison(target.Operator) && paramType == "date" && field.Type == "string" && topicDateFormats[target.Transform] != "" {
			// Fixed-width date text preserves chronological order.
			target.Operator = "eq"
		}
		if !target.supports(topicSearchParameter{Type: paramType}, field) {
			return "", "请选择与参数及字段类型匹配的比较方式和加工方式"
		}
		return "", ""
	}
	if len(binding.ValueMap) == 0 && !binding.FallbackToRaw {
		return "/valueMap", "请至少配置一个字段值对应的参数值"
	}
	if binding.Transform != "identity" || field.Type == "stringList" {
		return "/valueMap", "按值映射须使用标量字段的实际值"
	}
	ordered := isOrderedParameterComparison(binding.Operator)
	if binding.Operator != "eq" && binding.Operator != "neq" && (!ordered || !rangeParameterType(field.Type)) {
		return "/operator", "请选择与字段类型匹配的比较方式"
	}
	type mappingKey struct{ from, to any }
	seen := make(map[mappingKey]bool, len(binding.ValueMap))
	for i, pair := range binding.ValueMap {
		from, valid := normalizeUnitParameterValue(paramType, pair.From)
		if !valid {
			return fmt.Sprintf("/valueMap/%d/from", i), "参数值须与统一参数类型匹配"
		}
		if ordered && seen[mappingKey{from: from}] {
			return fmt.Sprintf("/valueMap/%d/from", i), "大小比较时，每个参数值只能映射到一个字段值"
		}
		if binding.ValueSource == "" && seen[mappingKey{from: from}] {
			return fmt.Sprintf("/valueMap/%d/from", i), "来源值不能重复"
		}
		to, valid := normalizeUnitParameterValue(field.Type, pair.To)
		// Registered fields are never required, so mapping a parameter to a null
		// field value is always allowed.
		nullable := binding.ValueSource == "valueMap" && pair.HasTargetValue() && pair.To == nil
		if ordered && !valid {
			return fmt.Sprintf("/valueMap/%d/to", i), "大小比较须选择与字段类型匹配的非空值"
		}
		if !valid && !nullable {
			return fmt.Sprintf("/valueMap/%d/to", i), "目标值须与字段类型匹配"
		}
		key := mappingKey{from: from, to: to}
		if binding.ValueSource == "" || ordered {
			key.to = nil
		} else if seen[key] {
			return fmt.Sprintf("/valueMap/%d/to", i), "同一参数值和字段值的映射不能重复"
		}
		seen[key] = true
	}
	return "", ""
}

func unitParameterCondition(binding engine.UnifiedParameterFieldBinding, paramType string, canonical any, timezone string) (engine.Condition, error) {
	condition := engine.Condition{FieldID: binding.FieldID, Operator: binding.Operator}
	if !binding.UsesValueMap() {
		switch binding.Transform {
		case "integerToDecimal", "integerToString":
			condition.Value = strconv.FormatInt(canonical.(int64), 10)
		case "decimalToInteger":
			value, valid := normalizeUnitParameterValue("integer", json.Number(canonical.(string)))
			if !valid {
				return engine.Condition{}, errors.New("数值转为整数字段时，参数值必须是安全范围内的整数")
			}
			condition.Value = value
		case "stringToInteger":
			value, valid := parseUnitParameterInteger(canonical.(string))
			if !valid {
				return engine.Condition{}, errors.New("文本转为整数字段时，参数值必须是安全范围内的十进制整数文本")
			}
			condition.Value = value
		case "stringToDecimal":
			value, valid := normalizeUnitParameterValue("decimal", canonical)
			if !valid {
				return engine.Condition{}, errors.New("文本转为小数字段时，参数值必须是十进制数文本")
			}
			condition.Value = value
		case "stringToBoolean":
			value, valid := parseSearchBoolean(canonical)
			if !valid {
				return engine.Condition{}, errors.New("文本转为布尔字段时，参数值必须是 true、false、1 或 0")
			}
			condition.Value = value
		case "stringToTimestamp":
			value, valid := parseSearchInstant(canonical)
			if !valid {
				return engine.Condition{}, errors.New("文本转时间戳时，参数值须使用带时区的 RFC3339 格式")
			}
			condition.Value = value
		case "stringEpochSeconds", "stringEpochMilliseconds":
			milliseconds := binding.Transform == "stringEpochMilliseconds"
			value, valid := parseSearchEpoch(canonical, milliseconds)
			if !valid {
				unit := "秒"
				if milliseconds {
					unit = "毫秒"
				}
				return engine.Condition{}, errors.New("文本转时间戳时，参数值须为有效的 Unix " + unit + "整数文本")
			}
			condition.Value = value
		case "stringDateToDayTimestamp":
			for _, layout := range topicDateFormats {
				if day, valid := parseSearchDate(canonical, layout); valid {
					target := topicSearchBinding{FieldID: binding.FieldID, Operator: binding.Operator, Transform: "dayTimestamp"}
					return target.condition(topicSearchParameter{Type: "date"}, day, timezone), nil
				}
			}
			return engine.Condition{}, errors.New("按自然日匹配时间戳时，参数值须为 YYYYMMDD、YYYY-MM-DD 或 YYYY/MM/DD 格式的有效日期")
		case "decimalToString":
			condition.Value = canonical
		case "booleanToString":
			condition.Value = strconv.FormatBool(canonical.(bool))
		default:
			target := topicSearchBinding{FieldID: binding.FieldID, Operator: binding.Operator, Transform: binding.Transform}
			condition = target.condition(topicSearchParameter{Type: paramType}, canonical, timezone)
			condition.OrderedDateText = isOrderedParameterComparison(binding.Operator) && paramType == "date" && topicDateFormats[binding.Transform] != ""
		}
		return condition, nil
	}
	ordered := isOrderedParameterComparison(binding.Operator)
	var values []any
	includesNull := false
	for _, pair := range binding.ValueMap {
		if from, valid := normalizeUnitParameterValue(paramType, pair.From); !valid || from != canonical {
			continue
		}
		if binding.ValueSource == "" && !ordered {
			condition.Value = pair.To
			return condition, nil
		}
		if pair.To == nil {
			includesNull = true
		} else {
			values = append(values, pair.To)
		}
	}
	if ordered {
		if includesNull || len(values) > 1 {
			return engine.Condition{}, errors.New("大小比较时，参数值须映射到一个非空字段值")
		}
		if len(values) == 1 {
			condition.Value = values[0]
			return condition, nil
		}
	}
	switch len(values) {
	case 0:
		if !includesNull {
			return engine.Condition{}, errors.New("输入值在字段的值映射中没有对应项")
		}
		if binding.Operator == "eq" {
			condition.Operator = "isNull"
		} else {
			condition.Operator = "isNotNull"
		}
	case 1:
		condition.Value = values[0]
	default:
		condition.Value = values
		if binding.Operator == "eq" {
			condition.Operator = "in"
		} else {
			condition.Operator = "notIn"
		}
	}
	if includesNull && len(values) > 0 && binding.Operator == "eq" {
		return engine.Condition{Any: []engine.Condition{condition, {FieldID: binding.FieldID, Operator: "isNull"}}}, nil
	}
	return condition, nil
}

func permitsAPIInput(s *Server, rq *request, table engine.Table, path string) bool {
	if table.Kind != "apiResult" {
		return false
	}
	return slices.Contains(rq.queryInputScope(s, table.SourceID), path)
}

func validateAPIInputBinding(s *Server, rq *request, table engine.Table, binding engine.UnifiedParameterFieldBinding, path string) error {
	if !permitsAPIInput(s, rq, table, binding.APIInput) {
		return badConfig(path+"/apiInput", "请选择该数据源固定查询参数中的入参位置")
	}
	if binding.FieldID != "" || binding.Operator != "" || binding.Transform != "" || binding.ValueSource != "" || len(binding.ValueMap) != 0 || binding.FallbackToRaw || binding.Default != nil {
		return badConfig(path, "API 入参关联只需选择入参位置。字段筛选请单独添加字段关联")
	}
	return nil
}

// normalizeBindingDefault parses a dataset-level field default using the
// parameter's type and effective binding shape (scalar, list, or range).
// Accepts canonical JSON values as well as the text forms entered in the UI
// (comma-separated lists, "min,max" ranges, and common date layouts).
func normalizeBindingDefault(asset parameterAsset, binding engine.UnifiedParameterFieldBinding, field string) (any, error) {
	p := topicSearchParameter{
		ParameterID: asset.ID,
		Name:        asset.Code,
		Type:        asset.Type,
		Shape:       asset.Shape,
	}
	if asset.Type == "string" && asset.Shape == "" && isSearchListOperator(binding.Operator) {
		p.Shape = "list"
	}
	return normalizeTopicBindingDefault(p, topicSearchBinding{
		Operator: binding.Operator,
		Default:  binding.Default,
	}, field)
}

func normalizeTopicBindingDefault(p topicSearchParameter, binding topicSearchBinding, field string) (any, error) {
	if binding.Default == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(binding.Default)
	if err != nil {
		return nil, invalid("默认值无法编码", field)
	}
	if len(encoded) == 0 || string(encoded) == "null" {
		return nil, nil
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, invalid("默认值的 JSON 格式无效", field)
	}
	if value == nil {
		return nil, nil
	}
	shape := p.Shape
	if p.Type == "string" && shape == "" && isSearchListOperator(binding.Operator) {
		shape = "list"
	}
	if text, ok := value.(string); ok {
		trimmed := strings.TrimSpace(text)
		if trimmed == "" {
			return nil, nil
		}
		if p.Type != "string" || shape != "" {
			value = trimmed
		}
		switch shape {
		case "list":
			if strings.HasPrefix(trimmed, "[") {
				var items []any
				dec := json.NewDecoder(strings.NewReader(trimmed))
				dec.UseNumber()
				if err := dec.Decode(&items); err == nil && dec.Decode(new(any)) == io.EOF {
					value = items
				}
			}
		case "range":
			if strings.HasPrefix(trimmed, "{") {
				var bounds map[string]any
				dec := json.NewDecoder(strings.NewReader(trimmed))
				dec.UseNumber()
				if err := dec.Decode(&bounds); err == nil && dec.Decode(new(any)) == io.EOF {
					value = bounds
				}
			} else if parts := strings.Split(normalizeFullWidthListCommas(trimmed), ","); len(parts) == 2 {
				bounds := map[string]any{}
				if min := strings.TrimSpace(parts[0]); min != "" {
					bounds["min"] = min
				}
				if max := strings.TrimSpace(parts[1]); max != "" {
					bounds["max"] = max
				}
				if len(bounds) > 0 {
					value = bounds
				}
			}
		}
	}
	declaration := topicSearchParameter{Type: p.Type, Shape: shape, InputFormat: "YYYY-MM-DD"}
	if p.Type == "timestamp" {
		declaration.InputFormat = "RFC3339"
	}
	if p.Type == "date" {
		if text, ok := value.(string); ok && shape == "" {
			for format, layout := range topicDateFormats {
				if _, valid := parseSearchDate(text, layout); valid {
					declaration.InputFormat = format
					break
				}
			}
		}
	}
	return declaration.normalizeInput(value, field)
}

// isAPIResultTable reports whether the table is backed by an HTTP interface. Such
// tables expose no local predicates: callers narrow them through query inputs.
func isAPIResultTable(table registeredTable) bool {
	return table.Registration != nil && table.Registration.API != nil
}

func (s *Server) validateUnitParameterBindings(rq *request, cfg engine.Config) error {
	if len(cfg.UnifiedParameterBindings) == 0 {
		return nil
	}
	unitDatasets := sceneDatasets(cfg)
	datasets := make(map[string]engine.Dataset, len(unitDatasets))
	for _, dataset := range unitDatasets {
		datasets[dataset.DatasetID] = dataset
	}
	seenParams := make(map[string]bool, len(cfg.UnifiedParameterBindings))
	seenInputs := map[[2]string]bool{}
	for parameterIndex, parameter := range cfg.UnifiedParameterBindings {
		parameterPath := fmt.Sprintf("/config/unifiedParameterBindings/%d", parameterIndex)
		asset, exists := rq.tenant.ParameterAssets[parameter.ParameterID]
		if !exists || seenParams[parameter.ParameterID] {
			return badConfig(parameterPath+"/parameterId", "请选择本租户内未重复的统一参数")
		}
		seenParams[parameter.ParameterID] = true
		covered := make(map[string]bool, len(datasets))
		multiText := textUsesList(asset, parameter.Bindings)
		type targetKey struct{ dataset, field, operator string }
		seenTargets := make(map[targetKey]bool, len(parameter.Bindings))
		for targetIndex, target := range parameter.Bindings {
			path := fmt.Sprintf("%s/bindings/%d", parameterPath, targetIndex)
			dataset, exists := datasets[target.DatasetID]
			if !exists {
				return badConfig(path+"/datasetId", "请选择分析单元内可用的数据集")
			}
			// Historical clients may still send explicit exclusions. Unbound
			// datasets already have that semantics, even after a dataset is removed.
			if slices.Contains(parameter.ExcludedDatasetIDs, target.DatasetID) {
				return badConfig(path+"/datasetId", "已排除的数据集不能同时配置字段绑定")
			}
			if !covered[target.DatasetID] {
				selected, _ := cfg.ForDataset(target.DatasetID)
				for _, legacy := range selected.ParameterBindings {
					if legacy.Name != asset.Code {
						continue
					}
					if legacy.Type != asset.Type {
						return badConfig(path+"/datasetId", "统一参数「"+asset.Code+"」与此数据集的同名旧参数类型冲突")
					}
					if asset.Shape != "" || multiText {
						return badConfig(path+"/datasetId", "此数据集的同名旧参数只支持单值")
					}
				}
			}
			covered[target.DatasetID] = true
			table, found := s.resolveTable(rq.tenant, dataset.TableID)
			if !found || table.Disabled {
				return badConfig(path+"/datasetId", "数据集的结果表不可用")
			}
			access, granted := rq.userDataGrants()[table.Table.ID]
			if !granted {
				return denied()
			}
			// An API result table has no server-side index or predicate pushdown, so
			// a unified parameter can only reach it through its request inputs.
			if isAPIResultTable(table) && target.APIInput == "" {
				return badConfig(path+"/apiInput", "接口数据源的数据集只支持关联 API 入参")
			}
			if target.APIInput != "" {
				if err := validateAPIInputBinding(s, rq, table.Table, target, path); err != nil {
					return err
				}
				key := [2]string{target.DatasetID, target.APIInput}
				if seenInputs[key] {
					return badConfig(path+"/apiInput", "同一数据集的每个 API 入参只能绑定一次")
				}
				seenInputs[key] = true
				continue
			}
			fieldIndex := slices.IndexFunc(table.Table.Fields, func(field engine.Field) bool { return field.ID == target.FieldID })
			if fieldIndex < 0 {
				return badConfig(path+"/fieldId", "请选择当前数据集的已登记字段")
			}
			key := targetKey{target.DatasetID, target.FieldID, target.Operator}
			if seenTargets[key] {
				return badConfig(path, "同一数据集、字段及比较方式的绑定只能配置一次")
			}
			seenTargets[key] = true
			if access.Usable != nil && !includes(access.Usable, target.FieldID) {
				return denied()
			}
			if fieldPath, message := unitParameterShapeIssue(target, asset.Type, asset.Shape, table.Table.Fields[fieldIndex]); message != "" {
				return badConfig(path+fieldPath, message)
			}
			if target.Default != nil {
				if _, err := normalizeBindingDefault(asset, target, path+"/default"); err != nil {
					return badConfig(path+"/default", "数据集默认值无效："+err.Error())
				}
			}
			if multiText && isOrderedParameterComparison(target.Operator) {
				return badConfig(path+"/operator", "同一参数启用多选后不支持大小比较")
			}
			if timezone := cfg.DataScope.BusinessTimeZone; usesParameterBusinessTimeZone(target.Transform) && timezone != "" {
				if _, err := time.LoadLocation(timezone); err != nil || timezone == "Local" {
					return badConfig("/config/dataScope/businessTimeZone", "业务时区须使用有效的固定名称")
				}
			}
		}
	}
	return nil
}

// executeUnitPreview runs the selected dataset with its bound preview parameters
// and reports the values used by both legacy and shared filters.
func (s *Server) executeUnitPreview(rq *request, cfg engine.Config, datasetID string, input map[string]any, opts engine.Options) (engine.Result, error) {
	if len(cfg.Datasets) > 0 && datasetID == "" {
		datasetID = cfg.Datasets[0].DatasetID
	}
	selected, ok := cfg.ForDataset(datasetID)
	if !ok {
		return engine.Result{}, invalid("请选择分析单元的数据集", "/datasetId")
	}
	selected, legacy, normalized, err := s.prepareUnitPreview(rq, cfg, selected, datasetID, input)
	if err != nil {
		return engine.Result{}, err
	}
	result, err := s.executeDatasetQuery(rq, selected, datasetID, rq.userDataGrants(), legacy, opts, true)
	if err == nil {
		maps.Copy(result.AppliedParams, normalized)
	}
	return result, err
}

// datasetAPIDefaults lists the parameters this dataset states a default for,
// across its controllable inputs and its request filters.
func datasetAPIDefaults(dataset engine.Dataset) map[string]bool {
	own := make(map[string]bool)
	for _, param := range dataset.APIInputParams {
		for id := range param.Defaults {
			own[id] = true
		}
	}
	return own
}

// siblingParameters 汇总单元内各数据集声明的参数编码，供读取单个数据集时识别「属于其他数据集」的参数。
// 来源包括接口可控参数、接口入参过滤、数据集自带的旧参数，以及已发布加工与共享筛选引用的参数；
// 统一参数的字段绑定由 prepareUnitPreview 自行处理。
// tableID 是当前数据集的结果表：它自身的共享筛选引用的参数会影响取数范围，不列入结果，避免取值被悄悄忽略。
func (s *Server) siblingParameters(rq *request, cfg engine.Config, tableID string) map[string]bool {
	names := map[string]bool{}
	addAsset := func(id string) {
		if asset, ok := rq.tenant.ParameterAssets[id]; ok {
			names[asset.Code] = true
		}
	}
	for _, dataset := range sceneDatasets(cfg) {
		for _, id := range dataset.APIParameterIDs() {
			addAsset(id)
		}
		for _, id := range rq.tenant.assetParameters(dataset.TableID) {
			addAsset(id)
		}
		if part, ok := cfg.ForDataset(dataset.DatasetID); ok {
			for _, p := range part.Parameters() {
				names[p.Name] = true
			}
		}
	}
	for _, use := range rq.tenant.sceneChainUses(cfg, nil) {
		names[use.Param.Name] = true
	}
	for id, filtered := range rq.tenant.assetParamDependencies(tableID) {
		if filtered {
			delete(names, rq.tenant.ParameterAssets[id].Code)
		}
	}
	return names
}

// prepareUnitPreview builds field predicates and API inputs from the same
// catalog defaults for the unit editor and the rule effect sampler.
func (s *Server) prepareUnitPreview(rq *request, cfg, selected engine.Config, datasetID string, input map[string]any) (engine.Config, map[string]any, map[string]any, error) {
	var search topicConfig
	values := map[string]any{}
	explicit := map[string]bool{}
	datasetDefaults := map[string]any{}
	legacy := make(map[string]any, len(input))
	maps.Copy(legacy, input)
	legacyDefinitions := selected.Parameters()
	legacyIndex := func(code string) int {
		return slices.IndexFunc(legacyDefinitions, func(p engine.Parameter) bool { return p.Name == code })
	}
	for _, declaration := range cfg.UnifiedParameterBindings {
		asset, exists := rq.tenant.ParameterAssets[declaration.ParameterID]
		value, present := input[asset.Code]
		if !exists {
			continue
		}
		p := (topicUnifiedParameter{ParameterID: declaration.ParameterID}).declaration(asset)
		if textUsesList(asset, declaration.Bindings) {
			p.Shape = "list"
		}
		hasDatasetDefault := false
		for _, field := range declaration.Bindings {
			if field.DatasetID == datasetID {
				p.Bindings = append(p.Bindings, unifiedSearchBinding("", field, cfg.DataScope.BusinessTimeZone))
				if field.Default != nil {
					hasDatasetDefault = true
				}
			}
		}
		if !present && len(asset.Default) == 0 && !hasDatasetDefault {
			continue
		}
		index := legacyIndex(asset.Code)
		if index < 0 {
			delete(legacy, asset.Code)
		} else if legacyDefinitions[index].Type == "date" && asset.Type == "date" {
			p.InputFormat = "YYYY-MM-DD"
		}
		if len(p.Bindings) == 0 {
			continue
		}
		if present {
			values[asset.Code] = value
			explicit[asset.Code] = true
		} else if hasDatasetDefault {
			// Record the first dataset-level default for appliedParams visibility.
			for _, b := range p.Bindings {
				if b.Default != nil {
					if resolved, err := normalizeTopicBindingDefault(p, b, "params."+asset.Code); err == nil && resolved != nil {
						datasetDefaults[asset.Code] = resolved
						break
					}
				}
			}
		}
		search.SearchParameters = append(search.SearchParameters, p)
	}
	// An asset referenced only by a request filter or a joined input is still a
	// caller parameter for this dataset. Reuse any field or legacy declaration.
	if dataset, found := datasetByID(cfg, datasetID); found {
		own := datasetAPIDefaults(dataset)
		for _, id := range dataset.APIParameterIDs() {
			asset, exists := rq.tenant.ParameterAssets[id]
			value, present := input[asset.Code]
			// A dataset default is more specific than the asset's own default, so
			// the asset default is left out and the dataset value resolves later.
			_, datasetDefault := own[id]
			if !exists || (!present && (len(asset.Default) == 0 || datasetDefault)) || slices.ContainsFunc(search.SearchParameters, func(p topicSearchParameter) bool {
				return p.ParameterID == id
			}) {
				continue
			}
			p := (topicUnifiedParameter{ParameterID: id}).declaration(asset)
			if index := legacyIndex(asset.Code); index < 0 {
				delete(legacy, asset.Code)
			} else if legacyDefinitions[index].Type == "date" && asset.Type == "date" {
				p.InputFormat = "YYYY-MM-DD"
			}
			if present {
				values[asset.Code] = value
				explicit[asset.Code] = true
			}
			search.SearchParameters = append(search.SearchParameters, p)
		}
	}
	// 已发布加工的形参归加工链消费。避免把这些参数交给单元的物理字段或遗漏必填值。
	flowValues := rq.tenant.flowParams(selected.DataScope.TableID, nil, input)
	for name := range flowValues {
		if legacyIndex(name) < 0 {
			delete(legacy, name)
		}
	}
	// 只由其他数据集声明的参数对当前数据集不适用，须在校验前去掉，否则会被当作未知参数而中断读取。
	// 单元内没有任何数据集声明的名称继续保留，由查询校验报错，便于发现写错的参数名。
	for name := range s.siblingParameters(rq, cfg, selected.DataScope.TableID) {
		if legacyIndex(name) < 0 {
			delete(legacy, name)
		}
	}
	if len(search.SearchParameters) == 0 {
		selected.APIParameterValues = flowValues
		return selected, legacy, nil, nil
	}
	if err := s.validateUnitParameterBindings(rq, cfg); err != nil {
		return selected, nil, nil, err
	}
	normalized, err := search.normalizeSearchWithPreviewDefaults(nil, nil, values, rq.tenant.ParameterAssets)
	if err != nil {
		return selected, nil, nil, err
	}
	for name, value := range normalized {
		if legacyIndex(name) >= 0 {
			legacy[name] = value
		}
	}
	selected, _, err = search.datasetSearchWithExplicit(selected, "", datasetID, normalized, explicit, nil, s.automaticParameters(rq, selected, rq.userDataGrants()))
	if len(flowValues) > 0 {
		if selected.APIParameterValues == nil {
			selected.APIParameterValues = map[string]any{}
		}
		maps.Copy(selected.APIParameterValues, flowValues)
	}
	if err == nil && len(datasetDefaults) > 0 {
		applied := maps.Clone(normalized)
		if applied == nil {
			applied = make(map[string]any, len(datasetDefaults))
		}
		for name, value := range datasetDefaults {
			if !explicit[name] {
				applied[name] = value
			}
		}
		normalized = applied
	}
	return selected, legacy, normalized, err
}
