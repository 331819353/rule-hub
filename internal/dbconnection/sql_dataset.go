package dbconnection

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-sql-driver/mysql"
	"github.com/sijms/go-ora/v2/network"

	"rulehub/internal/engine"
)

// sqlDatasetTimeout 是单次读取 SQL 数据集的上限。汇总语句通常比读取单表慢，不能沿用连接探测的时限。
const sqlDatasetTimeout = 60 * time.Second

const maxSQLListValues = 1000

// SQLQuery 让一条查询语句充当结果表的来源。登记时只保存语句，参数值由每次请求绑定，不写入目录。
type SQLQuery struct {
	Text   string              `json:"text"`
	Params map[string]SQLValue `json:"-"`
}

// SQLValue 是一个已经标准化的参数值。List 为真时在语句中展开成逗号分隔的多个绑定，用于 IN (:参数名)。
type SQLValue struct {
	Type   string
	List   bool
	Values []any
}

// sqlSource 是一次读取可直接使用的子查询和对应的绑定参数。
type sqlSource struct {
	text string
	args []any
}

// from 返回放在外层 FROM 之后的子查询。换行避免语句末尾的内容影响右括号。
func (s sqlSource) from() string { return "(" + s.text + "\n) rulehub_query" }

// compile 将参数位置替换为绑定占位符。同名参数每次出现都单独绑定，适用于按位置取值的驱动。
func (q *SQLText) compile(values map[string]SQLValue) (sqlSource, error) {
	var b strings.Builder
	var out sqlSource
	for i := 0; i < len(q.tokens); i++ {
		t := q.tokens[i]
		if i > 0 && q.separated(i) {
			b.WriteByte(' ')
		}
		if at, end, ok := q.hasAny(i); ok {
			value, given := values[q.tokens[at].name]
			if !given {
				return out, sqlErrorf("参数 %s 缺少取值", q.tokens[at].name)
			}
			text, args, err := q.expandAny(i+2, at-1, value, len(out.args)+1)
			if err != nil {
				return out, err
			}
			b.WriteString(text)
			out.args = append(out.args, args...)
			i = end
			continue
		}
		if t.kind != sqlParam {
			b.WriteString(t.text)
			continue
		}
		value, ok := values[t.name]
		if !ok || len(value.Values) == 0 {
			return out, sqlErrorf("参数 %s 缺少取值", t.name)
		}
		if len(value.Values) > maxSQLListValues || !value.List && len(value.Values) != 1 {
			return out, sqlErrorf("参数 %s 的取值过多，最多 %d 个", t.name, maxSQLListValues)
		}
		for n, v := range value.Values {
			if n > 0 {
				b.WriteString(", ")
			}
			bind, arg, err := q.bind(value.Type, v, len(out.args)+1)
			if err != nil {
				return out, sqlErrorf("参数 %s 的取值与类型不符", t.name)
			}
			b.WriteString(bind)
			if arg != nil {
				out.args = append(out.args, arg)
			}
		}
	}
	out.text = b.String()
	return out, nil
}

// separated 判断两个词法单元之间是否需要空格。标点之间保持紧邻，避免拆开 <=、|| 等运算符；
// 减号例外，相邻的两个减号会变成注释。函数名与左括号也保持紧邻，MySQL 要求内置函数如此书写。
func (q *SQLText) separated(i int) bool {
	a, b := q.tokens[i-1], q.tokens[i]
	if a.kind == sqlPunct && b.kind == sqlPunct {
		return a.text == "-" || a.text == "/" || b.text == "*" && a.text != "." && a.text != "("
	}
	return !(b.kind == sqlPunct && (b.text == "(" && a.kind == sqlWord || b.text == ".") || a.kind == sqlPunct && a.text == ".")
}

// bind 按类型生成占位符与驱动参数。布尔值只会写成固定的 TRUE 或 FALSE，不需要绑定。
func (q *SQLText) bind(kind string, value any, index int) (string, any, error) {
	mark := "?"
	if q.kind == "oracle" {
		mark = ":" + strconv.Itoa(index)
	}
	invalid := errors.New("invalid sql argument")
	switch kind {
	case "integer":
		n, ok := value.(int64)
		if !ok {
			return "", nil, invalid
		}
		return mark, n, nil
	case "boolean":
		b, ok := value.(bool)
		if !ok {
			return "", nil, invalid
		}
		return strings.ToUpper(strconv.FormatBool(b)), nil, nil
	}
	text, ok := value.(string)
	if !ok || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return "", nil, invalid
	}
	oracle := q.kind == "oracle"
	switch kind {
	case "string":
		if oracle && text == "" {
			// Oracle 把空文本当作 NULL，驱动对空字符串的处理不一致，直接写成 NULL。
			return "NULL", nil, nil
		}
		return mark, text, nil
	case "decimal":
		integer, fraction, _ := strings.Cut(strings.TrimPrefix(text, "-"), ".")
		if integer == "" || strings.Trim(integer+fraction, "0123456789") != "" || len(integer)+len(fraction) > 38 {
			return "", nil, invalid
		}
		if oracle {
			format := strings.Repeat("9", len(integer))
			if fraction != "" {
				format += "D" + strings.Repeat("9", len(fraction))
			}
			return "TO_NUMBER(" + mark + ", '" + format + "', 'NLS_NUMERIC_CHARACTERS=''.,''')", text, nil
		}
		if len(fraction) > 30 {
			return "", nil, invalid
		}
		return "CAST(? AS DECIMAL(38," + strconv.Itoa(len(fraction)) + "))", text, nil
	case "date":
		if _, err := time.Parse(time.DateOnly, text); err != nil {
			return "", nil, invalid
		}
		if oracle {
			return "TO_DATE(" + mark + ", 'YYYY-MM-DD')", text, nil
		}
		return "CAST(? AS DATE)", text, nil
	case "timestamp":
		at, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			return "", nil, invalid
		}
		// 与登记表一致，不带时区的时间列按平台业务时区理解。
		local := at.In(engine.TimestampLocation(""))
		if oracle {
			bind, arg := oracleTimestampArgument(mark, "TIMESTAMP", at)
			if bind == "" {
				return "", nil, invalid
			}
			return bind, arg, nil
		}
		return "CAST(? AS DATETIME)", local.Format(time.DateTime), nil
	}
	return "", nil, invalid
}

// prepareSQL 解析已登记的语句并绑定本次参数。每次执行都重新检查，旧登记不能绕过后来收紧的规则。
func prepareSQL(cfg Config, query SQLQuery) (*SQLText, sqlSource, error) {
	parsed, err := ParseSQL(cfg.ConnectorType, query.Text)
	if err != nil {
		return nil, sqlSource{}, err
	}
	// 后续的表与权限检查针对实际执行的语句，因此返回去掉可选条件后的结果。
	if parsed, err = parsed.reduce(query.Params); err != nil {
		return nil, sqlSource{}, err
	}
	source, err := parsed.compile(query.Params)
	return parsed, source, err
}

// session 为 SQL 数据集放宽读取时限，登记表沿用原有设置。
func (r ResultTable) session(cfg Config) Config {
	if r.Query != nil {
		cfg.readTimeout = sqlDatasetTimeout
	}
	return cfg
}

// failure 只解释作者自己写的语句，登记表的读取错误保持原样，由上层统一处理。
func (r ResultTable) failure(err error) error {
	if r.Query == nil {
		return err
	}
	return sqlFailure(err)
}

// sqlSessionParams 让语句中的当前日期、时间列与参数都按平台业务时区计算，并由数据库自行终止超时的语句。
func sqlSessionParams(cfg Config) map[string]string {
	params := map[string]string{"time_zone": "'" + time.Now().In(engine.TimestampLocation("")).Format("-07:00") + "'"}
	if cfg.ConnectorType == "mysql" {
		params["max_execution_time"] = strconv.FormatInt(cfg.readTimeout.Milliseconds(), 10)
	} else {
		params["query_timeout"] = strconv.Itoa(int(cfg.readTimeout.Seconds()))
	}
	return params
}

// DescribeSQL 以空结果执行一次语句，读取输出列名与类型。语句不返回任何业务数据。
func (target ResultTarget) DescribeSQL(ctx context.Context, password string, query SQLQuery) (ResultTable, error) {
	registered := ResultTable{Query: &query}
	cfg := registered.session(target.config)
	var result ResultTable
	var err error
	switch {
	case mysqlProtocol(cfg.ConnectorType):
		err = withMySQLResult(ctx, cfg, password, func(q mysqlQueryer) (err error) {
			result, _, err = describeMySQLQuery(ctx, q, cfg, registered)
			return err
		})
	case cfg.ConnectorType == "oracle":
		err = withOracleSession(ctx, cfg, password, func(query oracleQuery, describe oracleDescribe) (err error) {
			result, _, err = describeOracleQuery(query, describe, cfg, registered)
			return err
		})
	default:
		err = ErrUnsupported
	}
	return result, err
}

// sqlResult 将输出列转换为结果表定义。没有主键可用，沿用无唯一键结果表的排序方式。
func sqlResult(registered ResultTable, names []string, column func(i int) (kind, native string)) (ResultTable, error) {
	result := ResultTable{Query: registered.Query, Columns: []ResultColumn{}, NonUniqueKey: true}
	for i, name := range names {
		if !validOracleIdentifier(name) || strings.ContainsAny(name, "()'") {
			return result, sqlErrorf("第 %d 列“%s”是计算结果，请用 AS 指定列名", i+1, name)
		}
		if slices.ContainsFunc(result.Columns, func(c ResultColumn) bool { return strings.EqualFold(c.Name, name) }) {
			return result, sqlErrorf("输出列“%s”重复，请用 AS 指定不同的列名", name)
		}
		kind, native := column(i)
		if kind == "" {
			return result, sqlErrorf("输出列“%s”的类型 %s 暂不支持，请用 CAST 转换为文本、数字或日期", name, native)
		}
		result.Columns = append(result.Columns, ResultColumn{Name: name, Type: kind, Nullable: true, nativeType: native})
	}
	if len(result.Columns) == 0 {
		return result, sqlErrorf("语句没有输出列")
	}
	result.SortKey = fallbackSortKey(result.Columns)
	return result, nil
}

// describeMySQLQuery 检查语句并读取输出结构，同时返回可直接用于后续查询的来源。
func describeMySQLQuery(ctx context.Context, q mysqlQueryer, cfg Config, registered ResultTable) (ResultTable, sqlSource, error) {
	parsed, source, err := prepareSQL(cfg, *registered.Query)
	if err == nil {
		err = parsed.checkSpaces(cfg.Database)
	}
	if err != nil {
		return ResultTable{}, source, err
	}
	rows, err := q.QueryContext(ctx, "SELECT * FROM "+source.from()+" LIMIT 0", source.args...)
	if err != nil {
		return ResultTable{}, source, sqlFailure(err)
	}
	defer rows.Close()
	types, err := rows.ColumnTypes()
	if err != nil {
		return ResultTable{}, source, err
	}
	names := make([]string, len(types))
	for i, t := range types {
		names[i] = t.Name()
	}
	result, err := sqlResult(registered, names, func(i int) (string, string) { return mysqlQueryType(types[i]) })
	if err == nil {
		err = sqlFailure(rows.Err())
	}
	return result, source, err
}

// mysqlQueryType 将驱动报告的类型名换成登记表使用的写法。结果集不含显示宽度，TINYINT 统一视为整数。
func mysqlQueryType(t *sql.ColumnType) (string, string) {
	native := strings.ToLower(strings.TrimPrefix(t.DatabaseTypeName(), "UNSIGNED "))
	switch native {
	case "year":
		return "integer", native
	case "timestamp":
		// 会话已使用业务时区，TIMESTAMP 列返回的也是当地时间，与 DATETIME 同样处理。
		native = "datetime"
	}
	return mysqlResultType(native, ""), native
}

// describeOracleQuery 先逐一确认语句读取的表，再读取输出结构。未限定的名称必须在当前 Schema 中，
// 否则可能经公共同义词指向系统视图；写明 Schema 的名称可指向账号有权读取的其他业务 Schema，
// Oracle 自带的 Schema 以数据字典的 oracle_maintained 标记识别并拒绝。
func describeOracleQuery(query oracleQuery, describe oracleDescribe, cfg Config, registered ResultTable) (ResultTable, sqlSource, error) {
	parsed, source, err := prepareSQL(cfg, *registered.Query)
	if err != nil {
		return ResultTable{}, source, err
	}
	var schema string
	if err = query("SELECT "+oracleCurrentSchema+" FROM DUAL", nil, func(row []driver.Value) error {
		schema, _ = row[0].(string)
		return nil
	}); err != nil {
		return ResultTable{}, source, err
	}
	if err = parsed.checkSpaces(schema); err != nil {
		return ResultTable{}, source, err
	}
	for _, table := range parsed.tables {
		owner, found := table.schema, false
		if owner == "" {
			owner = schema
		}
		if err = query(`SELECT object_id FROM all_objects WHERE owner = :1 AND object_name = :2
			AND object_type IN ('TABLE', 'VIEW', 'MATERIALIZED VIEW')
			AND (owner = `+oracleCurrentSchema+` OR owner IN (SELECT username FROM all_users WHERE oracle_maintained = 'N'))
			FETCH FIRST 1 ROWS ONLY`, []any{owner, table.name}, func([]driver.Value) error {
			found = true
			return nil
		}); err != nil {
			return ResultTable{}, source, err
		}
		if !found {
			if owner != schema {
				return ResultTable{}, source, sqlErrorf("没有找到表或视图“%s.%s”，请核对名称，并确认数据源账号有读取权限", owner, table.name)
			}
			return ResultTable{}, source, sqlErrorf("当前连接的 Schema 中没有表或视图“%s”，其他 Schema 的表请写作 SCHEMA.表名", table.name)
		}
	}
	types, err := describe("SELECT * FROM "+source.from()+" WHERE 1=0", source.args)
	if err != nil {
		return ResultTable{}, source, sqlFailure(err)
	}
	names := make([]string, len(types))
	for i, t := range types {
		names[i] = t.name
	}
	result, err := sqlResult(registered, names, func(i int) (string, string) {
		native := types[i].native
		return oracleResultType(native, types[i].precision, strconv.Itoa(types[i].scale)), native
	})
	return result, source, err
}

// oracleNativeType 将驱动的内部类型名换成数据字典的写法，后续的时间比较依赖这些名称判断时区。
func oracleNativeType(name string) string {
	switch name {
	case "NCHAR", "VARCHAR", "CHAR", "CHARZ":
		return "VARCHAR2"
	case "IBFloat", "IBDouble", "BFloat", "BDouble":
		return "FLOAT"
	case "TimeStampDTY":
		return "TIMESTAMP"
	case "TimeStampTZ_DTY", "TimeStampTZ":
		return "TIMESTAMP WITH TIME ZONE"
	case "TimeStampLTZ_DTY", "TimeStampeLTZ":
		return "TIMESTAMP WITH LOCAL TIME ZONE"
	case "OCIClobLocator":
		return "CLOB"
	case "OCIBlobLocator":
		return "BLOB"
	case "TNSType(252)":
		return "BOOLEAN"
	}
	return name
}

// sqlFailure 将数据库对语句的反馈转给作者。权限与登录类错误可能带有账号和主机，只给出概括说明。
func sqlFailure(err error) error {
	var my *mysql.MySQLError
	var ora *network.OracleError
	switch {
	case errors.As(err, &my):
		switch my.Number {
		case 1044, 1045, 1142, 1143, 1227, 1370:
			return sqlErrorf("当前连接没有执行该语句所需的权限")
		case 3024:
			return sqlErrorf("语句执行超过 %d 秒，请缩小数据范围或优化语句", int(sqlDatasetTimeout.Seconds()))
		}
		return sqlErrorf("数据库返回：%s", clipSQLMessage(my.Message))
	case errors.As(err, &ora):
		// 驱动附加的位置按包装后的语句计算，与作者看到的语句对不上，因此去掉。
		message, _, _ := strings.Cut(ora.Error(), " error occur at position")
		return sqlErrorf("数据库返回：%s", clipSQLMessage(message))
	}
	return err
}

func clipSQLMessage(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if runes := []rune(text); len(runes) > 400 {
		return string(runes[:400]) + "…"
	}
	return text
}
