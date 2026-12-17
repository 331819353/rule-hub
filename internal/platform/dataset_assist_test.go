package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// assistFixture 构造一个只有两个可读字段的接口来源，以及该来源的规则草稿。
func assistFixture(t *testing.T) (*Server, *request, assetSpec) {
	t.Helper()
	table := engine.Table{ID: "raw", SourceID: "source", Name: "销售明细", Kind: "apiResult", Fields: []engine.Field{
		{ID: "id", Alias: "编号", Type: "integer", ColumnName: "row_id"},
		{ID: "amount", Alias: "金额", Type: "decimal", ColumnName: "amount"},
	}}
	rq := &request{tenant: apiInputTenant(table), ownerMode: true}
	rq.account.user = "analyst"
	keys := []string{"id", "amount"}
	rq.tenant.MemberGrants = map[string]map[string]grant{"analyst": {"raw": {Usable: slices.Clone(keys), Readable: keys}}}
	s := &Server{}
	spec, err := s.datasetDraft(rq, table.ID)
	if err != nil {
		t.Fatal(err)
	}
	return s, rq, spec
}

// fakeAgent 启动一个模拟 DeerFlow 服务：校验令牌与 dataset-draft 请求，按 handler 作答。
func fakeAgent(t *testing.T, s *Server, handler func(w http.ResponseWriter, body unifiedAgentRequest)) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/v1/agent/run" || r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body unifiedAgentRequest
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Skill != "dataset-draft" || body.MCPURL != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		handler(w, body)
	}))
	t.Cleanup(server.Close)
	if err := s.ConfigureAgent(server.URL, "tok"); err != nil {
		t.Fatal(err)
	}
}

// TestAssistDatasetDraftCompleted 验证补齐结果覆盖草稿，结构输入不含业务记录，规则推断的内容被移除。
func TestAssistDatasetDraftCompleted(t *testing.T) {
	s, rq, spec := assistFixture(t)
	fakeAgent(t, s, func(w http.ResponseWriter, body unifiedAgentRequest) {
		raw, _ := json.Marshal(body.Input)
		if !strings.Contains(string(raw), `"column":"row_id"`) || !strings.Contains(string(raw), `"name":"销售明细"`) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"name":"销售订单明细","category":"销售","tags":"订单 明细","description":"每行一笔订单。",
			"fields":[{"id":"id","name":"订单编号","unit":"","description":"订单唯一编号"},{"id":"amount","name":"订单金额","unit":"元","description":"订单含税金额"},{"id":"ghost","name":"不存在"}]}`))
	})
	got, assist := s.assistDatasetDraft(t.Context(), rq, spec)
	if assist.Status != "completed" || got.Name != "销售订单明细" || got.Category != "销售" || got.Code != spec.Code {
		t.Fatal("unexpected draft", got, assist)
	}
	if len(got.Fields) != 2 || got.Fields[0].Name != "订单编号" || got.Fields[1].Unit != "元" || got.Fields[1].Description != "订单含税金额" {
		t.Fatal("fields not assisted", got.Fields)
	}
}

// TestAssistDatasetDraftFailed 验证智能体报错时不退回规则推断：分类、标签、说明、单位全部留空，名称保留来源名称。
func TestAssistDatasetDraftFailed(t *testing.T) {
	s, rq, spec := assistFixture(t)
	fakeAgent(t, s, func(w http.ResponseWriter, _ unifiedAgentRequest) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"model_output_invalid","reason":"validation_limit"}`))
	})
	got, assist := s.assistDatasetDraft(t.Context(), rq, spec)
	if assist.Status != "failed" || !strings.Contains(assist.Message, "人工补全") {
		t.Fatal("failure not reported", assist)
	}
	if got.Category != "" || got.Tags != "" || got.Description != "" || got.Name != spec.Name {
		t.Fatal("rule inference leaked into failed draft", got)
	}
	for _, f := range got.Fields {
		if f.Unit != "" || f.Description != "" || f.Name == "" {
			t.Fatal("field should keep source name and blank the rest", f)
		}
	}
	unconfigured, rq2, spec2 := assistFixture(t)
	if _, a := unconfigured.assistDatasetDraft(t.Context(), rq2, spec2); a.Status != "unavailable" {
		t.Fatal("missing agent not reported", a)
	}
}

// TestSkillAgentIsDeerFlow checks that the MCP skills run on the DeerFlow
// service once it is configured, and report no agent without it.
func TestSkillAgentIsDeerFlow(t *testing.T) {
	s := &Server{}
	if s.skillAgent() != nil {
		t.Fatal("no agent configured must give nil")
	}
	if err := s.ConfigureAgent("", "leftover-token"); err != nil || s.skillAgent() != nil {
		t.Fatalf("an empty URL must leave the agent disabled, got %v", err)
	}
	if err := s.ConfigureAgent("http://agent:8092", "agent-token"); err != nil {
		t.Fatal(err)
	}
	if got := s.skillAgent(); got == nil || got.endpoint != "http://agent:8092" {
		t.Fatalf("MCP skills must use DeerFlow, got %+v", got)
	}
}
