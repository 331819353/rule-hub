package platform

import (
	"slices"
	"strings"
	"testing"
)

const channelBudgetInstruction = "比较净收入与预算收入，净收入减预算收入为差额。达成率使用汇总净收入除以汇总预算收入。先展示汇总，再展示各期和各渠道，突出缺口最大的渠道。月度与日度分别计算"

func TestBudgetInstructionViews(t *testing.T) {
	const stored = "月度、日度与品类明细分别计算预算预实差。净收入减预算收入为差额。达成率等于汇总净收入除以汇总预算收入，预算为零时达成率为空。分期和渠道汇总，展示总览、期间、渠道及各期缺口最大的渠道。"
	const reordered = "分期与渠道汇总; 达成率 = 汇总净收入 / 汇总预算收入,预算差额为净收入减去预算收入。预算为0时达成率不适用,展示总览、期间、渠道及各期缺口最大的渠道"
	views := []string{"overview", "periods", "channels", "largestGaps"}
	monthlyViews := []string{"overview", "periods", "channels", "trend", "largestGaps"}
	for _, tc := range []struct {
		name, instruction string
		monthly           bool
		want              []string
	}{
		{"three dataset draft", stored, false, views},
		{"reordered formulas", reordered, true, views},
		{"monthly trend", channelBudgetInstruction + "。月度额外展示渠道达成率走势。", true, monthlyViews},
		{"daily omits monthly trend", channelBudgetInstruction + "。月度额外展示渠道达成率走势。", false, views},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := &budgetProfile{}
			profile.columns.Monthly = tc.monthly
			got, matched, err := resolveBudgetInstruction(tc.instruction, profile)
			if err != nil || !matched || !slices.Equal(got, tc.want) {
				t.Fatalf("views=%v matched=%t err=%v, want %v", got, matched, err, tc.want)
			}
		})
	}
}

func TestBudgetInstructionRejectsUnverifiedClauses(t *testing.T) {
	const gap = "净收入减预算收入为差额。"
	const rate = "达成率等于汇总净收入除以汇总预算收入。"
	for _, tc := range []struct{ name, instruction, diagnosis string }{
		{"reversed gap", "预算收入减净收入为差额。" + rate, "差额按净收入减预算收入"},
		{"average of ratios", gap + "达成率为各行达成率的平均值", "各行达成率的平均值"},
		{"zero yields 100%", gap + rate + "预算为零时达成率为100%", "预算为零时达成率为空"},
		{"unknown suffix", gap + rate + "另行把达成率提高10%", "另行把达成率提高10%"},
		{"missing ratio", gap, "同时指定差额与达成率"},
		{"unsupported attribution", "重点突出达成情况，分析未达成原因", "归因条件"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			views, matched, err := resolveBudgetInstruction(tc.instruction, &budgetProfile{})
			if !matched || err == nil || !strings.Contains(err.Error(), tc.diagnosis) || len(views) != 0 {
				t.Fatalf("views=%v matched=%t err=%v, want %q", views, matched, err, tc.diagnosis)
			}
		})
	}
	if _, matched, err := resolveBudgetInstruction(gap+rate, nil); !matched || err == nil {
		t.Fatal("expected an error for the missing budget dataset profile")
	}
	if _, matched, err := resolveBudgetInstruction("展示可售天数", nil); matched || err != nil {
		t.Fatal("generic rules must reach the general rule diagnostic")
	}
}
