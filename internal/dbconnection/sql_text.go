package dbconnection

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxSQLBytes 限制一条数据集语句的长度，避免目录状态被超长文本撑大。
const MaxSQLBytes = 64 << 10

// SQLError 是可以直接展示给语句作者的问题，只描述语句本身，不含连接地址与账号。
type SQLError struct{ Message string }

func (e *SQLError) Error() string { return e.Message }

func sqlErrorf(format string, args ...any) error {
	return &SQLError{Message: fmt.Sprintf(format, args...)}
}

type sqlTokenKind int

const (
	sqlWord    sqlTokenKind = iota // 未加引号的标识符或关键字
	sqlQuoted                      // 加引号的标识符，永远不是关键字
	sqlLiteral                     // 字符串或数字
	sqlParam                       // :参数名
	sqlPunct                       // 单个标点
)

// sqlToken 保存一个词法单元。word 是比较关键字用的大写形式，name 是标识符去引号后的名称。
type sqlToken struct {
	kind sqlTokenKind
	text string
	word string
	name string
}

// sqlTable 是语句直接读取的一张表。schema 为空表示未加限定。
type sqlTable struct{ schema, name string }

// SQLText 是通过静态检查的查询语句。执行文本由词法单元重新拼成，注释不会送到数据库，
// 参数位置单独保存，任何参数值都只能经绑定传入，不会拼进语句。
type SQLText struct {
	kind   string
	tokens []sqlToken
	tables []sqlTable
	// tableEnds 是各表名最后一个词的位置，与 tables 一一对应，用来找到其后的别名。
	tableEnds []int
	params    []string
	// blocks 是用 [[AND …]] 标出的可选条件，缺少其中任一参数时整段去掉。
	blocks []sqlBlock
}

// Parameters 按首次出现的顺序列出语句引用的参数名。
func (q *SQLText) Parameters() []string { return slices.Clone(q.params) }

// ListParameter 判断参数是否单独写在 IN (:名称) 或 HAS_ANY(字段, :名称) 中，供首次识别时默认按清单取值。
func (q *SQLText) ListParameter(name string) bool {
	for i, t := range q.tokens {
		if at, _, ok := q.hasAny(i); ok && q.tokens[at].name == name {
			return true
		}
		if t.kind == sqlParam && t.name == name && i >= 2 && q.punct(i-1, "(") && q.word(i-2, "IN") && q.punct(i+1, ")") {
			return true
		}
	}
	return false
}

// Tables 按出现顺序列出语句读取的表名，不含库名。
func (q *SQLText) Tables() []string {
	names := make([]string, len(q.tables))
	for i, t := range q.tables {
		names[i] = t.name
	}
	return names
}

// ParseSQL 解析一条只读查询并收集它读取的表。数据源可能使用权限较大的账号，因此在只读事务之外，
// 还要在送往数据库前拒绝多语句、写入、锁、外部文件访问，以及系统对象的引用。
// 无法确认含义的写法一律拒绝，不做猜测。
func ParseSQL(kind, text string) (*SQLText, error) {
	if sharedPorts[kind] == 0 {
		return nil, sqlErrorf("该数据源不支持 SQL 数据集")
	}
	if strings.TrimSpace(text) == "" {
		return nil, sqlErrorf("请填写 SQL 语句")
	}
	if len(text) > MaxSQLBytes {
		return nil, sqlErrorf("SQL 语句不能超过 %d KB", MaxSQLBytes>>10)
	}
	tokens, err := scanSQL(kind, text)
	if err != nil {
		return nil, err
	}
	// 只允许末尾保留分号，中间出现分号说明包含多条语句。
	for len(tokens) > 0 && tokens[len(tokens)-1].text == ";" && tokens[len(tokens)-1].kind == sqlPunct {
		tokens = tokens[:len(tokens)-1]
	}
	tokens, blocks, err := optionalBlocks(tokens)
	if err != nil {
		return nil, err
	}
	q := &SQLText{kind: kind, tokens: tokens, blocks: blocks}
	if err := q.check(); err != nil {
		return nil, err
	}
	return q, nil
}

// check 收集参数与表，并执行全部静态检查。去掉可选条件后的语句也须重新经过这里才能执行。
func (q *SQLText) check() error {
	for _, t := range q.tokens {
		if t.kind == sqlPunct && t.text == ";" {
			return sqlErrorf("只能填写一条查询语句")
		}
		if t.kind == sqlParam && !slices.Contains(q.params, t.name) {
			q.params = append(q.params, t.name)
		}
	}
	if err := q.checkCalls(); err != nil {
		return err
	}
	return q.collectTables()
}

// scanSQL 按方言切分语句。字符串、引号标识符和注释的边界必须与数据库一致，
// 否则可以把受限内容藏在注释或字符串里，因此各方言的差异在这里逐项处理。
func scanSQL(kind, text string) ([]sqlToken, error) {
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return nil, sqlErrorf("SQL 语句包含无法识别的字符")
	}
	oracle := kind == "oracle"
	identQuote := byte('`')
	if oracle {
		identQuote = '"'
	}
	var out []sqlToken
	for i := 0; i < len(text); {
		c := text[i]
		rest := text[i:]
		switch {
		case c < utf8.RuneSelf && unicode.IsSpace(rune(c)):
			i++
		case strings.HasPrefix(rest, "--"):
			// MySQL 只在 -- 后有空白时视为注释，其他方言总是注释。要求空白可避免两种理解。
			if !oracle && len(rest) > 2 && !unicode.IsSpace(rune(rest[2])) {
				return nil, sqlErrorf("注释符号 -- 后请加一个空格")
			}
			i = lineEnd(text, i)
		case c == '#' && kind == "mysql":
			i = lineEnd(text, i)
		case strings.HasPrefix(rest, "/*"):
			// /*! 与 /*+ 会被数据库执行或当作提示，不属于普通注释。
			if len(rest) > 2 && (rest[2] == '!' || rest[2] == '+' || rest[2] == 'M' && len(rest) > 3 && rest[3] == '!') {
				return nil, sqlErrorf("不支持 /*! 或 /*+ 形式的可执行注释")
			}
			end := strings.Index(rest[2:], "*/")
			if end < 0 {
				return nil, sqlErrorf("注释没有结束，请补上 */")
			}
			i += end + 4
		case c == '\'' || c == '"' && !oracle:
			end, err := quotedEnd(text, i, c, !oracle)
			if err != nil {
				return nil, err
			}
			out = append(out, sqlToken{kind: sqlLiteral, text: text[i:end]})
			i = end
		case c == identQuote:
			end, err := quotedEnd(text, i, c, false)
			if err != nil {
				return nil, err
			}
			q := string(identQuote)
			name := strings.ReplaceAll(text[i+1:end-1], q+q, q)
			if !ValidIdentifier(name) {
				return nil, sqlErrorf("引号中的名称无效")
			}
			out = append(out, sqlToken{kind: sqlQuoted, text: text[i:end], name: name})
			i = end
		case c == ':':
			end := i + 1
			for end < len(text) && isASCIIName(text[end], end == i+1) {
				end++
			}
			if end == i+1 {
				return nil, sqlErrorf("冒号后需要参数名，参数写作 :参数名，以英文字母开头")
			}
			out = append(out, sqlToken{kind: sqlParam, text: text[i:end], name: text[i+1 : end]})
			i = end
		case c == '?':
			return nil, sqlErrorf("请使用 :参数名 声明参数，不支持问号占位符")
		case c == '@':
			return nil, sqlErrorf("不支持 @ 变量或数据库链接")
		case isDigit(c) || c == '.' && len(rest) > 1 && isDigit(rest[1]) && !afterName(out):
			end, err := numberEnd(text, i)
			if err != nil {
				return nil, err
			}
			out = append(out, sqlToken{kind: sqlLiteral, text: text[i:end]})
			i = end
		default:
			r, size := utf8.DecodeRuneInString(rest)
			if !unicode.IsLetter(r) && r != '_' {
				if r >= utf8.RuneSelf || !strings.ContainsRune("()+-*/%=<>!,.;|&^~[]{}", r) {
					return nil, sqlErrorf("第 %d 行包含不支持的字符“%c”，请检查是否误用了全角标点或空格", 1+strings.Count(text[:i], "\n"), r)
				}
				out = append(out, sqlToken{kind: sqlPunct, text: rest[:size]})
				i += size
				continue
			}
			end := i
			for end < len(text) {
				r, size := utf8.DecodeRuneInString(text[end:])
				if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '$' && !(oracle && r == '#') {
					break
				}
				end += size
			}
			word := text[i:end]
			upper := strings.ToUpper(word)
			// Oracle 的 q'[...]' 使用自定义分隔符，内部可直接包含单引号。
			if oracle && (upper == "Q" || upper == "NQ") && end < len(text) && text[end] == '\'' {
				stop, err := oracleQuoteEnd(text, end)
				if err != nil {
					return nil, err
				}
				out = append(out, sqlToken{kind: sqlLiteral, text: text[i:stop]})
				i = stop
				continue
			}
			name := word
			if oracle {
				name = upper
			}
			out = append(out, sqlToken{kind: sqlWord, text: word, word: upper, name: name})
			i = end
		}
	}
	return out, nil
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// isASCIIName 限定参数名的字符，与统一参数编码可用的字符一致，但不含会被当作减号的连字符。
func isASCIIName(c byte, first bool) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || !first && (isDigit(c) || c == '_')
}

func afterName(tokens []sqlToken) bool {
	return len(tokens) > 0 && (tokens[len(tokens)-1].kind == sqlWord || tokens[len(tokens)-1].kind == sqlQuoted)
}

func lineEnd(text string, i int) int {
	if n := strings.IndexByte(text[i:], '\n'); n >= 0 {
		return i + n
	}
	return len(text)
}

// quotedEnd 返回引号内容结束后的位置。重复引号表示引号本身，MySQL 系列还支持反斜线转义。
func quotedEnd(text string, i int, quote byte, backslash bool) (int, error) {
	for j := i + 1; j < len(text); j++ {
		switch {
		case backslash && text[j] == '\\':
			j++
		case text[j] == quote:
			if j+1 < len(text) && text[j+1] == quote {
				j++
				continue
			}
			return j + 1, nil
		}
	}
	return 0, sqlErrorf("引号没有成对出现")
}

func oracleQuoteEnd(text string, quote int) (int, error) {
	r, size := utf8.DecodeRuneInString(text[quote+1:])
	if size == 0 {
		return 0, sqlErrorf("引号没有成对出现")
	}
	closing := string(r)
	if pair := map[rune]string{'[': "]", '(': ")", '{': "}", '<': ">"}[r]; pair != "" {
		closing = pair
	}
	start := quote + 1 + size
	end := strings.Index(text[start:], closing+"'")
	if end < 0 {
		return 0, sqlErrorf("引号没有成对出现")
	}
	return start + end + len(closing) + 1, nil
}

// numberEnd 只接受普通十进制写法。数字后紧跟字母时各数据库的切分方式不同（例如 1.from），一律要求分开书写。
func numberEnd(text string, i int) (int, error) {
	digits := func() {
		for i < len(text) && isDigit(text[i]) {
			i++
		}
	}
	digits()
	if i < len(text) && text[i] == '.' {
		i++
		digits()
	}
	if i < len(text) && (text[i] == 'e' || text[i] == 'E') {
		j := i + 1
		if j < len(text) && (text[j] == '+' || text[j] == '-') {
			j++
		}
		if j < len(text) && isDigit(text[j]) {
			i = j
			digits()
		}
	}
	if r, _ := utf8.DecodeRuneInString(text[i:]); i < len(text) && (unicode.IsLetter(r) || r == '_' || r == '$' || r == '.') {
		return 0, sqlErrorf("数字后需要空格；以数字开头的名称请加引号")
	}
	return i, nil
}

// deniedSQLCalls 是会访问文件、占用锁、阻塞会话或发起网络请求的函数，只读事务不能阻止它们。
var deniedSQLCalls = []string{"LOAD_FILE", "SLEEP", "BENCHMARK", "GET_LOCK", "RELEASE_LOCK", "RELEASE_ALL_LOCKS", "IS_FREE_LOCK", "IS_USED_LOCK",
	"MASTER_POS_WAIT", "SOURCE_POS_WAIT", "WAIT_FOR_EXECUTED_GTID_SET", "WAIT_UNTIL_SQL_THREAD_AFTER_GTIDS",
	"FILES", "HTTP_REQUEST", "HTTPURITYPE", "DBURITYPE", "XDBURITYPE", "SYS_DBURIGEN"}

// deniedSQLOwners 是系统空间和内置程序包，用作限定名的前半段时拒绝。
var deniedSQLOwners = []string{"SYS", "SYSTEM", "XDB", "MDSYS", "CTXSYS", "HTP", "HTF", "URIFACTORY",
	"HTTPURITYPE", "DBURITYPE", "XDBURITYPE", "INFORMATION_SCHEMA", "PERFORMANCE_SCHEMA", "_STATISTICS_"}

var deniedSQLPrefixes = []string{"DBMS_", "UTL_", "OWA_", "APEX_", "CTX_", "SDO_", "ORDS_"}

func (q *SQLText) punct(i int, text string) bool {
	return i >= 0 && i < len(q.tokens) && q.tokens[i].kind == sqlPunct && q.tokens[i].text == text
}

func (q *SQLText) word(i int, words ...string) bool {
	return i >= 0 && i < len(q.tokens) && q.tokens[i].kind == sqlWord && slices.Contains(words, q.tokens[i].word)
}

func (q *SQLText) name(i int) bool {
	return i >= 0 && i < len(q.tokens) && (q.tokens[i].kind == sqlWord || q.tokens[i].kind == sqlQuoted)
}

// checkCalls 检查与表无关的限制：写入目标、锁、程序包和高风险函数。
func (q *SQLText) checkCalls() error {
	for i, t := range q.tokens {
		if !q.name(i) {
			continue
		}
		upper := strings.ToUpper(t.name)
		qualified := q.punct(i-1, ".")
		if !qualified {
			switch {
			case q.word(i, "INTO"):
				return sqlErrorf("只支持查询，不能使用 INTO 写出数据")
			case q.word(i, "TABLE"):
				return sqlErrorf("请使用 SELECT … FROM 读取数据，不支持 TABLE 写法")
			case q.word(i, "FOR") && q.word(i+1, "UPDATE", "SHARE"), q.word(i, "LOCK") && q.word(i+1, "IN"):
				return sqlErrorf("查询不能锁定数据，请去掉 FOR UPDATE 等锁定子句")
			}
		}
		if q.word(i, hasAnyCall) && !qualified && q.punct(i+1, "(") {
			if _, _, ok := q.hasAny(i); !ok {
				return sqlErrorf("HAS_ANY 须写作 HAS_ANY(字段名, :参数名)")
			}
			continue
		}
		if q.punct(i+1, "(") {
			// Oracle 的外连接标记 (+) 紧跟在列名之后，不是函数调用。
			if qualified && !(q.punct(i+2, "+") && q.punct(i+3, ")")) {
				return sqlErrorf("不支持调用程序包或存储函数“%s”", t.name)
			}
			if slices.Contains(deniedSQLCalls, upper) || strings.HasPrefix(upper, "INSPECT_") {
				return sqlErrorf("不支持使用函数 %s", upper)
			}
		}
		if q.punct(i+1, ".") && (slices.Contains(deniedSQLOwners, upper) ||
			slices.ContainsFunc(deniedSQLPrefixes, func(p string) bool { return strings.HasPrefix(upper, p) })) {
			return sqlErrorf("不能使用系统对象或程序包“%s”", t.name)
		}
	}
	return nil
}

// sqlFrame 对应一层括号。from 表示正处于 FROM 子句，expect 表示下一项必须是表或子查询。
type sqlFrame struct {
	selected, from, expect bool
	with, cte, recursive   bool
	visible                []string // 本层 WITH 已定义的名称
	define                 string   // 本层结束后向外层登记的 WITH 名称
}

// fromEnds 只列出各方言的保留字。非保留字可以充当表别名，若用来结束 FROM 会漏掉其后的表。
var fromEnds = map[string][]string{
	"mysql":     {"WHERE", "GROUP", "HAVING", "ORDER", "UNION", "INTERSECT", "EXCEPT", "LIMIT", "WINDOW"},
	"starrocks": {"WHERE", "GROUP", "HAVING", "ORDER", "UNION", "INTERSECT", "EXCEPT", "LIMIT"},
	"oracle":    {"WHERE", "GROUP", "HAVING", "ORDER", "UNION", "INTERSECT", "MINUS", "CONNECT", "START"},
}

// collectTables 逐层跟踪括号与 FROM 子句，列出语句读取的每一张表。
// WITH 名称按作用域登记，超出作用域的同名引用仍按实际表处理。
func (q *SQLText) collectTables() error {
	start := 0
	for q.punct(start, "(") {
		start++
	}
	if !q.word(start, "SELECT", "WITH") {
		return sqlErrorf("只支持以 SELECT 或 WITH 开头的查询语句")
	}
	stack := []*sqlFrame{{}}
	bodies := map[int]*sqlFrame{}
	for i := 0; i < len(q.tokens); i++ {
		top := stack[len(stack)-1]
		t := q.tokens[i]
		if t.kind == sqlPunct {
			switch t.text {
			case "(":
				next := bodies[i]
				if next == nil {
					// 等待表的位置出现括号，可能是子查询，也可能是带括号的关联，两者都继续检查。
					next = &sqlFrame{from: top.from && top.expect, expect: top.from && top.expect}
				}
				top.expect = false
				stack = append(stack, next)
				if len(stack) > 64 {
					return sqlErrorf("语句嵌套层级过深")
				}
			case ")":
				if len(stack) == 1 {
					return sqlErrorf("括号没有成对出现")
				}
				if top.expect || top.cte {
					return sqlErrorf("FROM 或 JOIN 后缺少表名")
				}
				stack = stack[:len(stack)-1]
				if top.define != "" {
					outer := stack[len(stack)-1]
					outer.visible = append(outer.visible, top.define)
				}
			case ",":
				if top.with {
					top.cte = true
				} else if top.from {
					top.expect = true
				}
			default:
				if top.expect {
					return sqlErrorf("FROM 或 JOIN 后需要表名或子查询")
				}
			}
			continue
		}
		if top.cte {
			if q.word(i, "RECURSIVE") && !top.recursive {
				top.recursive = true
				continue
			}
			body, columns, err := q.cteBody(i)
			if err != nil {
				return err
			}
			name := q.fold(t.name)
			frame := &sqlFrame{define: name}
			// 只有递归定义能在自身内引用，普通定义内的同名引用指向实际的表。
			if top.recursive || columns {
				frame.define = ""
				top.visible = append(top.visible, name)
			}
			bodies[body] = frame
			top.cte = false
			i = body - 1
			continue
		}
		switch {
		case q.word(i, "SELECT"):
			top.selected, top.from, top.expect, top.with = true, false, false, false
			continue
		// WITH 只在语句或括号开头才引出公用表，其余位置属于 WITH ROLLUP、WITH TIME ZONE 等写法。
		case q.word(i, "WITH") && (i == 0 || q.punct(i-1, "(")):
			top.with, top.cte, top.from, top.expect = true, true, false, false
			continue
		}
		// 公用表之后只能是查询，否则 WITH … DELETE 之类的写入会被当作普通词跳过。
		if top.with {
			return sqlErrorf("WITH 子句之后只能是 SELECT 查询")
		}
		if top.expect {
			if q.word(i, "LATERAL") {
				continue
			}
			last, err := q.readTable(i, stack)
			if err != nil {
				return err
			}
			top.expect = false
			i = last
			continue
		}
		if q.punct(i-1, ".") {
			continue
		}
		switch {
		case q.word(i, "FROM"):
			// IS DISTINCT FROM 是比较运算，不是 FROM 子句。函数内的 FROM 所在层没有 SELECT。
			if top.selected && !(q.word(i-1, "DISTINCT") && q.word(i-2, "IS", "NOT")) {
				top.from, top.expect = true, true
			}
		case q.word(i, "JOIN", "STRAIGHT_JOIN") && top.from, q.word(i, "APPLY") && q.word(i-1, "CROSS", "OUTER") && top.from:
			top.expect = true
		case top.selected && q.word(i, fromEnds[q.kind]...):
			top.from = false
		}
	}
	if len(stack) != 1 {
		return sqlErrorf("括号没有成对出现")
	}
	if stack[0].expect || stack[0].cte {
		return sqlErrorf("FROM 或 JOIN 后缺少表名")
	}
	return nil
}

// cteBody 定位“名称 [(列清单)] AS (”中定义体的左括号。
func (q *SQLText) cteBody(i int) (body int, columns bool, err error) {
	bad := sqlErrorf("WITH 子句应写作：名称 AS (SELECT …)")
	if !q.name(i) {
		return 0, false, bad
	}
	j := i + 1
	if q.punct(j, "(") {
		columns = true
		for j < len(q.tokens) && !q.punct(j, ")") {
			j++
		}
		j++
	}
	if !q.word(j, "AS") || !q.punct(j+1, "(") {
		return 0, false, bad
	}
	return j + 1, columns, nil
}

// fold 统一名称的比较方式。Oracle 未加引号的名称已转为大写，其余方言的别名不区分大小写。
func (q *SQLText) fold(name string) string {
	if q.kind == "oracle" {
		return name
	}
	return strings.ToLower(name)
}

// readTable 读取表名并返回其最后一个词的位置。限定名只能有一层，表函数只允许展开自身列的几种。
func (q *SQLText) readTable(i int, stack []*sqlFrame) (int, error) {
	if !q.name(i) {
		return 0, sqlErrorf("FROM 或 JOIN 后需要表名或子查询，不能使用参数或常量")
	}
	parts := []string{q.tokens[i].name}
	last := i
	for q.punct(last+1, ".") {
		if !q.name(last + 2) {
			return 0, sqlErrorf("表名“%s.”不完整", strings.Join(parts, "."))
		}
		last += 2
		parts = append(parts, q.tokens[last].name)
	}
	if q.punct(last+1, "(") {
		if len(parts) == 1 && q.word(i, "JSON_TABLE", "UNNEST", "GENERATE_SERIES") {
			return last, nil
		}
		return 0, sqlErrorf("不支持从表函数“%s”读取数据", strings.Join(parts, "."))
	}
	switch len(parts) {
	case 1:
		name := q.fold(parts[0])
		if strings.EqualFold(name, "dual") || slices.ContainsFunc(stack, func(f *sqlFrame) bool { return slices.Contains(f.visible, name) }) {
			return last, nil
		}
		q.tables, q.tableEnds = append(q.tables, sqlTable{name: parts[0]}), append(q.tableEnds, last)
	case 2:
		q.tables, q.tableEnds = append(q.tables, sqlTable{schema: parts[0], name: parts[1]}), append(q.tableEnds, last)
	default:
		return 0, sqlErrorf("表名“%s”的层级过多", strings.Join(parts, "."))
	}
	return last, nil
}

// checkSpaces 拒绝用库名或 Schema 限定的系统表。其他业务库与 Schema 不作限制，能否读取由数据库对连接账号的授权决定。
// space 是当前库名或 Schema，限定名与它相同时等同于未限定。
func (q *SQLText) checkSpaces(space string) error {
	for _, t := range q.tables {
		if t.schema != "" && t.schema != space && slices.Contains(systemSpaces, strings.ToUpper(t.schema)) {
			return sqlErrorf("不能读取系统库或系统 Schema 中的“%s.%s”", t.schema, t.name)
		}
	}
	return nil
}
