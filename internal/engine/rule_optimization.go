package engine

import (
	"slices"
	"strings"
)

type RuleCard struct {
	Title       string `json:"title"`
	Instruction string `json:"instruction"`
	RuleDatasetScope
	SourceRuleIDs []string           `json:"sourceRuleIds"`
	FieldBindings []RuleFieldBinding `json:"fieldBindings,omitempty"`
}

// RuleFieldBinding records Pi's interpretation of a business term for one
// dataset. An aggregation is only needed for a metric with an implicit operation.
type RuleFieldBinding struct {
	DatasetID   string `json:"datasetId"`
	Term        string `json:"term"`
	FieldID     string `json:"fieldId,omitempty"`
	Aggregation string `json:"aggregation,omitempty"`
}

// AcceptsType checks the operations supported by the aggregate executor.
// Ordinary bindings and counts may reference any visible scalar column.
func (b RuleFieldBinding) AcceptsType(kind string) bool {
	switch b.Aggregation {
	case "", "count", "distinct":
		return kind != "" && kind != "stringList"
	case "sum", "avg", "min", "max", "median":
		return kind == "integer" || kind == "decimal"
	}
	return false
}

type RuleConflict struct {
	SourceRuleIDs []string `json:"sourceRuleIds"`
	Message       string   `json:"message"`
}

// RuleFieldNote is an advisory finding from comparing rule wording with the
// registered fields: a term without a matching field, a measure the dataset
// cannot support, or a condition an interface input already applies. Unlike a
// conflict it never blocks preview or publishing.
type RuleFieldNote struct {
	SourceRuleIDs []string `json:"sourceRuleIds"`
	DatasetIDs    []string `json:"datasetIds,omitempty"`
	Message       string   `json:"message"`
}

type RuleOptimization struct {
	DraftFingerprint string          `json:"draftFingerprint,omitempty"`
	Summary          string          `json:"summary,omitempty"`
	LogicCards       []RuleCard      `json:"logicCards"`
	StyleCards       []RuleCard      `json:"styleCards"`
	Changes          []string        `json:"changes"`
	Conflicts        []RuleConflict  `json:"conflicts"`
	FieldNotes       []RuleFieldNote `json:"fieldNotes,omitempty"`
	ValidationNotes  []string        `json:"validationNotes,omitempty"`
}

// ValidateRuleOptimization accepts the original scope or an explicit narrowing
// within the unit's datasets. Reading a saved candidate never rewrites its cards.
func ValidateRuleOptimization(result RuleOptimization, logic, style []AgentRule, datasetIDs ...string) bool {
	return checkRuleOptimization(result, logic, style, func(card *RuleCard, source RuleDatasetScope) bool {
		for _, b := range card.FieldBindings {
			if len(datasetIDs) != 0 && !slices.Contains(datasetIDs, b.DatasetID) {
				return false
			}
		}
		if card.sameAs(source) {
			return len(datasetIDs) == 0 || len(card.DatasetIssues(datasetIDs, "")) == 0
		}
		return card.isInferredSubset(source, datasetIDs)
	})
}

// InheritDatasetScopes uses the source drafts as the authority for generated cards.
func (result RuleOptimization) InheritDatasetScopes(logic, style []AgentRule) bool {
	return checkRuleOptimization(result, logic, style, func(card *RuleCard, source RuleDatasetScope) bool {
		card.RuleDatasetScope = source
		return true
	})
}

// ResolveDatasetScopes keeps the scope a card explicitly proposes when it only
// narrows the scope its source drafts already applied to, and falls back to the
// source draft otherwise. An inference may drop a dataset but never add one the
// author did not bind.
func (result *RuleOptimization) ResolveDatasetScopes(allowed []string, logic, style []AgentRule) bool {
	return checkRuleOptimization(*result, logic, style, func(card *RuleCard, source RuleDatasetScope) bool {
		if !card.isInferredSubset(source, allowed) {
			card.RuleDatasetScope = source
		}
		return true
	})
}

// isInferredSubset checks explicit references and effective coverage, including
// exclusions-only proposals that could otherwise add a previously excluded dataset.
func (scope RuleDatasetScope) isInferredSubset(source RuleDatasetScope, allowed []string) bool {
	bound := scope.BoundDatasetIDs()
	if len(bound)+len(scope.ExcludedDatasetIDs) == 0 || len(scope.DatasetIssues(allowed, "")) != 0 {
		return false
	}
	for _, id := range bound {
		if !source.AppliesToDataset(id) {
			return false
		}
	}
	return !slices.ContainsFunc(allowed, func(id string) bool {
		return scope.AppliesToDataset(id) && !source.AppliesToDataset(id)
	})
}

// checkRuleOptimization checks coverage and grouping before applying the caller's
// scope policy to each card. Sources merged into one card must still have identical scopes.
func checkRuleOptimization(result RuleOptimization, logic, style []AgentRule, checkScope func(*RuleCard, RuleDatasetScope) bool) bool {
	if result.LogicCards == nil || result.StyleCards == nil || result.Changes == nil || result.Conflicts == nil ||
		len(result.Summary) > 12000 || result.Summary != "" && strings.TrimSpace(result.Summary) == "" ||
		len(result.Changes) > 40 || len(result.ValidationNotes) > 20 {
		return false
	}
	for _, change := range result.Changes {
		if strings.TrimSpace(change) == "" || len(change) > 2000 {
			return false
		}
	}
	for _, note := range result.ValidationNotes {
		if strings.TrimSpace(note) == "" || len(note) > 2000 {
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
		// One source may need several steps or dataset-specific cards. Each
		// card still needs its own valid source, scope and field bindings.
		for i := range group {
			card := &group[i]
			if strings.TrimSpace(card.Title) == "" || len(card.Title) > 400 || strings.TrimSpace(card.Instruction) == "" ||
				len(card.Instruction) > 8000 || len(card.SourceRuleIDs) == 0 || len(card.SourceRuleIDs) > len(drafts) {
				return false
			}
			source := drafts[card.SourceRuleIDs[0]].datasets
			for _, id := range card.SourceRuleIDs {
				if draft, found := drafts[id]; !found || draft.style != (kind == 1) || !draft.datasets.sameAs(source) {
					return false
				}
				covered[id] = true
			}
			if !checkScope(card, source) || !card.validFieldBindings(kind == 1) {
				return false
			}
		}
	}
	// Field notes are advisory, but each must still trace to enabled drafts.
	if len(result.FieldNotes) > 40 {
		return false
	}
	for _, note := range result.FieldNotes {
		if strings.TrimSpace(note.Message) == "" || len(note.Message) > 2000 || len(note.SourceRuleIDs) == 0 {
			return false
		}
		for _, id := range note.SourceRuleIDs {
			if _, found := drafts[id]; !found {
				return false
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

// validFieldBindings keeps saved and generated bindings in their originating
// logic card, rejects ambiguous terms, and preserves cards from older versions.
func (card RuleCard) validFieldBindings(style bool) bool {
	if len(card.FieldBindings) > 128 || style && len(card.FieldBindings) > 0 {
		return false
	}
	seen := map[[2]string]bool{}
	for _, b := range card.FieldBindings {
		key := [2]string{b.DatasetID, strings.ToLower(strings.TrimSpace(b.Term))}
		validSource := b.Aggregation == "rows" && b.FieldID == "" || b.FieldID != "" && b.AcceptsType("decimal")
		if b.DatasetID == "" || !validSource || key[1] == "" || len(b.Term) > 400 || seen[key] || !card.AppliesToDataset(b.DatasetID) {
			return false
		}
		seen[key] = true
	}
	return true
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
