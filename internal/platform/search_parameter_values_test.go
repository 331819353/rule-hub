package platform

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"rulehub/internal/engine"
)

func TestShapedSearchParameterFilters(t *testing.T) {
	table := engine.Table{ID: "events", SortKeyFieldIDs: []string{"id"}, Fields: []engine.Field{
		{ID: "id", Type: "integer"}, {ID: "day", Type: "string"}, {ID: "at", Type: "timestamp"},
		{ID: "state", Type: "string", Nullable: true}, {ID: "done", Type: "boolean"},
	}}
	rows := []engine.RawRow{
		{"id": 1, "day": "2026-11-28", "at": "2026-11-28T15:59:59Z", "state": "East, Inc.", "done": true},
		{"id": 2, "day": "2026-11-29", "at": "2026-11-28T16:00:00Z", "state": "E", "done": false},
		{"id": 3, "day": "2026-11-30", "at": "2026-11-29T16:00:00Z", "state": nil, "done": true},
		{"id": 4, "day": "2026-12-01", "at": "2026-11-30T16:00:00Z", "state": "W", "done": false},
	}
	for _, tc := range []struct {
		name, kind, shape, inputFormat, field, operator, transform, raw string
		valueMap                                                        []engine.ParameterValueMapping
		want                                                            []int64
	}{
		{name: "quoted comma", kind: "string", shape: "list", field: "state", operator: "in", transform: "identity", raw: `"\"East, Inc.\", E"`, want: []int64{1, 2}},
		{name: "literal comma", kind: "string", field: "state", operator: "eq", transform: "identity", raw: `"East, Inc."`, want: []int64{1}},
		{name: "text association opts into a list", kind: "string", field: "state", operator: "in", transform: "identity", raw: `["East, Inc.","W"]`, want: []int64{1, 4}},
		{name: "text association opts into exclusion", kind: "string", field: "state", operator: "notIn", transform: "identity", raw: `"east,west"`,
			valueMap: []engine.ParameterValueMapping{{From: "east", To: "E"}, {From: "west", To: "W"}}, want: []int64{1}},
		{name: "null member", kind: "string", shape: "list", field: "state", operator: "in", transform: "identity", raw: `["E",null]`, want: []int64{2, 3}},
		{name: "exclude mapped values", kind: "string", shape: "list", field: "state", operator: "notIn", transform: "identity", raw: `["east","unknown"]`,
			valueMap: []engine.ParameterValueMapping{{From: "east", To: "E"}, {From: "east", To: "East, Inc."}, {From: "unknown", To: nil}}, want: []int64{4}},
		{name: "null scalar", kind: "string", field: "state", operator: "eq", transform: "identity", raw: `null`, want: []int64{3}},
		{name: "date text range", kind: "date", shape: "range", field: "day", operator: "between", transform: "YYYY-MM-DD", raw: `{"min":"20261129","max":"20261201","exclusiveMax":true}`, want: []int64{2, 3}},
		{name: "date timestamp list", kind: "date", shape: "list", field: "at", operator: "in", transform: "dayTimestamp", raw: `["20261129","20261201"]`, want: []int64{2, 4}},
		{name: "Unix millis", kind: "timestamp", inputFormat: "epochMilliseconds", field: "at", operator: "eq", transform: "identity", raw: `1795881600000`, want: []int64{2}},
		{name: "native timestamp range", kind: "timestamp", shape: "range", field: "at", operator: "between", transform: "identity", raw: `{"min":"2026-11-29T00:00:00+08:00","max":"2026-11-30T00:00:00+08:00","exclusiveMax":true}`, want: []int64{2}},
		{name: "boolean numeric", kind: "boolean", field: "done", operator: "eq", transform: "identity", raw: `1`, want: []int64{1, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := topicSearchParameter{ParameterID: "asset", Name: "value", Type: tc.kind, Shape: tc.shape, InputFormat: tc.inputFormat}
			b := topicSearchBinding{FieldID: tc.field, Operator: tc.operator, Transform: tc.transform, ValueSource: "raw", ValueMap: tc.valueMap}
			if len(tc.valueMap) > 0 {
				b.ValueSource = "valueMap"
			}
			p.Bindings = []topicSearchBinding{b}
			for _, field := range table.Fields {
				if field.ID == tc.field {
					if _, message := unitParameterShapeIssue(b.unitBinding(), p.Type, p.Shape, field); message != "" {
						t.Fatal(message)
					}
				}
			}
			input, err := configDecode[map[string]any](json.RawMessage(`{"value":` + tc.raw + `}`))
			if err != nil {
				t.Fatal(err)
			}
			normalized, err := (topicConfig{SearchParameters: []topicSearchParameter{p}}).normalizeSearch(nil, nil, input)
			if err != nil {
				t.Fatal(err)
			}
			condition, err := b.searchCondition(p, normalized[p.Name], "Asia/Shanghai")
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

func TestSharedTextParameterUsesAllSelectedValues(t *testing.T) {
	field := engine.Field{ID: "target", Type: "string"}
	binding := topicSearchBinding{FieldID: field.ID, Operator: "neq", Transform: "identity", ValueSource: "raw"}
	p := topicSearchParameter{ParameterID: "asset", Type: "string", Name: "labels", Bindings: []topicSearchBinding{
		binding, {FieldID: "another", Operator: "in", Transform: "identity", ValueSource: "raw"},
	}}
	value, err := p.normalizeInput(`"East, Inc.", WEST`, "params.labels")
	if err != nil {
		t.Fatal(err)
	}
	condition, err := binding.resolvedCondition(p, value, "UTC")
	if err != nil || len(condition.All) != 1 || condition.All[0].Operator != "notIn" {
		t.Fatalf("single-value comparison on shared text list gave %+v (%v)", condition, err)
	}
	if members := condition.All[0].Value.([]any); !slices.Equal(members, []any{"East, Inc.", "WEST"}) {
		t.Fatalf("unexpected list members %v", members)
	}
	if path, _ := unitParameterShapeIssue(p.Bindings[1].unitBinding(), "string", "", engine.Field{Type: "integer"}); path != "/operator" {
		t.Fatal("multi-select for a single-value text asset must target a text field")
	}
}

func TestInvalidShapedSearchParameters(t *testing.T) {
	for _, tc := range []struct{ shape, raw, field string }{
		{"list", `[]`, "params.value"}, {"list", `"1,,2"`, "params.value"}, {"list", `"1，，2"`, "params.value"}, {"list", `[1,"a"]`, "params.value[1]"},
		{"range", `{"min":20,"max":10}`, "params.value"}, {"range", `{"min":10,"exclusiveMax":true}`, "params.value"},
		{"range", `{"min":null}`, "params.value.min"}, {"range", `{"from":10}`, "params.value.from"},
	} {
		input, err := configDecode[map[string]any](json.RawMessage(`{"value":` + tc.raw + `}`))
		if err != nil {
			t.Fatal(err)
		}
		p := topicSearchParameter{ParameterID: "asset", Name: "value", Type: "integer", Shape: tc.shape}
		_, err = (topicConfig{SearchParameters: []topicSearchParameter{p}}).normalizeSearch(nil, nil, input)
		if err == nil || asProblem(err).Code != "INVALID_PARAMETERS" || asProblem(err).Field != tc.field {
			t.Errorf("%s %s: expected %s, got %v", tc.shape, tc.raw, tc.field, err)
		}
	}
}

func TestSearchListSupportsFullWidthCommas(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want []any
	}{
		{raw: "冰箱，洗衣机，空调", want: []any{"冰箱", "洗衣机", "空调"}},
		{raw: "冰箱, 洗衣机， 空调", want: []any{"冰箱", "洗衣机", "空调"}},
		{raw: `"华东，总仓"，华南`, want: []any{"华东，总仓", "华南"}},
	} {
		got, err := parseSearchList(tc.raw)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("parseSearchList(%q) = (%v, %v), want %v", tc.raw, got, err, tc.want)
		}
	}
}
