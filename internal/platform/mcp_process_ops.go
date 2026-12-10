package platform

// Analytical processing operators beyond filter/derive/aggregate: window
// functions, period-over-period comparison and pivot. Like the other steps
// they are deterministic and keep each output row's lineage to the source
// rows it stands for:
//
//   - window and compare_period keep every input row and only add columns;
//     a row's lineage stays its own source rows, so the rule assertions on
//     the result (rows_match, covers…) judge the same rows as before. The
//     rows a value was computed from (the partition, the earlier period) are
//     recorded in the step detail.
//   - pivot groups rows like aggregate; an output row's lineage is the union
//     of the rows it was built from.

import (
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/engine"
)

// Limits of the analytical operators.
const (
	mcpWindowMaxFuncs   = 10 // functions in one window step
	mcpPivotMaxColumns  = 60 // distinct pivot values (output columns)
	mcpCompareMaxFields = 10 // value fields of one compare_period step
)

// mcpWindowFunc is one function of a window step:
//
//	row_number / rank / dense_rank   position in the partition by orderBy
//	cumsum                           running sum of field up to the row
//	lag / lead                       field of the row offset rows before/after
//	share                            field / partition sum of field * scale
//	partition_sum / partition_avg /
//	partition_min / partition_max /
//	partition_count                  the partition's total of field
type mcpWindowFunc struct {
	Alias  string `json:"alias"`
	Fn     string `json:"fn"`
	Field  string `json:"field,omitempty"`
	Offset int    `json:"offset,omitempty"`
	Scale  any    `json:"scale,omitempty"`
}

// windowFnNeedsField lists the functions that read a field.
var windowFnNeedsField = map[string]bool{
	"cumsum": true, "lag": true, "lead": true, "share": true,
	"partition_sum": true, "partition_avg": true, "partition_min": true, "partition_max": true,
	"run_id": true, "run_length": true,
}

// windowFnNames lists every supported window function, for errors.
const windowFnNames = "row_number, rank, dense_rank, cumsum, lag, lead, share, partition_sum, partition_avg, partition_min, partition_max, partition_count, run_id, run_length"

// processWindow adds window-function columns: rows are split into partitions
// by partitionBy (one partition when empty) and ordered within each by
// orderBy; the output keeps the input rows in their input order.
func processWindow(rows []processedRow, columns []engine.Column, step mcpProcessStep) ([]processedRow, []engine.Column, body, error) {
	if len(step.Windows) == 0 {
		return nil, nil, nil, fmt.Errorf("window requires windows (functions to compute)")
	}
	if len(step.Windows) > mcpWindowMaxFuncs {
		return nil, nil, nil, fmt.Errorf("windows supports at most %d functions", mcpWindowMaxFuncs)
	}
	sample := sampleBodies(rows)
	partition, err := resolveFieldList(columns, sample, step.PartitionBy, "partitionBy")
	if err != nil {
		return nil, nil, nil, err
	}
	order, orderDetail, err := resolveOrder(columns, sample, step.OrderBy)
	if err != nil {
		return nil, nil, nil, err
	}
	type fn struct {
		alias, name, field string
		offset             int
		scale              *big.Rat
	}
	fns := make([]fn, 0, len(step.Windows))
	used := map[string]bool{}
	for _, c := range columns {
		used[c.Field] = true
	}
	detail := make([]body, 0, len(step.Windows))
	for _, w := range step.Windows {
		name := strings.ToLower(strings.TrimSpace(w.Fn))
		switch name {
		case "row_number", "rank", "dense_rank", "cumsum", "lag", "lead", "share",
			"partition_sum", "partition_avg", "partition_min", "partition_max", "partition_count", "run_id", "run_length":
		default:
			return nil, nil, nil, fmt.Errorf("unsupported window fn %q (allowed: %s)", w.Fn, windowFnNames)
		}
		f := fn{alias: strings.TrimSpace(w.Alias), name: name, offset: w.Offset}
		if f.alias == "" {
			return nil, nil, nil, fmt.Errorf("window fn %s requires an alias (the new column name)", name)
		}
		if used[f.alias] {
			return nil, nil, nil, fmt.Errorf("window alias %q already exists; choose another name", f.alias)
		}
		used[f.alias] = true
		if windowFnNeedsField[name] {
			field, ok := resolveDatasetColumn(columns, sample, w.Field)
			if !ok {
				return nil, nil, nil, fmt.Errorf("unknown field %q", w.Field)
			}
			f.field = field
		}
		if (name == "row_number" || name == "rank" || name == "dense_rank" || name == "cumsum" || name == "lag" || name == "lead" || name == "run_id" || name == "run_length") && len(order) == 0 {
			return nil, nil, nil, fmt.Errorf("window fn %s requires orderBy (row order is otherwise arbitrary)", name)
		}
		if name == "lag" || name == "lead" {
			if f.offset == 0 {
				f.offset = 1
			}
			if f.offset < 0 {
				return nil, nil, nil, fmt.Errorf("window fn %s offset must be positive", name)
			}
		}
		if name == "share" {
			f.scale = big.NewRat(100, 1)
			if w.Scale != nil {
				s, ok := parseMCPRat(w.Scale)
				if !ok {
					return nil, nil, nil, fmt.Errorf("share scale must be a number")
				}
				f.scale = s
			}
		}
		fns = append(fns, f)
		entry := body{"alias": f.alias, "fn": name}
		if f.field != "" {
			entry["field"] = f.field
		}
		if name == "lag" || name == "lead" {
			entry["offset"] = f.offset
		}
		detail = append(detail, entry)
	}

	// Partition the input row indexes, each partition in orderBy order.
	parts := map[string][]int{}
	var keys []string
	for i, r := range rows {
		k := rowKey(r.data, partition)
		if _, ok := parts[k]; !ok {
			keys = append(keys, k)
		}
		parts[k] = append(parts[k], i)
	}
	values := make([]body, len(rows))
	for i := range values {
		values[i] = body{}
	}
	for _, k := range keys {
		idx := parts[k]
		slices.SortStableFunc(idx, func(a, b int) int { return compareOrder(rows[a].data, rows[b].data, order) })
		for _, f := range fns {
			computeWindow(rows, idx, order, f.name, f.field, f.offset, f.scale, f.alias, values)
		}
	}
	out := make([]processedRow, len(rows))
	for i, r := range rows {
		data := make(body, len(r.data)+len(fns))
		for k, v := range r.data {
			data[k] = v
		}
		for k, v := range values[i] {
			data[k] = v
		}
		out[i] = processedRow{data: data, src: r.src, joined: r.joined}
	}
	newCols := slices.Clone(columns)
	for _, f := range fns {
		typ := "decimal"
		switch f.name {
		case "row_number", "rank", "dense_rank", "partition_count", "run_id", "run_length":
			typ = "integer"
		case "lag", "lead", "partition_min", "partition_max":
			if i := slices.IndexFunc(columns, func(c engine.Column) bool { return c.Field == f.field }); i >= 0 {
				typ = columns[i].Type
			}
		}
		newCols = append(newCols, engine.Column{Field: f.alias, Label: f.alias, Type: typ})
	}
	return out, newCols, body{"partitionBy": partition, "orderBy": orderDetail, "windows": detail, "partitions": len(keys)}, nil
}

// computeWindow fills one window function for one partition (idx in order).
func computeWindow(rows []processedRow, idx []int, order []orderSpec, name, field string, offset int, scale *big.Rat, alias string, values []body) {
	switch name {
	case "row_number":
		for pos, i := range idx {
			values[i][alias] = pos + 1
		}
	case "rank", "dense_rank":
		rank, dense := 0, 0
		for pos, i := range idx {
			if pos == 0 || compareOrder(rows[idx[pos-1]].data, rows[i].data, order) != 0 {
				rank, dense = pos+1, dense+1
			}
			if name == "rank" {
				values[i][alias] = rank
			} else {
				values[i][alias] = dense
			}
		}
	case "cumsum":
		total, seen := new(big.Rat), false
		for _, i := range idx {
			if v, ok := parseMCPRat(rows[i].data[field]); ok {
				total.Add(total, v)
				seen = true
			}
			if seen {
				values[i][alias] = formatRatValue(total)
			} else {
				values[i][alias] = nil
			}
		}
	case "run_id", "run_length":
		// Runs of adjacent rows (in orderBy order) whose field is a non-zero
		// number — a 0/1 flag such as {负载率} >= 80 derived beforehand.
		// run_id numbers the runs 1, 2, … within the partition; run_length
		// is the number of rows in the row's run. Rows outside every run
		// (flag 0 or empty) get null in both, so a filter on "not null"
		// keeps exactly the runs: 连续重载 N 小时, 连续 N 期达标.
		runs, start := 0, -1
		flush := func(end int) {
			if start < 0 {
				return
			}
			for p := start; p < end; p++ {
				if name == "run_id" {
					values[idx[p]][alias] = runs
				} else {
					values[idx[p]][alias] = end - start
				}
			}
			start = -1
		}
		for pos, i := range idx {
			if v, ok := parseMCPRat(rows[i].data[field]); ok && v.Sign() != 0 {
				if start < 0 {
					start, runs = pos, runs+1
				}
				continue
			}
			flush(pos)
			values[i][alias] = nil
		}
		flush(len(idx))
	case "lag", "lead":
		for pos, i := range idx {
			j := pos - offset
			if name == "lead" {
				j = pos + offset
			}
			if j >= 0 && j < len(idx) {
				values[i][alias] = rows[idx[j]].data[field]
			} else {
				values[i][alias] = nil
			}
		}
	default:
		// Partition aggregates and share.
		sum, count := new(big.Rat), 0
		var lo, hi *big.Rat
		for _, i := range idx {
			if name == "partition_count" {
				count++
				continue
			}
			v, ok := parseMCPRat(rows[i].data[field])
			if !ok {
				continue
			}
			sum.Add(sum, v)
			count++
			if lo == nil || v.Cmp(lo) < 0 {
				lo = new(big.Rat).Set(v)
			}
			if hi == nil || v.Cmp(hi) > 0 {
				hi = new(big.Rat).Set(v)
			}
		}
		for _, i := range idx {
			var v any
			switch name {
			case "partition_count":
				v = count
			case "partition_sum":
				if count > 0 {
					v = formatRatValue(sum)
				}
			case "partition_avg":
				if count > 0 {
					v = formatRatValue(new(big.Rat).Quo(sum, big.NewRat(int64(count), 1)))
				}
			case "partition_min":
				if lo != nil {
					v = formatRatValue(lo)
				}
			case "partition_max":
				if hi != nil {
					v = formatRatValue(hi)
				}
			case "share":
				own, ok := parseMCPRat(rows[i].data[field])
				if ok && sum.Sign() != 0 {
					r := new(big.Rat).Quo(own, sum)
					v = formatRatValue(r.Mul(r, scale))
				}
			}
			values[i][alias] = v
		}
	}
}

// orderSpec is one resolved orderBy entry.
type orderSpec struct {
	field string
	desc  bool
}

// resolveOrder resolves orderBy entries against the working columns.
func resolveOrder(columns []engine.Column, sample []body, orderBy []mcpDatasetOrder) ([]orderSpec, []body, error) {
	specs := make([]orderSpec, 0, len(orderBy))
	detail := make([]body, 0, len(orderBy))
	for _, o := range orderBy {
		field, ok := resolveDatasetColumn(columns, sample, o.Field)
		if !ok {
			return nil, nil, fmt.Errorf("unknown orderBy field %q", o.Field)
		}
		dir := strings.ToLower(strings.TrimSpace(o.Direction))
		if dir != "" && dir != "asc" && dir != "desc" {
			return nil, nil, fmt.Errorf("invalid orderBy direction %q", o.Direction)
		}
		specs = append(specs, orderSpec{field: field, desc: dir == "desc"})
		if dir == "" {
			dir = "asc"
		}
		detail = append(detail, body{"field": field, "direction": dir})
	}
	return specs, detail, nil
}

// compareOrder compares two rows by order specs.
func compareOrder(a, b body, order []orderSpec) int {
	for _, s := range order {
		c := compareMCPValues(a[s.field], b[s.field])
		if s.desc {
			c = -c
		}
		if c != 0 {
			return c
		}
	}
	return 0
}

// resolveFieldList resolves a list of field names (deduplicated).
func resolveFieldList(columns []engine.Column, sample []body, names []string, what string) ([]string, error) {
	out := make([]string, 0, len(names))
	for _, n := range names {
		field, ok := resolveDatasetColumn(columns, sample, n)
		if !ok {
			return nil, fmt.Errorf("unknown %s field %q", what, n)
		}
		if !slices.Contains(out, field) {
			out = append(out, field)
		}
	}
	return out, nil
}

// rowKey is the canonical key of a row over fields.
func rowKey(row body, fields []string) string {
	parts := make([]string, len(fields))
	for i, f := range fields {
		parts[i] = canonicalKeyString(row[f])
	}
	return strings.Join(parts, "\x00")
}

// processComparePeriod adds, for each value field, the value of the same
// object (same partitionBy keys) in the previous period (mode "mom": the
// previous month, week, quarter, year or day, in the period's own format) or
// the same period a year earlier (mode "yoy"), and the change in percent:
//
//	<字段>_上期, <字段>_环比   (mom)
//	<字段>_同期, <字段>_同比   (yoy)
//
// change = (本期 - 基期) / |基期| * 100, empty when the base is missing or 0.
// The earlier period's rows must be in the input (filter to the current
// period after this step).
func processComparePeriod(rows []processedRow, columns []engine.Column, step mcpProcessStep) ([]processedRow, []engine.Column, body, error) {
	sample := sampleBodies(rows)
	period, ok := resolveDatasetColumn(columns, sample, step.Period)
	if !ok {
		return nil, nil, nil, fmt.Errorf("compare_period requires period (the field holding the period, e.g. 2026-11, 2026-W48, 2026Q3) — unknown field %q", step.Period)
	}
	mode := strings.ToLower(strings.TrimSpace(step.Mode))
	if mode != "mom" && mode != "yoy" {
		return nil, nil, nil, fmt.Errorf("compare_period mode must be mom (上期/环比) or yoy (同期/同比)")
	}
	keys, err := resolveFieldList(columns, sample, step.PartitionBy, "partitionBy")
	if err != nil {
		return nil, nil, nil, err
	}
	if len(step.Fields) == 0 || len(step.Fields) > mcpCompareMaxFields {
		return nil, nil, nil, fmt.Errorf("compare_period requires 1 to %d value fields", mcpCompareMaxFields)
	}
	values, err := resolveFieldList(columns, sample, step.Fields, "value")
	if err != nil {
		return nil, nil, nil, err
	}
	baseSuffix, changeSuffix := "_上期", "_环比"
	if mode == "yoy" {
		baseSuffix, changeSuffix = "_同期", "_同比"
	}
	existing := map[string]bool{}
	for _, c := range columns {
		existing[c.Field] = true
	}
	for _, v := range values {
		if existing[v+baseSuffix] || existing[v+changeSuffix] {
			return nil, nil, nil, fmt.Errorf("column %s%s or %s%s already exists", v, baseSuffix, v, changeSuffix)
		}
	}
	// Index rows by keys + period; a repeated key is ambiguous.
	index := map[string]int{}
	for i, r := range rows {
		k := rowKey(r.data, keys) + "\x01" + strings.TrimSpace(cellText(r.data[period]))
		if _, dup := index[k]; dup {
			return nil, nil, nil, fmt.Errorf("rows %d and %d share the same partitionBy keys and period %q; aggregate first or add the distinguishing field to partitionBy", index[k]+1, i+1, cellText(r.data[period]))
		}
		index[k] = i
	}
	out := make([]processedRow, len(rows))
	matched, unparsed := 0, 0
	for i, r := range rows {
		data := make(body, len(r.data)+2*len(values))
		for k, v := range r.data {
			data[k] = v
		}
		base := -1
		prev, ok := previousPeriod(cellText(r.data[period]), mode)
		if !ok {
			unparsed++
		} else if j, found := index[rowKey(r.data, keys)+"\x01"+prev]; found {
			base = j
			matched++
		}
		for _, v := range values {
			data[v+baseSuffix], data[v+changeSuffix] = nil, nil
			if base < 0 {
				continue
			}
			b := rows[base].data[v]
			data[v+baseSuffix] = b
			cur, okc := parseMCPRat(r.data[v])
			old, oko := parseMCPRat(b)
			if okc && oko && old.Sign() != 0 {
				ch := new(big.Rat).Sub(cur, old)
				ch.Quo(ch, new(big.Rat).Abs(old))
				data[v+changeSuffix] = formatRatValue(ch.Mul(ch, big.NewRat(100, 1)))
			}
		}
		out[i] = processedRow{data: data, src: r.src, joined: r.joined}
	}
	if unparsed == len(rows) && len(rows) > 0 {
		return nil, nil, nil, fmt.Errorf("period field %q: no value is a recognized period (YYYY, YYYY-MM, YYYYMM, YYYY年MM月, YYYY-Www, YYYYQn, YYYY-MM-DD)", period)
	}
	newCols := slices.Clone(columns)
	for _, v := range values {
		typ := "decimal"
		if i := slices.IndexFunc(columns, func(c engine.Column) bool { return c.Field == v }); i >= 0 {
			typ = columns[i].Type
		}
		newCols = append(newCols,
			engine.Column{Field: v + baseSuffix, Label: v + baseSuffix, Type: typ},
			engine.Column{Field: v + changeSuffix, Label: v + changeSuffix, Type: "decimal"})
	}
	return out, newCols, body{"period": period, "mode": mode, "partitionBy": keys, "fields": values, "matched": matched, "unparsedPeriods": unparsed}, nil
}

// Period formats recognized by previousPeriod.
var (
	periodYear    = regexp.MustCompile(`^(\d{4})$`)
	periodMonth   = regexp.MustCompile(`^(\d{4})([-/.]?)(\d{1,2})$`)
	periodMonthCN = regexp.MustCompile(`^(\d{4})年(\d{1,2})月$`)
	periodWeek    = regexp.MustCompile(`^(\d{4})(-?)[Ww](\d{1,2})$`)
	periodQuarter = regexp.MustCompile(`^(\d{4})(-?)[Qq]([1-4])$`)
	periodDay     = regexp.MustCompile(`^(\d{4})([-/])(\d{1,2})([-/])(\d{1,2})$`)
)

// previousPeriod returns the period before p (mom) or a year before (yoy),
// written in p's own format. ok is false when p is not a recognized period.
func previousPeriod(p, mode string) (string, bool) {
	p = strings.TrimSpace(p)
	yoy := mode == "yoy"
	pad := func(n, width int) string {
		s := strconv.Itoa(n)
		for len(s) < width {
			s = "0" + s
		}
		return s
	}
	if m := periodDay.FindStringSubmatch(p); m != nil {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[3])
		d, _ := strconv.Atoi(m[5])
		t := time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.UTC)
		if t.Month() != time.Month(mo) {
			return "", false
		}
		if yoy {
			t = time.Date(y-1, time.Month(mo), min(d, daysIn(y-1, mo)), 0, 0, 0, 0, time.UTC)
		} else {
			t = t.AddDate(0, 0, -1)
		}
		return pad(t.Year(), 4) + m[2] + pad(int(t.Month()), len(m[3])) + m[4] + pad(t.Day(), len(m[5])), true
	}
	if m := periodWeek.FindStringSubmatch(p); m != nil {
		y, _ := strconv.Atoi(m[1])
		w, _ := strconv.Atoi(m[3])
		if w < 1 || w > isoWeeks(y) {
			return "", false
		}
		switch {
		case yoy:
			y--
			w = min(w, isoWeeks(y))
		case w == 1:
			y--
			w = isoWeeks(y)
		default:
			w--
		}
		upper := strings.Contains(p, "W")
		letter := "w"
		if upper {
			letter = "W"
		}
		return pad(y, 4) + m[2] + letter + pad(w, len(m[3])), true
	}
	if m := periodQuarter.FindStringSubmatch(p); m != nil {
		y, _ := strconv.Atoi(m[1])
		q, _ := strconv.Atoi(m[3])
		switch {
		case yoy:
			y--
		case q == 1:
			y, q = y-1, 4
		default:
			q--
		}
		letter := "Q"
		if strings.Contains(p, "q") {
			letter = "q"
		}
		return pad(y, 4) + m[2] + letter + strconv.Itoa(q), true
	}
	if m := periodMonthCN.FindStringSubmatch(p); m != nil {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		if mo < 1 || mo > 12 {
			return "", false
		}
		y, mo = shiftMonth(y, mo, yoy)
		return pad(y, 4) + "年" + pad(mo, len(m[2])) + "月", true
	}
	if m := periodMonth.FindStringSubmatch(p); m != nil {
		// YYYYMM needs two month digits; YYYY-M allows one.
		if m[2] == "" && len(m[3]) != 2 {
			return "", false
		}
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[3])
		if mo < 1 || mo > 12 {
			return "", false
		}
		y, mo = shiftMonth(y, mo, yoy)
		return pad(y, 4) + m[2] + pad(mo, len(m[3])), true
	}
	if m := periodYear.FindStringSubmatch(p); m != nil {
		y, _ := strconv.Atoi(m[1])
		return pad(y-1, 4), true
	}
	return "", false
}

// shiftMonth returns the previous month, or the same month a year earlier.
func shiftMonth(y, m int, yoy bool) (int, int) {
	switch {
	case yoy:
		return y - 1, m
	case m == 1:
		return y - 1, 12
	default:
		return y, m - 1
	}
}

// daysIn is the number of days of a month.
func daysIn(y, m int) int {
	return time.Date(y, time.Month(m)+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// isoWeeks is the number of ISO weeks of a year (52 or 53).
func isoWeeks(y int) int {
	_, w := time.Date(y, 12, 28, 0, 0, 0, 0, time.UTC).ISOWeek()
	return w
}

// processPivot turns the distinct values of one field into columns: rows are
// grouped by groupBy, and each group gets one column per value of field,
// holding the metric (metrics[0]) over the group's rows with that value.
// Columns are named <prefix><value>, sorted by value (periods read in
// order; the result does not depend on input row order).
func processPivot(rows []processedRow, columns []engine.Column, step mcpProcessStep) ([]processedRow, []engine.Column, body, error) {
	sample := sampleBodies(rows)
	groupFields, err := resolveFieldList(columns, sample, step.GroupBy, "groupBy")
	if err != nil {
		return nil, nil, nil, err
	}
	pivotField, ok := resolveDatasetColumn(columns, sample, step.Field)
	if !ok {
		return nil, nil, nil, fmt.Errorf("pivot requires field (whose values become columns) — unknown field %q", step.Field)
	}
	if len(step.Metrics) != 1 {
		return nil, nil, nil, fmt.Errorf("pivot takes exactly one metric (the value of each new column)")
	}
	m := step.Metrics[0]
	op := strings.ToLower(strings.TrimSpace(m.Op))
	var valueField, denominator string
	var scale *big.Rat
	switch op {
	case "count":
	case "sum", "avg", "min", "max", "median":
		f, ok := resolveDatasetColumn(columns, sample, m.Field)
		if !ok {
			return nil, nil, nil, fmt.Errorf("unknown metric field %q", m.Field)
		}
		valueField = f
	case "ratio_of_sums":
		if valueField, denominator, scale, err = resolveRatioOfSums(columns, sample, m); err != nil {
			return nil, nil, nil, err
		}
	default:
		return nil, nil, nil, fmt.Errorf("unsupported pivot metric op %q (allowed: count, sum, avg, min, max, median, ratio_of_sums)", m.Op)
	}
	type bucket struct {
		keys   []any
		cells  map[string][]indexedRow
		src    []int
		joined map[string][]int
	}
	buckets := map[string]*bucket{}
	var order []*bucket
	var pivotValues []string
	seenValue := map[string]bool{}
	for i, r := range rows {
		k := rowKey(r.data, groupFields)
		b := buckets[k]
		if b == nil {
			keys := make([]any, len(groupFields))
			for j, f := range groupFields {
				keys[j] = r.data[f]
			}
			b = &bucket{keys: keys, cells: map[string][]indexedRow{}}
			buckets[k] = b
			order = append(order, b)
		}
		pv := strings.TrimSpace(cellText(r.data[pivotField]))
		if pv == "" {
			pv = "（空）"
		}
		if !seenValue[pv] {
			seenValue[pv] = true
			pivotValues = append(pivotValues, pv)
			if len(pivotValues) > mcpPivotMaxColumns {
				return nil, nil, nil, fmt.Errorf("pivot field %q has more than %d distinct values; filter first", pivotField, mcpPivotMaxColumns)
			}
		}
		b.cells[pv] = append(b.cells[pv], indexedRow{rowNum: i + 1, data: r.data})
		b.src = append(b.src, r.src...)
		b.joined = mergeJoined(b.joined, r.joined)
	}
	slices.SortStableFunc(pivotValues, func(a, b string) int { return compareMCPValues(a, b) })
	prefix := step.Prefix
	names := make([]string, len(pivotValues))
	taken := map[string]bool{}
	for _, f := range groupFields {
		taken[f] = true
	}
	for i, pv := range pivotValues {
		names[i] = prefix + pv
		if taken[names[i]] {
			return nil, nil, nil, fmt.Errorf("pivot column %q clashes with a groupBy field; set prefix", names[i])
		}
		taken[names[i]] = true
	}
	out := make([]processedRow, 0, len(order))
	for _, b := range order {
		data := body{}
		for j, f := range groupFields {
			data[f] = b.keys[j]
		}
		for i, pv := range pivotValues {
			cell := b.cells[pv]
			var v any
			switch {
			case len(cell) == 0:
				v = nil
			case op == "ratio_of_sums":
				v = ratioOfSums(cell, valueField, denominator, scale)
			default:
				if v, err = computeMCPMetric(cell, op, valueField); err != nil {
					return nil, nil, nil, err
				}
			}
			data[names[i]] = v
		}
		out = append(out, processedRow{data: data, src: uniqueSortedInts(b.src), joined: b.joined})
	}
	newCols := make([]engine.Column, 0, len(groupFields)+len(names))
	for _, f := range groupFields {
		col := engine.Column{Field: f, Label: f, Type: "string"}
		if i := slices.IndexFunc(columns, func(c engine.Column) bool { return c.Field == f }); i >= 0 {
			col = columns[i]
		}
		newCols = append(newCols, col)
	}
	typ := "decimal"
	if op == "count" {
		typ = "integer"
	}
	for _, n := range names {
		newCols = append(newCols, engine.Column{Field: n, Label: n, Type: typ})
	}
	metric := body{"op": op, "alias": prefix + "*"}
	if valueField != "" {
		metric["field"] = valueField
	}
	if denominator != "" {
		metric["denominator"] = denominator
	}
	return out, newCols, body{"groupBy": groupFields, "pivot": pivotField, "columns": names, "metrics": []body{metric}, "groups": len(out)}, nil
}

// resolveRatioOfSums resolves a ratio_of_sums metric: field is the
// numerator, denominator the denominator, scale (default 1; 100 for a
// percentage) multiplies the ratio.
func resolveRatioOfSums(columns []engine.Column, sample []body, m mcpDatasetMetric) (string, string, *big.Rat, error) {
	num, ok := resolveDatasetColumn(columns, sample, m.Field)
	if !ok {
		return "", "", nil, fmt.Errorf("ratio_of_sums: unknown numerator field %q", m.Field)
	}
	den, ok := resolveDatasetColumn(columns, sample, m.Denominator)
	if !ok {
		return "", "", nil, fmt.Errorf("ratio_of_sums requires denominator — unknown field %q", m.Denominator)
	}
	scale := big.NewRat(1, 1)
	if m.Scale != nil {
		s, ok := parseMCPRat(m.Scale)
		if !ok || s.Sign() == 0 {
			return "", "", nil, fmt.Errorf("ratio_of_sums scale must be a non-zero number")
		}
		scale = s
	}
	return num, den, scale, nil
}

// ratioOfSums is sum(num) / sum(den) * scale over rows (empty when the
// denominator sums to 0 or neither field has a value): the overall rate of
// a group, as opposed to the average of its rows' rates.
func ratioOfSums(rows []indexedRow, num, den string, scale *big.Rat) any {
	n, d := new(big.Rat), new(big.Rat)
	seenN, seenD := false, false
	for _, r := range rows {
		if v, ok := parseMCPRat(r.data[num]); ok {
			n.Add(n, v)
			seenN = true
		}
		if v, ok := parseMCPRat(r.data[den]); ok {
			d.Add(d, v)
			seenD = true
		}
	}
	if !seenN || !seenD || d.Sign() == 0 {
		return nil
	}
	r := new(big.Rat).Quo(n, d)
	return formatRatValue(r.Mul(r, scale))
}
