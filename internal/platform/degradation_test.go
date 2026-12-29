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

// TestNoMatchingRows 读到了数据但没有对象符合规则时，不启动撰写、保留结果表并注明，也不记为备用结论，成品因此可以沿用；
// 数据源没有返回数据或有数据集未能读取时仍照常记录，同一次调用中有命中的单元照常撰写。
func TestNoMatchingRows(t *testing.T) {
	empty := func() *unitAnalysisJob {
		return &unitAnalysisJob{inputs: []conclusionDatasetInput{{ID: "d1", Name: "连续负增长判定"}, {ID: "d2", Name: "首次转亏判定"}}}
	}
	filled := &unitAnalysisJob{title: "有命中", inputs: []conclusionDatasetInput{{ID: "d1", Rows: []body{{"产业": "制冷"}}}}}
	table := func() *topicConclusionReport { return &topicConclusionReport{Title: "表"} }
	units := []topicUnitConclusion{
		{SectionCode: "a", Unit: "没有命中", Report: table(), analysis: empty(), run: chainRunStats{SourceRows: 24}},
		{SectionCode: "b", Unit: "有命中", Report: table(), analysis: filled, run: chainRunStats{SourceRows: 24}},
	}
	written := 0
	write := func(_ context.Context, job *unitAnalysisJob) (*topicConclusionReport, error) {
		if !job.hasRows() {
			return nil, nil
		}
		written++
		return &topicConclusionReport{Title: "结论"}, nil
	}
	digest := productDigest(units, "")
	d := &degradation{}
	(&Server{}).writeCompiled(withDegradation(t.Context(), d), units, 0, write)
	if d.text() != nil || written != 1 || units[1].Report.Title != "结论" || units[0].Report.Title != "表" || units[0].table == nil {
		t.Fatalf("记录 %v，撰写 %d 次，单元 %+v", d.text(), written, units)
	}
	if len(units[0].Notes) != 1 || !strings.Contains(units[0].Notes[0], "没有符合规则的发现") || len(units[1].Notes) != 0 {
		t.Fatal(units[0].Notes, units[1].Notes)
	}
	// 没有备用记录的成品，数据不变即沿用；记过备用的仍会重新撰写。
	if p := (&releaseProduct{digest: digest}); !p.reusable(digest, false) {
		t.Error("数据没有变化时应沿用")
	}

	failed := []datasetFailure{{}}
	for name, unit := range map[string]topicUnitConclusion{
		"数据源没有返回数据": {Unit: "没有数据", Report: table(), analysis: empty()},
		"有数据集未能读取":  {Unit: "读取失败", Report: table(), analysis: empty(), run: chainRunStats{SourceRows: 24}, Failures: failed},
	} {
		d := &degradation{}
		(&Server{}).writeCompiled(withDegradation(t.Context(), d), []topicUnitConclusion{unit}, 0, write)
		if got, _ := d.text().(string); !strings.Contains(got, unit.Unit) || !strings.Contains(got, "没有可用于撰写的数据") {
			t.Errorf("%s：%q", name, got)
		}
	}
}
