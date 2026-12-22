package platform

import (
	"context"
	"errors"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestDegradationRecorded 核对主题综合失败、单元撰写未通过核对时都会记录原因，正常完成时不记录。
func TestDegradationRecorded(t *testing.T) {
	units := func() []topicUnitConclusion {
		return []topicUnitConclusion{{SectionCode: "a", Unit: "门诊量", Status: unitStatusComplete, Report: &topicConclusionReport{Title: "门诊量"}, analysis: &unitAnalysisJob{}}}
	}
	topic := topicConfig{Name: "医院月报", Compiled: &engine.CompiledTopicPlan{Format: topicPlanDeep, Sections: []string{"a"}}}
	run := func(report *topicConclusionReport, err error) any {
		d := &degradation{}
		ctx := withDegradation(t.Context(), d)
		s := &Server{}
		if _, e := s.composeDeep(ctx, topic, units(), func(context.Context, []topicUnitConclusion) (*topicConclusionReport, error) { return report, err }); e != nil {
			t.Fatal(e)
		}
		return d.text()
	}
	if got := run(&topicConclusionReport{Title: "综合"}, nil); got != nil {
		t.Error("正常结论被标记为备用：", got)
	}
	if got, _ := run(nil, errors.New("model stopped")).(string); !strings.Contains(got, "综合分析") || !strings.Contains(got, "model stopped") {
		t.Error(got)
	}

	d := &degradation{}
	(&Server{}).writeCompiled(withDegradation(t.Context(), d), units(), 0, func(context.Context, *unitAnalysisJob) (*topicConclusionReport, error) {
		return nil, errors.New("connection lost")
	})
	if got, _ := d.text().(string); !strings.Contains(got, "门诊量") || !strings.Contains(got, "connection lost") {
		t.Error(got)
	}
	noteDegraded(t.Context(), "没有收集者", nil, nil)
}
