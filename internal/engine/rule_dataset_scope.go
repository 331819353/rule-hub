package engine

import (
	"fmt"
	"slices"
)

const LegacyDatasetID = "legacy_primary"

type RuleDatasetScope struct {
	DatasetID          string   `json:"datasetId,omitempty"`
	DatasetIDs         []string `json:"datasetIds,omitempty"`
	ExcludedDatasetIDs []string `json:"excludedDatasetIds,omitempty"`
}

func (scope RuleDatasetScope) BoundDatasetIDs() []string {
	if len(scope.DatasetIDs) == 0 && scope.DatasetID != "" {
		return []string{scope.DatasetID}
	}
	return scope.DatasetIDs
}

func (scope RuleDatasetScope) AppliesToDataset(id string) bool {
	bound := scope.BoundDatasetIDs()
	return (len(bound) == 0 || slices.Contains(bound, id)) && !slices.Contains(scope.ExcludedDatasetIDs, id)
}

func (scope RuleDatasetScope) sameAs(other RuleDatasetScope) bool {
	same := func(left, right []string) bool {
		if len(left) != len(right) {
			return false
		}
		for _, id := range left {
			if !slices.Contains(right, id) {
				return false
			}
		}
		return true
	}
	return same(scope.BoundDatasetIDs(), other.BoundDatasetIDs()) && same(scope.ExcludedDatasetIDs, other.ExcludedDatasetIDs)
}

func (cfg Config) RuleDatasetIDs() []string {
	if cfg.Datasets == nil && cfg.DataScope.TableID != "" {
		return []string{LegacyDatasetID}
	}
	ids := make([]string, 0, len(cfg.Datasets))
	for _, dataset := range cfg.Datasets {
		ids = append(ids, dataset.DatasetID)
	}
	return ids
}

func (scope RuleDatasetScope) DatasetIssues(allowed []string, path string) []Issue {
	var issues []Issue
	if scope.DatasetID != "" && len(scope.DatasetIDs) == 0 && !slices.Contains(allowed, scope.DatasetID) {
		issues = append(issues, issue(path+"/datasetId", "规则引用的数据集不存在"))
	}
	for _, field := range []struct {
		name string
		ids  []string
	}{{"datasetIds", scope.DatasetIDs}, {"excludedDatasetIds", scope.ExcludedDatasetIDs}} {
		seen := make(map[string]bool, len(field.ids))
		for i, id := range field.ids {
			if !configuredID(id) || !slices.Contains(allowed, id) || seen[id] {
				issues = append(issues, issue(fmt.Sprintf("%s/%s/%d", path, field.name, i), "数据集须存在且在同一列表中仅选择一次"))
			}
			seen[id] = true
		}
	}
	return issues
}
