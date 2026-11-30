package dbconnection

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/engine"
)

type OracleBudgetColumns struct {
	Period, Channel, Actual, Budget, Through string
	Monthly                                  bool
}

// BudgetAggregate uses integer cents and basis points so that the Oracle
// driver, JavaScript and JSON transport never round through binary floats.
type BudgetAggregate struct {
	Period     string  `json:"period"`
	Channel    string  `json:"channel"`
	Rows       int     `json:"rows"`
	Actual     string  `json:"actualCents"`
	Budget     string  `json:"budgetCents"`
	Gap        string  `json:"gapCents"`
	Attainment *string `json:"attainmentBps"`
	Through    string  `json:"through"`
}

type OracleBudgetRow struct {
	Period  string `json:"period"`
	Channel string `json:"channel"`
	Actual  string `json:"actualCents"`
	Budget  string `json:"budgetCents"`
	Through string `json:"through"`
}

const OracleBudgetBatchSize = 50

func (target ResultTarget) RecalculateOracleBudgetBatches(ctx context.Context, password string, registered ResultTable,
	table engine.Table, orgs []string, columns OracleBudgetColumns, keys [][]any, observed []OracleBudgetRow, visit func([]BudgetAggregate) error) error {
	for _, name := range []string{columns.Period, columns.Channel, columns.Actual, columns.Budget} {
		if !validOracleIdentifier(name) {
			return ErrResultTableChanged
		}
	}
	if columns.Through != "" && !validOracleIdentifier(columns.Through) {
		return ErrResultTableChanged
	}
	periodFormat := "YYYY-MM-DD"
	if columns.Monthly {
		periodFormat = "YYYY-MM"
	}
	if len(observed) != len(keys) {
		return ErrOracleBudgetSample
	}
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		id, err := json.Marshal(key)
		if err != nil || seen[string(id)] {
			return ErrOracleBudgetSample
		}
		seen[string(id)] = true
	}
	// Read all checked groups for this source page in a single read-only
	// transaction. Its snapshot may differ from the original source cursor.
	// The key and its projected budget values must still match together.
	return withOracleResult(ctx, target.config, password, func(query oracleQuery) error {
		relation, current, err := oracleResultRelation(query, registered, table)
		if err != nil {
			return err
		}
		types := resultNativeTypes(current.Columns)
		period := oracleBudgetCalendarLabel(columns.Period, types[columns.Period], periodFormat)
		through := "CAST(NULL AS VARCHAR2(10))"
		if columns.Through != "" {
			through = oracleBudgetCalendarLabel(columns.Through, types[columns.Through], "YYYY-MM-DD")
		}
		scope, orgArgs := oracleOrganizationScope(table, orgs)
		for start := 0; start < len(keys); start += OracleBudgetBatchSize {
			end := min(start+OracleBudgetBatchSize, len(keys))
			batch := keys[start:end]
			matches, args, err := oracleBudgetObservations(registered, table, types, columns, period, through, batch, observed[start:end], slices.Clone(orgArgs))
			if err != nil {
				return err
			}
			groups, err := readOracleBudgetBatch(query, relation, columns, period, through, scope+" AND "+matches, args, len(batch))
			if err != nil {
				return err
			}
			if err := visit(groups); err != nil {
				return err
			}
		}
		return nil
	})
}

// Matching both key and value rejects compensating changes to different rows
// in the same group that a group total alone would fail to detect.
func oracleBudgetObservations(registered ResultTable, table engine.Table, types map[string]string, columns OracleBudgetColumns,
	period, through string, keys [][]any, observed []OracleBudgetRow, args []any) (string, []any, error) {
	if len(keys) == 0 || len(keys) != len(observed) || len(keys) > OracleBudgetBatchSize {
		return "", nil, ErrOracleBudgetSample
	}
	matches := make([]string, len(keys))
	bind := func(value string) string {
		args = append(args, value)
		return ":" + strconv.Itoa(len(args))
	}
	for i, row := range observed {
		key, withKey, err := oracleBudgetKeys(registered, table, types, keys[i:i+1], args)
		if err != nil {
			return "", nil, err
		}
		args = withKey
		terms := []string{key, period + " = " + bind(row.Period), oracleIdentifier(columns.Channel) + " = " + bind(row.Channel),
			oracleIdentifier(columns.Actual) + " * 100 = TO_NUMBER(" + bind(row.Actual) + ")",
			oracleIdentifier(columns.Budget) + " * 100 = TO_NUMBER(" + bind(row.Budget) + ")"}
		if row.Through == "" {
			terms = append(terms, through+" IS NULL")
		} else {
			terms = append(terms, through+" = "+bind(row.Through))
		}
		matches[i] = "(" + strings.Join(terms, " AND ") + ")"
	}
	return "(" + strings.Join(matches, " OR ") + ")", args, nil
}

func oracleBudgetCalendarLabel(column, nativeType, format string) string {
	expression := oracleIdentifier(column)
	if oracleZonedTimestamp(nativeType) {
		expression = "(" + expression + " AT TIME ZONE '" + engine.DefaultTimestampTimeZone + "')"
	}
	return "TO_CHAR(" + expression + ", '" + format + "')"
}

func readOracleBudgetBatch(query oracleQuery, relation string, columns OracleBudgetColumns, period, through, where string,
	args []any, count int) ([]BudgetAggregate, error) {
	var aggregates []BudgetAggregate
	totalSeen := false
	const integer = "'FM999999999999999999999999999999999999990'"
	sql := "WITH selected AS (SELECT " + period + " AS period_label, " + oracleIdentifier(columns.Channel) + " AS channel_label, " +
		oracleIdentifier(columns.Actual) + " AS actual_amount, " + oracleIdentifier(columns.Budget) +
		" AS budget_amount, " + through + " AS through_date FROM " + relation + " WHERE " + where + `)
			SELECT period_label, channel_label, COUNT(*),
				TO_CHAR(SUM(actual_amount) * 100, ` + integer + `),
				TO_CHAR(SUM(budget_amount) * 100, ` + integer + `),
				TO_CHAR((SUM(actual_amount) - SUM(budget_amount)) * 100, ` + integer + `),
				TO_CHAR(ROUND(SUM(actual_amount) / NULLIF(SUM(budget_amount), 0) * 10000), ` + integer + `),
				MAX(through_date),
				COUNT(CASE WHEN actual_amount = ROUND(actual_amount, 2)
					AND budget_amount = ROUND(budget_amount, 2) AND period_label IS NOT NULL
					AND channel_label IS NOT NULL THEN 1 END)
			FROM selected GROUP BY GROUPING SETS ((), (period_label), (period_label, channel_label))`
	err := query(sql, args, func(row []driver.Value) error {
		n, err := strconv.Atoi(oracleBudgetValue(row[2]))
		if err != nil || n == 0 || oracleBudgetValue(row[2]) != oracleBudgetValue(row[8]) {
			return ErrOracleBudgetSample
		}
		result := BudgetAggregate{Period: oracleBudgetValue(row[0]), Channel: oracleBudgetValue(row[1]),
			Rows: n, Actual: oracleBudgetValue(row[3]), Budget: oracleBudgetValue(row[4]),
			Gap: oracleBudgetValue(row[5]), Through: oracleBudgetValue(row[7])}
		if row[6] != nil {
			rate := oracleBudgetValue(row[6])
			if !oracleBudgetInteger.MatchString(rate) {
				return ErrOracleBudgetSample
			}
			result.Attainment = &rate
		}
		if (result.Period == "" && n != count) || !oracleBudgetInteger.MatchString(result.Actual) ||
			!oracleBudgetInteger.MatchString(result.Budget) || !oracleBudgetInteger.MatchString(result.Gap) {
			return ErrOracleBudgetSample
		}
		totalSeen = totalSeen || result.Period == ""
		aggregates = append(aggregates, result)
		return nil
	})
	if err == nil && !totalSeen {
		err = ErrOracleBudgetSample
	}
	return aggregates, err
}

var ErrOracleBudgetSample = errors.New("Oracle budget sample changed or contains unsupported values")
var oracleBudgetInteger = regexp.MustCompile(`^(?:0|-?[1-9][0-9]{0,37})$`)

func oracleBudgetValue(value driver.Value) string {
	switch v := value.(type) {
	case nil:
		return ""
	case []byte:
		return string(v)
	default:
		return fmt.Sprint(v)
	}
}

func oracleBudgetKeys(registered ResultTable, table engine.Table, nativeTypes map[string]string, keys [][]any, args []any) (string, []any, error) {
	if len(keys) == 0 || len(keys) > OracleBudgetBatchSize || len(registered.SortKey) == 0 || len(table.SortKeyFieldIDs) != len(registered.SortKey) {
		return "", nil, ErrOracleBudgetSample
	}
	fields := make(map[string]engine.Field, len(table.Fields))
	for _, field := range table.Fields {
		fields[field.ID] = field
	}
	clauses := make([]string, 0, len(keys))
	for _, key := range keys {
		if len(key) != len(registered.SortKey) {
			return "", nil, ErrOracleBudgetSample
		}
		terms := make([]string, 0, len(key))
		for i, value := range key {
			field := fields[table.SortKeyFieldIDs[i]]
			if field.ColumnName != registered.SortKey[i] || !validOracleIdentifier(field.ColumnName) || value == nil {
				return "", nil, ErrOracleBudgetSample
			}
			column := oracleIdentifier(field.ColumnName)
			bind := ":" + strconv.Itoa(len(args)+1)
			switch field.Type {
			case "date", "timestamp":
				at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(value))
				if field.Type == "date" {
					at, err = time.ParseInLocation(time.DateOnly, fmt.Sprint(value), engine.TimestampLocation(""))
				}
				if err != nil {
					return "", nil, ErrOracleBudgetSample
				}
				bind, value = oracleTimestampArgument(bind, nativeTypes[field.ColumnName], at)
				if bind == "" {
					return "", nil, ErrOracleBudgetSample
				}
			case "string":
				column, bind = oracleBinaryOrder(column), oracleBinaryOrder("CAST("+bind+" AS VARCHAR2(4000))")
			case "integer":
			default:
				return "", nil, ErrOracleBudgetSample
			}
			terms = append(terms, column+" = "+bind)
			args = append(args, value)
		}
		clauses = append(clauses, "("+strings.Join(terms, " AND ")+")")
	}
	return "(" + strings.Join(clauses, " OR ") + ")", args, nil
}
