package platform

import (
	"context"
	_ "embed"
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
	ID      string            `json:"id"`
	Values  map[string]string `json:"values"`
	Partial bool              `json:"partial,omitempty"`
}

type topicConclusionInput struct {
	Sources  []topicConclusionSource
	Evidence map[string]topicConclusionEvidence
}

type topicConclusionReport struct {
	Title    string                    `json:"title"`
	Sections []topicConclusionBlock    `json:"sections"`
	Evidence []topicConclusionEvidence `json:"evidence,omitempty"`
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
				input.Evidence[id] = topicConclusionEvidence{ID: id, Partial: partial, Values: map[string]string{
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

func (s *Server) produceTopicConclusions(ctx context.Context, title string, design serviceSkillDesign, skill string, sections []body) (report *topicConclusionReport, unitErr, topicErr error) {
	input := collectTopicConclusionInput(design.TopicDesign, sections)
	unitDesign := serviceSkillDesign{Units: design.Units}
	unitErr = s.applyBudgetConclusionSkill(ctx, unitDesign, skill, sections)
	if unitErr != nil && !recoverablePiFailure(unitErr) {
		return nil, unitErr, nil
	}
	reportCtx, cancel := context.WithTimeout(ctx, 44*time.Second)
	defer cancel()
	report, topicErr = s.synthesizeTopicConclusion(reportCtx, title, design.TopicDesign, input)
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

func (report *topicConclusionReport) resolve(evidence map[string]topicConclusionEvidence) bool {
	if len(report.Sections) == 0 || len(report.Sections) > 10 || len(report.Evidence) != 0 {
		return false
	}
	var sources []topicConclusionEvidence
	seen := map[string]bool{}
	metricCount := 0
	plain := func(text string) bool {
		return strings.IndexFunc(text, unicode.IsDigit) < 0 && !strings.ContainsAny(text, "{}<>")
	}
	resolve := func(text *string, limit int) bool {
		raw := strings.TrimSpace(*text)
		if raw == "" || len(raw) > limit {
			return false
		}
		matches := topicEvidenceRef.FindAllStringSubmatchIndex(raw, -1)
		var formatted strings.Builder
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
			formatted.WriteString(raw[previous:match[0]])
			formatted.WriteString(value)
			previous = match[1]
		}
		if !plain(raw[previous:]) {
			return false
		}
		formatted.WriteString(raw[previous:])
		*text = formatted.String()
		return true
	}
	if !resolve(&report.Title, 240) {
		return false
	}
	metricCount = 0
	for i := range report.Sections {
		block := &report.Sections[i]
		if !resolve(&block.Heading, 180) {
			return false
		}
		switch block.Layout {
		case "paragraphs", "bullets":
			if len(block.Items) == 0 || len(block.Items) > 12 || len(block.Columns) != 0 || len(block.Rows) != 0 {
				return false
			}
			for j := range block.Items {
				if !resolve(&block.Items[j], 900) {
					return false
				}
			}
		case "table":
			if len(block.Items) != 0 || len(block.Columns) < 2 || len(block.Columns) > 8 || len(block.Rows) == 0 || len(block.Rows) > 16 {
				return false
			}
			for j := range block.Columns {
				if !resolve(&block.Columns[j], 180) {
					return false
				}
			}
			for _, row := range block.Rows {
				if len(row) != len(block.Columns) {
					return false
				}
				for j := range row {
					if !resolve(&row[j], 500) {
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
