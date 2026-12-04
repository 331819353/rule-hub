package platform

import (
	"encoding/json"
	"testing"
)

// A package published with the removed budget template no longer resolves
// any dataset script; callers report that it must be published again.
func TestLegacyBudgetPackageRequiresRepublish(t *testing.T) {
	var pkg publishedRulePackage
	raw := `{"contract":"oracle-budget-v1","scripts":[{"datasetId":"budget","source":"x","sha256":"y","grain":"month"}]}`
	if err := json.Unmarshal([]byte(raw), &pkg); err != nil {
		t.Fatal(err)
	}
	if !pkg.legacyBudget() || pkg.script("budget") != nil {
		t.Fatalf("legacy package still resolves a script: %+v", pkg)
	}
	script := pkg.Scripts[0]
	if err := checkPackageFields(nil, registeredTable{}, nil, &script); asProblem(err).Code != "RULE_PACKAGE_REPUBLISH_REQUIRED" {
		t.Fatalf("legacy script accepted: %v", err)
	}
	// Releases made with dataset plans recorded the template on the plan itself.
	nested := publishedRulePackage{Contract: plannedPackageContract, Scripts: []publishedRuleScript{{
		packageSource: packageSource{DatasetID: "budget"}, Plan: &datasetExecutionPlan{DatasetID: "budget", Contract: legacyBudgetPackageContract},
	}}}
	if !nested.legacyBudget() {
		t.Fatal("a plan-level budget template must be reported as legacy")
	}
	if err := checkPackageFields(nil, registeredTable{}, nil, &nested.Scripts[0]); asProblem(err).Code != "RULE_PACKAGE_REPUBLISH_REQUIRED" {
		t.Fatalf("plan-level legacy script accepted: %v", err)
	}
	planned := publishedRulePackage{Contract: plannedPackageContract, Scripts: []publishedRuleScript{{packageSource: packageSource{DatasetID: "sales"}}}}
	if planned.legacyBudget() || planned.script("sales") == nil {
		t.Fatal("generic package must keep resolving its scripts")
	}
}

// Stored services keep their legacy skill ids; they validate and are pinned
// as the generic skills of the same output type.
func TestLegacyOutputSkillsMapToGenericSkills(t *testing.T) {
	cfg := serviceConfig{DataSkill: "oracle-budget-data@1", ConclusionSkill: "oracle-budget-conclusions@1"}
	if err := cfg.validateOutputSkills("conclusion-services"); err != nil {
		t.Fatal(err)
	}
	cfg.pinOutputSkills("conclusion-services")
	if cfg.DataSkill != processedDataSkillID || cfg.ConclusionSkill != processedConclusionsSkillID {
		t.Fatalf("legacy skills not mapped: %+v", cfg)
	}
	if err := (serviceConfig{DataSkill: "unknown@1"}).validateOutputSkills("data-services"); err == nil {
		t.Fatal("unknown skill accepted")
	}
}
