package platform

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"rulehub/internal/engine"
)

// joinReviewer 用双向通知验证两个相互独立的任务均能在对方完成前开始，避免依赖具体执行毫秒数。
type joinReviewer struct {
	scriptedReviser
	authorStarted, readerStarted chan struct{}
	authorJoined, readerJoined   bool
}

// author 等待表述复核开始，再交回计算条件复核结果。
func (r *joinReviewer) author(ctx context.Context, _ []qualifyCard, _ map[string]optimizationDataset, _ []body, _ map[string][]string, _ map[string][]engine.RuleAssertion) (map[string][]engine.RuleAssertion, error) {
	if !r.authorJoined {
		close(r.authorStarted)
		select {
		case <-r.readerStarted:
			r.authorJoined = true
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return map[string][]engine.RuleAssertion{}, nil
}

// readBranches 等待计算复核开始，返回独立阅读的表述条件。
func (r *joinReviewer) readBranches(ctx context.Context, _ []qualifyCard, _ map[string]optimizationDataset, _ []body, _ []engine.StatementContextVar) (map[string][]statementBranchSpec, error) {
	close(r.readerStarted)
	select {
	case <-r.authorStarted:
		r.readerJoined = true
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return map[string][]statementBranchSpec{"L1": completionSpec("<")}, nil
}

// TestQualificationJoin 两路复核均完成后，确保条件修订和原提示都保留下来。
func TestQualificationJoin(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	reviewer := &joinReviewer{authorStarted: make(chan struct{}), readerStarted: make(chan struct{}), scriptedReviser: scriptedReviser{revisions: [][]engine.StatementAssertion{completion("<")}}}
	result := storeResult(completion("<="))
	result.Advice = []engine.RuleAdvice{{Level: engine.AdviceConfirm, Target: engine.AdviceLogic, Title: "原有意见", Issue: "问题", Action: "改法"}}
	qualifyPolishedRules(ctx, result, storeFields(), nil, reviewer, reviewer, nil)
	if !reviewer.authorJoined || !reviewer.readerJoined || reviewer.calls != 1 || len(result.StatementQualification) == 0 || result.Advice[0].Title != "原有意见" {
		t.Fatalf("并行结果丢失 %+v", result)
	}
}

// lostAcknowledgement 在请求传输层模拟已完成提交后确认丢失。测试不连接任何服务。
type lostAcknowledgement struct{ calls int }

// RoundTrip 只记录发起次数并报告断线。
func (l *lostAcknowledgement) RoundTrip(*http.Request) (*http.Response, error) {
	l.calls++
	return nil, errors.New("response interrupted")
}

// TestTransportCommit 已验证的提交遇到断线时仍须执行输出检查，不能再次启动整个技能。
func TestTransportCommit(t *testing.T) {
	transport := &lostAcknowledgement{}
	agent := &agentClient{endpoint: "http://agent.invalid", http: http.Client{Transport: transport}}
	checked := 0
	err := agent.runSkillWithActivity(t.Context(), unifiedAgentRequest{Skill: "rule-review", accepted: func() bool { return transport.calls > 0 }}, nil, nil, func() error { checked++; return nil })
	if err != nil || checked != 1 || transport.calls != 1 {
		t.Fatalf("err=%v checks=%d calls=%d", err, checked, transport.calls)
	}
}

// TestVisibleActivity 日志中仅保留步骤和计数，模型输出、工具参数和返回行不能进入成员界面。
func TestVisibleActivity(t *testing.T) {
	for _, v := range []string{"调用「查询」：内部参数", "说明：尚未核实的草稿", "已写 23 字：用户数据"} {
		event := publicAgentActivity(piActivity{Stage: "executing", Step: "write", Message: v})
		if event.Message != "正在整理内容。" && event.Message != "正在整理内容。（已写 23 字）" {
			t.Error(event.Message)
		}
	}
}
