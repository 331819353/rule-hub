package engine

import (
	"slices"
	"strings"
)

type RuleCard struct {
	Title       string `json:"title"`
	Instruction string `json:"instruction"`
	RuleDatasetScope
	SourceRuleIDs []string `json:"sourceRuleIds"`
}

type RuleConflict struct {
	SourceRuleIDs []string `json:"sourceRuleIds"`
	Message       string   `json:"message"`
}

type RuleOptimization struct {
	DraftFingerprint string         `json:"draftFingerprint,omitempty"`
	Summary          string         `json:"summary,omitempty"`
	LogicCards       []RuleCard     `json:"logicCards"`
	StyleCards       []RuleCard     `json:"styleCards"`
	Changes          []string       `json:"changes"`
	Conflicts        []RuleConflict `json:"conflicts"`
}

// ValidateRuleOptimization keeps every enabled draft traceable and preserves the
// dataset scope of each generated card.
func ValidateRuleOptimization(result RuleOptimization, logic, style []AgentRule) bool {
	return checkRuleOptimization(result, logic, style, false)
}

// InheritDatasetScopes uses the source drafts as the authority for generated cards.
func (result RuleOptimization) InheritDatasetScopes(logic, style []AgentRule) bool {
	return checkRuleOptimization(result, logic, style, true)
}

// ResolveDatasetScopes keeps the scope a card explicitly proposes when it only
// narrows the scope its source drafts already applied to, and falls back to the
// source draft otherwise. An inference may drop a dataset but never add one the
// author did not bind.
func (result *RuleOptimization) ResolveDatasetScopes(allowed []string, logic, style []AgentRule) bool {
	proposed := make(map[*RuleCard]RuleDatasetScope)
	for _, cards := range [][]RuleCard{result.LogicCards, result.StyleCards} {
		for i := range cards {
			proposed[&cards[i]] = cards[i].RuleDatasetScope
		}
	}
	// Inheriting also runs the coverage and grouping checks this depends on.
	if !result.InheritDatasetScopes(logic, style) {
		return false
	}
	sources := make(map[string]AgentRule, len(logic)+len(style))
	for _, rule := range append(slices.Clone(logic), style...) {
		sources[rule.RuleID] = rule
	}
	known := func(ids []string) bool {
		return !slices.ContainsFunc(ids, func(id string) bool { return !slices.Contains(allowed, id) })
	}
	for _, cards := range [][]RuleCard{result.LogicCards, result.StyleCards} {
		for i := range cards {
			card := &cards[i]
			inferred := proposed[card]
			bound, excluded := inferred.BoundDatasetIDs(), inferred.ExcludedDatasetIDs
			if len(bound)+len(excluded) == 0 || !known(bound) || !known(excluded) ||
				!scopeWithin(inferred, sources[card.SourceRuleIDs[0]].RuleDatasetScope) {
				continue
			}
			card.RuleDatasetScope = inferred
		}
	}
	return true
}

// scopeWithin reports whether applying a narrower scope can only drop datasets
// the author's own scope already applied to.
func scopeWithin(narrow, wide RuleDatasetScope) bool {
	bound, wideBound := narrow.BoundDatasetIDs(), wide.BoundDatasetIDs()
	for _, id := range bound {
		if slices.Contains(wide.ExcludedDatasetIDs, id) {
			return false
		}
		// An unbound draft already applies everywhere, so dropping is narrowing.
		if len(wideBound) > 0 && !slices.Contains(wideBound, id) {
			return false
		}
	}
	for _, id := range narrow.ExcludedDatasetIDs {
		if len(wideBound) > 0 && !slices.Contains(wideBound, id) {
			return false
		}
	}
	return true
}

func checkRuleOptimization(result RuleOptimization, logic, style []AgentRule, inheritScope bool) bool {
	if result.LogicCards == nil || result.StyleCards == nil || result.Changes == nil || result.Conflicts == nil ||
		len(result.Summary) > 12000 || result.Summary != "" && strings.TrimSpace(result.Summary) == "" ||
		len(result.Changes) > 40 || len(result.Conflicts) > len(logic)+len(style) {
		return false
	}
	for _, change := range result.Changes {
		if strings.TrimSpace(change) == "" || len(change) > 2000 {
			return false
		}
	}
	type scope struct {
		style    bool
		datasets RuleDatasetScope
	}
	drafts := map[string]scope{}
	for kind, group := range [][]AgentRule{logic, style} {
		for _, rule := range group {
			if rule.Enabled {
				if _, exists := drafts[rule.RuleID]; exists || strings.TrimSpace(rule.RuleID) == "" {
					return false
				}
				drafts[rule.RuleID] = scope{style: kind == 1, datasets: rule.RuleDatasetScope}
			}
		}
	}
	covered := map[string]bool{}
	for kind, group := range [][]RuleCard{result.LogicCards, result.StyleCards} {
		if len(group) > len(drafts) {
			return false
		}
		for i := range group {
			card := &group[i]
			if strings.TrimSpace(card.Title) == "" || len(card.Title) > 400 || strings.TrimSpace(card.Instruction) == "" ||
				len(card.Instruction) > 8000 || len(card.SourceRuleIDs) == 0 || len(card.SourceRuleIDs) > len(drafts) {
				return false
			}
			if inheritScope {
				card.RuleDatasetScope = drafts[card.SourceRuleIDs[0]].datasets
			}
			for _, id := range card.SourceRuleIDs {
				if draft, found := drafts[id]; !found || draft.style != (kind == 1) || !draft.datasets.sameAs(card.RuleDatasetScope) {
					return false
				}
				covered[id] = true
			}
		}
	}
	for _, conflict := range result.Conflicts {
		if strings.TrimSpace(conflict.Message) == "" || len(conflict.Message) > 2000 || len(conflict.SourceRuleIDs) == 0 || len(conflict.SourceRuleIDs) > len(drafts) {
			return false
		}
		for _, id := range conflict.SourceRuleIDs {
			if _, found := drafts[id]; !found {
				return false
			}
			covered[id] = true
		}
	}
	return len(covered) == len(drafts)
}

func (result RuleOptimization) CardsForDataset(datasetID string) (logic, style []RuleCard) {
	otherDataset := func(card RuleCard) bool { return !card.AppliesToDataset(datasetID) }
	return slices.DeleteFunc(slices.Clone(result.LogicCards), otherDataset), slices.DeleteFunc(slices.Clone(result.StyleCards), otherDataset)
}

func (result RuleOptimization) HasConflictForDataset(datasetID string, logic, style []AgentRule) bool {
	conflicted := make(map[string]bool)
	for _, conflict := range result.Conflicts {
		for _, id := range conflict.SourceRuleIDs {
			conflicted[id] = true
		}
	}
	applies := func(rule AgentRule) bool {
		return rule.Enabled && conflicted[rule.RuleID] && rule.AppliesToDataset(datasetID)
	}
	return slices.ContainsFunc(logic, applies) || slices.ContainsFunc(style, applies)
}
