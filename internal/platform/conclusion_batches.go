package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
)

// useChunkReport chooses a stateful writer before either the Pi transport or a
// whole-dataset sandbox is saturated. Size both wide rows and many narrow rows.
func useChunkReport(inputs []conclusionDatasetInput) bool {
	count, size := 0, 0
	for _, d := range inputs {
		count += len(d.Rows)
		if count > 512 {
			return true
		}
		for _, row := range d.Rows {
			b, _ := json.Marshal(row)
			size += len(b)
			if size > 512<<10 {
				return true
			}
		}
	}
	return false
}

// synthesizeChunkReport plans from each processed schema and a bounded example.
// All rows are revisited by the deterministic reducer with per-dataset offsets.
// A failed check discards the entire state before the agent revises its strategy.
func (s *Server) synthesizeChunkReport(ctx context.Context, title, design string, wire, originals []conclusionDatasetInput) (*topicConclusionReport, error) {
	ctx, cancel := context.WithTimeout(ctx, datasetProcessingBudget)
	defer cancel()
	samples := slices.Clone(wire)
	manifest := make([]body, 0, len(wire))
	for i, d := range wire {
		fields := map[string]bool{}
		samples[i].Rows = []body{}
		for _, row := range d.Rows {
			for k := range row {
				fields[k] = true
			}
			if len(samples[i].Rows) < 2 {
				b, _ := json.Marshal(row)
				if len(b) <= 8192 {
					samples[i].Rows = append(samples[i].Rows, row)
				}
			}
		}
		keys := make([]string, 0, len(fields))
		for k := range fields {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		manifest = append(manifest, body{"id": d.ID, "datasetId": d.Dataset, "name": d.Name, "unit": d.Unit, "design": d.Design, "rule": d.Rule, "columns": d.Columns,
			"partial": d.Partial, "rowCount": len(d.Rows), "fields": keys, "examples": samples[i].Rows})
	}
	diagnostic, previous := "", ""
	var failed []body
	tried := map[string]bool{}
	for {
		var recipe struct{ Script string }
		err := s.piAgent.run(ctx, "processed-conclusion", body{"mode": "plan-chunks", "title": title, "design": design, "datasets": samples, "manifest": manifest, "diagnostic": diagnostic, "previousScript": previous, "faultRows": failed}, &recipe, func() error {
			if recipe.Script == "" || len(recipe.Script) > 12<<10 {
				return invalidPiOutput()
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		digest := scriptDigest(recipe.Script)
		if tried[digest] {
			return nil, issue(422, "CONCLUSION_PROCESSING_FAILED", diagnostic, "")
		}
		tried[digest] = true
		w := newBatchRunner(s.piAgent, "report", recipe.Script)
		for _, d := range wire {
			if err = w.page(ctx, d.ID, d.Rows, 0); err != nil {
				break
			}
		}
		if err == nil {
			err = w.apply(ctx, "", []body{}, 0, true)
		}
		if err == nil {
			var report *topicConclusionReport
			report, err = w.report.finish(originals)
			if err == nil {
				return report, nil
			}
			w.diagnostic = "全部加工记录已扫描；请核对最终报告布局、样式位置及每个数据集内从 1 起的证据行号。"
		}
		if !batchFault(err) {
			return nil, err
		}
		previous = recipe.Script
		failed = boundedTrialRows(w.faultRows)
		diagnostic = fmt.Sprintf("上次脚本未通过：%s", w.diagnostic)
	}
}
