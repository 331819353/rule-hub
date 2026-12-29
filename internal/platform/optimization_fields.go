package platform

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// ruleFieldCandidate describes one projected column's spellings and sort-key metadata.
type ruleFieldCandidate struct {
	ID         string `json:"fieldId"`
	Field      string `json:"field"`
	Label      string `json:"label,omitempty"`
	SourceName string `json:"sourceName,omitempty"`
	Type       string `json:"type"`
	SortKey    bool   `json:"sortKey,omitempty"`
}

// datasetFieldCandidates describes only the authorized projection of one dataset.
func datasetFieldCandidates(table engine.Table, columns []engine.Column) []ruleFieldCandidate {
	physical := map[string]string{}
	for _, field := range table.Fields {
		physical[field.ID] = field.ColumnName
	}
	fields := make([]ruleFieldCandidate, 0, len(columns))
	for _, col := range columns {
		f := ruleFieldCandidate{ID: col.FieldID, Field: col.Field, Type: col.Type, SortKey: slices.Contains(table.SortKeyFieldIDs, col.FieldID)}
		if col.Label != col.Field {
			f.Label = col.Label
		}
		if name := physical[col.FieldID]; name != col.Field && name != col.Label {
			f.SourceName = name
		}
		fields = append(fields, f)
	}
	return fields
}

// ruleInputFields computes the intersection of usable and readable field grants.
// A nil grant is unrestricted, while an explicit empty list grants no fields.
func ruleInputFields(access grant) []string {
	if access.Usable == nil {
		return access.Readable
	}
	if access.Readable == nil {
		return access.Usable
	}
	fields := make([]string, 0, len(access.Readable))
	for _, id := range access.Readable {
		if slices.Contains(access.Usable, id) {
			fields = append(fields, id)
		}
	}
	return fields
}

// Bounds that keep the polish input small. Polishing only needs the vocabulary
// of each dataset, never its rows.
const (
	maxOptimizationFields     = 200
	maxOptimizationEnumValues = 30
)

// optimizationField is one registered column as the rule writer sees it:
// business name, original name, type and registered enumeration. It carries
// no field id, because polishing never binds fields; bind-data-rules does.
type optimizationField struct {
	Unit       string `json:"unit,omitempty"`
	Field      string `json:"field"`
	Label      string `json:"label,omitempty"`
	SourceName string `json:"sourceName,omitempty"`
	Type       string `json:"type"`
	Enum       []any  `json:"enum,omitempty"`
	// SampleValues are values an interface field showed when it was
	// registered. Unlike Enum they are not exhaustive.
	SampleValues []string `json:"sampleValues,omitempty"`
	// SamplesPartial 表示取值只来自部分数据，可能还有未列出的取值。
	SamplesPartial bool `json:"samplesPartial,omitempty"`
	SortKey        bool `json:"sortKey,omitempty"`
}

// optimizationAPIInput is one request input an interface dataset always sends.
// A rule condition it already satisfies need not be repeated as a row filter.
type optimizationAPIInput struct {
	Input      string   `json:"input"`
	Fixed      []string `json:"fixed,omitempty"`
	Parameters []string `json:"parameters,omitempty"`
}

// optimizationDataset is the read-only field dictionary of one dataset.
// Unavailable explains, in business language, why no fields are listed; the
// writer then polishes that dataset's rules from their text alone.
type optimizationDataset struct {
	Name        string                 `json:"name"`
	Kind        string                 `json:"kind"`
	Fields      []optimizationField    `json:"fields,omitempty"`
	APIInputs   []optimizationAPIInput `json:"apiInputs,omitempty"`
	Unavailable string                 `json:"unavailable,omitempty"`
	// DataNotes 是上次预览用实际数据证实的情况，例如某个条件一行也不符合、字段的实际取值，见 polish_evidence.go。
	DataNotes []string `json:"dataNotes,omitempty"`
}

// optimizationDatasetFields builds the field dictionary of every dataset of the
// rule configuration from registered metadata only. It never queries a source
// or calls an interface, and it lists only the fields the editor may read and
// use. A dataset whose metadata cannot be resolved is marked unavailable
// instead of failing the polish.
func (s *Server) optimizationDatasetFields(rq *request, cfg engine.Config) map[string]optimizationDataset {
	grants := rq.userDataGrants()
	out := map[string]optimizationDataset{}
	for i, ds := range sceneDatasets(cfg) {
		scope := rulePreviewScope(cfg, ds.DatasetID)
		selected, ok := cfg.ForDataset(ds.DatasetID)
		if !ok {
			selected = cfg
		}
		binding, found := s.resolveTable(rq.tenant, selected.DataScope.TableID)
		entry := optimizationDataset{Name: effectDatasetName(ds, binding.Table.Name, i), Kind: "table"}
		if found && binding.Registration != nil && binding.Registration.API != nil {
			entry.Kind = "api"
			entry.APIInputs = optimizationAPIInputs(rq, cfg, ds)
		}
		access, granted := grants[binding.Table.ID]
		switch {
		case !found || binding.Disabled:
			entry.Unavailable = "数据源未登记或已停用，暂不核对字段"
		case !granted || access.Revoked:
			entry.Unavailable = "当前账号没有该数据集的字段权限，暂不核对字段"
		default:
			columns, err := engine.ProjectColumns(selected, binding.Table, engine.Options{ReadableFieldIDs: ruleInputFields(access)})
			if err != nil {
				entry.Unavailable = "字段登记与分析单元配置不一致，请先在分析单元中核对数据集"
				break
			}
			var samples map[string][]string
			// 旧接口登记的样本取自整个响应。组织隔离时不能把这些值传给规则润色。
			if binding.Registration != nil && binding.Table.OrganizationFieldID == "" {
				samples = binding.Registration.SampleValues
			}
			entry.Fields = optimizationFields(binding.Table, assetColumns(columns, binding.Asset), samples)
			if len(entry.Fields) == 0 {
				entry.Unavailable = "该数据集没有可用于规则的授权字段"
			}
		}
		out[scope] = entry
	}
	return out
}

// optimizationFields maps the authorized projection to dictionary entries and
// attaches the registered enumeration of each source column, or, when it has
// none, the sample values recorded when the interface was discovered.
func optimizationFields(table engine.Table, columns []engine.Column, samples map[string][]string) []optimizationField {
	registered := map[string]engine.Field{}
	for _, field := range table.Fields {
		registered[field.ID] = field
	}
	fields := make([]optimizationField, 0, min(len(columns), maxOptimizationFields))
	for _, candidate := range datasetFieldCandidates(table, columns) {
		if len(fields) == maxOptimizationFields {
			break
		}
		field := optimizationField{Unit: fieldUnit(columns, candidate.Field), Field: candidate.Field, Label: candidate.Label, SourceName: candidate.SourceName, Type: candidate.Type, SortKey: candidate.SortKey}
		if enum := registered[candidate.ID].Enum; len(enum) > 0 {
			field.Enum = slices.Clone(enum[:min(len(enum), maxOptimizationEnumValues)])
		} else if values := samples[candidate.ID]; len(values) > 0 {
			field.SampleValues = slices.Clone(values[:min(len(values), maxOptimizationEnumValues)])
		}
		fields = append(fields, field)
	}
	return fields
}

// optimizationAPIInputs lists the fixed values and library parameter names an
// interface dataset sends with every request. Library and unit-local
// parameter ids are resolved to business names; an unknown id is kept as a
// generic placeholder.
func optimizationAPIInputs(rq *request, cfg engine.Config, ds engine.Dataset) []optimizationAPIInput {
	paramName := func(id string) string {
		if asset, ok := rq.tenant.ParameterAssets[id]; ok && strings.TrimSpace(asset.Name) != "" {
			return asset.Name
		}
		return fmt.Sprintf("参数 %s", id)
	}
	byInput := map[string]*optimizationAPIInput{}
	var order []string
	get := func(name string) *optimizationAPIInput {
		if byInput[name] == nil {
			byInput[name] = &optimizationAPIInput{Input: name}
			order = append(order, name)
		}
		return byInput[name]
	}
	for _, filter := range ds.APIInputFilters {
		input := get(filter.Input)
		for _, value := range filter.Values {
			switch {
			case value.Fixed != "":
				input.Fixed = append(input.Fixed, value.Fixed)
			case value.ParameterID != "":
				input.Parameters = append(input.Parameters, paramName(value.ParameterID))
			case value.LocalParameterID != "":
				name := "单元参数 " + value.LocalParameterID
				for _, local := range cfg.LocalParameters {
					if local.ID == value.LocalParameterID && strings.TrimSpace(local.Name) != "" {
						name = local.Name
					}
				}
				input.Parameters = append(input.Parameters, name)
			}
		}
	}
	for _, param := range ds.APIInputParams {
		input := get(param.Input)
		for _, id := range param.ParameterIDs {
			input.Parameters = append(input.Parameters, paramName(id))
		}
	}
	out := make([]optimizationAPIInput, 0, len(order))
	for _, name := range order {
		out = append(out, *byInput[name])
	}
	return out
}

// enrichOptimizationDatasetSamples attaches distinct column values from
// database tables during rule polishing when no registered enum or discovery
// sample exists, so conditions are written with values the field really takes
// (工程渠道, not 工程). Values read from a truncated table are marked partial. optimizationDatasetFields stays
// metadata-only for version-conflict equality checks.
func (s *Server) enrichOptimizationDatasetSamples(rq *request, cfg engine.Config, base map[string]optimizationDataset) map[string]optimizationDataset {
	if s == nil || s.store.db == nil || rq == nil || rq.tenant == nil {
		return base
	}
	grants := rq.userDataGrants()
	out := make(map[string]optimizationDataset, len(base))
	for k, v := range base {
		cloned := v
		cloned.Fields = slices.Clone(v.Fields)
		out[k] = cloned
	}
	const sampleRowLimit = 5000
	for _, ds := range sceneDatasets(cfg) {
		scope := rulePreviewScope(cfg, ds.DatasetID)
		entry, ok := out[scope]
		if !ok || entry.Kind != "table" || entry.Unavailable != "" {
			continue
		}
		needsSample := false
		for _, f := range entry.Fields {
			if isLowCardinalityCandidateType(f.Type) && len(f.Enum) == 0 && len(f.SampleValues) == 0 {
				needsSample = true
				break
			}
		}
		if !needsSample {
			continue
		}
		// 一个单元可有多个数据集，须先选定本数据集的表与字段，否则查询以「未登记结果表」失败，规则智能体只能猜测取值。
		selected, ok := cfg.ForDataset(ds.DatasetID)
		if !ok {
			selected = cfg
		}
		res, err := s.executeDatasetQuery(rq, selected, ds.DatasetID, grants, nil, engine.Options{Limit: sampleRowLimit, ScanLimit: sampleRowLimit}, true)
		if err != nil || len(res.Rows) == 0 {
			// 没有实际取值时规则仍可润色，但条件只能凭文字猜测，留下日志便于定位。
			slog.WarnContext(rq.r.Context(), "field samples unavailable", "dataset", entry.Name, "rows", len(res.Rows), "error", err)
			continue
		}
		for fi := range entry.Fields {
			f := &entry.Fields[fi]
			if !isLowCardinalityCandidateType(f.Type) || len(f.Enum) > 0 || len(f.SampleValues) > 0 {
				continue
			}
			seen := map[string]bool{}
			var vals []string
			tooMany := false
			for _, row := range res.Rows {
				v, exists := row.Data[f.Field]
				if !exists || v == nil {
					continue
				}
				txt := strings.TrimSpace(cellText(v))
				if txt == "" || seen[txt] {
					continue
				}
				seen[txt] = true
				vals = append(vals, txt)
				if len(vals) > maxOptimizationEnumValues {
					tooMany = true
					break
				}
			}
			if !tooMany && len(vals) > 0 {
				slices.Sort(vals)
				f.SampleValues, f.SamplesPartial = vals, res.Truncated || res.ScanLimited
			}
		}
		out[scope] = entry
	}
	return out
}

func isLowCardinalityCandidateType(typ string) bool {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "string", "boolean", "date", "timestamp":
		return true
	}
	return false
}
