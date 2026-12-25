package datafusion

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// 本文件是两条编译路径共用的查询组装：公共表达式、分段执行与次序子句。

// MaxSQL 限制生成的查询长度。分子分母交叉相乘会重复引用子表达式，嵌套过深时改走现有引擎。
const MaxSQL = 256 << 10

// Order 是一个隐藏的次序列，列名为 o{序号}。
type Order struct{ Desc, NullsFirst bool }

// Direction 生成一个排序项的方向与空值位置。
func (o Order) Direction() string {
	text := " ASC"
	if o.Desc {
		text = " DESC"
	}
	if o.NullsFirst {
		return text + " NULLS FIRST"
	}
	return text + " NULLS LAST"
}

// Stage 是正式查询之前依次执行的一段。
//   - error：返回一个数，有值即停止。明细链用它表示最小的出错步骤序号；
//   - count：返回行数；
//   - values：返回一行整数，用于一次取回多个计数；
//   - table：把各条查询的结果依次写入同一张临时表 Name，返回行数。Limit 大于 0 时，超出即停止并报 Step。
type Stage struct {
	Kind  string   `json:"kind"`
	Step  int      `json:"step"`
	Limit int      `json:"limit,omitempty"`
	Name  string   `json:"name,omitempty"`
	SQL   []string `json:"sql"`
}

// Builder 顺序登记公共表达式与执行段。公共表达式第 k 个名为 s{k}，临时表第 k 张名为 x{k}。
type Builder struct {
	Stages []Stage
	ctes   []string
	tables int
	size   int
}

// reference 匹配公共表达式的名称。文本字面量中的相似内容只会让查询多带一段定义，不影响结果。
var reference = regexp.MustCompile(`\bs[0-9]+\b`)

// Query 在正文之前加上它直接或间接引用的公共表达式。
func (b *Builder) Query(body string) string {
	used := make([]bool, len(b.ctes))
	mark := func(text string) {
		for _, name := range reference.FindAllString(text, -1) {
			if k, err := strconv.Atoi(name[1:]); err == nil && k < len(used) {
				used[k] = true
			}
		}
	}
	mark(body)
	// 每段只引用编号更小的段，倒序一遍即可找全。
	for k := len(b.ctes) - 1; k >= 0; k-- {
		if used[k] {
			mark(b.ctes[k])
		}
	}
	var parts []string
	for k, text := range b.ctes {
		if used[k] {
			parts = append(parts, "s"+strconv.Itoa(k)+" AS ("+text+")")
		}
	}
	if len(parts) == 0 {
		return body
	}
	return "WITH " + strings.Join(parts, ",\n") + "\n" + body
}

// Emit 登记一个公共表达式并返回其名称。
func (b *Builder) Emit(body string) (string, error) {
	b.size += len(body)
	if b.size > MaxSQL {
		return "", No("查询过长")
	}
	b.ctes = append(b.ctes, body)
	return "s" + strconv.Itoa(len(b.ctes)-1), nil
}

// Stage 登记一段执行，返回其序号。
func (b *Builder) Stage(s Stage) int {
	b.Stages = append(b.Stages, s)
	return len(b.Stages) - 1
}

// Store 把若干查询的结果依次写入一张临时表，返回表名与段序号。各查询的列名与类型须相同。
func (b *Builder) Store(step, limit int, bodies ...string) (string, int) {
	name := "x" + strconv.Itoa(b.tables)
	b.tables++
	for i, body := range bodies {
		bodies[i] = b.Query(body)
	}
	return name, b.Stage(Stage{Kind: "table", Step: step, Limit: limit, Name: name, SQL: bodies})
}

// Check 核对各条查询的长度。more 为正式查询与附加查询。
func (b *Builder) Check(more ...string) error {
	for _, stage := range b.Stages {
		more = append(more, stage.SQL...)
	}
	if slices.ContainsFunc(more, func(text string) bool { return len(text) > MaxSQL }) {
		return No("查询过长")
	}
	return nil
}
