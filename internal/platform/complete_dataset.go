package platform

import (
	"context"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

// walkCompleteDataset executes all authorized source rows once. The visitor's
// pages are provisional until the complete source and every callback succeed.
func (s *Server) walkCompleteDataset(rq *request, cfg engine.Config, datasetID string, grants map[string]grant, params map[string]any, opts engine.Options, visit func(engine.Result) error) error {
	cfg, err := s.datasetQueryConfig(rq, cfg, datasetID, params)
	if err != nil {
		return err
	}
	binding, opts, applied, err := s.prepareDatasetQuery(rq, cfg, datasetID, grants, params, opts)
	if err != nil {
		return err
	}
	table := binding.Table
	ctx := rq.r.Context()
	knownOrder := false
	var read func(func(engine.RawRow) error) error
	entry := binding.Registration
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
			return s.scanAPIResult(ctx, table, opts.OrganizationIDs, settings, credentials, endpoint, true, func(row engine.RawRow) error {
				// Validate the complete upstream record, then spool only the fields
				// this authorized query needs.
				projected := make(engine.RawRow, len(fields))
				for _, f := range fields {
					projected[f.ID] = row[f.ID]
				}
				return yield(projected)
			})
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
