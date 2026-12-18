package platform

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestRulePolishSkillOverMCP 模拟 DeerFlow 规则润色技能：经 MCP 读取草稿与字段字典，
// 第一次提交缺少类别、漏掉样式草稿而被逐条退回，修正后提交被接受；结果保留三类规则类别并继承草稿的数据集范围。
func TestRulePolishSkillOverMCP(t *testing.T) {
	s := new(Server)
	mcpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.ServeHTTP(w, r) }))
	defer mcpServer.Close()
	if err := s.ConfigureInternalURL(mcpServer.URL); err != nil {
		t.Fatal(err)
	}
	var feedback string
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req unifiedAgentRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Skill != mcpRulePolishDomain || req.ExecutionToken == "" {
			t.Errorf("unexpected agent request %+v %v", req, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		call := func(name string, args any) map[string]any {
			payload, _ := json.Marshal(body{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": body{"name": name, "arguments": args}})
			httpReq, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, req.MCPURL, bytes.NewReader(payload))
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq.Header.Set("Authorization", "Bearer "+req.ExecutionToken)
			resp, err := http.DefaultClient.Do(httpReq)
			if err != nil {
				t.Fatalf("mcp %s: %v", name, err)
			}
			defer resp.Body.Close()
			var out map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&out)
			return out["result"].(map[string]any)["structuredContent"].(map[string]any)
		}
		ctx := call("get_polish_context", body{})
		if ctx["title"] != "库存" || ctx["drafts"] == nil || ctx["datasets"] == nil {
			t.Errorf("unexpected context %+v", ctx)
		}
		rejected := call("submit_polished_rules", body{
			"logicCards": []body{{"title": "库存预警", "instruction": "库存小于 3 件时标记为需补货", "sourceRuleIds": []string{"l1"}}},
			"styleCards": []body{}, "changes": []string{}, "conflicts": []body{},
		})
		feedback, _ = rejected["feedback"].(string)
		accepted := call("submit_polished_rules", body{
			"summary": "库存不足 3 件时补货并加粗提示",
			"logicCards": []body{
				{"title": "只看缺货商品", "category": "filter", "instruction": "只保留库存小于 3 件的商品", "sourceRuleIds": []string{"l1"}},
				{"title": "补货件数", "category": "calculation", "instruction": "统计需补货的商品数量", "sourceRuleIds": []string{"l1"}},
			},
			"styleCards": []body{{"title": "预警加粗", "category": "display", "instruction": "需补货的商品名称加粗", "sourceRuleIds": []string{"s1"}}},
			"changes":    []string{"把补货规则拆成过滤与计算两张卡片"}, "conflicts": []body{},
		})
		if accepted["accepted"] != true {
			t.Errorf("valid submission rejected: %+v", accepted)
		}
		_ = json.NewEncoder(w).Encode(accepted["conclusion"])
	}))
	defer agent.Close()
	if err := s.ConfigureAgent(agent.URL, "test"); err != nil {
		t.Fatal(err)
	}
	drafts := ruleDrafts{
		Logic: []engine.AgentRule{{RuleID: "l1", Name: "库存", Enabled: true, Instruction: "库存不足3件补货", RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"stock"}}}},
		Style: []engine.AgentRule{{RuleID: "s1", Name: "样式", Enabled: true, Instruction: "补货项加粗"}},
	}
	sent := drafts.forOptimization()
	input := body{
		"drafts":        body{"logic": optimizationRuleText(sent.Logic), "style": optimizationRuleText(sent.Style)},
		"datasets":      map[string]string{"stock": "库存表"},
		"datasetFields": map[string]any{},
	}
	got, err := s.runRulePolish(t.Context(), mcpSessionMeta{TenantID: "t1", Actor: "u1", Mode: "preview"}, rulePolishTask{Title: "库存", Input: input, Sent: sent}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"缺少类别", "s1「补货项加粗」没有被任何卡片或冲突覆盖"} {
		if !strings.Contains(feedback, want) {
			t.Errorf("feedback %q missing %q", feedback, want)
		}
	}
	if len(got.LogicCards) != 2 || got.LogicCards[0].Category != engine.CardFilter || got.LogicCards[1].Category != engine.CardCalculation ||
		len(got.StyleCards) != 1 || got.StyleCards[0].Category != engine.CardDisplay || !got.Categorized() {
		t.Fatalf("unexpected polish %+v", got)
	}
	if len(got.LogicCards[0].DatasetIDs) != 1 || got.LogicCards[0].DatasetIDs[0] != "stock" {
		t.Fatalf("dataset scope not inherited: %+v", got.LogicCards[0])
	}
}

// TestRuleCardCategory 样式卡片只能是展示规则，类别须为三类之一；旧版润色未标类别仍可读取。
func TestRuleCardCategory(t *testing.T) {
	logic := []engine.AgentRule{{RuleID: "l1", Name: "a", Enabled: true, Instruction: "x"}}
	style := []engine.AgentRule{{RuleID: "s1", Name: "b", Enabled: true, Instruction: "y"}}
	build := func(logicCategory, styleCategory string) engine.RuleOptimization {
		return engine.RuleOptimization{Changes: []string{}, Conflicts: []engine.RuleConflict{},
			LogicCards: []engine.RuleCard{{Title: "t", Instruction: "i", Category: logicCategory, SourceRuleIDs: []string{"l1"}}},
			StyleCards: []engine.RuleCard{{Title: "t", Instruction: "i", Category: styleCategory, SourceRuleIDs: []string{"s1"}}}}
	}
	for _, c := range []struct {
		logic, style string
		ok           bool
	}{{"", "", true}, {"filter", "display", true}, {"display", "display", true}, {"filter", "calculation", false}, {"other", "display", false}} {
		if got := engine.ValidateRuleOptimization(build(c.logic, c.style), logic, style); got != c.ok {
			t.Errorf("%s/%s: got %v", c.logic, c.style, got)
		}
	}
}

func TestNormalizeChatCompletionsURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://api.deepseek.com":                   "https://api.deepseek.com/chat/completions",
		"https://api.deepseek.com/":                  "https://api.deepseek.com/chat/completions",
		"https://api.openai.com/v1":                  "https://api.openai.com/v1/chat/completions",
		"https://api.openai.com/v1/chat/completions": "https://api.openai.com/v1/chat/completions",
	} {
		got, err := normalizeChatCompletionsURL(raw)
		if err != nil || got != want {
			t.Errorf("normalizeChatCompletionsURL(%q) = (%q, %v), want %q", raw, got, err, want)
		}
	}
}

func TestRequireNoRuleConflictsBlocksPublishWhenUnresolved(t *testing.T) {
	drafts := ruleDrafts{
		Logic: []engine.AgentRule{
			{RuleID: "r1", Enabled: true, Instruction: "大于 100 预警"},
			{RuleID: "r2", Enabled: true, Instruction: "小于 100 预警"},
		},
	}
	rawWithConflicts, _ := json.Marshal(body{
		"name":            "冲突规则",
		"agentLogicRules": drafts.Logic,
		"ruleOptimization": engine.RuleOptimization{
			DraftFingerprint: drafts.fingerprint(),
			LogicCards:       []engine.RuleCard{},
			StyleCards:       []engine.RuleCard{},
			Changes:          []string{},
			Conflicts:        []engine.RuleConflict{{SourceRuleIDs: []string{"r1", "r2"}, Message: "阈值方向冲突"}},
		},
	})
	err := requireNoRuleConflicts(rawWithConflicts)
	if err == nil || asProblem(err).Code != "RULE_OPTIMIZATION_CONFLICTS" || asProblem(err).Status != 422 {
		t.Fatalf("expected 422 RULE_OPTIMIZATION_CONFLICTS, got %v", err)
	}

	rawClean, _ := json.Marshal(body{
		"name":            "无冲突规则",
		"agentLogicRules": drafts.Logic[:1],
		"ruleOptimization": engine.RuleOptimization{
			DraftFingerprint: (ruleDrafts{Logic: drafts.Logic[:1]}).fingerprint(),
			LogicCards:       []engine.RuleCard{{Title: "预警", Instruction: "大于 100 预警", SourceRuleIDs: []string{"r1"}}},
			StyleCards:       []engine.RuleCard{},
			Changes:          []string{},
			Conflicts:        []engine.RuleConflict{},
		},
	})
	if err := requireNoRuleConflicts(rawClean); err != nil {
		t.Fatalf("clean optimization should not block publish: %v", err)
	}
	_ = fmt.Sprint("ok")
}
