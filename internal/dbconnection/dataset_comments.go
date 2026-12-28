package dbconnection

import (
	"context"
	"database/sql/driver"
	"strings"
)

// DatasetComments 仅在生成业务定义时读取，注释不参与结构指纹，也不改变已登记的列类型或数据集版本。
type DatasetComments struct {
	Table   string
	Columns map[string]string
}

// DatasetComments 复用已登记的连接和只读事务，按模式与表名绑定查询系统目录，不读取业务行。
// 调用方只会把已授权且保留的字段注释带入草稿。
func (target ResultTarget) DatasetComments(ctx context.Context, password string, relation Relation) (DatasetComments, error) {
	cfg := target.config
	out := DatasetComments{Columns: map[string]string{}}
	if !BusinessConnector(cfg.ConnectorType) || !ValidIdentifier(relation.Table) {
		return out, ErrResultTableNotFound
	}
	if mysqlProtocol(cfg.ConnectorType) && relation.Schema == cfg.Database {
		err := withMySQLResult(ctx, cfg, password, func(q mysqlQueryer) error {
			rows, err := q.QueryContext(ctx, `SELECT c.column_name,COALESCE(c.column_comment,''),COALESCE(t.table_comment,'')
				FROM information_schema.columns c JOIN information_schema.tables t
				ON t.table_schema=c.table_schema AND t.table_name=c.table_name
				WHERE c.table_schema=? AND c.table_name=? AND t.table_type IN ('BASE TABLE','VIEW')`, relation.Schema, relation.Table)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var name, comment, title string
				if err := rows.Scan(&name, &comment, &title); err != nil {
					return err
				}
				out.Columns[name] = strings.TrimSpace(comment)
				out.Table = strings.TrimSpace(title)
			}
			return rows.Err()
		})
		return out, err
	}
	if cfg.ConnectorType == "oracle" && validOracleIdentifier(relation.Schema) && validOracleIdentifier(relation.Table) {
		err := withOracleResult(ctx, cfg, password, func(query oracleQuery) error {
			return query(`SELECT c.column_name,c.comments,t.comments FROM all_col_comments c JOIN all_tab_comments t
				ON c.owner=t.owner AND c.table_name=t.table_name
				WHERE c.owner=`+oracleCurrentSchema+` AND c.owner=:1 AND c.table_name=:2`,
				[]any{relation.Schema, relation.Table}, func(row []driver.Value) error {
					name, _ := row[0].(string)
					comment, _ := row[1].(string)
					title, _ := row[2].(string)
					out.Columns[name] = strings.TrimSpace(comment)
					out.Table = strings.TrimSpace(title)
					return nil
				})
		})
		return out, err
	}
	return out, ErrUnsupported
}
