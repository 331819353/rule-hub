package platform

// Metamorphic testing of processed datasets. A processing pipeline has no
// oracle for "the right answer", but some relations between runs must hold
// whatever the data. Each processed dataset is re-run on transformed copies
// of its input and the outputs compared:
//
//	permutation   reversed and rotated input rows give the same output rows
//	              (as a multiset). Fails when the result depends on the
//	              original row order: top-N or ranks over tied sort keys,
//	              lag/cumsum over ties, limit without sort.
//	irrelevant    a copy of an input row changed to fail the first filter is
//	              added; the output must not change.
//	scaling       for linear pipelines (no numeric thresholds, derive,
//	              window, period comparison, join or sql) every numeric input
//	              is multiplied by 7; each output column must either scale by
//	              7 (sums, averages, extremes) or stay unchanged (counts,
//	              ratios, keys).
//
// Findings are returned with the process_dataset response and reported as
// verification warnings (METAMORPHIC_*).

import (
	"fmt"
	"math/big"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// Limits of metamorphic re-runs.
const (
	metamorphicMaxRows = 20000 // larger inputs are not re-run
	metamorphicScale   = 7
)

// metamorphicFinding is one violated relation.
type metamorphicFinding struct {
	Relation string `json:"relation"`
	Message  string `json:"message"`
}

// metamorphicCheck re-runs args on transformed copies of input and returns
// the relations the result p violates.
func metamorphicCheck(input conclusionDatasetInput, args mcpProcessDatasetArgs, resolve mcpProcessResolver, p *processedDataset) []metamorphicFinding {
	// 脚本算子由创建者自行测试，不为每次加工重复执行多遍。
	if len(input.Rows) < 2 || len(input.Rows) > metamorphicMaxRows || usesScript(args.Steps) {
		return nil
	}
	want := rowMultiset(p.Rows, p.Columns)
	var out []metamorphicFinding
	rerun := func(rows []body) (*processedDataset, error) {
		in := input
		in.Rows = rows
		// Lineage and joined lineage are per input row; re-runs compare
		// values only, so they are dropped rather than permuted.
		in.lineage, in.joinedLineage = nil, nil
		return executeMCPProcessWith(p.ID, in, args, resolve)
	}

	// Permutation.
	n := len(input.Rows)
	reversed := make([]body, n)
	rotated := make([]body, n)
	for i, r := range input.Rows {
		reversed[n-1-i] = r
		rotated[(i+n/2)%n] = r
	}
	for _, perm := range []struct {
		name string
		rows []body
	}{{"倒序", reversed}, {"轮换", rotated}} {
		q, err := rerun(perm.rows)
		if err != nil {
			out = append(out, metamorphicFinding{"permutation", fmt.Sprintf("输入行%s后加工报错（%v），而原顺序可以执行：结果依赖原始行序。", perm.name, err)})
			break
		}
		if diff := multisetDiff(want, rowMultiset(q.Rows, q.Columns)); diff > 0 {
			out = append(out, metamorphicFinding{"permutation", fmt.Sprintf("输入行%s后加工结果有 %d 行不同：结果依赖原始行序。常见原因是排序键有并列值时取前 N 名、计算名次或累计值；请在 orderBy 中加入能区分并列的字段（如编码）。", perm.name, diff)})
			break
		}
	}

	// Irrelevant row.
	if row, ok := irrelevantRow(input, args); ok {
		rows := append(slices.Clone(input.Rows), row)
		if q, err := rerun(rows); err == nil {
			if diff := multisetDiff(want, rowMultiset(q.Rows, q.Columns)); diff > 0 {
				out = append(out, metamorphicFinding{"irrelevant", fmt.Sprintf("加入一行不满足第 1 步筛选条件的数据后，结果有 %d 行变化：筛选之后的步骤读到了被筛掉的数据。", diff)})
			}
		}
	}

	// Scaling.
	if linearPipeline(args.Steps) {
		if f, ok := scalingFinding(input, p, rerun); ok {
			out = append(out, f)
		}
	}
	return out
}

// rowMultiset counts output rows by their canonical values (column order
// does not matter).
func rowMultiset(rows []body, columns []engine.Column) map[string]int {
	fields := make([]string, 0, len(columns))
	for _, c := range columns {
		fields = append(fields, c.Field)
	}
	if len(fields) == 0 && len(rows) > 0 {
		for k := range rows[0] {
			fields = append(fields, k)
		}
	}
	slices.Sort(fields)
	m := map[string]int{}
	for _, r := range rows {
		parts := make([]string, len(fields))
		for i, f := range fields {
			parts[i] = canonicalKeyString(r[f])
		}
		m[strings.Join(parts, "\x00")]++
	}
	return m
}

// multisetDiff counts rows present in one multiset and not the other.
func multisetDiff(a, b map[string]int) int {
	diff := 0
	for k, n := range a {
		if m := b[k]; m < n {
			diff += n - m
		}
	}
	for k, n := range b {
		if m := a[k]; m < n {
			diff += n - m
		}
	}
	return diff
}

// irrelevantRow builds a copy of the first input row that fails the first
// step's filter (an all-of field filter), so every later step must ignore it.
func irrelevantRow(input conclusionDatasetInput, args mcpProcessDatasetArgs) (body, bool) {
	if len(args.Steps) == 0 || len(input.Rows) == 0 {
		return nil, false
	}
	first := args.Steps[0]
	if strings.ToLower(strings.TrimSpace(first.Op)) != "filter" || strings.EqualFold(first.Match, "any") {
		return nil, false
	}
	numeric := map[string]bool{}
	for _, c := range input.Columns {
		numeric[c.Field] = c.Type == "integer" || c.Type == "decimal"
	}
	sample := []body{input.Rows[0]}
	for _, c := range first.Conditions {
		if strings.TrimSpace(c.Expr) != "" {
			continue
		}
		field, ok := resolveDatasetColumn(input.Columns, sample, c.Field)
		if !ok {
			continue
		}
		op, ok := normalizeFilterOp(c.Op)
		if !ok {
			continue
		}
		for _, v := range boundaryValues(engine.AssertionCondition{Field: field, Op: op, Value: c.Value}, numeric[field]) {
			if matchMCPFilter(v, op, c.Value) {
				continue
			}
			row := body{}
			for k, x := range input.Rows[0] {
				row[k] = x
			}
			row[field] = v
			return row, true
		}
	}
	return nil, false
}

// linearPipeline reports whether every step commutes with multiplying the
// numeric inputs by a positive constant.
func linearPipeline(steps []mcpProcessStep) bool {
	for _, s := range steps {
		switch strings.ToLower(strings.TrimSpace(s.Op)) {
		case "sort", "select", "limit", "aggregate", "pivot":
		case "filter":
			for _, c := range s.Conditions {
				if strings.TrimSpace(c.Expr) != "" {
					return false
				}
				switch op, _ := normalizeFilterOp(c.Op); op {
				case "gt", "gte", "lt", "lte":
					return false
				case "eq", "ne", "in", "not_in":
					if _, numeric := parseMCPRat(c.Value); numeric {
						return false
					}
				}
			}
		default:
			return false
		}
	}
	return true
}

// scaledClose reports whether b is a times k up to the storage rounding of
// processed values (formatRatValue keeps 6 decimals): a carries up to half a
// millionth of error, multiplied by k, and b its own half millionth. Without
// this an average like 3.5833 / 3 = 1.194433 (stored) would fail: times 7 is
// 8.361031, the scaled run stores 8.361033.
func scaledClose(a, k, b *big.Rat) bool {
	want := new(big.Rat).Mul(a, k)
	if ratClose(want, b) {
		return true
	}
	diff := new(big.Rat).Sub(want, b)
	diff.Abs(diff)
	limit := new(big.Rat).Add(k, big.NewRat(1, 1))
	limit.Mul(limit, big.NewRat(1, 2_000_000))
	return diff.Cmp(limit) <= 0
}

// scalingFinding re-runs with every numeric input times metamorphicScale and
// checks each output column scales by it or stays unchanged throughout.
func scalingFinding(input conclusionDatasetInput, p *processedDataset, rerun func([]body) (*processedDataset, error)) (metamorphicFinding, bool) {
	k := big.NewRat(metamorphicScale, 1)
	numeric := map[string]bool{}
	for _, c := range input.Columns {
		numeric[c.Field] = c.Type == "integer" || c.Type == "decimal"
	}
	rows := make([]body, len(input.Rows))
	for i, r := range input.Rows {
		row := body{}
		for f, v := range r {
			if rat, ok := parseMCPRat(v); ok && numeric[f] {
				row[f] = formatRatValue(new(big.Rat).Mul(rat, k))
			} else {
				row[f] = v
			}
		}
		rows[i] = row
	}
	q, err := rerun(rows)
	if err != nil || len(q.Rows) != len(p.Rows) {
		return metamorphicFinding{"scaling", "数值整体放大后加工结果的行数改变，而该加工不含数值阈值：请检查加工步骤。"}, err == nil
	}
	for _, c := range p.Columns {
		scaled, same := true, true
		for i := range p.Rows {
			a, okA := parseMCPRat(p.Rows[i][c.Field])
			b, okB := parseMCPRat(q.Rows[i][c.Field])
			if !okA || !okB {
				if canonicalKeyString(p.Rows[i][c.Field]) != canonicalKeyString(q.Rows[i][c.Field]) {
					scaled, same = false, false
				}
				continue
			}
			if !scaledClose(a, k, b) {
				scaled = false
			}
			if !ratClose(a, b) {
				same = false
			}
		}
		if !scaled && !same {
			return metamorphicFinding{"scaling", fmt.Sprintf("数值整体放大 %d 倍后，结果列「%s」既没有同比例放大也没有保持不变：该列的计算不是线性汇总，请检查。", metamorphicScale, c.Field)}, true
		}
	}
	return metamorphicFinding{}, false
}

// ruleCoverage is how much of the data a rule applies to its
// implementations actually used, on one dataset.
type ruleCoverage struct {
	Dataset string `json:"dataset"`
	// Basis is "assertions" (applicable rows are those the rule's
	// assertions select), "all" (no selection: every input row) or
	// "downgraded" (an sql implementation; rows cannot be traced).
	Basis          string `json:"basis"`
	ApplicableRows int    `json:"applicableRows"`
	CoveredRows    int    `json:"coveredRows"`
}

// coverageSummary rolls rule coverage up for the report.
type coverageSummary struct {
	Rules          int `json:"rules"`
	Implemented    int `json:"implemented"`
	Waived         int `json:"waived"`
	Unimplemented  int `json:"unimplemented"`
	WithAssertions int `json:"withAssertions"`
	Assertions     int `json:"assertions"`
	Passed         int `json:"passed"`
	Statements     int `json:"statements"`
	StatementsOK   int `json:"statementsPassed"`
	ApplicableRows int `json:"applicableRows"`
	CoveredRows    int `json:"coveredRows"`
}

// computeRuleCoverage measures, for one rule on one dataset, the source rows
// the rule applies to and how many of them its implementations used.
func computeRuleCoverage(card logicCardRef, in conclusionDatasetInput, impls []*processedDataset) ruleCoverage {
	cov := ruleCoverage{Dataset: in.ID, Basis: "all"}
	if slices.ContainsFunc(impls, func(p *processedDataset) bool { return p.sqlDowngraded() }) {
		cov.Basis = "downgraded"
	}
	applicable := make([]bool, len(in.Rows))
	for i := range applicable {
		applicable[i] = true
	}
	if clauses, _ := readingClauses(onDataset(card.Assertions, in.ID)); len(clauses) > 0 {
		if sel, err := clauseSelector(in, clauses); err == nil {
			if cov.Basis == "all" {
				cov.Basis = "assertions"
			}
			for i, r := range in.Rows {
				applicable[i] = sel(r)
			}
		}
	}
	used := map[int]bool{}
	for _, p := range impls {
		for _, l := range p.Lineage {
			for _, r := range l {
				used[r] = true
			}
		}
	}
	for i, ok := range applicable {
		if !ok {
			continue
		}
		cov.ApplicableRows++
		if used[i+1] {
			cov.CoveredRows++
		}
	}
	return cov
}

// summarizeCoverage fills the report's coverage summary from its rules.
func summarizeCoverage(report *verificationReport) {
	s := &coverageSummary{Rules: len(report.Rules)}
	for _, rv := range report.Rules {
		switch {
		case len(rv.Implementations) > 0:
			s.Implemented++
		case len(rv.Waivers) > 0:
			s.Waived++
		default:
			s.Unimplemented++
		}
		if len(rv.Assertions) > 0 {
			s.WithAssertions++
		}
		for _, a := range rv.Assertions {
			s.Assertions++
			if a.Status == assertionPassed {
				s.Passed++
			}
		}
		for _, a := range rv.Statements {
			s.Statements++
			if a.Status == assertionPassed {
				s.StatementsOK++
			}
		}
		for _, c := range rv.Coverage {
			if c.Basis == "downgraded" {
				continue
			}
			s.ApplicableRows += c.ApplicableRows
			s.CoveredRows += c.CoveredRows
		}
	}
	report.Coverage = s
}
