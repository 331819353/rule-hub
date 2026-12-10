package platform

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver: no CGO, matches the static build
)

// The recompute SQL engine is the independent calculation path of the
// recompute agent (see recompute.go). It loads the authorized datasets (d1…,
// never the main agent's processed datasets) into an in-memory SQLite
// database, one table per dataset, and runs read-only queries against it.
// SQLite is a different engine from process_dataset / query_dataset, so a bug
// in either path shows up as a disagreement instead of being repeated.
const (
	recomputeSQLMaxRows      = 200              // rows a run_sql result returns to the agent
	recomputeSQLMaxBytes     = 8 << 10          // longest accepted SQL text
	recomputeSQLQueryTimeout = 10 * time.Second // per query; SQLite is interrupted on expiry
)

// recomputeSQLReadPattern accepts statements that start with SELECT or WITH.
var recomputeSQLReadPattern = regexp.MustCompile(`(?is)^\s*(select|with)\b`)

// recomputeSQLTablePattern finds dataset table references (d1, "d2", [d3]).
var recomputeSQLTablePattern = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_])["\x60\[]?(d\d+)["\x60\]]?(?:[^A-Za-z0-9_]|$)`)

// recomputeDB is one recompute run's private SQLite database.
type recomputeDB struct {
	db *sql.DB
	// tables describes each loaded dataset table for the agent's context.
	tables []recomputeTable
}

// recomputeTable describes one dataset table: its SQL name (the dataset id),
// business name, row count and columns with the SQL type they were stored as.
type recomputeTable struct {
	Table    string            `json:"table"`
	Name     string            `json:"name"`
	RowCount int               `json:"rowCount"`
	Partial  bool              `json:"partial,omitempty"`
	Columns  []recomputeColumn `json:"columns"`
}

// recomputeColumn is one column of a dataset table: the SQL column name (the
// field), its business label and the storage type (NUMERIC or TEXT).
type recomputeColumn struct {
	Column string `json:"column"`
	Label  string `json:"label,omitempty"`
	Type   string `json:"type"`
}

// recomputeSQLResult is the outcome of one read-only query.
type recomputeSQLResult struct {
	Columns   []string `json:"columns"`
	Rows      [][]any  `json:"rows"`
	RowCount  int      `json:"rowCount"`
	Truncated bool     `json:"truncated,omitempty"`
}

// openRecomputeDB creates an in-memory SQLite database and loads every
// authorized dataset as table d1, d2… . A single connection keeps the memory
// database alive for the run; after loading, the connection is switched to
// query_only so agent SQL cannot change the data.
func openRecomputeDB(ctx context.Context, inputs []conclusionDatasetInput) (*recomputeDB, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	// One connection: every ":memory:" connection would otherwise be a
	// separate, empty database.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	out := &recomputeDB{db: db}
	for _, in := range inputs {
		table, err := loadRecomputeTable(ctx, db, in)
		if err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("load %s: %w", in.ID, err)
		}
		out.tables = append(out.tables, table)
	}
	if _, err := db.ExecContext(ctx, "PRAGMA query_only = 1"); err != nil {
		_ = db.Close()
		return nil, err
	}
	return out, nil
}

// close releases the database.
func (r *recomputeDB) close() {
	if r != nil && r.db != nil {
		_ = r.db.Close()
	}
}

// recomputeColumnsOf returns the dataset's columns, or — when the dataset
// carries no column metadata — its row keys in sorted order.
func recomputeColumnsOf(in conclusionDatasetInput) [][2]string {
	if len(in.Columns) > 0 {
		out := make([][2]string, 0, len(in.Columns))
		seen := map[string]bool{}
		for _, c := range in.Columns {
			if c.Field == "" || seen[c.Field] {
				continue
			}
			seen[c.Field] = true
			out = append(out, [2]string{c.Field, c.Label})
		}
		return out
	}
	keys := map[string]bool{}
	for _, row := range in.Rows {
		for k := range row {
			if !strings.HasPrefix(k, "_") {
				keys[k] = true
			}
		}
	}
	names := make([]string, 0, len(keys))
	for k := range keys {
		names = append(names, k)
	}
	slices.Sort(names)
	out := make([][2]string, 0, len(names))
	for _, k := range names {
		out = append(out, [2]string{k, ""})
	}
	return out
}

// recomputeNumericColumn decides whether a column is stored as NUMERIC: every
// non-empty value must parse as a number, and none may look like a code with
// leading zeros ("0012"), which a numeric column would silently rewrite.
func recomputeNumericColumn(rows []body, field string) bool {
	seen := false
	for _, row := range rows {
		v := row[field]
		if v == nil {
			continue
		}
		if s, ok := v.(string); ok {
			s = strings.TrimSpace(strings.ReplaceAll(s, ",", ""))
			if s == "" {
				continue
			}
			if len(s) > 1 && s[0] == '0' && s[1] != '.' {
				return false
			}
			if strings.HasPrefix(s, "-0") && len(s) > 2 && s[2] != '.' {
				return false
			}
		}
		if _, ok := parseMCPRat(v); !ok {
			return false
		}
		seen = true
	}
	return seen
}

// recomputeSQLValue converts a dataset cell to the value stored in SQLite:
// numbers in NUMERIC columns become int64 (when integral and in range) or
// float64, everything else its text; empty values become NULL.
func recomputeSQLValue(v any, numeric bool) any {
	if v == nil {
		return nil
	}
	if numeric {
		r, ok := parseMCPRat(v)
		if !ok {
			return nil
		}
		// Always a float, so arithmetic is never integer arithmetic.
		f, _ := r.Float64()
		return f
	}
	switch x := v.(type) {
	case string:
		if strings.TrimSpace(x) == "" {
			return nil
		}
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	default:
		return fmt.Sprint(transportScalar(v))
	}
}

// quoteSQLIdent quotes an identifier for SQLite.
func quoteSQLIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// loadRecomputeTable creates one dataset's table and inserts its rows in a
// single transaction. A hidden _row column keeps the 1-based row number so
// the agent can cite rows like query_dataset does.
func loadRecomputeTable(ctx context.Context, db *sql.DB, in conclusionDatasetInput) (recomputeTable, error) {
	cols := recomputeColumnsOf(in)
	table := recomputeTable{Table: in.ID, Name: in.Name, RowCount: len(in.Rows), Partial: in.Partial}
	defs := []string{`"_row" INTEGER`}
	numeric := make([]bool, len(cols))
	for i, c := range cols {
		numeric[i] = recomputeNumericColumn(in.Rows, c[0])
		typ := "TEXT"
		if numeric[i] {
			// REAL, not NUMERIC: with NUMERIC affinity SQLite stores whole
			// numbers as integers and 60 / 24 is 2 (integer division), so
			// every ratio of integer-valued columns (运费/重量 where both
			// happen to be whole, 准时单量/发运单量) would come out wrong.
			typ = "REAL"
		}
		table.Columns = append(table.Columns, recomputeColumn{Column: c[0], Label: c[1], Type: typ})
		defs = append(defs, quoteSQLIdent(c[0])+" "+typ)
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE "+quoteSQLIdent(in.ID)+" ("+strings.Join(defs, ", ")+")"); err != nil {
		return table, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return table, err
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(cols)+1), ", ")
	stmt, err := tx.PrepareContext(ctx, "INSERT INTO "+quoteSQLIdent(in.ID)+" VALUES ("+placeholders+")")
	if err != nil {
		_ = tx.Rollback()
		return table, err
	}
	args := make([]any, len(cols)+1)
	for i, row := range in.Rows {
		args[0] = i + 1
		for j, c := range cols {
			args[j+1] = recomputeSQLValue(row[c[0]], numeric[j])
		}
		if _, err := stmt.ExecContext(ctx, args...); err != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
			return table, err
		}
	}
	_ = stmt.Close()
	return table, tx.Commit()
}

// validateRecomputeSQL accepts one read-only statement (SELECT or WITH) that
// reads at least one dataset table. Reading a table is required so a value
// cannot be produced by a bare literal (SELECT 1.6).
func (r *recomputeDB) validateRecomputeSQL(query string) (string, error) {
	q := strings.TrimSpace(query)
	q = strings.TrimSpace(strings.TrimSuffix(q, ";"))
	switch {
	case q == "":
		return "", errors.New("SQL 为空")
	case len(q) > recomputeSQLMaxBytes:
		return "", fmt.Errorf("SQL 超过 %d 字节", recomputeSQLMaxBytes)
	case !recomputeSQLReadPattern.MatchString(q):
		return "", errors.New("只允许 SELECT 或 WITH 开头的只读查询")
	case strings.Contains(q, ";"):
		return "", errors.New("一次只能执行一条 SQL 语句")
	}
	known := map[string]bool{}
	for _, t := range r.tables {
		known[strings.ToLower(t.Table)] = true
	}
	reads := false
	for _, m := range recomputeSQLTablePattern.FindAllStringSubmatch(q, -1) {
		if known[strings.ToLower(m[1])] {
			reads = true
			break
		}
	}
	if !reads {
		return "", errors.New("SQL 必须读取至少一个数据集表（d1、d2…），不能只返回常量")
	}
	if recomputeConstantSelect(q) {
		return "", errors.New("SQL 的结果列只有常量，没有从数据计算；若该数字是规则或设计思路中写明的阈值，请在 submit_recomputation 中用 threshold 标记")
	}
	return q, nil
}

// recomputeConstantPattern matches a select list made only of numeric
// literals and arithmetic (after aliases are removed).
var recomputeConstantPattern = regexp.MustCompile(`^[\s\d.,+\-*/()]*\d[\s\d.,+\-*/()]*$`)

// recomputeAliasPattern removes "AS alias" from a select list.
var recomputeAliasPattern = regexp.MustCompile(`(?i)\bas\s+("[^"]*"|\x60[^\x60]*\x60|\[[^\]]*\]|[\p{L}_][\p{L}\p{N}_]*)`)

// recomputeConstantSelect reports whether the query's outermost (last
// top-level) SELECT returns only constants, e.g. SELECT 80 AS v FROM d3:
// such a query reads a table without deriving anything from it.
func recomputeConstantSelect(q string) bool {
	lower := strings.ToLower(q)
	depth, quote := 0, rune(0)
	selectAt, fromAt := -1, -1
	isWord := func(i int, w string) bool {
		if !strings.HasPrefix(lower[i:], w) {
			return false
		}
		before := i == 0 || !isSQLIdentByte(lower[i-1])
		after := i+len(w) >= len(lower) || !isSQLIdentByte(lower[i+len(w)])
		return before && after
	}
	for i, r := range lower {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '\'' || r == '"' || r == '\x60':
			quote = r
		case r == '(':
			depth++
		case r == ')':
			depth--
		case depth == 0 && isWord(i, "select"):
			selectAt, fromAt = i+len("select"), -1
		case depth == 0 && selectAt >= 0 && fromAt < 0 && isWord(i, "from"):
			fromAt = i
		}
	}
	if selectAt < 0 {
		return false
	}
	end := len(q)
	if fromAt >= 0 {
		end = fromAt
	}
	list := recomputeAliasPattern.ReplaceAllString(q[selectAt:end], "")
	list = strings.TrimSpace(list)
	for _, kw := range []string{"distinct", "all"} {
		if strings.HasPrefix(strings.ToLower(list), kw+" ") {
			list = strings.TrimSpace(list[len(kw):])
		}
	}
	return recomputeConstantPattern.MatchString(list)
}

// isSQLIdentByte reports whether b can be part of an SQL keyword or name.
func isSQLIdentByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= 0x80
}

// query runs one validated read-only statement and returns at most maxRows
// rows (all rows are counted). Values come back as int64, float64, string or
// nil.
func (r *recomputeDB) query(ctx context.Context, query string, maxRows int) (*recomputeSQLResult, error) {
	q, err := r.validateRecomputeSQL(query)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, recomputeSQLQueryTimeout)
	defer cancel()
	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	res := &recomputeSQLResult{Columns: cols, Rows: [][]any{}}
	for rows.Next() {
		res.RowCount++
		if len(res.Rows) >= maxRows {
			res.Truncated = true
			// Keep counting up to a bound so a huge result does not run long.
			if res.RowCount > 100000 {
				break
			}
			continue
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				vals[i] = string(b)
			}
		}
		res.Rows = append(res.Rows, vals)
	}
	if err := rows.Err(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("查询超过 %s 未完成", recomputeSQLQueryTimeout)
		}
		return nil, err
	}
	return res, nil
}

// scalar runs a statement that must return exactly one row and reads one
// numeric value from it: the named column, or the only column. This is how a
// recomputed figure is obtained — the platform runs the agent's SQL itself, so
// the figure is never typed by the model.
func (r *recomputeDB) scalar(ctx context.Context, query, column string) (*big.Rat, error) {
	res, err := r.query(ctx, query, 2)
	if err != nil {
		return nil, err
	}
	if res.RowCount != 1 {
		return nil, fmt.Errorf("SQL 必须恰好返回 1 行，实际返回 %d 行", res.RowCount)
	}
	idx := -1
	switch {
	case strings.TrimSpace(column) != "":
		idx = slices.Index(res.Columns, strings.TrimSpace(column))
		if idx < 0 {
			return nil, fmt.Errorf("结果中没有列「%s」（可用列：%s）", column, strings.Join(res.Columns, "、"))
		}
	case len(res.Columns) == 1:
		idx = 0
	default:
		return nil, fmt.Errorf("结果有 %d 列，请用 column 指明取哪一列", len(res.Columns))
	}
	v := res.Rows[0][idx]
	if v == nil {
		return nil, errors.New("结果为空值（NULL）")
	}
	switch x := v.(type) {
	case int64:
		return big.NewRat(x, 1), nil
	case float64:
		rat, ok := new(big.Rat).SetString(strconv.FormatFloat(x, 'g', -1, 64))
		if !ok {
			return nil, fmt.Errorf("结果不是有限数值：%v", x)
		}
		return rat, nil
	default:
		rat, ok := parseMCPRat(v)
		if !ok {
			return nil, fmt.Errorf("结果不是数值：%v", v)
		}
		return rat, nil
	}
}
