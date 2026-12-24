package platform

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestAgentRunPath 只有已保存对象的润色、编排与主题预览可以脱离连接执行。
func TestAgentRunPath(t *testing.T) {
	for path, want := range map[string]struct {
		path       string
		attach, ok bool
	}{
		"records/t/scenes/s/rule-optimization":           {"records/t/scenes/s/rule-optimization", false, true},
		"records/t/scenes/s/rule-conclusion-preview/run": {"records/t/scenes/s/rule-conclusion-preview", true, true},
		"records/t/topics/x/effect-preview":              {"records/t/topics/x/effect-preview", false, true},
		"records/t/topics/effect-preview":                {},
		"records/t/scenes/s/publish":                     {},
		"records/t/scenes/s/publish/run":                 {},
	} {
		got, attach, ok := agentRunPath(strings.Split(path, "/"))
		if got != want.path || attach != want.attach || ok != want.ok {
			t.Fatalf("%s: %q attach=%t ok=%t", path, got, attach, ok)
		}
	}
}

// TestAgentRunClaim 相同内容接上原任务，内容改变时停止旧任务，不同账号互不影响，并限制同时进行的数量。
func TestAgentRunClaim(t *testing.T) {
	var runs agentRuns
	ctx, cancel := context.WithCancelCause(context.Background())
	first, created, ok := runs.claim("u1\x00a", "u1", "d1", cancel)
	if !created || !ok {
		t.Fatal("first claim must create a run")
	}
	if again, created, ok := runs.claim("u1\x00a", "u1", "d1", func(error) {}); again != first || created || !ok {
		t.Fatal("the same request must join the active run")
	}
	if runs.find("u2\x00a") != nil {
		t.Fatal("another account must not see the run")
	}
	second, created, ok := runs.claim("u1\x00a", "u1", "d2", func(error) {})
	if second == first || !created || !ok || !errors.Is(context.Cause(ctx), errRunSuperseded) {
		t.Fatalf("changed content must replace the run, cause=%v", context.Cause(ctx))
	}
	// 旧任务的连接随后结束，不能把新任务从登记中移除。
	runs.release(first)
	if runs.find("u1\x00a") != second {
		t.Fatal("releasing a replaced run must keep the new one")
	}
	for _, key := range []string{"b", "c", "d", "e"} {
		if _, _, ok := runs.claim("u1\x00"+key, "u1", "d", func(error) {}); !ok {
			t.Fatalf("run %s should be allowed", key)
		}
	}
	if _, _, ok := runs.claim("u1\x00f", "u1", "d", func(error) {}); ok {
		t.Fatal("the per-account limit must hold")
	}
	if _, _, ok := runs.claim("u2\x00f", "u2", "d", func(error) {}); !ok {
		t.Fatal("the limit is per account")
	}
	// 已结束且超过保留时间的结果不再返回。
	second.finish()
	second.finished = time.Now().Add(-agentRunRetention - time.Minute)
	if runs.find("u1\x00a") != nil {
		t.Fatal("expired run must be dropped")
	}
}

// streamLines 读出转发内容中的日志文字与结束帧类型。
func streamLines(t *testing.T, raw string) (messages []string, last string) {
	t.Helper()
	for line := range strings.Lines(raw) {
		var frame struct {
			Type string
			Data struct{ Message string }
		}
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		last = frame.Type
		if frame.Type == "data" {
			messages = append(messages, frame.Data.Message)
		}
	}
	return messages, last
}

// TestAgentRunSurvivesDisconnect 连接断开后任务继续，重新接上得到完整进度与结果；流式日志只重放最新内容。
func TestAgentRunSurvivesDisconnect(t *testing.T) {
	s := &Server{}
	run, _, _ := s.agentRuns.claim("u\x00p", "u", "d", func(error) {})
	stream := &previewStream{w: &agentRunWriter{run: run}, requestID: "req-1"}
	if err := stream.sendPiActivity(piActivity{Stage: "executing", Step: "read", Message: "读取数据"}); err != nil {
		t.Fatal(err)
	}
	_ = stream.sendPiActivity(piActivity{Stage: "executing", Step: "write", Message: "已写 10 字", ModelAttempt: 7})

	ctx, disconnect := context.WithCancel(context.Background())
	closed := httptest.NewRecorder()
	relayed := make(chan struct{})
	go func() {
		defer close(relayed)
		s.relayAgentRun(&request{w: closed, r: httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx)}, run)
	}()
	disconnect()
	<-relayed
	if s.agentRuns.find("u\x00p") != run || !run.active() {
		t.Fatal("a closed connection must not end the run")
	}

	_ = stream.sendPiActivity(piActivity{Stage: "executing", Step: "write", Message: "已写 20 字", ModelAttempt: 7})
	stream.finish(body{"unitConclusion": nil}, nil)
	run.finish()
	back := httptest.NewRecorder()
	s.relayAgentRun(&request{w: back, r: httptest.NewRequest(http.MethodGet, "/", nil)}, run)
	messages, last := streamLines(t, back.Body.String())
	if strings.Join(messages, "|") != "读取数据|已写 20 字" || last != "complete" {
		t.Fatalf("%v %s", messages, last)
	}
	if !strings.Contains(back.Body.String(), `"step":"write"`) || !strings.HasPrefix(back.Header().Get("Content-Type"), previewStreamType) {
		t.Fatalf("%v %s", back.Header(), back.Body)
	}
	if s.agentRuns.find("u\x00p") != nil {
		t.Fatal("a delivered run must be released")
	}
}

// TestStreamEntryStart 同一条流式日志更新时保留首次时间，换步骤后重新计时，缺少步骤标识时沿用；不同日志互不影响。
func TestStreamEntryStart(t *testing.T) {
	stream := &previewStream{}
	at := func(second int) time.Time { return time.Unix(int64(second), 0) }
	for i, tc := range []struct {
		id, now, want int
		step          string
	}{{7, 1, 1, "write"}, {7, 5, 1, "write"}, {7, 6, 1, ""}, {8, 7, 7, "write"}, {7, 9, 9, "process"}, {7, 12, 9, "process"}} {
		if got := stream.entryStart(tc.id, tc.step, at(tc.now)); !got.Equal(at(tc.want)) {
			t.Fatalf("%d: start %v, want %d", i, got.Unix(), tc.want)
		}
	}
	run := newAgentRun("k", "u", "d", func(error) {})
	stream = &previewStream{w: &agentRunWriter{run: run}}
	_ = stream.sendPiActivity(piActivity{Stage: "executing", Step: "write", Message: "已写 10 字", ModelAttempt: 7})
	if frames, _, _, _ := run.next(0); len(frames) != 1 || !strings.Contains(string(frames[0]), `"startedAt":`) {
		t.Fatalf("missing startedAt: %s", frames)
	}
}

// TestAgentRunPlainResponse 没有进度的响应（如参数错误）按原状态码与正文转发。
func TestAgentRunPlainResponse(t *testing.T) {
	s := &Server{}
	run, _, _ := s.agentRuns.claim("u\x00p", "u", "d", func(error) {})
	rq := &request{w: &agentRunWriter{run: run}, r: httptest.NewRequest(http.MethodPost, "/", nil), id: "req-2", detached: true}
	s.finishAdmin(rq, nil, 0, invalid("请选择数据集", "/datasets"))
	run.finish()
	out := httptest.NewRecorder()
	s.relayAgentRun(&request{w: out, r: httptest.NewRequest(http.MethodGet, "/", nil)}, run)
	if out.Code != 422 && out.Code != 400 || !strings.Contains(out.Body.String(), "请选择数据集") {
		t.Fatalf("%d %s", out.Code, out.Body)
	}
}

// TestSameAnalysisConfig 改名称、标签不影响本次结果；改规则、数据范围或设计思路则结果属于旧修订。
func TestSameAnalysisConfig(t *testing.T) {
	base := `{"name":"甲","tags":["a"],"analysisMarkdown":"看趋势","agentLogicRules":[{"ruleId":"r1","enabled":true,"instruction":"求和"}]}`
	for _, tc := range []struct {
		name, from, to string
		same           bool
	}{
		{"标签与名称", `"name":"甲","tags":["a"]`, `"name":"乙","tags":["b"]`, true},
		{"规则", `"求和"`, `"计数"`, false},
		{"设计思路", `"看趋势"`, `"看结构"`, false},
	} {
		changed := strings.Replace(base, tc.from, tc.to, 1)
		if changed == base {
			t.Fatal(tc.name)
		}
		if got := sameAnalysisConfig(json.RawMessage(changed), json.RawMessage(base)); got != tc.same {
			t.Fatalf("%s: %t", tc.name, got)
		}
	}
}
