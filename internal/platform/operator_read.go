package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"rulehub/internal/apiconnection"
	"rulehub/internal/engine"
)

// operatorRead 只存放一次数据集扫描的预算及经确认的分月方式。多个消费者共享同一份授权流。
type operatorRead struct {
	path, month string
	rows, bytes int
	budget      apiconnection.ScanBudget
	order       engine.SourceOrderBudget
	// filters 是下游过滤用到的字段编号，逐级传到物理接口读取，用于识别整列未返回。
	filters []string
}

// withFilters 在一次读取期间追加下游过滤字段，返回的函数恢复原值，避免影响同一方案的其他来源。
// 没有方案时新建一份，与 walkAssetRows 的默认行为一致。
func (p *operatorRead) withFilters(ids []string) (*operatorRead, func()) {
	if p == nil {
		p = &operatorRead{}
	}
	previous := p.filters
	p.filters = append(slices.Clone(previous), ids...)
	return p, func() { p.filters = previous }
}

// monthPaths 只允许显式绑定的接口输入，不能把固定 URL 参数、鉴权或游标当成可拆分的月份。
func monthPaths(ds engine.Dataset) []string {
	var paths []string
	for _, p := range ds.APIInputParams {
		paths = append(paths, p.Input)
	}
	for _, p := range ds.APIInputFilters {
		if !slices.Contains(paths, p.Input) {
			paths = append(paths, p.Input)
		}
	}
	return paths
}

// planOperatorRead 按同一逻辑数据集验证所有分支的扫描契约，不允许一条分支偷偷扩大另一条的范围。
func planOperatorRead(ds engine.Dataset, b registeredTable, blocks []engine.QueryBlock) (*operatorRead, error) {
	plan := &operatorRead{}
	plan.budget.RequiredFields = map[string]bool{}
	for i, block := range blocks {
		in := block.Input
		if in == nil || in.Dataset != ds.DatasetID {
			return nil, blockedPlan("算子数据集不匹配")
		}
		for _, id := range in.FieldIDs() {
			plan.budget.RequiredFields[id] = true
		}
		if i > 0 && (plan.path != in.SplitMonthInput || plan.path != "" && plan.month != in.Month) {
			return nil, badConfig("/rules", "同一数据集的分月参数和月份字段必须一致")
		}
		if in.SplitMonthInput == "" {
			continue
		}
		if b.Registration == nil || b.Registration.API == nil || !slices.Contains(monthPaths(ds), in.SplitMonthInput) || in.Month == "" || !slices.ContainsFunc(b.Table.Fields, func(f engine.Field) bool { return f.ID == in.Month }) {
			return nil, badConfig("/rules", "分月取数须指定已绑定的接口参数和可读取的月份字段")
		}
		plan.path, plan.month = in.SplitMonthInput, in.Month
	}
	return plan, nil
}

// monthRequests 仅拆分本次授权后已解析的年月列表，保留固定及其他动态参数。不给缺失基期补值。
func (p *operatorRead) monthRequests(values map[string]any) ([]map[string]any, error) {
	if p == nil || p.path == "" {
		return []map[string]any{values}, nil
	}
	var months []string
	for _, item := range inputMembers(values[p.path]) {
		value, ok := item.(string)
		if !ok {
			return nil, badConfig("/params", "分月取数需要已绑定的年月参数")
		}
		for _, x := range strings.Split(value, ",") {
			month := strings.TrimSpace(x)
			if _, err := time.Parse("2006-01", month); err != nil {
				return nil, badConfig("/params", "分月参数须采用 YYYY-MM")
			}
			if !slices.Contains(months, month) {
				months = append(months, month)
			}
			if len(months) > 24 {
				return nil, badConfig("/params", "单次分月请求最多读取 24 个月")
			}
		}
	}
	if len(months) == 0 {
		return nil, badConfig("/params", "缺少获准的计算月份")
	}
	requests := make([]map[string]any, 0, len(months))
	for _, month := range months {
		next := maps.Clone(values)
		next[p.path] = month
		requests = append(requests, next)
	}
	return requests, nil
}

// matchesMonth 验证上游确实履行月份条件，避免忽略查询参数而将同一批行重复计入。
func (p *operatorRead) matchesMonth(row engine.RawRow, values map[string]any) bool {
	v := fmt.Sprint(row[p.month])
	if len(v) >= 10 {
		v = v[:7]
	}
	return v == values[p.path]
}

// checkRow 在排序或写入私有暂存之前限制输入，避免仅靠最终分组数限制大型明细扫描。
func (p *operatorRead) checkRow(row engine.RawRow) error {
	p.rows++
	raw, err := json.Marshal(row)
	p.bytes += len(raw) + 1
	if err != nil || p.rows > p.budget.MaxRows || p.bytes > p.budget.MaxBytes {
		return blockedPlan("算子输入超出本次任务行数或字节预算，未使用截断数据")
	}
	return nil
}

// readOperators 试算先取得独立的凭据读取事务，按序同步交给两份方案。只在数据源完整结束后确认本次读取。
func (s *Server) readOperators(rq *request, cfg engine.Config, id, key string, grants map[string]grant, params map[string]any, public []string, plan *operatorRead, trial bool, runs ...*engine.OperatorRun) error {
	part := *rq
	ctx, cancel := context.WithTimeout(rq.r.Context(), rq.operatorTimeout())
	defer cancel()
	part.r = rq.r.WithContext(ctx)
	if trial {
		tx, err := s.store.db.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(rq.r.Context())
		part.tx = tx
		part.apiInputScopes = nil
	}
	err := engine.ScanOperators(ctx, key, func(push func(engine.Result) error) error {
		return s.walkDatasetPlan(&part, cfg, id, grants, params, engine.Options{PublicFieldIDs: public}, nil, plan, func(batch engine.Result) error {
			if e := push(batch); e != nil {
				return blockedPlan(e.Error())
			}
			return nil
		})
	}, runs...)
	return err
}

// readGroups 在原始数据集权限下按请求契约分组。保留首次出现顺序，让两路试算消费相同的完整输入。
func readGroups(blocks []engine.QueryBlock) [][]engine.QueryBlock {
	indices := map[string]int{}
	var groups [][]engine.QueryBlock
	for _, b := range blocks {
		key := b.Input.ScanKey()
		i, ok := indices[key]
		if !ok {
			i = len(groups)
			indices[key] = i
			groups = append(groups, nil)
		}
		groups[i] = append(groups[i], b)
	}
	return groups
}

// measureReadKeys 提前比较两路取数的真实契约。相同数据集的不同输入不能合并为一次无参数读取。
func measureReadKeys(ms []engine.Measure) []string {
	var keys []string
	for _, m := range ms {
		for _, x := range m.SourceInputs() {
			keys = append(keys, x.ScanKey())
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}
