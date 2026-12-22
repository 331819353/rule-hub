package engine

import (
	"slices"
	"testing"
)

// TestSourceFilterFields 只收集直接作用于来源列的过滤，展示、分组、派生列及其他来源的条件均不计入。
func TestSourceFilterFields(t *testing.T) {
	fields := []RelColumn{{ID: "f1", Name: "上级", Type: "string"}, {ID: "f2", Name: "金额", Type: "decimal"}, {ID: "f3", Name: "城市", Type: "string"}}
	relation := &Relation{Version: 1, Dataset: "d1", Fields: fields, Steps: []RelStep{
		{Op: "isNull", Args: []string{"上级"}},
		{Op: "derive", Args: []string{"双倍", "金额 * 2"}},
		{Op: "where", Args: []string{"双倍 > 10"}},
	}}
	ms := []Measure{
		{Left: MeasureInput{Dataset: "d1", Op: "rows", Relation: relation}, Formula: "value"},
		{Left: MeasureInput{Dataset: "d2", Op: "sum", Field: "f2", By: []string{"f3"}, Where: []Predicate{{Field: "f1", Op: "eq", Value: "A"}}}, Formula: "value"},
	}
	for _, m := range ms {
		for _, in := range m.SourceInputs() {
			if got := SourceFilterFields(ms, in.ScanKey()); !slices.Equal(got, []string{"f1"}) {
				t.Fatalf("%s filter fields: %v", in.Dataset, got)
			}
		}
	}
	if got := SourceFilterFields(ms, "other"); len(got) != 0 {
		t.Fatalf("unrelated source: %v", got)
	}
}
