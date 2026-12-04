package platform

import (
	"encoding/json"
	"fmt"
	"html"
	"math/big"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

type groupCounts struct {
	SourceRowCount int `json:"sourceRowCount"`
	KeptRowCount   int `json:"keptRowCount"`
	GroupCount     int `json:"groupCount"`
}

// columns builds a stable, collision-free output schema. Aggregate decimals
// travel as strings so totals are exact even outside JavaScript's integer range.
func (group *groupPlan) columns(inputs []engine.Column) []engine.Column {
	label := func(field planField) string {
		for _, col := range inputs {
			if col.FieldID == field.ID && col.Label != "" && col.Label != col.Field {
				return col.Label
			}
		}
		if term := group.BusinessLabels[field.ID]; term != "" {
			return term
		}
		return field.Alias
	}
	columns := make([]engine.Column, 0, len(group.Keys)+1+len(group.Metrics))
	for _, key := range group.Keys {
		columns = append(columns, engine.Column{FieldID: key.ID, Field: key.Alias, Label: label(key), Type: key.Type})
	}
	add := func(alias, title, kind string) {
		for slices.ContainsFunc(columns, func(c engine.Column) bool { return c.Field == alias }) {
			alias += "_"
		}
		columns = append(columns, engine.Column{Field: alias, Label: title, Type: kind})
	}
	add("row_count", "记录数", "integer")
	for _, metric := range group.Metrics {
		kind := "decimal"
		if metric.Op == "count" || metric.Op == "distinct" {
			kind = "integer"
		}
		alias := metric.Alias + "_" + metric.Op
		title := label(metric.planField) + " " + groupOpLabels[metric.Op]
		if metric.Weight != "" {
			alias += "_" + metric.Weight
			title += " (" + label(planField{ID: metric.WeightID, Alias: metric.Weight}) + ")"
		}
		add(alias, title, kind)
	}
	if len(group.Sets) > 1 {
		add("grouping_level", "分组维度", "stringList")
	}
	return columns
}

type metricTotal struct {
	value    big.Rat
	count    int64
	weight   big.Rat
	distinct map[string]struct{}
	values   []*big.Rat
}

// add skips null measures and uses exact arithmetic for sums, counts and
// extrema. A null-only measure stays null while its rows still count in the group.
func (total *metricTotal) add(metric groupMetric, row body) error {
	op, input := metric.Op, row[metric.Alias]
	if input == nil {
		return nil
	}
	switch op {
	case "count":
		total.count++
		return nil
	case "distinct":
		if total.distinct == nil {
			total.distinct = map[string]struct{}{}
		}
		total.distinct[stableValue(metric.Type, input)] = struct{}{}
		return nil
	}
	number, ok := sortDecimal(input)
	if !ok {
		return issue(409, "CONFIGURATION_UNAVAILABLE", "分组指标与已配置的数值类型不一致", "")
	}
	switch op {
	case "sum", "avg":
		total.value.Add(&total.value, number)
	case "weighted_avg":
		if row[metric.Weight] == nil {
			return nil
		}
		w, ok := sortDecimal(row[metric.Weight])
		if !ok {
			return issue(409, "CONFIGURATION_UNAVAILABLE", "加权平均的权重不是数值", "")
		}
		total.weight.Add(&total.weight, w)
		total.value.Add(&total.value, new(big.Rat).Mul(number, w))
	case "median":
		total.values = append(total.values, number)
	case "min":
		if total.count == 0 || number.Cmp(&total.value) < 0 {
			total.value.Set(number)
		}
	case "max":
		if total.count == 0 || number.Cmp(&total.value) > 0 {
			total.value.Set(number)
		}
	default:
		return issue(409, "CONFIGURATION_UNAVAILABLE", "分组指标的聚合方式不可用", "")
	}
	total.count++
	return nil
}

// decimalResult keeps terminating decimals exact. Repeating averages are rounded
// to six fractional places once, after combining all pages of the dataset.
func decimalResult(value *big.Rat) string {
	scale, exact := value.FloatPrec()
	if !exact {
		scale = 6
	}
	result := value.FloatString(scale)
	if strings.Contains(result, ".") {
		result = strings.TrimRight(strings.TrimRight(result, "0"), ".")
	}
	if result == "-0" {
		return "0"
	}
	return result
}

// result formats a metric without mutating its accumulator, allowing consumers
// to project data and conclusions from the same completed groups.
func (total *metricTotal) result(op string) any {
	if op == "count" {
		return total.count
	}
	if op == "distinct" {
		return len(total.distinct)
	}
	if total.count == 0 {
		return nil
	}
	if op == "weighted_avg" {
		if total.weight.Sign() == 0 {
			return nil
		}
		return decimalResult(new(big.Rat).Quo(&total.value, &total.weight))
	}
	if op == "median" {
		values := slices.Clone(total.values)
		slices.SortFunc(values, func(a, b *big.Rat) int { return a.Cmp(b) })
		middle := len(values) / 2
		if len(values)%2 == 1 {
			return decimalResult(values[middle])
		}
		n := new(big.Rat).Add(values[middle-1], values[middle])
		return decimalResult(n.Quo(n, big.NewRat(2, 1)))
	}
	if op == "avg" {
		return decimalResult(new(big.Rat).Quo(&total.value, big.NewRat(total.count, 1)))
	}
	return decimalResult(&total.value)
}

type groupBucket struct {
	level   int
	keys    []any
	count   int
	metrics []metricTotal
}

type groupedDataset struct {
	plan    *datasetExecutionPlan
	columns []engine.Column
	buckets map[string]*groupBucket
	sets    []groupingSet
	counts  groupCounts
}

// newGroupedDataset allocates the buckets for a single reduction. Only explicitly
// combined, independently authorized sources can share them within one query.
func newGroupedDataset(plan *datasetExecutionPlan, inputs []engine.Column) *groupedDataset {
	data := &groupedDataset{plan: plan, columns: plan.groupColumns(inputs), buckets: map[string]*groupBucket{}, sets: plan.Group.groupingSets()}
	for i, set := range data.sets {
		if len(set.Keys) == 0 {
			data.bucket(i, make([]any, len(plan.Group.Keys)))
		}
	}
	return data
}

// bucket uses a typed tuple and grouping level to distinguish subtotals with
// missing dimensions from detail rows whose actual dimension value is null.
func (data *groupedDataset) bucket(level int, keys []any) *groupBucket {
	tuple, _ := json.Marshal([]any{level, keys})
	k := string(tuple)
	if b := data.buckets[k]; b != nil {
		return b
	}
	b := &groupBucket{level: level, keys: keys, metrics: make([]metricTotal, len(data.plan.Group.Metrics))}
	data.buckets[k] = b
	return b
}

// add reduces every retained input into its explicitly configured grouping sets.
func (data *groupedDataset) add(page engine.Result) error {
	batch, err := data.plan.evaluateRows(page, outputData)
	if err != nil {
		return err
	}
	return data.addBatch(batch)
}

// addBatch reduces a page, or an entire dataset after its window functions have run.
func (data *groupedDataset) addBatch(batch decisionBatch) error {
	group := data.plan.Group
	for _, record := range batch.records {
		row := record["data"].(body)
		for level, set := range data.sets {
			keys := make([]any, len(group.Keys))
			for i, key := range group.Keys {
				if slices.Contains(set.Keys, key.ID) {
					keys[i] = canonicalGroupValue(key.Type, row[key.Alias])
				}
			}
			bucket := data.bucket(level, keys)
			bucket.count++
			for _, i := range set.Metrics {
				if err := bucket.metrics[i].add(group.Metrics[i], row); err != nil {
					return err
				}
			}
		}
	}
	data.counts.SourceRowCount += batch.sourceRows
	data.counts.KeptRowCount += batch.keptRows
	return nil
}

// groupSortField maps source ordering to an output key or an unambiguous
// aggregated measure. The dimension keys provide deterministic tie breakers.
func (group *groupPlan) groupSortField(step sortStep, columns []engine.Column) (sortStep, bool) {
	if step.Output {
		return step, slices.ContainsFunc(columns, func(c engine.Column) bool { return c.Field == step.Alias && c.Type == step.Type })
	}
	for _, key := range group.Keys {
		if step.FieldID == key.ID {
			return step, true
		}
	}
	var matches []engine.Column
	for i, metric := range group.Metrics {
		if metric.ID == step.FieldID {
			matches = append(matches, columns[len(group.Keys)+1+i])
		}
	}
	if len(matches) != 1 {
		return sortStep{}, false
	}
	step.Alias, step.Type = matches[0].Field, matches[0].Type
	return step, true
}

// rows emits one row per tuple after the last page. Default dimension ordering
// also makes the order of tied explicitly sorted groups stable between requests.
func (data *groupedDataset) rows() []engine.Row {
	group := data.plan.Group
	rows := make([]engine.Row, 0, len(data.buckets))
	for _, bucket := range data.buckets {
		record := body{data.columns[len(group.Keys)].Field: bucket.count}
		for i, key := range group.Keys {
			record[key.Alias] = bucket.keys[i]
		}
		set := data.sets[bucket.level]
		for i, metric := range group.Metrics {
			var value any
			if slices.Contains(set.Metrics, i) {
				value = bucket.metrics[i].result(metric.Op)
			}
			record[data.columns[len(group.Keys)+1+i].Field] = value
		}
		if len(data.sets) > 1 {
			aliases := []string{}
			for _, id := range set.Keys {
				for _, key := range group.Keys {
					if key.ID == id {
						aliases = append(aliases, key.Alias)
						break
					}
				}
			}
			record[data.columns[len(group.Keys)+1+len(group.Metrics)].Field] = aliases
		}
		rows = append(rows, engine.Row{Data: record})
	}
	// Establish a reproducible source order for tied window keys before computing
	// group shares and averages, then apply HAVING, requested ordering and Top N.
	var natural []sortStep
	for _, k := range group.Keys {
		natural = append(natural, sortStep{Alias: k.Alias, Type: k.Type})
	}
	if len(data.sets) > 1 {
		natural = append(natural, sortStep{Alias: data.columns[len(group.Keys)+len(group.Metrics)+1].Field, Type: "stringList"})
	}
	sortRows(rows, natural)
	values := make([]body, len(rows))
	for i, row := range rows {
		values[i] = row.Data
	}
	for _, c := range data.plan.GroupCalculations {
		c.apply(values)
	}
	rows = slices.DeleteFunc(rows, func(row engine.Row) bool {
		return slices.ContainsFunc(group.Having, func(p groupPredicate) bool { return !p.matches(row.Data) })
	})
	var order []sortStep
	for _, step := range data.plan.Sort {
		if mapped, ok := group.groupSortField(step, data.columns); ok {
			order = append(order, mapped)
		}
	}
	sortRows(rows, order)
	if limit := data.plan.Limit; limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	data.counts.GroupCount = len(rows)
	return rows
}

// groupLine describes exactly the values of one aggregated record. Its callers
// escape the text for HTML or emit it as a plain JSON string.
func groupLine(row engine.Row, columns []engine.Column) string {
	parts := make([]string, 0, len(columns))
	for _, col := range columns {
		value := "空值"
		if v := row.Data[col.Field]; v != nil {
			value = fmt.Sprint(v)
		}
		parts = append(parts, col.Label+"："+value)
	}
	return strings.Join(parts, "，")
}

// applyGroupPlan projects the preview sample and its conclusions from the same
// groups while retaining source coverage and the scan's existing limit flags.
func (sample *effectSample) applyGroupPlan(plan *datasetExecutionPlan) error {
	data := newGroupedDataset(plan, sample.Columns)
	batch, err := plan.evaluateRows(sample.Result, outputData)
	if err != nil {
		return err
	}
	if err := data.addBatch(batch); err != nil {
		return err
	}
	if plan.acrossRule() != "" {
		sample.contribution = &previewGroupContribution{Plan: plan, Records: batch.records, Source: batch.sourceRows, Kept: batch.keptRows}
	}
	sample.presentGroups(data)
	return nil
}

// presentGroups renders the same finalized groups and counts in both preview tabs.
func (sample *effectSample) presentGroups(data *groupedDataset) {
	sample.Rows, sample.Columns = data.rows(), data.columns
	sample.groupResult = &data.counts
	var summary strings.Builder
	fmt.Fprintf(&summary, `<span class="line">本次样本 %d 条，参与分组 %d 条，共 %d 组。</span>`,
		data.counts.SourceRowCount, data.counts.KeptRowCount, data.counts.GroupCount)
	for _, row := range sample.Rows {
		fmt.Fprintf(&summary, `<span class="line">%s</span>`, html.EscapeString(groupLine(row, data.columns)))
	}
	sample.plannedPreview = &ruleAgentPreview{Title: sample.name, HTML: summary.String(), SampleRows: []int{}, Notes: []string{}}
}

// completeGroupOutput scans the authorized dataset once and combines matching
// keys across page boundaries before building either external response.
func (script publishedRuleScript) completeGroupOutput(scan datasetScan, name string, output serviceOutput) (body, int, error) {
	data := newGroupedDataset(script.Plan, nil)
	if err := script.Plan.scanDecisions(scan, outputData, data.addBatch); err != nil {
		return nil, 0, err
	}
	return data.output(script.DatasetID, name, script.PlanSHA256, output), data.counts.SourceRowCount, nil
}

// output materializes the shared result contract only after all inputs have been scanned.
func (data *groupedDataset) output(id, name, hash string, output serviceOutput) body {
	rows := data.rows()
	counts := data.counts
	status := "plan_verified"
	if counts.SourceRowCount == 0 {
		status = "no_data"
	}
	result := body{"datasetId": id, "contract": groupPlanContract, "grain": "group", "name": name, "verification": status,
		"sourceRowCount": counts.SourceRowCount, "keptRowCount": counts.KeptRowCount, "droppedRowCount": counts.SourceRowCount - counts.KeptRowCount,
		"resultRowCount": len(rows), "planSha256": hash}
	records, conclusions := []body{}, []body{}
	for _, row := range rows {
		if output != outputConclusions {
			records = append(records, body{"data": row.Data})
		}
		if output != outputData {
			conclusions = append(conclusions, body{"summary": groupLine(row, data.columns), "evidence": row.Data})
		}
	}
	if output != outputConclusions {
		result["records"] = records
	}
	if output != outputData {
		result["conclusions"] = conclusions
	}
	return result
}
