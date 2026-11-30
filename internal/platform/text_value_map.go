package platform

import (
	"encoding/json"

	"rulehub/internal/engine"
)

// New drafts and releases use sparse text overrides. Read paths for published versions keep their saved behavior.
func (s *Server) withTextValueMapFallback(t *tenantState, raw json.RawMessage) (json.RawMessage, error) {
	cfg, err := engine.DecodeConfig(raw)
	if err != nil {
		return nil, err
	}
	datasets := sceneDatasets(cfg)
	var document map[string]json.RawMessage
	var parameters []map[string]json.RawMessage
	for i, parameter := range cfg.UnifiedParameterBindings {
		var bindings []map[string]json.RawMessage
		for j, binding := range parameter.Bindings {
			if binding.FallbackToRaw || !binding.UsesValueMap() || !s.permitsTextValueMap(t, datasets, t.ParameterAssets[parameter.ParameterID], binding) {
				continue
			}
			if document == nil {
				if err := json.Unmarshal(raw, &document); err != nil {
					return nil, err
				}
				if err := json.Unmarshal(document["unifiedParameterBindings"], &parameters); err != nil {
					return nil, err
				}
			}
			if bindings == nil {
				if err := json.Unmarshal(parameters[i]["bindings"], &bindings); err != nil {
					return nil, err
				}
			}
			bindings[j]["valueSource"] = json.RawMessage(`"valueMap"`)
			bindings[j]["fallbackToRaw"] = json.RawMessage(`true`)
		}
		if bindings != nil {
			parameters[i]["bindings"], err = json.Marshal(bindings)
			if err != nil {
				return nil, err
			}
		}
	}
	if document == nil {
		return raw, nil
	}
	document["unifiedParameterBindings"], err = json.Marshal(parameters)
	if err != nil {
		return nil, err
	}
	return json.Marshal(document)
}

func sparseTextMapCondition(binding topicSearchBinding, inputs []any) engine.Condition {
	wanted := make(map[any]bool, len(inputs))
	for _, input := range inputs {
		wanted[input] = true
	}
	overridden := make(map[any]bool, len(binding.ValueMap))
	matched := make(map[any]bool, len(inputs))
	var values []any
	include := func(value any) {
		if !matched[value] {
			matched[value] = true
			if value != nil {
				values = append(values, value)
			}
		}
	}
	for _, pair := range binding.ValueMap {
		overridden[pair.To] = true
		if wanted[pair.From] {
			include(pair.To)
		}
	}
	for _, input := range inputs {
		if !overridden[input] {
			include(input)
		}
	}

	isNull := engine.Condition{FieldID: binding.FieldID, Operator: "isNull"}
	isNotNull := engine.Condition{FieldID: binding.FieldID, Operator: "isNotNull"}
	if binding.Operator == "neq" || binding.Operator == "notIn" {
		condition := isNotNull
		if len(values) != 0 {
			condition = engine.Condition{FieldID: binding.FieldID, Operator: "notIn", Value: values}
		}
		// An aliased NULL compares as its configured text. An unmapped NULL keeps normal SQL semantics.
		if overridden[nil] && !matched[nil] {
			return engine.Condition{Any: []engine.Condition{condition, isNull}}
		}
		return condition
	}
	if len(values) == 0 {
		if matched[nil] {
			return isNull
		}
		return engine.Condition{All: []engine.Condition{isNull, isNotNull}}
	}
	condition := engine.Condition{FieldID: binding.FieldID, Operator: "in", Value: values}
	if matched[nil] {
		return engine.Condition{Any: []engine.Condition{condition, isNull}}
	}
	return condition
}
