package platform

import (
	"encoding/json"
	"fmt"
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
		ParameterID: p.ParameterID, Name: asset.Code, Description: description,
		Type: asset.Type, Shape: asset.Shape, Required: p.Required, InputFormat: p.InputFormat,
	}
}

func unifiedSearchBinding(section string, field engine.UnifiedParameterFieldBinding, timezone string) topicSearchBinding {
	binding := topicSearchBinding{
		SectionCode: section, DatasetID: field.DatasetID, FieldID: field.FieldID, APIInput: field.APIInput,
		Operator: field.Operator, ValueSource: field.ValueSource, Transform: field.Transform, ValueMap: field.ValueMap, FallbackToRaw: field.FallbackToRaw,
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

func (topic *topicConfig) resolveUnifiedSearch(t *tenantState) error {
	if topic.AutomaticSearch != nil || (len(topic.UnifiedSearchParameters) == 0 && len(topic.SearchParameters) == 0) {
		return topic.resolveAutomaticSearch(t)
	}
	if len(topic.UnifiedSearchParameters) == 0 && !topic.hasResolvedUnifiedSearch() {
		return nil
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
	indexes := make(map[string]int, len(topic.UnifiedSearchParameters))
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
		indexes[selection.ParameterID] = len(parameters)
		parameters = append(parameters, selection.declaration(asset))
	}
	if len(indexes) != 0 {
		for _, section := range topic.Sections {
			unit := section.reference().snapshot(t)
			if unit == nil {
				return sectionError(badConfig("/config/sections", "统一参数引用的分析单元版本不可用"), section.Code, false)
			}
			cfg, err := engine.DecodeConfig(unit.Config)
			if err != nil {
				return sectionError(err, section.Code, false)
			}
			for _, declaration := range cfg.UnifiedParameterBindings {
				index, enabled := indexes[declaration.ParameterID]
				if !enabled {
					continue
				}
				parameter := &parameters[index]
				for _, field := range declaration.Bindings {
					parameter.Bindings = append(parameter.Bindings, unifiedSearchBinding(section.Code, field, cfg.DataScope.BusinessTimeZone))
				}
			}
		}
	}
	for index, selection := range topic.UnifiedSearchParameters {
		p := parameters[indexes[selection.ParameterID]]
		if len(p.Bindings) == 0 {
			return badConfig(fmt.Sprintf("/config/unifiedSearchParameters/%d/parameterId", index), "统一参数「"+p.Name+"」在当前主题的单元版本中没有适用数据集")
		}
	}
	topic.SearchParameters = parameters
	return nil
}

func (topic *topicConfig) resolveAutomaticSearch(t *tenantState) error {
	unitParameters, err := topicParameters(t, *topic)
	if err != nil {
		return err
	}
	parameters := []topicSearchParameter{}
	indexes := map[string]int{}
	for _, section := range topic.Sections {
		unit := section.reference().snapshot(t)
		cfg, err := engine.DecodeConfig(unit.Config)
		if err != nil {
			return sectionError(err, section.Code, false)
		}
		for _, declaration := range cfg.UnifiedParameterBindings {
			if len(declaration.Bindings) == 0 {
				continue
			}
			asset, ok := t.ParameterAssets[declaration.ParameterID]
			if !ok {
				return sectionError(badConfig("/config/sections", "分析单元引用的统一参数不可用"), section.Code, false)
			}
			index, found := indexes[declaration.ParameterID]
			if !found {
				index = len(parameters)
				indexes[declaration.ParameterID] = index
				parameters = append(parameters, (topicUnifiedParameter{ParameterID: declaration.ParameterID}).declaration(asset))
			}
			parameter := &parameters[index]
			for _, field := range declaration.Bindings {
				parameter.Bindings = append(parameter.Bindings, unifiedSearchBinding(section.Code, field, cfg.DataScope.BusinessTimeZone))
			}
		}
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
	return nil
}

func (topic topicConfig) hasResolvedUnifiedSearch() bool {
	return slices.ContainsFunc(topic.SearchParameters, func(p topicSearchParameter) bool { return p.ParameterID != "" })
}

func (topic *topicConfig) discardResolvedSearch() bool {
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

func topicDraftConfig(raw json.RawMessage) (json.RawMessage, error) {
	topic, err := configDecode[topicConfig](raw)
	if err != nil || !topic.discardResolvedSearch() {
		return raw, err
	}
	return json.Marshal(topic)
}

func (topic topicConfig) releaseConfig(t *tenantState, raw json.RawMessage) (json.RawMessage, error) {
	changed := len(topic.SearchParameters) == 0 || len(topic.UnifiedSearchParameters) != 0 || topic.hasResolvedUnifiedSearch()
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

func (topic topicConfig) validatePublishedUnifiedSearch(t *tenantState) error {
	if len(topic.UnifiedSearchParameters) == 0 && topic.AutomaticSearch == nil {
		return nil
	}
	current := topic
	if err := current.resolveUnifiedSearch(t); err != nil {
		return err
	}
	configured := make(map[string]topicSearchParameter, len(topic.SearchParameters))
	for _, p := range topic.SearchParameters {
		if p.ParameterID != "" {
			configured[p.ParameterID] = p
		}
	}
	for _, p := range current.SearchParameters {
		if p.ParameterID == "" {
			continue
		}
		before := configured[p.ParameterID]
		if p.Name == before.Name && p.Type == before.Type && p.Shape == before.Shape && p.Required == before.Required && p.wireFormat() == before.wireFormat() &&
			slices.Equal(sortedSearchBindingKeys(p.Bindings), sortedSearchBindingKeys(before.Bindings)) {
			continue
		}
		if topic.AutomaticSearch != nil {
			return badConfig("/config/sections", "统一参数「"+p.Name+"」的筛选映射已变化，请发布新的主题版本")
		}
		return badConfig("/config/unifiedSearchParameters", "统一参数「"+p.Name+"」的筛选映射已变化，请在主题中确认后发布新版本")
	}
	if topic.AutomaticSearch != nil && (len(configured) != len(current.SearchParameters) ||
		fingerprint(topic.AutomaticSearch.UnitParameters) != fingerprint(current.AutomaticSearch.UnitParameters)) {
		return badConfig("/config/sections", "分析单元的检索参数已变化，请发布新的主题版本")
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
