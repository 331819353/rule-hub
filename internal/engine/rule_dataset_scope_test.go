package engine

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestRuleDatasetScopes(t *testing.T) {
	for _, test := range []struct {
		name string
		json string
		want []string
	}{
		{"all", `{}`, []string{"a", "b", "c", "d"}},
		{"legacy binding", `{"datasetId":"b"}`, []string{"b"}},
		{"multiple bindings", `{"datasetIds":["a","c"]}`, []string{"a", "c"}},
		{"multiple exclusions", `{"excludedDatasetIds":["a","c"]}`, []string{"b", "d"}},
		{"exclusion precedence", `{"datasetIds":["a","b","c"],"excludedDatasetIds":["b","d"]}`, []string{"a", "c"}},
		{"empty lists", `{"datasetIds":[],"excludedDatasetIds":[]}`, []string{"a", "b", "c", "d"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var rule AgentRule
			if err := json.Unmarshal([]byte(test.json), &rule); err != nil {
				t.Fatal(err)
			}
			ids := []string{"a", "b", "c", "d"}
			if issues := rule.DatasetIssues(ids, "/rule"); len(issues) > 0 {
				t.Fatalf("valid rule scope rejected: %v", issues)
			}
			got := slices.DeleteFunc(ids, func(id string) bool { return !rule.AppliesToDataset(id) })
			if !slices.Equal(got, test.want) {
				t.Fatalf("applicable datasets: got %v, want %v", got, test.want)
			}
		})
	}
	scope := RuleDatasetScope{DatasetIDs: []string{"a", "a"}, ExcludedDatasetIDs: []string{"removed"}}
	if got := scope.DatasetIssues([]string{"a"}, "/rule"); len(got) != 2 || got[0].Field != "/rule/datasetIds/1" || got[1].Field != "/rule/excludedDatasetIds/0" {
		t.Fatalf("missing scope validation: %v", got)
	}
	legacyRule := AgentRule{RuleID: "existing", RuleDatasetScope: RuleDatasetScope{DatasetID: "b"}}
	legacyJSON := `{"ruleId":"existing","name":"","type":"","datasetId":"b","weight":0,"enabled":false,"instruction":""}`
	if raw, err := json.Marshal(legacyRule); err != nil || string(raw) != legacyJSON {
		t.Fatalf("legacy serialization changed: %s %v", raw, err)
	}
}
