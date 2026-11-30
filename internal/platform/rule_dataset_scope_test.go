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

func TestOptimizationKeepsListPriorityAndOriginalFingerprint(t *testing.T) {
	high := engine.AgentRule{RuleID: "high", Enabled: true, Weight: 75}
	first := engine.AgentRule{RuleID: "first", Enabled: true, Weight: 50}
	second := engine.AgentRule{RuleID: "second", Enabled: true, Weight: 50}
	disabled := engine.AgentRule{RuleID: "disabled", Weight: 100}
	drafts := ruleDrafts{
		Logic: []engine.AgentRule{first, disabled, high, second},
		Style: []engine.AgentRule{{RuleID: "shade", Enabled: true, Weight: 50}, {RuleID: "layout", Enabled: true, Weight: 80},
			{RuleID: "font", Enabled: true, Weight: 50}},
	}
	originalFingerprint := drafts.fingerprint()
	ordered := drafts.forOptimization()
	ids := func(rules []engine.AgentRule) []string {
		var out []string
		for _, rule := range rules {
			out = append(out, rule.RuleID)
		}
		return out
	}
	if !slices.Equal(ids(ordered.Logic), []string{"high", "first", "second"}) || !slices.Equal(ids(ordered.Style), []string{"layout", "shade", "font"}) {
		t.Fatalf("unexpected optimizer priority: %+v", ordered)
	}
	if drafts.fingerprint() != originalFingerprint {
		t.Fatal("preparing model input changed the stored draft order or contents")
	}
}
