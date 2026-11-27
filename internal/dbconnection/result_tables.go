package dbconnection

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"rulehub/internal/engine"
)

const MaxLocalResultRows = 10000

var (
	ErrResultTableNotFound  = errors.New("result table unavailable")
	ErrResultTableKey       = errors.New("result table has no supported non-null unique key")
	ErrResultTableChanged   = errors.New("result table definition changed")
	ErrResultTableScanLimit = errors.New("result table exceeds the local scan limit")
)

type Relation struct {
	Schema string `json:"schema"`
	Table  string `json:"table"`
}

type ResultColumn struct {
	Name     string `json:"columnName"`
	Type     string `json:"type"`
	Nullable bool   `json:"nullable"`
}

type ResultTable struct {
	Relation
	OID     uint32         `json:"oid"`
	Columns []ResultColumn `json:"columns"`
	SortKey []string       `json:"sortKeyColumnNames"`
}

func LocalResultConnection(cfg Config) bool {
	return cfg.ConnectorType == "postgresql" && isLoopback(cfg.Host)
}

func withLocalPostgres(ctx context.Context, cfg Config, password string, run func(pgx.Tx) error) error {
	if !LocalResultConnection(cfg) {
		return ErrTargetNotApproved
	}
	pg, err := pgx.ParseConfig("host=127.0.0.1 port=5432 user=reader password=reader dbname=result sslmode=disable target_session_attrs=any require_auth=scram-sha-256,md5,password")
	if err != nil {
		return ErrConnectionFailed
	}
	pg.Host, pg.Port, pg.Database, pg.User, pg.Password = cfg.Host, uint16(cfg.Port), cfg.Database, cfg.Username, password
	pg.RuntimeParams = nil
	pg.Fallbacks = nil
	if cfg.Host == "localhost" {
		pg.LookupFunc = func(context.Context, string) ([]string, error) { return []string{"127.0.0.1", "::1"}, nil }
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

const eligibleRelation = `c.relkind IN ('r','p') AND NOT starts_with(n.nspname, 'pg_') AND n.nspname <> 'information_schema'
	AND has_schema_privilege(n.oid, 'USAGE') AND has_table_privilege(c.oid, 'SELECT')`

func CatalogLocalResults(ctx context.Context, cfg Config, password, search string) ([]Relation, error) {
	result := []Relation{}
	err := withLocalPostgres(ctx, cfg, password, func(tx pgx.Tx) error {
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

func DescribeLocalResult(ctx context.Context, cfg Config, password string, relation Relation) (ResultTable, error) {
	var result ResultTable
	err := withLocalPostgres(ctx, cfg, password, func(tx pgx.Tx) error {
		var err error
		result, err = describeLocalResult(ctx, tx, relation)
		return err
	})
	return result, err
}

func describeLocalResult(ctx context.Context, tx pgx.Tx, relation Relation) (ResultTable, error) {
	result := ResultTable{Relation: relation, Columns: []ResultColumn{}}
	err := tx.QueryRow(ctx, `
		SELECT c.oid FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		WHERE `+eligibleRelation+` AND n.nspname=$1 AND c.relname=$2`, relation.Schema, relation.Table).Scan(&result.OID)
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
		HAVING count(*)=i.indnkeyatts AND bool_and(a.attnotnull)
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
	return ResultTable{}, ErrResultTableKey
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
	case 1700: // numeric
		return "decimal"
	}
	return ""
}

func ReadLocalResult(ctx context.Context, cfg Config, password string, registered ResultTable, table engine.Table, orgs []string) ([]engine.RawRow, error) {
	result := []engine.RawRow{}
	err := withLocalPostgres(ctx, cfg, password, func(tx pgx.Tx) error {
		relation, err := lockLocalResult(ctx, tx, registered, table)
		if err != nil {
			return err
		}
		columns := make([]string, 0, len(table.Fields))
		var orgColumn string
		for _, field := range table.Fields {
			column := pgx.Identifier{field.ColumnName}.Sanitize()
			if field.ID == table.OrganizationFieldID {
				orgColumn = column
			}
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
		var args []any
		if orgColumn != "" {
			query += ` WHERE (` + orgColumn + `::text COLLATE "C") = ANY($1::text[])`
			args = append(args, orgs)
		}
		query += " ORDER BY " + strings.Join(order, ", ") + " LIMIT " + strconv.Itoa(MaxLocalResultRows+1)
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if len(result) == MaxLocalResultRows {
				return ErrResultTableScanLimit
			}
			values, err := rows.Values()
			if err != nil {
				return err
			}
			row := make(engine.RawRow, len(table.Fields))
			for i, field := range table.Fields {
				row[field.ID] = normalizeSourceValue(values[i], field.Type)
			}
			result = append(result, row)
		}
		return rows.Err()
	})
	return result, err
}

func ReadLocalResultValues(ctx context.Context, cfg Config, password string, registered ResultTable, table engine.Table, field engine.Field, orgs []string, limit int) ([]any, error) {
	result := []any{}
	err := withLocalPostgres(ctx, cfg, password, func(tx pgx.Tx) error {
		relation, err := lockLocalResult(ctx, tx, registered, table)
		if err != nil {
			return err
		}
		column := pgx.Identifier{field.ColumnName}.Sanitize()
		expression := column
		if field.Type == "string" || field.Type == "decimal" {
			expression += `::text COLLATE "C"`
		}
		query := "SELECT DISTINCT " + expression + " FROM " + relation + " WHERE " + column + " IS NOT NULL"
		args := []any{limit}
		if index := slices.IndexFunc(table.Fields, func(f engine.Field) bool { return f.ID == table.OrganizationFieldID }); index >= 0 {
			orgColumn := pgx.Identifier{table.Fields[index].ColumnName}.Sanitize()
			query += ` AND (` + orgColumn + `::text COLLATE "C") = ANY($2::text[])`
			args = append(args, orgs)
		}
		if field.Type == "string" {
			query += " AND octet_length(" + column + "::text) <= 4096"
		}
		rows, err := tx.Query(ctx, query+" ORDER BY 1 LIMIT $1", args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var value any
			if err := rows.Scan(&value); err != nil {
				return err
			}
			result = append(result, normalizeSourceValue(value, field.Type))
		}
		return rows.Err()
	})
	return result, err
}

func lockLocalResult(ctx context.Context, tx pgx.Tx, registered ResultTable, table engine.Table) (string, error) {
	relation := pgx.Identifier{registered.Schema, registered.Table}.Sanitize()
	if _, err := tx.Exec(ctx, "LOCK TABLE "+relation+" IN ACCESS SHARE MODE"); err != nil {
		return "", err
	}
	current, err := describeLocalResult(ctx, tx, registered.Relation)
	if errors.Is(err, ErrResultTableNotFound) || errors.Is(err, ErrResultTableKey) {
		return "", ErrResultTableChanged
	}
	if err != nil {
		return "", err
	}
	return relation, ValidateResultDefinition(registered, current, table)
}

func ValidateResultDefinition(registered, current ResultTable, table engine.Table) error {
	if current.OID != registered.OID || !slices.Equal(current.SortKey, registered.SortKey) {
		return ErrResultTableChanged
	}
	for _, field := range table.Fields {
		index := slices.IndexFunc(current.Columns, func(col ResultColumn) bool { return col.Name == field.ColumnName })
		if index < 0 || current.Columns[index].Type != field.Type || current.Columns[index].Nullable != field.Nullable {
			return ErrResultTableChanged
		}
	}
	return nil
}

func normalizeSourceValue(value any, kind string) any {
	switch v := value.(type) {
	case int16:
		return int64(v)
	case time.Time:
		if kind == "date" {
			return v.Format(time.DateOnly)
		}
		return v.UTC().Format(time.RFC3339Nano)
	default:
		return value
	}
}
