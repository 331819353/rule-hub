package platform

import (
	"context"
	_ "embed"
	"strconv"
	"strings"

	"rulehub/internal/dbconnection"
)

const (
	budgetDataSkillID       = "oracle-budget-data@1"
	budgetConclusionSkillID = "oracle-budget-conclusions@1"
)

var serviceSkills = []body{
	{"id": budgetDataSkillID, "name": "预实差数据处理", "version": 1, "outputType": outputData},
	{"id": budgetConclusionSkillID, "name": "经营预实差结论", "version": 1, "outputType": outputConclusions},
}

//go:embed service_skills/budget-conclusions-v1.md
var budgetConclusionInstructions string

func (cfg *serviceConfig) pinOutputSkills(kind string) {
	if cfg.DataSkill == "" {
		cfg.DataSkill = budgetDataSkillID
	}
	if kind == "conclusion-services" && cfg.ConclusionSkill == "" {
		cfg.ConclusionSkill = budgetConclusionSkillID
	}
}

func (cfg serviceConfig) validateOutputSkills(kind string) error {
	if cfg.DataSkill != "" && (cfg.DataSkill != budgetDataSkillID || kind == "rule-services") {
		return badConfig("/config/dataSkill", "请选择可用的数据处理 Skill 版本")
	}
	if cfg.ConclusionSkill != "" && (cfg.ConclusionSkill != budgetConclusionSkillID || kind != "conclusion-services") {
		return badConfig("/config/conclusionSkill", "请选择可用的结论 Skill 版本")
	}
	return nil
}

func scaledBudgetValue(value string) string {
	if value == "" {
		return ""
	}
	sign := ""
	if strings.HasPrefix(value, "-") {
		sign = "-"
		value = value[1:]
	}
	if len(value) < 3 {
		value = strings.Repeat("0", 3-len(value)) + value
	}
	at := len(value) - 2
	return sign + value[:at] + "." + value[at:]
}

func budgetDataRecord(group dbconnection.BudgetAggregate) body {
	var rate any
	if group.Attainment != nil {
		rate = scaledBudgetValue(*group.Attainment)
	}
	return body{"level": budgetRecordLevel(group), "period": group.Period, "channel": group.Channel, "sourceRowCount": group.Rows,
		"netRevenue": scaledBudgetValue(group.Actual), "budgetRevenue": scaledBudgetValue(group.Budget),
		"budgetGap": scaledBudgetValue(group.Gap), "attainmentRate": rate, "dataThrough": group.Through}
}

type conclusionCandidate struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Summary string `json:"summary"`
}

type conclusionDataset struct {
	ID         string                `json:"datasetId"`
	Name       string                `json:"name"`
	Section    string                `json:"sectionCode"`
	Candidates []conclusionCandidate `json:"candidates"`
	output     body
	evidence   map[string]body
}

func packageConclusionEvidence(group body) (string, any) {
	rateText := func(group dbconnection.BudgetAggregate) string {
		if group.Attainment == nil {
			return "预算为零，达成率不适用"
		}
		return "达成率 " + scaledBudgetValue(*group.Attainment) + "%"
	}
	if pair, ok := group["evidence"].([]dbconnection.BudgetAggregate); ok {
		direction := map[string]string{"up": "上升", "flat": "持平", "down": "下降"}[group["direction"].(string)]
		text := pair[1].Channel + "在 " + pair[0].Period + " 和 " + pair[1].Period + " 的达成率" + direction +
			"，分别为 " + scaledBudgetValue(*pair[0].Attainment) + "% 和 " + scaledBudgetValue(*pair[1].Attainment) + "%。"
		return text, []body{budgetDataRecord(pair[0]), budgetDataRecord(pair[1])}
	}
	evidence := group["evidence"].(dbconnection.BudgetAggregate)
	if group["kind"] == "largestBudgetGap" {
		return evidence.Period + " 缺口最大的渠道为" + evidence.Channel + "，预算差额为 " +
			scaledBudgetValue(evidence.Gap) + "，" + rateText(evidence) + "。", budgetDataRecord(evidence)
	}
	prefix := ""
	if group["kind"] == "periodBudgetStatus" {
		prefix = evidence.Period + " "
	}
	return prefix + "净收入为 " + scaledBudgetValue(evidence.Actual) + "，预算差额为 " + scaledBudgetValue(evidence.Gap) +
		"，" + rateText(evidence) + "。", budgetDataRecord(evidence)
}

func buildConclusionInputs(sections []body, design serviceSkillDesign) []conclusionDataset {
	var inputs []conclusionDataset
	for _, section := range sections {
		code, _ := section["sectionCode"].(string)
		for _, dataset := range section["datasets"].([]body) {
			observations := dataset["conclusions"].([]body)
			if design.hasDesignFor(code) {
				observations = skillConclusionObservations(dataset["groups"].([]dbconnection.BudgetAggregate))
			}
			delete(dataset, "groups")
			dataset["conclusions"] = []body{}
			if len(observations) == 0 {
				continue
			}
			input := conclusionDataset{ID: strconv.Itoa(len(inputs) + 1), Name: dataset["name"].(string), Section: code,
				output: dataset, evidence: map[string]body{}}
			selected := observations
			if !design.hasDesignFor(code) && len(observations) > 13 {
				selected = append([]body{observations[0]}, observations[len(observations)-12:]...)
			}
			for i, observation := range selected {
				id := input.ID + "-" + strconv.Itoa(i+1)
				kind := observation["kind"].(string)
				summary, evidence := packageConclusionEvidence(observation)
				input.Candidates = append(input.Candidates, conclusionCandidate{id, kind, summary})
				input.evidence[id] = body{"kind": kind, "summary": summary, "evidence": evidence}
			}
			inputs = append(inputs, input)
		}
	}
	return inputs
}

func skillConclusionObservations(groups []dbconnection.BudgetAggregate) []body {
	observations := budgetConclusions(groups, budgetViews)
	if len(observations) == 0 {
		return observations
	}
	// Give each kind of supporting evidence its own window.
	recent := map[string][]body{"largestBudgetGap": {}, "attainmentTrend": {}}
	for _, item := range observations[1:] {
		kind := item["kind"].(string)
		recent[kind] = append(recent[kind], item)
	}
	selected := []body{observations[0]}
	for _, kind := range []string{"largestBudgetGap", "attainmentTrend"} {
		items := recent[kind]
		selected = append(selected, items[max(0, len(items)-12):]...)
	}
	periods := []dbconnection.BudgetAggregate{}
	for _, group := range groups {
		if group.Period != "" && group.Channel == "" {
			periods = append(periods, group)
		}
	}
	if len(periods) > 1 {
		for _, group := range periods[max(0, len(periods)-12):] {
			selected = append(selected, body{"kind": "periodBudgetStatus", "evidence": group})
		}
	}
	return selected
}

func selectPackageConclusions(inputs []conclusionDataset, selected []string) bool {
	if selected == nil || len(selected) > len(inputs)*3 {
		return false
	}
	owners := map[string]conclusionDataset{}
	conclusions := map[string][]body{}
	for _, input := range inputs {
		conclusions[input.ID] = []body{input.evidence[input.Candidates[0].ID]}
		for _, candidate := range input.Candidates {
			owners[candidate.ID] = input
		}
	}
	seen := map[string]bool{}
	for _, id := range selected {
		input, known := owners[id]
		if !known || seen[id] {
			return false
		}
		seen[id] = true
		if id == input.Candidates[0].ID {
			continue
		}
		if len(conclusions[input.ID]) >= 3 {
			return false
		}
		conclusions[input.ID] = append(conclusions[input.ID], input.evidence[id])
	}
	for _, input := range inputs {
		input.output["conclusions"] = conclusions[input.ID]
	}
	return true
}

func (s *Server) applyBudgetConclusionSkill(ctx context.Context, design serviceSkillDesign, skill string, sections []body) error {
	inputs := buildConclusionInputs(sections, design)
	if len(inputs) == 0 {
		return nil
	}
	// Install the verified totals before requesting any optional evidence.
	selectPackageConclusions(inputs, []string{})
	if s.piAgent == nil {
		return issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用结论服务", "")
	}
	var result struct {
		EvidenceIDs []string `json:"evidenceIds"`
	}
	request := body{"skill": skill, "instructions": budgetConclusionInstructions, "design": design, "datasets": inputs}
	return s.piAgent.run(ctx, "conclusions", request, &result, func() error {
		if !selectPackageConclusions(inputs, result.EvidenceIDs) {
			return invalidPiOutput()
		}
		return nil
	})
}
