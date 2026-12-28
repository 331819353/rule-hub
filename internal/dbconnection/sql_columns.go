package dbconnection

import (
	"context"
	"database/sql/driver"
	"slices"
	"strings"
)

// sqlColumnRef 是语句中对一列的引用。table 为空表示没有写明表名或别名。
type sqlColumnRef struct{ table, name string }

// sqlTableAlias 让列引用中的限定名对应到实际读取的表，下标指向 SQLText.tables。
type sqlTableAlias struct {
	name  string
	table int
}

// tableNames 列出语句中可用来限定列的名称：表名本身，以及紧随表名的别名。
func (q *SQLText) tableNames() []sqlTableAlias {
	var out []sqlTableAlias
	for i, t := range q.tables {
		out = append(out, sqlTableAlias{strings.ToLower(t.name), i})
		next := q.tableEnds[i] + 1
		if q.word(next, "AS") {
			next++
		}
		// 表名之后的保留字属于后续子句，不是别名。
		if q.name(next) && !q.word(next, "ON", "USING", "JOIN", "INNER", "LEFT", "RIGHT", "FULL", "CROSS", "NATURAL", "OUTER", "STRAIGHT_JOIN") &&
			!q.word(next, fromEnds[q.kind]...) {
			out = append(out, sqlTableAlias{strings.ToLower(q.tokens[next].name), i})
		}
	}
	return out
}

// columnRef 读取从 i 开始的列引用，返回其后的位置。不是列引用时第二个返回值等于 i。
func (q *SQLText) columnRef(i int) (sqlColumnRef, int) {
	if !q.name(i) {
		return sqlColumnRef{}, i
	}
	ref, end := sqlColumnRef{name: strings.ToLower(q.tokens[i].name)}, i+1
	for q.punct(end, ".") && q.name(end+1) {
		ref = sqlColumnRef{table: ref.name, name: strings.ToLower(q.tokens[end+1].name)}
		end += 2
	}
	return ref, end
}

// columnSources 收集各层 SELECT 的输出名称与来源列。只认直接取列，以及不改变业务含义的 SUM、MAX、MIN；
// 其余计算结果记为空引用，表示名称不能沿用来源列的注释。
func (q *SQLText) columnSources() map[string][]sqlColumnRef {
	out := map[string][]sqlColumnRef{}
	for i := range q.tokens {
		if !q.word(i, "SELECT") || q.punct(i-1, ".") {
			continue
		}
		depth, start := 0, i+1
		for j := start; j <= len(q.tokens); j++ {
			end := j == len(q.tokens) || depth == 0 && (q.punct(j, ")") || q.word(j, "FROM") || q.word(j, "UNION", "INTERSECT", "EXCEPT", "MINUS"))
			if end || depth == 0 && q.punct(j, ",") {
				q.selectItem(start, j, out)
				start = j + 1
			}
			if end {
				break
			}
			if q.punct(j, "(") {
				depth++
			} else if q.punct(j, ")") {
				depth--
			}
		}
	}
	return out
}

// selectItem 识别 [start, end) 中的一个输出项并登记其名称。
func (q *SQLText) selectItem(start, end int, out map[string][]sqlColumnRef) {
	for q.word(start, "DISTINCT", "ALL", "UNIQUE") {
		start++
	}
	ref, next := sqlColumnRef{}, start
	if q.word(start, "SUM", "MAX", "MIN") && q.punct(start+1, "(") {
		if inner, after := q.columnRef(start + 2); after > start+2 && q.punct(after, ")") {
			ref, next = inner, after+1
		}
	} else if inner, after := q.columnRef(start); !q.punct(after, "(") {
		ref, next = inner, after
	}
	if q.word(next, "AS") {
		next++
	}
	switch {
	case ref.name != "" && next == end && q.name(end-1):
		out[ref.name] = append(out[ref.name], ref)
	case ref.name != "" && next == end-1 && q.name(next):
		alias := strings.ToLower(q.tokens[next].name)
		out[alias] = append(out[alias], ref)
	case end-start > 1 && q.name(end-1) && !q.punct(end-2, "."):
		// 计算结果的别名：登记空引用，避免误用同名列的注释。
		alias := strings.ToLower(q.tokens[end-1].name)
		out[alias] = append(out[alias], sqlColumnRef{})
	}
}

// columnComment 沿别名与子查询找到输出列的来源，返回其注释。来源不唯一、注释不一致或属于计算结果时返回空文本。
func (q *SQLText) columnComment(output string, comments []map[string]string) string {
	names, sources := q.tableNames(), q.columnSources()
	found := map[string]bool{}
	visited := map[string]bool{}
	// direct 在指定的表中查找列；tables 为空时查找全部表。
	direct := func(column string, tables ...int) {
		for i, columns := range comments {
			if len(tables) > 0 && !slices.Contains(tables, i) {
				continue
			}
			if comment, ok := columns[column]; ok {
				found[comment] = true
			}
		}
	}
	var follow func(column string)
	follow = func(column string) {
		if visited[column] {
			return
		}
		visited[column] = true
		if len(sources[column]) == 0 {
			direct(column)
		}
		for _, ref := range sources[column] {
			var tables []int
			for _, n := range names {
				if ref.table != "" && n.name == ref.table && !slices.Contains(tables, n.table) {
					tables = append(tables, n.table)
				}
			}
			switch {
			case ref.name == "":
				found[""] = true
			case len(tables) > 0:
				direct(ref.name, tables...)
			case ref.table == "" && ref.name == column:
				direct(column)
			default:
				follow(ref.name)
			}
		}
	}
	follow(strings.ToLower(output))
	if len(found) != 1 {
		return ""
	}
	for comment := range found {
		return comment
	}
	return ""
}

// SQLColumnComments 读取语句所用各表的列注释，返回输出列对应的注释。只查询数据字典，不读取业务行。
// 调用前须已通过 DescribeSQL 核对语句，因此这里只涉及账号有权读取的业务表。
func (target ResultTarget) SQLColumnComments(ctx context.Context, password, text string, outputs []string) (map[string]string, error) {
	cfg := target.config
	parsed, err := ParseSQL(cfg.ConnectorType, text)
	if err != nil {
		return nil, err
	}
	comments := make([]map[string]string, len(parsed.tables))
	for i := range comments {
		comments[i] = map[string]string{}
	}
	switch {
	case len(comments) == 0:
	case mysqlProtocol(cfg.ConnectorType):
		if err = parsed.checkSpaces(cfg.Database); err != nil {
			return nil, err
		}
		err = withMySQLResult(ctx, cfg, password, func(q mysqlQueryer) error {
			for i, t := range parsed.tables {
				if t.schema == "" {
					t.schema = cfg.Database
				}
				if err := mysqlColumnComments(ctx, q, t, comments[i]); err != nil {
					return err
				}
			}
			return nil
		})
	case cfg.ConnectorType == "oracle":
		err = withOracleResult(ctx, cfg, password, func(query oracleQuery) error {
			for i, t := range parsed.tables {
				if err := query("SELECT column_name, comments FROM all_col_comments WHERE owner = NVL(:1, "+oracleCurrentSchema+") AND table_name = :2",
					[]any{t.schema, t.name}, func(row []driver.Value) error {
						name, _ := row[0].(string)
						comment, _ := row[1].(string)
						comments[i][strings.ToLower(name)] = strings.TrimSpace(comment)
						return nil
					}); err != nil {
					return err
				}
			}
			return nil
		})
	default:
		err = ErrUnsupported
	}
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, name := range outputs {
		if comment := parsed.columnComment(name, comments); comment != "" {
			out[name] = comment
		}
	}
	return out, nil
}

// mysqlColumnComments 读取一张表的列注释，列名统一为小写后登记。
func mysqlColumnComments(ctx context.Context, q mysqlQueryer, t sqlTable, out map[string]string) error {
	rows, err := q.QueryContext(ctx, `SELECT column_name, COALESCE(column_comment,'') FROM information_schema.columns
		WHERE table_schema = ? AND table_name = ?`, t.schema, t.name)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name, comment string
		if err := rows.Scan(&name, &comment); err != nil {
			return err
		}
		out[strings.ToLower(name)] = strings.TrimSpace(comment)
	}
	return rows.Err()
}
