package platform

import (
	"context"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// acrossRule identifies the explicit cross-dataset request within a single unit.
func (p *datasetExecutionPlan) acrossRule() string {
	if p == nil || p.Group == nil {
		return ""
	}
	return p.Group.Across
}

// acrossIncludes uses the authored scope and any accepted narrowing to identify
// every participant. Multiple grouping levels may share exactly the same sources.
func acrossIncludes(cfg engine.Config, ruleID, scope string) bool {
	return slices.ContainsFunc(cfg.AgentLogicRules, func(r engine.AgentRule) bool {
		return r.RuleID == ruleID && r.Enabled && r.AppliesToDataset(scope)
	}) && groupRuleApplies(cfg.RuleOptimization, ruleID, scope)
}

// acrossShape describes dimensions, metrics, levels and final presentation in
// terms of visible aliases. Physical IDs may differ between registered sources.
func (p *datasetExecutionPlan) acrossShape() string {
	g := p.Group
	shape := []any{}
	aliases := map[string]string{}
	for _, k := range g.Keys {
		aliases[k.ID] = k.Alias
		shape = append(shape, []string{"key", k.Alias, k.Type})
	}
	for _, m := range g.Metrics {
		shape = append(shape, []string{"metric", m.Alias, m.Type, m.Op, m.Weight})
	}
	for _, set := range g.groupingSets() {
		keys := make([]string, len(set.Keys))
		for i, id := range set.Keys {
			keys[i] = aliases[id]
		}
		shape = append(shape, groupingSet{Keys: keys, Metrics: set.Metrics})
	}
	cols := p.groupColumns(nil)
	for _, s := range p.Sort {
		mapped, ok := g.groupSortField(s, cols)
		if ok {
			shape = append(shape, []any{mapped.Alias, mapped.Direction, mapped.Custom})
		}
	}
	for _, c := range p.GroupCalculations {
		c.Order.ID = ""
		c.Partition = slices.Clone(c.Partition)
		for i := range c.Partition {
			c.Partition[i].ID = ""
		}
		shape = append(shape, c)
	}
	return fingerprint(append(shape, g.Having, p.Limit))
}

// combinedGroup carries one accumulator across the individually authorized scans.
// Contributions enter before finalization so medians, distinct counts, weighted
// averages, HAVING and limits all operate over the union of the source records.
type combinedGroup struct {
	data               *groupedDataset
	ids, names, hashes []string
	position           int
}

// include verifies schema compatibility before accepting a contributor.
func (g *combinedGroup) include(plan *datasetExecutionPlan, cols []engine.Column, id, name, hash string) error {
	if g.data == nil {
		g.data = newGroupedDataset(plan, cols)
	} else if g.data.plan.acrossShape() != plan.acrossShape() {
		return invalidGroupRule("/config/agentLogicRules", "跨数据集汇总需要一致的分组字段别名、类型、指标及汇总后的规则")
	}
	g.ids = append(g.ids, id)
	g.names = append(g.names, name)
	g.hashes = append(g.hashes, hash)
	return nil
}

// output identifies all contributing datasets and pinned plans in the response.
func (g *combinedGroup) output(selected string, kind serviceOutput) body {
	if selected == "" {
		selected = g.ids[0]
	}
	out := g.data.output(selected, strings.Join(g.names, "、"), fingerprint(g.hashes), kind)
	out["sourceDatasetIds"] = g.ids
	out["sourcePlanSha256"] = g.hashes
	return out
}

// validateCombinedGroups rejects incompatible cross-dataset schemas at preflight,
// before the publisher and any downstream topic can save a partial computation.
func (check rulePreflight) validateCombinedGroups() error {
	shapes := map[string]string{}
	for _, d := range check.datasets {
		p := d.Plan
		id := p.acrossRule()
		if id == "" {
			continue
		}
		shape := p.acrossShape()
		if saved, ok := shapes[id]; ok && saved != shape {
			return invalidGroupRule("/config/agentLogicRules", "跨数据集规则在各数据集的输出字段、类型或聚合方式不一致")
		}
		shapes[id] = shape
	}
	return nil
}

// applyPublishedPreview executes a pinned script against this dataset alone. Joint
// group reductions use the completed operands in the conclusion stage.
func (s *Server) applyPublishedPreview(ctx context.Context, id string, sample *effectSample, pkg *publishedRulePackage) error {
	spec := pkg.script(id)
	if spec == nil {
		return nil
	}
	if spec.Plan.isAnalysis() {
		if spec.PlanSHA256 != jsonFingerprint(spec.Plan) || !spec.Plan.checkFields(sample.Columns) ||
			!packageFieldsUsable(ruleInputFields(sample.access), spec.physicalInputs()) {
			return denied()
		}
		result, err := s.runAnalysis(ctx, *spec, analysisRows(spec.Plan.Fields, sample.Rows))
		if err != nil {
			return err
		}
		sample.analysis = spec
		return sample.presentAnalysis(result)
	}
	if spec.Plan != nil && spec.Plan.Contract == budgetPackageContract && spec.Source != "" {
		if spec.PlanSHA256 != jsonFingerprint(spec.Plan) || spec.SHA256 != scriptDigest(spec.Source) ||
			!spec.Plan.checkFields(sample.Columns) || !packageFieldsUsable(ruleInputFields(sample.access), spec.physicalInputs()) {
			return denied()
		}
		sample.analysis = spec
		sample.budgetColors = &spec.GapColors
		return nil
	}
	sample.budgetColors = &spec.GapColors
	return sample.applyPlan(spec.Plan)
}
