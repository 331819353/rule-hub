package engine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestNegatedFiltersKeepNullSemantics(t *testing.T) {
	table := Table{ID: "sales", SortKeyFieldIDs: []string{"id"}, Fields: []Field{
		{ID: "id", Alias: "id", Type: "string"},
		{ID: "actual", Alias: "actual", Type: "integer", Nullable: true},
		{ID: "plan", Alias: "plan", Type: "integer", Nullable: true},
		{ID: "tags", Alias: "tags", Type: "stringList", Nullable: true},
	}}
	rows := []RawRow{
		{"id": "a", "actual": 11, "plan": 11, "tags": nil},
		{"id": "b", "actual": 12, "plan": 11, "tags": []string{}},
		{"id": "c", "actual": 13, "plan": nil, "tags": []string{"critical"}},
		{"id": "d", "actual": nil, "plan": 11, "tags": nil},
		{"id": "e", "actual": nil, "plan": nil, "tags": []string{"critical"}},
	}
	for _, tc := range []struct {
		name   string
		filter string
		want   []string
	}{
		{"integer not equal", `{"fieldId":"actual","operator":"neq","valueSource":"fixedValue","value":11}`, []string{"b", "c"}},
		{"right-hand field", `{"fieldId":"actual","operator":"neq","rightFieldId":"plan"}`, []string{"b"}},
		{"not in", `{"fieldId":"actual","operator":"notIn","valueSource":"fieldValue","value":[11,13]}`, []string{"b"}},
		{"list not null", `{"fieldId":"tags","operator":"isNotNull"}`, []string{"b", "c", "e"}},
		{"nested all and any", `{"all":[{"fieldId":"tags","operator":"isNotNull"},{"any":[{"fieldId":"actual","operator":"isNull"},{"fieldId":"actual","operator":"notIn","value":[11,13]}]}]}`, []string{"b", "e"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := DecodeConfig(json.RawMessage(`{"name":"销售计划","datasets":[{"datasetId":"sales","sourceId":"src_sales","tableId":"sales","filter":` + tc.filter + `}]}`))
			if err != nil {
				t.Fatal(err)
			}
			cfg, ok := cfg.ForDataset("sales")
			if !ok {
				t.Fatal("failed to select the dataset")
			}
			result, err := Execute(context.Background(), cfg, table, rows, nil, Options{ReadableFieldIDs: []string{"id"}})
			if err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(result.Rows))
			for _, row := range result.Rows {
				got = append(got, row.Data["id"].(string))
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got matching IDs %v, want %v", got, tc.want)
			}
			if tc.name == "right-hand field" {
				_, err := CheckQuery(cfg, table, nil, Options{UsableFieldIDs: []string{"actual"}})
				var denied *Error
				if !errors.As(err, &denied) || denied.Code != "FORBIDDEN" {
					t.Fatalf("missing right-hand field permission returned %v", err)
				}
			}
		})
	}
}

func TestFilterValueSourceValidation(t *testing.T) {
	fields := map[string]Field{"actual": {Type: "integer"}, "plan": {Type: "integer"}, "tags": {Type: "stringList"}}
	bindings := map[string]ParameterBinding{"limit": {FieldID: "actual"}}
	for _, tc := range []struct {
		name      string
		condition Condition
		wantPath  string
	}{
		{"unknown source", Condition{FieldID: "actual", Operator: "neq", Value: 11, ValueSource: "field"}, "/filter/valueSource"},
		{"without literal", Condition{FieldID: "actual", Operator: "neq", ValueSource: "fixedValue"}, "/filter/valueSource"},
		{"null operator", Condition{FieldID: "actual", Operator: "isNotNull", ValueSource: "fixedValue"}, "/filter/valueSource"},
		{"right field", Condition{FieldID: "actual", Operator: "neq", RightFieldID: "plan", ValueSource: "fieldValue"}, "/filter/valueSource"},
		{"parameter", Condition{FieldID: "actual", Operator: "neq", Parameter: "limit", ValueSource: "fixedValue"}, "/filter/valueSource"},
		{"group", Condition{Any: []Condition{{FieldID: "actual", Operator: "isNull"}}, ValueSource: "fieldValue"}, "/filter"},
		{"empty list", Condition{FieldID: "actual", Operator: "notIn", Value: []any{}, ValueSource: "fieldValue"}, "/filter/value"},
		{"null list item", Condition{FieldID: "actual", Operator: "notIn", Value: []any{11, nil}}, "/filter/value"},
		{"list comparison", Condition{FieldID: "tags", Operator: "neq", Value: []string{}}, "/filter/operator"},
		{"null comparison parameter", Condition{FieldID: "actual", Operator: "isNotNull", Parameter: "limit"}, "/filter/parameter"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues := conditionIssues(tc.condition, fields, bindings, "/filter")
			if len(issues) != 1 || issues[0].Field != tc.wantPath {
				t.Fatalf("got validation issues: %+v, want %s", issues, tc.wantPath)
			}
		})
	}
}
