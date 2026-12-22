package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// 数据接口的分页：一次请求把各单元加工后的数据集合完整保存到执行记录，翻页只读保存的行，不重新查数和加工，
// 因此同一次执行的各页来自同一份结果，不会因源数据变化而重复或遗漏。保存的行随执行记录到期一并删除。

const (
	// defaultResultPageSize 与 maxResultPageSize 是每页默认行数与上限。
	defaultResultPageSize = 100
	maxResultPageSize     = 1000
	// maxResultPage 限制页码，避免偏移量溢出。
	maxResultPage = 1000000
)

// resultPage 是一次读取的页。ResultID 为空时每个数据集合都返回各自的这一页。
type resultPage struct {
	ResultID     string
	Number, Size int
}

// newResultPage 补齐默认值并校验范围；nil 表示没有传入。
func newResultPage(resultID string, number, size *int) (resultPage, error) {
	page := resultPage{ResultID: resultID, Number: 1, Size: defaultResultPageSize}
	if number != nil {
		page.Number = *number
	}
	if size != nil {
		page.Size = *size
	}
	if page.Number < 1 || page.Number > maxResultPage {
		return page, issue(400, "INVALID_PARAMETERS", "page 须为从 1 开始的整数", "/page")
	}
	if page.Size < 1 || page.Size > maxResultPageSize {
		return page, issue(400, "INVALID_PARAMETERS", fmt.Sprintf("pageSize 须为 1 到 %d 的整数", maxResultPageSize), "/pageSize")
	}
	return page, nil
}

// resultPageFromQuery 从查询参数读取页码、每页行数与数据集合编号，供取回已保存结果时使用。
func resultPageFromQuery(query url.Values) (resultPage, error) {
	number := func(name string) (*int, error) {
		if !query.Has(name) {
			return nil, nil
		}
		n, err := strconv.Atoi(query.Get(name))
		if err != nil {
			return nil, issue(400, "INVALID_PARAMETERS", name+" 须为整数", "/"+name)
		}
		return &n, nil
	}
	page, err := number("page")
	if err != nil {
		return resultPage{}, err
	}
	size, err := number("pageSize")
	if err != nil {
		return resultPage{}, err
	}
	return newResultPage(query.Get("resultId"), page, size)
}

// bounds 返回本页在 total 行中的起止下标；页码超出末页时为空区间。
func (p resultPage) bounds(total int) (int, int) {
	start := min((p.Number-1)*p.Size, total)
	return start, min(start+p.Size, total)
}

// selectDatasets 取出要返回的数据集合并写入分页信息；编号不存在时返回 404。
func (p resultPage) selectDatasets(all []resultDataset) ([]resultDataset, error) {
	out := []resultDataset{}
	for _, ds := range all {
		if p.ResultID != "" && ds.ResultID != p.ResultID {
			continue
		}
		ds.Page, ds.PageSize, ds.TotalPages = p.Number, p.Size, (ds.Total+p.Size-1)/p.Size
		out = append(out, ds)
	}
	if p.ResultID != "" && len(out) == 0 {
		return nil, issue(404, "RESULT_NOT_FOUND", "没有编号为 "+p.ResultID+" 的数据集合，请使用返回结果中的 resultId", "/resultId")
	}
	return out, nil
}

// pageOf 从完整结果截取一页，用于首次请求的响应。
func (p resultPage) pageOf(all []resultDataset) ([]resultDataset, error) {
	out, err := p.selectDatasets(all)
	for i := range out {
		start, end := p.bounds(len(out[i].Rows))
		out[i].Rows = out[i].Rows[start:end]
	}
	return out, err
}

// resultHeaders 去掉行，只留下列定义与行数，写入执行记录；行另存到 rulehub_result_rows。
func resultHeaders(all []resultDataset) []resultDataset {
	out := slices.Clone(all)
	for i := range out {
		out[i].Rows = nil
	}
	return out
}

// saveResultRows 把完整结果逐行写入数据库，与执行记录同一事务提交。
func saveResultRows(ctx context.Context, tx pgx.Tx, executionID string, all []resultDataset) error {
	for _, ds := range all {
		_, err := tx.CopyFrom(ctx, pgx.Identifier{"rulehub_result_rows"}, []string{"execution_id", "result_id", "row_no", "cells"},
			pgx.CopyFromSlice(len(ds.Rows), func(i int) ([]any, error) {
				cells, err := json.Marshal(ds.Rows[i])
				return []any{executionID, ds.ResultID, i, cells}, err
			}))
		if err != nil {
			return err
		}
	}
	return nil
}

// loadResultPage 读取已保存结果的一页；调用方须先核对凭据与数据授权。
func loadResultPage(ctx context.Context, tx pgx.Tx, executionID string, headers []resultDataset, page resultPage) ([]resultDataset, error) {
	out, err := page.selectDatasets(headers)
	if err != nil {
		return nil, err
	}
	for i := range out {
		start, end := page.bounds(out[i].Total)
		rows, err := tx.Query(ctx, `SELECT cells FROM rulehub_result_rows WHERE execution_id=$1 AND result_id=$2 AND row_no>=$3 AND row_no<$4 ORDER BY row_no`, executionID, out[i].ResultID, start, end)
		if err != nil {
			return nil, err
		}
		out[i].Rows, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (body, error) {
			var raw json.RawMessage
			if err := row.Scan(&raw); err != nil {
				return nil, err
			}
			var cells body
			return cells, json.Unmarshal(raw, &cells)
		})
		if err != nil {
			return nil, err
		}
		if len(out[i].Rows) != end-start {
			return nil, missing()
		}
	}
	return out, nil
}

// storedResult 是执行记录中的数据或图形卡片结果。
type storedResult struct {
	Type     string            `json:"type"`
	Title    string            `json:"title"`
	Datasets []resultDataset   `json:"datasets"`
	Charts   []resultChartSpec `json:"charts"`
	Notes    []string          `json:"notes"`
}

// storedTypedResult 读取执行记录中的数据或图形卡片结果；结论记录返回假。
func storedTypedResult(raw json.RawMessage) (storedResult, bool) {
	var result storedResult
	if json.Unmarshal(raw, &result) != nil {
		return result, false
	}
	return result, result.Type == resultData || result.Type == resultChart
}
