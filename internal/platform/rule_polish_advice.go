package platform

import (
	"encoding/json"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

// Rule polishing is advice. Saving and publishing depend only on the logic and
// style drafts: a stale, conflicting or declined polish result never blocks
// them, and in each of those cases the drafts are executed as written.

// dropStaleRuleOptimization removes a stored polish result that no longer
// matches the drafts it was generated from, so a save keeps only advice that
// still applies. Any other content, and any config it cannot read, is
// returned unchanged for the normal validation to judge.
func dropStaleRuleOptimization(kind string, raw json.RawMessage) json.RawMessage {
	if kind != "scenes" && kind != ruleConfigurations {
		return raw
	}
	cfg, err := engine.DecodeConfig(raw)
	if err != nil || cfg.RuleOptimization == nil ||
		currentRuleOptimization(*cfg.RuleOptimization, cfg.AgentLogicRules, cfg.AgentStyleRules, cfg.RuleDatasetIDs()) {
		return raw
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw
	}
	delete(fields, "ruleOptimization")
	stripped, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return stripped
}

// draftRuleOptimization expresses the enabled drafts as one card each, with
// their own dataset scopes. It is what runs when no usable polish result is
// adopted, and it passes currentRuleOptimization for the same drafts so the
// preview can use it like a polish result.
func draftRuleOptimization(drafts ruleDrafts) engine.RuleOptimization {
	cards := func(group []engine.AgentRule, prefix string) []engine.RuleCard {
		out := make([]engine.RuleCard, 0, len(group))
		for i, draft := range group {
			if !draft.Enabled || strings.TrimSpace(draft.Instruction) == "" {
				continue
			}
			title := strings.TrimSpace(draft.Name)
			if title == "" {
				title = prefix + strconv.Itoa(i+1)
			}
			out = append(out, engine.RuleCard{Title: truncateRunes(title, 100), Instruction: draft.Instruction,
				RuleDatasetScope: draft.RuleDatasetScope, SourceRuleIDs: []string{draft.RuleID}})
		}
		return out
	}
	return engine.RuleOptimization{DraftFingerprint: drafts.fingerprint(), LogicCards: cards(drafts.Logic, "逻辑规则 "),
		StyleCards: cards(drafts.Style, "样式规则 "), Changes: []string{}, Conflicts: []engine.RuleConflict{}}
}

// adoptedRuleOptimization returns the polish result the preview should run:
// the submitted one when it is usable, or the drafts as written when the
// author declined polishing or the result reports conflicts. A conflict is
// shown to the author as advice; it no longer stops the preview.
func adoptedRuleOptimization(input ruleAgentInput) *engine.RuleOptimization {
	if input.UseDrafts || input.Optimization != nil && len(input.Optimization.Conflicts) > 0 {
		drafts := draftRuleOptimization(input.Drafts)
		return &drafts
	}
	return input.Optimization
}

// requireEnabledRule is the only rule gate at publish: the configuration must
// carry at least one enabled logic or style rule with an instruction. Whether
// the rules were polished or previewed does not matter.
func requireEnabledRule(raw json.RawMessage) error {
	cfg, err := engine.DecodeConfig(raw)
	if err != nil {
		return err
	}
	for _, rules := range [][]engine.AgentRule{cfg.AgentLogicRules, cfg.AgentStyleRules} {
		for _, rule := range rules {
			if rule.Enabled && strings.TrimSpace(rule.Instruction) != "" {
				return nil
			}
		}
	}
	return badConfig("/config/agentLogicRules", "请至少填写一条启用的逻辑规则或样式规则后再发布")
}
