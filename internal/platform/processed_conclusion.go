package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

// conclusionDatasetInput contains only the named dataset's processed records.
// The ordinal ID distinguishes identical aliases in different sections.
type conclusionDatasetInput struct {
	ID               string          `json:"id"`
	Section          string          `json:"sectionCode"`
	Dataset          string          `json:"datasetId"`
	SourceDatasetIDs []string        `json:"sourceDatasetIds,omitempty"`
	Unit             string          `json:"unit"`
	Name             string          `json:"name"`
	Design           string          `json:"design"`
	Rule             body            `json:"rule"`
	Columns          []engine.Column `json:"columns,omitempty"`
	Partial          bool            `json:"partial,omitempty"`
	Rows             []body          `json:"rows"`
}

// reportDataset carries the effective, dataset-scoped business rules into the
// writing stage. The raw source and other datasets' rules never enter its rows.
func reportDataset(cfg engine.Config, section, unit, design, id, name string) conclusionDatasetInput {
	scope := rulePreviewScope(cfg, id)
	return conclusionDatasetInput{Section: section, Unit: unit, Design: design, Dataset: scope, Name: name,
		Rule: effectRule(publishedEffectRules(cfg), scope), Rows: []body{}}
}

// addBudgetRows exposes verified business amounts using the same units as the data API.
func (d *conclusionDatasetInput) addBudgetRows(groups []dbconnection.BudgetAggregate) {
	for _, group := range groups {
		d.Rows = append(d.Rows, budgetDataRecord(group))
	}
}

// processedCitation points into a specific dataset after filtering and aggregation.
type processedCitation struct {
	Dataset string `json:"dataset"`
	Row     int    `json:"row"`
}

// processedReportCandidate accepts presentation and row pointers only. All cited
// values and dataset identities in the public response are attached by the server.
type processedReportCandidate struct {
	Title      string                 `json:"title"`
	Sections   []topicConclusionBlock `json:"sections"`
	References []processedCitation    `json:"references"`
	Tones      map[string]string      `json:"tones,omitempty"`
}

// finish verifies layouts, optional style paths and references against the exact
// processed snapshots. The client renders every returned cell and paragraph as text.
func (w processedReportCandidate) finish(inputs []conclusionDatasetInput) (*topicConclusionReport, error) {
	if strings.TrimSpace(w.Title) != "" && w.Sections != nil && len(w.Sections) == 0 && w.References != nil && len(w.References) == 0 && len(w.Tones) == 0 {
		return nil, nil
	}
	if strings.TrimSpace(w.Title) == "" || len(w.Title) > 400 || len(w.Sections) == 0 || len(w.Sections) > 10 ||
		len(w.References) == 0 || len(w.References) > 120 {
		return nil, invalidPiOutput()
	}
	report := &topicConclusionReport{Method: "processed-datasets", Title: w.Title, Sections: w.Sections}
	texts := map[string]string{"/title": w.Title}
	for i, block := range w.Sections {
		path := fmt.Sprintf("/sections/%d", i)
		texts[path+"/heading"] = block.Heading
		switch block.Layout {
		case "paragraphs", "bullets":
			if len(block.Items) == 0 || len(block.Items) > 24 || len(block.Rows)+len(block.Columns) != 0 {
				return nil, invalidPiOutput()
			}
			for j, item := range block.Items {
				texts[fmt.Sprintf("%s/items/%d", path, j)] = item
			}
		case "table":
			if len(block.Items) != 0 || len(block.Columns) < 1 || len(block.Columns) > 12 || len(block.Rows) < 1 || len(block.Rows) > 60 {
				return nil, invalidPiOutput()
			}
			for j, label := range block.Columns {
				texts[fmt.Sprintf("%s/columns/%d", path, j)] = label
			}
			for j, row := range block.Rows {
				if len(row) != len(block.Columns) {
					return nil, invalidPiOutput()
				}
				for k, cell := range row {
					texts[fmt.Sprintf("%s/rows/%d/%d", path, j, k)] = cell
				}
			}
		default:
			return nil, invalidPiOutput()
		}
	}
	for _, text := range texts {
		if strings.TrimSpace(text) == "" || len(text) > 8000 {
			return nil, invalidPiOutput()
		}
	}
	for path, tone := range w.Tones {
		if texts[path] == "" || !slices.Contains([]string{"emphasis", "info", "warning", "critical", "met", "below"}, tone) {
			return nil, invalidPiOutput()
		}
		report.setStyledText(path, []conclusionPart{{Text: texts[path], Tone: tone}})
	}
	seen := map[processedCitation]bool{}
	for _, ref := range w.References {
		i := slices.IndexFunc(inputs, func(d conclusionDatasetInput) bool { return d.ID == ref.Dataset })
		if i < 0 || seen[ref] || ref.Row < 1 || ref.Row > len(inputs[i].Rows) {
			return nil, invalidPiOutput()
		}
		d := inputs[i]
		seen[ref] = true
		report.Evidence = append(report.Evidence, topicConclusionEvidence{ID: ref.Dataset + "." + strconv.Itoa(ref.Row),
			DatasetID: d.Dataset, SectionCode: d.Section, Row: ref.Row, SourceDatasetIDs: d.SourceDatasetIDs, Data: d.Rows[ref.Row-1], Partial: d.Partial,
			Values: map[string]string{"dataset": d.Name, "unit": d.Unit}})
	}
	return report, nil
}

// synthesizeProcessed makes all selected processed rows available to one read-only
// conclusion script. Keep transport numbers exact when JavaScript decodes the request.
func (s *Server) synthesizeProcessed(ctx context.Context, title, design string, inputs []conclusionDatasetInput) (*topicConclusionReport, error) {
	hasRows := false
	for i := range inputs {
		inputs[i].ID = "d" + strconv.Itoa(i+1)
		hasRows = hasRows || len(inputs[i].Rows) > 0
	}
	if !hasRows {
		return nil, nil
	}
	if s.piAgent == nil {
		return nil, issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用综合结论服务", "")
	}
	wire := slices.Clone(inputs)
	for i, d := range inputs {
		wire[i].Rows = make([]body, len(d.Rows))
		for j, row := range d.Rows {
			values := make(body, len(row))
			for k, v := range row {
				switch v.(type) {
				case json.Number, int, int32, int64, uint, uint64, float32, float64:
					values[k] = fmt.Sprint(v)
				default:
					values[k] = v
				}
			}
			wire[i].Rows[j] = values
		}
	}
	if useChunkReport(wire) {
		return s.synthesizeChunkReport(ctx, title, design, wire, inputs)
	}
	var candidate processedReportCandidate
	var report *topicConclusionReport
	err := s.piAgent.run(ctx, "processed-conclusion", body{"title": title, "design": design, "datasets": wire}, &candidate, func() error {
		var err error
		report, err = candidate.finish(inputs)
		return err
	})
	if err != nil && (batchFault(err) || asProblem(err).Code == "PI_RUN_FAILED") && ctx.Err() == nil {
		return s.synthesizeChunkReport(ctx, title, design, wire, inputs)
	}
	return report, err
}
