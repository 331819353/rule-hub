package platform

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/apiconnection"
)

const httpDemoPrefix = "/api/v1/local-demo/"

// serveHTTPDemo 仅向本机测试登录构建开放四个只读查询，按实际监听端口验证回环基址。
// 外部 Host 和转发头不能扩大允许范围。所有数据均从项目 Schema 的演示表读取。
func (s *Server) serveHTTPDemo(rq *request) {
	r := rq.r
	address, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	if !ok || s.publicHost != "" || !localAddress(r.Host) {
		rq.fail(missing())
		return
	}
	base := "http://127.0.0.1:" + strconv.Itoa(address.Port) + r.URL.Path
	if _, err := s.apiTester.Validate(apiconnection.Config{BaseURL: base}); err != nil {
		rq.fail(missing())
		return
	}
	kind := strings.TrimPrefix(r.URL.Path, httpDemoPrefix)
	method := http.MethodGet
	var keys []string
	switch kind {
	case "stores":
		keys = []string{"region"}
	case "orders":
		keys = []string{"storeId", "status", "after", "size"}
	case "store-sales":
		method, keys = http.MethodPost, []string{"region", "page", "size"}
	case "product-ranking":
		method, keys = http.MethodPost, []string{"category"}
	default:
		rq.fail(missing())
		return
	}
	rq.w.Header().Set("Allow", method+", HEAD")
	rq.w.Header().Set("Cache-Control", "no-store")
	if r.Method != method && r.Method != http.MethodHead {
		rq.fail(issue(http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "请使用 "+method+" 查询此接口", ""))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	if kind == "product-ranking" {
		if err := s.checkDemoKey(ctx, r.Header.Get("X-API-Key")); err != nil {
			rq.fail(err)
			return
		}
	}
	if r.Method == http.MethodHead {
		rq.w.WriteHeader(http.StatusNoContent)
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		rq.fail(invalid("查询参数编码无效", "/queryParams"))
		return
	}
	for name, values := range query {
		if !slices.Contains(keys, name) || len(values) != 1 || len(values[0]) > 128 {
			rq.fail(invalid("请检查查询参数名称、长度及重复项", "/queryParams"))
			return
		}
	}
	var result json.RawMessage
	switch kind {
	case "stores":
		result, err = s.demoStores(ctx, query)
	case "orders":
		result, err = s.demoOrders(ctx, query)
	case "store-sales":
		result, err = s.demoStoreSales(ctx, rq, query)
	case "product-ranking":
		result, err = s.demoRanking(ctx, rq, query)
	}
	if err != nil {
		rq.fail(err)
		return
	}
	respond(rq.w, http.StatusOK, result)
}

// checkDemoKey 仅比对独立演示密钥的摘要，不读取平台登录凭据或业务 API Key。
func (s *Server) checkDemoKey(ctx context.Context, key string) error {
	if key != "" {
		var expected []byte
		err := s.store.db.QueryRow(ctx, "SELECT value FROM rulehub_local_settings WHERE name='http_demo_ranking_sha256'").Scan(&expected)
		if err != nil {
			return issue(503, "SOURCE_UNAVAILABLE", "请先完成商品排行接口的本机配置", "")
		}
		actual := sha256.Sum256([]byte(key))
		if subtle.ConstantTimeCompare(actual[:], expected) == 1 {
			return nil
		}
	}
	return issue(401, "UNAUTHENTICATED", "请提供有效的 X-API-Key", "")
}

// demoNumber 对分页和游标参数使用同一套范围检查，防止负偏移或超大页。
func demoNumber(q url.Values, name string, fallback, low, high int) (int, error) {
	if q.Get(name) == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(q.Get(name))
	if err != nil || n < low || n > high {
		return 0, invalid("分页参数超出范围", "/"+name)
	}
	return n, nil
}

// demoJSON 只执行下方固定的参数化查询。由 PostgreSQL 在同一快照内生成数组、游标和总数。
func (s *Server) demoJSON(ctx context.Context, query string, args ...any) (json.RawMessage, error) {
	var result json.RawMessage
	if err := s.store.db.QueryRow(ctx, query, args...).Scan(&result); err != nil {
		return nil, issue(503, "SOURCE_UNAVAILABLE", "请检查共享库中的本机 HTTP 演示表", "")
	}
	return result, nil
}

// demoStores 演示带可选区域筛选的 GET 根数组，无匹配时仍返回空数组。
func (s *Server) demoStores(ctx context.Context, q url.Values) (json.RawMessage, error) {
	return s.demoJSON(ctx, `SELECT coalesce(json_agg(json_build_object(
		'storeId', store_id, 'storeName', store_name, 'region', region, 'city', city, 'openedOn', opened_on
	) ORDER BY store_id), '[]') FROM rulehub_http_demo_stores WHERE $1 = '' OR region = $1`, q.Get("region"))
}

// demoOrders 演示以递增订单号续页。额外读取一行判断是否还有下一页，最后一页明确返回 null。
func (s *Server) demoOrders(ctx context.Context, q url.Values) (json.RawMessage, error) {
	after, err := demoNumber(q, "after", 0, 0, 2147483647)
	if err != nil {
		return nil, err
	}
	size, err := demoNumber(q, "size", 12, 1, 100)
	if err != nil {
		return nil, err
	}
	return s.demoJSON(ctx, `WITH batch AS (
		SELECT order_id AS "orderId", ordered_on AS "orderDate", store_id AS "storeId", product, category,
			quantity, quantity * unit_price AS amount, status
		FROM rulehub_http_demo_orders
		WHERE ($1 = '' OR store_id = $1) AND ($2 = '' OR status = $2) AND order_id > $3
		ORDER BY order_id LIMIT ($4::int + 1)
	), items AS (SELECT * FROM batch ORDER BY "orderId" LIMIT $4)
	SELECT json_build_object(
		'data', json_build_object('records', coalesce(json_agg(items ORDER BY "orderId"), '[]')),
		'page', json_build_object('next', CASE WHEN (SELECT count(*) FROM batch) > $4 THEN max("orderId") END)
	) FROM items`, q.Get("storeId"), q.Get("status"), after, size)
}

// demoStoreSales 演示 POST 日期区间搭配 URL 地区和页码参数。总数按匹配门店计，金额仅含已完成订单。
func (s *Server) demoStoreSales(ctx context.Context, rq *request, q url.Values) (json.RawMessage, error) {
	var input struct {
		Start string `json:"startDate"`
		End   string `json:"endDate"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, err
	}
	start, e1 := time.Parse(time.DateOnly, input.Start)
	end, e2 := time.Parse(time.DateOnly, input.End)
	if e1 != nil || e2 != nil || start.After(end) {
		return nil, invalid("请按 YYYY-MM-DD 填写有效的起止日期", "/requestBody")
	}
	page, err := demoNumber(q, "page", 1, 1, 10000)
	if err != nil {
		return nil, err
	}
	size, err := demoNumber(q, "size", 2, 1, 100)
	if err != nil {
		return nil, err
	}
	return s.demoJSON(ctx, `WITH totals AS (
		SELECT store_id AS "storeId", store_name AS "storeName", region, count(*) AS "orderCount",
			sum(quantity) AS units, sum(quantity * unit_price) AS sales
		FROM rulehub_http_demo_stores JOIN rulehub_http_demo_orders USING (store_id)
		WHERE ordered_on BETWEEN $1 AND $2 AND status = '已完成' AND ($3 = '' OR region = $3)
		GROUP BY store_id, store_name, region
	), items AS (SELECT * FROM totals ORDER BY "storeId" LIMIT $4 OFFSET $5)
	SELECT json_build_object('result', json_build_object(
		'total', (SELECT count(*) FROM totals), 'items', coalesce(json_agg(items ORDER BY "storeId"), '[]')
	)) FROM items`, start, end, q.Get("region"), size, (page-1)*size)
}

// demoRanking 演示请求头鉴权和 POST 排行笔数。并列金额用商品名确定稳定顺序。
func (s *Server) demoRanking(ctx context.Context, rq *request, q url.Values) (json.RawMessage, error) {
	var input struct {
		Limit int `json:"limit"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, err
	}
	if input.Limit < 1 || input.Limit > 100 {
		return nil, invalid("排行笔数须在 1 到 100 之间", "/limit")
	}
	return s.demoJSON(ctx, `WITH ranked AS (
		SELECT row_number() OVER (ORDER BY sum(quantity * unit_price) DESC, product) AS rank,
			product, category, sum(quantity) AS units, sum(quantity * unit_price) AS sales
		FROM rulehub_http_demo_orders WHERE status = '已完成' AND ($1 = '' OR category = $1)
		GROUP BY product, category ORDER BY rank LIMIT $2
	) SELECT json_build_object('rows', coalesce(json_agg(ranked ORDER BY rank), '[]')) FROM ranked`, q.Get("category"), input.Limit)
}
