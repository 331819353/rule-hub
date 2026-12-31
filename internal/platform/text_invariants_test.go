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

// TestTextComparisonsOnlyFlagProvable 核对只凭文字无法断定的比较不判为矛盾：写成「下降 8%」的变化率实为 -8%，
// 四舍五入后恰等于阈值的数值可能仍在阈值之下，「均」只统领同一类指标。确实矛盾的照常指出。
func TestTextComparisonsOnlyFlagProvable(t *testing.T) {
	for _, s := range []string{
		"欧洲区收入同比下降 8%，低于 2%",
		"欧洲区收入同比下滑了 8.5%，未达 3%",
		"欧洲区收入降幅 8%，超过 5%",
		"利润完成率 80%，未达 80%",
		"利润完成率 100.0%，超过 100%",
		"收入同比增长 120%，收入完成率 70%、利润完成率 60%，均未达 80%",
		"收入占比 85%，同比下降 3%、环比下降 5%，均低于 2%",
	} {
		if msg := textContradiction(s); msg != "" {
			t.Errorf("误判 %q：%s", s, msg)
		}
	}
	for _, s := range []string{
		"欧洲区收入同比下降 8%，高于 10%",
		"欧洲区收入同比增长 8%，低于 2%",
		"收入同比增长 120%，收入完成率 70%、利润完成率 90%，均未达 80%",
		"利润完成率 80.1%，未达 80%",
	} {
		if textContradiction(s) == "" {
			t.Errorf("没有指出矛盾：%s", s)
		}
	}
}
