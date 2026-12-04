package platform

import (
	"encoding/json"
	"maps"
	"time"

	"rulehub/internal/engine"
)

// datasetSnapshot is the shared service artifact. Both projections refer to a
// single scan. Explicit joint groups retain their local, already-filtered operands
// so the conclusion reducer can compute exact medians and distinct counts.
type datasetSnapshot struct {
	Meta     body            `json:"meta"`
	Records  json.RawMessage `json:"records,omitempty"`
	Findings json.RawMessage `json:"findings,omitempty"`
	Count    int             `json:"count"`
	Operands json.RawMessage `json:"operands,omitempty"`
	Kept     int             `json:"kept,omitempty"`
	// Partial is set when an interface page failed after earlier pages were
	// read and the snapshot covers only those pages. Such a snapshot is never
	// cached, because data and rule outputs share the cache and need all rows.
	Partial *partialRead `json:"partial,omitempty"`
}

// snapshotDataset freezes both row projections before any downstream consumer
// can mutate a public response.
func snapshotDataset(data body, count int) (datasetSnapshot, error) {
	d := datasetSnapshot{Meta: maps.Clone(data), Count: count}
	var err error
	if d.Records, err = json.Marshal(data["records"]); err != nil {
		return d, err
	}
	if d.Findings, err = json.Marshal(data["conclusions"]); err != nil {
		return d, err
	}
	delete(d.Meta, "records")
	delete(d.Meta, "conclusions")
	return d, nil
}

// output builds a new view for each consumer.
func (d datasetSnapshot) output(kind serviceOutput) body {
	data := maps.Clone(d.Meta)
	if kind != outputConclusions {
		data["records"] = d.Records
	}
	if kind != outputData {
		data["conclusions"] = d.Findings
	}
	return data
}

// appendRecords projects the business values used for synthesis from the cached
// data API records. Private source fields and legacy source-row citations stay out.
func (d datasetSnapshot) appendRecords(input *conclusionDatasetInput) error {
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
// allowPartial lets an interface read that fails on a later page continue with
// the pages already read; only the conclusion output passes true.
func (s *Server) publishedDatasetSnapshot(rq *request, at time.Time, actor *caller, ref reference, cfg engine.Config, binding registeredTable,
	name string, public publicDataset, script publishedRuleScript, inputID string, params map[string]any, allowPartial bool) (datasetSnapshot, resultDatasetProof, error) {
	access, ok := actor.Data[binding.Table.ID]
	if binding.Disabled || !ok || access.Revoked {
		return datasetSnapshot{}, resultDatasetProof{}, denied()
	}
	selected, _, err := publishedDatasetProjection(rq, cfg, binding, public, &script, access, ok)
	if err != nil {
		return datasetSnapshot{}, resultDatasetProof{}, err
	}
	proof := resultDatasetProof{binding.Table.ID, sourceEffectScope(rq, binding, access)}
	slot := s.processedSlot(rq, at, "published", actor.ID, ref, cfg, cfg.APIInputValues, cfg.APIParameterValues, public, script.SHA256, script.PlanSHA256, name, inputID, params, binding, proof.scope)
	result, status, err := reuseProcessed(rq.r.Context(), slot, func() (datasetSnapshot, error) {
		var partial *partialRead
		if allowPartial {
			partial = &partialRead{}
		}
		scan := func(visit func(engine.Result) error) error {
			return s.walkDataset(rq, selected, public.DatasetID, actor.Data, params, engine.Options{PublicFieldIDs: public.Fields, IncludeSourceKeys: true}, partial, visit)
		}
		// incomplete attaches the partial read, if any, to a computed snapshot.
		incomplete := func(d datasetSnapshot) datasetSnapshot {
			if partial != nil && partial.PagesRead > 0 {
				d.Partial = partial
			}
			return d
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
			err = republishRequired()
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
			return incomplete(result), err
		} else if script.Plan.acrossRule() != "" {
			d.Operands, d.Kept = operands.finish(), kept
		}
		return incomplete(d), err
	}, func(d datasetSnapshot) bool {
		// A partial snapshot fails validation so it is neither stored nor reused.
		return d.Meta != nil && d.Count >= 0 && len(d.Records) > 0 && len(d.Findings) > 0 && d.Partial == nil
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
