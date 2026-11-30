package platform

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"rulehub/internal/engine"
)

func TestSparseTextValueMapFilters(t *testing.T) {
	field := engine.Field{ID: "label", Type: "string", Nullable: true}
	table := engine.Table{ID: "events", SortKeyFieldIDs: []string{"id"}, Fields: []engine.Field{{ID: "id", Type: "integer"}, field}}
	rows := []engine.RawRow{{"id": 1, "label": "A"}, {"id": 2, "label": "B"}, {"id": 3, "label": "C"}, {"id": 4, "label": nil}, {"id": 5, "label": ""}}
	for _, tc := range []struct {
		name, operator string
		values         []any
		pairs          []engine.ParameterValueMapping
		want           []int64
	}{
		{"unmapped preserves original", "eq", []any{"C"}, []engine.ParameterValueMapping{{From: "B", To: "A"}}, []int64{3}},
		{"alias and original coexist", "eq", []any{"B"}, []engine.ParameterValueMapping{{From: "B", To: "A"}}, []int64{1, 2}},
		{"overridden original does not match", "eq", []any{"A"}, []engine.ParameterValueMapping{{From: "B", To: "A"}}, nil},
		{"alias overrides empty string", "eq", []any{"blank"}, []engine.ParameterValueMapping{{From: "blank", To: ""}}, []int64{5}},
		{"empty source alias can be explicit", "eq", []any{""}, []engine.ParameterValueMapping{{From: "", To: "A"}}, []int64{1, 5}},
		{"empty map is valid", "eq", []any{"A"}, nil, []int64{1}},
		{"mixed list and unmapped null", "in", []any{"B", "C", nil}, []engine.ParameterValueMapping{{From: "B", To: "A"}}, []int64{1, 2, 3, 4}},
		{"mapped null matches its alias", "eq", []any{"missing"}, []engine.ParameterValueMapping{{From: "missing", To: nil}}, []int64{4}},
		{"mapped null is no longer a literal null match", "eq", []any{nil}, []engine.ParameterValueMapping{{From: "missing", To: nil}}, nil},
		{"list exclusion retains differently aliased null", "notIn", []any{"B", "C"}, []engine.ParameterValueMapping{{From: "B", To: "A"}, {From: "missing", To: nil}}, []int64{4, 5}},
		{"list exclusion keeps normal unmapped null semantics", "notIn", []any{"B", "C"}, []engine.ParameterValueMapping{{From: "B", To: "A"}}, []int64{5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binding := topicSearchBinding{FieldID: "label", ValueSource: "valueMap", Transform: "identity",
				Operator: tc.operator, ValueMap: tc.pairs, FallbackToRaw: true}
			if _, message := unitParameterShapeIssue(binding.unitBinding(), "string", "", field); message != "" {
				t.Fatal(message)
			}
			param := topicSearchParameter{ParameterID: "asset", Name: "value", Type: "string", Bindings: []topicSearchBinding{binding}}
			var value any = tc.values[0]
			if isSearchListOperator(tc.operator) {
				value = tc.values
			}
			condition, err := binding.searchCondition(param, value, "UTC")
			if err != nil {
				t.Fatal(err)
			}
			cfg := withSearchConditions(engine.Config{Name: "events", DataScope: engine.Scope{TableID: table.ID}}, []engine.Condition{condition})
			result, err := engine.Execute(context.Background(), cfg, table, rows, nil, engine.Options{IncludeSourceKeys: true})
			if err != nil {
				t.Fatal(err)
			}
			var ids []int64
			for _, row := range result.Rows {
				ids = append(ids, row.SourceKey[0].(int64))
			}
			if !slices.Equal(ids, tc.want) {
				t.Fatalf("got %v, want %v", ids, tc.want)
			}
		})
	}
}

func TestPrepareSceneConfigPreservesOriginalConfiguration(t *testing.T) {
	server := &Server{tables: map[string]engine.Table{"t": {ID: "t", Fields: []engine.Field{{ID: "txt", Type: "string"}}}}}
	tenant := &tenantState{ParameterAssets: map[string]parameterAsset{"p": {Type: "string"}}}
	raw := json.RawMessage(`{"name":"test","dataScope":{"tableId":"t","BusinessTimeZone":"Asia/Shanghai","fixedFilter":{"fieldId":"amount","operator":"eq","value":9007199254740993}},"unifiedParameterBindings":[{"parameterId":"p","bindings":[{"fieldId":"txt","operator":"eq","transform":"identity","valueMap":[{"from":"alias","to":"target"}]}]}]}`)
	prepared, err := server.prepareSceneConfig(tenant, raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		config   json.RawMessage
		prepared bool
		zone     string
	}{{raw, false, "Asia/Shanghai"}, {prepared, true, ""}} {
		cfg, err := engine.DecodeConfig(check.config)
		if err != nil {
			t.Fatal(err)
		}
		binding := cfg.UnifiedParameterBindings[0].Bindings[0]
		if binding.FallbackToRaw != check.prepared || binding.ValueMap[0].To != "target" {
			t.Fatalf("incorrect upgrade: %+v", binding)
		}
		if cfg.DataScope.BusinessTimeZone != check.zone || cfg.DataScope.TableID != "t" ||
			cfg.DataScope.FixedFilter == nil || cfg.DataScope.FixedFilter.Value != json.Number("9007199254740993") {
			t.Fatalf("incorrect data scope: %+v", cfg.DataScope)
		}
	}
}
