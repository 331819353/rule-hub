package engine

import (
	"context"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/datafusion"
)

// 本文件把已核对的明细链（Relation）编译为一条 DataFusion 查询和若干前置检查。
//
// 编译只读取表达式树、列类型与输入的数值范围，不接收外部 SQL。标识符全部由程序生成（c0、d0、o0、e），
// 字面量逐个转义。不能保证与现有引擎逐值一致的写法一律返回 dfUnsupported，由调用方改走现有引擎。
//
// 一致性约定：
//   - 数值：现有引擎使用有理数，DataFusion 使用定点小数。每个数值以「分子列 c + 可选的分母列 d」表示，
//     除法只记录分子和分母，从不执行除法。两列取回后还原为有理数，与现有结果相同。
//   - 精度：每个数值带有整数位与小数位的上界，每步按运算推出新的上界，超过 76 位即不支持。
//     DataFusion 的求和溢出不会报错而是回绕，所以求和前按行数上界放宽位数。
//   - 行序：每个中间表带隐藏的次序列 o0、o1…，排序、关联与汇总据此复现现有引擎的稳定次序。
//   - 报错：可能报错的表达式另生成判断条件，把首个出错步骤的序号写入隐藏列 e，不依赖引擎自身的报错。
//   - 分段：关联、汇总、去重等步骤的结果在后面还要使用时，先写成服务内的临时表（x0、x1…），只计算一次。
//     每一步的行数由此得到，与现有引擎的逐步记录相同。只改变列或次序的步骤不分段。

// 以下名称沿用共用层的定义，数值规则与查询组装只有一份。
type (
	dfUnsupported = datafusion.Unsupported
	dfDigits      = datafusion.Digits
	dfOrder       = datafusion.Order
	dfStage       = datafusion.Stage
)

// dfMaxDigits 是 DataFusion 的 DECIMAL 能承载的最大总位数。
const dfMaxDigits = datafusion.MaxDigits

// dfNo 生成一个「暂不支持」的结果。
func dfNo(format string, args ...any) error { return datafusion.No(format, args...) }

// dfValue 是一个已编译的表达式。
type dfValue struct {
	kind   string   // 平台类型，null 表示无类型空值
	sql    string   // 数值为分子，其他类型为值本身
	den    string   // 分母，恒为正数；空串表示分母为 1
	n, d   dfDigits // 分子与分母的位数上界
	fail   string   // 该行会触发除零的条件，空串表示不会
	opaque bool     // 只能原样输出，不参与运算（时间戳）
}

// dfColumn 是中间表的一列。第 k 列的值在 c{k}，分母在 d{k}。
type dfColumn struct {
	RelColumn
	n, d   dfDigits
	ratio  bool
	opaque bool
}

// dfTable 是编译中的一个中间表。
//
// size 指向 dfProgram.sizes 中的行数。刚执行完改变行数的步骤时行数未知（open），到下一个需要它的步骤才安排统计；
// 链在此结束时不必统计，交付的行数就是答案。heavy 表示重复计算的代价高，再次使用前先写成临时表。
type dfTable struct {
	name   string
	cols   []dfColumn
	order  []dfOrder
	rows   int   // 行数上界
	unique []int // 已知唯一的列组合，来自汇总键；nil 表示未知
	single bool  // 至多一行
	fails  bool  // 含错误列 e
	size   int   // 实际行数在 dfProgram.sizes 中的位置
	open   bool  // 行数尚未安排统计
	heavy  bool  // 使用前先写成临时表
	over   bool  // 行数可能超出预算，须核对
	step   int   // 产生这些行的步骤序号
}

// dfSize 是一个行数的来历：known 为已知值 n，stage 取第 n 段的返回值，take 与 skip 由 from 截取 n 行得出，
// final 为交付的行数。
type dfSize struct {
	op      string
	from, n int
}

// dfStepLabel 用于还原与现有引擎相同的定位文字和逐步行数。right 为 -1 表示没有右侧输入。
type dfStepLabel struct {
	index          int
	op             string
	in, right, out int
}

// dfProgram 是一次执行所需的全部内容。
type dfProgram struct {
	stages []dfStage
	sizes  []dfSize
	sql    string
	out    dfTable
	steps  []dfStepLabel
}

// dfInput 描述一份来源：列契约、行数和逐列的数值位数上界。
type dfInput struct {
	cols   []RelColumn
	rows   int
	digits []dfDigits
}

// dfCompiler 顺序生成公共表达式。steps 的次序与现有引擎的执行次序相同，用于确定先报哪一个错误。
type dfCompiler struct {
	ctx    context.Context
	inputs map[string]dfInput
	names  map[string]string
	limit  int
	build  datafusion.Builder // 公共表达式与执行段
	saved  map[string]dfTable // with 声明的命名结果
	prog   dfProgram
}

// compileDataFusion 编译整条链。返回 dfUnsupported 以外的错误也只表示需要改走现有引擎，由现有引擎给出正式报错。
func compileDataFusion(ctx context.Context, q *Relation, inputs map[string]dfInput, names map[string]string, limit int) (*dfProgram, error) {
	c := &dfCompiler{ctx: ctx, inputs: inputs, names: names, limit: limit, saved: map[string]dfTable{}}
	t, err := c.relation(q)
	if err != nil {
		return nil, err
	}
	if t.open && t.over {
		if err = c.settle(&t); err != nil {
			return nil, err
		}
	}
	c.prog.out = t
	c.prog.sql = c.query("SELECT " + strings.Join(c.outputs(t), ", ") + " FROM " + t.name + dfOrderBy(t.order, "", nil))
	if err = c.build.Check(c.prog.sql); err != nil {
		return nil, err
	}
	c.prog.stages = c.build.Stages
	return &c.prog, nil
}

// outputs 列出交付列：每列的值、比率的分母，以及需要时的错误列。
func (c *dfCompiler) outputs(t dfTable) []string {
	var out []string
	for i, f := range t.cols {
		out = append(out, "c"+strconv.Itoa(i))
		if f.ratio {
			out = append(out, "d"+strconv.Itoa(i))
		}
	}
	if t.fails {
		out = append(out, "e")
	}
	return out
}

// query、emit、stage 与 store 转交共用层。
func (c *dfCompiler) query(body string) string         { return c.build.Query(body) }
func (c *dfCompiler) emit(body string) (string, error) { return c.build.Emit(body) }
func (c *dfCompiler) stage(s dfStage) int              { return c.build.Stage(s) }
func (c *dfCompiler) store(step, limit int, bodies ...string) (string, int) {
	return c.build.Store(step, limit, bodies...)
}

// measure 登记一个行数的来历。
func (c *dfCompiler) measure(s dfSize) int {
	c.prog.sizes = append(c.prog.sizes, s)
	return len(c.prog.sizes) - 1
}

// opened 标记 t 的行数由当前步骤产生、尚未统计。heavy 表示下一次使用前须写成临时表。
func (c *dfCompiler) opened(t dfTable, heavy bool) dfTable {
	t.open, t.heavy, t.step = true, heavy, len(c.prog.steps)
	t.size = c.measure(dfSize{op: "final"})
	return t
}

// settle 在下一个需要确定行数或重复读取的步骤之前调用：代价高的中间表写成临时表，其余只统计行数。
func (c *dfCompiler) settle(t *dfTable) error {
	at := -1
	switch {
	case t.heavy:
		limit := 0
		if t.over {
			limit = c.limit
		}
		names := carry(*t)
		if t.fails {
			names = append(names, "e")
		}
		t.name, at = c.store(t.step, limit, "SELECT "+strings.Join(names, ", ")+" FROM "+t.name)
	case t.open:
		at = c.stage(dfStage{Kind: "count", Step: t.step, SQL: []string{c.query("SELECT COUNT(*) FROM " + t.name)}})
	default:
		return nil
	}
	if t.open {
		c.prog.sizes[t.size] = dfSize{op: "stage", n: at}
	}
	t.open, t.heavy, t.over = false, false, false
	return nil
}

// ready 在当前步骤改变行数之前，先确定此前的行数，再核对此前有没有出错的行。
func (c *dfCompiler) ready(t *dfTable) error {
	if err := c.settle(t); err != nil {
		return err
	}
	c.flush(t)
	return nil
}

// dfOrderBy 生成次序子句。prefix 为表别名，lead 为排在最前的附加项。
func dfOrderBy(order []dfOrder, prefix string, lead []string) string {
	parts := slices.Clone(lead)
	for i, o := range order {
		parts = append(parts, prefix+"o"+strconv.Itoa(i)+o.Direction())
	}
	if len(parts) == 0 {
		return ""
	}
	return " ORDER BY " + strings.Join(parts, ", ")
}

// carry 列出中间表的全部列，用于不改变列的步骤。
func carry(t dfTable) []string {
	var out []string
	for i, f := range t.cols {
		out = append(out, "c"+strconv.Itoa(i))
		if f.ratio {
			out = append(out, "d"+strconv.Itoa(i))
		}
	}
	for i := range t.order {
		out = append(out, "o"+strconv.Itoa(i))
	}
	return out
}

// relation 编译一条链。右侧子链在遇到关联步骤时才编译，与现有引擎的执行次序一致。
func (c *dfCompiler) relation(q *Relation) (dfTable, error) {
	in, ok := c.inputs[q.scanKey()]
	if !ok {
		return dfTable{}, dfNo("缺少来源")
	}
	t := dfTable{name: c.names[q.scanKey()], order: []dfOrder{{}}, rows: in.rows, size: c.measure(dfSize{op: "known", n: in.rows})}
	for i, f := range in.cols {
		col := dfColumn{RelColumn: f, opaque: f.Type == "timestamp"}
		if relNumber(f.Type) {
			col.n = in.digits[i]
			if !col.n.Fits() {
				return t, dfNo("输入数值超过 %d 位", dfMaxDigits)
			}
		}
		t.cols = append(t.cols, col)
	}
	for i, step := range q.Steps {
		var right *dfTable
		if step.Right != nil {
			// 右侧子链在左侧此前的步骤之后执行，左侧的错误须先报出。
			if err := c.ready(&t); err != nil {
				return t, err
			}
			r, err := c.relation(step.Right)
			if err != nil {
				return t, err
			}
			right = &r
		} else if isBinaryStep(step.Op) && len(step.Args) > 0 {
			// 按名称引用先前的结果，与内联右侧子链同样处理。
			r, ok := c.saved[step.Args[0]]
			if !ok {
				return t, dfNo("缺少命名结果")
			}
			right, step.Args, step.Right = &r, step.Args[1:], &Relation{}
		}
		label := dfStepLabel{index: i + 1, op: step.Op, right: -1}
		c.prog.steps = append(c.prog.steps, label)
		at := len(c.prog.steps) - 1
		// 只改变列或次序的步骤沿用上一步的行数，其余步骤须先确定两侧的行数。
		if !slices.Contains([]string{"select", "derive", "rename", "drop", "orderBy"}, step.Op) {
			if err := c.ready(&t); err != nil {
				return t, err
			}
			if right != nil {
				if err := c.ready(right); err != nil {
					return t, err
				}
			}
		}
		label.in = t.size
		if right != nil {
			label.right = right.size
		}
		var err error
		if t, err = c.step(t, step, right); err != nil {
			return t, err
		}
		label.out = t.size
		c.prog.steps[at] = label
	}
	return t, nil
}

// flush 在会丢弃或合并行的步骤之前，单独查询此前是否已有出错的行。
func (c *dfCompiler) flush(t *dfTable) {
	if t.fails {
		c.stage(dfStage{Kind: "error", Step: len(c.prog.steps), SQL: []string{c.query("SELECT MIN(e) FROM " + t.name)}})
		t.fails = false
	}
}

// guard 检查当前步骤的表达式会不会在任何一行上报错。
func (c *dfCompiler) guard(t dfTable, fail string) {
	if fail != "" {
		c.stage(dfStage{Kind: "error", Step: len(c.prog.steps),
			SQL: []string{c.query(fmt.Sprintf("SELECT MIN(%d) FROM %s WHERE %s", len(c.prog.steps), t.name, fail))}})
	}
}

// step 编译一个算子。先用现有引擎的空输入检查得到输出列与已绑定的参数，类型规则因此只有一份。
func (c *dfCompiler) step(t dfTable, s RelStep, right *dfTable) (dfTable, error) {
	var agg aggSpec
	var join joinSpec
	var exprs []*relExpr
	dry := relRun{ctx: c.ctx, dry: true, aggSpec: &agg, joinSpec: &join, projectSpec: &exprs}
	schema := RelTable{Columns: t.schema()}
	var other RelTable
	if right != nil {
		other.Columns = right.schema()
	}
	switch s.Op {
	case "where", "filter", "isNull", "isNotNull", "between", "notBetween", "in", "notIn", "having", "qualify":
		x, err := relCondition(schema.Columns, s)
		if err != nil {
			return t, err
		}
		return c.where(t, x)
	case "with":
		// 命名结果只算一次。来源本身已是表，不必再写一份。
		t.heavy = strings.HasPrefix(t.name, "s")
		if err := c.settle(&t); err != nil {
			return t, err
		}
		c.saved[s.Args[0]] = t
		return t, nil
	case "select", "derive", "rename", "drop", "join", "semiJoin", "antiJoin", "aggregate", "rollup", "cube", "groupingSets",
		"distinct", "distinctRows", "unionRows", "unionAllRows", "intersect", "intersectAll", "except", "exceptAll":
		out, err := dry.step(schema, s, other)
		if err != nil {
			return t, err
		}
		switch s.Op {
		case "aggregate", "rollup", "cube", "groupingSets":
			return c.aggregate(t, out.Columns, agg, s.Op != "aggregate")
		case "distinct", "distinctRows":
			keys := relIDs(len(t.cols))
			if len(s.Args) > 0 {
				if keys, err = relFind(schema.Columns, strings.Join(s.Args, ",")); err != nil {
					return t, err
				}
			}
			return c.distinct(t, keys)
		case "unionRows", "unionAllRows", "intersect", "intersectAll", "except", "exceptAll":
			return c.set(t, *right, out.Columns, s.Op)
		case "join", "semiJoin", "antiJoin":
			return c.join(t, *right, out.Columns, join)
		}
		return c.project(t, out.Columns, exprs)
	case "orderBy":
		order, err := relOrdering(schema.Columns, strings.Join(s.Args, ","))
		if err != nil {
			return t, err
		}
		return c.sort(t, order)
	case "limit", "limitRows", "offset":
		if _, err := dry.step(schema, s, other); err != nil {
			return t, err
		}
		n, _ := strconv.Atoi(s.Args[0])
		return c.slice(t, s.Op == "offset", n)
	}
	_, reason := DataFusionCoverage(s.Op)
	return t, dfNo("算子 %s 未迁移：%s", s.Op, reason)
}

// dfPendingSteps 列出仍由现有引擎执行的明细算子及原因。新增明细算子时须在此登记，或给出 DataFusion 写法与差分用例。
var dfPendingSteps = map[string]string{
	"like": "通配符转义规则不同", "notLike": "通配符转义规则不同",
	"joinOn": "条件关联须遵守比较预算", "crossJoin": "须遵守比较预算",
	"window": "窗口边界待下一批", "pivot": "待下一批", "unpivot": "待下一批",
}

// dfNativeSteps 是已能编译的明细算子。具体表达式或聚合函数仍可能不支持，此时整条链改走现有引擎。
var dfNativeSteps = []string{"where", "filter", "isNull", "isNotNull", "between", "notBetween", "in", "notIn", "having", "qualify",
	"select", "derive", "rename", "drop", "join", "semiJoin", "antiJoin", "aggregate", "orderBy", "limit", "limitRows", "offset",
	"with", "distinct", "distinctRows", "unionRows", "unionAllRows", "intersect", "intersectAll", "except", "exceptAll", "rollup", "cube", "groupingSets"}

// DataFusionCoverage 说明一个明细算子是否已迁移；未迁移时给出原因，未登记的算子两者皆为空。
func DataFusionCoverage(op string) (native bool, reason string) {
	return slices.Contains(dfNativeSteps, op), dfPendingSteps[op]
}

// schema 返回对外的列契约。
func (t dfTable) schema() []RelColumn {
	out := make([]RelColumn, len(t.cols))
	for i, f := range t.cols {
		out[i] = f.RelColumn
	}
	return out
}

// where 只保留条件为真的行，空值条件视为不满足。
func (c *dfCompiler) where(t dfTable, x *relExpr) (dfTable, error) {
	v, err := c.expr(x, t.cols, "")
	if err != nil {
		return t, err
	}
	c.guard(t, v.fail)
	t.name, err = c.emit("SELECT " + strings.Join(carry(t), ", ") + " FROM " + t.name + " WHERE " + dfBool(v))
	return c.opened(t, false), err
}

// project 计算新的列。出错的行先保留并记下步骤序号，等到有步骤丢弃行或交付时再报错。
func (c *dfCompiler) project(t dfTable, cols []RelColumn, exprs []*relExpr) (dfTable, error) {
	out := t
	out.cols, out.unique = nil, nil
	var parts, fails []string
	moved := map[int]int{}
	for i, x := range exprs {
		v, err := c.expr(x, t.cols, "")
		if err != nil {
			return t, err
		}
		if x.op == "field" {
			if _, seen := moved[x.index]; !seen {
				moved[x.index] = i
			}
		}
		col := dfColumn{RelColumn: cols[i], n: v.n, d: v.d, ratio: v.den != "", opaque: v.opaque}
		if v.kind == "null" {
			return t, dfNo("无类型的空值列")
		}
		parts = append(parts, v.sql+" AS c"+strconv.Itoa(i))
		if col.ratio {
			parts = append(parts, v.den+" AS d"+strconv.Itoa(i))
		}
		if v.fail != "" {
			fails = append(fails, v.fail)
		}
		out.cols = append(out.cols, col)
	}
	for i := range t.order {
		parts = append(parts, "o"+strconv.Itoa(i))
	}
	if t.unique != nil {
		out.unique = []int{}
		for _, k := range t.unique {
			at, kept := moved[k]
			if !kept {
				out.unique = nil
				break
			}
			out.unique = append(out.unique, at)
		}
	}
	mark := "e"
	if len(fails) > 0 {
		mark = fmt.Sprintf("CASE WHEN %s THEN %d END", strings.Join(fails, " OR "), len(c.prog.steps))
		if t.fails {
			mark = "COALESCE(e, " + mark + ")"
		}
		mark += " AS e"
		out.fails = true
	}
	if out.fails {
		parts = append(parts, mark)
	}
	var err error
	out.name, err = c.emit("SELECT " + strings.Join(parts, ", ") + " FROM " + t.name)
	return out, err
}

// sort 把排序键放到次序列最前，原次序列作为末位键保证稳定。真正的排序推迟到截取或交付时执行一次。
func (c *dfCompiler) sort(t dfTable, keys relOrder) (dfTable, error) {
	out := t
	out.order = nil
	var parts []string
	for i, f := range t.cols {
		parts = append(parts, "c"+strconv.Itoa(i))
		if f.ratio {
			parts = append(parts, "d"+strconv.Itoa(i))
		}
	}
	for _, k := range keys {
		text, err := dfSortKey(t.cols[k.index], k.index)
		if err != nil {
			return t, err
		}
		parts = append(parts, text+" AS o"+strconv.Itoa(len(out.order)))
		out.order = append(out.order, dfOrder{Desc: k.desc, NullsFirst: k.nullsFirst})
	}
	for i, o := range t.order {
		parts = append(parts, fmt.Sprintf("o%d AS o%d", i, len(out.order)))
		out.order = append(out.order, o)
	}
	if t.fails {
		parts = append(parts, "e")
	}
	var err error
	out.name, err = c.emit("SELECT " + strings.Join(parts, ", ") + " FROM " + t.name)
	return out, err
}

// dfSortKey 返回可直接排序的表达式。比率需要换算成定点小数，并保证不改变大小关系：
// 两个不相等的比率 N1/D1 与 N2/D2 至少相差 1/(D1·D2)，保留的小数位足以分开它们时，截断后的次序与精确比较一致。
func dfSortKey(f dfColumn, i int) (string, error) {
	name := "c" + strconv.Itoa(i)
	if f.opaque {
		return "", dfNo("按时间戳排序")
	}
	if !f.ratio {
		return name, nil
	}
	need := max(0, f.n.S-f.d.S+2*(f.d.I+f.d.S))
	// DataFusion 的除法在被除数的小数位上再加 4 位，并向零截断。
	scale := max(need-4, f.n.S)
	num := dfDigits{I: f.n.I, S: scale}
	if f.n.I+scale+4+f.d.S > dfMaxDigits {
		return "", dfNo("比率排序键超过 %d 位", dfMaxDigits)
	}
	// 出错行的除数为零，排序时按空值处理，由错误列在交付前报出，避免引擎抢先中断。
	return fmt.Sprintf("CAST(%s AS %s) / NULLIF(CAST(d%d AS %s), 0)", name, num.Wide(), i, f.d.Wide()), nil
}

// slice 按当前次序截取。排序与截取合并后由引擎只保留前若干行。
func (c *dfCompiler) slice(t dfTable, skip bool, n int) (dfTable, error) {
	clause := " LIMIT " + strconv.Itoa(n)
	size := dfSize{op: "take", from: t.size, n: n}
	if skip {
		clause = " OFFSET " + strconv.Itoa(n)
		size.op = "skip"
	} else {
		t.rows = min(t.rows, n)
	}
	var err error
	t.name, err = c.emit("SELECT " + strings.Join(carry(t), ", ") + " FROM " + t.name + dfOrderBy(t.order, "", nil) + clause)
	t.size, t.heavy = c.measure(size), true
	return t, err
}

// join 编译等值关联。空键不相配由 SQL 的等号保证，多对多照常展开。
// 输出次序为左行次序、右行次序，右侧未匹配的行排在最后。
func (c *dfCompiler) join(l, r dfTable, cols []RelColumn, spec joinSpec) (dfTable, error) {
	if spec.predicate != nil || len(spec.left) == 0 {
		return l, dfNo("条件关联")
	}
	var on []string
	for i, a := range spec.left {
		x, y := l.cols[a], r.cols[spec.right[i]]
		if x.ratio || y.ratio || x.opaque || y.opaque {
			return l, dfNo("以比率或时间戳作关联键")
		}
		left, right := "l.c"+strconv.Itoa(a), "r.c"+strconv.Itoa(spec.right[i])
		if relNumber(x.Type) && x.n != y.n {
			both := x.n.Union(y.n)
			if !both.Fits() {
				return l, dfNo("关联键超过 %d 位", dfMaxDigits)
			}
			left, right = dfCast(left, both), dfCast(right, both)
		}
		on = append(on, left+" = "+right)
	}
	match := strings.Join(on, " AND ")
	if spec.kind == "semi" || spec.kind == "anti" {
		var parts []string
		for _, name := range carry(l) {
			parts = append(parts, "l."+name)
		}
		var err error
		l.name, err = c.emit("SELECT " + strings.Join(parts, ", ") + " FROM " + l.name + " l LEFT " + strings.ToUpper(spec.kind) + " JOIN " + r.name + " r ON " + match)
		return c.opened(l, true), err
	}
	out := dfTable{}
	var parts []string
	for side, t := range []dfTable{l, r} {
		alias := []string{"l.", "r."}[side]
		for i, f := range t.cols {
			at := len(out.cols)
			f.RelColumn = cols[at]
			parts = append(parts, fmt.Sprintf("%sc%d AS c%d", alias, i, at))
			if f.ratio {
				parts = append(parts, fmt.Sprintf("%sd%d AS d%d", alias, i, at))
			}
			out.cols = append(out.cols, f)
		}
	}
	right := spec.kind == "right" || spec.kind == "full"
	if right {
		// 左表另带常量列 m，外连接后为空即表示没有匹配的左行。左表自身的次序列可能本来就为空，不能用来判断。
		parts = append(parts, "CASE WHEN l.m IS NULL THEN 1 ELSE 0 END AS o0")
		out.order = append(out.order, dfOrder{})
	}
	for side, t := range []dfTable{l, r} {
		for i, o := range t.order {
			parts = append(parts, fmt.Sprintf("%so%d AS o%d", []string{"l.", "r."}[side], i, len(out.order)))
			out.order = append(out.order, o)
		}
	}
	// 右侧按关联键唯一时不会展开。否则行数上界为两侧之积，可能超出预算时须核对实际行数。
	once := r.single || r.unique != nil && !slices.ContainsFunc(r.unique, func(k int) bool { return !slices.Contains(spec.right, k) })
	rows := new(big.Int).SetInt64(int64(l.rows))
	if once {
		out.unique, out.single = l.unique, l.single
	} else {
		rows.Mul(rows, big.NewInt(int64(max(1, r.rows))))
	}
	if right {
		rows.Add(rows, big.NewInt(int64(r.rows)))
		out.unique, out.single = nil, false
	}
	left := l.name
	if right {
		left = "(SELECT *, 1 AS m FROM " + l.name + ")"
	}
	var err error
	out.name, err = c.emit("SELECT " + strings.Join(parts, ", ") + " FROM " + left + " l " + strings.ToUpper(spec.kind) + " JOIN " + r.name + " r ON " + match)
	if err != nil {
		return l, err
	}
	out.rows = c.limit
	if rows.IsInt64() && rows.Int64() <= int64(c.limit) {
		out.rows = int(rows.Int64())
	} else {
		out.over = true
	}
	return c.opened(out, true), nil
}

// dfRank 返回表示当前行序的单列升序表达式。次序由多列决定时编成行号。
func dfRank(t dfTable) string {
	if len(t.order) == 1 && !t.order[0].Desc {
		return "o0"
	}
	return "CAST(ROW_NUMBER() OVER (" + strings.TrimSpace(dfOrderBy(t.order, "", nil)) + ") AS BIGINT)"
}

// dfKeys 返回可作为去重或分组键的列。比率没有唯一的写法，时间戳须按时刻而不是文字比较，两者都不支持。
func dfKeys(t dfTable, keys []int, use string) ([]string, error) {
	var out []string
	for _, k := range keys {
		if t.cols[k].ratio || t.cols[k].opaque {
			return nil, dfNo("以比率或时间戳%s", use)
		}
		out = append(out, "c"+strconv.Itoa(k))
	}
	return out, nil
}

// distinct 按键去重，保留当前次序中首次出现的整行。空值视为相同。
func (c *dfCompiler) distinct(t dfTable, keys []int) (dfTable, error) {
	by, err := dfKeys(t, keys, "去重")
	if err != nil {
		return t, err
	}
	names := strings.Join(carry(t), ", ")
	t.name, err = c.emit(fmt.Sprintf("SELECT %s FROM (SELECT %s, ROW_NUMBER() OVER (PARTITION BY %s%s) AS n FROM %s) WHERE n = 1",
		names, names, strings.Join(by, ", "), dfOrderBy(t.order, "", nil), t.name))
	t.unique = keys
	return c.opened(t, true), err
}

// set 编译集合运算。列按位置对齐，次序为左侧在前、右侧在后。
// 交与差用两侧合并后的键内序号和右侧次数判断：第 n 次出现的左行，在 ALL 写法中按次数抵消，其余只看首次出现。
func (c *dfCompiler) set(l, r dfTable, cols []RelColumn, op string) (dfTable, error) {
	out := dfTable{order: []dfOrder{{}, {}}, rows: l.rows}
	var sides [2][]string
	for i := range cols {
		x, y := l.cols[i], r.cols[i]
		if x.opaque != y.opaque {
			return l, dfNo("时间戳与其他类型合并")
		}
		f := dfColumn{RelColumn: cols[i], opaque: x.opaque}
		if relNumber(cols[i].Type) {
			f.n, f.ratio = x.n.Union(y.n), x.ratio || y.ratio
			if x.ratio {
				f.d = f.d.Union(x.d)
			}
			if y.ratio {
				f.d = f.d.Union(y.d)
			}
			f.d.I = max(1, f.d.I)
			if !f.n.Fits() || !f.d.Fits() {
				return l, dfNo("合并后的数值超过 %d 位", dfMaxDigits)
			}
		}
		for side, from := range []dfColumn{x, y} {
			value, den := fmt.Sprintf("c%d", i), "1"
			if f.ratio {
				if from.ratio {
					den = fmt.Sprintf("d%d", i)
				}
				sides[side] = append(sides[side], dfCast(den, f.d)+fmt.Sprintf(" AS d%d", i))
			}
			if relNumber(f.Type) {
				value = dfCast(value, f.n)
			}
			sides[side] = append(sides[side], value+fmt.Sprintf(" AS c%d", i))
		}
		out.cols = append(out.cols, f)
	}
	body := func(side int, t dfTable) string {
		return fmt.Sprintf("SELECT %s, CAST(%d AS BIGINT) AS o0, %s AS o1 FROM %s", strings.Join(sides[side], ", "), side, dfRank(t), t.name)
	}
	if strings.HasPrefix(op, "union") {
		out.rows += r.rows
		if out.rows > c.limit {
			out.rows, out.over = c.limit, true
		}
	}
	var err error
	if op == "unionAllRows" {
		limit, at := 0, 0
		if out.over {
			limit = c.limit
		}
		out.name, at = c.store(len(c.prog.steps), limit, body(0, l), body(1, r))
		out.size, out.over = c.measure(dfSize{op: "stage", n: at}), false
		return out, nil
	}
	keys, err := dfKeys(out, relIDs(len(cols)), "参与集合运算")
	if err != nil {
		return l, err
	}
	if out.name, err = c.emit(body(0, l) + " UNION ALL " + body(1, r)); err != nil {
		return l, err
	}
	if op == "unionRows" {
		return c.distinct(out, relIDs(len(cols)))
	}
	by := strings.Join(keys, ", ")
	names := strings.Join(carry(out), ", ")
	keep := map[string]string{"intersect": "n = 1 AND m > 0", "intersectAll": "n <= m", "except": "n = 1 AND m = 0", "exceptAll": "n > m"}[op]
	out.name, err = c.emit(fmt.Sprintf("SELECT %s FROM (SELECT %s, CAST(ROW_NUMBER() OVER (PARTITION BY o0, %s ORDER BY o1) AS BIGINT) AS n, SUM(o0) OVER (PARTITION BY %s) AS m FROM %s) WHERE o0 = 0 AND %s",
		names, names, by, by, out.name, keep))
	return c.opened(out, true), err
}

// aggregate 编译分组汇总。每个分组集按首次出现的次序输出，不分组时空输入仍有一行。
// levels 为真表示 rollup、cube 或 groupingSets：各分组集依次计算并写入同一张临时表，另输出 grouping_id。
func (c *dfCompiler) aggregate(t dfTable, cols []RelColumn, spec aggSpec, levels bool) (dfTable, error) {
	from := t.name
	first := "MIN(o0)"
	if rank := dfRank(t); rank != "o0" {
		// 次序由多列决定时先编成单一行号，再取每组最小值。多个分组集共用一份编好的行号。
		names := carry(t)[:len(carry(t))-len(t.order)]
		body := "SELECT " + strings.Join(append(names, rank+" AS n"), ", ") + " FROM " + t.name
		var err error
		if len(spec.sets) > 1 {
			from, _ = c.store(len(c.prog.steps), 0, body)
		} else if from, err = c.emit(body); err != nil {
			return t, err
		}
		first = "MIN(n)"
	}
	if _, err := dfKeys(t, spec.keys, "分组"); err != nil {
		return t, err
	}
	out := dfTable{order: []dfOrder{{}}, rows: max(1, t.rows)}
	for i, k := range spec.keys {
		f := t.cols[k]
		f.RelColumn = cols[i]
		out.cols = append(out.cols, f)
	}
	if levels {
		out.cols = append(out.cols, dfColumn{RelColumn: cols[len(spec.keys)], n: dfDigits{I: len(strconv.Itoa(slices.Max(spec.sets)))}})
	}
	items, err := c.measures(t, cols, spec.aggs, &out)
	if err != nil {
		return t, err
	}
	// body 生成一个分组集的查询。mask 中为 1 的键不参与分组，输出空值。
	body := func(at, mask int) string {
		var parts, by []string
		for i, k := range spec.keys {
			if mask&(1<<(len(spec.keys)-1-i)) == 0 {
				by = append(by, "c"+strconv.Itoa(k))
				parts = append(parts, fmt.Sprintf("c%d AS c%d", k, i))
			} else {
				// 恒为空的条件只用来得到同类型的空值。
				parts = append(parts, fmt.Sprintf("MAX(CASE WHEN FALSE THEN c%d END) AS c%d", k, i))
			}
		}
		if levels {
			parts = append(parts, fmt.Sprintf("%s AS c%d", dfCast(strconv.Itoa(mask), out.cols[len(spec.keys)].n), len(spec.keys)))
		}
		parts = append(parts, items...)
		order := first
		if len(by) == 0 {
			order = "CAST(COUNT(*) * 0 AS BIGINT)"
		}
		if levels {
			parts = append(parts, fmt.Sprintf("CAST(%d AS BIGINT) AS o0, CAST(%s AS BIGINT) AS o1", at, order))
		} else {
			parts = append(parts, order+" AS o0")
		}
		text := "SELECT " + strings.Join(parts, ", ") + " FROM " + from
		if len(by) > 0 {
			text += " GROUP BY " + strings.Join(by, ", ")
		}
		return text
	}
	if !levels {
		out.unique, out.single = relIDs(len(spec.keys)), len(spec.keys) == 0
		if out.single {
			out.rows = 1
		}
		out.name, err = c.emit(body(0, 0))
		return c.opened(out, true), err
	}
	out.order = []dfOrder{{}, {}}
	limit := 0
	if out.rows *= len(spec.sets); out.rows > c.limit {
		out.rows, limit = c.limit, c.limit
	}
	var bodies []string
	for at, mask := range spec.sets {
		bodies = append(bodies, body(at, mask))
	}
	name, at := c.store(len(c.prog.steps), limit, bodies...)
	out.name, out.size = name, c.measure(dfSize{op: "stage", n: at})
	return out, nil
}

// measures 编译汇总列，把结果列追加到 out，返回查询中的各项。汇总内的除零在此核对。
func (c *dfCompiler) measures(t dfTable, cols []RelColumn, aggs []relAgg, out *dfTable) ([]string, error) {
	var parts, fails []string
	count := dfDigits{I: len(strconv.Itoa(max(1, t.rows)))}
	for _, a := range aggs {
		at := len(out.cols)
		v, err := c.expr(a.value, t.cols, "")
		if err != nil {
			return nil, err
		}
		where, fail := "", v.fail
		if a.filter != nil {
			f, err := c.expr(a.filter, t.cols, "")
			if err != nil {
				return nil, err
			}
			where = " FILTER (WHERE " + dfBool(f) + ")"
			if fail != "" {
				fail = "(" + dfBool(f) + " IS TRUE AND " + fail + ")"
			}
			fail = dfAny(f.fail, fail)
		}
		if fail != "" {
			fails = append(fails, fail)
		}
		// 比率的分子为空当且仅当比率为空，因此只计个数时不需要算出比率。
		if v.den != "" && (a.op != "count" || a.distinct) || v.opaque || v.kind == "null" {
			return nil, dfNo("对比率、时间戳或空值执行 %s", a.op)
		}
		col := dfColumn{RelColumn: cols[at]}
		distinct := ""
		if a.distinct && a.op != "min" && a.op != "max" {
			if a.op != "count" {
				return nil, dfNo("%s 的去重汇总", a.op)
			}
			distinct = "DISTINCT "
		}
		var text string
		switch a.op {
		case "count":
			col.n = count
			text = dfCast("COUNT("+distinct+v.sql+")"+where, count)
		case "min", "max":
			col.n = v.n
			text = strings.ToUpper(a.op) + "(" + v.sql + ")" + where
		case "sum", "avg":
			// 求和溢出会静默回绕，先放宽到行数上界所需的位数。
			col.n = dfDigits{I: v.n.I + count.I, S: v.n.S}
			if !col.n.Fits() {
				return nil, dfNo("合计超过 %d 位", dfMaxDigits)
			}
			text = dfCast("SUM("+dfCast(v.sql, col.n)+")"+where, col.n)
			if a.op == "avg" {
				col.ratio, col.d = true, count
				parts = append(parts, dfCast("NULLIF(COUNT("+v.sql+")"+where+", 0)", count)+" AS d"+strconv.Itoa(at))
			}
		default:
			return nil, dfNo("聚合 %s", a.op)
		}
		parts = append(parts, text+" AS c"+strconv.Itoa(at))
		out.cols = append(out.cols, col)
	}
	c.guard(t, strings.Join(fails, " OR "))
	return parts, nil
}
