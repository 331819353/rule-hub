package engine

import "testing"

// TestTextOrderingAndMultiKeywordContains 文本字段可比较大小（逐字比较），包含可填多个关键词：
// 包含任一即“包含”，“不包含”要求全部不出现；校验接受单个关键词或非空关键词列表。
func TestTextOrderingAndMultiKeywordContains(t *testing.T) {
	if !supportedOperator("string", "gte") || supportedOperator("boolean", "gt") {
		t.Fatal("text should support ordering, boolean should not")
	}
	if !matchOperator("string", "gte", "202510", "202509") || matchOperator("string", "lt", "202510", "202509") {
		t.Fatal("text ordering compares character by character")
	}
	words := []any{"华东", "华南"}
	if !matchOperator("string", "contains", "华南1市", words) || matchOperator("string", "contains", "华北", words) {
		t.Fatal("contains matches any keyword")
	}
	if !matchOperator("string", "notContains", "华北", words) || matchOperator("string", "notContains", "华东2市", words) {
		t.Fatal("notContains requires every keyword to be absent")
	}
	fields := map[string]Field{"city": {ID: "city", Type: "string"}}
	for _, ok := range []Condition{
		{FieldID: "city", Operator: "contains", Value: "华"},
		{FieldID: "city", Operator: "contains", Value: []any{"华东", "华南"}},
		{FieldID: "city", Operator: "gt", Value: "a"},
	} {
		if issues := conditionIssues(ok, fields, nil, "/c"); len(issues) > 0 {
			t.Fatalf("%+v rejected: %v", ok, issues)
		}
	}
	if issues := conditionIssues(Condition{FieldID: "city", Operator: "contains", Value: []any{}}, fields, nil, "/c"); len(issues) == 0 {
		t.Fatal("empty keyword list accepted")
	}
}
