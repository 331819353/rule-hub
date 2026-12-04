package platform

import (
	"context"
	"slices"

	"rulehub/internal/engine"
)

// ruleFieldCandidate gives Pi the available spellings and the registered key
// metadata of one projected column. No source rows are needed for this lookup.
type ruleFieldCandidate struct {
	ID         string `json:"fieldId"`
	Field      string `json:"field"`
	Label      string `json:"label,omitempty"`
	SourceName string `json:"sourceName,omitempty"`
	Type       string `json:"type"`
	SortKey    bool   `json:"sortKey,omitempty"`
}

// acceptsDatasetBinding checks field identity and type against the authorized projection.
func acceptsDatasetBinding(fields []ruleFieldCandidate, binding engine.RuleFieldBinding) bool {
	if binding.Aggregation == "rows" && binding.FieldID == "" {
		return true
	}
	return slices.ContainsFunc(fields, func(f ruleFieldCandidate) bool {
		return f.ID == binding.FieldID && binding.AcceptsType(f.Type)
	})
}

// datasetFieldCandidates describes only the authorized projection of one dataset.
func datasetFieldCandidates(table engine.Table, columns []engine.Column) []ruleFieldCandidate {
	physical := map[string]string{}
	for _, field := range table.Fields {
		physical[field.ID] = field.ColumnName
	}
	fields := make([]ruleFieldCandidate, 0, len(columns))
	for _, col := range columns {
		f := ruleFieldCandidate{ID: col.FieldID, Field: col.Field, Type: col.Type, SortKey: slices.Contains(table.SortKeyFieldIDs, col.FieldID)}
		if col.Label != col.Field {
			f.Label = col.Label
		}
		if name := physical[col.FieldID]; name != col.Field && name != col.Label {
			f.SourceName = name
		}
		fields = append(fields, f)
	}
	return fields
}

// datasetRuleCompiler first uses explicit business rules and saved bindings.
// Only an unresolved grouping needs Pi to interpret terms using authorized columns.
func (s *Server) datasetRuleCompiler(ctx context.Context, cfg engine.Config, id, design string, columns []engine.Column,
	table engine.Table) (*datasetExecutionPlan, error) {
	scoped := scopedAuthorConfig(cfg, id)
	plan, err := compileDatasetPlan(scoped, id, columns, table)
	if err == nil {
		return plan, nil
	}
	// A rule the compiler cannot bind no longer blocks the dataset: after the
	// optional business-term binding below, it is handed to the Pi script.
	lenient := func() (*datasetExecutionPlan, error) {
		return compileLenientDatasetPlan(scoped, id, columns, table)
	}
	if s.piAgent == nil || asProblem(err).Details["reason"] != "INVALID_GROUP_RULE" {
		return lenient()
	}
	scope := rulePreviewScope(cfg, id)
	polish := publishedEffectRules(cfg)
	rules := []engine.AgentRule{}
	for _, rule := range scoped.AgentLogicRules {
		if rule.Enabled && rule.AppliesToDataset(scope) {
			if parts, _, _, _, _ := parseGroupText(rule.Instruction); parts != nil {
				rules = append(rules, rule)
			}
		}
	}
	if len(rules) == 0 {
		return lenient()
	}
	inputRules := make([]body, 0, len(rules))
	for _, rule := range rules {
		input := body{"ruleId": rule.RuleID, "instruction": rule.Instruction}
		for _, card := range polish.LogicCards {
			if card.AppliesToDataset(scope) && slices.Contains(card.SourceRuleIDs, rule.RuleID) {
				input["polished"] = card.Instruction
				break
			}
		}
		inputRules = append(inputRules, input)
	}
	fields := datasetFieldCandidates(table, columns)
	input := body{"design": design, "columns": fields, "rules": inputRules, "implicitMetrics": implicitMetricTerms(rules)}
	var resolved struct {
		Rules []struct {
			RuleID   string                    `json:"ruleId"`
			Bindings []engine.RuleFieldBinding `json:"bindings"`
		} `json:"rules"`
	}
	bindErr := s.piAgent.run(ctx, "bind-data-rules", input, &resolved, func() error {
		opt := polish
		opt.LogicCards = slices.Clone(polish.LogicCards)
		if len(resolved.Rules) != len(rules) {
			return invalidPiOutput()
		}
		seen := map[string]bool{}
		bindings := []engine.RuleFieldBinding{}
		for _, rule := range resolved.Rules {
			if seen[rule.RuleID] || !slices.ContainsFunc(rules, func(draft engine.AgentRule) bool { return draft.RuleID == rule.RuleID }) {
				return invalidPiOutput()
			}
			seen[rule.RuleID] = true
			for i := range rule.Bindings {
				rule.Bindings[i].DatasetID = scope
			}
			for i, card := range opt.LogicCards {
				if !card.AppliesToDataset(scope) || !slices.Contains(card.SourceRuleIDs, rule.RuleID) {
					continue
				}
				card.FieldBindings = append(slices.Clone(card.FieldBindings), rule.Bindings...)
				opt.LogicCards[i] = card
				bindings = append(bindings, rule.Bindings...)
				break
			}
		}
		for _, card := range opt.LogicCards {
			for _, binding := range card.FieldBindings {
				if binding.DatasetID == scope && !acceptsDatasetBinding(fields, binding) {
					return invalidPiOutput()
				}
			}
		}
		if !engine.ValidateRuleOptimization(opt, cfg.AgentLogicRules, cfg.AgentStyleRules, cfg.RuleDatasetIDs()...) {
			return invalidPiOutput()
		}
		enriched := scoped
		enriched.RuleOptimization = &opt
		candidate, compileErr := compileDatasetPlan(enriched, id, columns, table)
		if compileErr != nil || candidate == nil {
			return invalidPiOutput()
		}
		candidate.resolvedBindings = bindings
		plan = candidate
		return nil
	})
	if bindErr != nil {
		if ctx.Err() != nil || !recoverablePiFailure(bindErr) {
			return nil, bindErr
		}
		return lenient()
	}
	return plan, nil
}
