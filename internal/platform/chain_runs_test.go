package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

// TestReportRunStats 只统计在用的步骤，输出行数不含中间结果与被替换的结果。
func TestReportRunStats(t *testing.T) {
	report := &topicConclusionReport{ProcessedDatasets: []processedDatasetSummary{
		{ID: "p1", Input: "d1", RowCount: 90, SupersededBy: "p2"},
		{ID: "p2", Input: "d1", RowCount: 40},
		{ID: "p3", Input: "p2", RowCount: 6, Steps: []processedStepLog{{Op: "join", Detail: body{"with": "p4"}}}},
		{ID: "p4", Input: "d2", RowCount: 12},
		{ID: "p5", Input: "d2", RowCount: 3},
	}}
	if steps, rows := reportRunStats(report); steps != 4 || rows != 9 {
		t.Fatal(steps, rows)
	}
	if steps, rows := reportRunStats(nil); steps != 0 || rows != 0 {
		t.Fatal(steps, rows)
	}
}

// TestOrchestrationFailure 覆盖接口失败、取消、超时，以及返回 200 但没有结论的编排。
func TestOrchestrationFailure(t *testing.T) {
	for _, c := range []struct {
		result any
		err    error
		want   string
	}{
		{body{"unitConclusion": &topicConclusionReport{}}, nil, ""},
		{body{"unitConclusion": nil, "conclusionError": "没有数据"}, nil, "没有数据"},
		{nil, invalid("没有已配置结果表的数据集", "/datasets"), "没有已配置结果表的数据集"},
		{nil, fmt.Errorf("read: %w", context.Canceled), "执行已取消"},
		{nil, context.DeadlineExceeded, "执行超时"},
		{nil, errors.New("password=secret"), "暂时无法完成操作"},
	} {
		if got := orchestrationFailure(c.result, c.err); got != c.want {
			t.Fatalf("%q != %q", got, c.want)
		}
	}
}

// TestChainRunsRoundTrip 在会话内临时表中核对写入与读取：管理员看到全部，单元负责人看不到对外调用，
// 无关账号什么都看不到，发起人始终能看到自己的编排。
func TestChainRunsRoundTrip(t *testing.T) {
	db := testSharedPostgres(t, `CREATE TEMP TABLE IF NOT EXISTS rulehub_chain_runs (LIKE rulehub_chain_runs INCLUDING ALL)`)
	s := &Server{store: store{db: db}}
	tenant := &tenantState{ID: "chain_run_test", Resources: map[string]map[string]*object{
		"scenes": {"stock": {Code: "stock", OwnerID: "owner", Config: json.RawMessage(`{"name":"库存单元"}`)}},
		"topics": {"inventory": {Code: "inventory", OwnerID: "owner", Config: json.RawMessage(`{"name":"库存主题"}`)}},
	}}
	ctx, cancel := context.WithCancel(t.Context())
	write := &request{tenant: tenant, id: "req-chain", r: httptest.NewRequest("POST", "/", nil).WithContext(ctx)}
	// 请求取消后仍要留下记录。
	cancel()
	at := time.Now().Add(-time.Minute)
	s.saveChainRun(write, chainRun{Kind: chainRunOrchestrate, Scene: "stock", Actor: "editor", ActorName: "编排人", Started: at, Error: "执行已取消"})
	s.saveChainRun(write, chainRun{chainRunStats: chainRunStats{Steps: 2, SourceRows: 30, OutputRows: 4}, Kind: chainRunService, Scene: "stock", Topic: "inventory",
		Actor: "caller_1", ActorName: "报表系统", UnitVersion: 3, ChainVersion: 2, ReleaseVersion: 1, Started: at.Add(time.Second)})
	for _, c := range []struct {
		user  string
		admin bool
		want  []string
	}{{"root", true, []string{"service", "orchestrate"}}, {"owner", false, []string{"orchestrate"}}, {"editor", false, []string{"orchestrate"}}, {"stranger", false, nil}} {
		tx, err := db.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		rq := &request{tenant: tenant, tx: tx, ownerMode: true, account: session{user: c.user, platformAdmin: c.admin}, r: httptest.NewRequest("GET", "/", nil)}
		result, _, err := s.chainRuns(rq)
		_ = tx.Rollback(t.Context())
		if err != nil {
			t.Fatal(c.user, err)
		}
		items := result.(body)["items"].([]body)
		var kinds []string
		for _, item := range items {
			kinds = append(kinds, item["kind"].(string))
		}
		if !slices.Equal(kinds, c.want) {
			t.Fatal(c.user, items)
		}
		if c.admin && (items[0]["topicName"] != "库存主题" || items[0]["sceneName"] != "库存单元" || items[0]["chainVersion"] != 2 || items[0]["sourceRows"] != 30 ||
			items[0]["error"] != nil || items[1]["error"] != "执行已取消" || items[1]["unitVersion"] != nil || items[1]["actorName"] != "编排人") {
			t.Fatal(items)
		}
	}
}
