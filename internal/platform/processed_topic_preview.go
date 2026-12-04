package platform

import (
	"time"

	"rulehub/internal/engine"
)

// topicDatasetArtifact holds one completed preview and its joint-group operands.
// Raw Oracle rows stay in the query that verified the groups.
type topicDatasetArtifact struct {
	Data        topicPreviewSample        `json:"data"`
	Budget      *verifiedBudgetDataset    `json:"budget,omitempty"`
	ScriptHash  string                    `json:"scriptHash,omitempty"`
	Summary     *ruleAgentPreview         `json:"summary,omitempty"`
	Group       *previewGroupContribution `json:"group,omitempty"`
	SourceRows  int                       `json:"sourceRows"`
	Truncated   bool                      `json:"truncated"`
	ScanLimited bool                      `json:"scanLimited"`
	OracleOnly  bool                      `json:"oracleOnly,omitempty"`
	Authored    bool                      `json:"authored,omitempty"`
}

// topicDatasetArtifact processes one versioned dataset at a time. Query defaults,
// versioned plans and authorization are in the cache key before any source read.
func (s *Server) topicDatasetArtifact(rq *request, started time.Time, topic topicConfig, unit section, v *version, cfg engine.Config,
	ds engine.Dataset, params body, limit int, unitDesign string) (topicDatasetArtifact, effectSample, error) {
	binding, found := s.resolveTable(rq.tenant, ds.TableID)
	grants := rq.userDataGrants()
	access, ok := grants[ds.TableID]
	if !found || binding.Disabled || !ok || access.Revoked {
		return topicDatasetArtifact{}, effectSample{}, denied()
	}
	proof := effectSample{table: binding.Table, access: access, sourceScope: budgetEffectScope(rq, binding, access, &budgetProfile{})}
	slot := s.processedSlot(rq, started, "topic-sample", rq.account.user, topic, unit, v.Version, v.Config, v.RulePackage, ds.DatasetID,
		params, limit, s.previewGrantScope(rq, []engine.Dataset{ds}))
	out, status, err := reuseProcessed(rq.r.Context(), slot, func() (topicDatasetArtifact, error) {
		var out topicDatasetArtifact
		sample, err := s.collectTopicEffectSample(rq, topic, cfg, unit.Code, ds.DatasetID, params, limit)
		if err != nil {
			return out, err
		}
		out.SourceRows = len(sample.Rows)
		if v.RulePackage.script(ds.DatasetID) == nil {
			if _, err := s.configureDatasetAuthor(rq.r.Context(), cfg, ds.DatasetID, unitDesign, &sample); err != nil {
				return out, err
			}
		}
		if err := s.applyPublishedPreview(rq.r.Context(), ds.DatasetID, &sample, v.RulePackage); err != nil {
			return out, err
		}
		if sample.analysis != nil && sample.plannedPreview == nil {
			budget, err := s.previewBudgetInput(rq, sample)
			if err != nil {
				return out, err
			}
			if err := s.runSampleAuthor(rq.r.Context(), &sample, rq.tenant.ID+"/"+sample.scope, budget); err != nil {
				return out, err
			}
		}
		id := rulePreviewScope(cfg, ds.DatasetID)
		out.Truncated, out.ScanLimited = sample.Truncated, sample.ScanLimited
		out.Summary, out.Group = sample.plannedPreview, sample.contribution
		out.Authored = sample.analysis != nil && (sample.analysis.DataOnly || sample.analysis.Specification != nil)
		if out.Summary != nil && out.Summary.Verification != nil {
			out.Budget = &out.Summary.Verification.Datasets[0]
			out.ScriptHash = out.Summary.Verification.ScriptSHA256
			sample.Rows = nil
		}
		if sample.plannedPreview == nil && len(sample.Rows) > 0 {
			rule := effectRule(publishedEffectRules(cfg), id)
			budget, err := s.prepareBudgetScript(rq, sample, id, unit.Title, rule)
			if err != nil {
				return out, err
			}
			if budget != nil {
				budget.Design, budget.topicSection = unitDesign, unit.Code
				budgets := []*budgetScriptDataset{budget}
				preview, err := s.runVerifiedEffect(rq.r.Context(), topic.Name, unitDesign, budgets, slot.key)
				if err != nil {
					if !recoverablePiFailure(err) {
						return out, err
					}
					preview = oracleOnlyBudgetPreview(topic.Name, budgets)
					out.OracleOnly = true
				}
				out.Budget = &preview.Verification.Datasets[0]
				out.ScriptHash = preview.Verification.ScriptSHA256
				sample.Rows = nil
			}
		}
		out.Data = sample.topicData(unit, id)
		return out, nil
	}, func(a topicDatasetArtifact) bool { return a.Data.DatasetID != "" && !a.OracleOnly })
	noteDatasetCache(rq, status)
	return out, proof, err
}
