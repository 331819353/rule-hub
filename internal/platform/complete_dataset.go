package platform

import (
	"context"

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
	cfg, err := s.datasetQueryConfig(rq, cfg, datasetID, params)
	if err != nil {
		return err
	}
	binding, opts, applied, err := s.prepareDatasetQuery(rq, cfg, datasetID, grants, params, opts)
	if err != nil {
		return err
	}
	table := binding.Table
	entry := binding.Registration
	if entry != nil && entry.API != nil {
		// API reads carry a platform row identity so a business column that
		// repeats in a wider query scope cannot fail the whole dataset.
		table = apiResultReadTable(table)
	}
	ctx := rq.r.Context()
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
		read = func(yield func(engine.RawRow) error) error {
			rows := 0
			err := s.scanAPIResult(ctx, table, opts.OrganizationIDs, settings, credentials, endpoint, true, func(row engine.RawRow) error {
				// Validate the complete upstream record, then spool only the fields
				// this authorized query needs.
				projected := make(engine.RawRow, len(fields))
				for _, f := range fields {
					projected[f.ID] = row[f.ID]
				}
				rows++
				return yield(projected)
			})
			return acceptPartialScan(ctx, err, rows, partial)
		}
	case entry != nil:
		target, password, err := s.localResultCredentials(rq, table.SourceID)
		if err != nil {
			return err
		}
		opts.SourceProjection = engine.SelectSourceFields(cfg, table, opts, applied)
		knownOrder = dbconnection.HasIntegerPageKey(table)
		read = func(yield func(engine.RawRow) error) error {
			return target.ScanRows(ctx, password, entry.Relation, table, opts.SourceProjection, opts.OrganizationIDs, datasetSourceConditions(cfg), yield)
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
	const batchSize = 256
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
		err := read(func(row engine.RawRow) error { visitErr = yield(row); return visitErr })
		if visitErr != nil {
			return visitErr
		}
		return resultSourceError(ctx, err)
	}
	err = engine.WalkSourceRows(ctx, table, opts.OrganizationIDs, knownOrder, checkedRead, func(row engine.RawRow) error {
		batch = append(batch, row)
		if len(batch) == batchSize {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(batch) > 0 || !sent {
		return flush()
	}
	return nil
}
