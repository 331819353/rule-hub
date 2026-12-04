package platform

import "slices"

// groupOperands finalizes the single-dataset view of an explicit joint group.
// Its exact post-filter operands are retained for the later cross-dataset pass,
// so medians and distinct counts can be recomputed from the Pi-produced values.
func (plan *datasetExecutionPlan) groupOperands(rows []body, source int) (*groupedDataset, *previewGroupContribution, error) {
	records := make([]body, 0, len(rows))
	for _, row := range rows {
		for _, key := range plan.Group.Keys {
			if _, ok := row[key.Alias]; !ok {
				return nil, nil, invalidPiOutput()
			}
		}
		for _, metric := range plan.Group.Metrics {
			if _, ok := row[metric.Alias]; !ok {
				return nil, nil, invalidPiOutput()
			}
			if _, ok := row[metric.Weight]; metric.Weight != "" && !ok {
				return nil, nil, invalidPiOutput()
			}
		}
		records = append(records, body{"data": row})
	}
	group := newGroupedDataset(plan, nil)
	if err := group.addBatch(decisionBatch{records: records, sourceRows: source, keptRows: len(rows)}); err != nil {
		return nil, nil, err
	}
	return group, &previewGroupContribution{Plan: plan, Records: records, Source: source, Kept: len(rows)}, nil
}

// cachedRuleSample keeps the private operands out of the editor response while
// allowing both preview tabs to reuse one authorized sample and execution.
type cachedRuleSample struct {
	Result ruleEffectResult          `json:"result"`
	Group  *previewGroupContribution `json:"group,omitempty"`
}

// previewGroupContribution holds locally processed operands. Group finals cannot
// be added directly for distinct counts, ranks, medians or weighted averages.
type previewGroupContribution struct {
	Plan    *datasetExecutionPlan `json:"plan"`
	Records []body                `json:"records"`
	Source  int                   `json:"source"`
	Kept    int                   `json:"kept"`
}

// collect folds one completed dataset into a joint conclusion using its scoped
// rule and the schema compatibility checks also used for full-volume queries.
func (c *previewGroupContribution) collect(groups map[string]*combinedGroup, d conclusionDatasetInput, position int) error {
	if c == nil {
		return nil
	}
	key := c.Plan.acrossRule()
	g := groups[key]
	if g == nil {
		g = &combinedGroup{position: position}
		groups[key] = g
	}
	if err := g.include(c.Plan, nil, d.Dataset, d.Name, jsonFingerprint(c.Plan)); err != nil {
		return err
	}
	return g.data.addBatch(decisionBatch{records: c.Records, sourceRows: c.Source, keptRows: c.Kept})
}

// appendJointResults makes exact joint statistics available only to the writer.
// The ordered dataset list still contains every independent processed result.
func appendJointResults(inputs []conclusionDatasetInput, groups map[string]*combinedGroup) []conclusionDatasetInput {
	for i := range inputs {
		for _, g := range groups {
			if g.position != i || len(g.ids) < 2 {
				continue
			}
			d := inputs[i]
			result := g.output("", outputData)
			d.Dataset = "combined/" + fingerprint(g.ids)
			d.Name = result["name"].(string) + "（跨数据集汇总）"
			d.SourceDatasetIDs = g.ids
			for _, peer := range inputs {
				if peer.Partial && slices.Contains(g.ids, peer.Dataset) {
					d.Partial = true
					break
				}
			}
			d.Rows = []body{}
			for _, r := range result["records"].([]body) {
				d.Rows = append(d.Rows, r["data"].(body))
			}
			inputs = append(inputs, d)
		}
	}
	return inputs
}
