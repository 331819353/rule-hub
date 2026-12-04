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
		p := d.spec.Plan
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

// combinedPreview gathers bounded samples independently under the current
// grants. Each source gets its own row decisions before the common reduction.
// The primary sample keeps the peer proofs for the final authorization recheck.
func (s *Server) combinedPreview(cfg engine.Config, id string, sample *effectSample, p *datasetExecutionPlan, pkg *publishedRulePackage, read func(string) (effectSample, error)) error {
	targets := sceneDatasets(cfg)
	var combined combinedGroup
	scopes := map[string]string{}
	for _, d := range targets {
		var plan *datasetExecutionPlan
		if pkg != nil {
			spec := pkg.script(d.DatasetID)
			if spec == nil || spec.Plan.acrossRule() != p.acrossRule() {
				continue
			}
			plan = spec.Plan
		} else {
			scope := rulePreviewScope(cfg, d.DatasetID)
			if !acrossIncludes(cfg, p.acrossRule(), scope) {
				continue
			}
			if cfg.RuleOptimization != nil && cfg.RuleOptimization.HasConflictForDataset(scope, cfg.AgentLogicRules, cfg.AgentStyleRules) {
				return invalidGroupRule("/optimization", "跨数据集范围中有待确认的规则冲突")
			}
		}
		src := *sample
		if d.DatasetID != id {
			var err error
			src, err = read(d.DatasetID)
			if err != nil {
				return err
			}
		}
		if plan == nil {
			var err error
			plan, err = compileDatasetPlan(cfg, d.DatasetID, src.Columns, src.table, src.budget)
			if err != nil {
				return err
			}
		}
		if plan.acrossRule() != p.acrossRule() {
			return invalidGroupRule("/config/agentLogicRules", "跨数据集规则的作用范围已变化")
		}
		if !plan.checkFields(src.Columns) || !packageFieldsUsable(src.access.Usable, plan.PhysicalInputs) || !packageFieldsUsable(src.access.Readable, plan.PhysicalInputs) {
			return denied()
		}
		if err := combined.include(plan, src.Columns, d.DatasetID, src.name, ""); err != nil {
			return err
		}
		batch, err := plan.evaluateRows(src.Result, outputData)
		if err != nil {
			return err
		}
		if err := combined.data.addBatch(batch); err != nil {
			return err
		}
		scopes[d.DatasetID] = src.scope
		if d.DatasetID != id {
			sample.Truncated = sample.Truncated || src.Truncated
			sample.ScanLimited = sample.ScanLimited || src.ScanLimited
			// Only metadata is needed for rechecking a peer after the read transaction.
			src.Result = engine.Result{}
			sample.peers = append(sample.peers, src)
		}
	}
	if combined.data == nil {
		return invalidGroupRule("/config/agentLogicRules", "跨数据集规则没有可用输入")
	}
	sample.groupScope = fingerprint(scopes)
	sample.name = strings.Join(combined.names, "、")
	sample.presentGroups(combined.data)
	return nil
}

// applyPublishedPreview evaluates the pinned script and reads additional authorized
// samples only for a grouping rule explicitly shared by multiple datasets.
func (s *Server) applyPublishedPreview(ctx context.Context, cfg engine.Config, id string, sample *effectSample, pkg *publishedRulePackage, read func(string) (effectSample, error)) error {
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
		sample.presentAnalysis(result)
		return nil
	}
	sample.budgetColors = &spec.GapColors
	if spec.Plan.acrossRule() != "" {
		return s.combinedPreview(cfg, id, sample, spec.Plan, pkg, read)
	}
	return sample.applyPlan(spec.Plan)
}

// cardScope includes every contributor's grants whenever a cached card contains
// a cross-dataset result, so changes to any peer invalidate that reader's card.
func (s effectSample) cardScope() string {
	if s.groupScope != "" {
		return s.groupScope
	}
	return s.scope
}

// combinedCardScope rebuilds the key without reading any business records.
func (s *Server) combinedCardScope(rq *request, cfg engine.Config, pkg *publishedRulePackage, id, scope string) (string, bool) {
	spec := pkg.script(id)
	if spec == nil || spec.Plan.acrossRule() == "" {
		return scope, true
	}
	scopes := map[string]string{}
	for _, peer := range pkg.Scripts {
		if peer.Plan.acrossRule() != spec.Plan.acrossRule() {
			continue
		}
		selected, ok := cfg.ForDataset(peer.DatasetID)
		if !ok {
			return "", false
		}
		binding, found := s.resolveTable(rq.tenant, selected.DataScope.TableID)
		access, granted := rq.userDataGrants()[binding.Table.ID]
		if !found || binding.Disabled || !granted || !packageFieldsUsable(access.Usable, peer.physicalInputs()) || !packageFieldsUsable(access.Readable, peer.physicalInputs()) {
			return "", false
		}
		scopes[peer.DatasetID], _ = publishedEffectScope(rq, selected, binding, access)
	}
	return fingerprint(scopes), true
}
