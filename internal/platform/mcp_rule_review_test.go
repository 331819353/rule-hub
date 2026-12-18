package platform

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// reviewFixture 返回一条退款规则及其字段字典。
func reviewFixture() ([]qualifyCard, map[string]optimizationDataset) {
	fields := map[string]optimizationDataset{"orders": {Name: "订单", Fields: []optimizationField{{Field: "status", Label: "状态", Type: "string"}, {Field: "amt", Label: "金额", Type: "decimal"}}}}
	return []qualifyCard{{ID: "L1", Title: "大额", Text: "只统计金额大于 1000 的订单", Datasets: []string{"orders"}}}, fields
}

// TestRuleReviewSubmit 断言与判定条件逐条核对：缺少规则、字段不在字典、表达式无法解析都退回；
// 字段标签换成字段原值；最后一次提交只保留有效内容。
func TestRuleReviewSubmit(t *testing.T) {
	cards, fields := reviewFixture()
	submit := func(h *ruleReviewHandler, raw string) (bool, string) {
		r := h.call(t.Context(), "submit_review", json.RawMessage(raw))
		return !r.IsError, r.Content[0].Text
	}
	h := &ruleReviewHandler{task: reviewAssertions, cards: cards, fields: fields}
	if ok, text := submit(h, `{"cards":[]}`); ok || !strings.Contains(text, "缺少规则 L1") {
		t.Fatal(text)
	}
	const good = `{"kind":"rows_match","datasetId":"orders","description":"大额","conditions":[{"field":"金额","op":"gt","value":1000}]}`
	const bad = `{"kind":"rows_match","datasetId":"orders","description":"x","conditions":[{"field":"不存在","op":"gt","value":1}]}`
	if ok, text := submit(h, `{"cards":[{"id":"L1","assertions":[`+good+`,`+bad+`]}]}`); ok || !strings.Contains(text, "第 2 条断言无效") || h.accepted() != nil {
		t.Fatal(text)
	}
	if ok, text := submit(h, `{"platformFinalSubmission":true,"cards":[{"id":"L1","assertions":[`+bad+`,`+good+`]}]}`); !ok {
		t.Fatal(text)
	}
	if got := h.accepted()["L1"].Assertions; len(got) != 1 || got[0].Conditions[0].Field != "amt" || got[0].ID != "a1" {
		t.Fatalf("%+v", got)
	}

	h = &ruleReviewHandler{task: reviewBranches, cards: cards, fields: fields}
	if ok, text := submit(h, `{"cards":[{"id":"L1","branches":[{"group":"g","priority":1,"when":"{利润} > 1","expect":"present"}]}]}`); ok || !strings.Contains(text, "无法解析") {
		t.Fatal(text)
	}
	if ok, text := submit(h, `{"cards":[{"id":"L1","branches":[{"group":"g","priority":1,"when":"{金额} > 1000","expect":"present"}]}]}`); !ok || len(h.accepted()["L1"].Branches) != 1 {
		t.Fatal(text)
	}
	for _, h := range []*ruleReviewHandler{{task: reviewAssertions}, {task: reviewBranches}} {
		raw, _ := json.Marshal(h.tools())
		if strings.Contains(string(raw), `"assertions":{`) != (h.task == reviewAssertions) {
			t.Fatal(string(raw))
		}
	}
}

// TestSkillReviewer 复核经独立的技能会话完成：请求不含润色时写的断言；反馈轮带回自己的上一轮断言；
// 表述断言的修订交回润色技能。
func TestSkillReviewer(t *testing.T) {
	s := new(Server)
	platform := httptest.NewServer(http.HandlerFunc(s.ServeHTTP))
	defer platform.Close()
	if err := s.ConfigureInternalURL(platform.URL); err != nil {
		t.Fatal(err)
	}
	var skills, contexts []string
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req unifiedAgentRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		call := func(name string, args any) map[string]any {
			payload, _ := json.Marshal(body{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": body{"name": name, "arguments": args}})
			httpReq, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, req.MCPURL, bytes.NewReader(payload))
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq.Header.Set("Authorization", "Bearer "+req.ExecutionToken)
			resp, err := http.DefaultClient.Do(httpReq)
			if err != nil {
				t.Error(err)
				return nil
			}
			defer resp.Body.Close()
			var out struct {
				Result struct {
					StructuredContent map[string]any `json:"structuredContent"`
				} `json:"result"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&out)
			return out.Result.StructuredContent
		}
		read, submit := "get_review_request", "submit_review"
		if req.Skill == mcpRulePolishDomain {
			read, submit = "get_polish_context", "submit_polished_rules"
		}
		request := call(read, body{})
		raw, _ := json.Marshal(request)
		skills, contexts = append(skills, req.Skill), append(contexts, string(raw))
		args := body{"cards": []body{{"id": "L1", "assertions": []body{{"kind": "rows_match", "datasetId": "orders", "description": "大额", "conditions": []body{{"field": "amt", "op": "gt", "value": 1000}}}}}}}
		switch request["task"] {
		case reviewBranches:
			args = body{"cards": []body{{"id": "L1", "branches": []body{}}}}
		case "revise_statements":
			args = body{"statements": []body{{"kind": "statement", "description": "修订后"}}}
		}
		_ = json.NewEncoder(w).Encode(call(submit, args)["conclusion"])
	}))
	defer agent.Close()
	if err := s.ConfigureAgent(agent.URL, "test"); err != nil {
		t.Fatal(err)
	}
	cards, fields := reviewFixture()
	v := &skillReviewer{s: s, title: "订单", meta: mcpSessionMeta{TenantID: "t1", Actor: "u1", Mode: "preview"}}

	result := &engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "大额", Instruction: cards[0].Text, Assertions: []engine.RuleAssertion{{
		ID: "a1", Kind: engine.AssertionRowsMatch, DatasetID: "orders", Description: "润色者的断言", Conditions: []engine.AssertionCondition{{Field: "amt", Op: "gt", Value: json.Number("1000")}}}}}}}
	qualifyRuleAssertions(t.Context(), result, fields, nil, v, nil)
	if len(result.AssertionQualification) != 1 || result.AssertionQualification[0].Source != "independent" || result.AssertionQualification[0].BoundaryRows == 0 {
		t.Fatalf("%+v", result.AssertionQualification)
	}
	for _, c := range contexts {
		if strings.Contains(c, "润色者的断言") {
			t.Fatal("the independent review must not see the polisher's assertions")
		}
	}
	skills, contexts = nil, nil
	mine, err := v.author(t.Context(), cards, fields, nil, map[string][]string{"L1": {"第 3 行有问题"}}, map[string][]engine.RuleAssertion{"L1": {{Description: "我的上一轮"}}})
	if err != nil || len(mine["L1"]) != 1 || !strings.Contains(contexts[0], "第 3 行有问题") || !strings.Contains(contexts[0], "我的上一轮") {
		t.Fatal(err, mine, contexts)
	}
	branches, err := v.readBranches(t.Context(), cards, fields, nil, nil)
	if err != nil || branches["L1"] == nil {
		t.Fatal(err, branches)
	}
	revised, err := v.reviseStatements(t.Context(), cards[0], []engine.StatementAssertion{{Description: "原断言"}}, []string{"缺口"}, fields, nil, nil)
	if err != nil || len(revised) != 1 || revised[0].Description != "修订后" {
		t.Fatal(err, revised)
	}
	if want := []string{mcpRuleReviewDomain, mcpRuleReviewDomain, mcpRulePolishDomain}; !slices.Equal(skills, want) {
		t.Fatal(fmt.Sprint(skills))
	}
}
