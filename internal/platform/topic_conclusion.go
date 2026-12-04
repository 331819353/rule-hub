package platform

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"rulehub/internal/dbconnection"
)

//go:embed service_skills/topic-conclusion-v1.md
var topicConclusionInstructions string

type topicConclusionSource struct {
	ID              string     `json:"id"`
	Unit            string     `json:"unit"`
	Name            string     `json:"name"`
	Grain           string     `json:"grain"`
	Partial         bool       `json:"partial,omitempty"`
	UnitConclusions []string   `json:"unitConclusions"`
	Rows            [][]string `json:"rows"`
	output          body
}

type topicConclusionEvidence struct {
	ID               string            `json:"id"`
	DatasetID        string            `json:"datasetId,omitempty"`
	SectionCode      string            `json:"sectionCode,omitempty"`
	Row              int               `json:"row,omitempty"`
	Data             body              `json:"data,omitempty"`
	SourceDatasetIDs []string          `json:"sourceDatasetIds,omitempty"`
	Values           map[string]string `json:"values"`
	tones            map[string]string
	Partial          bool `json:"partial,omitempty"`
}

type topicConclusionInput struct {
	Oversized bool
	Sources   []topicConclusionSource
	Evidence  map[string]topicConclusionEvidence
}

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

// Collect the checked groups before the unit skill turns them into conclusions.
func collectTopicConclusionInput(design string, sections []body) topicConclusionInput {
	input := topicConclusionInput{Evidence: map[string]topicConclusionEvidence{}}
	if strings.TrimSpace(design) == "" {
		return input
	}
	// A lower bound detects oversized detail before building evidence maps for
	// every channel. The Pi client also checks the exact encoded request size.
	size := 0
measure:
	for _, section := range sections {
		for _, dataset := range section["datasets"].([]body) {
			for _, group := range dataset["groups"].([]dbconnection.BudgetAggregate) {
				size += 32 + len(group.Period) + len(group.Channel) + len(group.Actual) + len(group.Budget) + len(group.Gap) + len(group.Through)
				if size > piInputLimit {
					input.Oversized = true
					break measure
				}
			}
		}
	}
	for _, section := range sections {
		unit, _ := section["title"].(string)
		for _, dataset := range section["datasets"].([]body) {
			groups := dataset["groups"].([]dbconnection.BudgetAggregate)
			if len(groups) == 0 {
				continue
			}
			partial, _ := dataset["partial"].(bool)
			source := topicConclusionSource{
				ID: "d" + strconv.Itoa(len(input.Sources)+1), Unit: unit,
				Name: dataset["name"].(string), Grain: dataset["grain"].(string), Partial: partial, output: dataset,
			}
			for _, group := range groups {
				if input.Oversized && (group.Period != "" || group.Channel != "") {
					continue
				}
				id := "r" + strconv.Itoa(len(input.Evidence)+1)
				rate := "不适用"
				if group.Attainment != nil {
					rate = scaledBudgetValue(*group.Attainment) + "%"
				}
				status := "已达标"
				if strings.HasPrefix(group.Gap, "-") {
					status = "未达标"
				}
				actual, budget, gap := scaledBudgetValue(group.Actual), scaledBudgetValue(group.Budget), scaledBudgetValue(group.Gap)
				count := strconv.Itoa(group.Rows)
				source.Rows = append(source.Rows, []string{id, group.Period, group.Channel, actual, budget, gap, rate, status, group.Through, count})
				grain := "日度"
				if source.Grain == "month" {
					grain = "月度"
				}
				colored, _ := dataset["gapColors"].(bool)
				var tones map[string]string
				if colored {
					tones = make(map[string]string, 3)
					for _, field := range []string{"budgetGap", "budgetStatus", "attainmentRate"} {
						tones[field] = budgetTone(true, group, field)
					}
				}
				input.Evidence[id] = topicConclusionEvidence{ID: id, Partial: partial, tones: tones, Values: map[string]string{
					"unit": unit, "dataset": source.Name, "grain": grain, "period": resultValue(group.Period, "全部期间"),
					"channel": resultValue(group.Channel, "全部渠道"), "netRevenue": actual, "budgetRevenue": budget,
					"budgetGap": gap, "attainmentRate": rate, "budgetStatus": status,
					"dataThrough": resultValue(group.Through, "未提供截止日"), "sourceRowCount": count,
				}}
			}
			input.Sources = append(input.Sources, source)
		}
	}
	return input
}

func resultValue(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// Optional narration and layout may fall back to verified presentation.
// A mandatory calculation keeps its own size and verification errors.
func recoverableBudgetPresentationFailure(err error) bool {
	var p *problem
	return recoverablePiFailure(err) || errors.As(err, &p) && p.Code == "PI_INPUT_TOO_LARGE"
}

func (input topicConclusionInput) verifiedSummary(title string) *topicConclusionReport {
	report := &topicConclusionReport{Title: title, Method: "verified-summary"}
	block := topicConclusionBlock{Heading: "已核验的数据集汇总", Layout: "table",
		Columns: []string{"单元", "数据集", "净收入", "预算收入", "预算差额", "达成率", "核对行数"}}
	for _, source := range input.Sources {
		for _, row := range source.Rows {
			if row[1] != "" || row[2] != "" {
				continue
			}
			record := input.Evidence[row[0]]
			block.Rows = append(block.Rows, []string{source.Unit, source.Name, row[3], row[4], row[5], row[6], row[9]})
			for column, field := range []string{"budgetGap", "attainmentRate"} {
				if tone := record.tones[field]; tone != "" {
					report.setStyledText(fmt.Sprintf("/sections/0/rows/%d/%d", len(block.Rows)-1, column+4), []conclusionPart{{Text: record.Values[field], Tone: tone, EvidenceID: record.ID, Field: field}})
				}
			}
			report.Evidence = append(report.Evidence, record)
			break
		}
	}
	if len(block.Rows) == 0 {
		return nil
	}
	report.Sections = []topicConclusionBlock{block}
	return report
}

func (s *Server) produceTopicConclusions(ctx context.Context, title string, design serviceSkillDesign, skill string, sections []body) (report *topicConclusionReport, unitErr, topicErr error) {
	input := collectTopicConclusionInput(design.TopicDesign, sections)
	unitDesign := serviceSkillDesign{Units: design.Units}
	unitErr = s.applyBudgetConclusionSkill(ctx, unitDesign, skill, sections)
	if unitErr != nil && !recoverableBudgetPresentationFailure(unitErr) {
		return nil, unitErr, nil
	}
	if input.Oversized {
		return input.verifiedSummary(title), unitErr, nil
	}
	// The Pi client caps this stage and honors the overall preview deadline.
	// A shorter, separate timer would interrupt the writer during its own review.
	report, topicErr = s.synthesizeTopicConclusion(ctx, title, design.TopicDesign, input)
	var problem *problem
	if errors.As(topicErr, &problem) && problem.Code == "PI_INPUT_TOO_LARGE" {
		return input.verifiedSummary(title), unitErr, nil
	}
	return report, unitErr, topicErr
}

func (s *Server) synthesizeTopicConclusion(ctx context.Context, title, design string, input topicConclusionInput) (*topicConclusionReport, error) {
	if len(input.Sources) == 0 {
		return nil, nil
	}
	if s.piAgent == nil {
		return nil, issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用主题结论服务", "")
	}
	for i := range input.Sources {
		source := &input.Sources[i]
		source.UnitConclusions = []string{}
		for _, conclusion := range source.output["conclusions"].([]body) {
			if summary, _ := conclusion["summary"].(string); summary != "" {
				source.UnitConclusions = append(source.UnitConclusions, summary)
			}
		}
	}
	request := body{"title": title, "topicDesign": design, "instructions": topicConclusionInstructions, "datasets": input.Sources}
	var report topicConclusionReport
	if err := s.piAgent.run(ctx, "topic-conclusion", request, &report, func() error {
		if !report.resolve(input.Evidence) {
			return invalidPiOutput()
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return &report, nil
}

var topicEvidenceRef = regexp.MustCompile(`\{\{(r[1-9][0-9]*)\.([A-Za-z]+)\}\}`)

// A month label alone suggests a full reporting month. Preserve the actual
// cutoff from the referenced record when it falls before that month's end.
func partialMonthCutoff(record topicConclusionEvidence) string {
	if record.Values["grain"] != "月度" {
		return ""
	}
	month, err := time.Parse("2006-01", record.Values["period"])
	if err != nil {
		return ""
	}
	through := record.Values["dataThrough"]
	day, err := time.Parse(time.DateOnly, through)
	if err != nil || day.Before(month) || !day.Before(month.AddDate(0, 1, -1)) {
		return ""
	}
	return through
}

func (report *topicConclusionReport) setStyledText(path string, parts []conclusionPart) {
	if !hasStyledText(parts) {
		return
	}
	if report.StyledText == nil {
		report.StyledText = map[string][]conclusionPart{}
	}
	report.StyledText[path] = parts
}

func (report *topicConclusionReport) resolve(evidence map[string]topicConclusionEvidence) bool {
	if report.Method != "" || report.StyledText != nil || len(report.Sections) == 0 || len(report.Sections) > 10 || len(report.Evidence) != 0 {
		return false
	}
	var sources []topicConclusionEvidence
	seen := map[string]bool{}
	type coverage struct{ unit, dataset, cutoff string }
	qualifiedCutoffs := map[coverage]bool{}
	metricCount := 0
	plain := func(text string) bool {
		return strings.IndexFunc(text, unicode.IsDigit) < 0 && !strings.ContainsAny(text, "{}<>")
	}
	resolve := func(text *string, limit int, path string) bool {
		raw := strings.TrimSpace(*text)
		if raw == "" || len(raw) > limit {
			return false
		}
		matches := topicEvidenceRef.FindAllStringSubmatchIndex(raw, -1)
		var parts []conclusionPart
		previous := 0
		for _, match := range matches {
			if !plain(raw[previous:match[0]]) {
				return false
			}
			id, field := raw[match[2]:match[3]], raw[match[4]:match[5]]
			record := evidence[id]
			value, known := record.Values[field]
			if !known {
				return false
			}
			switch field {
			case "netRevenue", "budgetRevenue", "budgetGap", "attainmentRate", "budgetStatus", "sourceRowCount":
				metricCount++
			}
			if !seen[id] {
				seen[id] = true
				sources = append(sources, record)
			}
			if literal := raw[previous:match[0]]; literal != "" {
				parts = append(parts, conclusionPart{Text: literal})
			}
			parts = append(parts, conclusionPart{Text: value, Tone: record.tones[field], EvidenceID: id, Field: field})
			if field == "period" && path != "/title" {
				cutoff := partialMonthCutoff(record)
				key := coverage{record.Values["unit"], record.Values["dataset"], cutoff}
				if cutoff != "" && !qualifiedCutoffs[key] {
					if !strings.Contains(raw, "{{"+id+".dataThrough}}") {
						parts = append(parts, conclusionPart{Text: "（截至 "},
							conclusionPart{Text: cutoff, EvidenceID: id, Field: "dataThrough"}, conclusionPart{Text: "）"})
					}
					qualifiedCutoffs[key] = true
				}
			}
			previous = match[1]
		}
		if !plain(raw[previous:]) {
			return false
		}
		if literal := raw[previous:]; literal != "" {
			parts = append(parts, conclusionPart{Text: literal})
		}
		*text = partsText(parts)
		report.setStyledText(path, parts)
		return true
	}
	if !resolve(&report.Title, 240, "/title") {
		return false
	}
	metricCount = 0
	for i := range report.Sections {
		block := &report.Sections[i]
		if !resolve(&block.Heading, 180, fmt.Sprintf("/sections/%d/heading", i)) {
			return false
		}
		switch block.Layout {
		case "paragraphs", "bullets":
			if len(block.Items) == 0 || len(block.Items) > 12 || len(block.Columns) != 0 || len(block.Rows) != 0 {
				return false
			}
			for j := range block.Items {
				if !resolve(&block.Items[j], 900, fmt.Sprintf("/sections/%d/items/%d", i, j)) {
					return false
				}
			}
		case "table":
			if len(block.Items) != 0 || len(block.Columns) < 2 || len(block.Columns) > 8 || len(block.Rows) == 0 || len(block.Rows) > 16 {
				return false
			}
			for j := range block.Columns {
				if !resolve(&block.Columns[j], 180, fmt.Sprintf("/sections/%d/columns/%d", i, j)) {
					return false
				}
			}
			for n, row := range block.Rows {
				if len(row) != len(block.Columns) {
					return false
				}
				for _, cell := range row {
					for _, match := range topicEvidenceRef.FindAllStringSubmatch(cell, -1) {
						if match[2] == "dataThrough" {
							record := evidence[match[1]]
							qualifiedCutoffs[coverage{record.Values["unit"], record.Values["dataset"], partialMonthCutoff(record)}] = true
						}
					}
				}
				for j := range row {
					if !resolve(&row[j], 500, fmt.Sprintf("/sections/%d/rows/%d/%d", i, n, j)) {
						return false
					}
				}
			}
		default:
			return false
		}
	}
	if metricCount == 0 {
		return false
	}
	report.Evidence = sources
	return true
}
