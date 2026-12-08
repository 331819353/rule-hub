package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

type largeMemorySource struct {
	rows []engine.RawRow
}

func (m largeMemorySource) Tables(context.Context) ([]engine.Table, error) {
	return []engine.Table{{
		ID:                  "tbl_large",
		Name:                "Large Orders",
		OrganizationFieldID: "org",
		SortKeyFieldIDs:     []string{"id"},
		Fields: []engine.Field{
			{ID: "id", ColumnName: "id", Alias: "id", Type: "integer"},
			{ID: "org", ColumnName: "org", Alias: "org", Type: "string"},
			{ID: "amount", ColumnName: "amount", Alias: "amount", Type: "integer"},
		},
	}}, nil
}

func (m largeMemorySource) Rows(_ context.Context, _ string, _ []string) ([]engine.RawRow, error) {
	return m.rows, nil
}

func (m largeMemorySource) Check(context.Context, string) error { return nil }

func (m largeMemorySource) ConnectionConfig(string) (dbconnection.Config, bool) {
	return dbconnection.Config{}, false
}

func TestCompleteDatasetReadsAllRowsBeyondSampleLimit(t *testing.T) {
	const totalRows = dbconnection.MaxLocalResultRows + 500
	rows := make([]engine.RawRow, totalRows)
	for i := range totalRows {
		rows[i] = engine.RawRow{"id": int64(i + 1), "org": "org_a", "amount": int64(10)}
	}
	src := largeMemorySource{rows: rows}
	tables, err := src.Tables(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	table := tables[0]
	s := &Server{
		source: src,
		tables: map[string]engine.Table{table.ID: table},
	}
	grants := map[string]grant{
		table.ID: {
			Organizations: []string{"org_a"},
			Usable:        []string{"id", "org", "amount"},
			Readable:      []string{"id", "org", "amount"},
		},
	}
	tenant := &tenantState{
		ID:           "tenant_full",
		MemberGrants: map[string]map[string]grant{"analyst": grants},
	}
	rq := &request{
		r:       httptest.NewRequest(http.MethodPost, "/", nil).WithContext(t.Context()),
		tenant:  tenant,
		account: session{user: "analyst"},
	}
	cfg := engine.Config{
		Name:      "Full Dataset Unit",
		DataScope: engine.Scope{TableID: table.ID},
		Columns: []engine.ConfigColumn{
			{FieldID: "id", Label: "ID", Visible: true},
			{FieldID: "amount", Label: "Amount", Visible: true},
		},
	}

	got, partial, err := s.collectCompleteEffectDataset(rq, cfg, "")
	if err != nil {
		t.Fatalf("collectCompleteEffectDataset failed: %v", err)
	}
	if partial != nil || got.Truncated || got.ScanLimited {
		t.Fatalf("expected complete full dataset, got partial=%v truncated=%t scanLimited=%t", partial, got.Truncated, got.ScanLimited)
	}
	if len(got.Rows) != totalRows {
		t.Fatalf("expected %d rows, got %d", totalRows, len(got.Rows))
	}

	actor := &caller{ID: "caller_full", Data: grants}
	binding, ok := s.resolveTable(tenant, table.ID)
	if !ok {
		t.Fatal("failed to resolve table")
	}
	pub, _, pubPartial, err := s.publishedRawDataset(rq, actor, cfg, binding, publicDataset{DatasetID: "", Fields: []string{"id", "amount"}}, nil)
	if err != nil {
		t.Fatalf("publishedRawDataset failed: %v", err)
	}
	if pubPartial != nil || pub.Truncated || pub.ScanLimited {
		t.Fatalf("expected complete published dataset, got partial=%v truncated=%t scanLimited=%t", pubPartial, pub.Truncated, pub.ScanLimited)
	}
	if len(pub.Rows) != totalRows {
		t.Fatalf("expected %d published rows, got %d", totalRows, len(pub.Rows))
	}
}

func TestVerifyPreviewTableScopesInvalidatesGrantChanges(t *testing.T) {
	table := engine.Table{
		ID:                  "tbl_sales",
		Name:                "Sales",
		SourceID:            "src1",
		OrganizationFieldID: "org",
		SortKeyFieldIDs:     []string{"id"},
		Fields: []engine.Field{
			{ID: "id", ColumnName: "id", Type: "integer"},
			{ID: "org", ColumnName: "org", Type: "string"},
		},
	}
	tenant := &tenantState{
		ID: "t1",
		Sources: map[string]sourceRegistration{
			"src1": {ID: "src1"},
		},
		ResultRegistrations: map[string]resultRegistration{
			table.ID: {Table: table},
		},
		MemberGrants: map[string]map[string]grant{
			"alice": {
				table.ID: {Organizations: []string{"east"}, Readable: []string{"id", "org"}},
			},
		},
	}
	s := &Server{}
	rq := &request{tenant: tenant, account: session{user: "alice"}}
	binding, _ := s.resolveTable(tenant, table.ID)
	scopes := map[string]string{
		table.ID: sourceEffectScope(rq, binding, tenant.MemberGrants["alice"][table.ID]),
	}
	if !s.verifyPreviewTableScopes(rq, "", scopes) {
		t.Fatal("expected matching grant scope to verify")
	}
	// Disabling the source must invalidate saved preview history.
	tenant.Sources["src1"] = sourceRegistration{ID: "src1", Disabled: true}
	if s.verifyPreviewTableScopes(rq, "", scopes) {
		t.Fatal("expected disabled source to invalidate history")
	}
	tenant.Sources["src1"] = sourceRegistration{ID: "src1"}
	// Narrowing organization access must invalidate saved preview history.
	tenant.MemberGrants["alice"][table.ID] = grant{Organizations: []string{"west"}, Readable: []string{"id", "org"}}
	if s.verifyPreviewTableScopes(rq, "", scopes) {
		t.Fatal("expected changed organization grant to invalidate history")
	}
	// Revoking table access must invalidate saved preview history.
	tenant.MemberGrants["alice"][table.ID] = grant{Organizations: []string{"east"}, Readable: []string{"id", "org"}, Revoked: true}
	if s.verifyPreviewTableScopes(rq, "", scopes) {
		t.Fatal("expected revoked grant to invalidate history")
	}
}

func TestUnitAnalysisDailyCacheHitAndRefreshOverwrite(t *testing.T) {
	client := testDailyRedis(t)
	s := &Server{dailyCache: client}
	mcpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.ServeHTTP(w, r)
	}))
	defer mcpServer.Close()
	if err := s.ConfigureInternalURL(mcpServer.URL); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	piServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		var req unifiedAgentRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		title := "初次结论"
		if n > 1 {
			title = "刷新后结论"
		}
		payload, _ := json.Marshal(body{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": body{
				"name": "submit_unit_conclusion",
				"arguments": body{
					"title":      title,
					"sections":   []body{{"heading": "摘要", "layout": "bullets", "items": []string{title}}},
					"references": []body{{"dataset": "d1", "row": 1}},
				},
			},
		})
		httpReq, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, req.MCPURL, bytes.NewReader(payload))
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Authorization", "Bearer "+req.ExecutionToken)
		resp, err := http.DefaultClient.Do(httpReq)
		if err != nil {
			t.Fatalf("mcp submit failed: %v", err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		accepted := out["result"].(map[string]any)["structuredContent"].(map[string]any)
		_ = json.NewEncoder(w).Encode(accepted["conclusion"])
	}))
	defer piServer.Close()
	if err := s.ConfigurePiAgent(piServer.URL, "test"); err != nil {
		t.Fatal(err)
	}

	cacheEntry := newDailyCacheEntry(client, time.Now(), "unit-conclusion-test", randomToken())
	defer client.Del(context.Background(), cacheEntry.key)

	makeJob := func(refresh bool) *unitAnalysisJob {
		job := &unitAnalysisJob{
			title:   "销售分析",
			design:  "## 摘要",
			meta:    mcpSessionMeta{TenantID: "t1", Actor: "u1", Mode: "preview"},
			cache:   cacheEntry,
			refresh: refresh,
		}
		job.add("s1", "销售分析", "d1", "销售表", effectSample{Result: engine.Result{
			Columns: []engine.Column{{Field: "amount", Label: "金额", Type: "integer"}},
			Rows:    []engine.Row{{Data: map[string]any{"amount": 100}}},
		}})
		return job
	}

	r1, err := s.runUnitAnalysis(t.Context(), makeJob(false))
	if err != nil || r1 == nil || r1.Title != "初次结论" || calls.Load() != 1 {
		t.Fatalf("first run unexpected: report=%+v calls=%d err=%v", r1, calls.Load(), err)
	}
	// Second run without refresh must hit Redis cache without calling Pi Agent.
	r2, err := s.runUnitAnalysis(t.Context(), makeJob(false))
	if err != nil || r2 == nil || r2.Title != "初次结论" || calls.Load() != 1 {
		t.Fatalf("second run should hit cache: report=%+v calls=%d err=%v", r2, calls.Load(), err)
	}
	// Manual refresh must call Pi Agent and overwrite Redis cache.
	r3, err := s.runUnitAnalysis(t.Context(), makeJob(true))
	if err != nil || r3 == nil || r3.Title != "刷新后结论" || calls.Load() != 2 {
		t.Fatalf("refresh run unexpected: report=%+v calls=%d err=%v", r3, calls.Load(), err)
	}
	// Subsequent non-refresh run must see the overwritten refreshed value.
	r4, err := s.runUnitAnalysis(t.Context(), makeJob(false))
	if err != nil || r4 == nil || r4.Title != "刷新后结论" || calls.Load() != 2 {
		t.Fatalf("post-refresh cached run unexpected: report=%+v calls=%d err=%v", r4, calls.Load(), err)
	}
}
