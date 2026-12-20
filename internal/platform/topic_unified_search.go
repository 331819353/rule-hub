package platform

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"rulehub/internal/engine"
)

type topicUnifiedParameter struct {
	ParameterID string `json:"parameterId"`
	Required    bool   `json:"required"`
	InputFormat string `json:"inputFormat,omitempty"`
}

// The topic release stores the parameter contract inferred from its unit releases.
type topicAutomaticSearch struct {
	UnitParameters []engine.Parameter `json:"unitParameters,omitempty"`
}

func (p topicUnifiedParameter) declaration(asset parameterAsset) topicSearchParameter {
	description := asset.Description
	if description == "" {
		description = asset.Name
	}
	return topicSearchParameter{
		ParameterID: p.ParameterID, Name: asset.Code, Label: asset.Name, Description: description,
		Type: asset.Type, Shape: asset.Shape, Required: p.Required, InputFormat: p.InputFormat,
	}
}

func unifiedSearchBinding(section string, field engine.UnifiedParameterFieldBinding, timezone string) topicSearchBinding {
	binding := topicSearchBinding{
		SectionCode: section, DatasetID: field.DatasetID, FieldID: field.FieldID, APIInput: field.APIInput,
		Operator: field.Operator, ValueSource: field.ValueSource, Transform: field.Transform, ValueMap: field.ValueMap, FallbackToRaw: field.FallbackToRaw,
		Default: field.Default,
	}
	if usesParameterBusinessTimeZone(field.Transform) {
		binding.TimeZone = timezone
	}
	return binding
}

func (b topicSearchBinding) effectiveTimeZone(sceneTimeZone string) string {
	// Older topic releases materialized an implicit UTC value without a scene setting.
	if b.TimeZone != "" && (b.TimeZone != "UTC" || sceneTimeZone != "") {
		return b.TimeZone
	}
	if sceneTimeZone != "" {
		return sceneTimeZone
	}
	return engine.DefaultTimestampTimeZone
}

type unitSearchBinding struct {
	parameterID string
	binding     topicSearchBinding
}

// unitSearchBindings enumerates caller-controlled positions in the published unit.
// Join and filter positions retain their order, including gaps occupied by fixed values.
func unitSearchBindings(section string, cfg engine.Config) []unitSearchBinding {
	var result []unitSearchBinding
	for _, parameter := range cfg.UnifiedParameterBindings {
		for _, field := range parameter.Bindings {
			result = append(result, unitSearchBinding{parameter.ParameterID, unifiedSearchBinding(section, field, cfg.DataScope.BusinessTimeZone)})
		}
	}
	for _, dataset := range cfg.Datasets {
		for _, input := range dataset.APIInputParams {
			for i, id := range input.ParameterIDs {
				result = append(result, unitSearchBinding{id, topicSearchBinding{
					SectionCode: section, DatasetID: dataset.DatasetID, APIInput: input.Input, JoinPosition: i + 1,
				}})
			}
		}
		for _, filter := range dataset.APIInputFilters {
			for i, value := range filter.Values {
				if value.ParameterID != "" {
					result = append(result, unitSearchBinding{value.ParameterID, topicSearchBinding{
						SectionCode: section, DatasetID: dataset.DatasetID, APIInput: filter.Input, FilterPosition: i + 1,
					}})
				}
			}
		}
	}
	return result
}

// bindUnitSearchParameters merges uses by asset ID across sections and datasets.
// Automatic topics discover every referenced asset; explicit topics keep their selection.
func (topic topicConfig) bindUnitSearchParameters(t *tenantState, parameters []topicSearchParameter, automatic bool) ([]topicSearchParameter, error) {
	indexes := make(map[string]int, len(parameters))
	for i, p := range parameters {
		if p.ParameterID != "" {
			indexes[p.ParameterID] = i
		}
	}
	for _, section := range topic.Sections {
		unit := section.reference().snapshot(t)
		if unit == nil {
			return nil, sectionError(badConfig("/config/sections", "统一参数引用的分析单元版本不可用"), section.Code, false)
		}
		cfg, err := engine.DecodeConfig(unit.Config)
		if err != nil {
			return nil, sectionError(err, section.Code, false)
		}
		for _, use := range unitSearchBindings(section.Code, cfg) {
			index, found := indexes[use.parameterID]
			if !found {
				if !automatic {
					continue
				}
				asset, ok := t.ParameterAssets[use.parameterID]
				if !ok {
					return nil, sectionError(badConfig("/config/sections", "分析单元引用的统一参数不可用"), section.Code, false)
				}
				index = len(parameters)
				indexes[use.parameterID] = index
				parameters = append(parameters, (topicUnifiedParameter{ParameterID: use.parameterID}).declaration(asset))
			}
			parameters[index].Bindings = append(parameters[index].Bindings, use.binding)
		}
		// 算子引用只影响执行时的值，不隐式创建额外的字段过滤或向其他 API 转发。
		var pack executionPackage
		if len(unit.RulePackage) > 0 && json.Unmarshal(unit.RulePackage, &pack) != nil {
			return nil, badConfig("/config/sections", "无法读取已发布算子契约")
		}
		for _, u := range t.sceneChainUses(cfg, pack.Measures) {
			ref := u.Param
			if ref.ID == "" {
				continue
			}
			asset, ok := t.ParameterAssets[ref.ID]
			if !ok || asset.Code != ref.Name || asset.Type != ref.Type || asset.Shape != ref.Shape && !(asset.Shape == "" && ref.Shape == "list" && asset.Type == "string") {
				return nil, badConfig("/config/sections", "算子引用的统一参数已变化，请重新编制")
			}
			index, found := indexes[ref.ID]
			if !found {
				if !automatic {
					if chainRequired(ref) {
						return nil, badConfig("/config/unifiedSearchParameters", "请公开算子必填的统一参数 "+ref.Name)
					}
					continue
				}
				index = len(parameters)
				indexes[ref.ID] = index
				parameters = append(parameters, (topicUnifiedParameter{ParameterID: ref.ID}).declaration(asset))
			}
			p := &parameters[index]
			if limits := parameterLimits(u.Method, u.Detail); limits != nil {
				if p.limits != nil {
					limits.Min = max(limits.Min, p.limits.Min)
					limits.Max = min(limits.Max, p.limits.Max)
				}
				p.limits = limits
			}
			if _, sealed := p.chainDefaults[section.Code]; !sealed && len(ref.AssetDefault) > 0 {
				p.setChainDefault(section.Code, ref.AssetDefault)
			}
			if chainRequired(ref) {
				p.Required = true
			}
			if p.inputShape() != ref.Shape {
				return nil, badConfig("/config/sections", "算子参数与主题检索形状不一致")
			}
			if !slices.ContainsFunc(p.Bindings, func(b topicSearchBinding) bool {
				return b.Chain && b.SectionCode == section.Code && b.DatasetID == u.Dataset
			}) {
				p.Bindings = append(p.Bindings, topicSearchBinding{SectionCode: section.Code, DatasetID: u.Dataset, Chain: true})
			}
		}
	}
	// 被算子引用的参数在未封存默认值的章节中取参数库当前的默认值。
	for i := range parameters {
		p := &parameters[i]
		if !slices.ContainsFunc(p.Bindings, func(b topicSearchBinding) bool { return b.Chain }) {
			continue
		}
		for _, b := range p.Bindings {
			if _, sealed := p.chainDefaults[b.SectionCode]; !sealed && len(t.ParameterAssets[p.ParameterID].Default) > 0 {
				p.setChainDefault(b.SectionCode, t.ParameterAssets[p.ParameterID].Default)
			}
		}
	}
	return parameters, nil
}

// setChainDefault 记录一个章节的默认值。参数可能由多次解析共享，因此写入副本。
func (p *topicSearchParameter) setChainDefault(section string, value json.RawMessage) {
	defaults := maps.Clone(p.chainDefaults)
	if defaults == nil {
		defaults = map[string]json.RawMessage{}
	}
	defaults[section] = value
	p.chainDefaults = defaults
}

func (topic *topicConfig) resolveUnifiedSearch(t *tenantState) error {
	if topic.AutomaticSearch != nil || (len(topic.UnifiedSearchParameters) == 0 && len(topic.SearchParameters) == 0) {
		return topic.resolveAutomaticSearch(t)
	}
	if len(topic.UnifiedSearchParameters) == 0 && !topic.hasResolvedUnifiedSearch() {
		_, err := topic.bindUnitSearchParameters(t, topic.SearchParameters, false)
		return err
	}
	// Regenerate bindings from the unit releases, including when a release is restored as a draft.
	parameters := make([]topicSearchParameter, 0, len(topic.SearchParameters)+len(topic.UnifiedSearchParameters))
	names := make(map[string]bool, cap(parameters))
	for _, parameter := range topic.SearchParameters {
		if parameter.ParameterID == "" {
			parameters = append(parameters, parameter)
			names[parameter.Name] = true
		}
	}
	manualCount := len(parameters)
	for index, selection := range topic.UnifiedSearchParameters {
		path := fmt.Sprintf("/config/unifiedSearchParameters/%d", index)
		asset, ok := t.ParameterAssets[selection.ParameterID]
		if !ok {
			return badConfig(path+"/parameterId", "请选择本租户中已定义的统一参数")
		}
		if names[asset.Code] {
			return badConfig(path+"/parameterId", "统一参数「"+asset.Code+"」与已有检索参数重复")
		}
		names[asset.Code] = true
		parameters = append(parameters, selection.declaration(asset))
	}
	parameters, err := topic.bindUnitSearchParameters(t, parameters, false)
	if err != nil {
		return err
	}
	for index, p := range parameters[manualCount:] {
		if len(p.Bindings) == 0 {
			return badConfig(fmt.Sprintf("/config/unifiedSearchParameters/%d/parameterId", index), "统一参数「"+p.Name+"」在当前主题的单元版本中没有适用数据集")
		}
	}
	topic.SearchParameters = parameters
	topic.DatasetInputsResolved = true
	return nil
}

func (topic *topicConfig) resolveAutomaticSearch(t *tenantState) error {
	unitParameters, err := topicParameters(t, *topic)
	if err != nil {
		return err
	}
	parameters, err := topic.bindUnitSearchParameters(t, nil, true)
	if err != nil {
		return err
	}
	for i := range parameters {
		p := &parameters[i]
		legacy := slices.IndexFunc(unitParameters, func(unit engine.Parameter) bool { return unit.Name == p.Name })
		if legacy < 0 {
			continue
		}
		if unitParameters[legacy].Type != p.Type || p.inputShape() != "" {
			return sectionError(badConfig("/config/sections", "统一参数「"+p.Name+"」与分析单元的同名参数声明冲突"), p.Bindings[0].SectionCode, false)
		}
		if p.Type == "date" {
			p.InputFormat = "YYYY-MM-DD"
		}
	}
	topic.SearchParameters = parameters
	topic.AutomaticSearch = &topicAutomaticSearch{UnitParameters: unitParameters}
	topic.DatasetInputsResolved = true
	return nil
}

func (topic topicConfig) hasResolvedUnifiedSearch() bool {
	return slices.ContainsFunc(topic.SearchParameters, func(p topicSearchParameter) bool { return p.ParameterID != "" })
}

func (topic *topicConfig) discardResolvedSearch() bool {
	topic.DatasetInputsResolved = false
	if topic.AutomaticSearch != nil {
		topic.AutomaticSearch = nil
		topic.SearchParameters = nil
		return true
	}
	if !topic.hasResolvedUnifiedSearch() {
		return false
	}
	topic.SearchParameters = slices.DeleteFunc(topic.SearchParameters, func(p topicSearchParameter) bool { return p.ParameterID != "" })
	return true
}

// discardReleaseFields 去掉服务端解析出的检索项和执行计划，使恢复和
// 比较草稿都以用户填写的单元配置为准。
func (topic *topicConfig) discardReleaseFields() bool {
	changed := topic.discardResolvedSearch() || topic.Compiled != nil
	topic.Compiled = nil
	return changed
}

func topicDraftConfig(raw json.RawMessage) (json.RawMessage, error) {
	topic, err := configDecode[topicConfig](raw)
	if err != nil || !topic.discardReleaseFields() {
		return raw, err
	}
	return json.Marshal(topic)
}

func (topic topicConfig) releaseConfig(t *tenantState, raw json.RawMessage) (json.RawMessage, error) {
	changed := len(topic.SearchParameters) == 0 || len(topic.UnifiedSearchParameters) != 0 || topic.hasResolvedUnifiedSearch()
	if topic.Outputs != nil && (topic.Outputs.Data || topic.Outputs.Rules || len(topic.Outputs.RuleSections) > 0) {
		outputs := *topic.Outputs
		outputs.Data = false
		outputs.Rules = false
		outputs.RuleSections = nil
		topic.Outputs = &outputs
		changed = true
	}
	for i := range topic.Sections {
		unit := &topic.Sections[i]
		if !unit.FollowCurrent && unit.Version == 0 {
			if err := unit.pinVersion(t); err != nil {
				return nil, err
			}
			changed = true
		}
	}
	if !changed {
		return raw, nil
	}
	if err := topic.resolveUnifiedSearch(t); err != nil {
		return nil, err
	}
	return json.Marshal(topic)
}

// publishedConfig 生成主题内部版本的配置：去掉上次解析结果后，按单元的最新版本重新解析检索参数。
func (topic topicConfig) publishedConfig(t *tenantState) (json.RawMessage, error) {
	topic.discardReleaseFields()
	raw, err := json.Marshal(topic)
	if err != nil {
		return nil, err
	}
	return topic.releaseConfig(t, raw)
}

// validatePublishedUnifiedSearch checks the published contract against its unit
// versions. Older releases omitted dataset inputs. Recover only those uses from
// the release's dependencies while retaining its published declarations and text.
func (topic *topicConfig) validatePublishedUnifiedSearch(t *tenantState) error {
	if len(topic.UnifiedSearchParameters) == 0 && topic.AutomaticSearch == nil {
		return nil
	}
	current := *topic
	if err := current.resolveUnifiedSearch(t); err != nil {
		return err
	}
	configured := make(map[string]topicSearchParameter, len(topic.SearchParameters))
	index := make(map[string]int)
	topic.SearchParameters = slices.Clone(topic.SearchParameters)
	for i, p := range topic.SearchParameters {
		if p.ParameterID != "" {
			index[p.ParameterID] = i
			configured[p.ParameterID] = p
		}
	}
	for i, p := range current.SearchParameters {
		if p.ParameterID == "" {
			continue
		}
		before, found := configured[p.ParameterID]
		bindings := p.Bindings
		if !topic.DatasetInputsResolved {
			bindings = slices.DeleteFunc(slices.Clone(bindings), topicSearchBinding.datasetInputMember)
			if !found && len(bindings) == 0 && topic.AutomaticSearch != nil {
				continue
			}
		}
		if found && p.Name == before.Name && p.Type == before.Type && p.Shape == before.Shape && p.Required == before.Required && p.wireFormat() == before.wireFormat() &&
			slices.Equal(sortedSearchBindingKeys(bindings), sortedSearchBindingKeys(before.Bindings)) {
			// 只采纳通过完整依赖核对的参数边界与默认值，忽略外部提交的同名元数据。
			before.limits, before.chainDefaults = p.limits, p.chainDefaults
			released := &topic.SearchParameters[index[p.ParameterID]]
			released.limits, released.chainDefaults = p.limits, p.chainDefaults
			if !topic.DatasetInputsResolved {
				// Older releases captured the description but not a separate business label.
				before.Bindings = p.Bindings
				if before.Label == "" {
					before.Label = p.Label
				}
				current.SearchParameters[i] = before
			}
			delete(configured, p.ParameterID)
			continue
		}
		if topic.AutomaticSearch != nil {
			return badConfig("/config/sections", "统一参数「"+p.Name+"」的筛选映射已变化，请发布新的主题版本")
		}
		return badConfig("/config/unifiedSearchParameters", "统一参数「"+p.Name+"」的筛选映射已变化，请在主题中确认后发布新版本")
	}
	if topic.AutomaticSearch != nil && (len(configured) != 0 ||
		fingerprint(topic.AutomaticSearch.UnitParameters) != fingerprint(current.AutomaticSearch.UnitParameters)) {
		return badConfig("/config/sections", "分析单元的检索参数已变化，请发布新的主题版本")
	}
	if !topic.DatasetInputsResolved {
		topic.SearchParameters = current.SearchParameters
		topic.DatasetInputsResolved = true
	}
	return nil
}

func validateTopicReleaseSearch(t *tenantState, raw json.RawMessage) error {
	topic, err := configDecode[topicConfig](raw)
	if err != nil {
		return err
	}
	return topic.validatePublishedUnifiedSearch(t)
}

func sortedSearchBindingKeys(bindings []topicSearchBinding) []string {
	keys := make([]string, 0, len(bindings))
	for _, binding := range bindings {
		// The order of distinct value pairs does not change the conversion.
		pairs := make([]string, 0, len(binding.ValueMap))
		for _, pair := range binding.ValueMap {
			pairs = append(pairs, fingerprint(pair))
		}
		slices.Sort(pairs)
		binding.ValueMap = nil
		// Both stored forms run the same filter when the transform and pairs match.
		binding.ValueSource = ""
		if binding.TimeZone == "" && usesParameterBusinessTimeZone(binding.Transform) {
			binding.TimeZone = "UTC" // Historical snapshots stored this token for an omitted setting.
		}
		keys = append(keys, fingerprint(binding)+fingerprint(pairs))
	}
	slices.Sort(keys)
	return keys
}
