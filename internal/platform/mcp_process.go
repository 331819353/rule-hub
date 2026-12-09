package platform

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

// Limits for the process_dataset MCP tool. A unit analysis produces a handful
// of processed datasets; the caps keep one execution's memory and the
// returned previews bounded.
const (
	mcpProcessMaxSteps          = 20
	mcpProcessMaxDatasets       = 20
	mcpProcessMaxCases          = 50
	mcpProcessDefaultLimit      = 50
	mcpProcessSourceRefsPerRow  = 5
	processedSummaryRowLimit    = 100
	processedSummarySourceLimit = 20
	evidenceSourceRowLimit      = 20
)

// mcpProcessStep is one declarative processing step. Op selects which of the
// other fields apply:
//
//	filter    conditions + match ("all" | "any")
//	derive    field + expr, or field + cases/default
//	aggregate groupBy + metrics
//	sort      orderBy
//	select    fields
//	limit     count
//
// RuleRef names the polished logic rule (e.g. "L1") the step implements, so
// every processed dataset records which rule produced which change.
type mcpProcessStep struct {
	Op         string             `json:"op"`
	RuleRef    string             `json:"ruleRef,omitempty"`
	Note       string             `json:"note,omitempty"`
	Match      string             `json:"match,omitempty"`
	Conditions []mcpDatasetFilter `json:"conditions,omitempty"`
	Field      string             `json:"field,omitempty"`
	Expr       string             `json:"expr,omitempty"`
	Cases      []mcpDeriveCase    `json:"cases,omitempty"`
	Default    any                `json:"default,omitempty"`
	GroupBy    []string           `json:"groupBy,omitempty"`
	Metrics    []mcpDatasetMetric `json:"metrics,omitempty"`
	OrderBy    []mcpDatasetOrder  `json:"orderBy,omitempty"`
	Fields     []string           `json:"fields,omitempty"`
	Count      int                `json:"count,omitempty"`
}

// mcpDeriveCase is one branch of a categorizing derive step: the first case
// whose conditions match sets the value. A string value of the form "{字段}"
// copies that field instead of a literal.
type mcpDeriveCase struct {
	When  []mcpDatasetFilter `json:"when"`
	Match string             `json:"match,omitempty"`
	Value any                `json:"value"`
}

type mcpProcessDatasetArgs struct {
	Dataset string `json:"dataset"`
	Name    string `json:"name,omitempty"`
	// Replaces names an earlier processed dataset this one corrects; the
	// replaced dataset is no longer verified or treated as a rule result.
	Replaces string           `json:"replaces,omitempty"`
	Steps    []mcpProcessStep `json:"steps"`
	Limit    *int             `json:"limit,omitempty"`
}

// processedStepLog records what one step did, for the agent's own checks and
// for later verification: the input and output row counts let a reviewer see
// exactly where rows were dropped or merged.
type processedStepLog struct {
	Index      int    `json:"index"`
	Op         string `json:"op"`
	RuleRef    string `json:"ruleRef,omitempty"`
	Note       string `json:"note,omitempty"`
	InputRows  int    `json:"inputRows"`
	OutputRows int    `json:"outputRows"`
	Detail     body   `json:"detail,omitempty"`
}

// processedDataset is the result of one process_dataset call. Every row keeps
// its lineage: the 1-based row numbers of the original authorized dataset
// (Source) it was derived from, even when the input was another processed
// dataset.
type processedDataset struct {
	ID         string
	Name       string
	Input      string // dataset the steps ran on (d1 or p1)
	Source     string // original authorized dataset id (d1)
	SourceName string
	Dataset    string // source dataset scope, for evidence
	Section    string
	Unit       string
	Partial    bool
	Steps      []processedStepLog
	Columns    []engine.Column
	Rows       []body
	Lineage    [][]int
	// InputSource lists the source rows the steps started from: every row
	// of an authorized input, or the lineage union of a processed input.
	// Assertions recompute expected values over these rows.
	InputSource  []int
	Replaces     string
	SupersededBy string
}

// processedRow is a working row during processing: its values and the source
// row numbers it came from.
type processedRow struct {
	data body
	src  []int
}

// processedDatasetSummary is the bounded, serializable view of a processed
// dataset attached to a unit conclusion for preview and later topic use.
type processedDatasetSummary struct {
	ID           string             `json:"id"`
	Name         string             `json:"name"`
	Input        string             `json:"input"`
	Replaces     string             `json:"replaces,omitempty"`
	SupersededBy string             `json:"supersededBy,omitempty"`
	Source       string             `json:"source"`
	SourceName   string             `json:"sourceName,omitempty"`
	Partial      bool               `json:"partial,omitempty"`
	RowCount     int                `json:"rowCount"`
	Truncated    bool               `json:"truncated,omitempty"`
	Columns      []processedColumn  `json:"columns"`
	Steps        []processedStepLog `json:"steps"`
	Rows         []body             `json:"rows"`
	RowSources   [][]int            `json:"rowSources,omitempty"`
}

type processedColumn struct {
	Field string `json:"field"`
	Label string `json:"label,omitempty"`
	Type  string `json:"type,omitempty"`
}

// asInput exposes a processed dataset to query_dataset and to evidence
// grounding under its own id (p1), carrying lineage back to the source rows.
func (p *processedDataset) asInput() conclusionDatasetInput {
	return conclusionDatasetInput{
		ID:                p.ID,
		Section:           p.Section,
		Dataset:           p.Dataset,
		Unit:              p.Unit,
		Name:              p.Name,
		Columns:           p.Columns,
		Partial:           p.Partial,
		Rows:              p.Rows,
		lineage:           p.Lineage,
		lineageSource:     p.Source,
		lineageSourceName: p.SourceName,
	}
}

// summary returns the bounded view of the dataset used in reports.
func (p *processedDataset) summary() processedDatasetSummary {
	cols := make([]processedColumn, 0, len(p.Columns))
	for _, c := range p.Columns {
		cols = append(cols, processedColumn{Field: c.Field, Label: c.Label, Type: c.Type})
	}
	n := min(len(p.Rows), processedSummaryRowLimit)
	rows := make([]body, 0, n)
	sources := make([][]int, 0, n)
	for i := 0; i < n; i++ {
		row := body{}
		for k, v := range p.Rows[i] {
			row[k] = transportScalar(v)
		}
		rows = append(rows, row)
		src := p.Lineage[i]
		sources = append(sources, slices.Clone(src[:min(len(src), processedSummarySourceLimit)]))
	}
	return processedDatasetSummary{
		ID:           p.ID,
		Name:         p.Name,
		Input:        p.Input,
		Replaces:     p.Replaces,
		SupersededBy: p.SupersededBy,
		Source:       p.Source,
		SourceName:   p.SourceName,
		Partial:      p.Partial,
		RowCount:     len(p.Rows),
		Truncated:    len(p.Rows) > n,
		Columns:      cols,
		Steps:        p.Steps,
		Rows:         rows,
		RowSources:   sources,
	}
}

// executeMCPProcess runs the steps over the input dataset and returns the new
// processed dataset. Input may be an authorized dataset or an earlier
// processed dataset; lineage always points at the original source rows.
func executeMCPProcess(id string, input conclusionDatasetInput, args mcpProcessDatasetArgs) (*processedDataset, error) {
	if len(args.Steps) == 0 {
		return nil, fmt.Errorf("steps must contain at least one processing step")
	}
	if len(args.Steps) > mcpProcessMaxSteps {
		return nil, fmt.Errorf("steps supports at most %d entries", mcpProcessMaxSteps)
	}

	source, sourceName := input.ID, input.Name
	if input.lineageSource != "" {
		source = input.lineageSource
		sourceName = input.lineageSourceName
	}
	rows := make([]processedRow, len(input.Rows))
	inputSource := make([]int, 0, len(input.Rows))
	for i, r := range input.Rows {
		var src []int
		if input.lineage != nil {
			src = input.lineage[i]
		} else {
			src = []int{i + 1}
		}
		rows[i] = processedRow{data: r, src: src}
		inputSource = append(inputSource, src...)
	}
	inputSource = uniqueSortedInts(inputSource)
	columns := slices.Clone(input.Columns)

	logs := make([]processedStepLog, 0, len(args.Steps))
	for i, step := range args.Steps {
		op := strings.ToLower(strings.TrimSpace(step.Op))
		log := processedStepLog{
			Index:     i + 1,
			Op:        op,
			RuleRef:   strings.TrimSpace(step.RuleRef),
			Note:      clipBytes(strings.TrimSpace(step.Note), 400),
			InputRows: len(rows),
		}
		var (
			detail body
			err    error
		)
		switch op {
		case "filter":
			rows, detail, err = processFilter(rows, columns, step)
		case "derive":
			rows, columns, detail, err = processDerive(rows, columns, step)
		case "aggregate":
			rows, columns, detail, err = processAggregate(rows, columns, step)
		case "sort":
			rows, detail, err = processSort(rows, columns, step)
		case "select":
			rows, columns, detail, err = processSelect(rows, columns, step)
		case "limit":
			rows, detail, err = processLimit(rows, step)
		default:
			err = fmt.Errorf("unsupported op %q (allowed: filter, derive, aggregate, sort, select, limit)", step.Op)
		}
		if err != nil {
			return nil, fmt.Errorf("step %d (%s): %w", i+1, cmp.Or(op, "?"), err)
		}
		log.OutputRows = len(rows)
		log.Detail = detail
		logs = append(logs, log)
	}

	name := strings.TrimSpace(args.Name)
	if name == "" {
		name = cmp.Or(input.Name, input.ID) + "（加工结果）"
	}
	out := &processedDataset{
		ID:          id,
		Name:        clipBytes(name, 200),
		Input:       input.ID,
		Source:      source,
		SourceName:  sourceName,
		Dataset:     input.Dataset,
		Section:     input.Section,
		Unit:        input.Unit,
		Partial:     input.Partial,
		Steps:       logs,
		Columns:     columns,
		Rows:        make([]body, len(rows)),
		Lineage:     make([][]int, len(rows)),
		InputSource: inputSource,
		Replaces:    strings.TrimSpace(args.Replaces),
	}
	for i, r := range rows {
		out.Rows[i] = r.data
		out.Lineage[i] = r.src
	}
	return out, nil
}

// compiledCondition is one resolved filter condition.
type compiledCondition struct {
	field string
	op    string
	value any
}

func compileConditions(columns []engine.Column, rows []processedRow, conditions []mcpDatasetFilter) ([]compiledCondition, error) {
	sample := sampleBodies(rows)
	out := make([]compiledCondition, 0, len(conditions))
	for _, c := range conditions {
		field, ok := resolveDatasetColumn(columns, sample, c.Field)
		if !ok {
			return nil, fmt.Errorf("unknown field %q", c.Field)
		}
		op, ok := normalizeFilterOp(c.Op)
		if !ok {
			return nil, fmt.Errorf("unsupported operator %q", c.Op)
		}
		out = append(out, compiledCondition{field: field, op: op, value: c.Value})
	}
	return out, nil
}

// matchConditions applies "all" (default) or "any" semantics.
func matchConditions(row body, conds []compiledCondition, anyMatch bool) bool {
	if len(conds) == 0 {
		return true
	}
	for _, c := range conds {
		hit := matchMCPFilter(row[c.field], c.op, c.value)
		if anyMatch && hit {
			return true
		}
		if !anyMatch && !hit {
			return false
		}
	}
	return !anyMatch
}

func parseMatch(match string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(match)) {
	case "", "all", "and":
		return false, nil
	case "any", "or":
		return true, nil
	}
	return false, fmt.Errorf("match must be \"all\" or \"any\"")
}

func processFilter(rows []processedRow, columns []engine.Column, step mcpProcessStep) ([]processedRow, body, error) {
	if len(step.Conditions) == 0 {
		return nil, nil, fmt.Errorf("filter requires at least one condition")
	}
	anyMatch, err := parseMatch(step.Match)
	if err != nil {
		return nil, nil, err
	}
	conds, err := compileConditions(columns, rows, step.Conditions)
	if err != nil {
		return nil, nil, err
	}
	kept := make([]processedRow, 0, len(rows))
	for _, r := range rows {
		if matchConditions(r.data, conds, anyMatch) {
			kept = append(kept, r)
		}
	}
	return kept, body{
		"match":       map[bool]string{false: "all", true: "any"}[anyMatch],
		"conditions":  describeConditions(conds),
		"droppedRows": len(rows) - len(kept),
	}, nil
}

func describeConditions(conds []compiledCondition) []body {
	out := make([]body, 0, len(conds))
	for _, c := range conds {
		entry := body{"field": c.field, "op": c.op}
		if c.value != nil {
			entry["value"] = c.value
		}
		out = append(out, entry)
	}
	return out
}

func processDerive(rows []processedRow, columns []engine.Column, step mcpProcessStep) ([]processedRow, []engine.Column, body, error) {
	field := strings.TrimSpace(step.Field)
	if field == "" {
		return nil, nil, nil, fmt.Errorf("derive requires field (the new column name)")
	}
	if strings.HasPrefix(field, "_") {
		return nil, nil, nil, fmt.Errorf("field must not start with \"_\"")
	}
	sample := sampleBodies(rows)
	if existing, ok := resolveDatasetColumn(columns, sample, field); ok {
		return nil, nil, nil, fmt.Errorf("field %q already exists as %q; choose a new name", field, existing)
	}
	hasExpr := strings.TrimSpace(step.Expr) != ""
	if hasExpr == (len(step.Cases) > 0) {
		return nil, nil, nil, fmt.Errorf("derive requires exactly one of expr or cases")
	}
	resolve := func(name string) (string, bool) { return resolveDatasetColumn(columns, sample, name) }

	out := make([]processedRow, len(rows))
	detail := body{"field": field}
	colType := "string"
	if hasExpr {
		node, refs, err := compileMCPExpr(step.Expr, resolve)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("expr: %w", err)
		}
		nulls := 0
		for i, r := range rows {
			data := cloneBody(r.data)
			if v, ok := node.eval(r.data); ok {
				data[field] = formatRatValue(v)
			} else {
				data[field] = nil
				nulls++
			}
			out[i] = processedRow{data: data, src: r.src}
		}
		colType = "decimal"
		detail["expr"] = step.Expr
		detail["fields"] = refs
		detail["nullRows"] = nulls
	} else {
		if len(step.Cases) > mcpProcessMaxCases {
			return nil, nil, nil, fmt.Errorf("cases supports at most %d entries", mcpProcessMaxCases)
		}
		type compiledCase struct {
			conds    []compiledCondition
			anyMatch bool
			value    any
			ref      string
		}
		cases := make([]compiledCase, 0, len(step.Cases))
		values := make([]any, 0, len(step.Cases)+1)
		for j, c := range step.Cases {
			if len(c.When) == 0 {
				return nil, nil, nil, fmt.Errorf("case %d requires when conditions", j+1)
			}
			anyMatch, err := parseMatch(c.Match)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("case %d: %w", j+1, err)
			}
			conds, err := compileConditions(columns, rows, c.When)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("case %d: %w", j+1, err)
			}
			ref, err := deriveValueRef(c.Value, resolve)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("case %d: %w", j+1, err)
			}
			cases = append(cases, compiledCase{conds: conds, anyMatch: anyMatch, value: c.Value, ref: ref})
			values = append(values, c.Value)
		}
		defaultRef, err := deriveValueRef(step.Default, resolve)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("default: %w", err)
		}
		values = append(values, step.Default)
		counts := make([]int, len(cases)+1)
		for i, r := range rows {
			data := cloneBody(r.data)
			hit := len(cases)
			for j, c := range cases {
				if matchConditions(r.data, c.conds, c.anyMatch) {
					hit = j
					break
				}
			}
			counts[hit]++
			if hit < len(cases) {
				data[field] = caseValue(r.data, cases[hit].value, cases[hit].ref)
			} else {
				data[field] = caseValue(r.data, step.Default, defaultRef)
			}
			out[i] = processedRow{data: data, src: r.src}
		}
		if allNumeric(values) {
			colType = "decimal"
		}
		caseDetail := make([]body, 0, len(cases))
		for j, c := range cases {
			caseDetail = append(caseDetail, body{"when": describeConditions(c.conds), "value": c.value, "rows": counts[j]})
		}
		detail["cases"] = caseDetail
		detail["default"] = step.Default
		detail["defaultRows"] = counts[len(cases)]
	}
	columns = append(slices.Clone(columns), engine.Column{Field: field, Label: field, Type: colType})
	return out, columns, detail, nil
}

// deriveValueRef recognizes a "{字段}" case value and resolves it.
func deriveValueRef(v any, resolve func(string) (string, bool)) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", nil
	}
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") {
		return "", nil
	}
	name := strings.TrimSpace(s[1 : len(s)-1])
	field, ok := resolve(name)
	if !ok {
		return "", fmt.Errorf("unknown field %s", s)
	}
	return field, nil
}

func caseValue(row body, literal any, ref string) any {
	if ref != "" {
		return row[ref]
	}
	return literal
}

func allNumeric(values []any) bool {
	seen := false
	for _, v := range values {
		if v == nil {
			continue
		}
		if s, ok := v.(string); ok && strings.HasPrefix(strings.TrimSpace(s), "{") {
			return false
		}
		if _, ok := parseMCPRat(v); !ok {
			return false
		}
		seen = true
	}
	return seen
}

func processAggregate(rows []processedRow, columns []engine.Column, step mcpProcessStep) ([]processedRow, []engine.Column, body, error) {
	if len(step.GroupBy) > mcpMaxGroupByFields {
		return nil, nil, nil, fmt.Errorf("groupBy supports at most %d fields", mcpMaxGroupByFields)
	}
	if len(step.Metrics) == 0 {
		return nil, nil, nil, fmt.Errorf("aggregate requires at least one metric")
	}
	if len(step.Metrics) > mcpMaxGroupMetrics {
		return nil, nil, nil, fmt.Errorf("metrics supports at most %d aggregations", mcpMaxGroupMetrics)
	}
	sample := sampleBodies(rows)
	groupFields := make([]string, 0, len(step.GroupBy))
	for _, g := range step.GroupBy {
		field, ok := resolveDatasetColumn(columns, sample, g)
		if !ok {
			return nil, nil, nil, fmt.Errorf("unknown groupBy field %q", g)
		}
		if !slices.Contains(groupFields, field) {
			groupFields = append(groupFields, field)
		}
	}
	type metric struct{ alias, op, field string }
	metrics := make([]metric, 0, len(step.Metrics))
	used := map[string]bool{}
	for _, f := range groupFields {
		used[f] = true
	}
	for _, m := range step.Metrics {
		op := strings.ToLower(strings.TrimSpace(m.Op))
		if op == "distinct" {
			op = "count_distinct"
		}
		switch op {
		case "count", "sum", "avg", "min", "max", "count_distinct":
		default:
			return nil, nil, nil, fmt.Errorf("unsupported metric op %q (allowed: count, sum, avg, min, max, count_distinct)", m.Op)
		}
		field := ""
		if raw := strings.TrimSpace(m.Field); raw != "" && raw != "*" {
			f, ok := resolveDatasetColumn(columns, sample, raw)
			if !ok {
				return nil, nil, nil, fmt.Errorf("unknown metric field %q", m.Field)
			}
			field = f
		} else if op != "count" {
			return nil, nil, nil, fmt.Errorf("metric %q requires a field", op)
		}
		alias := strings.TrimSpace(m.Alias)
		if alias == "" {
			alias = op
			if field != "" {
				alias += "_" + field
			}
		}
		if used[alias] {
			return nil, nil, nil, fmt.Errorf("duplicate output column %q; give the metric a unique alias", alias)
		}
		used[alias] = true
		metrics = append(metrics, metric{alias: alias, op: op, field: field})
	}

	type bucket struct {
		keys []any
		rows []indexedRow
		src  []int
	}
	buckets := map[string]*bucket{}
	order := make([]*bucket, 0)
	for i, r := range rows {
		parts := make([]string, len(groupFields))
		keys := make([]any, len(groupFields))
		for j, f := range groupFields {
			keys[j] = r.data[f]
			parts[j] = canonicalKeyString(r.data[f])
		}
		key := strings.Join(parts, "\x00")
		b := buckets[key]
		if b == nil {
			b = &bucket{keys: keys}
			buckets[key] = b
			order = append(order, b)
		}
		b.rows = append(b.rows, indexedRow{rowNum: i + 1, data: r.data})
		b.src = append(b.src, r.src...)
	}
	// An ungrouped aggregate over zero rows still yields one total row.
	if len(groupFields) == 0 && len(order) == 0 {
		order = append(order, &bucket{})
	}

	out := make([]processedRow, 0, len(order))
	for _, b := range order {
		data := body{}
		for j, f := range groupFields {
			data[f] = b.keys[j]
		}
		for _, m := range metrics {
			v, err := computeMCPMetric(b.rows, m.op, m.field)
			if err != nil {
				return nil, nil, nil, err
			}
			data[m.alias] = v
		}
		out = append(out, processedRow{data: data, src: uniqueSortedInts(b.src)})
	}

	newCols := make([]engine.Column, 0, len(groupFields)+len(metrics))
	for _, f := range groupFields {
		col := engine.Column{Field: f, Label: f, Type: "string"}
		if i := slices.IndexFunc(columns, func(c engine.Column) bool { return c.Field == f }); i >= 0 {
			col = columns[i]
		}
		newCols = append(newCols, col)
	}
	metricDetail := make([]body, 0, len(metrics))
	for _, m := range metrics {
		colType := "decimal"
		if m.op == "count" || m.op == "count_distinct" {
			colType = "integer"
		} else if m.op == "min" || m.op == "max" {
			if i := slices.IndexFunc(columns, func(c engine.Column) bool { return c.Field == m.field }); i >= 0 {
				colType = columns[i].Type
			}
		}
		newCols = append(newCols, engine.Column{Field: m.alias, Label: m.alias, Type: colType})
		entry := body{"alias": m.alias, "op": m.op}
		if m.field != "" {
			entry["field"] = m.field
		}
		metricDetail = append(metricDetail, entry)
	}
	return out, newCols, body{"groupBy": groupFields, "metrics": metricDetail, "groups": len(out)}, nil
}

func processSort(rows []processedRow, columns []engine.Column, step mcpProcessStep) ([]processedRow, body, error) {
	if len(step.OrderBy) == 0 {
		return nil, nil, fmt.Errorf("sort requires orderBy")
	}
	sample := sampleBodies(rows)
	type spec struct {
		field string
		desc  bool
	}
	specs := make([]spec, 0, len(step.OrderBy))
	described := make([]body, 0, len(step.OrderBy))
	for _, o := range step.OrderBy {
		field, ok := resolveDatasetColumn(columns, sample, o.Field)
		if !ok {
			return nil, nil, fmt.Errorf("unknown orderBy field %q", o.Field)
		}
		dir := strings.ToLower(strings.TrimSpace(o.Direction))
		if dir != "" && dir != "asc" && dir != "desc" {
			return nil, nil, fmt.Errorf("invalid orderBy direction %q", o.Direction)
		}
		specs = append(specs, spec{field: field, desc: dir == "desc"})
		described = append(described, body{"field": field, "direction": cmp.Or(dir, "asc")})
	}
	sorted := slices.Clone(rows)
	slices.SortStableFunc(sorted, func(a, b processedRow) int {
		for _, s := range specs {
			c := compareMCPValues(a.data[s.field], b.data[s.field])
			if c != 0 {
				if s.desc {
					return -c
				}
				return c
			}
		}
		return 0
	})
	return sorted, body{"orderBy": described}, nil
}

func processSelect(rows []processedRow, columns []engine.Column, step mcpProcessStep) ([]processedRow, []engine.Column, body, error) {
	if len(step.Fields) == 0 {
		return nil, nil, nil, fmt.Errorf("select requires fields")
	}
	sample := sampleBodies(rows)
	fields := make([]string, 0, len(step.Fields))
	for _, name := range step.Fields {
		field, ok := resolveDatasetColumn(columns, sample, name)
		if !ok {
			return nil, nil, nil, fmt.Errorf("unknown field %q", name)
		}
		if !slices.Contains(fields, field) {
			fields = append(fields, field)
		}
	}
	newCols := make([]engine.Column, 0, len(fields))
	for _, f := range fields {
		col := engine.Column{Field: f, Label: f}
		if i := slices.IndexFunc(columns, func(c engine.Column) bool { return c.Field == f }); i >= 0 {
			col = columns[i]
		}
		newCols = append(newCols, col)
	}
	out := make([]processedRow, len(rows))
	for i, r := range rows {
		data := make(body, len(fields))
		for _, f := range fields {
			data[f] = r.data[f]
		}
		out[i] = processedRow{data: data, src: r.src}
	}
	return out, newCols, body{"fields": fields}, nil
}

func processLimit(rows []processedRow, step mcpProcessStep) ([]processedRow, body, error) {
	if step.Count < 1 {
		return nil, nil, fmt.Errorf("limit requires count >= 1")
	}
	n := min(step.Count, len(rows))
	return rows[:n], body{"count": step.Count}, nil
}

// sampleBodies returns up to one row for resolveDatasetColumn's fallback
// lookup of fields that are not declared columns.
func sampleBodies(rows []processedRow) []body {
	if len(rows) == 0 {
		return nil
	}
	return []body{rows[0].data}
}

func cloneBody(in body) body {
	out := make(body, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}

func uniqueSortedInts(in []int) []int {
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

// processedDatasetResponse is what process_dataset returns to the agent: the
// step log, the columns and a page of rows with each row's source refs.
func processedDatasetResponse(p *processedDataset, limit int) body {
	n := min(limit, len(p.Rows))
	rows := make([]body, 0, n)
	for i := 0; i < n; i++ {
		row := body{"_row": i + 1}
		for k, v := range p.Rows[i] {
			row[k] = transportScalar(v)
		}
		src := p.Lineage[i]
		row["_src"] = slices.Clone(src[:min(len(src), mcpProcessSourceRefsPerRow)])
		row["_srcCount"] = len(src)
		rows = append(rows, row)
	}
	cols := make([]body, 0, len(p.Columns))
	for _, c := range p.Columns {
		cols = append(cols, body{"field": c.Field, "label": c.Label, "type": c.Type})
	}
	return body{
		"dataset":      p.ID,
		"name":         p.Name,
		"input":        p.Input,
		"source":       p.Source,
		"rowCount":     len(p.Rows),
		"returnedRows": len(rows),
		"partial":      p.Partial,
		"columns":      cols,
		"steps":        p.Steps,
		"rows":         rows,
		"replaces":     p.Replaces,
		"hint":         "加工结果集 " + p.ID + " 已保存；可用 query_dataset 以 dataset=\"" + p.ID + "\" 继续查询，或作为 process_dataset 的输入；引用证据时使用 {dataset:\"" + p.ID + "\", row:_row}。",
	}
}

// nextProcessedID returns "p1", "p2", ... for the n-th processed dataset.
func nextProcessedID(n int) string { return "p" + strconv.Itoa(n+1) }
