package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"rulehub/internal/apiconnection"
	"rulehub/internal/engine"
)

// execOnlyTx stands in for the request transaction: deleting a source only
// removes its stored credentials, so Exec is the one call the test needs.
type execOnlyTx struct {
	pgx.Tx
	statements int
}

// Exec records the statement and reports success without a database.
func (tx *execOnlyTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	tx.statements++
	return pgconn.CommandTag{}, nil
}

// sourceDeleteFixture 让发起请求的账号拥有连接和可选的分析单元草稿。
// 只有当前账号可见的引用才能在删除冲突中返回编码。
func sourceDeleteFixture(sceneReadsTable bool) (*Server, *request, *execOnlyTx) {
	const owner = "source_owner"
	table := engine.Table{ID: "tbl_api", SourceID: "src_api", Kind: "apiResult"}
	scenes := map[string]*object{}
	if sceneReadsTable {
		scenes["unit_orders"] = &object{OwnerID: owner, Config: json.RawMessage(`{"datasets":[{"datasetId":"api","tableId":"tbl_api"}]}`)}
	}
	tenant := &tenantState{
		Status:  "formal",
		Sources: map[string]sourceRegistration{"src_api": {ID: "src_api", OwnerID: owner, Name: "接口"}},
		ResultRegistrations: map[string]resultRegistration{
			"tbl_api":   {Table: table, API: &apiconnection.ResultEndpoint{RecordsPath: "$.rows"}},
			"tbl_other": {Table: engine.Table{ID: "tbl_other", SourceID: "src_other"}},
		},
		MemberGrants: map[string]map[string]grant{"analyst": {"tbl_api": {}, "tbl_other": {}}},
		Resources:    map[string]map[string]*object{"scenes": scenes},
	}
	tx := &execOnlyTx{}
	rq := &request{tenant: tenant, tx: tx, ownerMode: true, account: session{user: owner},
		r: httptest.NewRequest(http.MethodDelete, "/api/v1/sources/src_api", nil)}
	return &Server{}, rq, tx
}

// An API connection registers its interface results by itself; when nothing
// downstream reads them, deleting the connection removes them as well.
func TestDeleteSourceRemovesUnreferencedResultTables(t *testing.T) {
	server, rq, tx := sourceDeleteFixture(false)
	if _, status, err := server.deleteSource(rq, rq.tenant.Sources["src_api"]); err != nil || status != http.StatusOK {
		t.Fatalf("an unreferenced API source should be deletable, got %d %v", status, err)
	}
	if _, ok := rq.tenant.Sources["src_api"]; ok {
		t.Fatal("the source is still registered")
	}
	if _, ok := rq.tenant.ResultRegistrations["tbl_api"]; ok {
		t.Fatal("the source's result table was not removed")
	}
	if _, ok := rq.tenant.ResultRegistrations["tbl_other"]; !ok {
		t.Fatal("another source's result table must stay")
	}
	if _, ok := rq.tenant.MemberGrants["analyst"]["tbl_api"]; ok {
		t.Fatal("member grants on the removed table must be dropped")
	}
	if tx.statements != 1 {
		t.Fatalf("expected the credentials delete to run once, ran %d", tx.statements)
	}
}

// A result table still read by a scene keeps blocking the delete, and the
// conflict names the scene so the user knows what to change.
func TestDeleteSourceBlockedByReferencedResultTable(t *testing.T) {
	server, rq, tx := sourceDeleteFixture(true)
	_, _, err := server.deleteSource(rq, rq.tenant.Sources["src_api"])
	p := asProblem(err)
	if err == nil || p.Status != http.StatusConflict || p.Code != "DEPENDENCY_CONFLICT" {
		t.Fatalf("expected a dependency conflict, got %v", err)
	}
	if codes, _ := p.Details["sceneCodes"].([]string); !slices.Equal(codes, []string{"unit_orders"}) {
		t.Fatalf("conflict should name the referencing scene, got %+v", p.Details)
	}
	if _, ok := rq.tenant.ResultRegistrations["tbl_api"]; !ok || tx.statements != 0 {
		t.Fatal("a blocked delete must leave the source and its tables untouched")
	}
	if _, ok := rq.tenant.Sources["src_api"]; !ok {
		t.Fatal("a blocked delete must keep the source")
	}
}

// TestDeleteSourceWithPrivateScene 保留连接所有权，仅将引用改为他人的私有草稿。
// 删除必须被阻止，且错误中不能暴露草稿编码，也不能清理连接、结果表或凭据。
func TestDeleteSourceWithPrivateScene(t *testing.T) {
	server, rq, tx := sourceDeleteFixture(true)
	rq.tenant.Resources["scenes"]["unit_orders"].OwnerID = "other_owner"
	_, _, err := server.deleteSource(rq, rq.tenant.Sources["src_api"])
	p := asProblem(err)
	if err == nil || p.Status != http.StatusConflict || p.Code != "DEPENDENCY_CONFLICT" || p.Details != nil {
		t.Fatalf("expected a conflict without private references, got %+v", p)
	}
	_, sourceExists := rq.tenant.Sources["src_api"]
	_, tableExists := rq.tenant.ResultRegistrations["tbl_api"]
	if !sourceExists || !tableExists || tx.statements != 0 {
		t.Fatal("a private reference must block all deletion steps")
	}
}
