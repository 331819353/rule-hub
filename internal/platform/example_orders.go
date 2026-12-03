package platform

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

const exampleOrdersPath = "/api/v1/examples/orders"

// serveExampleOrders 用固定的合成订单演示 GET 数据源。每次请求独立筛选，
// 依次应用单值条件和清单条件，并保留原始订单顺序。
func (rq *request) serveExampleOrders() {
	if rq.r.Method != http.MethodGet {
		rq.w.Header().Set("Allow", http.MethodGet)
		rq.fail(issue(http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "请使用 GET 查询示例订单", ""))
		return
	}
	query, err := url.ParseQuery(rq.r.URL.RawQuery)
	if err != nil {
		rq.fail(invalid("查询串的 URL 编码无效", "query"))
		return
	}

	rows := []body{
		{"id": "O-101", "category": "a", "region": "east", "status": "open", "amount": 120},
		{"id": "O-102", "category": "b", "region": "west", "status": "open", "amount": 85},
		{"id": "O-103", "category": "c", "region": "east", "status": "closed", "amount": 140},
		{"id": "O-104", "category": "a", "region": "west", "status": "closed", "amount": 90},
		{"id": "O-105", "category": "b", "region": "east", "status": "open", "amount": 170},
		{"id": "O-106", "category": "c", "region": "west", "status": "open", "amount": 110},
	}
	for name, rawValues := range query {
		rows, err = filterExampleOrders(rows, name, rawValues)
		if err != nil {
			rq.fail(issue(http.StatusBadRequest, "INVALID_PARAMETERS", err.Error(), name))
			return
		}
	}
	respond(rq.w, http.StatusOK, body{"requestId": rq.id, "rows": rows, "total": len(rows)})
}

// filterExampleOrders 按参数约定筛选本次请求的订单。清单按成员匹配，订单号精确
// 匹配，最低金额使用规则引擎的十进制比较，以包含边界并保留小数精度。
func filterExampleOrders(rows []body, name string, rawValues []string) ([]body, error) {
	switch name {
	case "category", "region", "status":
		values, err := exampleOrderValues(rawValues)
		if err != nil || len(values) == 0 {
			return rows, err
		}
		return slices.DeleteFunc(rows, func(row body) bool {
			return !slices.Contains(values, row[name])
		}), nil
	case "id", "minAmount":
		if len(rawValues) != 1 || strings.Contains(rawValues[0], ",") {
			return nil, errors.New("此参数只能传一个值，不能重复或使用逗号清单")
		}
		value := strings.TrimSpace(rawValues[0])
		if value == "" {
			return rows, nil
		}
		if name == "id" {
			return slices.DeleteFunc(rows, func(row body) bool { return row["id"] != value }), nil
		}
		minimum, valid := normalizeUnitParameterValue("decimal", value)
		if !valid {
			return nil, errors.New("最低金额须为十进制数")
		}
		return slices.DeleteFunc(rows, func(row body) bool {
			below, _ := engine.MatchDecimal("lt", fmt.Sprint(row["amount"]), minimum.(string))
			return below
		}), nil
	default:
		return nil, errors.New("支持的查询参数为 category、region、status、id 和 minAmount")
	}
}

// exampleOrderValues 将同名查询参数各自解析成 CSV，再合并为一个匹配清单。
// 空白参数可作为数据源的可填占位符，清单内部的空项则由共用解析器报告。
func exampleOrderValues(rawValues []string) ([]any, error) {
	var values []any
	for _, raw := range rawValues {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		items, err := parseSearchList(raw)
		if err != nil {
			return nil, err
		}
		if len(values)+len(items) > maxSearchListItems {
			return nil, fmt.Errorf("清单最多包含 %d 项", maxSearchListItems)
		}
		values = append(values, items...)
	}
	return values, nil
}
