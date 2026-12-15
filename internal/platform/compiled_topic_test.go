package platform

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"rulehub/internal/engine"
)

// TestTopicCallBudget 用无网络的角色函数验证每次完整请求的上限和仲裁条件，禁止输出越界事实。
func TestTopicCallBudget(t *testing.T) {
	for _, tc := range []struct {
		mode, b, c    string
		budget, calls int
		fail          bool
	}{
		{"direct", "", "", 0, 0, false}, {"template", "", "", 0, 0, false}, {"synthesis", "", "", 4000, 1, false},
		{"deep", "review", "", 12000, 2, false}, {"deep", "monitor", "review", 12000, 3, false},
		{"deep", "monitor", "highlight", 12000, 3, true}, {"deep", "error", "", 12000, 2, true},
		{"deep", "other", "", 12000, 2, true}, {"deep", "monitor", "review", 1200, 0, true},
	} {
		t.Run(tc.mode+"-"+tc.b+"-"+tc.c, func(t *testing.T) {
			roles := map[string]int{}
			var lock sync.Mutex
			chat := func(_ context.Context, role, system, user string, limit int) (string, modelUsage, error) {
				lock.Lock()
				defer lock.Unlock()
				roles[role]++
				if roles[role] != 1 {
					t.Error("duplicate role")
				}
				action, id := "review", "f1"
				if role == "B" {
					action = tc.b
				}
				if role == "C" {
					action = tc.c
				}
				if action == "error" {
					return "", modelUsage{}, errors.New("timeout")
				}
				if action == "other" {
					id = "unrelated"
					action = "monitor"
				}
				raw, _ := json.Marshal(evidenceDecisions{[]evidenceChoice{{id, action}}})
				return string(raw), modelUsage{Input: 200, Output: 55}, nil
			}
			allowed := map[string]engine.VerifiedFact{"f1": {ID: "unit/q/m", Section: "unit", DisplayValue: "90%", Definition: "完成率", Evidence: []string{"q"}, Complete: true}}
			choices, err := chooseFacts(t.Context(), chat, engine.CompiledTopicPlan{Mode: tc.mode}, tc.budget, allowed, "")
			if len(roles) != tc.calls || tc.fail != (err != nil) || err != nil && len(choices) != 0 {
				t.Fatal(roles, choices, err)
			}
		})
	}
}

// TestDesignerIsolation 确保 A/B 独立读取相同输入，拒绝任一角色失联、同错或夹带查询语句。
func TestDesignerIsolation(t *testing.T) {
	for _, kind := range []string{"valid", "badB", "bothWrong", "extra", "unavailable", "question"} {
		t.Run(kind, func(t *testing.T) {
			chat := func(_ context.Context, role, system, user string, limit int) (string, modelUsage, error) {
				if user != "business only" {
					t.Error("unexpected shared state")
				}
				if role == "B" && kind == "unavailable" {
					return "", modelUsage{}, errors.New("timeout")
				}
				checks := profileChecks("retail")
				if kind == "bothWrong" || kind == "badB" && role == "B" {
					checks["low"] = "80"
				}
				p := body{"summary": "按店汇总", "checks": checks}
				if kind == "extra" {
					p["sql"] = "invalid"
				}
				if kind == "question" {
					p["questions"] = []string{"期间未确定"}
				}
				raw, _ := json.Marshal(p)
				return string(raw), modelUsage{Role: role}, nil
			}
			seals, err := designIndependently(t.Context(), chat, "retail", "business only", true)
			if len(seals) != 2 || (err == nil) != (kind == "valid") {
				t.Fatal(err)
			}
		})
	}
}

// TestCompareMeasures 验证阈值不一致即使现有样本恰好同分支，也不能只凭两个相同数值放行。
func TestCompareMeasures(t *testing.T) {
	a := engine.Measure{Label: "完成率", Rules: []string{"r"}, Formula: "percent", Decisions: []engine.Decision{{Op: "lt", Value: "90", Notice: "提醒"}}}
	values := []engine.MeasureValue{{Value: "100.00"}}
	old := compareMeasures([]engine.Measure{a}, values)
	a.Decisions[0].Op = "lte"
	if old == compareMeasures([]engine.Measure{a}, values) {
		t.Fatal("boundary change missed")
	}
}

// TestCompiledHTMLBoundary 来源行和标签一律按文本转义，只有服务端指定的样式标记可以进入流式响应。
func TestCompiledHTMLBoundary(t *testing.T) {
	report := &topicConclusionReport{Title: "<标题>", Sections: []topicConclusionBlock{{Layout: "table", Rows: [][]string{{"<b>输入</b>", "超额"}}}}}
	report.setStyledText("/sections/0/rows/0/1", []conclusionPart{{Text: "超额", Tone: "met"}})
	payload := compiledPayload(report)
	if payload.Title != "&lt;标题&gt;" || payload.Sections[0].Rows[0][0] != "&lt;b&gt;输入&lt;/b&gt;" || payload.Sections[0].Rows[0][1] == "超额" || report.Sections[0].Rows[0][1] != "超额" {
		t.Fatal(payload)
	}
}

// TestBudgetPairAlignment 拒绝名称相同但期间、编号、章节或证据不同的跨块拼接。
func TestBudgetPairAlignment(t *testing.T) {
	r := engine.VerifiedFact{Section: "one", Object: "a", Period: "2026-11", Metric: "rate", Unit: "%", Block: "q_revenue", Branch: "MET", DisplayValue: "100%", Complete: true, Evidence: []string{"rev"}}
	p := r
	p.Block = "q_profit"
	p.Branch = "LOW"
	p.DisplayValue = "70%"
	p.Evidence = []string{"profit"}
	if len(pairedBudgetFindings([]engine.VerifiedFact{r, p})) != 1 {
		t.Fatal("valid finding lost")
	}
	for _, mutate := range []func(*engine.VerifiedFact){
		func(f *engine.VerifiedFact) { f.Section = "other" }, func(f *engine.VerifiedFact) { f.Object = "b" },
		func(f *engine.VerifiedFact) { f.Period = "2026-10" }, func(f *engine.VerifiedFact) { f.Evidence = nil },
		func(f *engine.VerifiedFact) { f.Metric = "ytd" }, func(f *engine.VerifiedFact) { f.Complete = false },
	} {
		v := p
		mutate(&v)
		if len(pairedBudgetFindings([]engine.VerifiedFact{r, v})) != 0 {
			t.Fatal("unmatched finding")
		}
	}
}

// TestPlanRates 无定价时不把令牌用量显示成零成本。只有完整的非负输入和输出费率可用。
func TestPlanRates(t *testing.T) {
	for _, v := range []string{"", "null", `{"input":1}`, `{"input":0,"output":-1}`} {
		t.Setenv("RULEHUB_PLAN_USD_PER_MILLION", v)
		if _, ok := planRates(); ok {
			t.Fatal("bad pricing")
		}
	}
	t.Setenv("RULEHUB_PLAN_USD_PER_MILLION", `{"input":1.5,"output":2}`)
	if p, ok := planRates(); !ok || p.Input != 1.5 || p.Output != 2 {
		t.Fatal(p)
	}
}
