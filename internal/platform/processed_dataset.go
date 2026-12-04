package platform

import (
	"encoding/json"
	"maps"
	"time"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

// datasetSnapshot is the shared service artifact. Both projections refer to a
// single scan. Explicit joint groups retain their local, already-filtered operands
// so the conclusion reducer can compute exact medians and distinct counts.
type datasetSnapshot struct {
	Meta     body                           `json:"meta"`
	Records  json.RawMessage                `json:"records,omitempty"`
	Findings json.RawMessage                `json:"findings,omitempty"`
	Groups   []dbconnection.BudgetAggregate `json:"groups,omitempty"`
	Views    []string                       `json:"views,omitempty"`
	Budget   bool                           `json:"budget,omitempty"`
	Count    int                            `json:"count"`
	Operands json.RawMessage                `json:"operands,omitempty"`
	Kept     int                            `json:"kept,omitempty"`
}

// snapshotDataset removes presentation-only budget observations and freezes both
// row projections before any downstream skill can mutate a public response.
func snapshotDataset(data body, count int) (datasetSnapshot, error) {
	d := datasetSnapshot{Meta: maps.Clone(data), Count: count}
	var err error
	if groups, ok := data["groups"].([]dbconnection.BudgetAggregate); ok {
		d.Budget, d.Groups = true, groups
		d.Views, _ = data["views"].([]string)
		delete(d.Meta, "groups")
		delete(d.Meta, "views")
	} else {
		if d.Records, err = json.Marshal(data["records"]); err != nil {
			return d, err
		}
		if d.Findings, err = json.Marshal(data["conclusions"]); err != nil {
			return d, err
		}
	}
	delete(d.Meta, "records")
	delete(d.Meta, "conclusions")
	return d, nil
}

// output builds a new view for each consumer, including the typed Oracle values
// expected by the existing verified layout and conclusion skills.
func (d datasetSnapshot) output(kind serviceOutput) body {
	data := maps.Clone(d.Meta)
	if d.Budget {
		groups := d.Groups
		if groups == nil {
			groups = []dbconnection.BudgetAggregate{}
		}
		data["groups"], data["views"], data["conclusions"] = groups, d.Views, budgetConclusions(groups, d.Views)
	} else {
		if kind != outputConclusions {
			data["records"] = d.Records
		}
		if kind != outputData {
			data["conclusions"] = d.Findings
		}
	}
	return data
}

// appendRecords projects the business values used for synthesis from the cached
// data API records. Private source fields and legacy source-row citations stay out.
func (d datasetSnapshot) appendRecords(input *conclusionDatasetInput) error {
	if d.Budget {
		input.addBudgetRows(d.Groups)
		return nil
	}
	var records []struct {
		Data body `json:"data"`
	}
	if err := decodeProcessed(d.Records, &records); err != nil {
		return err
	}
	for _, r := range records {
		input.Rows = append(input.Rows, r.Data)
	}
	return nil
}

// publishedDatasetSnapshot validates the caller's current source projection even
// on hits. Identity is independent of data/conclusion service and output type.
func (s *Server) publishedDatasetSnapshot(rq *request, at time.Time, actor *caller, ref reference, cfg engine.Config, binding registeredTable,
	name string, public publicDataset, script publishedRuleScript, inputID string, params map[string]any) (datasetSnapshot, resultDatasetProof, error) {
	access, ok := actor.Data[binding.Table.ID]
	if binding.Disabled || !ok || access.Revoked {
		return datasetSnapshot{}, resultDatasetProof{}, denied()
	}
	selected, columns, err := publishedDatasetProjection(rq, cfg, binding, public, &script, access, ok)
	if err != nil {
		return datasetSnapshot{}, resultDatasetProof{}, err
	}
	proof := resultDatasetProof{binding.Table.ID, budgetEffectScope(rq, binding, access, &budgetProfile{})}
	slot := s.processedSlot(rq, at, "published", actor.ID, ref, cfg, cfg.APIInputValues, cfg.APIParameterValues, public, script.SHA256, script.PlanSHA256, name, inputID, params, binding, proof.scope)
	result, status, err := reuseProcessed(rq.r.Context(), slot, func() (datasetSnapshot, error) {
		scan := func(visit func(engine.Result) error) error {
			return s.walkCompleteDataset(rq, selected, public.DatasetID, actor.Data, params, engine.Options{PublicFieldIDs: public.Fields, IncludeSourceKeys: true}, visit)
		}
		var operands encodedRows
		var kept, count int
		var data body
		var err error
		switch {
		case script.Plan.isAnalysis():
			data, count, err = s.completeAnalysis(rq.r.Context(), scan, script, name, "")
		case script.Plan.acrossRule() != "":
			group := newGroupedDataset(script.Plan, nil)
			err = script.Plan.scanDecisions(scan, outputData, func(batch decisionBatch) error {
				if err := group.addBatch(batch); err != nil {
					return err
				}
				return operands.add(batch.records)
			})
			if err == nil {
				count, kept = group.counts.SourceRowCount, group.counts.KeptRowCount
				data = group.output(script.DatasetID, name, script.PlanSHA256, "")
			}
		case script.Plan.isTablePlan() && script.Plan.Group != nil:
			data, count, err = script.completeGroupOutput(scan, name, "")
		case script.Plan.isTablePlan():
			data, count, err = script.completeRowOutput(scan, name, "")
		default:
			sample := effectSample{table: binding.Table, access: access, name: name, budget: effectBudgetProfile(rq, binding, columns)}
			data, count, err = s.completeBudgetOutput(rq, scan, sample, script, inputID)
		}
		if err != nil {
			return datasetSnapshot{}, err
		}
		d, err := snapshotDataset(data, count)
		if err != nil {
			return datasetSnapshot{}, err
		}
		if script.Plan.isAnalysis() && script.Plan.acrossRule() != "" {
			var input conclusionDatasetInput
			if err := d.appendRecords(&input); err != nil {
				return datasetSnapshot{}, err
			}
			group, _, err := script.Plan.groupOperands(input.Rows, count)
			if err != nil {
				return datasetSnapshot{}, err
			}
			local := group.output(script.DatasetID, name, script.PlanSHA256, "")
			local["scriptSha256"], local["processing"], local["verification"] = script.SHA256, d.Meta["processing"], d.Meta["verification"]
			local["contract"], local["grain"], local["conclusions"] = analysisContract, script.Grain, []body{}
			result, err := snapshotDataset(local, count)
			result.Operands, result.Kept = d.Records, len(input.Rows)
			return result, err
		} else if script.Plan.acrossRule() != "" {
			d.Operands, d.Kept = operands.finish(), kept
		}
		return d, err
	}, func(d datasetSnapshot) bool {
		return d.Meta != nil && d.Count >= 0 && (d.Budget || len(d.Records) > 0 && len(d.Findings) > 0)
	})
	noteDatasetCache(rq, status)
	return result, proof, err
}

// contribute replays the independently processed operands into a joint group
// only when the conclusion request explicitly includes this dataset.
func (d datasetSnapshot) contribute(g *combinedGroup, script publishedRuleScript, name string) error {
	if err := g.include(script.Plan, nil, script.DatasetID, name, script.PlanSHA256); err != nil {
		return err
	}
	var records []body
	if err := decodeProcessed(d.Operands, &records); err != nil {
		return err
	}
	return g.data.addBatch(decisionBatch{records: records, sourceRows: d.Count, keptRows: d.Kept})
}
