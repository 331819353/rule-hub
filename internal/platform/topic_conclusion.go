package platform

import "strings"

// conclusionPart is one styled run of conclusion text. Text remains available
// for plain-text consumers; rich clients render the tone.
type conclusionPart struct {
	Text       string `json:"text"`
	Tone       string `json:"tone,omitempty"`
	EvidenceID string `json:"evidenceId,omitempty"`
	Field      string `json:"field,omitempty"`
}

// partsText joins the plain text of styled runs.
func partsText(parts []conclusionPart) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

// hasStyledText reports whether any run carries a tone.
func hasStyledText(parts []conclusionPart) bool {
	for _, p := range parts {
		if p.Tone != "" {
			return true
		}
	}
	return false
}

// topicConclusionEvidence is one verified record a conclusion cites.
type topicConclusionEvidence struct {
	ID               string            `json:"id"`
	DatasetID        string            `json:"datasetId,omitempty"`
	SectionCode      string            `json:"sectionCode,omitempty"`
	Row              int               `json:"row,omitempty"`
	Data             body              `json:"data,omitempty"`
	SourceDatasetIDs []string          `json:"sourceDatasetIds,omitempty"`
	Values           map[string]string `json:"values"`
	Partial          bool              `json:"partial,omitempty"`
}

// topicConclusionReport is a unit or topic conclusion: a title, laid-out
// sections, the evidence it cites and optional styled runs per text path.
type topicConclusionReport struct {
	Method     string                      `json:"method,omitempty"`
	Title      string                      `json:"title"`
	Sections   []topicConclusionBlock      `json:"sections"`
	Evidence   []topicConclusionEvidence   `json:"evidence,omitempty"`
	StyledText map[string][]conclusionPart `json:"styledText,omitempty"`
}

type topicConclusionBlock struct {
	Heading string     `json:"heading"`
	Layout  string     `json:"layout"`
	Items   []string   `json:"items,omitempty"`
	Columns []string   `json:"columns,omitempty"`
	Rows    [][]string `json:"rows,omitempty"`
}

// setStyledText attaches styled runs to a text path when any run has a tone.
func (report *topicConclusionReport) setStyledText(path string, parts []conclusionPart) {
	if !hasStyledText(parts) {
		return
	}
	if report.StyledText == nil {
		report.StyledText = map[string][]conclusionPart{}
	}
	report.StyledText[path] = parts
}
