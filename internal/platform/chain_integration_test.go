//go:build rulehub_integration

package platform

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"testing"

	"rulehub/internal/apiconnection"
	"rulehub/internal/engine"
	"rulehub/internal/sharedservices"
)

// parameterTransport 在真正发出请求的边界检查查询，不启动额外服务。
type parameterTransport func(*http.Request) (*http.Response, error)

// RoundTrip 由集成测试的事务和查询闭包返回来自共享库的响应。
func (f parameterTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// TestOperatorParameterService 经过主题版本、公开契约、请求校验、两侧读取、分组排序与分级，逐页对照独立 SQL。
// 仅在共享库的项目事务内保存本次固定查询，退出一律回滚，不创建数据源、表或租户。
func TestOperatorParameterService(t *testing.T) {
	if os.Getenv("RULEHUB_VERIFY_PGVECTOR") != "1" {
		t.Skip("requires configured project PostgreSQL")
	}
	t.Run("direct", func(t *testing.T) { checkParameterService(t, false) })
	t.Run("dataset", func(t *testing.T) { checkParameterService(t, true) })
}

// checkParameterService 同时覆盖既有直接绑定和目录中经基础、过滤两级定义选择的 API。
func checkParameterService(t *testing.T, viaDataset bool) {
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
	defer tx.Rollback(ctx)
	tenant := defaultContentScope
	var present bool
	if err = tx.QueryRow(ctx, "select exists(select 1 from rulehub_tenants where tenant_id=$1)", tenant).Scan(&present); err != nil || !present {
		t.Fatal("shared project schema or existing tenant missing", err)
	}
	const size = 701
	total := 2105
	if os.Getenv("RULEHUB_LARGE_SCAN") == "1" {
		total = 50001
	}
	cfg := apiInputDatasetFilterConfig(nil)
	cfg.Datasets[0].SourceID = "src_" + randomToken()[:16]
	table := engine.Table{ID: "tbl_daily", SourceID: cfg.Datasets[0].SourceID, Name: "销售", Kind: "apiResult", SortKeyFieldIDs: []string{"id"}}
	for _, f := range []struct{ id, kind string }{{"id", "integer"}, {"city", "string"}, {"amount", "decimal"}} {
		table.Fields = append(table.Fields, engine.Field{ID: f.id, ColumnName: f.id, Alias: f.id, Type: f.kind})
	}
	state := apiInputTenant(table)
	state.ID = tenant
	for _, p := range []parameterAsset{{ID: "p_year", Code: "year", Name: "年份", Type: "integer"}, {ID: "p_threshold", Code: "warning", Name: "提示门槛", Type: "decimal"}, {ID: "p_n", Code: "topN", Name: "展示数量", Type: "integer"}} {
		state.ParameterAssets[p.ID] = p
	}
	pages := map[int]int{}
	expectedArea := "E"
	expectedYear := 2026
	attempts := 0
	retried := false
	tester, err := apiconnection.NewParameterTestClient(parameterTransport(func(req *http.Request) (*http.Response, error) {
		query := req.URL.Query()
		year, _ := strconv.Atoi(query.Get("year"))
		page, _ := strconv.Atoi(query.Get("page"))
		var detail []map[string]any
		if req.URL.Path != "/v1" || req.Method != "GET" || len(query) != 5 || query.Get("size") != strconv.Itoa(size) || query.Get("scope") != "retained" ||
			json.Unmarshal([]byte(query.Get("collection")), &detail) != nil || len(detail) != 1 || detail[0]["value"] != expectedArea || detail[0]["name"] != "area" ||
			(year != expectedYear && year != 2024) || page != pages[year]+1 {
			return nil, fmt.Errorf("unexpected paging or branch request")
		}
		attempts++
		if !retried && page == 2 {
			retried = true
			return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
		}
		pages[year]++
		var data []byte
		err := tx.QueryRow(ctx, `select json_build_object('records',json_agg(d order by id),'total',$3::int,'snapshot','stable')
   from (select i id,(i%3)::text city,((i%11)+$4::int-2000)*0.25 + case when $5::text='E' then 1 else 2 end as amount
   from generate_series($1::int,$2::int) i) d`, (page-1)*size+1, min(total, page*size), total, year, expectedArea).Scan(&data)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data))}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{apiTester: tester}
	secret := make([]byte, 32)
	if _, err = rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	if s.credentials, err = newConnectionCredentials(secret); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(ctx, "POST", "/api/v1/topics/summary/conclusions", nil)
	rq := &request{tenant: state, r: r, tx: tx, ownerMode: true, account: session{user: "author", platformAdmin: true}}
	settings, err := tester.Validate(apiconnection.Config{BaseURL: "https://parameters.example.invalid/v1", RecordsPath: "records", Options: apiconnection.Options{
		CursorParameter: "page", Pagination: apiconnection.Pagination{Mode: "page", SizeKey: "size", Size: size, Total: "total", Snapshot: "snapshot", Strict: true}}})
	if err != nil {
		t.Fatal(err)
	}
	src := state.Sources[table.SourceID]
	src.API = &settings
	fixed := url.Values{"scope": {"retained"}, "year": {""}, "collection": {`[{"name":"area","value":""}]`}}
	if err = s.putAPICredentials(rq, &src, apiconnection.Credentials{QueryParams: fixed.Encode()}); err != nil {
		t.Fatal(err)
	}
	state.Sources[src.ID] = src
	ep := settings.ResultEndpoint()
	state.ResultRegistrations[table.ID] = resultRegistration{Table: table, API: &ep}
	if viaDataset {
		fields := []assetField{{ID: "id"}, {ID: "city"}, {ID: "amount"}}
		base, e := s.newBusinessAsset(rq, assetSpec{Code: "orders", Name: "销售基础", Kind: "base", Parent: table.ID, Fields: fields, Inputs: map[string]any{"/scope": "retained"}}, "")
		if e != nil {
			t.Fatal(e)
		}
		child, e := s.newBusinessAsset(rq, assetSpec{Code: "validOrders", Name: "有效销售", Kind: "filtered", Parent: base.Table.ID, Fields: fields, Filter: &engine.Condition{FieldID: "id", Operator: "gt", Value: 0}}, "")
		if e != nil {
			t.Fatal(e)
		}
		cfg.Datasets[0].TableID = child.Table.ID
		editor := s.studioDictionary(rq, nil)
		if slices.Contains(editor.APIInputs[child.Table.ID], "/scope") || !slices.Contains(editor.APIInputs[child.Table.ID], "/year") {
			t.Fatal("unexpected editor paths", editor.APIInputs)
		}
	}
	review := &ruleReview{Rules: []engine.RuleCoverage{{RuleID: "r", Kind: "logic", Applied: []string{"daily"}}}, Datasets: map[string]string{"daily": "销售"}}
	d, err := s.modelDictionary(rq, cfg, review, nil)
	if err != nil {
		t.Fatal(err)
	}
	source := `datasource("daily").input("/collection/0/value",param("area"),{"華東":"E","華南":"S"}).input("year",`
	left, right := source+`param("year",2026))`, source+`2024)`
	metric := left + `.group("city").sum("amount").difference(` + right + `.group("city").sum("amount")).rank("desc").limit(param("topN",2)).threshold("gt",param("warning"),"达标","positive")`
	// 同一张表同时作为公式和自关联的左右输入，相同契约只读一次。两个分支使用不同的年份。
	joined := left + `.join(` + right + `,"id","id","inner","r_").derive("diff","amount - r_amount").sum("diff")`
	items := []chainProposal{{Rules: []string{"r"}, Label: "同比差额", Precision: 2, Chain: metric}, {Rules: []string{"r"}, Label: "关联校验", Precision: 2, Chain: joined}}
	var candidate compilationCandidate
	candidate.Package.Measures, err = d.compileProposals(items)
	if err != nil {
		t.Fatal(err)
	}
	candidate.Independent, err = d.compileProposals(items)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(cfg)
	if err = s.freezeOperators(rq, cfg, raw, review, &candidate); err != nil {
		t.Fatal(err)
	}
	candidate.Package.Verification = "tested"
	frozen, _ := json.Marshal(candidate.Package)
	unit := &version{Version: 1, Config: raw, RuleReview: review, RulePackage: frozen}
	state.Resources = map[string]map[string]*object{ruleConfigurations: {"sales": {Versions: map[int]*version{1: unit}}}}
	topic := topicConfig{Sections: []section{{Scene: "sales", RuleConfiguration: true, Version: 1, Code: "section", Title: "销售"}}, Compiled: &engine.CompiledTopicPlan{Mode: "direct", Sections: []string{"section"}, Bindings: map[string]string{"section": jsonDigest(frozen)}}}
	if err = topic.resolveUnifiedSearch(state); err != nil {
		t.Fatal(err)
	}
	if err = s.validateTopicSearch(rq, topic); err != nil {
		t.Fatal(err)
	}
	contract := topic.publicSearchContract()
	if len(contract) != 4 || !slices.ContainsFunc(contract, func(b body) bool { return b["name"] == "area" && b["required"] == true }) {
		t.Fatal(contract)
	}
	release, _ := json.Marshal(topic)
	topic, err = (serviceConfig{ManagedByTopic: true}).serviceSearchTopic(state, release)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(topic.publicSearchContract(), func(p body) bool { return p["name"] == "topN" && p["min"] == int64(1) && p["max"] == int64(500) }) {
		t.Fatal("published integer range", topic.publicSearchContract())
	}
	service := serviceConfig{ManagedByTopic: true, Topic: "summary", Version: 1, Sections: []publicSection{{Code: "section", Datasets: []publicDataset{{DatasetID: "daily", Fields: []string{"id", "city", "amount"}}}}}}
	actor := &caller{Data: rq.userDataGrants()}
	// 直接调用线上请求解码、发布版校验和章节执行逻辑。只将完整交付表与独立的数据库计算比对。
	run := func(params map[string]any) ([][]string, error) {
		rawRequest, err := json.Marshal(body{"params": params, "sectionCode": "section"})
		if err != nil {
			return nil, err
		}
		rq.r = httptest.NewRequestWithContext(ctx, "POST", "/api/v1/topics/summary/conclusions", bytes.NewReader(rawRequest))
		rq.r.Header.Set("Content-Type", "application/json")
		var query conclusionQuery
		if err = rq.decode(&query); err != nil {
			return nil, err
		}
		execution, err := s.planConclusion(rq, actor, service, &version{Version: 1, Config: release}, query)
		if err != nil {
			return nil, err
		}
		plan := execution.sections[0]
		out, _, err := s.compiledUnit(rq, plan.rule, compiledRequest{cfg: plan.scene, topic: execution.topic, unit: plan.entry, params: plan.params, actor: actor, selected: plan.datasets})
		if err != nil {
			return nil, err
		}
		return out.Report.Sections[0].Rows, nil
	}
	for _, bad := range []map[string]any{{"area": "華東"}, {"area": "未知", "warning": "1"}, {"area": "華南", "warning": "1", "topN": 501}, {"area": nil, "warning": "1"}, {"area": "華東", "warning": "1", "page": 2}} {
		if _, e := run(bad); e == nil || attempts != 0 {
			t.Fatal("invalid service input reached source", e)
		}
	}
	for trial := 0; trial < 2; trial++ {
		clear(pages)
		params := map[string]any{"area": "華東", "warning": "10"}
		if trial == 1 {
			expectedArea = "S"
			expectedYear = 2025
			params = map[string]any{"area": "華南", "warning": "999999", "year": 2025, "topN": 1}
		}
		out, e := run(params)
		if e != nil {
			t.Fatal(e, "attempts", attempts)
		}
		count := (total + size - 1) / size
		if pages[2024] != count || pages[expectedYear] != count || len(out) != 3-trial {
			t.Fatal(pages, len(out))
		}
		var expectedTop, expectedTotal string
		if e = tx.QueryRow(ctx, `select max(s)::numeric(20,2)::text,sum(s)::numeric(20,2)::text from (select sum(($2::int-2024)*0.25) s from generate_series(1,$1::int) i group by i%3) d`, total, expectedYear).Scan(&expectedTop, &expectedTotal); e != nil {
			t.Fatal(e)
		}
		if out[0][3] != expectedTop || out[len(out)-1][3] != expectedTotal || (out[0][4] == "达标") != (trial == 0) {
			t.Fatal("SQL comparison", expectedTop, expectedTotal, out)
		}
		t.Log("pages", pages[expectedYear]+pages[2024], "rows", 2*total, "top", expectedTop, "joined", expectedTotal)
	}
	if !retried || attempts != 4*((total+size-1)/size)+1 {
		t.Fatal("retry or reuse mismatch", attempts)
	}
}
