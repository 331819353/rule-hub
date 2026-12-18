package platform

import (
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestLimitTie 截取处并列时提示使用者；没有并列、没有排序或排序已失效时不提示。
func TestLimitTie(t *testing.T) {
	input := conclusionDatasetInput{ID: "d1", Name: "门店",
		Columns: []engine.Column{{Field: "store", Label: "门店", Type: "string"}, {Field: "amount", Label: "金额", Type: "decimal"}},
		Rows:    []body{{"store": "S04", "amount": "64978.8"}, {"store": "S02", "amount": "89775.6"}, {"store": "S05", "amount": "64978.80"}, {"store": "S01", "amount": "62987.6"}}}
	byAmount := mcpProcessStep{Op: "sort", OrderBy: []mcpDatasetOrder{{Field: "amount", Direction: "desc"}, {Field: "store"}}}
	for _, tc := range []struct {
		name    string
		steps   []mcpProcessStep
		dropped int
	}{
		{"第二名并列", []mcpProcessStep{byAmount, {Op: "limit", Count: 2}}, 1},
		{"第一名没有并列", []mcpProcessStep{byAmount, {Op: "limit", Count: 1}}, 0},
		{"并列都已保留", []mcpProcessStep{byAmount, {Op: "limit", Count: 3}}, 0},
		{"全部保留", []mcpProcessStep{byAmount, {Op: "limit", Count: 9}}, 0},
		{"没有排序", []mcpProcessStep{{Op: "limit", Count: 1}}, 0},
	} {
		out, err := executeMCPProcess("p1", input, mcpProcessDatasetArgs{Steps: tc.steps})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if (out.LimitTie != nil) != (tc.dropped > 0) || out.LimitTie != nil && out.LimitTie.Dropped != tc.dropped {
			t.Fatalf("%s: %+v", tc.name, out.LimitTie)
		}
		var report verificationReport
		checkProcessingInvariants(out, input, &report)
		warned := false
		for _, w := range report.Warnings {
			warned = warned || w.Code == "LIMIT_TIE" && strings.Contains(w.Message, "并列")
		}
		if warned != (tc.dropped > 0) {
			t.Fatalf("%s: %+v", tc.name, report.Warnings)
		}
	}
}
