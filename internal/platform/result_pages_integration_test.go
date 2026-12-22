//go:build rulehub_integration

package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"rulehub/internal/apiconnection"
	"rulehub/internal/sharedservices"
)

// TestResultPagesStored 在共享库的事务内保存一份多页结果，逐页取回后与原始数据逐行比对，并确认到期清理会一并删除行。
// 使用项目自己的建表脚本，凭据行只在事务内存在，退出一律回滚。
func TestResultPagesStored(t *testing.T) {
	if os.Getenv("RULEHUB_VERIFY_PGVECTOR") != "1" {
		t.Skip("requires configured project PostgreSQL")
	}
	ctx := t.Context()
	db, err := sharedservices.OpenPostgres(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err = tx.Exec(ctx, migration); err != nil {
		t.Fatal(err)
	}
	keyID := "rulehub_check_" + randomToken()[:12]
	if _, err = tx.Exec(ctx, `INSERT INTO rulehub_api_keys(key_id,secret_digest,key_prefix,label,topic_scopes,created_by)
		SELECT $1,$1,'check','分页测试','{}'::jsonb,user_id FROM rulehub_local_identities LIMIT 1`, keyID); err != nil {
		t.Fatal(err)
	}
	const total = 12345
	ds := resultDataset{ResultID: "order.1", SectionCode: "order", Name: "订单", Total: total, Columns: []resultColumn{{Field: "no", Name: "序号", Type: "integer"}}}
	for i := range total {
		ds.Rows = append(ds.Rows, body{"no": fmt.Sprint(i), "name": "第" + fmt.Sprint(i) + "单", "empty": nil})
	}
	// 嵌套事务的提交只释放保存点，外层仍可回滚。
	inner, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rq := &request{tenant: &tenantState{ID: defaultContentScope}, tx: inner, r: httptest.NewRequestWithContext(ctx, "POST", "/api/v1/topics/x/data", nil), w: httptest.NewRecorder(), resultRows: []resultDataset{ds}}
	started := time.Now()
	s := &Server{}
	if err = s.recordAgentResult(rq, keyID, "x", "data", "x", &version{Version: 1, Manifest: &releaseManifest{}}, &caller{}, body{"type": resultData, "title": "x", "datasets": resultHeaders(rq.resultRows)}); err != nil {
		t.Fatal(err)
	}
	saved := time.Since(started)
	var raw json.RawMessage
	if err = tx.QueryRow(ctx, "SELECT result FROM rulehub_agent_executions WHERE execution_id=$1", rq.executionID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	stored, ok := storedTypedResult(raw)
	if !ok {
		t.Fatal(string(raw))
	}
	var got []body
	started = time.Now()
	for number := 1; ; number++ {
		page := resultPage{Number: number, Size: maxResultPageSize}
		out, err := loadResultPage(ctx, tx, rq.executionID, stored.Datasets, page)
		if err != nil {
			t.Fatal(err)
		}
		if out[0].TotalPages != 13 || out[0].Total != total {
			t.Fatalf("%+v", out[0])
		}
		if len(out[0].Rows) == 0 {
			break
		}
		got = append(got, out[0].Rows...)
	}
	if !reflect.DeepEqual(got, ds.Rows) {
		t.Fatal("pages do not add up to the saved rows", len(got))
	}
	t.Log("saved", total, "rows in", saved, "read 14 pages in", time.Since(started))
	if _, err = tx.Exec(ctx, "DELETE FROM rulehub_agent_executions WHERE execution_id=$1", rq.executionID); err != nil {
		t.Fatal(err)
	}
	var left int
	if err = tx.QueryRow(ctx, "SELECT count(*) FROM rulehub_result_rows WHERE execution_id=$1", rq.executionID).Scan(&left); err != nil || left != 0 {
		t.Fatal(left, err)
	}
}

// TestDataServicePages 以已发布的主题（RULEHUB_CHECK_TOPIC，发行版须开放数据与图形卡片）走完正式调用链：版本与授权解析、
// 查数、加工、保存，再逐页读取并与一次取回的完整结果比对，最后生成图形卡片。凭据与授权只写在事务内，退出一律回滚。
// 须使用部署环境的数据库与连接密钥，因此在应用镜像中运行编译好的测试程序。
func TestDataServicePages(t *testing.T) {
	code := os.Getenv("RULEHUB_CHECK_TOPIC")
	if os.Getenv("RULEHUB_VERIFY_PGVECTOR") != "1" || code == "" {
		t.Skip("requires a released topic in the configured project PostgreSQL")
	}
	ctx := t.Context()
	db, err := sharedservices.OpenPostgres(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	secret, err := os.ReadFile(os.Getenv("RULEHUB_CONNECTION_KEY_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	tester, err := apiconnection.NewRestrictedTester(true, os.Getenv("RULEHUB_HTTP_API_BASES"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(ctx, db, tester, secret, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	tenant, err := s.store.load(ctx, tx, defaultContentScope, false)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := provisionKeyCaller(&request{}, tenant, tenant.Resources["topics"][code], keyTopicRequest{Code: code}, "分页核对")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.save(ctx, tx, tenant); err != nil {
		t.Fatal(err)
	}
	keyID := "rulehub_check_" + randomToken()[:12]
	key, err := scanAPIKey(tx.QueryRow(ctx, `INSERT INTO rulehub_api_keys(key_id,secret_digest,key_prefix,label,topic_scopes,created_by,bindings)
		SELECT $1,$1,'check','分页核对',$2,user_id,$3 FROM rulehub_local_identities LIMIT 1 RETURNING `+apiKeyColumns,
		keyID, map[string]string{code: tenant.ID}, map[string]keyBinding{code: binding}))
	if err != nil {
		t.Fatal(err)
	}
	// call 与 externalTopicKey 解析凭据后的步骤一致；每次调用使用独立的保存点。
	call := func(output serviceOutput, payload string) (body, error) {
		inner, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer inner.Rollback(ctx)
		view, err := s.store.load(ctx, inner, tenant.ID, false)
		if err != nil {
			t.Fatal(err)
		}
		rq := &request{tenant: view, tx: inner, w: httptest.NewRecorder(), apiKeyID: key.ID, apiTopicCode: code, apiTokenVersion: key.TokenVersion,
			r: httptest.NewRequestWithContext(ctx, "POST", topicAPIPath(code)+"/"+string(output), strings.NewReader(payload))}
		rq.r.Header.Set("Content-Type", "application/json")
		actor, service, release, _, err := key.access(rq, view, code, "conclusion-services", 0)
		if err != nil {
			return nil, err
		}
		return s.queryRuleResults(rq, actor, service, []int{release.Version}, release.Version, code, "", output)
	}
	started := time.Now()
	first, err := call(outputData, `{"params":{},"pageSize":7}`)
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(started)
	full, err := call(outputData, `{"params":{},"pageSize":1000}`)
	if err != nil {
		t.Fatal(err)
	}
	encode := func(rows []body) string { raw, _ := json.Marshal(rows); return string(raw) }
	for i, ds := range first["datasets"].([]resultDataset) {
		id := first["executionId"].(string)
		var raw json.RawMessage
		if err = tx.QueryRow(ctx, "SELECT result FROM rulehub_agent_executions WHERE execution_id=$1", id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		stored, _ := storedTypedResult(raw)
		rows := ds.Rows
		for number := 2; number <= ds.TotalPages; number++ {
			page, err := loadResultPage(ctx, tx, id, stored.Datasets, resultPage{ResultID: ds.ResultID, Number: number, Size: 7})
			if err != nil {
				t.Fatal(err)
			}
			rows = append(rows, page[0].Rows...)
		}
		whole := full["datasets"].([]resultDataset)[i]
		if len(rows) != ds.Total || ds.Total <= maxResultPageSize && encode(rows) != encode(whole.Rows) {
			t.Fatalf("%s: %d of %d rows, or pages differ from the complete result", ds.ResultID, len(rows), ds.Total)
		}
		t.Log(ds.ResultID, ds.Name, "rows", ds.Total, "pages", ds.TotalPages, "columns", len(ds.Columns))
	}
	// 省略参数须与显式传入默认值得到相同的数据，RULEHUB_CHECK_PARAMS 为默认参数的 JSON 对象。
	if params := os.Getenv("RULEHUB_CHECK_PARAMS"); params != "" {
		stated, err := call(outputData, `{"params":`+params+`,"pageSize":1000}`)
		if err != nil {
			t.Fatal(err)
		}
		for i, ds := range stated["datasets"].([]resultDataset) {
			if encode(ds.Rows) != encode(full["datasets"].([]resultDataset)[i].Rows) {
				t.Errorf("%s: omitted parameters differ from their defaults", ds.Name)
			}
		}
	}
	charts, err := call(outputCharts, `{"params":{}}`)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("data in", elapsed, "charts", len(charts["charts"].([]resultChartSpec)), charts["notes"])
	if _, err = call(outputData, `{"params":{},"resultId":"none.1"}`); err == nil || asProblem(err).Code != "RESULT_NOT_FOUND" {
		t.Fatal(err)
	}
	if _, err = call(outputConclusions, `{"params":{},"type":"data"}`); err == nil || asProblem(err).Code != "INVALID_PARAMETERS" {
		t.Fatal(err)
	}
}
