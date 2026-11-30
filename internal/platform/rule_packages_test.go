package platform

import (
	"slices"
	"testing"

	"rulehub/internal/dbconnection"
)

func TestVerifiedBudgetBatchesRecomputeRateFromAmounts(t *testing.T) {
	rows := []budgetScriptRow{
		{Period: "2026-11", Channel: "甲", Actual: "1", Budget: "1", Through: "2026-11-20"},
		{Period: "2026-11", Channel: "甲", Actual: "49", Budget: "99", Through: "2026-11-28"},
		{Period: "2026-11", Channel: "乙", Actual: "-1", Budget: "32", Through: "2026-11-25"},
	}
	batches := [][]budgetScriptRow{rows[:1], rows[1:]}
	merged := budgetTotals{}
	for _, batch := range batches {
		for _, group := range referenceBudgetFixture(batch) {
			merged.add(budgetGroupKey{group.Period, group.Channel}, group.Actual, group.Budget, group.Through, group.Rows)
		}
	}
	result := merged.groups()
	if len(result) != 4 || result[0].Rows != 3 || result[0].Gap != "-83" ||
		result[0].Attainment == nil || *result[0].Attainment != "3712" || result[0].Through != "2026-11-28" {
		t.Fatalf("wrong totals across batches: %+v", result)
	}
	channel := slices.IndexFunc(result, func(group dbconnection.BudgetAggregate) bool { return group.Channel == "乙" })
	if channel < 0 || result[channel].Attainment == nil || *result[channel].Attainment != "-313" {
		t.Fatalf("wrong signed half rounding in channel results: %+v", result)
	}
}
