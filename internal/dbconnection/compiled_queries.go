package dbconnection

import (
	"context"
	"database/sql/driver"
	"fmt"
	"rulehub/internal/engine"
	"strconv"
	"strings"
	"time"
)

// CompileAggregation 只从登记字典取标识符。算子和比较符来自枚举，所有筛选值独立绑定。
// 平均值传回总和与笔数，跨源运算在同一十进制引擎中完成。
func CompileAggregation(kind string, r ResultTable, t engine.Table, in engine.MeasureInput) (string, []any, error) {
	// 派生表达式及接口分月读取必须由已验证的 Go 路径处理，不能下推不完整的聚合。
	if in.Derive != nil || in.SplitMonthInput != "" {
		return "", nil, ErrUnsupported
	}
	if !BusinessConnector(kind) || !ValidIdentifier(r.Schema) {
		return "", nil, ErrUnsupported
	}
	quote := mysqlIdentifier
	limit := " LIMIT 501"
	if kind == "oracle" {
		quote = oracleIdentifier
		limit = " FETCH FIRST 501 ROWS ONLY"
	}
	if !ValidIdentifier(r.Table) || t.OrganizationFieldID != "" {
		return "", nil, ErrUnsupported
	}
	names := map[string]string{}
	for _, f := range t.Fields {
		if ValidIdentifier(f.ColumnName) && f.ID != "" {
			names[f.ID] = quote(f.ColumnName)
		}
	}
	for _, id := range in.FieldIDs() {
		if names[id] == "" {
			return "", nil, ErrResultTableChanged
		}
	}
	var group, conditions []string
	var args []any
	for _, id := range in.By {
		group = append(group, names[id])
	}
	if in.Month != "" {
		group = append(group, names[in.Month])
	}
	for i, p := range in.Where {
		op := map[string]string{"eq": "=", "ne": "<>", "lt": "<", "lte": "<=", "gt": ">", "gte": ">="}[p.Op]
		if op == "" {
			return "", nil, ErrUnsupported
		}
		bind := "?"
		if kind == "oracle" {
			bind = ":" + strconv.Itoa(i+1)
		}
		conditions = append(conditions, names[p.Field]+" "+op+" "+bind)
		args = append(args, p.Value)
	}
	col := names[in.Field]
	if in.Field == "" && in.Op == "count" {
		col = "*"
	}
	fn := map[string]string{"avg": "SUM", "sum": "SUM", "count": "COUNT", "min": "MIN", "max": "MAX", "unique": "MIN", "distinct": "COUNT"}[in.Op]
	if fn == "" || col == "" {
		return "", nil, ErrUnsupported
	}
	field := col
	if in.Op == "distinct" {
		field = "DISTINCT " + field
	}
	query := "SELECT " + strings.Join(append(group, fn+"("+field+")", "COUNT("+col+")", "COUNT(*)"), ", ") + " FROM " + quote(r.Schema) + "." + quote(r.Table)
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	if len(group) > 0 {
		query += " GROUP BY " + strings.Join(group, ", ")
	}
	return query + limit, args, nil
}

// rollupCell 统一两种驱动的十进制文本和日期，不经过浮点计算。
func rollupCell(v any) string {
	switch x := v.(type) {
	case []byte:
		return string(x)
	case time.Time:
		return x.Format("2006-01-02")
	}
	return fmt.Sprint(v)
}

// ReadRollups 在只读连接中先重新核对表定义和冻结语句，再执行当前数据集的分组。
// 任何缺值、越界或不完整的分组均阻断输出，不能用截断的集合做跨源计算。
func (target ResultTarget) ReadRollups(ctx context.Context, password string, r ResultTable, t engine.Table, blocks []engine.QueryBlock) (map[string][]engine.Rollup, error) {
	cfg := target.config
	// SQL 数据集没有可冻结的物理表，不参与下推汇总。
	if !BusinessConnector(cfg.ConnectorType) || r.Query != nil {
		return nil, ErrUnsupported
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	result := map[string][]engine.Rollup{}
	run := func(query oracleQuery) error {
		for _, b := range blocks {
			if b.Input == nil || b.Scoped {
				return ErrUnsupported
			}
			in := *b.Input
			sql, args, err := CompileAggregation(cfg.ConnectorType, r, t, in)
			if err != nil || sql != b.SQL {
				return ErrResultTableChanged
			}
			key := in.InputKey()
			result[key] = nil
			err = query(b.SQL, args, func(row []driver.Value) error {
				n := len(in.By)
				if in.Month != "" {
					n++
				}
				if len(row) != n+3 || len(result[key]) >= 500 {
					return ErrTrialMismatch
				}
				for _, v := range row {
					if v == nil {
						return ErrTrialMismatch
					}
				}
				count, e := strconv.Atoi(rollupCell(row[n+1]))
				if e != nil || count <= 0 || in.Op != "count" && in.Op != "distinct" && rollupCell(row[n+2]) != strconv.Itoa(count) {
					return ErrTrialMismatch
				}
				out := engine.Rollup{Count: count, Value: rollupCell(row[n])}
				for _, v := range row[:len(in.By)] {
					out.Keys = append(out.Keys, rollupCell(v))
				}
				if in.Month != "" {
					out.Month = rollupCell(row[n-1])
					if len(out.Month) >= 10 {
						out.Month = out.Month[:7]
					}
					if _, e = time.Parse("2006-01", out.Month); e != nil {
						return ErrTrialMismatch
					}
				}
				result[key] = append(result[key], out)
				return nil
			})
			if err != nil {
				return err
			}
		}
		return nil
	}
	var err error
	if cfg.ConnectorType == "oracle" {
		err = withOracleResult(ctx, cfg, password, func(q oracleQuery) error {
			if _, _, e := oracleResultRelation(q, nil, cfg, r, t); e != nil {
				return e
			}
			return run(q)
		})
	} else if mysqlProtocol(cfg.ConnectorType) {
		err = withMySQLResult(ctx, cfg, password, func(q mysqlQueryer) error {
			if _, _, e := currentMySQLResult(ctx, q, cfg, r, t); e != nil {
				return e
			}
			return run(func(sql string, args []any, visit func([]driver.Value) error) error {
				rows, e := q.QueryContext(ctx, sql, args...)
				if e != nil {
					return e
				}
				defer rows.Close()
				cols, e := rows.Columns()
				if e != nil {
					return e
				}
				values := make([]driver.Value, len(cols))
				dest := make([]any, len(cols))
				for i := range dest {
					dest[i] = &values[i]
				}
				for rows.Next() {
					if e = rows.Scan(dest...); e != nil {
						return e
					}
					if e = visit(values); e != nil {
						return e
					}
				}
				return rows.Err()
			})
		})
	} else {
		return nil, ErrUnsupported
	}
	return result, err
}
