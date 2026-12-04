package engine

import (
	"encoding/json"
	"slices"
	"testing"
)

// Project the same reference onto different physical fields, then reload a frozen
// snapshot to check that a later edit changes only the draft's actual query results.
func TestLocalParametersFollowTheSelectedUnitVersion(t *testing.T) {
	tables := FixtureTables()
	cfg := Config{Name: "地区分析", LocalParameters: []LocalParameter{
		{ID: "local_area", Name: "地区", Type: "string", Values: []any{"west"}},
		{ID: "local_test", Name: "测试记录", Type: "boolean", Values: []any{false}},
	}}
	regions := []string{"fld_region", "fld_daily_area"}
	testFields := []string{"fld_is_test", "fld_daily_is_test"}
	for i, table := range tables {
		cfg.Datasets = append(cfg.Datasets, Dataset{DatasetID: table.ID, SourceID: table.SourceID, TableID: table.ID,
			Filter: &Condition{All: []Condition{
				{Any: []Condition{{FieldID: regions[i], Operator: "in", LocalParameterID: "local_area"}}},
				{FieldID: testFields[i], Operator: "eq", LocalParameterID: "local_test"},
			}},
		})
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	frozen, err := DecodeConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	cfg.LocalParameters[0].Name, cfg.LocalParameters[0].Values = "业务地区", []any{"east"}
	opts := Options{OrganizationIDs: []string{"org_a"}}
	for i, table := range tables {
		for _, test := range []struct {
			unit Config
			area string
		}{{cfg, "east"}, {frozen, "west"}} {
			if issues := AgentConfigIssues(test.unit); len(issues) != 0 {
				t.Fatal(issues)
			}
			projected, _ := test.unit.ForDataset(table.ID)
			result := executeFixture(t, projected, table, nil, opts)
			alias := []string{"regionCode", "area"}[i]
			if len(result.Rows) == 0 || len(result.AppliedParams) != 0 {
				t.Fatalf("unexpected local filter result: %+v", result)
			}
			for _, row := range result.Rows {
				if row.Data[alias] != test.area {
					t.Fatalf("%s selected %v, want %s", table.ID, row.Data[alias], test.area)
				}
			}
			if _, err := CheckQuery(projected, table, map[string]any{"local_area": "other"}, opts); err == nil {
				t.Fatal("a local ID was accepted as a caller parameter")
			}
			if ref := test.unit.Datasets[i].Filter.All[0].Any[0]; ref.LocalParameterID != "local_area" || ref.Value != nil {
				t.Fatalf("projection overwrote the stored reference: %+v", ref)
			}
		}
	}
}

// Reject stale IDs, invalid shapes and same-wire-type mismatches instead of dropping the filter.
func TestLocalParameterValidation(t *testing.T) {
	const id = "p"
	valid := LocalParameter{ID: id, Name: "科目", Type: "string", Values: []any{"销售费用"}}
	for _, test := range []struct {
		name       string
		parameters []LocalParameter
		filter     Condition
		field      string
	}{
		{"duplicate ID", []LocalParameter{valid, valid}, Condition{}, "/config/localParameters/1/localParameterId"},
		{"duplicate name", []LocalParameter{valid, {ID: "other", Name: valid.Name, Type: "string", Values: valid.Values}}, Condition{}, "/config/localParameters/1/name"},
		{"missing value", []LocalParameter{{ID: id, Name: "year", Type: "integer"}}, Condition{}, "/config/localParameters/0/values"},
		{"invalid typed value", []LocalParameter{{ID: id, Name: "year", Type: "integer", Values: []any{"2026"}}}, Condition{}, "/config/localParameters/0/values/0"},
		{"unknown or deleted", nil, Condition{Operator: "eq", LocalParameterID: id}, "/config/dataScope/fixedFilter/localParameterId"},
		{"mixed operands", []LocalParameter{valid}, Condition{Operator: "eq", LocalParameterID: id, Value: "other"}, "/config/dataScope/fixedFilter/localParameterId"},
		{"null operator", []LocalParameter{valid}, Condition{Operator: "isNull", LocalParameterID: id}, "/config/dataScope/fixedFilter/localParameterId"},
		{"multi-value scalar", []LocalParameter{{ID: id, Name: "科目", Type: "string", Values: []any{"A", "B"}}}, Condition{Operator: "eq", LocalParameterID: id}, "/config/dataScope/fixedFilter/localParameterId"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := Config{LocalParameters: test.parameters, DataScope: Scope{FixedFilter: &test.filter}}
			if issues := cfg.LocalParameterIssues(); !slices.ContainsFunc(issues, func(i Issue) bool { return i.Field == test.field }) {
				t.Fatalf("expected %s in %+v", test.field, issues)
			}
		})
	}
	// Both decimal and text travel as strings. Validate the declared type even when
	// the literal itself would have passed the target field's validation.
	table := FixtureTables()[0]
	cfg := Config{Name: "类型校验", LocalParameters: []LocalParameter{{ID: id, Name: "金额", Type: "decimal", Values: []any{"1.23"}}},
		DataScope: Scope{TableID: table.ID, FixedFilter: &Condition{FieldID: "fld_region", Operator: "eq", LocalParameterID: id}}}
	projected, _ := cfg.ForDataset("")
	if issues := Validate(projected, table); len(issues) != 1 || issues[0].Field != "/config/dataScope/fixedFilter/localParameterId" {
		t.Fatalf("expected type mismatch at the reference, got %+v", issues)
	}
	if cfg.DataScope.FixedFilter.Value != nil {
		t.Fatal("legacy scope was modified in place")
	}
}
