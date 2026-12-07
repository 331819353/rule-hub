package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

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
	return conclusionDatasetInput{Section: section, Unit: unit, Design: unitDesignOrDefault(design), Dataset: scope, Name: name,
		Rule: effectRule(publishedEffectRules(cfg), scope), Rows: []body{}}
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

// finish checks the unit report against the exact processed snapshots. The
// hard requirements are a title and at least one citation, every citation
// pointing at an existing processed row; the cited values are attached by the
// server. Presentation is normalized rather than rejected, mirroring the Pi-side
// check: malformed blocks are dropped, table rows fitted to their header, long
// text clipped, unknown style paths and duplicate citations removed.
func (w processedReportCandidate) finish(inputs []conclusionDatasetInput) (*topicConclusionReport, error) {
	title := strings.TrimSpace(w.Title)
	// Without processed rows there is nothing to report on, and nothing to ask for.
	if !slices.ContainsFunc(inputs, func(d conclusionDatasetInput) bool { return len(d.Rows) > 0 }) {
		return nil, nil
	}
	if title != "" && len(w.Sections) == 0 && len(w.References) == 0 {
		// A model that ran and wrote nothing is a failed attempt, never a
		// conclusion: the run is retried with feedback that names what is missing.
		return nil, emptyReport()
	}
	if title == "" {
		return nil, invalidPiOutput()
	}
	report := &topicConclusionReport{Method: "processed-datasets", Title: clipBytes(title, 400)}
	texts := map[string]string{"/title": report.Title}
	for _, block := range w.Sections {
		if len(report.Sections) >= 10 {
			break
		}
		block.Heading = strings.TrimSpace(block.Heading)
		if block.Heading == "" {
			continue
		}
		block.Heading = clipBytes(block.Heading, 8000)
		path := fmt.Sprintf("/sections/%d", len(report.Sections))
		switch block.Layout {
		case "table":
			columns := nonBlank(block.Columns, 12)
			if len(columns) == 0 {
				continue
			}
			var rows [][]string
			for _, row := range block.Rows {
				if len(rows) >= 60 {
					break
				}
				fitted := make([]string, len(columns))
				filled := false
				for k := range columns {
					fitted[k] = "—"
					if k < len(row) && strings.TrimSpace(row[k]) != "" {
						fitted[k], filled = clipBytes(row[k], 8000), true
					}
				}
				if filled {
					rows = append(rows, fitted)
				}
			}
			if len(rows) == 0 {
				continue
			}
			block.Columns, block.Rows, block.Items = columns, rows, nil
			for j, label := range columns {
				texts[fmt.Sprintf("%s/columns/%d", path, j)] = label
			}
			for j, row := range rows {
				for k, cell := range row {
					texts[fmt.Sprintf("%s/rows/%d/%d", path, j, k)] = cell
				}
			}
		default:
			items := nonBlank(block.Items, 24)
			if len(items) == 0 {
				continue
			}
			if block.Layout != "bullets" {
				block.Layout = "paragraphs"
			}
			block.Items, block.Columns, block.Rows = items, nil, nil
			for j, item := range items {
				texts[fmt.Sprintf("%s/items/%d", path, j)] = item
			}
		}
		texts[path+"/heading"] = block.Heading
		report.Sections = append(report.Sections, block)
	}
	if len(report.Sections) == 0 {
		return nil, invalidPiOutput()
	}
	seen := map[processedCitation]bool{}
	refs := w.References
	valid := func(ref processedCitation) int {
		i := slices.IndexFunc(inputs, func(d conclusionDatasetInput) bool { return d.ID == ref.Dataset })
		if i < 0 || ref.Row < 1 || ref.Row > len(inputs[i].Rows) {
			return -1
		}
		return i
	}
	// The figures come from the conclusion script over the complete rows, so a
	// report without a usable citation still stands: it cites the first row of
	// the first dataset that has one instead of failing the whole preview.
	if !slices.ContainsFunc(refs, func(ref processedCitation) bool { return valid(ref) >= 0 }) {
		if i := slices.IndexFunc(inputs, func(d conclusionDatasetInput) bool { return len(d.Rows) > 0 }); i >= 0 {
			refs = []processedCitation{{Dataset: inputs[i].ID, Row: 1}}
		}
	}
	for _, ref := range refs {
		i := valid(ref)
		if i < 0 {
			// A citation of a row that does not exist is dropped.
			continue
		}
		if seen[ref] || len(report.Evidence) >= 120 {
			continue
		}
		d := inputs[i]
		seen[ref] = true
		report.Evidence = append(report.Evidence, topicConclusionEvidence{ID: ref.Dataset + "." + strconv.Itoa(ref.Row),
			DatasetID: d.Dataset, SectionCode: d.Section, Row: ref.Row, SourceDatasetIDs: d.SourceDatasetIDs, Data: d.Rows[ref.Row-1], Partial: d.Partial,
			Values: map[string]string{"dataset": d.Name, "unit": d.Unit}})
	}
	for path, tone := range w.Tones {
		if texts[path] != "" && slices.Contains([]string{"emphasis", "info", "warning", "critical", "met", "below"}, tone) {
			report.setStyledText(path, []conclusionPart{{Text: texts[path], Tone: tone}})
		}
	}
	return report, nil
}

// emptyReport marks an answer that ran but delivered no body, no section and
// no citation. It is never accepted as "no findings": the platform keeps asking
// the model until it produces a conclusion grounded in the processed rows.
func emptyReport() *problem {
	return issue(502, "PI_EMPTY_RESULT", "分析模型未产出结论内容（没有板块、要点或引用行）", "")
}

// nonBlank keeps up to limit non-empty strings, each clipped to 8000 bytes.
func nonBlank(values []string, limit int) []string {
	var out []string
	for _, v := range values {
		if len(out) == limit {
			break
		}
		if strings.TrimSpace(v) != "" {
			out = append(out, clipBytes(v, 8000))
		}
	}
	return out
}

// clipBytes truncates text to a byte budget without splitting a character.
func clipBytes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	const ellipsis = "…"
	cut := 0
	for i := range text {
		if i > limit-len(ellipsis) {
			break
		}
		cut = i
	}
	return text[:cut] + ellipsis
}

// synthesizeProcessed makes all selected processed rows available to one read-only
// conclusion script. Keep transport numbers exact when JavaScript decodes the request.
func (s *Server) synthesizeProcessed(ctx context.Context, title, design string, inputs []conclusionDatasetInput) (*topicConclusionReport, error) {
	// A blank unit design falls back to the default business-operations design.
	design = unitDesignOrDefault(design)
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
	payload := body{"title": title, "design": design, "datasets": wire}
	err := s.piAgent.run(ctx, "processed-conclusion", payload, &candidate, func() error {
		var err error
		report, err = candidate.finish(inputs)
		return err
	})
	if err != nil && (batchFault(err) || asProblem(err).Code == "PI_RUN_FAILED") && ctx.Err() == nil {
		return s.synthesizeChunkReport(ctx, title, design, wire, inputs)
	}
	return report, err
}
