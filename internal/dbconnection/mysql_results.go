package dbconnection

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"

	"rulehub/internal/engine"
)

func mysqlProtocol(connector string) bool {
	return connector == "mysql" || connector == "starrocks"
}

type mysqlQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func withMySQLResult(ctx context.Context, cfg Config, password string, run func(mysqlQueryer) error) error {
	options := mysqlOptions(cfg, password)
	if cfg.ConnectorType == "mysql" {
		options.Params = map[string]string{"time_zone": "'+00:00'"}
	}
	if cfg.readTimeout > 0 {
		options.Params = sqlSessionParams(cfg)
	}
	connector, err := mysql.NewConnector(options)
	if err != nil {
		return err
	}
	db := sql.OpenDB(connector)
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if cfg.ConnectorType == "starrocks" {
		// The StarRocks connection only issues SELECTs. It does not use MySQL's read-only transaction protocol.
		return run(conn)
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return run(tx)
}

func mysqlIdentifier(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

func mysqlTextExpression(expr, connector string) string {
	if connector == "mysql" {
		expr = "CONVERT(" + expr + " USING utf8mb4)"
	}
	// Compare UTF-8 bytes regardless of the column's case or padding rules.
	return "HEX(" + expr + ")"
}

func catalogMySQLResults(ctx context.Context, cfg Config, password, search string) ([]Relation, error) {
	result := []Relation{}
	err := withMySQLResult(ctx, cfg, password, func(q mysqlQueryer) error {
		rows, err := q.QueryContext(ctx, `SELECT TABLE_SCHEMA, TABLE_NAME FROM information_schema.tables
			WHERE TABLE_SCHEMA=? AND TABLE_TYPE IN ('BASE TABLE', 'VIEW') AND INSTR(LOWER(TABLE_NAME),LOWER(?))>0
			ORDER BY TABLE_NAME LIMIT 200`, cfg.Database, search)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item Relation
			if err := rows.Scan(&item.Schema, &item.Table); err != nil {
				return err
			}
			if ValidIdentifier(item.Table) {
				result = append(result, item)
			}
		}
		return rows.Err()
	})
	return result, err
}

func describeMySQLResult(ctx context.Context, cfg Config, password string, relation Relation) (ResultTable, error) {
	var result ResultTable
	err := withMySQLResult(ctx, cfg, password, func(q mysqlQueryer) error {
		var err error
		result, err = mysqlResultDescription(ctx, q, cfg, relation)
		if err != nil {
			return err
		}
		columns := make([]string, 0, len(result.Columns))
		for _, field := range result.Columns {
			columns = append(columns, mysqlIdentifier(field.Name))
		}
		rows, err := q.QueryContext(ctx, "SELECT "+strings.Join(columns, ", ")+" FROM "+mysqlRelation(relation)+" LIMIT 0")
		if err != nil {
			return err
		}
		return rows.Close()
	})
	return result, err
}

func mysqlResultDescription(ctx context.Context, q mysqlQueryer, cfg Config, relation Relation) (ResultTable, error) {
	result := ResultTable{Relation: relation, Columns: []ResultColumn{}}
	if relation.Schema != cfg.Database || !ValidIdentifier(relation.Table) {
		return result, ErrResultTableNotFound
	}
	args := []any{relation.Schema, relation.Table}
	var model string
	var err error
	if cfg.ConnectorType == "starrocks" {
		err = q.QueryRowContext(ctx, `SELECT TABLE_MODEL, CAST(TABLE_ID AS VARCHAR) FROM information_schema.tables_config
			WHERE TABLE_SCHEMA=? AND TABLE_NAME=?`, args...).Scan(&model, &result.Identity)
		if errors.Is(err, sql.ErrNoRows) {
			err = q.QueryRowContext(ctx, `SELECT TABLE_TYPE FROM information_schema.tables
				WHERE TABLE_SCHEMA=? AND TABLE_NAME=? AND TABLE_TYPE IN ('BASE TABLE', 'VIEW')`, args...).Scan(&result.Identity)
		}
	} else {
		err = q.QueryRowContext(ctx, `SELECT CONCAT(COALESCE(ENGINE,''), ':', COALESCE(CAST(CREATE_TIME AS CHAR),'')) FROM information_schema.tables
			WHERE TABLE_SCHEMA=? AND TABLE_NAME=? AND TABLE_TYPE IN ('BASE TABLE', 'VIEW')`, args...).Scan(&result.Identity)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return result, ErrResultTableNotFound
	}
	if err != nil {
		return result, err
	}
	rows, err := q.QueryContext(ctx, `SELECT COLUMN_NAME, DATA_TYPE, COLUMN_TYPE, IS_NULLABLE, COLUMN_KEY
		FROM information_schema.columns WHERE TABLE_SCHEMA=? AND TABLE_NAME=? ORDER BY ORDINAL_POSITION`, args...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	var keys []string
	keyMarker := "PRI"
	if model == "UNIQUE_KEYS" || model == "UNQ_KEYS" {
		keyMarker = "UNI"
	}
	for rows.Next() {
		var column ResultColumn
		var declaration, nullable, key string
		if err := rows.Scan(&column.Name, &column.nativeType, &declaration, &nullable, &key); err != nil {
			return result, err
		}
		column.nativeType = strings.ToLower(column.nativeType)
		column.Type = mysqlResultType(column.nativeType, strings.ToLower(declaration))
		column.Nullable = nullable != "NO"
		if key == keyMarker {
			keys = append(keys, column.Name)
		}
		if column.Type != "" && ValidIdentifier(column.Name) {
			result.Columns = append(result.Columns, column)
		}
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	if err := rows.Close(); err != nil {
		return result, err
	}
	if len(result.Columns) == 0 {
		return result, ErrResultTableNotFound
	}
	if cfg.ConnectorType == "starrocks" {
		if slices.Contains([]string{"PRIMARY_KEYS", "PRI_KEYS", "UNIQUE_KEYS", "UNQ_KEYS"}, model) && mysqlKeyAvailable(result.Columns, keys) {
			result.SortKey = keys
			return result, nil
		}
		result.SortKey = fallbackSortKey(result.Columns)
		result.NonUniqueKey = true
		return result, nil
	}
	result.SortKey, err = mysqlStableKey(ctx, q, args, result.Columns)
	if errors.Is(err, ErrResultTableKey) {
		result.SortKey = fallbackSortKey(result.Columns)
		result.NonUniqueKey = true
		return result, nil
	}
	return result, err
}

func mysqlKeyAvailable(columns []ResultColumn, key []string) bool {
	return len(key) > 0 && !slices.ContainsFunc(key, func(name string) bool {
		return !slices.ContainsFunc(columns, func(column ResultColumn) bool { return column.Name == name })
	})
}

func mysqlStableKey(ctx context.Context, q mysqlQueryer, args []any, columns []ResultColumn) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT INDEX_NAME, COLUMN_NAME, SUB_PART FROM information_schema.statistics
		WHERE TABLE_SCHEMA=? AND TABLE_NAME=? AND NON_UNIQUE=0 ORDER BY (INDEX_NAME='PRIMARY') DESC, INDEX_NAME, SEQ_IN_INDEX`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var index string
	var key []string
	for rows.Next() {
		var name string
		var column sql.NullString
		var prefix sql.NullInt64
		if err := rows.Scan(&name, &column, &prefix); err != nil {
			return nil, err
		}
		if name != index {
			if mysqlKeyAvailable(columns, key) {
				return key, nil
			}
			index, key = name, nil
		}
		if prefix.Valid {
			column.String = ""
		}
		key = append(key, column.String)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !mysqlKeyAvailable(columns, key) {
		return nil, ErrResultTableKey
	}
	return key, nil
}

func mysqlResultType(dataType, declaration string) string {
	switch dataType {
	case "boolean", "bool":
		return "boolean"
	case "tinyint":
		if declaration == "tinyint(1)" {
			return "boolean"
		}
		return "integer"
	case "smallint", "mediumint", "int", "integer", "bigint":
		return "integer"
	case "largeint", "numeric", "decimal", "float", "double", "real":
		return "decimal"
	case "char", "varchar", "tinytext", "text", "mediumtext", "longtext", "string", "enum", "set":
		return "string"
	case "date":
		return "date"
	case "datetime", "timestamp":
		return "timestamp"
	default:
		return ""
	}
}

func mysqlRelation(relation Relation) string {
	return mysqlIdentifier(relation.Schema) + "." + mysqlIdentifier(relation.Table)
}

func mysqlScope(table engine.Table, orgs []string, connector string) ([]string, []any) {
	if table.OrganizationFieldID == "" {
		return nil, nil
	}
	i := slices.IndexFunc(table.Fields, func(field engine.Field) bool { return field.ID == table.OrganizationFieldID })
	if i < 0 || len(orgs) == 0 {
		return []string{"1=0"}, nil
	}
	column := mysqlTextExpression(mysqlIdentifier(table.Fields[i].ColumnName), connector)
	args, binds := make([]any, 0, len(orgs)), make([]string, 0, len(orgs))
	for _, org := range orgs {
		args = append(args, org)
		binds = append(binds, mysqlTextExpression("?", connector))
	}
	return []string{column + " IN (" + strings.Join(binds, ", ") + ")"}, args
}

func mysqlWhere(scope []string) string {
	if len(scope) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(scope, " AND ")
}

// currentMySQLResult 返回当前结构、FROM 之后的来源文本和来源自带的绑定参数。
// SQL 数据集的来源是子查询，它的参数位于其他条件之前，调用方须放在参数列表最前面。
func currentMySQLResult(ctx context.Context, q mysqlQueryer, cfg Config, registered ResultTable, table engine.Table) (ResultTable, sqlSource, error) {
	if registered.Query != nil {
		current, source, err := describeMySQLQuery(ctx, q, cfg, registered)
		if err != nil {
			return current, source, err
		}
		return current, sqlSource{text: source.from(), args: source.args}, ValidateResultDefinition(registered, current, table)
	}
	source := sqlSource{text: mysqlRelation(registered.Relation)}
	current, err := mysqlResultDescription(ctx, q, cfg, registered.Relation)
	if errors.Is(err, ErrResultTableNotFound) || errors.Is(err, ErrResultTableKey) {
		return current, source, ErrResultTableChanged
	}
	if err != nil {
		return current, source, err
	}
	return current, source, ValidateResultDefinition(registered, current, table)
}

func scanMySQLResult(ctx context.Context, cfg Config, password string, registered ResultTable, table engine.Table, fields []engine.Field, orgs []string, limit int, conditions []engine.Condition, visit func(engine.RawRow) error) error {
	return withMySQLResult(ctx, registered.session(cfg), password, func(q mysqlQueryer) error {
		current, source, err := currentMySQLResult(ctx, q, cfg, registered, table)
		if err != nil {
			return err
		}
		columns := make([]string, 0, len(fields))
		for _, field := range fields {
			columns = append(columns, mysqlIdentifier(field.ColumnName))
		}
		order := make([]string, 0, len(registered.SortKey))
		for _, name := range registered.SortKey {
			order = append(order, mysqlIdentifier(name))
		}
		scope, args := mysqlScope(table, orgs, cfg.ConnectorType)
		args = append(source.args, args...)
		filters, args := compileResultPredicates(table, current.Columns, conditions, resultPredicateBuilder{mysqlConnector: cfg.ConnectorType, args: args})
		query := "SELECT " + strings.Join(columns, ", ") + " FROM " + source.text + mysqlWhere(append(scope, filters...)) +
			" ORDER BY " + strings.Join(order, ", ") + resultRowLimit(limit, false)
		rows, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return registered.failure(err)
		}
		defer rows.Close()
		values, dest := make([]any, len(fields)), make([]any, len(fields))
		for i := range values {
			dest[i] = &values[i]
		}
		types := resultNativeTypes(current.Columns)
		for count := 0; rows.Next(); count++ {
			if limit > 0 && count == limit {
				return ErrResultTableScanLimit
			}
			if err := rows.Scan(dest...); err != nil {
				return err
			}
			row := make(engine.RawRow, len(fields))
			for i, field := range fields {
				value, err := mysqlResultValue(values[i], field.Type, types[field.ColumnName] == "datetime")
				if err != nil {
					return err
				}
				row[field.ID] = value
			}
			if err := visit(row); err != nil {
				return err
			}
		}
		return registered.failure(rows.Err())
	})
}

func readMySQLValues(ctx context.Context, cfg Config, password string, registered ResultTable, table engine.Table, field engine.Field, orgs []string, page ResultValuePage) ([]any, error) {
	result := []any{}
	err := withMySQLResult(ctx, registered.session(cfg), password, func(q mysqlQueryer) error {
		current, source, err := currentMySQLResult(ctx, q, cfg, registered, table)
		if err != nil {
			return err
		}
		column := mysqlIdentifier(field.ColumnName)
		expression := column
		if field.Type == "string" {
			expression = mysqlTextExpression(column, cfg.ConnectorType)
		}
		scope, args := mysqlScope(table, orgs, cfg.ConnectorType)
		if page.Sample {
			scope = append(scope, column+" IS NOT NULL")
			if field.Type == "string" {
				scope = append(scope, "LENGTH("+column+") <= 4096")
			}
		}
		args = append(source.args, args...)
		query := "SELECT DISTINCT " + expression + " FROM " + source.text + mysqlWhere(scope) +
			" ORDER BY 1 LIMIT " + strconv.Itoa(page.Limit) + " OFFSET " + strconv.Itoa(page.Offset)
		rows, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return registered.failure(err)
		}
		defer rows.Close()
		wallClock := resultNativeTypes(current.Columns)[field.ColumnName] == "datetime"
		for rows.Next() {
			var raw any
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			value, err := mysqlResultValue(raw, field.Type, wallClock)
			if err == nil && field.Type == "string" && value != nil {
				var decoded []byte
				decoded, err = hex.DecodeString(value.(string))
				value = string(decoded)
			}
			if err != nil {
				return err
			}
			result = append(result, value)
		}
		return registered.failure(rows.Err())
	})
	return result, err
}

func mysqlResultValue(value any, kind string, wallClock bool) (any, error) {
	if value == nil {
		return nil, nil
	}
	text, ok := value.(string)
	if !ok {
		switch raw := value.(type) {
		case []byte:
			text = string(raw)
		case float32:
			text = strconv.FormatFloat(float64(raw), 'f', -1, 32)
		case float64:
			text = strconv.FormatFloat(raw, 'f', -1, 64)
		case time.Time:
			return normalizeSourceValue(raw, kind, wallClock), nil
		default:
			text = fmt.Sprint(raw)
		}
	}
	switch kind {
	case "integer":
		value, err := strconv.ParseInt(text, 10, 64)
		if errors.Is(err, strconv.ErrRange) {
			return text, nil
		}
		return value, err
	case "boolean":
		return strconv.ParseBool(text)
	case "timestamp":
		value, err := time.Parse(time.DateTime, text)
		if err != nil {
			return nil, err
		}
		return normalizeSourceValue(value, kind, wallClock), nil
	default:
		return text, nil
	}
}
