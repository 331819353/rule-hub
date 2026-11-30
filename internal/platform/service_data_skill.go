package platform

import (
	"cmp"
	"context"
	_ "embed"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/dbconnection"
)

//go:embed service_skills/budget-data-v1.md
var budgetDataInstructions string

type serviceUnitDesign struct {
	SectionCode string `json:"sectionCode"`
	Title       string `json:"title"`
	Version     int    `json:"analysisUnitVersion"`
	Design      string `json:"analysisUnitDesign"`
}

type serviceSkillDesign struct {
	TopicDesign string              `json:"topicDesign"`
	Units       []serviceUnitDesign `json:"units"`
}

func (design serviceSkillDesign) hasDesignFor(section string) bool {
	return strings.TrimSpace(design.TopicDesign) != "" || slices.ContainsFunc(design.Units, func(unit serviceUnitDesign) bool {
		return unit.SectionCode == section && strings.TrimSpace(unit.Design) != ""
	})
}

type budgetDataTarget struct {
	ID      string   `json:"datasetId"`
	Section string   `json:"sectionCode"`
	Name    string   `json:"name"`
	Grain   string   `json:"grain"`
	Levels  []string `json:"availableLevels"`
	Views   []string `json:"defaultViews"`
	output  body
}

type budgetDataPlan struct {
	ID         string   `json:"datasetId"`
	FirstLevel string   `json:"firstLevel"`
	OrderBy    string   `json:"orderBy"`
	Views      []string `json:"views"`
}

func budgetRecordLevel(group dbconnection.BudgetAggregate) string {
	if group.Channel != "" {
		return "channel"
	}
	if group.Period != "" {
		return "period"
	}
	return "total"
}

func (s *Server) applyBudgetDataSkill(ctx context.Context, design serviceSkillDesign, skill string, sections []body) error {
	targets := []budgetDataTarget{}
	for _, section := range sections {
		code, _ := section["sectionCode"].(string)
		for _, dataset := range section["datasets"].([]body) {
			groups := dataset["groups"].([]dbconnection.BudgetAggregate)
			if len(groups) == 0 || !design.hasDesignFor(code) {
				renderBudgetData(dataset, groups, budgetDataPlan{})
				continue
			}
			target := budgetDataTarget{ID: strconv.Itoa(len(targets) + 1), Section: code, Name: dataset["name"].(string),
				Grain: dataset["grain"].(string), Views: dataset["views"].([]string), output: dataset}
			for _, group := range groups {
				if level := budgetRecordLevel(group); !slices.Contains(target.Levels, level) {
					target.Levels = append(target.Levels, level)
				}
			}
			targets = append(targets, target)
		}
	}
	if len(targets) == 0 {
		return nil
	}
	if s.piAgent == nil {
		return issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用数据处理 Skill", "")
	}
	var result struct {
		Plans []budgetDataPlan `json:"plans"`
	}
	request := body{"skill": skill, "instructions": budgetDataInstructions, "design": design, "datasets": targets}
	plans := map[string]budgetDataPlan{}
	if err := s.piAgent.run(ctx, "data-layout", request, &result, func() error {
		if len(result.Plans) != len(targets) {
			return invalidPiOutput()
		}
		clear(plans)
		for _, plan := range result.Plans {
			plans[plan.ID] = plan
		}
		for _, target := range targets {
			plan, found := plans[target.ID]
			if !found || (plan.FirstLevel != "" && !slices.Contains(target.Levels, plan.FirstLevel)) ||
				!slices.Contains([]string{"natural", "latest", "largestGap"}, plan.OrderBy) || !validBudgetViews(plan.Views) {
				return invalidPiOutput()
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, target := range targets {
		renderBudgetData(target.output, target.output["groups"].([]dbconnection.BudgetAggregate), plans[target.ID])
	}
	return nil
}

func renderBudgetData(dataset body, groups []dbconnection.BudgetAggregate, plan budgetDataPlan) {
	type record struct {
		group    dbconnection.BudgetAggregate
		priority int
		gap      *big.Int
	}
	ordered := make([]record, 0, len(groups))
	for _, group := range groups {
		item := record{group: group, priority: 1}
		if budgetRecordLevel(group) == plan.FirstLevel {
			item.priority = 0
		}
		if plan.OrderBy == "largestGap" {
			item.gap, _ = new(big.Int).SetString(group.Gap, 10)
		}
		ordered = append(ordered, item)
	}
	if plan.ID != "" {
		slices.SortStableFunc(ordered, func(a, b record) int {
			if compared := cmp.Compare(a.priority, b.priority); compared != 0 {
				return compared
			}
			switch plan.OrderBy {
			case "latest":
				return strings.Compare(b.group.Period, a.group.Period)
			case "largestGap":
				return a.gap.Cmp(b.gap)
			}
			return 0
		})
		dataset["views"] = plan.Views
	}
	records := make([]body, 0, len(ordered))
	for _, item := range ordered {
		records = append(records, budgetDataRecord(item.group))
	}
	dataset["records"] = records
	dataset["units"] = body{"amount": "源表金额单位", "attainmentRate": "%"}
	delete(dataset, "groups")
	delete(dataset, "conclusions")
}
