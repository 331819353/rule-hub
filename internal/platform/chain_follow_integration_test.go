//go:build rulehub_integration

package platform

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"rulehub/internal/engine"
	"rulehub/internal/sharedservices"
)

// TestFollowPreviewChainStored 在测试库中走一遍「先发布单元、后编排」：编排写入历史预览后自动补上链路并落库，
// 重复执行不产生新版本；配置不一致、结论未通过核验或没有权限时不发布。使用独立的临时租户，结束后删除。
func TestFollowPreviewChainStored(t *testing.T) {
	if os.Getenv("RULEHUB_VERIFY_PGVECTOR") != "1" {
		t.Skip("requires configured project PostgreSQL")
	}
	ctx := t.Context()
	db, err := sharedservices.OpenPostgres(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	record, config := previewedUnit(t)
	// 样例带有一条未通过的提示，先去掉，之后单独验证有提示时不自动发布。
	delete(record.Result["unitConclusion"].(map[string]any), "unverified")
	raw, _ := json.Marshal(record.Result["unitConclusion"])
	var report topicConclusionReport
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	one := 1
	tenant := newTenant("rulehub_check_"+randomToken()[:12], "链路补发测试", "formal", "owner", map[string]grant{"t": {Usable: []string{"OP", "GEN"}, Readable: []string{"OP", "GEN"}}})
	tenant.Sources = map[string]sourceRegistration{"src": {ID: "src"}}
	tenant.Resources["scenes"] = map[string]*object{"unit": {Code: "unit", OwnerID: "owner", DraftRevision: 1, Config: config, CurrentVersion: &one,
		Versions: map[int]*version{1: {Version: 1, Config: config, ChainDigest: chainDigest(config)}}, Publications: map[string]publication{}}}
	state, _ := json.Marshal(tenant)
	if _, err = db.Exec(ctx, "INSERT INTO rulehub_tenants(tenant_id,state) VALUES($1,$2)", tenant.ID, state); err != nil {
		t.Fatal(err)
	}
	// 只清理本次临时租户的行，历史预览随租户级联删除。
	defer func() {
		clean := context.WithoutCancel(ctx)
		for _, q := range []string{"DELETE FROM rulehub_audit_events WHERE scope_id=$1", "DELETE FROM rulehub_tenants WHERE tenant_id=$1"} {
			if _, err := db.Exec(clean, q, tenant.ID); err != nil {
				t.Error(err)
			}
		}
	}()

	s := &Server{store: store{db: db}, tables: map[string]engine.Table{"t": {ID: "t", SourceID: "src", Fields: []engine.Field{{ID: "OP", Alias: "OP", Type: "string"}, {ID: "GEN", Alias: "GEN", Type: "integer"}}}}}
	stored := func() *tenantState {
		fresh, err := s.store.load(ctx, db, tenant.ID, false)
		if err != nil {
			t.Fatal(err)
		}
		return fresh
	}
	follow := func(user string, cfg json.RawMessage, r topicConclusionReport) body {
		rq := &request{tenant: stored(), account: session{user: user}, r: httptest.NewRequestWithContext(ctx, "POST", "/", nil), id: "req-check"}
		s.saveEffectPreviewHistory(ctx, tenant.ID, "scenes", "unit", user, "", body{"unitConclusion": r}, previewHistoryMeta{ChainDigest: chainDigest(cfg)}, time.Now())
		return s.followPreviewChain(rq, "unit", cfg, &r)
	}

	unverified := report
	unverified.Unverified = []string{"待确认"}
	changed := json.RawMessage(strings.Replace(string(config), "只保留 import", "只保留 export", 1))
	if out := follow("owner", config, unverified); out != nil {
		t.Fatal("an unverified conclusion must wait for the author", out)
	}
	if out := follow("owner", changed, report); out != nil {
		t.Fatal("an unpublished draft must not become the chain", out)
	}
	if out := follow("stranger", config, report); out != nil {
		t.Fatal("publishing requires permission", out)
	}
	if state, _, _ := stored().Resources["scenes"]["unit"].unitChainState(); state != chainMissing {
		t.Fatal(state)
	}
	if out := follow("owner", config, report); out == nil || out["version"] != 1 || out["unitVersion"] != 1 {
		t.Fatal(out)
	}
	unit := stored().Resources["scenes"]["unit"]
	if state, version, chain := unit.unitChainState(); state != chainReady || version != 1 || chain == nil || chain.Version != 1 {
		t.Fatal(state, version, chain)
	}
	if out := follow("owner", config, report); out != nil || len(stored().Resources["scenes"]["unit"].Chains) != 1 {
		t.Fatal("a ready chain must not be published again", out)
	}
}
