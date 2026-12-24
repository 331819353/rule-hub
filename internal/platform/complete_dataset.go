package platform

import (
	"context"
	"errors"

	"rulehub/internal/apiconnection"
	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

// walkCompleteDataset executes all authorized source rows once. The visitor's
// pages are provisional until the complete source and every callback succeed.
func (s *Server) walkCompleteDataset(rq *request, cfg engine.Config, datasetID string, grants map[string]grant, params map[string]any, opts engine.Options, visit func(engine.Result) error) error {
	return s.walkDataset(rq, cfg, datasetID, grants, params, opts, nil, visit)
}

// partialRead records an interface read that stopped at a failed page after
// earlier pages were read. The rows of those pages were processed; Message is
// the business explanation of the page failure.
type partialRead struct {
	PagesRead int    `json:"pagesRead"`
	Rows      int    `json:"rowCount"`
	Code      string `json:"code"`
	Message   string `json:"message"`
}

// acceptPartialScan keeps the rows of an interface read that failed on a later
// page when the caller accepts partial data (partial non-nil): it records the
// pages and rows read with the business reason and reports success. Any other
// error, or any error when partial is nil, is returned unchanged.
func acceptPartialScan(ctx context.Context, err error, rows int, partial *partialRead) error {
	pages, ok := apiconnection.PartialScan(err)
	if !ok || partial == nil {
		return err
	}
	p := asProblem(resultSourceError(ctx, err))
	*partial = partialRead{PagesRead: pages, Rows: rows, Code: p.Code, Message: p.Message}
	return nil
}

// walkDataset is walkCompleteDataset with an optional partial-read policy.
// With partial nil every source failure fails the walk. With partial set, an
// interface page that fails after at least one complete page ends the read
// instead: the rows already read are processed and partial describes the gap.
// Database and built-in sources are always read completely.
func (s *Server) walkDataset(rq *request, cfg engine.Config, datasetID string, grants map[string]grant, params map[string]any, opts engine.Options,
	partial *partialRead, visit func(engine.Result) error) error {
	return s.walkDatasetPlan(rq, cfg, datasetID, grants, params, opts, partial, nil, visit)
}

// walkDatasetPlan 复用原授权和行级规则，算子路径额外约束物理扫描量，且不接受部分成功。
func (s *Server) walkDatasetPlan(rq *request, cfg engine.Config, datasetID string, grants map[string]grant, params map[string]any, opts engine.Options,
	partial *partialRead, plan *operatorRead, visit func(engine.Result) error) error {
	cfg, err := s.datasetQueryConfig(rq, cfg, datasetID, params)
	if err != nil {
		return err
	}
	binding, opts, applied, err := s.prepareDatasetQuery(rq, cfg, datasetID, grants, params, opts)
	if err != nil {
		return err
	}
	table := binding.Table
	if binding.Asset != nil {
		opts.Limit, opts.ScanLimit, opts.After = engine.MaxOperatorRows, engine.MaxOperatorRows, nil
		assetParams := rq.tenant.flowParams(table.ID, params, cfg.APIParameterValues)
		plan, restore := plan.withFilters(engine.FilterFieldIDs(cfg, applied))
		defer restore()
		return s.walkAssetRows(rq, binding.Asset, grants, assetParams, cfg.APIInputValues, plan, func(rows []engine.RawRow) error {
			result, e := engine.Execute(rq.r.Context(), cfg, apiResultReadTable(table), rows, params, opts)
			if e != nil {
				return e
			}
			if result.Truncated || result.ScanLimited {
				return blockedPlan("数据集结果超过读取上限")
			}
			return visit(result)
		})
	}
	entry := binding.Registration
	if entry != nil && entry.API != nil {
		// API reads carry a platform row identity so a business column that
		// repeats in a wider query scope cannot fail the whole dataset.
		table = apiResultReadTable(table)
	}
	ctx := rq.r.Context()
	if plan != nil {
		limits := engine.ExecutionLimits(ctx)
		plan.budget.MaxRows, plan.budget.MaxBytes, plan.budget.MaxPages = limits.Rows, limits.Bytes, limits.Pages
	}
	knownOrder := false
	var read func(func(engine.RawRow) error) error
	switch {
	case entry != nil && entry.API != nil:
		settings, credentials, err := s.apiResultSettings(rq, table.SourceID)
		if err != nil {
			return err
		}
		opts.SourceProjection = engine.SelectSourceFields(cfg, table, opts, applied)
		fields := opts.SourceProjection.Fields(table)
		endpoint := *entry.API
		endpoint.InputValues = cfg.APIInputValues
		if plan != nil {
			endpoint.Budget = &plan.budget
		}
		filters := engine.FilterFieldIDs(cfg, applied)
		if plan != nil {
			filters = append(filters, plan.filters...)
		}
		endpoint.Presence = trackFilterFields(table, filters)
		endpoint.SnapshotGuard = &apiconnection.SnapshotGuard{}
		requests, err := plan.monthRequests(endpoint.InputValues)
		if err != nil {
			return err
		}
		// 单份响应已验证的严格升序唯一键可直接流过，仍由引擎逐行校验登记顺序。
		knownOrder = len(requests) == 1 && apiAlreadyOrdered(table, endpoint)
		read = func(yield func(engine.RawRow) error) error {
			rows := 0
			for _, values := range requests {
				endpoint.InputValues = values
				found := false
				err := s.scanAPIResult(ctx, table, opts.OrganizationIDs, settings, credentials, endpoint, true, func(row engine.RawRow) error {
					if plan != nil && plan.path != "" {
						if !plan.matchesMonth(row, values) {
							return badConfig("/params", "接口响应的月份与请求不一致")
						}
						found = true
					}
					// Validate the complete upstream record, then spool only the fields
					// this authorized query needs.
					projected := make(engine.RawRow, len(fields))
					for _, f := range fields {
						projected[f.ID] = row[f.ID]
					}
					rows++
					return yield(projected)
				})
				if err != nil {
					if rows == 0 {
						err = rq.missingInputProblem(err, cfg, datasetID, values, credentials.QueryParams)
					}
					return acceptPartialScan(ctx, err, rows, partial)
				}
				if plan != nil && plan.path != "" && !found {
					return badConfig("/params", "分月取数缺少获准月份的记录")
				}
			}
			// 所有分月请求读完后再判断，某个月整月缺键不代表字段已被移除。
			return absentFilterColumn(endpoint.Presence)
		}
	case entry != nil:
		target, password, err := s.localResultCredentials(rq, table.SourceID)
		if err != nil {
			return err
		}
		opts.SourceProjection = engine.SelectSourceFields(cfg, table, opts, applied)
		knownOrder = dbconnection.HasIntegerPageKey(table)
		read = func(yield func(engine.RawRow) error) error {
			return target.ScanRows(ctx, password, bindSQLRelation(entry.Relation, cfg.QueryValues), table, opts.SourceProjection, opts.OrganizationIDs, datasetSourceConditions(cfg), yield)
		}
	default:
		read = func(yield func(engine.RawRow) error) error {
			scan := func(row engine.RawRow) error { return yield(binding.remapRows([]engine.RawRow{row})[0]) }
			if source, ok := s.source.(interface {
				ScanRows(context.Context, string, []string, func(engine.RawRow) error) error
			}); ok {
				return source.ScanRows(ctx, binding.Physical.ID, opts.OrganizationIDs, scan)
			}
			rows, err := s.source.Rows(ctx, binding.Physical.ID, opts.OrganizationIDs)
			if err != nil {
				return err
			}
			for _, row := range rows {
				if err := scan(row); err != nil {
					return err
				}
			}
			return nil
		}
	}
	const batchSize = 1024
	opts.After = nil
	opts.Limit, opts.ScanLimit = batchSize, batchSize
	batch := make([]engine.RawRow, 0, batchSize)
	sent := false
	flush := func() error {
		result, err := engine.Execute(ctx, cfg, table, batch, params, opts)
		if err != nil {
			return err
		}
		if err = visit(result); err != nil {
			return err
		}
		clear(batch)
		batch = batch[:0]
		sent = true
		return nil
	}
	// Keep rule/sort/visitor errors intact when a connector uses the visitor's
	// return value to abort its open result set. Only source faults are mapped.
	checkedRead := func(yield func(engine.RawRow) error) error {
		var visitErr error
		err := read(func(row engine.RawRow) error {
			if plan != nil {
				if rq.task != nil && plan.rows%1024 == 0 {
					rq.task.observe(plan.budget.Pages, plan.rows, plan.bytes)
				}
				if visitErr = plan.checkRow(row); visitErr != nil {
					return visitErr
				}
			}
			visitErr = yield(row)
			return visitErr
		})
		if visitErr != nil {
			return visitErr
		}
		mapped := resultSourceError(ctx, err)
		var absent *apiColumnAbsent
		if errors.As(err, &absent) {
			return namedMismatch(rq, table, err, mapped)
		}
		return mapped
	}
	var order *engine.SourceOrderBudget
	if plan != nil {
		order = &plan.order
	}
	err = engine.WalkSourceRowsWithBudget(ctx, table, opts.OrganizationIDs, knownOrder, checkedRead, func(row engine.RawRow) error {
		batch = append(batch, row)
		if len(batch) == batchSize {
			return flush()
		}
		return nil
	}, order)
	if err != nil {
		return err
	}
	if len(batch) > 0 || !sent {
		return flush()
	}
	return nil
}
