package platform

import (
	"strings"
	"testing"
)

func TestTextComparisonsAgreeWithPercentages(t *testing.T) {
	bad := []string{
		// The case from the real run: 80.4% is listed as below 80%.
		"利润端：FPA 利润完成率仅70%、CANDY 利润完成率仅-327%、海尔海外利润完成率仅80.4%，均未达 80%",
		"海尔海外利润完成率 80.4%，未达80%",
		"GEA 利润完成率 78%，处于 80%~100% 区间，不作提示",
		"海尔海外：收入完成率 95.2%、利润完成率 101%，均处于 80%-100% 区间",
		"CANDY 收入同比 -3%，高于 5%",
		// 同比 is not a comparison with another object: its percentage stays a subject.
		"完成率 85%，同比 92%，均未达 90%",
	}
	for _, s := range bad {
		if msg := textContradiction(s); msg == "" {
			t.Errorf("not flagged: %s", s)
		}
	}
	good := []string{
		"利润端：FPA 利润完成率仅70%、CANDY 利润完成率仅-327%，均未达 80%",
		"海尔海外：收入完成率 95.2%、利润完成率 80.4%，均处于 80%~100% 区间",
		"国内收入完成率仅78.4%，低于 80% 红线",
		"GEA 利润完成率 90.62%，处于 80%–100% 区间",
		"收入同比 +2.13%，利润率低于 5%",    // the subject of 低于 is a word
		"国内收入同比 2.13%，利润同比 8.82%", // no comparison
		"FPA 收入同比 -19%，GEA -1%，仍超过 -20%",
		// The case from the DeerFlow run: 104.29% is the compared region's rate, not the subject's.
		"11 月完成率 85.11%，比华南 104.29% 低 19.18 个百分点，是唯一两月均未达 90% 的区域",
		"完成率 85.11%，较上月 81.2% 提升，均未达 90%",
	}
	for _, s := range good {
		if msg := textContradiction(s); msg != "" {
			t.Errorf("flagged %q: %s", s, msg)
		}
	}
	report := &topicConclusionReport{Title: "t", Sections: []topicConclusionBlock{{Heading: "完成率", Layout: "bullets", Items: []string{bad[0], good[0]}}}}
	issues := checkTextComparisons(conclusionStatementUnits(report))
	if len(issues) != 1 || issues[0].Code != textComparisonCode || !strings.Contains(issues[0].Message, "「80.4%」与「未达 80%」不符") {
		t.Fatalf("issues = %+v", issues)
	}
}
