package dbconnection

import (
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"rulehub/internal/engine"
)

// resultPredicates compiles necessary conditions for the database. The engine
// also evaluates the original conditions after reading the surviving rows.
func resultPredicates(table engine.Table, columns []ResultColumn, conditions []engine.Condition, oracle bool, args []any) ([]string, []any) {
	return compileResultPredicates(table, columns, conditions, resultPredicateBuilder{oracle: oracle, args: args})
}

func compileResultPredicates(table engine.Table, columns []ResultColumn, conditions []engine.Condition, b resultPredicateBuilder) ([]string, []any) {
	if len(conditions) == 0 {
		return nil, b.args
	}
	b.fields = make(map[string]engine.Field, len(table.Fields))
	for _, field := range table.Fields {
		b.fields[field.ID] = field
	}
	b.types = resultNativeTypes(columns)
	var filters []string
	for _, condition := range conditions {
		if predicate, _ := b.condition(condition); predicate != "" {
			filters = append(filters, predicate)
		}
	}
	return filters, b.args
}

type resultPredicateBuilder struct {
	oracle         bool
	mysqlConnector string
	fields         map[string]engine.Field
	types          map[string]string
	args           []any
}

func (b *resultPredicateBuilder) condition(c engine.Condition) (sql string, complete bool) {
	start := len(b.args)
	if c.FieldID != "" {
		sql := b.leaf(c)
		if sql == "" {
			b.args = b.args[:start]
		}
		return sql, sql != ""
	}
	children, join := c.All, " AND "
	isAny := children == nil
	if isAny {
		children, join = c.Any, " OR "
	}
	terms := make([]string, 0, len(children))
	complete = true
	for _, child := range children {
		term, supported := b.condition(child)
		if !supported && isAny {
			b.args = b.args[:start]
			return "", false
		}
		complete = complete && supported
		if term != "" {
			terms = append(terms, term)
		}
	}
	if len(terms) == 0 {
		return "", false
	}
	return "(" + strings.Join(terms, join) + ")", complete
}

func (b *resultPredicateBuilder) leaf(c engine.Condition) string {
	field, ok := b.fields[c.FieldID]
	if !ok || c.Parameter != "" || c.RightFieldID != "" {
		return ""
	}
	column := pgx.Identifier{field.ColumnName}.Sanitize()
	if b.oracle {
		if !validOracleIdentifier(field.ColumnName) {
			return ""
		}
		column = oracleIdentifier(field.ColumnName)
	} else if b.mysqlConnector != "" {
		column = mysqlIdentifier(field.ColumnName)
	}
	switch c.Operator {
	case "isNull":
		return column + " IS NULL"
	case "isNotNull":
		return column + " IS NOT NULL"
	}
	values, operator := []any{c.Value}, ""
	switch c.Operator {
	case "eq":
		operator = " = "
	case "neq":
		operator = " <> "
	case "gt", "gte", "lt", "lte":
		if field.Type != "integer" && field.Type != "decimal" && field.Type != "date" && field.Type != "timestamp" &&
			!(field.Type == "string" && c.OrderedDateText) {
			return ""
		}
		operator = map[string]string{"gt": " > ", "gte": " >= ", "lt": " < ", "lte": " <= "}[c.Operator]
	case "in", "notIn":
		switch items := c.Value.(type) {
		case []any:
			values = items
		case []string:
			values = make([]any, len(items))
			for i, item := range items {
				values[i] = item
			}
		default:
			return ""
		}
		if len(values) == 0 {
			return ""
		}
	default:
		return ""
	}

	textColumn := column
	if c.DateTextLayout != "" {
		var parts []string
		for _, token := range []string{"2006", "01", "02"} {
			offset := strings.Index(c.DateTextLayout, token)
			if offset < 0 {
				return "" // Variable-width or named-month dates are compared after reading.
			}
			parts = append(parts, "SUBSTR("+column+", "+strconv.Itoa(utf8.RuneCountInString(c.DateTextLayout[:offset])+1)+", "+strconv.Itoa(len(token))+")")
		}
		if b.mysqlConnector != "" {
			textColumn = "CONCAT(" + strings.Join(parts, ", ") + ")"
		} else {
			textColumn = "(" + strings.Join(parts, " || ") + ")"
		}
		boundary, err := time.Parse(c.DateTextLayout, c.Value.(string))
		if err != nil {
			return ""
		}
		values[0] = boundary.Format("20060102")
	}

	binds := make([]string, 0, len(values))
	for _, value := range values {
		if s, text := value.(string); field.Type == "string" && text &&
			((b.oracle && s == "") || (!b.oracle && b.mysqlConnector == "" && (!utf8.ValidString(s) || strings.ContainsRune(s, 0)))) {
			// These strings cannot be stored as non-NULL text in this source.
			continue
		}
		bind := b.bind(field, value)
		if bind == "" {
			return ""
		}
		binds = append(binds, bind)
	}
	negative := c.Operator == "neq" || c.Operator == "notIn"
	if len(binds) == 0 {
		if negative {
			return column + " IS NOT NULL"
		}
		return "1=0"
	}
	expression := column
	if field.Type == "string" {
		if b.oracle {
			// The guard keeps RAW conversion inside Oracle's SQL size limit.
			// Longer source text goes through the engine's normal comparison.
			expression = "CASE WHEN LENGTHB(" + column + ") <= 500 THEN SYS.UTL_I18N.STRING_TO_RAW(" + textColumn + ", 'AL32UTF8') END"
		} else if b.mysqlConnector != "" {
			expression = mysqlTextExpression(textColumn, b.mysqlConnector)
		} else {
			expression = "(" + textColumn + `::text COLLATE "C")`
		}
	}
	var filter string
	if operator != "" {
		filter = expression + operator + binds[0]
	} else {
		in, join := " IN ", " OR "
		if negative {
			in, join = " NOT IN ", " AND "
		}
		var terms []string
		// Respect the IN-list limit in supported Oracle versions.
		for chunk := range slices.Chunk(binds, 1000) {
			terms = append(terms, expression+in+"("+strings.Join(chunk, ", ")+")")
		}
		filter = "(" + strings.Join(terms, join) + ")"
	}
	if b.oracle && field.Type == "string" {
		filter = "(" + filter + " OR LENGTHB(" + column + ") > 500)"
	}
	return filter
}

func (b *resultPredicateBuilder) bind(field engine.Field, value any) string {
	if len(b.args) >= 65535 {
		return ""
	}
	const parameter = "value"
	kind := field.Type
	normalized, err := engine.NormalizeParams([]engine.Parameter{{Name: parameter, Type: kind, Required: true}}, nil, map[string]any{parameter: value})
	if err != nil {
		return ""
	}
	value = normalized[parameter]
	if b.mysqlConnector != "" {
		bind, argument := mysqlResultArgument(b.mysqlConnector, kind, b.types[field.ColumnName], value)
		if bind != "" {
			b.args = append(b.args, argument)
		}
		return bind
	}
	index := strconv.Itoa(len(b.args) + 1)
	bind := "$" + index
	if b.oracle {
		bind = ":" + index
	}
	switch kind {
	case "string":
		if b.oracle {
			s := value.(string)
			if len(s) > 2000 || !utf8.ValidString(s) {
				return ""
			}
			value = []byte(s)
		} else {
			bind += "::text"
		}
	case "integer":
		if !b.oracle {
			bind += "::bigint"
		}
	case "decimal":
		text := value.(string)
		integer, fraction, _ := strings.Cut(strings.TrimPrefix(text, "-"), ".")
		if b.oracle {
			if len(integer)+len(fraction) > 38 {
				return ""
			}
			format := strings.Repeat("9", len(integer))
			if fraction != "" {
				format += "D" + strings.Repeat("9", len(fraction))
			}
			bind = "TO_NUMBER(" + bind + ", '" + format + "', 'NLS_NUMERIC_CHARACTERS=''.,''')"
		} else {
			if len(integer) > 131072 || len(fraction) > 16383 {
				return ""
			}
			// The parameter arrives as text and PostgreSQL parses it into an
			// exact numeric without changing the source column's SQL type.
			bind += "::text::numeric"
		}
	case "boolean":
		if b.oracle {
			bind = "CAST(" + bind + " AS BOOLEAN)"
		} else {
			bind += "::boolean"
		}
	case "date":
		if b.oracle {
			// Oracle DATE columns are represented as timestamps in the engine.
			return ""
		}
		at, err := time.Parse(time.DateOnly, value.(string))
		if err != nil {
			return ""
		}
		value = pgtype.Date{Time: at, Valid: true}
		bind += "::date"
	case "timestamp":
		at, err := time.Parse(time.RFC3339Nano, value.(string))
		if err != nil || at.Nanosecond()%1000 != 0 || b.oracle && at.Nanosecond() != 0 {
			// Avoid rounding the comparison boundary to the native precision.
			return ""
		}
		sourceType := b.types[field.ColumnName]
		if b.oracle {
			bind, value = oracleTimestampArgument(bind, sourceType, at)
			if bind == "" {
				return ""
			}
		} else {
			switch sourceType {
			case "timestamp":
				value = pgtype.Timestamp{Time: at.In(engine.TimestampLocation("")), Valid: true}
				bind += "::timestamp"
			case "timestamptz":
				value = pgtype.Timestamptz{Time: at.UTC(), Valid: true}
				bind += "::timestamptz"
			default:
				return ""
			}
		}
	default:
		return ""
	}
	b.args = append(b.args, value)
	return bind
}

func mysqlResultArgument(connector, kind, nativeType string, value any) (string, any) {
	switch kind {
	case "string":
		if !utf8.ValidString(value.(string)) {
			return "", nil
		}
		return mysqlTextExpression("?", connector), value
	case "integer", "boolean":
		return "?", value
	case "decimal":
		if nativeType != "decimal" && nativeType != "numeric" {
			return "", nil
		}
		precision, maxScale := 65, 30
		if connector == "starrocks" {
			precision, maxScale = 38, 38
		}
		integer, fraction, _ := strings.Cut(strings.TrimPrefix(value.(string), "-"), ".")
		scale := len(fraction)
		if scale > maxScale || len(strings.TrimLeft(integer, "0"))+scale > precision {
			return "", nil
		}
		return "CAST(? AS DECIMAL(" + strconv.Itoa(precision) + "," + strconv.Itoa(scale) + "))", value
	case "date":
		if connector == "mysql" && value.(string) < "1000-01-01" {
			return "", nil
		}
		return "CAST(? AS DATE)", value
	case "timestamp":
		at, err := time.Parse(time.RFC3339Nano, value.(string))
		if err != nil || at.Nanosecond()%1000 != 0 {
			return "", nil
		}
		at = at.UTC()
		if nativeType == "datetime" {
			at = at.In(engine.TimestampLocation(""))
		}
		if at.Year() < 1000 || at.Year() > 9999 {
			return "", nil
		}
		if connector == "starrocks" {
			if at.Nanosecond() != 0 {
				return "", nil
			}
			return "CAST(? AS DATETIME)", at.Format("2006-01-02 15:04:05")
		}
		return "CAST(? AS DATETIME(6))", at.Format("2006-01-02 15:04:05.000000")
	}
	return "", nil
}
