package platform

import (
	"slices"

	"rulehub/internal/engine"
)

// ruleFieldCandidate gives Pi the available spellings and the registered key
// metadata of one projected column. No source rows are needed for this lookup.
type ruleFieldCandidate struct {
	ID         string `json:"fieldId"`
	Field      string `json:"field"`
	Label      string `json:"label,omitempty"`
	SourceName string `json:"sourceName,omitempty"`
	Type       string `json:"type"`
	SortKey    bool   `json:"sortKey,omitempty"`
}

type ruleFieldCatalog struct {
	names  map[string]string
	fields map[string][]ruleFieldCandidate
}

// ruleOptimizationCatalog uses the publication input grants and the same scope
// ID as preview, including for older units which only have a dataScope.
func (s *Server) ruleOptimizationCatalog(rq *request, cfg engine.Config) (ruleFieldCatalog, error) {
	catalog := ruleFieldCatalog{names: map[string]string{}, fields: map[string][]ruleFieldCandidate{}}
	grants := rq.userDataGrants()
	for index, dataset := range sceneDatasets(cfg) {
		if dataset.TableID == "" {
			continue
		}
		binding, found := s.resolveTable(rq.tenant, dataset.TableID)
		access, granted := grants[dataset.TableID]
		if !found || binding.Disabled || !granted || access.Revoked {
			return catalog, denied()
		}
		selected, _ := cfg.ForDataset(dataset.DatasetID)
		columns, err := engine.ProjectColumns(selected, binding.Table, engine.Options{ReadableFieldIDs: ruleInputFields(access)})
		if err != nil {
			return catalog, err
		}
		scope := rulePreviewScope(cfg, dataset.DatasetID)
		catalog.names[scope] = effectDatasetName(dataset, binding.Table.Name, index)
		physical := map[string]string{}
		for _, field := range binding.Table.Fields {
			physical[field.ID] = field.ColumnName
		}
		fields := make([]ruleFieldCandidate, 0, len(columns))
		for _, col := range columns {
			f := ruleFieldCandidate{ID: col.FieldID, Field: col.Field, Type: col.Type, SortKey: slices.Contains(binding.Table.SortKeyFieldIDs, col.FieldID)}
			if col.Label != col.Field {
				f.Label = col.Label
			}
			if name := physical[col.FieldID]; name != col.Field && name != col.Label {
				f.SourceName = name
			}
			fields = append(fields, f)
		}
		catalog.fields[scope] = fields
	}
	return catalog, nil
}

// acceptsBindings verifies the model's references against the exact catalog
// sent with this request, before a candidate can be returned to the editor.
func (catalog ruleFieldCatalog) acceptsBindings(result engine.RuleOptimization) bool {
	for _, card := range result.LogicCards {
		for _, binding := range card.FieldBindings {
			fields, found := catalog.fields[binding.DatasetID]
			if found && binding.Aggregation == "rows" && binding.FieldID == "" {
				continue
			}
			if !slices.ContainsFunc(fields, func(f ruleFieldCandidate) bool {
				return f.ID == binding.FieldID && binding.AcceptsType(f.Type)
			}) {
				return false
			}
		}
	}
	return true
}
