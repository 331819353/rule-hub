//go:build rulehub_integration

package platform

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"rulehub/internal/sharedservices"
)

// previewHistoryDDL 取出迁移脚本中升级预览历史表的一段，供测试在临时表上重放。
func previewHistoryDDL(t *testing.T) string {
	t.Helper()
	_, rest, ok := strings.Cut(migration, "ALTER TABLE rulehub_effect_preview_history ADD COLUMN IF NOT EXISTS config_digest")
	block, _, end := strings.Cut(rest, "END $$;")
	if !ok || !end {
		t.Fatal("preview history upgrade not found in migration.sql")
	}
	return "ALTER TABLE rulehub_effect_preview_history ADD COLUMN IF NOT EXISTS config_digest" + block + "END $$;"
}

// TestPreviewHistoryUpgrade 以操作人为主键的旧表升级后，每人的记录都保留，重复执行没有变化。
func TestPreviewHistoryUpgrade(t *testing.T) {
	db := testSharedPostgres(t, `CREATE TEMP TABLE rulehub_effect_preview_history (
		tenant_id text NOT NULL, kind text NOT NULL, object_code text NOT NULL, actor text NOT NULL, grant_scope text NOT NULL,
		result jsonb NOT NULL, meta jsonb NOT NULL DEFAULT '{}', generated_at timestamptz NOT NULL DEFAULT now(),
		PRIMARY KEY (tenant_id, kind, object_code, actor))`)
	ctx := t.Context()
	if _, err := db.Exec(ctx, `INSERT INTO rulehub_effect_preview_history(tenant_id,kind,object_code,actor,grant_scope,result,meta) VALUES
		('t','scenes','u','a','g','{}','{"chainDigest":"c"}'),('t','scenes','u','b','g','{}','{"chainDigest":"c"}'),('t','topics','p','a','g','{}','{}')`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := db.Exec(ctx, previewHistoryDDL(t)); err != nil {
			t.Fatal(err)
		}
	}
	var kept, digests int
	if err := db.QueryRow(ctx, "SELECT count(*), count(*) FILTER (WHERE config_digest='c') FROM rulehub_effect_preview_history").Scan(&kept, &digests); err != nil || kept != 3 || digests != 2 {
		t.Fatal(kept, digests, err)
	}
}

// TestReleaseStorage 在测试库的临时租户上核对预览历史与发行版成品的读写，结束后删除该租户的全部记录。
func TestReleaseStorage(t *testing.T) {
	if os.Getenv("RULEHUB_VERIFY_PGVECTOR") != "1" {
		t.Skip("requires configured project PostgreSQL")
	}
	ctx := t.Context()
	db, err := sharedservices.OpenPostgres(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(ctx, migration); err != nil {
		t.Fatal(err)
	}
	id := "rulehub_check_" + randomToken()[:12]
	tenant := newTenant(id, "成品存储测试", "formal", "owner", nil)
	state, _ := json.Marshal(tenant)
	if _, err = db.Exec(ctx, "INSERT INTO rulehub_tenants(tenant_id,state) VALUES($1,$2)", id, state); err != nil {
		t.Fatal(err)
	}
	keyID := "key_" + id
	defer func() {
		clean := context.WithoutCancel(ctx)
		for _, q := range []string{"DELETE FROM rulehub_agent_jobs WHERE scope_id=$1", "DELETE FROM rulehub_release_products WHERE tenant_id=$1",
			"DELETE FROM rulehub_api_keys WHERE key_id IN ('key_'||$1::text, 'key_b_'||$1::text)", "DELETE FROM rulehub_tenants WHERE tenant_id=$1"} {
			if _, err := db.Exec(clean, q, id); err != nil {
				t.Error(err)
			}
		}
	}()
	s := &Server{store: store{db: db}}
	view := func(user string) *request {
		return &request{tenant: &tenant, account: session{user: user}, r: httptest.NewRequestWithContext(ctx, "GET", "/", nil), id: "check"}
	}

	// 不同配置各存一份；重新编排同一配置只替换同一份；换回原配置仍能找到原结论。
	first, second := json.RawMessage(`{"rules":"1"}`), json.RawMessage(`{"rules":"2"}`)
	save := func(user string, cfg json.RawMessage, title string) {
		s.saveEffectPreviewHistory(ctx, id, "scenes", "u", user, "", body{"unitConclusion": body{"title": title}}, previewHistoryMeta{ChainDigest: chainDigest(cfg)}, time.Now())
	}
	save("owner", first, "一")
	save("other", second, "二")
	save("owner", first, "三")
	title := func(user string, cfg json.RawMessage) string {
		rec, found, err := s.loadEffectPreviewHistory(ctx, view(user), "scenes", "u", cfg)
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			return ""
		}
		return rec.Result["unitConclusion"].(map[string]any)["title"].(string)
	}
	if a, b := title("owner", first), title("other", second); a != "三" || b != "二" {
		t.Fatalf("own previews: %q %q", a, b)
	}
	// 没有逐表授权记录的他人结论不展示。
	if got := title("stranger", first); got != "" {
		t.Fatalf("stranger reads %q", got)
	}
	for i := range previewHistoryLimit + 5 {
		save("owner", json.RawMessage(`{"n":`+string(rune('0'+i%10))+`,"m":`+string(rune('0'+i/10))+`}`), "x")
	}
	var count int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM rulehub_effect_preview_history WHERE tenant_id=$1", id).Scan(&count); err != nil || count != previewHistoryLimit {
		t.Fatal(count, err)
	}

	// 成品：保存、读取、核对时间、登记后台核对与状态汇总。
	ref := productRef{tenant: id, service: "svc", topic: "p", keyID: keyID, version: 1, key: "k", request: conclusionQuery{Params: map[string]any{"year": "2026"}}}
	s.saveProduct(ctx, ref, conclusionPayload{Title: "结论", Sections: []topicConclusionBlock{{Heading: "h", Layout: "paragraphs", Items: []string{"x"}}}}, "d1", nil, false)
	product, err := s.loadProduct(ctx, ref)
	if err != nil || product == nil || !product.fresh(time.Now()) || !product.reusable("d1", false) || product.reusable("d1", true) {
		t.Fatalf("product = %+v, %v", product, err)
	}
	if _, err := db.Exec(ctx, "UPDATE rulehub_release_products SET verified_at=now()-interval '2 hours' WHERE tenant_id=$1", id); err != nil {
		t.Fatal(err)
	}
	if product, _ = s.loadProduct(ctx, ref); product.fresh(time.Now()) {
		t.Fatal("product should be stale")
	}
	// 生成成品的 Key 已撤销：不登记核对。另一个 Key 调用后改记为它，核对任务以它的身份登记。
	for _, key := range []string{keyID, "key_b_" + id} {
		if tag, err := db.Exec(ctx, `INSERT INTO rulehub_api_keys(key_id,secret_digest,key_prefix,label,topic_scopes,created_by,revoked_at)
			SELECT $1::text,$1::text,'check','check','{}',user_id,CASE WHEN $2 THEN now() END FROM rulehub_local_identities LIMIT 1`, key, key == keyID); err != nil || tag.RowsAffected() != 1 {
			t.Fatal("cannot create a test key", err)
		}
	}
	queued := func() (keys []string) {
		rows, _ := db.Query(ctx, "SELECT key_id FROM rulehub_agent_jobs WHERE scope_id=$1 AND purpose=$2", id, jobPurposeProduct)
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return keys
	}
	if err := s.refreshProducts(ctx); err != nil || len(queued()) != 0 {
		t.Fatal("a revoked key must not refresh products", queued(), err)
	}
	later := ref
	later.keyID = "key_b_" + id
	s.touchProduct(ctx, later, false, true)
	if err := s.refreshProducts(ctx); err != nil || !slices.Equal(queued(), []string{later.keyID}) {
		t.Fatal("the latest caller must refresh the product", queued(), err)
	}
	// 后台核对或重写不算调用，不改动已记录的 Key。
	s.touchProduct(ctx, ref, true, false)
	s.saveProduct(ctx, ref, product.payload, "d1", nil, true)
	var recorded string
	if err := db.QueryRow(ctx, "SELECT key_id FROM rulehub_release_products WHERE tenant_id=$1", id).Scan(&recorded); err != nil || recorded != later.keyID {
		t.Fatal(recorded, err)
	}
	if product, _ = s.loadProduct(ctx, ref); !product.fresh(time.Now()) {
		t.Fatal("verified product should be fresh")
	}
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		rq := view("owner")
		rq.tx = tx
		status, err := s.productStatus(rq, "p", "svc")
		if err == nil && (status[1] == nil || status[1]["ready"] != 1) {
			t.Errorf("status = %v", status)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestProductQueue 同一主题同时只有一个未结束的成品任务：重复登记的只留一个，结束后才登记下一个；
// 发版时其余参数组合依次接续，正在执行的任务不受影响；多个实例同时登记也不会重复。
func TestProductQueue(t *testing.T) {
	if os.Getenv("RULEHUB_VERIFY_PGVECTOR") != "1" {
		t.Skip("requires configured project PostgreSQL")
	}
	ctx := t.Context()
	db, err := sharedservices.OpenPostgres(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(ctx, migration); err != nil {
		t.Fatal(err)
	}
	id := "rulehub_check_" + randomToken()[:12]
	keyID := "key_" + id
	tenant := newTenant(id, "成品排队测试", "formal", "owner", nil)
	state, _ := json.Marshal(tenant)
	defer func() {
		clean := context.WithoutCancel(ctx)
		for _, q := range []string{"DELETE FROM rulehub_agent_jobs WHERE scope_id=$1", "DELETE FROM rulehub_release_products WHERE tenant_id=$1",
			"DELETE FROM rulehub_api_keys WHERE key_id='key_'||$1::text", "DELETE FROM rulehub_tenants WHERE tenant_id=$1"} {
			if _, err := db.Exec(clean, q, id); err != nil {
				t.Error(err)
			}
		}
	}()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO rulehub_tenants(tenant_id,state) VALUES($1,$2)", id, state)
	exec(`INSERT INTO rulehub_api_keys(key_id,secret_digest,key_prefix,label,topic_scopes,created_by)
		SELECT $1::text,$1::text,'check','check','{}',user_id FROM rulehub_local_identities LIMIT 1`, keyID)
	s := &Server{store: store{db: db}}
	refresh := func() {
		t.Helper()
		// 同时登记，模拟多个实例；取不到锁的直接结束。
		var group sync.WaitGroup
		for range 6 {
			group.Go(func() {
				if err := s.refreshProducts(ctx); err != nil {
					t.Error(err)
				}
			})
		}
		group.Wait()
	}
	// active 列出主题未结束的任务，写成「状态:发行版:年份」。
	active := func(topic string) []string {
		t.Helper()
		rows, _ := db.Query(ctx, `SELECT status||':'||service_version||':'||coalesce(payload#>>'{params,year}','') FROM rulehub_agent_jobs
			WHERE scope_id=$1 AND topic_code=$2 AND purpose=$3 AND status IN ('queued','running') ORDER BY 1`, id, topic, jobPurposeProduct)
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	want := func(step, topic string, jobs ...string) {
		t.Helper()
		if got := active(topic); !slices.Equal(got, jobs) {
			t.Fatalf("%s：%v，应为 %v", step, got, jobs)
		}
	}
	setStatus := func(topic, from, to string) {
		t.Helper()
		exec("UPDATE rulehub_agent_jobs SET status=$4 WHERE scope_id=$1 AND topic_code=$2 AND status=$3", id, topic, from, to)
	}
	task := func(release int, year string) productTask {
		out, err := newProductTask(keyID, release, conclusionQuery{Params: map[string]any{"year": year}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	// 三份到期成品属于两个主题：每个主题只登记最久没有核对的一份，重复执行不增加。
	for i, item := range []struct{ topic, year string }{{"a", "2024"}, {"a", "2025"}, {"b", "2026"}} {
		s.saveProduct(ctx, productRef{tenant: id, service: item.topic, topic: item.topic, keyID: keyID, version: 1, key: item.year, request: conclusionQuery{Params: map[string]any{"year": item.year}}},
			conclusionPayload{Title: "结论"}, "d", nil, false)
		exec("UPDATE rulehub_release_products SET verified_at=now()-make_interval(hours=>$3) WHERE tenant_id=$1 AND product_key=$2", id, item.year, 9-i)
	}
	refresh()
	refresh()
	want("首次登记", "a", "queued:1:2024")
	want("其他主题互不影响", "b", "queued:1:2026")
	setStatus("a", "queued", "running")
	refresh()
	want("执行期间不登记", "a", "running:1:2024")
	setStatus("a", "running", "failed")
	refresh()
	want("结束后登记下一个", "a", "queued:1:2025")

	// 旧版本重复登记的任务只留最早的一个；正在执行时排队的全部移除。
	duplicate := func() {
		for range 3 {
			exec(`INSERT INTO rulehub_agent_jobs(job_id,key_id,scope_id,topic_code,operation,service_code,service_version,payload,payload_digest,purpose,available_at)
				VALUES($1,$2,$3,'a','conclusions','a',1,'{"params":{"year":"2024"}}','x',$4,now()+interval '1 second')`, "job_"+randomToken(), keyID, id, jobPurposeProduct)
		}
	}
	duplicate()
	refresh()
	want("移除重复任务", "a", "queued:1:2025")
	setStatus("a", "queued", "running")
	duplicate()
	refresh()
	want("执行时移除排队的重复任务", "a", "running:1:2025")

	// 执行期间发版：当前任务做完后，新发行版的参数组合逐个接续，之前留下的由新的取代。
	publish := func(tasks ...productTask) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { return replaceProductJobs(ctx, tx, id, "a", "a", tasks) }); err != nil {
			t.Fatal(err)
		}
	}
	publish(task(2, "2030"), task(2, "2031"))
	publish(task(3, "2030"), task(3, "2031"), task(3, "2032"))
	refresh()
	want("发版不打断执行中的任务", "a", "running:1:2025")
	pending := func() any {
		t.Helper()
		var out any
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			status, err := s.productStatus(&request{tenant: &tenant, tx: tx, r: httptest.NewRequestWithContext(ctx, "GET", "/", nil)}, "a", "a")
			if err == nil {
				out = status[3]["pending"]
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := pending(); got != 3 {
		t.Fatalf("尚未轮到的组合也应计入：%v", got)
	}
	setStatus("a", "running", "succeeded")
	for i, year := range []string{"2030", "2031", "2032"} {
		refresh()
		want("接续发版任务", "a", "queued:3:"+year)
		if got := pending(); got != 3-i {
			t.Fatalf("待生成 %v，应为 %d", got, 3-i)
		}
		setStatus("a", "queued", "succeeded")
	}
	refresh()
	want("全部完成", "a")

	// 没有任务时发版直接登记第一个；尚未开始时再次发版由新的取代。
	publish(task(4, "2030"))
	want("发版直接登记", "a", "queued:4:2030")
	publish(task(5, "2031"))
	want("取代尚未开始的任务", "a", "queued:5:2031")
}
