package platform

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"rulehub/internal/engine"
)

func TestAutomaticDateFormats(t *testing.T) {
	input, ok := automaticInputDay("20261203", "")
	if !ok {
		t.Fatal("compact year-first input was rejected")
	}
	for _, tc := range []struct {
		name      string
		samples   []any
		formatted string
	}{
		{"ISO", []any{"2026-01-02", "2026-11-28"}, "2026-12-03"},
		{"day first", []any{"02/01/2026", "28/11/2026"}, "03/12/2026"},
		{"month first", []any{"01.02.2026", "11.28.2026"}, "12.03.2026"},
		{"compact year first", []any{"20260102", "20261128"}, "20261203"},
		{"compact day first", []any{"02012026", "28112026"}, "03122026"},
		{"Chinese", []any{"2026年1月2日", "2026年11月28日"}, "2026年12月3日"},
		{"English uppercase abbreviated", []any{"02 JAN 2026", "28 NOV 2026"}, "03 DEC 2026"},
		{"English long month", []any{"January 2, 2026", "November 28, 2026"}, "December 3, 2026"},
		{"short year", []any{"26_01_02", "38_11_28"}, "26_12_03"},
		{"ISO ordinal date", []any{"2026-002", "2026-332"}, "2026-337"},
		{"local date time text", []any{"2026-11-28 01:02:03", "2026-11-29 12:00:00"}, "2026-12-03 00:00:00"},
		{"RFC 3339 text", []any{"2026-11-28T01:02:03+08:00", "2026-11-29T12:00:00Z"}, "2026-12-03T00:00:00Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			format := inferAutomaticDateFormat(tc.samples)
			if format.problem != "" || format.render(input) != tc.formatted {
				t.Fatalf("format %+v rendered %q, want %q", format, format.render(input), tc.formatted)
			}
		})
	}
	for _, samples := range [][]any{{"01/02/2026", "03/04/2026"}, {"2026-01-02", "2026/11/28"}} {
		if format := inferAutomaticDateFormat(samples); format.problem == "" || format.layout != "" {
			t.Fatalf("ambiguous or mixed formats accepted: %+v", format)
		}
	}
	if format := inferAutomaticDateFormat([]any{"20260102", "East"}); format.layout != "" || format.problem != "" {
		t.Fatalf("ordinary text should not be interpreted as dates: %+v", format)
	}
	if _, valid := automaticInputDay("20260229", time.DateOnly); valid {
		t.Fatal("invalid leap day accepted")
	}
}

func TestNewValueMapsRequireTextParametersAndFields(t *testing.T) {
	fields := []engine.Field{{ID: "text", Type: "string"}, {ID: "day", Type: "date"}, {ID: "number", Type: "integer"}, {ID: "flag", Type: "boolean"}}
	server := &Server{tables: map[string]engine.Table{"t": {ID: "t", Fields: fields}}}
	tenant := &tenantState{ParameterAssets: map[string]parameterAsset{"p": {Type: "string"}}}
	mapConfig := func(field string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"name":"test","dataScope":{"tableId":"t"},"unifiedParameterBindings":[{"parameterId":"p","bindings":[{"fieldId":%q,"operator":"eq","valueSource":"valueMap","transform":"identity","valueMap":[{"from":"a","to":"b"}]}]}]}`, field))
	}
	if err := server.validateNewValueSources(tenant, mapConfig("text"), nil); err != nil {
		t.Fatalf("text parameter to text field should allow mapping: %v", err)
	}
	for _, field := range fields[1:] {
		legacy := mapConfig(field.ID)
		if err := server.validateNewValueSources(tenant, legacy, nil); err == nil {
			t.Fatalf("new mappings for %s must be rejected", field.Type)
		}
		if err := server.validateNewValueSources(tenant, legacy, legacy); err != nil {
			t.Fatalf("unchanged historical value mappings must be retained: %v", err)
		}
		tenant.ParameterAssets["p"] = parameterAsset{Type: field.Type}
		if err := server.validateNewValueSources(tenant, mapConfig("text"), nil); err == nil {
			t.Fatalf("new mappings from %s parameters must be rejected", field.Type)
		}
		tenant.ParameterAssets["p"] = parameterAsset{Type: "string"}
	}
}

func TestAutomaticBooleanConversion(t *testing.T) {
	for _, tc := range []struct {
		paramType, fieldType string
		input, want          any
	}{
		{"string", "boolean", "true", true},
		{"string", "boolean", "0", false},
		{"integer", "boolean", int64(1), true},
		{"integer", "boolean", int64(2), nil},
		{"decimal", "boolean", "0", false},
		{"decimal", "boolean", "0.5", nil},
		{"boolean", "integer", true, int64(1)},
		{"boolean", "decimal", false, "0"},
	} {
		param := topicSearchParameter{Type: tc.paramType}
		binding := topicSearchBinding{FieldID: "field", Operator: "eq", Transform: "auto", autoFieldType: tc.fieldType}
		condition, err := binding.automaticCondition(param, tc.input, "UTC")
		if tc.want == nil && err == nil || tc.want != nil && (err != nil || condition.Value != tc.want) {
			t.Errorf("%s to %s with %v gave %v (%v), want %v", tc.paramType, tc.fieldType, tc.input, condition.Value, err, tc.want)
		}
	}
}
