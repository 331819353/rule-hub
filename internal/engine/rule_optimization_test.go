package engine

import "testing"

// One draft can legitimately yield several scoped steps. Review advice should
// survive storage without resolving a business conflict or widening a scope.
func TestOptimizationAdvisoriesAllowSeparateSteps(t *testing.T) {
	drafts := []AgentRule{{RuleID: "sales", Enabled: true}}
	result := RuleOptimization{Summary: "分别汇总销售额。", Changes: []string{}, Conflicts: []RuleConflict{},
		StyleCards: []RuleCard{}, ValidationNotes: []string{"请复核销售额口径。"}}
	for _, id := range []string{"daily", "monthly"} {
		result.LogicCards = append(result.LogicCards, RuleCard{Title: "销售额", Instruction: "汇总销售额。",
			RuleDatasetScope: RuleDatasetScope{DatasetIDs: []string{id}}, SourceRuleIDs: []string{"sales"}})
	}
	if !ValidateRuleOptimization(result, drafts, nil, "daily", "monthly") || result.HasConflictForDataset("daily", drafts, nil) {
		t.Fatal("review notes blocked valid dataset-specific steps")
	}
	// 没有写明改法的建议先被去掉；带着它的结果不能通过保存校验。
	complete := RuleAdvice{Level: AdviceRecommended, Target: AdviceLogic, Title: "补充排序", Issue: "没有规定顺序。", Action: "添加一条排序规则。", Example: "按销售额从高到低排列。"}
	result.Advice = []RuleAdvice{complete, {Level: AdviceRequired, Target: AdviceLogic, Title: "只有问题", Issue: "口径不清。"}}
	if ValidateRuleOptimization(result, drafts, nil, "daily", "monthly") {
		t.Fatal("advice without an action was accepted")
	}
	if result.DropInvalidAdvice(); len(result.Advice) != 1 || result.Advice[0].Title != complete.Title || !ValidateRuleOptimization(result, drafts, nil, "daily", "monthly") {
		t.Fatalf("advice %+v", result.Advice)
	}
	result.LogicCards[0].DatasetIDs = []string{"unavailable"}
	if ValidateRuleOptimization(result, drafts, nil, "daily", "monthly") {
		t.Fatal("review notes allowed an invalid dataset")
	}
}

func TestRuleOptimizationPreservesCoverageAndDataset(t *testing.T) {
	logic := []AgentRule{{RuleID: "logic-a", Enabled: true}, {RuleID: "logic-b", Enabled: true}, {RuleID: "disabled"}}
	daily := RuleDatasetScope{DatasetID: "daily"}
	style := []AgentRule{{RuleID: "style-a", RuleDatasetScope: daily, Enabled: true}}
	merged := RuleCard{Title: "Merged", Instruction: "Keep the original conditions.", SourceRuleIDs: []string{"logic-a", "logic-b"}}
	styled := RuleCard{Title: "Highlight", Instruction: "Highlight outliers.", RuleDatasetScope: daily, SourceRuleIDs: []string{"style-a"}}

	for _, test := range []struct {
		name      string
		optimized []RuleCard
		style     []RuleCard
		conflicts []RuleConflict
		valid     bool
	}{
		{"merged and scoped", []RuleCard{merged}, []RuleCard{styled}, []RuleConflict{}, true},
		{"missing enabled style", []RuleCard{merged}, []RuleCard{}, []RuleConflict{}, false},
		{"wrong dataset", []RuleCard{merged}, []RuleCard{{Title: styled.Title, Instruction: styled.Instruction, SourceRuleIDs: styled.SourceRuleIDs}}, []RuleConflict{}, false},
		{"wrong rule type", []RuleCard{merged, styled}, []RuleCard{}, []RuleConflict{}, false},
		{"invented rule", []RuleCard{merged, {Title: "Other", Instruction: "Invented.", SourceRuleIDs: []string{"unknown"}}}, []RuleCard{styled}, []RuleConflict{}, false},
		{"unresolved style", []RuleCard{merged}, []RuleCard{}, []RuleConflict{{SourceRuleIDs: []string{"style-a"}, Message: "Confirm the threshold."}}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := RuleOptimization{LogicCards: test.optimized, StyleCards: test.style, Conflicts: test.conflicts, Changes: []string{}}
			if ValidateRuleOptimization(result, logic, style) != test.valid {
				t.Fatalf("expected valid = %t", test.valid)
			}
		})
	}

	result := RuleOptimization{LogicCards: []RuleCard{merged}, StyleCards: []RuleCard{styled}}
	applicableLogic, applicableStyle := result.CardsForDataset("other")
	if len(applicableLogic) != 1 || len(applicableStyle) != 0 || len(result.StyleCards) != 1 {
		t.Fatal("dataset scope was lost or the original cards were modified")
	}
}

func TestOptimizationInheritsAndFiltersMultipleDatasetScopes(t *testing.T) {
	logic := []AgentRule{
		{RuleID: "first", Enabled: true, RuleDatasetScope: RuleDatasetScope{DatasetIDs: []string{"a", "b"}, ExcludedDatasetIDs: []string{"c", "d"}}},
		{RuleID: "second", Enabled: true, RuleDatasetScope: RuleDatasetScope{DatasetIDs: []string{"b", "a"}, ExcludedDatasetIDs: []string{"d", "c"}}},
		{RuleID: "other", Enabled: true, RuleDatasetScope: RuleDatasetScope{DatasetIDs: []string{"c"}}},
	}
	result := RuleOptimization{
		LogicCards: []RuleCard{{Title: "Merged", Instruction: "Apply both rules.", SourceRuleIDs: []string{"first", "second"}}},
		StyleCards: []RuleCard{}, Changes: []string{},
		Conflicts: []RuleConflict{{SourceRuleIDs: []string{"other"}, Message: "Confirm threshold."}},
	}
	if !result.InheritDatasetScopes(logic, nil) || !ValidateRuleOptimization(result, logic, nil) {
		t.Fatal("a card should inherit matching scopes irrespective of dataset order")
	}
	bound, _ := result.CardsForDataset("b")
	excluded, _ := result.CardsForDataset("c")
	if len(bound) != 1 || len(excluded) != 0 || result.HasConflictForDataset("b", logic, nil) || !result.HasConflictForDataset("c", logic, nil) {
		t.Fatal("cards or conflicts were applied outside their dataset scopes")
	}
	result.LogicCards[0].SourceRuleIDs = append(result.LogicCards[0].SourceRuleIDs, "other")
	if result.InheritDatasetScopes(logic, nil) || ValidateRuleOptimization(result, logic, nil, "a", "b", "c", "d") {
		t.Fatal("accepted a merge across different dataset scopes")
	}
}

func TestOptimizationKeepsAnInferredScopeThatOnlyNarrows(t *testing.T) {
	allowed := []string{"monthly", "daily"}
	logic := []AgentRule{
		{RuleID: "monthly", Enabled: true, RuleDatasetScope: RuleDatasetScope{DatasetIDs: []string{"monthly"}}},
		{RuleID: "all", Enabled: true},
	}
	cards := func(scopes ...RuleDatasetScope) *RuleOptimization {
		result := &RuleOptimization{StyleCards: []RuleCard{}, Changes: []string{"按字段判断范围"}, Conflicts: []RuleConflict{}}
		for i, scope := range scopes {
			result.LogicCards = append(result.LogicCards, RuleCard{
				Title: "Card", Instruction: "Instruction.", SourceRuleIDs: []string{[]string{"monthly", "all"}[i]}, RuleDatasetScope: scope,
			})
		}
		return result
	}

	narrowed := cards(RuleDatasetScope{DatasetIDs: []string{"monthly"}}, RuleDatasetScope{ExcludedDatasetIDs: []string{"daily"}})
	if !narrowed.ResolveDatasetScopes(allowed, logic, nil) || !ValidateRuleOptimization(*narrowed, logic, nil, allowed...) ||
		!narrowed.LogicCards[1].sameAs(RuleDatasetScope{ExcludedDatasetIDs: []string{"daily"}}) {
		t.Fatal("an unbound source may be narrowed by excluding a dataset")
	}

	widened := cards(RuleDatasetScope{DatasetIDs: []string{"monthly", "daily"}}, RuleDatasetScope{})
	if ValidateRuleOptimization(*widened, logic, nil, allowed...) || !widened.ResolveDatasetScopes(allowed, logic, nil) ||
		!widened.LogicCards[0].sameAs(logic[0].RuleDatasetScope) {
		t.Fatal("a card may not add a dataset its source did not bind")
	}

	unknown := cards(RuleDatasetScope{DatasetIDs: []string{"weekly"}}, RuleDatasetScope{})
	if ValidateRuleOptimization(*unknown, logic, nil, allowed...) || !unknown.ResolveDatasetScopes(allowed, logic, nil) ||
		!unknown.LogicCards[0].sameAs(logic[0].RuleDatasetScope) {
		t.Fatal("a card may not reference a dataset outside the configuration")
	}

	unbound := cards(RuleDatasetScope{}, RuleDatasetScope{})
	if !unbound.ResolveDatasetScopes(allowed, logic, nil) || !unbound.LogicCards[0].sameAs(logic[0].RuleDatasetScope) {
		t.Fatal("an omitted scope still inherits the source drafts")
	}

	// Excluding the only originally selected dataset would make a card apply
	// to its sibling instead. Both stored and newly generated cards must obey the source.
	exchanged := cards(RuleDatasetScope{ExcludedDatasetIDs: []string{"monthly"}}, RuleDatasetScope{})
	if ValidateRuleOptimization(*exchanged, logic, nil, allowed...) || !exchanged.ResolveDatasetScopes(allowed, logic, nil) ||
		!exchanged.LogicCards[0].sameAs(logic[0].RuleDatasetScope) {
		t.Fatal("an exclusion-only card must not switch to a dataset outside its source")
	}
}

func TestNormalizeConditionValueTurnsPlaceholderObjectsIntoText(t *testing.T) {
	// A model may write {"param": "month"}; the checks substitute the text
	// form, and an object left as is matches no row.
	result := RuleOptimization{LogicCards: []RuleCard{{Title: "t", Assertions: []RuleAssertion{{Kind: AssertionCovers, Description: "d",
		Conditions: []AssertionCondition{{Field: "PERIOD", Op: "eq", Value: map[string]any{"param": "month"}},
			{Field: "BU", Op: "in", Value: []any{map[string]any{"ctx": "产业"}, "X"}}}}}}}}
	result.DropInvalidAssertions()
	conds := result.LogicCards[0].Assertions[0].Conditions
	if conds[0].Value != "{param:month}" || conds[1].Value.([]any)[0] != "{ctx:产业}" || conds[1].Value.([]any)[1] != "X" {
		t.Fatalf("conditions = %#v", conds)
	}
	other := map[string]any{"a": 1, "b": 2}
	if got := NormalizeConditionValue(other); len(got.(map[string]any)) != 2 {
		t.Fatal("unrelated objects must stay")
	}
}
