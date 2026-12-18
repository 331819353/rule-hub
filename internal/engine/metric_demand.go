package engine

import (
	"slices"
	"strings"
)

// 指标需求的口径来源：已由规则规定、可由字段直接统计，或口径尚不明确。
const (
	MetricByRule  = "rule"
	MetricByField = "field"
	MetricMissing = "missing"
)

// MaxMetricDemands 是一个分析单元的指标需求上限。
const MaxMetricDemands = 24

// CoverageMetric 是规则覆盖清单中指标需求的类别，与逻辑、样式规则并列。
const CoverageMetric = "metric"

// MetricDemand 是润色时从设计思路整理出的一项指标需求。设计思路决定要哪些指标，规则决定怎么算：
// 规则已规定的指标沿用规则；规则没有规定、但能由字段直接统计的，按 Instruction 进入算子链路；
// 口径不明确的只作提示，补充规则前不计算，避免替作者编造口径。
type MetricDemand struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Instruction 写明统计对象、统计方式、分组维度与单位，编制算子链时以它为准。
	Instruction string   `json:"instruction"`
	Basis       string   `json:"basis"`
	DatasetIDs  []string `json:"datasetIds,omitempty"`
	RuleIDs     []string `json:"ruleIds,omitempty"`
	// Note 在口径不明确时说明缺什么，提示作者到规则草稿中补充。
	Note string `json:"note,omitempty"`
}

// Chained 表示这项需求须由算子链路单独实现。
func (m MetricDemand) Chained() bool { return m.Basis == MetricByField }

// Problem 返回一项需求的问题说明，合法时为空。datasets 为空时不核对数据集是否存在。
func (m MetricDemand) Problem(datasets []string, rules map[string]bool) string {
	switch {
	case strings.TrimSpace(m.Name) == "" || len(m.Name) > 200:
		return "缺少指标名称 name 或名称过长"
	case strings.TrimSpace(m.Instruction) == "" || len(m.Instruction) > 4000 || len(m.Note) > 2000:
		return "缺少指标说明 instruction 或说明过长"
	case !slices.Contains([]string{MetricByRule, MetricByField, MetricMissing}, m.Basis):
		return "basis 须为 rule、field 或 missing"
	case m.Basis == MetricByRule && len(m.RuleIDs) == 0:
		return "basis=rule 须在 ruleIds 中写明规定口径的草稿 ruleId"
	case m.Basis == MetricByField && len(m.DatasetIDs) == 0:
		return "basis=field 须在 datasetIds 中写明统计所用的数据集"
	case m.Basis == MetricMissing && strings.TrimSpace(m.Note) == "":
		return "basis=missing 须在 note 中说明缺少什么口径"
	}
	for i, id := range m.DatasetIDs {
		if len(datasets) > 0 && !slices.Contains(datasets, id) || slices.Contains(m.DatasetIDs[:i], id) {
			return "数据集 " + id + " 不存在或重复"
		}
	}
	for _, id := range m.RuleIDs {
		if !rules[id] {
			return "规则 " + id + " 不存在"
		}
	}
	return ""
}

// validMetrics 检查保存的指标需求：数量、内容、编号唯一以及引用的规则与数据集存在。
func (result RuleOptimization) validMetrics(rules map[string]bool, datasets []string) bool {
	seen := map[string]bool{}
	for _, m := range result.Metrics {
		if m.ID == "" || seen[m.ID] || m.Problem(datasets, rules) != "" {
			return false
		}
		seen[m.ID] = true
	}
	return len(result.Metrics) <= MaxMetricDemands
}

// metricCoverage 把须进入算子链路的指标需求列入覆盖清单，与规则一样要求编制、核对与试算。
func metricCoverage(metrics []MetricDemand, datasets []string) []RuleCoverage {
	var rows []RuleCoverage
	for _, m := range metrics {
		if !m.Chained() {
			continue
		}
		row := RuleCoverage{RuleID: m.ID, Kind: CoverageMetric, Name: m.Name, Instruction: m.Instruction,
			Steps: []CoverageStep{{Category: CoverageMetric, Instruction: m.Instruction, DatasetIDs: m.DatasetIDs}}}
		for _, id := range datasets {
			if slices.Contains(m.DatasetIDs, id) {
				row.Applied = append(row.Applied, id)
			} else {
				row.NotSelected = append(row.NotSelected, id)
			}
		}
		rows = append(rows, row)
	}
	return rows
}
