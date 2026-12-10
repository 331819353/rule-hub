package dbconnection

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	goora "github.com/sijms/go-ora/v2"

	"rulehub/internal/engine"
)

type oracleQuery func(string, []any, func([]driver.Value) error) error

func withOracleResult(ctx context.Context, cfg Config, password string, run func(oracleQuery) error) error {
	if cfg.ConnectorType != "oracle" {
		return ErrUnsupported
	}
	return withOracleConnection(ctx, cfg, password, func(operation context.Context, conn *goora.Connection) error {
		tx, err := conn.BeginTx(operation, driver.TxOptions{})
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := conn.ExecContext(operation, "SET TRANSACTION READ ONLY", nil); err != nil {
			return err
		}
		return run(func(query string, args []any, visit func([]driver.Value) error) error {
			binds := make([]driver.NamedValue, len(args))
			for i, value := range args {
				binds[i] = driver.NamedValue{Ordinal: i + 1, Value: value}
			}
			rows, err := conn.QueryContext(operation, query, binds)
			if err != nil {
				return err
			}
			defer rows.Close()
			values := make([]driver.Value, len(rows.Columns()))
			for {
				if err := rows.Next(values); err != nil {
					if errors.Is(err, io.EOF) {
						return nil
					}
					return err
				}
				if err := visit(values); err != nil {
					return err
				}
			}
		})
	})
}

const oracleCurrentSchema = "SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA')"

func catalogOracleResults(ctx context.Context, cfg Config, password, search string) ([]Relation, error) {
	result := []Relation{}
	err := withOracleResult(ctx, cfg, password, func(query oracleQuery) error {
		return query(`SELECT owner, object_name FROM all_objects
			WHERE owner = `+oracleCurrentSchema+`
			  AND object_type IN ('TABLE', 'VIEW', 'MATERIALIZED VIEW')
			  AND INSTR(LOWER(owner || '.' || object_name), LOWER(COALESCE(:1, object_name))) > 0
			ORDER BY object_name FETCH FIRST 200 ROWS ONLY`, []any{search}, func(row []driver.Value) error {
			relation := Relation{Schema: row[0].(string), Table: row[1].(string)}
			if validOracleIdentifier(relation.Table) && validOracleIdentifier(relation.Schema) {
				result = append(result, relation)
			}
			return nil
		})
	})
	return result, err
}

func describeOracleResult(query oracleQuery, relation Relation) (ResultTable, error) {
	result := ResultTable{Relation: relation, Columns: []ResultColumn{}}
	if !validOracleIdentifier(relation.Schema) || !validOracleIdentifier(relation.Table) {
		return result, ErrResultTableNotFound
	}
	args := []any{relation.Schema, relation.Table}
	err := query(`SELECT o.object_id FROM all_objects o
		WHERE o.owner = `+oracleCurrentSchema+` AND o.owner = :1 AND o.object_name = :2
		  AND o.object_type IN ('TABLE', 'VIEW', 'MATERIALIZED VIEW')`, args, func(row []driver.Value) error {
		id, err := strconv.ParseUint(fmt.Sprint(row[0]), 10, 32)
		result.OID = uint32(id)
		return err
	})
	if err != nil {
		return result, err
	}
	if result.OID == 0 {
		return result, ErrResultTableNotFound
	}
	err = query(`SELECT column_name, data_type, data_precision, data_scale, nullable
		FROM all_tab_columns WHERE owner = :1 AND table_name = :2 ORDER BY column_id`, args, func(row []driver.Value) error {
		name := row[0].(string)
		precision, _ := strconv.Atoi(fmt.Sprint(row[2]))
		kind := oracleResultType(row[1].(string), precision, fmt.Sprint(row[3]))
		if kind != "" && validOracleIdentifier(name) {
			result.Columns = append(result.Columns, ResultColumn{Name: name, Type: kind, Nullable: row[4] == "Y", nativeType: row[1].(string)})
		}
		return nil
	})
	if err != nil {
		return result, err
	}

	type candidate struct {
		name    string
		columns []string
	}
	var keys []candidate
	err = query(`SELECT c.constraint_name, k.column_name
		FROM all_constraints c JOIN all_cons_columns k
		  ON k.owner = c.owner AND k.constraint_name = c.constraint_name AND k.table_name = c.table_name
		WHERE c.owner = :1 AND c.table_name = :2 AND c.constraint_type IN ('P', 'U')
		  AND c.status = 'ENABLED' AND c.validated = 'VALIDATED'
		ORDER BY c.constraint_type, c.constraint_name, k.position`, args, func(row []driver.Value) error {
		name := row[0].(string)
		if len(keys) == 0 || keys[len(keys)-1].name != name {
			keys = append(keys, candidate{name: name})
		}
		key := &keys[len(keys)-1]
		key.columns = append(key.columns, row[1].(string))
		return nil
	})
	if err != nil {
		return result, err
	}
	for _, key := range keys {
		if !slices.ContainsFunc(key.columns, func(name string) bool {
			return !slices.ContainsFunc(result.Columns, func(column ResultColumn) bool {
				return column.Name == name
			})
		}) {
			result.SortKey = key.columns
			return result, nil
		}
	}
	if len(result.Columns) == 0 {
		return result, ErrResultTableNotFound
	}
	result.SortKey = fallbackSortKey(result.Columns)
	result.NonUniqueKey = true
	return result, nil
}

func oracleResultType(kind string, precision int, scale string) string {
	switch kind {
	case "VARCHAR2", "NVARCHAR2", "CHAR", "NCHAR":
		return "string"
	case "NUMBER", "FLOAT":
		if kind == "NUMBER" && scale == "0" && precision > 0 && precision <= 15 {
			return "integer"
		}
		return "decimal"
	case "BOOLEAN":
		return "boolean"
	case "DATE":
		return "timestamp" // Oracle DATE includes hours, minutes, and seconds.
	default:
		if strings.HasPrefix(kind, "TIMESTAMP") {
			return "timestamp"
		}
		return ""
	}
}

func validOracleIdentifier(name string) bool {
	return ValidIdentifier(name) && !strings.ContainsRune(name, '"')
}

func oracleIdentifier(name string) string {
	return `"` + name + `"`
}

func oracleResultRelation(query oracleQuery, registered ResultTable, table engine.Table) (string, ResultTable, error) {
	current, err := describeOracleResult(query, registered.Relation)
	if errors.Is(err, ErrResultTableNotFound) || errors.Is(err, ErrResultTableKey) {
		return "", ResultTable{}, ErrResultTableChanged
	}
	if err != nil {
		return "", ResultTable{}, err
	}
	return oracleIdentifier(registered.Schema) + "." + oracleIdentifier(registered.Table), current, ValidateResultDefinition(registered, current, table)
}

func oracleZonedTimestamp(nativeType string) bool {
	return strings.HasPrefix(nativeType, "TIMESTAMP") &&
		(strings.HasSuffix(nativeType, "WITH TIME ZONE") || strings.HasSuffix(nativeType, "WITH LOCAL TIME ZONE"))
}

func oracleTimestampArgument(bind, nativeType string, at time.Time) (string, string) {
	zoned := oracleZonedTimestamp(nativeType)
	if zoned {
		at = at.UTC()
	} else {
		at = at.In(engine.TimestampLocation(""))
	}
	if at.Year() < 1 || at.Year() > 9999 {
		return "", ""
	}
	const seconds = "YYYY-MM-DD HH24:MI:SS"
	if nativeType == "DATE" && at.Nanosecond() == 0 {
		return "TO_DATE(" + bind + ", '" + seconds + "')", at.Format(time.DateTime)
	}
	if !strings.HasPrefix(nativeType, "TIMESTAMP") {
		return "", ""
	}
	layout, model := time.DateTime, seconds
	if at.Nanosecond() != 0 {
		layout += ".000000000"
		model += ".FF9"
	}
	if zoned {
		return "TO_TIMESTAMP_TZ(" + bind + ", '" + model + " TZH:TZM')", at.Format(layout + " -07:00")
	}
	return "TO_TIMESTAMP(" + bind + ", '" + model + "')", at.Format(layout)
}

func oracleBinaryOrder(expression string) string {
	return "NLSSORT(" + expression + ", 'NLS_SORT=BINARY')"
}

func oracleOrganizationScope(table engine.Table, orgs []string) (string, []any) {
	if table.OrganizationFieldID == "" {
		return "1=1", nil
	}
	index := slices.IndexFunc(table.Fields, func(field engine.Field) bool { return field.ID == table.OrganizationFieldID })
	if index < 0 || len(orgs) == 0 {
		return "1=0", nil
	}
	column := oracleBinaryOrder(oracleIdentifier(table.Fields[index].ColumnName))
	args := make([]any, 0, len(orgs))
	var clauses []string
	for group := range slices.Chunk(orgs, 1000) {
		binds := make([]string, 0, len(group))
		for _, org := range group {
			binds = append(binds, oracleBinaryOrder(":"+strconv.Itoa(len(args)+1)))
			args = append(args, org)
		}
		clauses = append(clauses, column+" IN ("+strings.Join(binds, ", ")+")")
	}
	return "(" + strings.Join(clauses, " OR ") + ")", args
}

func oracleSourceValue(value driver.Value, kind, nativeType string) (any, error) {
	if value != nil && kind == "integer" {
		return strconv.ParseInt(fmt.Sprint(value), 10, 64)
	}
	if text, ok := value.(string); ok && kind == "boolean" {
		// Oracle can transmit SQL BOOLEAN over the NUMBER representation as "0" or "1".
		return strconv.ParseBool(text)
	}
	return normalizeSourceValue(value, kind, kind == "timestamp" && !oracleZonedTimestamp(nativeType)), nil
}

func scanOracleResult(ctx context.Context, cfg Config, password string, registered ResultTable, table engine.Table, fields []engine.Field, orgs []string, limit int, conditions []engine.Condition, visit func(engine.RawRow) error) error {
	return withOracleResult(ctx, cfg, password, func(query oracleQuery) error {
		relation, current, err := oracleResultRelation(query, registered, table)
		if err != nil {
			return err
		}
		columns := make([]string, 0, len(fields))
		types := resultNativeTypes(current.Columns)
		for _, field := range fields {
			columns = append(columns, oracleIdentifier(field.ColumnName))
		}
		order := make([]string, 0, len(registered.SortKey))
		for _, key := range registered.SortKey {
			column := oracleIdentifier(key)
			if slices.ContainsFunc(table.Fields, func(field engine.Field) bool { return field.ColumnName == key && field.Type == "string" }) {
				column = oracleBinaryOrder(column)
			}
			order = append(order, column)
		}
		scope, args := oracleOrganizationScope(table, orgs)
		filters, args := resultPredicates(table, current.Columns, conditions, true, args)
		if len(filters) > 0 {
			scope += " AND " + strings.Join(filters, " AND ")
		}
		sql := "SELECT " + strings.Join(columns, ", ") + " FROM " + relation + " WHERE " + scope +
			" ORDER BY " + strings.Join(order, ", ") + resultRowLimit(limit, true)
		count := 0
		return query(sql, args, func(values []driver.Value) error {
			if limit > 0 && count == limit {
				return ErrResultTableScanLimit
			}
			count++
			row := make(engine.RawRow, len(fields))
			for i, field := range fields {
				value, err := oracleSourceValue(values[i], field.Type, types[field.ColumnName])
				if err != nil {
					return err
				}
				row[field.ID] = value
			}
			return visit(row)
		})
	})
}

func readOracleValues(ctx context.Context, cfg Config, password string, registered ResultTable, table engine.Table, field engine.Field, orgs []string, page ResultValuePage) ([]any, error) {
	result := []any{}
	err := withOracleResult(ctx, cfg, password, func(query oracleQuery) error {
		relation, current, err := oracleResultRelation(query, registered, table)
		if err != nil {
			return err
		}
		column := oracleIdentifier(field.ColumnName)
		scope, args := oracleOrganizationScope(table, orgs)
		if page.Sample {
			scope += " AND " + column + " IS NOT NULL"
			if field.Type == "string" {
				scope += " AND LENGTHB(" + column + ") <= 4096"
			}
		}
		sql := "SELECT DISTINCT " + column + " FROM " + relation + " WHERE " + scope +
			" ORDER BY 1 NULLS LAST OFFSET " + strconv.Itoa(page.Offset) +
			" ROWS FETCH NEXT " + strconv.Itoa(page.Limit) + " ROWS ONLY"
		nativeType := resultNativeTypes(current.Columns)[field.ColumnName]
		return query(sql, args, func(row []driver.Value) error {
			value, err := oracleSourceValue(row[0], field.Type, nativeType)
			if err == nil {
				result = append(result, value)
			}
			return err
		})
	})
	return result, err
}
