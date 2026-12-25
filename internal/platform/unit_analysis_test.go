package platform

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"rulehub/internal/engine"
)

func TestTransportScalarKeepsNumbersExact(t *testing.T) {
	if transportScalar(json.Number("9007199254740993")) != "9007199254740993" ||
		transportScalar(2) != "2" || transportScalar("东") != "东" || transportScalar(nil) != nil {
		t.Fatal("transportScalar altered exact values")
	}
}

// TestTopicUnitsUseUnifiedPiAgentWithRuleConfigMCP verifies that writeUnitConclusions
// dispatches a scoped rule-configuration MCP token to the unified Pi Agent, the Pi
// Agent pulls context + queries data + submits a grounded unit conclusion via MCP,
// and an empty unit is marked missing without calling Pi.
func TestTopicUnitsUseUnifiedPiAgentWithRuleConfigMCP(t *testing.T) {
	s := new(Server)
	mcpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.ServeHTTP(w, r)
	}))
	defer mcpServer.Close()
	if err := s.ConfigureInternalURL(mcpServer.URL); err != nil {
		t.Fatal(err)
	}

	var calls, skills []string
	piServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.Path)
		if r.URL.Path != "/internal/v1/agent/run" {
			t.Errorf("unexpected path %q", r.URL.Path)
			http.Error(w, "bad path", http.StatusNotFound)
			return
		}
		var req unifiedAgentRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode agent run req: %v", err)
			return
		}
		if req.ExecutionToken == "" {
			t.Errorf("unexpected agent run req: %+v", req)
		}
		skills = append(skills, req.Skill)
		// Call MCP get_unit_context -> query_dataset -> submit_unit_conclusion
		rpcCall := func(method string, params any) map[string]any {
			payload, _ := json.Marshal(body{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
			httpReq, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, req.MCPURL, bytes.NewReader(payload))
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq.Header.Set("Authorization", "Bearer "+req.ExecutionToken)
			resp, err := http.DefaultClient.Do(httpReq)
			if err != nil {
				t.Fatalf("mcp %s failed: %v", method, err)
			}
			defer resp.Body.Close()
			var out map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&out)
			return out
		}
		if req.Skill == mcpProcessingPlanDomain {
			rpcCall("tools/call", body{"name": "run_processing_plan", "arguments": body{
				"recipes": []body{{"name": "地区金额", "steps": []body{{"op": "aggregate", "ruleRef": "L1", "groupBy": []string{"region"},
					"metrics": []body{{"alias": "金额合计", "op": "sum", "field": "amount"}}}}}},
				"outputs": []body{{"from": "地区金额", "grain": []string{"region"}, "fields": []string{"region", "金额合计"}, "usedBy": []body{{"type": "conclusion", "focus": "各地区金额"}}}},
			}})
			rpcCall("tools/call", body{"name": "submit_processing_plan", "arguments": body{}})
			_, _ = w.Write([]byte(`{"submitted":true}`))
			return
		}
		ctxResp := rpcCall("tools/call", body{"name": "get_unit_context", "arguments": body{}})
		structured := ctxResp["result"].(map[string]any)["structuredContent"].(map[string]any)
		if structured["designMarkdown"] != "## 地区" {
			t.Errorf("unexpected unit context: %+v", structured)
		}
		submitResp := rpcCall("tools/call", body{
			"name": "submit_unit_conclusion",
			"arguments": body{
				"title":      "订单地区分析",
				"sections":   []body{{"heading": "地区汇总", "layout": "bullets", "items": []string{"华东金额 300 元"}}},
				"references": []body{{"dataset": "d1", "row": 2}},
			},
		})
		accepted := submitResp["result"].(map[string]any)["structuredContent"].(map[string]any)
		if accepted["accepted"] != true {
			t.Fatalf("submit_unit_conclusion not accepted: %+v", accepted)
		}
		_ = json.NewEncoder(w).Encode(accepted["conclusion"])
	}))
	defer piServer.Close()

	// This mock Pi only serves the main skills; independent recompute has its own tests (recompute_test.go).
	_ = s.ConfigureRecompute(recomputeOff)
	if err := s.ConfigureAgent(piServer.URL, "test"); err != nil {
		t.Fatal(err)
	}
	job := &unitAnalysisJob{
		title:  "订单",
		design: "## 地区",
		logic:  []engine.AgentRule{{RuleID: "l1", Name: "分组", Instruction: "按地区汇总金额", Enabled: true}},
		meta:   mcpSessionMeta{TenantID: "t1", Actor: "u1", Mode: "preview"},
	}
	job.add("u", "订单", "orders", "订单", effectSample{Result: engine.Result{
		Columns: []engine.Column{{Field: "region", Label: "地区", Type: "string"}, {Field: "amount", Label: "金额", Type: "decimal"}},
		Rows: []engine.Row{
			{Data: map[string]any{"region": "west", "amount": json.Number("50")}},
			{Data: map[string]any{"region": "east", "amount": json.Number("300")}},
		},
	}})
	units := []topicUnitConclusion{{Unit: "订单", analysis: job}, {Unit: "空", analysis: &unitAnalysisJob{title: "空"}}}
	if err := s.writeUnitConclusions(t.Context(), units); err != nil {
		t.Fatal(err)
	}
	report := units[0].Report
	if len(calls) != 2 || skills[0] != mcpProcessingPlanDomain || skills[1] != mcpRuleConfigDomain || report == nil || report.Method != "unit-analysis" || len(report.Evidence) != 1 || report.Evidence[0].Data["region"] != "east" {
		t.Fatalf("calls %v report %+v", calls, report)
	}
	if units[1].Status != unitStatusMissing || units[1].Report != nil {
		t.Fatalf("empty unit %+v", units[1])
	}
}
