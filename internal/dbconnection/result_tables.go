package dbconnection

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"rulehub/internal/engine"
)

const MaxLocalResultRows = 10000

var (
	ErrResultTableNotFound  = errors.New("result table unavailable")
	ErrResultTableKey       = errors.New("result table has no supported unique key")
	ErrResultTableChanged   = errors.New("result table definition changed")
	ErrResultTableScanLimit = errors.New("result table exceeds the local scan limit")
)

type Relation struct {
	Schema string `json:"schema"`
	Table  string `json:"table"`
}

type ResultColumn struct {
	Name string `json:"columnName"`
	Type string `json:"type"`
	// Nullable records what the source declares. It never restricts a read:
	// registered fields are never required, so nulls are always accepted.
	Nullable bool `json:"nullable"`

	nativeType string
}

type ResultTable struct {
	Relation
	OID          uint32         `json:"oid"`
	Identity     string         `json:"identity,omitempty"`
	Columns      []ResultColumn `json:"columns"`
	SortKey      []string       `json:"sortKeyColumnNames"`
	NonUniqueKey bool           `json:"nonUniqueKey,omitempty"`
	// Query 非空时数据来自一条查询语句，Relation 留空。
	Query   *SQLQuery `json:"query,omitempty"`
	relkind string
}

func fallbackSortKey(columns []ResultColumn) []string {
	limit := min(len(columns), 8)
	key := make([]string, 0, limit)
	for i := 0; i < limit; i++ {
		key = append(key, columns[i].Name)
	}
	return key
}

// ResultTarget holds the normalized connection used to read registered tables.
type ResultTarget struct {
	config Config
}

func NewResultTarget(cfg Config) (ResultTarget, error) {
	cfg, err := Normalize(cfg)
	if err != nil {
		return ResultTarget{}, err
	}
	if !BusinessConnector(cfg.ConnectorType) {
		return ResultTarget{}, ErrUnsupported
	}
	return ResultTarget{config: cfg}, nil
}

func withPostgresResult(ctx context.Context, cfg Config, password string, run func(pgx.Tx) error) error {
	if cfg.ConnectorType != "postgresql" {
		return ErrUnsupported
	}
	pg, err := postgresConfig(cfg, password)
	if err != nil {
		return ErrConnectionFailed
	}
	conn, err := pgx.ConnectConfig(ctx, pg)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrConnectionFailed
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	return run(tx)
}

const eligibleRelation = `c.relkind IN ('r','p','v','m') AND NOT starts_with(n.nspname, 'pg_') AND n.nspname <> 'information_schema'
	AND has_schema_privilege(n.oid, 'USAGE') AND has_table_privilege(c.oid, 'SELECT')`

func (target ResultTarget) Catalog(ctx context.Context, password, search string) ([]Relation, error) {
	cfg := target.config
	if mysqlProtocol(cfg.ConnectorType) {
		return catalogMySQLResults(ctx, cfg, password, search)
	}
	if cfg.ConnectorType == "oracle" {
		return catalogOracleResults(ctx, cfg, password, search)
	}
	result := []Relation{}
	err := withPostgresResult(ctx, cfg, password, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT n.nspname, c.relname FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
			WHERE `+eligibleRelation+` AND ($1='' OR strpos(lower(n.nspname||'.'||c.relname),lower($1))>0)
			ORDER BY n.nspname,c.relname LIMIT 200`, search)
		if err != nil {
			return err
		}
		defer rows.Close()
		result, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Relation])
		return err
	})
	return result, err
}

func (target ResultTarget) Describe(ctx context.Context, password string, relation Relation) (ResultTable, error) {
	cfg := target.config
	if mysqlProtocol(cfg.ConnectorType) {
		return describeMySQLResult(ctx, cfg, password, relation)
	}
	if cfg.ConnectorType == "oracle" {
		var result ResultTable
		err := withOracleResult(ctx, cfg, password, func(query oracleQuery) error {
			var err error
			result, err = describeOracleResult(query, relation)
			return err
		})
		return result, err
	}
	var result ResultTable
	err := withPostgresResult(ctx, cfg, password, func(tx pgx.Tx) error {
		var err error
		result, err = describeLocalResult(ctx, tx, relation)
		return err
	})
	return result, err
}

func describeLocalResult(ctx context.Context, tx pgx.Tx, relation Relation) (ResultTable, error) {
	result := ResultTable{Relation: relation, Columns: []ResultColumn{}}
	err := tx.QueryRow(ctx, `
		SELECT c.oid, c.relkind::text FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		WHERE `+eligibleRelation+` AND n.nspname=$1 AND c.relname=$2`, relation.Schema, relation.Table).Scan(&result.OID, &result.relkind)
	if errors.Is(err, pgx.ErrNoRows) {
		return ResultTable{}, ErrResultTableNotFound
	}
	if err != nil {
		return ResultTable{}, err
	}
	rows, err := tx.Query(ctx, `
		SELECT a.attname, a.atttypid, NOT a.attnotnull FROM pg_catalog.pg_attribute a
		WHERE a.attrelid=$1 AND a.attnum>0 AND NOT a.attisdropped ORDER BY a.attnum`, result.OID)
	if err != nil {
		return ResultTable{}, err
	}
	for rows.Next() {
		var column ResultColumn
		var oid uint32
		if err := rows.Scan(&column.Name, &oid, &column.Nullable); err != nil {
			rows.Close()
			return ResultTable{}, err
		}
		switch oid {
		case pgtype.TimestampOID:
			column.nativeType = "timestamp"
		case pgtype.TimestamptzOID:
			column.nativeType = "timestamptz"
		}
		if column.Type = postgresResultType(oid); column.Type != "" {
			result.Columns = append(result.Columns, column)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return ResultTable{}, err
	}
	keys, err := tx.Query(ctx, `
		SELECT array_agg(a.attname ORDER BY k.position)::text[] FROM pg_catalog.pg_index i
		CROSS JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS k(attnum,position)
		JOIN pg_catalog.pg_attribute a ON a.attrelid=i.indrelid AND a.attnum=k.attnum
		WHERE i.indrelid=$1 AND i.indisunique AND i.indisvalid AND i.indisready AND i.indpred IS NULL
		  AND i.indexprs IS NULL AND k.position<=i.indnkeyatts
		GROUP BY i.indexrelid, i.indisprimary, i.indnkeyatts
		HAVING count(*)=i.indnkeyatts
		ORDER BY i.indisprimary DESC, i.indexrelid`, result.OID)
	if err != nil {
		return ResultTable{}, err
	}
	defer keys.Close()
	for keys.Next() {
		var key []string
		if err := keys.Scan(&key); err != nil {
			return ResultTable{}, err
		}
		if !slices.ContainsFunc(key, func(name string) bool {
			return !slices.ContainsFunc(result.Columns, func(column ResultColumn) bool { return column.Name == name })
		}) {
			result.SortKey = key
			return result, nil
		}
	}
	if err := keys.Err(); err != nil {
		return ResultTable{}, err
	}
	if len(result.Columns) == 0 {
		return ResultTable{}, ErrResultTableNotFound
	}
	result.SortKey = fallbackSortKey(result.Columns)
	result.NonUniqueKey = true
	return result, nil
}

func postgresResultType(oid uint32) string {
	switch oid {
	case 16: // bool
		return "boolean"
	case 20, 21, 23: // int8, int2, int4
		return "integer"
	case 19, 25, 1042, 1043, 2950: // name, text, bpchar, varchar, uuid
		return "string"
	case 1082: // date
		return "date"
	case 1114, 1184: // timestamp, timestamptz
		return "timestamp"
	case 700, 701, 1700: // float4, float8, numeric
		return "decimal"
	}
	return ""
}

func (target ResultTarget) Read(ctx context.Context, password string, registered ResultTable, table engine.Table, projection engine.SourceProjection, orgs []string, conditions ...engine.Condition) ([]engine.RawRow, error) {
	return target.readWindow(ctx, password, registered, table, projection, orgs, MaxLocalResultRows, conditions)
}

// ReadPage uses the same schema verification and bound predicates as a full
// read, with a smaller source window. Callers check HasIntegerPageKey first.
func (target ResultTarget) ReadPage(ctx context.Context, password string, registered ResultTable, table engine.Table, projection engine.SourceProjection, orgs []string, after []any, limit int, conditions []engine.Condition) ([]engine.RawRow, error) {
	if !HasIntegerPageKey(table) || limit < 1 || limit > MaxLocalResultRows || (len(after) > 0 && len(after) != len(table.SortKeyFieldIDs)) {
		return nil, ErrResultTableKey
	}
	if len(after) > 0 {
		// (k1 > a1) OR (k1 = a1 AND k2 > a2), extended to composite keys.
		var prefix, alternatives []engine.Condition
		for i, id := range table.SortKeyFieldIDs {
			value, err := engine.NormalizeParams([]engine.Parameter{{Name: "key", Type: "integer", Required: true}}, nil, map[string]any{"key": after[i]})
			if err != nil {
				return nil, ErrResultTableKey
			}
			term := engine.Condition{FieldID: id, Operator: "gt", Value: value["key"]}
			alternatives = append(alternatives, engine.Condition{All: append(slices.Clone(prefix), term)})
			term.Operator = "eq"
			prefix = append(prefix, term)
		}
		conditions = append([]engine.Condition{{Any: alternatives}}, conditions...)
	}
	return target.readWindow(ctx, password, registered, table, projection, orgs, limit, conditions)
}

// Integer tuples have the same total order in the engine and all supported
// SQL dialects, regardless of the source's string collation or time zone.
// Only keys the source declares as never null qualify, because cursor paging
// compares key values in SQL; a nullable key falls back to a full ordered read.
func HasIntegerPageKey(table engine.Table) bool {
	if table.NonUniqueSortKey || len(table.SortKeyFieldIDs) == 0 || len(table.SortKeyFieldIDs) > 8 {
		return false
	}
	for _, id := range table.SortKeyFieldIDs {
		if !slices.ContainsFunc(table.Fields, func(f engine.Field) bool { return f.ID == id && f.Type == "integer" && !f.Nullable }) {
			return false
		}
	}
	return true
}

func (target ResultTarget) readWindow(ctx context.Context, password string, registered ResultTable, table engine.Table, projection engine.SourceProjection, orgs []string, limit int, conditions []engine.Condition) ([]engine.RawRow, error) {
	rows := []engine.RawRow{}
	err := target.scanRows(ctx, password, registered, table, projection, orgs, limit, conditions, func(row engine.RawRow) error {
		rows = append(rows, row)
		return nil
	})
	return rows, err
}

// ScanRows reads a single ordered SQL result to exhaustion in the same source
// session. Bounded previews and externally resumable detail pages still use ReadPage.
func (target ResultTarget) ScanRows(ctx context.Context, password string, registered ResultTable, table engine.Table, projection engine.SourceProjection, orgs []string, conditions []engine.Condition, visit func(engine.RawRow) error) error {
	return target.scanRows(ctx, password, registered, table, projection, orgs, 0, conditions, visit)
}

func resultRowLimit(limit int, oracle bool) string {
	if limit == 0 {
		return ""
	}
	if oracle {
		return " FETCH FIRST " + strconv.Itoa(limit+1) + " ROWS ONLY"
	}
	return " LIMIT " + strconv.Itoa(limit+1)
}

func (target ResultTarget) scanRows(ctx context.Context, password string, registered ResultTable, table engine.Table, projection engine.SourceProjection, orgs []string, limit int, conditions []engine.Condition, visit func(engine.RawRow) error) error {
	fields := projection.Fields(table)
	cfg := target.config
	if mysqlProtocol(cfg.ConnectorType) {
		return scanMySQLResult(ctx, cfg, password, registered, table, fields, orgs, limit, conditions, visit)
	}
	if cfg.ConnectorType == "oracle" {
		return scanOracleResult(ctx, cfg, password, registered, table, fields, orgs, limit, conditions, visit)
	}
	return withPostgresResult(ctx, cfg, password, func(tx pgx.Tx) error {
		relation, current, err := lockLocalResult(ctx, tx, registered, table)
		if err != nil {
			return err
		}
		columns := make([]string, 0, len(fields))
		var orgColumn string
		for _, field := range table.Fields {
			if field.ID == table.OrganizationFieldID {
				orgColumn = pgx.Identifier{field.ColumnName}.Sanitize()
				break
			}
		}
		for _, field := range fields {
			column := pgx.Identifier{field.ColumnName}.Sanitize()
			if field.Type == "string" || field.Type == "decimal" {
				column += "::text"
			}
			columns = append(columns, column)
		}
		order := make([]string, len(registered.SortKey))
		for i, name := range registered.SortKey {
			order[i] = pgx.Identifier{name}.Sanitize()
		}
		query := "SELECT " + strings.Join(columns, ", ") + " FROM " + relation
		var scope []string
		var args []any
		if orgColumn != "" {
			scope = append(scope, `(`+orgColumn+`::text COLLATE "C") = ANY($1::text[])`)
			args = append(args, orgs)
		}
		filters, args := resultPredicates(table, current.Columns, conditions, false, args)
		scope = append(scope, filters...)
		if len(scope) > 0 {
			query += " WHERE " + strings.Join(scope, " AND ")
		}
		query += " ORDER BY " + strings.Join(order, ", ") + resultRowLimit(limit, false)
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		types := resultNativeTypes(current.Columns)
		for count := 0; rows.Next(); count++ {
			if limit > 0 && count == limit {
				return ErrResultTableScanLimit
			}
			values, err := rows.Values()
			if err != nil {
				return err
			}
			row := make(engine.RawRow, len(fields))
			for i, field := range fields {
				row[field.ID] = normalizeSourceValue(values[i], field.Type, types[field.ColumnName] == "timestamp")
			}
			if err := visit(row); err != nil {
				return err
			}
		}
		return rows.Err()
	})
}

type ResultValuePage struct {
	Limit  int
	Offset int
	Sample bool
}

func (target ResultTarget) ReadValues(ctx context.Context, password string, registered ResultTable, table engine.Table, field engine.Field, orgs []string, page ResultValuePage) ([]any, error) {
	cfg := target.config
	if mysqlProtocol(cfg.ConnectorType) {
		return readMySQLValues(ctx, cfg, password, registered, table, field, orgs, page)
	}
	if cfg.ConnectorType == "oracle" {
		return readOracleValues(ctx, cfg, password, registered, table, field, orgs, page)
	}
	result := []any{}
	err := withPostgresResult(ctx, cfg, password, func(tx pgx.Tx) error {
		relation, current, err := lockLocalResult(ctx, tx, registered, table)
		if err != nil {
			return err
		}
		column := pgx.Identifier{field.ColumnName}.Sanitize()
		expression := column
		if field.Type == "decimal" && !page.Sample {
			expression = "trim_scale(" + column + ")"
		}
		if field.Type == "string" || field.Type == "decimal" {
			expression += `::text COLLATE "C"`
		}
		query := "SELECT DISTINCT " + expression + " FROM " + relation + " WHERE TRUE"
		args := []any{page.Limit, page.Offset}
		if index := slices.IndexFunc(table.Fields, func(f engine.Field) bool { return f.ID == table.OrganizationFieldID }); index >= 0 {
			orgColumn := pgx.Identifier{table.Fields[index].ColumnName}.Sanitize()
			query += ` AND (` + orgColumn + `::text COLLATE "C") = ANY($3::text[])`
			args = append(args, orgs)
		}
		if page.Sample {
			query += " AND " + column + " IS NOT NULL"
			if field.Type == "string" {
				query += " AND octet_length(" + column + "::text) <= 4096"
			}
		}
		rows, err := tx.Query(ctx, query+" ORDER BY 1 NULLS LAST LIMIT $1 OFFSET $2", args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		wallClock := resultNativeTypes(current.Columns)[field.ColumnName] == "timestamp"
		for rows.Next() {
			var value any
			if err := rows.Scan(&value); err != nil {
				return err
			}
			if infinity, ok := value.(pgtype.InfinityModifier); ok && !page.Sample {
				value = infinity.String()
			}
			result = append(result, normalizeSourceValue(value, field.Type, wallClock))
		}
		return rows.Err()
	})
	return result, err
}

func lockLocalResult(ctx context.Context, tx pgx.Tx, registered ResultTable, table engine.Table) (string, ResultTable, error) {
	relation := pgx.Identifier{registered.Schema, registered.Table}.Sanitize()
	current, err := describeLocalResult(ctx, tx, registered.Relation)
	if errors.Is(err, ErrResultTableNotFound) || errors.Is(err, ErrResultTableKey) {
		return "", ResultTable{}, ErrResultTableChanged
	}
	if err != nil {
		return "", ResultTable{}, err
	}
	if current.relkind != "v" {
		if _, err := tx.Exec(ctx, "LOCK TABLE "+relation+" IN ACCESS SHARE MODE"); err != nil {
			return "", ResultTable{}, err
		}
	}
	return relation, current, ValidateResultDefinition(registered, current, table)
}

func ValidateResultDefinition(registered, current ResultTable, table engine.Table) error {
	for _, sortCol := range registered.SortKey {
		if !slices.ContainsFunc(current.Columns, func(col ResultColumn) bool { return col.Name == sortCol }) {
			return ErrResultTableChanged
		}
	}
	for _, field := range table.Fields {
		index := slices.IndexFunc(current.Columns, func(col ResultColumn) bool { return col.Name == field.ColumnName })
		// Nullability is never a registration contract: a column that became
		// nullable still reads, so only the column and its type are compared.
		if index < 0 || current.Columns[index].Type != field.Type {
			return ErrResultTableChanged
		}
	}
	return nil
}

func resultNativeTypes(columns []ResultColumn) map[string]string {
	types := make(map[string]string, len(columns))
	for _, column := range columns {
		types[column.Name] = column.nativeType
	}
	return types
}

func normalizeSourceValue(value any, kind string, wallClock bool) any {
	switch v := value.(type) {
	case int16:
		return int64(v)
	case time.Time:
		if kind == "date" {
			return v.Format(time.DateOnly)
		}
		if wallClock {
			v = engine.LocalTimestamp(v)
		}
		return v.UTC().Format(time.RFC3339Nano)
	default:
		return value
	}
}
