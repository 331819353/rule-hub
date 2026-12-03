package platform

import (
	"slices"

	"rulehub/internal/engine"
)

// hasWindow reports whether any output depends on retained rows in other pages.
func (p *datasetExecutionPlan) hasWindow() bool {
	return slices.ContainsFunc(p.Calculations, func(c calculation) bool { return c.AfterFilter })
}

// scanDecisions streams ordinary filters directly to the consumer. Global sorts
// and windows retain only already projected surviving records and finalize once
// the whole authorized scan succeeds. An empty scan still emits its coverage.
func (p *datasetExecutionPlan) scanDecisions(scan datasetScan, output serviceOutput, visit func(decisionBatch) error) error {
	global := p.hasWindow() || p.Group == nil && (len(p.Sort) > 0 || p.Limit > 0)
	if !global {
		return scan(func(page engine.Result) error {
			batch, err := p.evaluateRows(page, output)
			if err != nil {
				return err
			}
			return visit(batch)
		})
	}
	var all []keptRow
	examined, retained := 0, 0
	limit := p.Limit
	bounded := limit > 0 && !p.hasWindow() && p.Group == nil
	err := scan(func(page engine.Result) error {
		kept, err := p.decideRows(page)
		if err != nil {
			return err
		}
		retained += len(kept)
		all = append(all, kept...)
		// Discard rows below the current top N once at least another block
		// accumulates. Stable ties keep earlier source rows ahead of later pages.
		if bounded && len(all)-limit >= max(limit, 256) {
			if len(p.Sort) > 0 {
				slices.SortStableFunc(all, func(a, b keptRow) int { return compareOrder(a.evidence, b.evidence, p.Sort) })
			}
			clear(all[limit:])
			all = all[:limit]
		}
		examined += max(page.Examined, len(page.Rows))
		return nil
	})
	if err != nil {
		return err
	}
	batch := p.finishRows(all, examined, output)
	batch.keptRows = retained
	return visit(batch)
}
