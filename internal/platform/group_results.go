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
			if col.FieldID == field.ID && col.Label != "" {
				return col.Label
			}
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
		add(metric.Alias+"_"+metric.Op, label(metric.planField)+" "+groupOpLabels[metric.Op], "decimal")
	}
	return columns
}

type metricTotal struct {
	value big.Rat
	count int64
}

// add skips null measures and uses exact arithmetic for sums, counts and
// extrema. A null-only measure stays null while its rows still count in the group.
func (total *metricTotal) add(op string, input any) error {
	if input == nil {
		return nil
	}
	number, ok := sortDecimal(input)
	if !ok {
		return issue(409, "CONFIGURATION_UNAVAILABLE", "分组指标与已配置的数值类型不一致", "")
	}
	switch op {
	case "sum", "avg":
		total.value.Add(&total.value, number)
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
	if total.count == 0 {
		return nil
	}
	if op == "avg" {
		return decimalResult(new(big.Rat).Quo(&total.value, big.NewRat(total.count, 1)))
	}
	return decimalResult(&total.value)
}

type groupBucket struct {
	keys    []any
	count   int
	metrics []metricTotal
}

type groupedDataset struct {
	plan    *datasetExecutionPlan
	columns []engine.Column
	buckets map[string]*groupBucket
	counts  groupCounts
}

// newGroupedDataset starts one accumulator per dataset, shared across its scan
// pages but never across datasets, grants or independent queries.
func newGroupedDataset(plan *datasetExecutionPlan, inputs []engine.Column) *groupedDataset {
	return &groupedDataset{plan: plan, columns: plan.Group.columns(inputs), buckets: map[string]*groupBucket{}}
}

// add first applies the same row predicates used by ordinary plans. JSON tuples
// distinguish composite keys, nulls and empty strings without delimiter collisions.
func (data *groupedDataset) add(page engine.Result) error {
	batch, err := data.plan.evaluateRows(page, outputData)
	if err != nil {
		return err
	}
	group := data.plan.Group
	for _, record := range batch.records {
		row := record["data"].(body)
		keys := make([]any, len(group.Keys))
		for i, key := range group.Keys {
			value := row[key.Alias]
			if key.Type == "decimal" && value != nil {
				number, ok := sortDecimal(value)
				if !ok {
					return issue(409, "CONFIGURATION_UNAVAILABLE", "分组键与已配置的数值类型不一致", "")
				}
				value = decimalResult(number)
			}
			keys[i] = value
		}
		encoded, err := json.Marshal(keys)
		if err != nil {
			return err
		}
		bucket := data.buckets[string(encoded)]
		if bucket == nil {
			bucket = &groupBucket{keys: keys, metrics: make([]metricTotal, len(group.Metrics))}
			data.buckets[string(encoded)] = bucket
		}
		bucket.count++
		for i, metric := range group.Metrics {
			if err := bucket.metrics[i].add(metric.Op, row[metric.Alias]); err != nil {
				return err
			}
		}
	}
	data.counts.SourceRowCount += batch.sourceRows
	data.counts.KeptRowCount += batch.keptRows
	data.counts.GroupCount = len(data.buckets)
	return nil
}

// groupSortField maps source ordering to an output key or an unambiguous
// aggregated measure. The dimension keys provide deterministic tie breakers.
func (group *groupPlan) groupSortField(step sortStep, columns []engine.Column) (sortStep, bool) {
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
		for i, metric := range group.Metrics {
			record[data.columns[len(group.Keys)+1+i].Field] = bucket.metrics[i].result(metric.Op)
		}
		rows = append(rows, engine.Row{Data: record})
	}
	var order []sortStep
	for _, step := range data.plan.Sort {
		if mapped, ok := group.groupSortField(step, data.columns); ok {
			order = append(order, mapped)
		}
	}
	for _, key := range group.Keys {
		order = append(order, sortStep{Alias: key.Alias, Type: key.Type, Direction: "asc"})
	}
	sortRows(rows, order)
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
	if err := data.add(sample.Result); err != nil {
		return err
	}
	sample.Rows, sample.Columns = data.rows(), data.columns
	sample.groupResult = &data.counts
	var summary strings.Builder
	fmt.Fprintf(&summary, `<span class="line">本次样本 %d 条，参与分组 %d 条，共 %d 组。</span>`,
		data.counts.SourceRowCount, data.counts.KeptRowCount, data.counts.GroupCount)
	for _, row := range sample.Rows {
		fmt.Fprintf(&summary, `<span class="line">%s</span>`, html.EscapeString(groupLine(row, data.columns)))
	}
	sample.plannedPreview = &ruleAgentPreview{Title: sample.name, HTML: summary.String(), SampleRows: []int{}, Notes: []string{}}
	return nil
}

// completeGroupOutput scans the authorized dataset once and combines matching
// keys across page boundaries before building either external response.
func (script publishedRuleScript) completeGroupOutput(scan datasetScan, name string, output serviceOutput) (body, int, error) {
	data := newGroupedDataset(script.Plan, nil)
	if err := scan(data.add); err != nil {
		return nil, 0, err
	}
	counts := data.counts
	rows := data.rows()
	status := "plan_verified"
	if counts.SourceRowCount == 0 {
		status = "no_data"
	}
	result := body{"datasetId": script.DatasetID, "contract": groupPlanContract, "grain": "group", "name": name, "verification": status,
		"sourceRowCount": counts.SourceRowCount, "keptRowCount": counts.KeptRowCount, "droppedRowCount": counts.SourceRowCount - counts.KeptRowCount,
		"resultRowCount": len(rows), "planSha256": script.PlanSHA256}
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
	return result, counts.SourceRowCount, nil
}
