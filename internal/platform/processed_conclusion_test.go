package platform

import (
	"strings"
	"testing"
)

// Presentation problems in a unit report are normalized; only a missing title
// or a report without content fail. Invalid citations are dropped, and a report
// without a usable one cites the first processed row.
func TestUnitReportNormalizesPresentationAndCitations(t *testing.T) {
	inputs := []conclusionDatasetInput{{ID: "d1", Dataset: "sales", Name: "销售", Rows: []body{{"total": "210"}, {"total": "90"}}}}
	candidate := processedReportCandidate{
		Title: " 销售结论 ",
		Sections: []topicConclusionBlock{
			{Heading: "", Layout: "bullets", Items: []string{"无标题的板块被略过"}},
			{Heading: "发现", Layout: "unknown", Items: []string{"合计 210", " "}},
			{Heading: "明细", Layout: "table", Columns: []string{"种类", "金额"}, Rows: [][]string{{"a", "210", "多余"}, {"b"}, {"", ""}}},
			{Heading: "空表", Layout: "table", Columns: []string{"种类"}},
		},
		References: []processedCitation{{"d1", 1}, {"d1", 1}, {"d1", 2}},
		Tones:      map[string]string{"/sections/0/items/0": "warning", "/sections/9/items/0": "info", "/title": "glow"},
	}
	report, err := candidate.finish(inputs)
	if err != nil {
		t.Fatal(err)
	}
	if report.Title != "销售结论" || len(report.Sections) != 2 || report.Sections[0].Layout != "paragraphs" ||
		len(report.Sections[0].Items) != 1 || len(report.Sections[1].Rows) != 2 || report.Sections[1].Rows[1][1] != "—" ||
		len(report.Sections[1].Rows[0]) != 2 || len(report.Evidence) != 2 || len(report.StyledText) != 1 {
		t.Fatalf("unexpected normalized report: %+v", report)
	}
	long := candidate
	long.Title = strings.Repeat("长", 300)
	if r, err := long.finish(inputs); err != nil || len(r.Title) > 400 {
		t.Fatalf("a long title must be clipped, got %d bytes (%v)", len(r.Title), err)
	}
	for name, bad := range map[string]processedReportCandidate{
		"no title":   {Sections: candidate.Sections, References: candidate.References},
		"no content": {Title: "t", Sections: candidate.Sections[:1], References: candidate.References},
	} {
		if _, err := bad.finish(inputs); err == nil {
			t.Errorf("%s: expected rejection", name)
		}
	}
	for name, loose := range map[string]processedReportCandidate{
		"no citation":    {Title: "t", Sections: candidate.Sections},
		"missing row":    {Title: "t", Sections: candidate.Sections, References: []processedCitation{{"d1", 9}}},
		"unknown source": {Title: "t", Sections: candidate.Sections, References: []processedCitation{{"d9", 1}}},
	} {
		r, err := loose.finish(inputs)
		if err != nil || len(r.Evidence) != 1 || r.Evidence[0].Row != 1 {
			t.Errorf("%s: want the first processed row cited, got %+v (%v)", name, r, err)
		}
	}
	mixed := processedReportCandidate{Title: "t", Sections: candidate.Sections, References: []processedCitation{{"d9", 1}, {"d1", 2}}}
	if r, err := mixed.finish(inputs); err != nil || len(r.Evidence) != 1 || r.Evidence[0].Row != 2 {
		t.Fatalf("an invalid citation is dropped and valid ones kept: %+v (%v)", r, err)
	}
	if r, err := (processedReportCandidate{Title: "无发现"}).finish(inputs); r != nil || asProblem(err).Code != "PI_EMPTY_RESULT" {
		t.Fatalf("an empty report is a failed attempt, not a conclusion: %+v (%v)", r, err)
	}
	if got := piValidationFeedback("processed-conclusion", emptyReport()); got != "report_empty" {
		t.Fatalf("an empty report must be retried with its own feedback, got %q", got)
	}
	// Without processed rows there is nothing to report on, and nothing to ask for.
	if r, err := (processedReportCandidate{Title: "无发现"}).finish([]conclusionDatasetInput{{ID: "d1", Dataset: "sales", Name: "销售"}}); r != nil || err != nil {
		t.Fatalf("no rows means no conclusion to write: %+v (%v)", r, err)
	}
}

// Several minutes of dataset processing must survive a failed last model call:
// the processed data is returned with the reason the conclusion is missing,
// instead of discarding the whole preview.
func TestConclusionFailureKeepsProcessedData(t *testing.T) {
	// A writer that answers with nothing is reported, not silently accepted.
	p := asProblem(emptyReport())
	message := conclusionFailureMessage(p)
	if p.Code != "PI_EMPTY_RESULT" || message == "" || message != p.Message {
		t.Fatalf("a failed conclusion must name its reason: %q (%+v)", message, p)
	}
	if recoverablePiFailure(p) {
		t.Fatal("an empty report is retried by the writer, not carried as a fallback")
	}
}
