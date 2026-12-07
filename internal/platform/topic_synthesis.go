package platform

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
)

// Unit status values passed to the topic writer. Anything other than complete
// is reported as a limitation in the topic conclusion instead of blocking it.
const (
	unitStatusComplete = "complete"
	unitStatusPartial  = "partial"
	unitStatusMissing  = "missing"
	unitStatusFailed   = "failed"
)

// The topic writer sees a bounded digest of each unit's evidence, never the
// full processed rows. The unit conclusion itself already carries the numbers.
const maxSynthesisEvidencePerUnit = 40

// topicUnitConclusion is one analysis unit's outcome as seen by the topic layer:
// the unit's own conclusion (if any) plus how complete the data behind it was.
type topicUnitConclusion struct {
	SectionCode string                 `json:"sectionCode"`
	Unit        string                 `json:"unit"`
	Status      string                 `json:"status"`
	Notes       []string               `json:"notes,omitempty"`
	Report      *topicConclusionReport `json:"conclusion,omitempty"`
	// Failures lists datasets left out of this unit, with the reason.
	Failures []datasetFailure `json:"failedDatasets,omitempty"`
	design   string
	inputs   []conclusionDatasetInput
	// analysis, when set, writes the unit conclusion from raw rows with the
	// unit-analysis agent instead of from processed datasets.
	analysis *unitAnalysisJob
}

// topicSynthesisUnit is the wire form sent to the Pi topic-synthesis operation.
type topicSynthesisUnit struct {
	ID         string                    `json:"id"`
	Unit       string                    `json:"unit"`
	Status     string                    `json:"status"`
	Notes      []string                  `json:"notes,omitempty"`
	Design     string                    `json:"design,omitempty"`
	Conclusion *topicSynthesisConclusion `json:"conclusion,omitempty"`
}

type topicSynthesisConclusion struct {
	Title    string                   `json:"title"`
	Sections []topicConclusionBlock   `json:"sections"`
	Evidence []topicSynthesisEvidence `json:"evidence,omitempty"`
}

type topicSynthesisEvidence struct {
	ID      string `json:"id"`
	Dataset string `json:"dataset,omitempty"`
	Data    any    `json:"data,omitempty"`
}

// topicSynthesisCandidate is the writer's normalized output. References point
// at unit ids ("u1") or unit evidence ids ("u1.e2") from the request.
type topicSynthesisCandidate struct {
	Title      string                 `json:"title"`
	Sections   []topicConclusionBlock `json:"sections"`
	References []string               `json:"references"`
	Tones      map[string]string      `json:"tones,omitempty"`
}

// writeUnitConclusions produces every unit's conclusion concurrently from its
// own datasets, design and rules: raw rows through the analysis agent when the
// unit carries an analysis job, otherwise its processed datasets. A unit without rows is marked
// missing; a unit whose writer fails is marked failed. Neither stops the others.
// Only a cancelled context is returned as an error.
func (s *Server) writeUnitConclusions(ctx context.Context, units []topicUnitConclusion) error {
	var wg sync.WaitGroup
	for i := range units {
		unit := &units[i]
		hasRows := slices.ContainsFunc(unit.inputs, func(d conclusionDatasetInput) bool { return len(d.Rows) > 0 })
		if unit.analysis != nil {
			hasRows = unit.analysis.hasRows()
		}
		if !hasRows {
			if unit.Status != unitStatusFailed {
				unit.Status = unitStatusMissing
			}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			var report *topicConclusionReport
			var err error
			if unit.analysis != nil {
				report, err = s.runUnitAnalysis(ctx, unit.analysis)
			} else {
				// Each call gets its own copy: synthesizeProcessed assigns ordinal IDs.
				report, err = s.synthesizeProcessed(ctx, unit.Unit, unit.design, slices.Clone(unit.inputs))
			}
			switch {
			case err != nil:
				unit.Status = unitStatusFailed
				unit.Notes = append(unit.Notes, "该单元结论本次未能生成。")
			case report == nil:
				unit.Notes = append(unit.Notes, "该单元在本次数据中没有符合规则的发现。")
			default:
				unit.Report = report
			}
		}()
	}
	wg.Wait()
	return ctx.Err()
}

// recoverableConclusionFailure reports a model failure after which the
// already written unit conclusions are still returned.
func recoverableConclusionFailure(err error) bool {
	var p *problem
	return recoverablePiFailure(err) || errors.As(err, &p) && p.Code == "PI_INPUT_TOO_LARGE"
}

// unitStatusFor derives the status that the topic layer reports for a unit from
// the completeness of its datasets.
func unitStatusFor(inputs []conclusionDatasetInput, complete bool) string {
	if !complete {
		return unitStatusPartial
	}
	if slices.ContainsFunc(inputs, func(d conclusionDatasetInput) bool { return d.Partial }) {
		return unitStatusPartial
	}
	return unitStatusComplete
}

// synthesizeTopicFromUnits writes the topic conclusion from the topic design and
// the units' conclusions. It returns nil when no unit produced a conclusion.
// With a single unit and no separate topic design, the unit's report is the
// topic conclusion and no extra model call is made.
func (s *Server) synthesizeTopicFromUnits(ctx context.Context, title, topicDesign string, units []topicUnitConclusion) (*topicConclusionReport, error) {
	written := 0
	var only *topicUnitConclusion
	for i := range units {
		if units[i].Report != nil {
			written++
			only = &units[i]
		}
	}
	if written == 0 {
		return nil, nil
	}
	if len(units) == 1 && (strings.TrimSpace(topicDesign) == "" || topicDesign == only.design) {
		return only.Report, nil
	}
	if s.piAgent == nil {
		return nil, issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用主题结论服务", "")
	}
	wire, evidence := topicSynthesisRequest(units)
	var candidate topicSynthesisCandidate
	var report *topicConclusionReport
	// The single-unit shortcut above uses the author's text; a blank topic
	// design otherwise falls back to the default operations synthesis.
	request := body{"title": title, "topicDesign": topicDesignOrDefault(topicDesign), "units": wire}
	err := s.piAgent.run(ctx, "topic-synthesis", request, &candidate, func() error {
		var err error
		report, err = candidate.finish(evidence, len(wire))
		return err
	})
	if err != nil {
		return nil, err
	}
	return report, nil
}

// topicSynthesisRequest assigns stable ids to units ("u1") and their evidence
// ("u1.e1") and returns the evidence index used to resolve the writer's citations.
func topicSynthesisRequest(units []topicUnitConclusion) ([]topicSynthesisUnit, map[string]topicConclusionEvidence) {
	wire := make([]topicSynthesisUnit, 0, len(units))
	evidence := map[string]topicConclusionEvidence{}
	for i, unit := range units {
		id := fmt.Sprintf("u%d", i+1)
		item := topicSynthesisUnit{ID: id, Unit: unit.Unit, Status: unit.Status, Notes: unit.Notes, Design: truncateRunes(unitDesignOrDefault(unit.design), 2000)}
		if unit.Report != nil {
			conclusion := &topicSynthesisConclusion{Title: unit.Report.Title, Sections: unit.Report.Sections}
			for j, e := range unit.Report.Evidence {
				if j >= maxSynthesisEvidencePerUnit {
					break
				}
				ref := fmt.Sprintf("%s.e%d", id, j+1)
				var data any = e.Data
				if len(e.Data) == 0 {
					data = e.Values
				}
				conclusion.Evidence = append(conclusion.Evidence, topicSynthesisEvidence{ID: ref, Dataset: e.Values["dataset"], Data: data})
				evidence[ref] = e
			}
			item.Conclusion = conclusion
		}
		wire = append(wire, item)
	}
	return wire, evidence
}

// truncateRunes keeps the topic request bounded without splitting a character.
func truncateRunes(text string, limit int) string {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit]) + "…"
}

// finish re-checks the writer's report on the platform side. Like the Pi-side
// validator it tolerates presentation details (clips an overlong title, pads
// or cuts ragged table rows, drops empty blocks, unknown styles and unknown
// references) and only rejects a report without title or content. The report
// is written from the unit conclusions, so a missing citation is not fatal.
func (c topicSynthesisCandidate) finish(evidence map[string]topicConclusionEvidence, units int) (*topicConclusionReport, error) {
	title := strings.TrimSpace(c.Title)
	if title == "" {
		return nil, invalidPiOutput()
	}
	title = clipBytes(title, 400)
	report := &topicConclusionReport{Method: "unit-conclusions", Title: title}
	texts := map[string]string{"/title": title}
	for _, block := range c.Sections {
		if len(report.Sections) >= 10 {
			break
		}
		block.Heading = strings.TrimSpace(block.Heading)
		if block.Heading == "" {
			continue
		}
		path := fmt.Sprintf("/sections/%d", len(report.Sections))
		switch block.Layout {
		case "table":
			if len(block.Columns) == 0 || len(block.Rows) == 0 {
				continue
			}
			for j, row := range block.Rows {
				// Pad a short row and cut a long one so a ragged table still renders.
				fitted := make([]string, len(block.Columns))
				for k := range fitted {
					fitted[k] = "—"
					if k < len(row) && strings.TrimSpace(row[k]) != "" {
						fitted[k] = row[k]
					}
				}
				block.Rows[j], row = fitted, fitted
				for k, cell := range row {
					texts[fmt.Sprintf("%s/rows/%d/%d", path, j, k)] = cell
				}
			}
			for j, label := range block.Columns {
				texts[fmt.Sprintf("%s/columns/%d", path, j)] = label
			}
			block.Items = nil
		case "paragraphs", "bullets":
			if len(block.Items) == 0 {
				continue
			}
			for j, item := range block.Items {
				texts[fmt.Sprintf("%s/items/%d", path, j)] = item
			}
			block.Columns, block.Rows = nil, nil
		default:
			continue
		}
		texts[path+"/heading"] = block.Heading
		report.Sections = append(report.Sections, block)
	}
	if len(report.Sections) == 0 {
		return nil, invalidPiOutput()
	}
	for _, ref := range c.References {
		if e, ok := evidence[ref]; ok {
			if !slices.ContainsFunc(report.Evidence, func(x topicConclusionEvidence) bool { return x.ID == e.ID && x.SectionCode == e.SectionCode }) {
				report.Evidence = append(report.Evidence, e)
			}
		}
	}
	for path, tone := range c.Tones {
		if texts[path] != "" && slices.Contains([]string{"emphasis", "info", "warning", "critical", "met", "below"}, tone) {
			report.setStyledText(path, []conclusionPart{{Text: texts[path], Tone: tone}})
		}
	}
	return report, nil
}
