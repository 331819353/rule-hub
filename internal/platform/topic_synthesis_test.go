package platform

import (
	"context"
	"strings"
	"testing"
)

// A unit without rows is reported as missing without a model call, and the
// topic is not blocked by it.
func TestWriteUnitConclusionsMarksUnitsWithoutRowsMissing(t *testing.T) {
	s := &Server{}
	units := []topicUnitConclusion{
		{Unit: "空单元", Status: unitStatusComplete, inputs: []conclusionDatasetInput{{Rows: []body{}}}},
		{Unit: "未配置", Status: unitStatusPartial},
	}
	if err := s.writeUnitConclusions(context.Background(), units); err != nil {
		t.Fatal(err)
	}
	for _, unit := range units {
		if unit.Status != unitStatusMissing || unit.Report != nil {
			t.Fatalf("unit %q = %+v, want missing without report", unit.Unit, unit)
		}
	}
}

// Without any unit conclusion there is nothing to synthesize and no model call.
func TestSynthesizeTopicFromUnitsWithoutConclusions(t *testing.T) {
	s := &Server{}
	report, err := s.synthesizeTopicFromUnits(context.Background(), "主题", "设计", []topicUnitConclusion{{Unit: "a", Status: unitStatusMissing}})
	if err != nil || report != nil {
		t.Fatalf("report=%v err=%v, want nil/nil", report, err)
	}
}

// A single unit without its own topic design is the topic conclusion as is.
func TestSynthesizeTopicFromSingleUnitReusesUnitReport(t *testing.T) {
	s := &Server{}
	unitReport := &topicConclusionReport{Title: "单元", Sections: []topicConclusionBlock{{Heading: "h", Layout: "bullets", Items: []string{"x"}}}}
	report, err := s.synthesizeTopicFromUnits(context.Background(), "主题", "", []topicUnitConclusion{{Unit: "a", Status: unitStatusComplete, Report: unitReport}})
	if err != nil || report != unitReport {
		t.Fatalf("report=%v err=%v, want the unit report", report, err)
	}
}

func TestTopicSynthesisRequestNumbersUnitsAndEvidence(t *testing.T) {
	units := []topicUnitConclusion{
		{Unit: "销售", Status: unitStatusComplete, design: "看销售", Report: &topicConclusionReport{Title: "销售结论",
			Evidence: []topicConclusionEvidence{{ID: "d1.1", SectionCode: "s1", Data: body{"amount": "10"}, Values: map[string]string{"dataset": "订单"}}}}},
		{Unit: "库存", Status: unitStatusMissing, Notes: []string{"无数据"}},
	}
	wire, evidence := topicSynthesisRequest(units)
	if len(wire) != 2 || wire[0].ID != "u1" || wire[1].ID != "u2" || wire[1].Conclusion != nil || wire[1].Status != unitStatusMissing {
		t.Fatalf("unexpected wire: %+v", wire)
	}
	if got := wire[0].Conclusion.Evidence; len(got) != 1 || got[0].ID != "u1.e1" || got[0].Dataset != "订单" {
		t.Fatalf("unexpected evidence: %+v", got)
	}
	if evidence["u1.e1"].SectionCode != "s1" {
		t.Fatalf("evidence index not resolved: %+v", evidence)
	}
}

func TestTopicSynthesisFinishToleratesPresentationAndResolvesEvidence(t *testing.T) {
	evidence := map[string]topicConclusionEvidence{"u1.e1": {ID: "d1.1", SectionCode: "s1"}}
	candidate := topicSynthesisCandidate{
		Title: " 经营综合结论 ",
		Sections: []topicConclusionBlock{
			{Heading: "", Layout: "bullets", Items: []string{"无标题的板块被丢弃"}},
			{Heading: "主要发现", Layout: "bullets", Items: []string{"销售增长，库存缺数据"}},
			{Heading: "空表", Layout: "table"},
		},
		References: []string{"u1.e1", "u9", "u2"},
		Tones:      map[string]string{"/sections/0/items/0": "warning", "/sections/5/items/0": "info", "/title": "unknown"},
	}
	report, err := candidate.finish(evidence, 2)
	if err != nil {
		t.Fatal(err)
	}
	if report.Title != "经营综合结论" || len(report.Sections) != 1 || report.Sections[0].Heading != "主要发现" {
		t.Fatalf("unexpected sections: %+v", report)
	}
	if len(report.Evidence) != 1 || report.Evidence[0].SectionCode != "s1" {
		t.Fatalf("unexpected evidence: %+v", report.Evidence)
	}
	if len(report.StyledText) != 1 || report.StyledText["/sections/0/items/0"][0].Tone != "warning" {
		t.Fatalf("unexpected styles: %+v", report.StyledText)
	}
}

func TestTopicSynthesisFinishRejectsOnlyReportWithoutTitleOrContent(t *testing.T) {
	block := []topicConclusionBlock{{Heading: "h", Layout: "paragraphs", Items: []string{"x"}}}
	for name, candidate := range map[string]topicSynthesisCandidate{
		"no title":    {Sections: block, References: []string{"u1"}},
		"no sections": {Title: "t", References: []string{"u1"}},
	} {
		if _, err := candidate.finish(nil, 2); err == nil {
			t.Errorf("%s: want invalid output", name)
		}
	}
	// The synthesis is written from the unit conclusions: an unknown citation,
	// an overlong title or a ragged table no longer discards it.
	loose := topicSynthesisCandidate{Title: strings.Repeat("长", 300), References: []string{"u3", "x"},
		Sections: append(block, topicConclusionBlock{Heading: "表", Layout: "table", Columns: []string{"a", "b"}, Rows: [][]string{{"1"}, {"1", "2", "3"}}})}
	r, err := loose.finish(nil, 2)
	if err != nil || len(r.Title) > 400 || len(r.Sections) != 2 || r.Sections[1].Rows[0][1] != "—" || len(r.Sections[1].Rows[1]) != 2 {
		t.Fatalf("want a normalized report, got %+v (%v)", r, err)
	}
}

func TestUnitStatusFor(t *testing.T) {
	if got := unitStatusFor([]conclusionDatasetInput{{}}, true); got != unitStatusComplete {
		t.Fatalf("got %s", got)
	}
	if got := unitStatusFor([]conclusionDatasetInput{{Partial: true}}, true); got != unitStatusPartial {
		t.Fatalf("got %s", got)
	}
	if got := unitStatusFor(nil, false); got != unitStatusPartial {
		t.Fatalf("got %s", got)
	}
}
