package platform

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

// A current polish result is what runs; its comments (conflicts, field notes,
// validation notes, changes) are advice the author may ignore. Saving and
// publishing depend only on the logic and style drafts: a stale or missing
// polish result never blocks them, and then the drafts run as written.

// dropStaleRuleOptimization removes a stored polish result that no longer
// matches the drafts it was generated from, so a save keeps only advice that
// still applies. Any other content, and any config it cannot read, is
// returned unchanged for the normal validation to judge.
func dropStaleRuleOptimization(kind string, raw json.RawMessage) json.RawMessage {
	if kind != "scenes" {
		return raw
	}
	cfg, err := engine.DecodeConfig(raw)
	if err != nil || cfg.RuleOptimization == nil {
		return raw
	}
	if _, ok := standingPolish(cfg.RuleOptimization, cfg.AgentLogicRules, cfg.AgentStyleRules, cfg.RuleDatasetIDs()); ok {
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
// their own dataset scopes. It is what runs when there is no polish result,
// and it passes currentRuleOptimization for the same drafts so the preview can
// use it like a polish result.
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

// executedRuleOptimization turns a current polish result into the rules that
// run. The polished cards are kept as they are. A conflict is a comment, not a
// stop: an enabled draft the polish covered only with a conflict (and so with
// no card) runs as written, appended after the polished cards of its group.
// The returned result carries no conflicts, and drops the summary when a draft
// was appended, since the summary does not describe that draft.
func executedRuleOptimization(polished engine.RuleOptimization, logic, style []engine.AgentRule) engine.RuleOptimization {
	out := polished
	out.LogicCards, out.StyleCards = slices.Clone(polished.LogicCards), slices.Clone(polished.StyleCards)
	for i := range out.LogicCards {
		if len(out.LogicCards[i].Assertions) > 0 {
			active := make([]engine.RuleAssertion, 0, len(out.LogicCards[i].Assertions))
			for _, a := range out.LogicCards[i].Assertions {
				if !a.Disabled {
					active = append(active, a)
				}
			}
			out.LogicCards[i].Assertions = active
		}
		if len(out.LogicCards[i].Statements) > 0 {
			active := make([]engine.StatementAssertion, 0, len(out.LogicCards[i].Statements))
			for _, st := range out.LogicCards[i].Statements {
				if !st.Disabled {
					active = append(active, st)
				}
			}
			out.LogicCards[i].Statements = active
		}
	}
	out.Conflicts = []engine.RuleConflict{}
	covered := map[string]bool{}
	for _, card := range append(slices.Clone(polished.LogicCards), polished.StyleCards...) {
		for _, id := range card.SourceRuleIDs {
			covered[id] = true
		}
	}
	missing := func(group []engine.AgentRule, prefix string) []engine.RuleCard {
		var cards []engine.RuleCard
		for i, draft := range group {
			if !draft.Enabled || strings.TrimSpace(draft.Instruction) == "" || covered[draft.RuleID] {
				continue
			}
			title := strings.TrimSpace(draft.Name)
			if title == "" {
				title = prefix + strconv.Itoa(i+1)
			}
			cards = append(cards, engine.RuleCard{Title: truncateRunes(title, 100), Instruction: draft.Instruction,
				RuleDatasetScope: draft.RuleDatasetScope, SourceRuleIDs: []string{draft.RuleID}})
		}
		return cards
	}
	extraLogic, extraStyle := missing(logic, "逻辑规则 "), missing(style, "样式规则 ")
	if len(extraLogic)+len(extraStyle) > 0 {
		out.LogicCards, out.StyleCards = append(out.LogicCards, extraLogic...), append(out.StyleCards, extraStyle...)
		out.Summary = ""
	}
	return out
}

// adoptedRuleOptimization returns the rules the preview runs: the submitted
// polish result (with conflicted drafts run as written), or the drafts as
// written when the request says useDrafts because no polish result exists. A
// stale result is passed through unchanged so the scope check can report it.
func adoptedRuleOptimization(input ruleAgentInput) *engine.RuleOptimization {
	if input.UseDrafts {
		drafts := draftRuleOptimization(input.Drafts)
		return &drafts
	}
	if input.Optimization == nil {
		return nil
	}
	if executed, ok := standingPolish(input.Optimization, input.Drafts.Logic, input.Drafts.Style, nil); ok {
		return &executed
	}
	return input.Optimization
}

// standingPolish 判断润色结果是否仍然生效，并返回要执行的规则。
// 润色一经生成即持续生效，直到再次润色：先按当前草稿校验（未改过草稿的情况，也兼容没有记录来源草稿的旧结果）；
// 草稿改过后，按润色时记录的来源草稿校验，仍执行这份润色。两者都不通过（结构损坏、数据集已移除）才回退到草稿。
func standingPolish(opt *engine.RuleOptimization, logic, style []engine.AgentRule, datasets []string) (engine.RuleOptimization, bool) {
	if opt == nil {
		return engine.RuleOptimization{}, false
	}
	if currentRuleOptimization(*opt, logic, style, datasets) {
		return executedRuleOptimization(*opt, logic, style), true
	}
	// 只由设计思路润色而来的结果没有来源草稿，之后新增规则时同样持续生效，直到再次润色。
	if (len(opt.SourceLogicRules)+len(opt.SourceStyleRules) > 0 || opt.SourceDesign != "") &&
		currentRuleOptimization(*opt, opt.SourceLogicRules, opt.SourceStyleRules, datasets) {
		return executedRuleOptimization(*opt, opt.SourceLogicRules, opt.SourceStyleRules), true
	}
	return engine.RuleOptimization{}, false
}

// requireEnabledRule checks that the configuration has something for an
// operator chain to compute: an enabled logic or style rule with an
// instruction, or a metric the polish derived from the analysis design.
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
	if opt, ok := standingPolish(cfg.RuleOptimization, cfg.AgentLogicRules, cfg.AgentStyleRules, cfg.RuleDatasetIDs()); ok &&
		slices.ContainsFunc(opt.Metrics, engine.MetricDemand.Chained) {
		return nil
	}
	return badConfig("/config/agentLogicRules", "请至少填写一条启用的规则，或在设计思路中写明需要的指标并生成润色后再发布")
}

// sceneHasRules 判断分析单元是否需要算子链路：有启用且有内容的规则，或设计思路要求了可计算的指标。
// 需要的单元发布时须核对口径并冻结计算包；其余按纯单元发布。
func sceneHasRules(raw json.RawMessage) bool {
	return requireEnabledRule(raw) == nil
}

// requireNoRuleConflicts blocks rule configuration publication when the current
// polished rule snapshot still contains unresolved conflicts.
func requireNoRuleConflicts(raw json.RawMessage) error {
	cfg, err := engine.DecodeConfig(raw)
	if err != nil {
		return err
	}
	if _, ok := standingPolish(cfg.RuleOptimization, cfg.AgentLogicRules, cfg.AgentStyleRules, cfg.RuleDatasetIDs()); !ok {
		return nil
	}
	if active := cfg.RuleOptimization.ActiveConflicts(); len(active) > 0 {
		p := issue(422, "RULE_OPTIMIZATION_CONFLICTS", "规则润色结果仍存在未解决的规则冲突，请先修改草稿并重新润色（或人工确认无冲突）后再发布", "/config/ruleOptimization/conflicts")
		p.Details = body{"conflicts": active}
		return p
	}
	return nil
}
