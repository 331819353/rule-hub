package platform

import (
	"slices"
	"testing"

	"rulehub/internal/engine"
)

func TestPublicRuleScopeUsesEffectiveDatasets(t *testing.T) {
	datasets := []string{"a", "b", "private"}
	visible := map[string]bool{"a": true, "b": true}
	excludingPrivate := engine.RuleDatasetScope{ExcludedDatasetIDs: []string{"private", "b"}}
	out, allowed := publicRuleDatasetScope(excludingPrivate, datasets, "a", visible)
	if !allowed || !slices.Equal(out.ExcludedDatasetIDs, []string{"b"}) || len(excludingPrivate.ExcludedDatasetIDs) != 2 {
		t.Fatal("authorized caller should receive applicable rule with hidden dataset IDs removed")
	}
	if _, allowed := publicRuleDatasetScope(excludingPrivate, datasets, "b", visible); allowed {
		t.Fatal("excluded rule returned for the requested dataset")
	}
	for _, scope := range []engine.RuleDatasetScope{{}, {DatasetIDs: []string{"a", "private"}}} {
		if _, allowed := publicRuleDatasetScope(scope, datasets, "a", visible); allowed {
			t.Fatal("rule also applies to an unauthorized dataset")
		}
	}
	out, allowed = publicRuleDatasetScope(engine.RuleDatasetScope{DatasetIDs: []string{"a", "b"}}, datasets, "", visible)
	if !allowed || !slices.Equal(out.DatasetIDs, []string{"a", "b"}) {
		t.Fatal("all effective dataset bindings are authorized")
	}
}
