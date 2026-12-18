package engine

import (
	"fmt"
	"slices"
	"strings"
)

// RuleCoverage 按原规则保存覆盖范围。相同物理表的不同引用使用各自的数据集编号。
// 卡片索引指向本次采用的规则版本，不能用于定位其他版本的卡片。
type RuleCoverage struct {
	RuleID string `json:"ruleId"`
	Kind   string `json:"kind"`
	// Name 取自规则内容（过长截断）。草稿中保存的名称可能是旧页面留下的，与内容不符，不采用。
	Name        string         `json:"name"`
	Instruction string         `json:"instruction"`
	Applied     []string       `json:"applied"`
	Excluded    []string       `json:"excluded,omitempty"`
	NotSelected []string       `json:"notSelected,omitempty"`
	Steps       []CoverageStep `json:"steps"`
	// Rendered 表示这条规则全部润色为样式渲染规则，由平台在结论输出时套用，不需要算子链覆盖。
	Rendered bool `json:"rendered,omitempty"`
}

// CoverageStep 保留同一原规则拆分后每一步的说明及实际覆盖对象，避免仅凭来源编号判断覆盖。
type CoverageStep struct {
	// Category 是润色后的规则类别（计算、过滤、展示、样式渲染）；原始草稿与旧润色没有类别。
	Category    string             `json:"category,omitempty"`
	Instruction string             `json:"instruction"`
	DatasetIDs  []string           `json:"datasetIds"`
	Bindings    []RuleFieldBinding `json:"fieldBindings,omitempty"`
}

// ruleTitleRunes 是由规则内容生成的名称长度上限。
const ruleTitleRunes = 40

// ruleTitle 用规则内容作为名称，合并空白并截断；内容为空时按顺序命名。
func ruleTitle(instruction string, index int) string {
	title := []rune(strings.Join(strings.Fields(instruction), " "))
	switch {
	case len(title) == 0:
		return fmt.Sprintf("第 %d 条规则", index+1)
	case len(title) > ruleTitleRunes:
		return string(title[:ruleTitleRunes]) + "…"
	}
	return string(title)
}

// CompileRuleCoverage 逐一核对启用规则与执行卡片的范围。先合并拆分卡片覆盖的集合，
// 再与业务指定的范围做双向比较。排除优先，空集合绝不解释成全部。
func (cfg Config) CompileRuleCoverage(effective RuleOptimization) ([]RuleCoverage, []Issue) {
	ids := cfg.RuleDatasetIDs()
	var coverage []RuleCoverage
	var issues []Issue
	if len(ids) == 0 {
		return nil, []Issue{issue("/config/datasets", "没有可用于核对的分析数据集")}
	}
	for _, group := range []struct {
		key, kind string
		rules     []AgentRule
		cards     []RuleCard
	}{{"agentLogicRules", "logic", cfg.AgentLogicRules, effective.LogicCards}, {"agentStyleRules", "style", cfg.AgentStyleRules, effective.StyleCards}} {
		for i, rule := range group.rules {
			if !rule.Enabled {
				continue
			}
			path := fmt.Sprintf("/config/%s/%d", group.key, i)
			name := ruleTitle(rule.Instruction, i)
			row := RuleCoverage{RuleID: rule.RuleID, Kind: group.kind, Name: name, Instruction: rule.Instruction}
			issues = append(issues, rule.DatasetIssues(ids, path)...)
			for _, id := range ids {
				switch {
				case slices.Contains(rule.ExcludedDatasetIDs, id):
					row.Excluded = append(row.Excluded, id)
				case rule.AppliesToDataset(id):
					row.Applied = append(row.Applied, id)
				default:
					row.NotSelected = append(row.NotSelected, id)
				}
			}
			if len(row.Applied) == 0 {
				issues = append(issues, issue(path, "「"+name+"」排除后没有适用的数据集，请修改范围或停用该规则"))
			}
			covered := map[string]bool{}
			cards, rendered := 0, 0
			for _, card := range group.cards {
				if !slices.Contains(card.SourceRuleIDs, rule.RuleID) {
					continue
				}
				cards++
				if card.Rendered() {
					rendered++
				}
				step := CoverageStep{Category: card.Category, Instruction: card.Instruction, Bindings: card.FieldBindings}
				for _, id := range ids {
					if !card.AppliesToDataset(id) {
						continue
					}
					if !rule.AppliesToDataset(id) {
						issues = append(issues, issue(path, "「"+name+"」包含未获指定的数据集 "+id))
					}
					step.DatasetIDs = append(step.DatasetIDs, id)
					covered[id] = true
				}
				if len(step.DatasetIDs) == 0 {
					issues = append(issues, issue(path, "「"+name+"」有执行步骤未适用任何数据集"))
				}
				row.Steps = append(row.Steps, step)
			}
			for _, id := range row.Applied {
				if !covered[id] {
					label := id
					for _, ds := range cfg.Datasets {
						if ds.DatasetID == id && strings.TrimSpace(ds.Name) != "" {
							label = ds.Name
						}
					}
					issues = append(issues, issue(path, "「"+name+"」没有覆盖「"+label+"」，请补齐执行步骤或修改原规则的范围"))
				}
			}
			row.Rendered = cards > 0 && cards == rendered
			coverage = append(coverage, row)
		}
	}
	return append(coverage, metricCoverage(effective.Metrics, ids)...), issues
}
