package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"rulehub/internal/engine"
)

func TestFixedLLMRulePolisherSuccessAndValidationRetry(t *testing.T) {
	var calls atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer polish-secret" {
			t.Errorf("unexpected auth %q", r.Header.Get("Authorization"))
		}
		var req chatCompletionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		if req.Temperature != 0 || req.Model != "polish-model" {
			t.Errorf("expected temperature=0 and model=polish-model, got %+v", req)
		}
		n := calls.Add(1)
		if n == 1 {
			// First attempt omits style rule id -> fails InheritDatasetScopes -> triggers retry with feedback
			_ = json.NewEncoder(w).Encode(body{
				"choices": []body{{"message": body{"content": `{"summary":"s","logicCards":[{"title":"库存","instruction":"库存不足3件补货","sourceRuleIds":["l1"]}],"styleCards":[],"changes":[],"conflicts":[]}`}}},
			})
			return
		}
		// Second attempt covers both rules cleanly (even wrapped in markdown fence)
		content := "```json\n" + `{
			"summary": "库存不足 3 件时触发补货并加粗提示",
			"logicCards": [{"title": "库存预警", "instruction": "库存小于 3 件时标记为需补货", "sourceRuleIds": ["l1"]}],
			"styleCards": [{"title": "预警加粗", "instruction": "补货项使用加粗警示样式", "sourceRuleIds": ["s1"]}],
			"changes": ["明确了库存阈值比较条件"],
			"conflicts": [],
			"fieldNotes": [{"sourceRuleIds": ["l1"], "datasetIds": ["stock"], "message": "已匹配库存数量字段"}]
		}` + "\n```"
		_ = json.NewEncoder(w).Encode(body{
			"choices": []body{{"message": body{"content": content}}},
		})
	}))
	defer mockLLM.Close()

	s := &Server{}
	if err := s.ConfigureRulePolisher(mockLLM.URL+"/v1", "polish-model", "polish-secret"); err != nil {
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
	var stages []string
	got, err := s.rulePolisher.polish(context.Background(), input, sent, func(ev piActivity) error {
		stages = append(stages, ev.Stage)
		return nil
	})
	if err != nil {
		t.Fatalf("polish failed: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 attempts (1 retry), got %d", calls.Load())
	}
	if got.Summary != "库存不足 3 件时触发补货并加粗提示" || len(got.LogicCards) != 1 || len(got.StyleCards) != 1 || len(got.FieldNotes) != 1 {
		t.Fatalf("unexpected optimization result: %+v", got)
	}
	// InheritDatasetScopes must have preserved the source dataset scope on l1's card.
	if len(got.LogicCards[0].DatasetIDs) != 1 || got.LogicCards[0].DatasetIDs[0] != "stock" {
		t.Fatalf("dataset scope not inherited: %+v", got.LogicCards[0])
	}
	if !strings.Contains(strings.Join(stages, ","), "retrying") {
		t.Fatalf("expected retrying activity stage, got %v", stages)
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
