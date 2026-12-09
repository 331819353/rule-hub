package platform

// The "sql" processing step: an escape hatch for processing the declarative
// operators cannot express. One read-only SELECT runs in an in-memory DuckDB
// database holding only the step's input rows (table "input") and the
// datasets the step names in tables (each as a table named by its id).
//
// Trust downgrade: SQL output rows cannot be traced back to individual
// source rows, so every output row's lineage is the whole input (the rows
// it may have been computed from). Consequences, applied elsewhere:
//
//   - verification skips the lineage-based assertions (rows_match,
//     rows_exclude, covers) on the dataset and counts it as downgraded,
//     which marks the conclusion unverified (unverifiedReasons);
//   - the independent recompute selects the figures found in SQL results
//     before all others;
//   - total assertions still run: they only need the result column and the
//     input rows.

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"time"

	"github.com/marcboeker/go-duckdb/v2"

	"rulehub/internal/engine"
)

// Limits of one sql step.
const (
	mcpSQLMaxRows    = 20000            // output rows
	mcpSQLMaxQuery   = 8000             // query bytes
	mcpSQLMaxTables  = 5                // extra tables
	mcpSQLTimeout    = 20 * time.Second // query time
	mcpSQLMaxThreads = 2
)

// sqlForbidden matches statements and functions that reach outside the
// in-memory database or change its configuration. External access is also
// disabled in DuckDB itself; this check gives a clear error first.
var sqlForbidden = regexp.MustCompile(`(?i)\b(attach|detach|copy|export|import|install|load|pragma|set|reset|call|create|insert|update|delete|drop|alter|vacuum|checkpoint|read_csv\w*|read_parquet|read_json\w*|read_text|read_blob|parquet_scan|csv_scan|glob|getenv)\b`)

// sqlTableName is the shape of a table name a step may expose.
var sqlTableName = regexp.MustCompile(`^[dp][0-9]+$`)

// processSQL runs the step's query and returns its rows, each with the whole
// input's lineage (and joined lineage) since rows cannot be traced further.
func processSQL(ctx context.Context, rows []processedRow, columns []engine.Column, step mcpProcessStep, resolve mcpProcessResolver, source string, joinedNames map[string]string) ([]processedRow, []engine.Column, body, error) {
	query := strings.TrimSpace(step.SQL)
	query = strings.TrimSuffix(query, ";")
	if query == "" {
		return nil, nil, nil, fmt.Errorf("sql requires sql (one SELECT over table input)")
	}
	if len(query) > mcpSQLMaxQuery {
		return nil, nil, nil, fmt.Errorf("sql is limited to %d bytes", mcpSQLMaxQuery)
	}
	head := strings.ToLower(strings.Fields(query)[0])
	if head != "select" && head != "with" {
		return nil, nil, nil, fmt.Errorf("sql must be a single SELECT (or WITH … SELECT) statement")
	}
	if strings.Contains(query, ";") {
		return nil, nil, nil, fmt.Errorf("sql must be a single statement")
	}
	if m := sqlForbidden.FindString(stripSQLLiterals(query)); m != "" {
		return nil, nil, nil, fmt.Errorf("sql may not use %q: only read-only queries over the given tables are allowed", m)
	}
	if len(step.Tables) > mcpSQLMaxTables {
		return nil, nil, nil, fmt.Errorf("tables supports at most %d datasets", mcpSQLMaxTables)
	}

	connector, err := duckdb.NewConnector("", nil)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("sql engine: %w", err)
	}
	defer connector.Close()
	db := sql.OpenDB(connector)
	defer db.Close()
	// One connection: settings and tables live on it.
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(ctx, mcpSQLTimeout)
	defer cancel()
	for _, stmt := range []string{
		fmt.Sprintf("SET threads=%d", mcpSQLMaxThreads),
		"SET memory_limit='512MB'",
		"SET enable_external_access=false",
		"SET autoinstall_known_extensions=false",
		"SET autoload_known_extensions=false",
		"SET lock_configuration=true",
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return nil, nil, nil, fmt.Errorf("sql engine setup: %w", err)
		}
	}

	// Load the input and the named tables; collect every row's lineage.
	var allSrc []int
	var allJoined map[string][]int
	bodies := make([]body, len(rows))
	for i, r := range rows {
		bodies[i] = r.data
		allSrc = append(allSrc, r.src...)
		allJoined = mergeJoined(allJoined, r.joined)
	}
	if err := loadSQLTable(ctx, db, "input", columns, bodies); err != nil {
		return nil, nil, nil, err
	}
	var tables []string
	for _, t := range step.Tables {
		t = strings.TrimSpace(t)
		if !sqlTableName.MatchString(t) {
			return nil, nil, nil, fmt.Errorf("tables: %q is not a dataset id (d1…, p1…)", t)
		}
		if resolve == nil {
			return nil, nil, nil, fmt.Errorf("tables: other datasets are not available here")
		}
		other, ok := resolve(t)
		if !ok {
			return nil, nil, nil, fmt.Errorf("tables: unknown dataset %q", t)
		}
		if err := loadSQLTable(ctx, db, t, other.Columns, other.Rows); err != nil {
			return nil, nil, nil, err
		}
		tables = append(tables, t)
		// Rows of another source dataset count as joined lineage.
		otherSource, otherName := other.ID, other.Name
		if other.lineageSource != "" {
			otherSource, otherName = other.lineageSource, other.lineageSourceName
		}
		var otherRows []int
		for i := range other.Rows {
			if other.lineage != nil {
				otherRows = append(otherRows, other.lineage[i]...)
			} else {
				otherRows = append(otherRows, i+1)
			}
		}
		if otherSource == source {
			allSrc = append(allSrc, otherRows...)
		} else {
			allJoined = mergeJoined(allJoined, map[string][]int{otherSource: uniqueSortedInts(otherRows)})
			joinedNames[otherSource] = otherName
		}
	}

	res, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("sql: %w", err)
	}
	defer res.Close()
	names, err := res.Columns()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("sql: %w", err)
	}
	types, _ := res.ColumnTypes()
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] {
			return nil, nil, nil, fmt.Errorf("sql result has two columns named %q; alias them", n)
		}
		seen[n] = true
	}
	src := uniqueSortedInts(allSrc)
	var out []processedRow
	for res.Next() {
		if len(out) >= mcpSQLMaxRows {
			return nil, nil, nil, fmt.Errorf("sql result exceeds %d rows; aggregate or filter in the query", mcpSQLMaxRows)
		}
		vals := make([]any, len(names))
		ptrs := make([]any, len(names))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := res.Scan(ptrs...); err != nil {
			return nil, nil, nil, fmt.Errorf("sql: %w", err)
		}
		data := make(body, len(names))
		for i, n := range names {
			data[n] = fromSQLValue(vals[i])
		}
		out = append(out, processedRow{data: data, src: src, joined: allJoined})
	}
	if err := res.Err(); err != nil {
		return nil, nil, nil, fmt.Errorf("sql: %w", err)
	}
	newCols := make([]engine.Column, len(names))
	for i, n := range names {
		typ := "string"
		if i < len(types) {
			typ = sqlColumnType(types[i].DatabaseTypeName())
		}
		newCols[i] = engine.Column{Field: n, Label: n, Type: typ}
	}
	detail := body{"sql": clipBytes(query, 2000), "rows": len(out), "trust": "downgraded",
		"lineage": "SQL 结果无法逐行追溯，每行血缘为全部输入行"}
	if len(tables) > 0 {
		detail["tables"] = tables
	}
	return out, newCols, detail, nil
}

// stripSQLLiterals blanks quoted strings and identifiers so the forbidden
// keyword check does not trip over values such as '导入'.
func stripSQLLiterals(q string) string {
	var b strings.Builder
	var quote rune
	for _, r := range q {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
			b.WriteRune(' ')
		case r == '\'' || r == '"':
			quote = r
			b.WriteRune(' ')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// loadSQLTable creates a table from rows: integer and decimal columns as
// DECIMAL(38,10) (exact, like the other operators), timestamps and dates as
// VARCHAR (cast in the query when needed), everything else as VARCHAR.
func loadSQLTable(ctx context.Context, db *sql.DB, name string, columns []engine.Column, rows []body) error {
	cols := columns
	if len(cols) == 0 && len(rows) > 0 {
		for k := range rows[0] {
			cols = append(cols, engine.Column{Field: k, Type: "string"})
		}
	}
	if len(cols) == 0 {
		_, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE %s (_empty VARCHAR)`, quoteSQLIdent(name)))
		return err
	}
	numeric := make([]bool, len(cols))
	defs := make([]string, len(cols))
	for i, c := range cols {
		typ := "VARCHAR"
		if c.Type == "integer" || c.Type == "decimal" || c.Type == "number" {
			typ, numeric[i] = "DECIMAL(38,10)", true
		}
		defs[i] = quoteSQLIdent(c.Field) + " " + typ
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf("CREATE TABLE %s (%s)", quoteSQLIdent(name), strings.Join(defs, ", "))); err != nil {
		return fmt.Errorf("sql load %s: %w", name, err)
	}
	if len(rows) == 0 {
		return nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?, ", len(cols)), ", ")
	stmt, err := db.PrepareContext(ctx, fmt.Sprintf("INSERT INTO %s VALUES (%s)", quoteSQLIdent(name), marks))
	if err != nil {
		return fmt.Errorf("sql load %s: %w", name, err)
	}
	defer stmt.Close()
	args := make([]any, len(cols))
	for _, r := range rows {
		for i, c := range cols {
			v := r[c.Field]
			switch {
			case isMCPNull(v):
				args[i] = nil
			case numeric[i]:
				if rat, ok := parseMCPRat(v); ok {
					args[i] = rat.FloatString(10)
				} else {
					args[i] = nil
				}
			default:
				args[i] = cellText(v)
			}
		}
		if _, err := stmt.ExecContext(ctx, args...); err != nil {
			return fmt.Errorf("sql load %s: %w", name, err)
		}
	}
	return nil
}

// fromSQLValue converts a DuckDB result value to the processing value types:
// exact decimals as decimal strings, integers as int64, floats rounded to 10
// places, times as text.
func fromSQLValue(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case duckdb.Decimal:
		if x.Value == nil {
			return nil
		}
		r := new(big.Rat).SetFrac(x.Value, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(x.Scale)), nil))
		return formatRatValue(r)
	case *big.Int:
		return formatRatValue(new(big.Rat).SetInt(x))
	case float64:
		r, ok := new(big.Rat).SetString(fmt.Sprintf("%.10f", x))
		if !ok {
			return nil
		}
		return formatRatValue(r)
	case float32:
		return fromSQLValue(float64(x))
	case int8, int16, int32, int64, uint8, uint16, uint32, uint64, int, uint:
		return fmt.Sprint(x)
	case bool:
		if x {
			return "1"
		}
		return "0"
	case time.Time:
		if x.Hour() == 0 && x.Minute() == 0 && x.Second() == 0 && x.Nanosecond() == 0 {
			return x.Format("2006-01-02")
		}
		return x.Format("2006-01-02 15:04:05")
	case []byte:
		return string(x)
	case string:
		return x
	case driver.Valuer:
		inner, err := x.Value()
		if err != nil {
			return nil
		}
		return fromSQLValue(inner)
	default:
		return fmt.Sprint(x)
	}
}

// sqlColumnType maps a DuckDB type name to a processing column type.
func sqlColumnType(t string) string {
	t = strings.ToUpper(t)
	switch {
	case strings.HasPrefix(t, "DECIMAL"), t == "DOUBLE", t == "FLOAT", t == "REAL", t == "HUGEINT":
		return "decimal"
	case strings.Contains(t, "INT"):
		return "integer"
	case strings.HasPrefix(t, "TIMESTAMP"):
		return "timestamp"
	case t == "DATE":
		return "date"
	default:
		return "string"
	}
}

// trust is "downgraded" for a dataset built by a sql step, else empty.
func (p *processedDataset) trust() string {
	if p.sqlDowngraded() {
		return "downgraded"
	}
	return ""
}

// sqlDowngraded reports whether a processed dataset was built (at least
// partly) by a sql step and therefore carries no row-level lineage.
func (p *processedDataset) sqlDowngraded() bool {
	for _, s := range p.Steps {
		if s.Op == "sql" {
			return true
		}
	}
	return false
}
