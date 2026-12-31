package platform

import (
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/datafusion"
	"rulehub/internal/engine"
)

// 本文件把一段连续的加工步骤编译为 DataFusion 查询。
//
// 字段解析、参数校验、单位与列类型仍由现有的步骤函数得出（以零行试运行，见 schema），这里只翻译计算部分。
// 引擎不返回业务原值，只返回「取自哪一行」与新算出的数值，原值由平台按行号取回，因此 "1.0"、JSON 数字、空文本等写法保持不变。
//
// 中间表固定有两列：o 为行的次序，互不相同；i 为行的来历，指向输入行，汇总之后指向分组。

// maxProcessPairs 限制一次加工取回的来源对照行数。超出时拒绝执行，不截断血缘。
const maxProcessPairs = 1_000_000

// cellForm 是一列取值的来历。
type cellForm int

const (
	cellInput   cellForm = iota // 输入中的原值，按 ptr 指向的行取回
	cellNumber                  // 步骤算出的数值，已按 6 位小数取整，以文字交付
	cellCount                   // 行数
	cellLiteral                 // 步骤中写明的取值
	cellCase                    // 分类结果，hit 指明取第几个分支
	cellPhrase                  // 文案，由 parts 依次拼接；任一部分为空时整段为空
)

// processCell 描述中间表的一列：怎样在引擎中参与计算，以及怎样还原为业务取值。
type processCell struct {
	form   cellForm
	table  int    // cellInput 所在的输入
	field  string // cellInput 的字段
	ptr    string // cellInput 的行号列
	prefix string // cellInput 各种写法的列名前缀
	sql    string // cellNumber 与 cellCount 的列名
	digits datafusion.Digits
	value  any
	hit    string
	parts  []*processCell
	// transport 表示最值，数字按 transportScalar 转为文字。
	transport bool
}

// processRelation 是编译中的一个中间表。
type processRelation struct {
	from string
	// whole 表示仍保留输入行的全部字段，cells 只登记新增或改写的列；否则 cells 即全部列。
	whole bool
	cells map[string]*processCell
	// level 是 i 指向的层级：-1 为输入行，其余为第几次汇总的分组。
	level int
	joins []processJoinRef
	count *int
}

// processJoinRef 指明一次关联所取的行号列。
type processJoinRef struct {
	col  string
	join int
}

// processOrigin 是还原血缘所需的结构：一批行的来历层级与关联。
type processOrigin struct {
	extra int
	level int
	joins []processJoinRef
}

// processJoinPlan 是一次关联的还原信息。
type processJoinPlan struct {
	table        int
	extra        int
	right        conclusionDatasetInput
	source       string
	keys, fields []string
	// hits 是左侧用到的重复键在右侧的全部行，键为代表行。
	hits map[int][]int
}

// verify 记下右侧同键的各行供血缘使用，取值冲突时按左侧首次用到的次序报错。
func (j *processJoinPlan) verify(f *processFrame) error {
	j.hits = map[int][]int{}
	var order []int
	for i := range f.rows {
		rep := f.ints["rep"][i]
		if j.hits[rep] == nil {
			order = append(order, rep)
		}
		j.hits[rep] = append(j.hits[rep], f.ints["i"][i])
	}
	for _, rep := range order {
		if err := duplicateKeyError(j.right, j.keys, j.fields, j.hits[rep]); err != nil {
			return err
		}
	}
	return nil
}

// processAtom 是引擎执行的一个步骤。组合算子展开后，各内部步骤共用一个 outer。
type processAtom struct {
	outer, inner int
	step         mcpProcessStep
	name         string
	detail       body
	in, out      *int
	// composite 是步骤所在的组合算子，不在其中时为 nil。name 为内部步骤的名称。
	composite *scriptCall
	// sampled 表示字段只在数据行中出现、没有声明，空数据时会报字段不存在。
	sampled bool
	tied    *int
	// entering 是进入这一步的行的来源，nil 表示不需要。
	entering *processOrigin
	// values 是行转列字段的不同取值，按首次出现的次序。
	values []any
}

// processProgram 是编译结果。
type processProgram struct {
	stages  []datafusion.Stage
	extra   []string
	sql     string
	assign  map[int]func([]int) // 各计数段的去向
	after   []func()            // 计数到齐后补写说明
	atoms   []*processAtom
	levels  []processOrigin
	joins   []processJoinPlan
	checks  []processCheck
	out     processRelation
	columns []engine.Column
}

// processCheck 在交付之前核对数据是否使某一步不成立，如关联键取值冲突。各项按步骤次序执行，首个不成立的即为业务报错。
type processCheck struct {
	atom *processAtom
	run  func([]*processFrame) error
}

// processCompiler 保存一次编译的状态。needs 在多次编译之间保留：后面的步骤用到某种写法时，前面各表须带上它，因此编译两遍。
type processCompiler struct {
	build    datafusion.Builder
	tables   []*processTable
	needs    map[processNeed]bool
	dirty    bool
	prog     processProgram
	rel      processRelation
	bound    int
	names    int
	pairs    int
	measures []string
	targets  []*int
	at       *processAtom
	// wanted 非空时，本次只查询该行转列字段的不同取值，得到后重新编译，见 distinct。
	wanted *processAtom
	// failed 是编译时已经确定的业务报错。
	failed error
}

// fresh 分配一个列名。
func (c *processCompiler) fresh() string {
	c.names++
	return "c" + strconv.Itoa(c.names)
}

// need 登记一种写法。首次登记时本遍的查询还没有这一列，须再编译一遍。
func (c *processCompiler) need(cell *processCell, kind byte) string {
	key := processNeed{cell.table, cell.field, kind}
	if !c.needs[key] {
		c.needs[key], c.dirty = true, true
	}
	return cell.prefix + string(kind)
}

// codes 列出一份输入的某个字段已登记的写法。
func (c *processCompiler) codes(table int, field string) (kinds []byte) {
	for _, kind := range codeKinds {
		if c.needs[processNeed{table, field, kind}] {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

// lookup 返回当前中间表的一列。声明过但数据中没有的字段视为空值。
func (c *processCompiler) lookup(field string) *processCell {
	if cell := c.rel.cells[field]; cell != nil {
		return cell
	}
	if c.rel.whole {
		return &processCell{form: cellInput, field: field, ptr: "i", prefix: basePrefix(c.tables[0].column(field).id)}
	}
	return &processCell{form: cellLiteral}
}

// physical 列出还原与计算一列所需的引擎列。
func (c *processCompiler) physical(cell *processCell) []string {
	switch cell.form {
	case cellInput:
		out := []string{cell.ptr}
		for _, kind := range c.codes(cell.table, cell.field) {
			out = append(out, cell.prefix+string(kind))
		}
		return out
	case cellNumber, cellCount:
		return []string{cell.sql}
	case cellCase:
		out := []string{cell.hit}
		for _, part := range cell.parts {
			out = append(out, c.physical(part)...)
		}
		return out
	case cellPhrase:
		var out []string
		for _, part := range cell.parts {
			out = append(out, c.physical(part)...)
		}
		return out
	}
	return nil
}

// live 列出当前中间表仍有用的引擎列，写入临时表时只保留这些。
func (c *processCompiler) live() []string {
	out := []string{"i"}
	for _, j := range c.rel.joins {
		out = append(out, j.col)
	}
	if c.rel.whole {
		for _, field := range c.tables[0].order {
			out = append(out, c.physical(&processCell{form: cellInput, field: field, ptr: "i", prefix: basePrefix(c.tables[0].column(field).id)})...)
		}
	}
	for _, cell := range c.rel.cells {
		out = append(out, c.physical(cell)...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// delivered 列出交付时取回的引擎列：来历、行号、序号与新算的数值，不含用于计算的各种写法。
func (c *processCompiler) delivered() []string {
	out := []string{"i"}
	for _, j := range c.rel.joins {
		out = append(out, j.col)
	}
	for _, cell := range c.rel.cells {
		out = append(out, restored(cell)...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// restored 列出还原一列取值所需的引擎列，见 value。
func restored(cell *processCell) []string {
	switch cell.form {
	case cellInput:
		return []string{cell.ptr}
	case cellNumber, cellCount:
		return []string{cell.sql}
	case cellCase:
		out := []string{cell.hit}
		for _, part := range cell.parts {
			out = append(out, restored(part)...)
		}
		return out
	case cellPhrase:
		var out []string
		for _, part := range cell.parts {
			out = append(out, restored(part)...)
		}
		return out
	}
	return nil
}

// extend 给当前中间表增加一列。行不变，已登记的计数仍然有效。
func (c *processCompiler) extend(sql string) (string, error) {
	name := c.fresh()
	from, err := c.build.Emit("SELECT *, " + sql + " AS " + name + " FROM " + c.rel.from)
	c.rel.from = from
	return name, err
}

// store 把查询写成临时表并作为当前中间表。
func (c *processCompiler) store(sql string) int {
	name, at := c.build.Store(0, 0, sql)
	c.rel.from = name
	return at
}

// measure 登记一个在当前行集上求出的计数。
func (c *processCompiler) measure(sql string) *int {
	n := new(int)
	c.measures, c.targets = append(c.measures, sql), append(c.targets, n)
	return n
}

// flush 在行集改变之前执行已登记的计数。
func (c *processCompiler) flush() {
	if len(c.measures) == 0 {
		return
	}
	targets := c.targets
	c.values("SELECT "+strings.Join(numbered(c.measures, "n"), ", ")+" FROM "+c.rel.from, targets)
	c.measures, c.targets = nil, nil
}

// values 执行一次计数查询，按次序写入 targets。
func (c *processCompiler) values(sql string, targets []*int) {
	at := c.build.Stage(datafusion.Stage{Kind: "values", SQL: []string{c.build.Query(sql)}})
	c.prog.assign[at] = func(got []int) {
		for i, target := range targets {
			*target = got[i]
		}
	}
}

// numbered 给各表达式依次命名。
func numbered(list []string, prefix string) []string {
	out := make([]string, len(list))
	for i, sql := range list {
		out[i] = sql + " AS " + prefix + strconv.Itoa(i)
	}
	return out
}

// origin 登记一次来历查询：当前中间表每一行指向哪一行，以及关联所取的行。
func (c *processCompiler) origin(from string, columns ...string) processOrigin {
	c.pairs += c.bound
	cols := append(columns, "i")
	for _, j := range c.rel.joins {
		cols = append(cols, j.col)
	}
	c.prog.extra = append(c.prog.extra, c.build.Query("SELECT "+strings.Join(cols, ", ")+" FROM "+from))
	return processOrigin{extra: len(c.prog.extra) - 1, level: c.rel.level, joins: c.rel.joins}
}

// processPlan 是编译的输入：一段步骤及其开始时的状态。
type processPlan struct {
	state   *processState
	steps   []mcpProcessStep // 全部步骤
	from    int              // 本段为 steps[from:to]
	to      int
	resolve mcpProcessResolver
	// pivots 是各行转列字段的不同取值，键为步骤序号与组合算子内的序号。
	pivots map[[2]int][]any
}

// check 登记一项对当前步骤的核对。
func (c *processCompiler) check(run func([]*processFrame) error) {
	c.prog.checks = append(c.prog.checks, processCheck{c.at, run})
}

// begin 以主数据的全部行作为当前中间表。
func (c *processCompiler) begin() (err error) {
	c.prog.assign = map[int]func([]int){}
	start := len(c.tables[0].rows)
	c.rel = processRelation{whole: true, cells: map[string]*processCell{}, level: -1, count: &start}
	list := []string{"i", "i AS o"}
	for _, field := range c.tables[0].order {
		list = append(list, c.physical(&processCell{form: cellInput, field: field, ptr: "i", prefix: basePrefix(c.tables[0].column(field).id)})[1:]...)
	}
	c.rel.from, err = c.build.Emit("SELECT " + strings.Join(list, ", ") + " FROM t0")
	return err
}

// finish 核对血缘规模与查询长度。
func (c *processCompiler) finish() error {
	if c.pairs > maxProcessPairs {
		return datafusion.No("血缘对照超过 %d 行", maxProcessPairs)
	}
	c.prog.stages = c.build.Stages
	return c.build.Check(append(slices.Clone(c.prog.extra), c.prog.sql)...)
}

// compileProcess 编译一段步骤。返回步骤本身的校验错误或编译限额。
func compileProcess(p processPlan) (*processCompiler, error) {
	main := &processTable{}
	for _, r := range p.state.rows {
		main.rows = append(main.rows, r.data)
	}
	extra, err := undeclaredFields(main.rows, p.state.columns)
	if err != nil {
		return nil, err
	}
	needs, tables := map[processNeed]bool{}, []*processTable{main}
	for {
		c := &processCompiler{tables: tables[:1], needs: needs, bound: max(1, len(main.rows))}
		if err := c.compile(p, extra, tables); err != nil {
			return nil, err
		}
		if !c.dirty {
			return c, nil
		}
		// 关联的输入在下一遍沿用已扫描的概况。
		tables = c.tables
	}
}

// undeclaredFields 找出数据行中有、列声明中没有的字段。各行不一致时，字段能否解析取决于当时的首行，不翻译。
func undeclaredFields(rows []body, columns []engine.Column) (body, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	declared := map[string]bool{}
	for _, c := range columns {
		declared[c.Field] = true
	}
	var first body
	for i, row := range rows {
		n := 0
		for field := range row {
			if declared[field] {
				continue
			}
			n++
			if i == 0 {
				if first == nil {
					first = body{}
				}
				first[field] = nil
			} else if _, ok := first[field]; !ok {
				return nil, datafusion.No("各行的未声明字段不一致")
			}
		}
		if n != len(first) {
			return nil, datafusion.No("各行的未声明字段不一致")
		}
	}
	return first, nil
}

// compile 依次翻译各步骤。known 是上一遍已扫描的输入。
func (c *processCompiler) compile(p processPlan, sample body, known []*processTable) error {
	if err := c.begin(); err != nil {
		return err
	}
	columns := p.state.columns
	names, keys, ties := maps.Clone(p.state.names), p.state.keys, p.state.ties
	grouped := p.state.grouped
	for at := p.from; at < p.to; at++ {
		step := p.steps[at]
		step.Op = strings.ToLower(strings.TrimSpace(step.Op))
		inner, titles, err := expandProcessStep(step, columns)
		if err != nil {
			return err
		}
		resolve, source := p.resolve, p.state.source
		if step.Op == "custom" {
			resolve, source = nil, ""
		}
		before := columns
		var parts []body
		var detail body
		for k, one := range inner {
			atom := &processAtom{outer: at, inner: k, step: one, in: c.rel.count}
			if titles != nil {
				atom.name, atom.composite = titles[k], step.call
			}
			next, err := c.schema(atom, columns, sample, resolve, source, names)
			if err != nil {
				if e, ok := err.(*processStepError); ok && strings.Contains(err.Error(), "unknown field") {
					e.hint = fmt.Sprintf("; fields available at this step (input %s): %s", p.state.input, columnFieldList(columns, 40))
				}
				return err
			}
			c.prog.atoms = append(c.prog.atoms, atom)
			if one.Op == "pivot" {
				if atom.values = p.pivots[[2]int{at, k}]; atom.values == nil {
					return c.distinct(atom)
				}
				if next = c.pivoted(atom, columns, sample); c.failed != nil {
					return nil
				}
			}
			// 只有链路中唯一一次截取才需要截取前的来源，之后再筛选或截取时记录作废。
			last := !slices.ContainsFunc(inner[k+1:], limitsAgain) && !slices.ContainsFunc(p.steps[at+1:], limitsAgain)
			snapshot := one.Op == "limit" && last && !p.state.cut.seen ||
				step.Op == "filter" && grouped && p.state.beforeGroupFilter == nil
			tie := ""
			if step.Op == "limit" {
				tie = ties.field
			}
			c.at = atom
			if err := c.step(atom, columns, next, sample, resolve, snapshot, tie); err != nil {
				return err
			}
			atom.out = c.rel.count
			sample = nextSample(atom, sample, columns, next)
			columns, detail = next, atom.detail
			parts = append(parts, body{"op": one.Op, "detail": atom.detail})
		}
		if step.Op == "custom" {
			detail = body{"steps": parts}
		}
		if err := keys.apply(step.Op, detail, p.resolve, before); err != nil {
			return &processStepError{index: at + 1, op: step.Op, err: err}
		}
		if step.Op != "limit" {
			ties.observe(step.Op, nil, detail, step.Count)
		}
		grouped = grouped || step.Op == "aggregate"
	}
	c.flush()
	c.prog.columns, c.prog.out = columns, c.rel
	c.prog.sql = c.build.Query("SELECT " + strings.Join(c.delivered(), ", ") + " FROM " + c.rel.from + " ORDER BY o")
	return c.finish()
}

// limitsAgain 判断步骤是否会使此前的截取记录作废（见 limitTracker.observe）。
func limitsAgain(s mcpProcessStep) bool {
	op := strings.ToLower(strings.TrimSpace(s.Op))
	return op == "filter" || op == "limit" || op == "custom"
}

// expandProcessStep 把组合算子换成内部步骤，其他步骤原样返回。脚本在引擎之外执行，不会出现在这里。
func expandProcessStep(step mcpProcessStep, columns []engine.Column) ([]mcpProcessStep, []string, error) {
	if step.Op != "custom" {
		return []mcpProcessStep{step}, nil, nil
	}
	call := step.call
	d := call.definition
	if err := checkFieldArguments(d, call.params, columns); err != nil {
		return nil, nil, err
	}
	values := compositeValues(d, call.params)
	var out []mcpProcessStep
	var titles []string
	for _, item := range d.Flow {
		filled, err := fillStep(item, composedOperator(d.Operators, item), values)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, filled)
		titles = append(titles, compositeStepName(d.Operators, item))
	}
	return out, titles, nil
}

// schema 解析步骤元数据，取得校验结论、列与说明。计数留待引擎返回后补写。
func (c *processCompiler) schema(atom *processAtom, columns []engine.Column, sample body, resolve mcpProcessResolver, source string, names map[string]string) ([]engine.Column, error) {
	if !datafusion.HasProcess(atom.step.Op) {
		if atom.step.Op == "sql" {
			return nil, failedProcessStep(atom, fmt.Errorf("已停用临时 SQL 加工，请使用声明式计算步骤"))
		}
		return nil, failedProcessStep(atom, fmt.Errorf("unsupported op %q (allowed: filter, derive, aggregate, sort, select, limit, join, window, compare_period, pivot, custom)", atom.step.Op))
	}
	// 被关联的数据集只留首行，供解析未声明的字段。
	first := func(id string) (conclusionDatasetInput, bool) {
		in, ok := resolve(id)
		in.Rows = in.Rows[:min(1, len(in.Rows))]
		return in, ok
	}
	probe := mcpProcessResolver(first)
	if resolve == nil {
		probe = nil
	}
	run := func(rows []processedRow) ([]engine.Column, body, error) {
		_, next, detail, err := describeProcessStep(rows, columns, atom.step, probe, source, names)
		return next, detail, err
	}
	next, detail, err := run(nil)
	if len(sample) > 0 {
		var again error
		empty := err != nil
		if next, detail, again = run([]processedRow{{data: sample}}); again != nil {
			err = again
		} else {
			atom.sampled, err = empty, nil
		}
	}
	if err != nil {
		return nil, failedProcessStep(atom, err)
	}
	atom.detail = detail
	return next, nil
}

// nextSample 推算下一步可见的未声明字段。
func nextSample(atom *processAtom, sample body, before, after []engine.Column) body {
	if sample == nil {
		return nil
	}
	switch atom.step.Op {
	case "select", "aggregate", "pivot":
		return nil
	case "derive", "join", "window", "compare_period":
		out := cloneBody(sample)
		for _, col := range after {
			delete(out, col.Field)
		}
		return out
	}
	return sample
}

// step 翻译一个步骤的计算。columns 为进入时的列，next 为之后的列。
func (c *processCompiler) step(atom *processAtom, columns, next []engine.Column, sample body, resolve mcpProcessResolver, snapshot bool, tie string) error {
	bodies := []body(nil)
	if len(sample) > 0 {
		bodies = []body{sample}
	}
	switch s := atom.step; s.Op {
	case "filter":
		any, _ := parseMatch(s.Match)
		conds, err := compileFilterConditions(columns, bodies, s.Conditions)
		if err != nil {
			return datafusion.No("步骤未通过校验")
		}
		if snapshot {
			origin := c.origin(c.rel.from)
			atom.entering = &origin
		}
		in := c.rel.count
		if err := c.filter(conds, any); err != nil {
			return err
		}
		out := c.rel.count
		c.prog.after = append(c.prog.after, func() { atom.detail["droppedRows"] = *in - *out })
	case "derive":
		return c.derive(atom, columns, bodies)
	case "aggregate":
		return c.aggregate(atom, columns, bodies)
	case "sort":
		return c.sort(orderSpecs(atom.detail))
	case "select":
		fields, _ := atom.detail["fields"].([]string)
		cells := make(map[string]*processCell, len(fields))
		for _, f := range fields {
			cells[f] = c.lookup(f)
		}
		c.rel.whole, c.rel.cells = false, cells
	case "limit":
		return c.limit(atom, snapshot, tie)
	case "join":
		return c.join(atom, columns, next, resolve)
	case "window":
		return c.window(atom)
	case "compare_period":
		return c.comparePeriod(atom)
	case "pivot":
		return c.pivot(atom, columns, bodies)
	}
	return nil
}

// filter 只保留满足条件的行，并登记留下的行数。
func (c *processCompiler) filter(conds []compiledCondition, any bool) error {
	where, err := c.conditions(conds, any)
	if err != nil {
		return err
	}
	c.flush()
	if c.rel.from, err = c.build.Emit("SELECT * FROM " + c.rel.from + " WHERE " + where); err != nil {
		return err
	}
	c.rel.count = c.measure("COUNT(*)")
	return nil
}

// with 返回增加或改写一列后的列集合，不改动原集合。
func (r processRelation) with(field string, cell *processCell) map[string]*processCell {
	out := maps.Clone(r.cells)
	out[field] = cell
	return out
}

// derive 翻译公式与分类。公式的结果按 6 位小数取整，与平台逐步取整的口径一致。
func (c *processCompiler) derive(atom *processAtom, columns []engine.Column, sample []body) error {
	s, detail := atom.step, atom.detail
	field, _ := detail["field"].(string)
	resolve := func(name string) (string, bool) { return resolveDatasetColumn(columns, sample, name) }
	if strings.TrimSpace(s.Expr) != "" {
		node, _, err := compileMCPExpr(s.Expr, resolve)
		if err != nil {
			return datafusion.No("步骤未通过校验")
		}
		v, err := c.expr(node)
		var cell *processCell
		if b, ok := node.(mcpExprBinary); ok && b.op == '*' && err != nil && strings.Contains(err.Error(), "乘积超过") {
			cell, err = c.exactProduct(node)
		} else if err == nil {
			cell, err = c.settle(v.numeric())
		}
		if err != nil {
			return err
		}
		c.rel.cells = c.rel.with(field, cell)
		nulls := c.measure("COUNT(*) - COUNT(" + cell.sql + ")")
		c.prog.after = append(c.prog.after, func() { detail["nullRows"] = *nulls })
		return nil
	}
	cell := &processCell{form: cellCase}
	add := func(value any) error {
		part, err := c.caseValue(value, resolve)
		if err == nil {
			cell.parts = append(cell.parts, part)
		}
		return err
	}
	hit := "CASE"
	for j, one := range s.Cases {
		any, _ := parseMatch(one.Match)
		conds, err := compileFilterConditions(columns, sample, one.When)
		if err != nil {
			return datafusion.No("步骤未通过校验")
		}
		when, err := c.conditions(conds, any)
		if err != nil {
			return err
		}
		hit += " WHEN " + when + " THEN " + strconv.Itoa(j)
		if err := add(one.Value); err != nil {
			return err
		}
	}
	if err := add(s.Default); err != nil {
		return err
	}
	var err error
	if cell.hit, err = c.extend("CAST(" + hit + " ELSE " + strconv.Itoa(len(s.Cases)) + " END AS BIGINT)"); err != nil {
		return err
	}
	c.rel.cells = c.rel.with(field, cell)
	list, _ := detail["cases"].([]body)
	counts := make([]*int, len(cell.parts))
	for j := range counts {
		counts[j] = c.measure("COUNT(*) FILTER (WHERE " + cell.hit + " = " + strconv.Itoa(j) + ")")
	}
	// 命中了文案却因引用的数值为空而没有内容的行另行计数，供核验提示。
	var blanks []string
	for j, part := range cell.parts {
		if part.form == cellPhrase {
			sql, err := c.text(part, codeWhole)
			if err != nil {
				return err
			}
			blanks = append(blanks, "("+cell.hit+" = "+strconv.Itoa(j)+" AND "+sql+" IS NULL)")
		}
	}
	var nulls *int
	if len(blanks) > 0 {
		nulls = c.measure("COUNT(*) FILTER (WHERE " + strings.Join(blanks, " OR ") + ")")
	}
	c.prog.after = append(c.prog.after, func() {
		if nulls != nil {
			detail["nullRows"] = *nulls
		}
		for j, entry := range list {
			entry["rows"] = *counts[j]
		}
		detail["defaultRows"] = *counts[len(list)]
	})
	return nil
}

// caseValue 翻译一个分支的取值：固定值、引用的字段、算式，或由它们拼成的文案。算式与 derive 的 expr 一样按 6 位小数取整。
func (c *processCompiler) caseValue(value any, resolve func(string) (string, bool)) (*processCell, error) {
	parts, err := parseCaseValue(value, resolve)
	if err != nil {
		return nil, datafusion.No("步骤未通过校验")
	}
	if parts == nil {
		return &processCell{form: cellLiteral, value: value}, nil
	}
	cells := make([]*processCell, len(parts))
	for i, part := range parts {
		switch {
		case part.field != "":
			cells[i] = c.lookup(part.field)
		case part.node != nil:
			v, err := c.expr(part.node)
			if err != nil {
				return nil, err
			}
			if cells[i], err = c.settle(v.numeric()); err != nil {
				return nil, err
			}
		default:
			cells[i] = &processCell{form: cellLiteral, value: part.text}
		}
	}
	if len(cells) == 1 {
		return cells[0], nil
	}
	return &processCell{form: cellPhrase, parts: cells}, nil
}

// settle 把一个数值按 6 位小数取整后写为一列。
func (c *processCompiler) settle(n datafusion.Number) (*processCell, error) {
	cells, err := c.settleAll([]datafusion.Number{n})
	if err != nil {
		return nil, err
	}
	return cells[0], nil
}

// settleAll 把各数值按 6 位小数取整后写为列。先把较长的分子分母各写为一列，避免取整公式重复整段表达式。
// 全部数值只增加两层查询，列数多时（行转列可达 60 列）嵌套也不会加深。
func (c *processCompiler) settleAll(list []datafusion.Number) ([]*processCell, error) {
	list = slices.Clone(list)
	emit := func(exprs []string) (err error) {
		if len(exprs) > 0 {
			c.rel.from, err = c.build.Emit("SELECT *, " + strings.Join(exprs, ", ") + " FROM " + c.rel.from)
		}
		return err
	}
	var exprs []string
	for i := range list {
		for _, sql := range []*string{&list[i].SQL, &list[i].Den} {
			if len(*sql) > 16 {
				name := c.fresh()
				exprs = append(exprs, *sql+" AS "+name)
				*sql = name
			}
		}
	}
	if err := emit(exprs); err != nil {
		return nil, err
	}
	exprs = nil
	cells := make([]*processCell, len(list))
	for i, n := range list {
		n, err := roundNumber(n, 6)
		if err != nil {
			return nil, err
		}
		name := c.fresh()
		exprs = append(exprs, n.SQL+" AS "+name)
		cells[i] = &processCell{form: cellNumber, sql: name, digits: n.N}
	}
	return cells, emit(exprs)
}

// hoist 把分子与分母写为列，后面只引用列名。
func (c *processCompiler) hoist(n datafusion.Number) (datafusion.Number, error) {
	var err error
	for _, sql := range []*string{&n.SQL, &n.Den} {
		if len(*sql) > 16 {
			if *sql, err = c.extend(*sql); err != nil {
				return n, err
			}
		}
	}
	return n, nil
}

// sort 按各字段排序，相同取值保持原次序。
func (c *processCompiler) sort(order []orderSpec) error {
	c.flush()
	parts, err := c.ordering(order, "排序")
	if err != nil {
		return err
	}
	c.store("SELECT " + strings.Join(c.live(), ", ") + ", CAST(ROW_NUMBER() OVER (ORDER BY " + strings.Join(append(parts, "o"), ", ") + ") AS BIGINT) AS o FROM " + c.rel.from)
	return nil
}

// ordering 生成各排序字段的排序项。空值小于任何取值，指定 nullsLast 时排在最后；全为空值的字段不影响次序，略去。
func (c *processCompiler) ordering(order []orderSpec, use string) ([]string, error) {
	var parts []string
	for _, o := range order {
		sql, err := c.ordered(c.lookup(o.field), use)
		if err != nil {
			return nil, err
		}
		if sql != "" {
			parts = append(parts, sql+datafusion.Order{Desc: o.desc, NullsFirst: !o.desc && !o.nullsLast}.Direction())
		}
	}
	return parts, nil
}

// orderSpecs 从步骤说明中取回已解析的排序字段。
func orderSpecs(detail body) []orderSpec {
	list, _ := detail["orderBy"].([]body)
	out := make([]orderSpec, len(list))
	for i, o := range list {
		out[i].field, _ = o["field"].(string)
		out[i].desc = o["direction"] == "desc"
		out[i].nullsLast = o["nulls"] == "last"
	}
	return out
}

// ordered 返回可直接比较大小的列，空串表示全为空值。
//
// 混合列使用全序键，避免按两两类型选择比较方式造成循环次序。
func (c *processCompiler) ordered(cell *processCell, use string) (string, error) {
	t, err := c.traits(cell)
	switch {
	case err != nil:
		return "", err
	case t.loop || t.number && t.text:
		key, e := c.text(cell, codeKey)
		if e != nil {
			return "", e
		}
		// 空值由 ORDER BY 的 NULLS FIRST/LAST 控制。空字符串、数值及普通文本按固定顺序比较。
		return "CASE WHEN " + key + " IS NULL THEN NULL WHEN " + key + " = 'str:' THEN '0' WHEN starts_with(" + key + ", 'num:') THEN '1' || rh_key(substr(" + key + ", 5)) ELSE '2' || " + key + " END", nil
	case t.number:
		n, err := c.number(cell)
		return n.SQL, err
	case t.text:
		return c.text(cell, codeOrder)
	}
	return "", nil
}

// limit 取前若干行。tie 为当前排序的首个字段，非空时另计算与最后一行并列而被舍去的行数。
func (c *processCompiler) limit(atom *processAtom, snapshot bool, tie string) error {
	if snapshot {
		origin := c.origin(c.rel.from)
		atom.entering = &origin
	}
	n := strconv.Itoa(atom.step.Count)
	if tie != "" {
		if err := c.tied(atom, tie, n); err != nil {
			return err
		}
	}
	c.flush()
	var err error
	if c.rel.from, err = c.build.Emit("SELECT * FROM " + c.rel.from + " ORDER BY o LIMIT " + n); err != nil {
		return err
	}
	in, out := c.rel.count, new(int)
	c.rel.count = out
	c.prog.after = append(c.prog.after, func() { *out = min(*in, atom.step.Count) })
	return nil
}

// tied 统计截取处的并列。已按该字段排序，与最后保留的一行相同的行必然紧随其后。
func (c *processCompiler) tied(atom *processAtom, field, n string) error {
	keys, err := c.keys(c.lookup(field))
	if err != nil {
		return err
	}
	var present, same []string
	for i := range keys {
		k := strconv.Itoa(i)
		present = append(present, "l.l"+k+" IS NOT NULL")
		same = append(same, "p.p"+k+" IS NOT DISTINCT FROM l.l"+k)
	}
	atom.tied = new(int)
	from := c.rel.from
	c.values("SELECT COUNT(*) AS n FROM (SELECT o AS po, "+strings.Join(numbered(keys, "p"), ", ")+" FROM "+from+") p CROSS JOIN (SELECT o AS lo, "+
		strings.Join(numbered(keys, "l"), ", ")+" FROM (SELECT * FROM "+from+" ORDER BY o LIMIT "+n+") q ORDER BY o DESC LIMIT 1) l WHERE p.po > l.lo AND ("+
		strings.Join(present, " OR ")+") AND "+strings.Join(same, " AND "), []*int{atom.tied})
	return nil
}

// renamer 在重组行时为各列另起列名。wrap 指明新表中如何取得旧列。
type renamer struct {
	c     *processCompiler
	wrap  func(string) string
	seen  map[string]string
	exprs []string
}

// column 返回旧列在新表中的列名。
func (r *renamer) column(old string) string {
	if name := r.seen[old]; name != "" {
		return name
	}
	name := r.c.fresh()
	r.seen[old] = name
	r.exprs = append(r.exprs, r.wrap(old)+" AS "+name)
	return name
}

// cell 返回一列在新表中的描述。
func (r *renamer) cell(old *processCell) *processCell {
	out := *old
	switch old.form {
	case cellInput:
		out.ptr = r.column(old.ptr)
		key := old.prefix + "*"
		if out.prefix = r.seen[key]; out.prefix == "" {
			out.prefix = r.c.fresh() + "_"
			r.seen[key] = out.prefix
			for _, kind := range r.c.codes(old.table, old.field) {
				r.exprs = append(r.exprs, r.wrap(old.prefix+string(kind))+" AS "+out.prefix+string(kind))
			}
		}
	case cellNumber, cellCount:
		out.sql = r.column(old.sql)
	case cellCase, cellPhrase:
		if old.form == cellCase {
			out.hit = r.column(old.hit)
		}
		out.parts = make([]*processCell, len(old.parts))
		for i, part := range old.parts {
			out.parts[i] = r.cell(part)
		}
	}
	return &out
}

// aggregateMetric 是一个待计算的指标。when 非空时只统计使它为真的行（行转列的各列），没有这样的行时结果为空。
type aggregateMetric struct {
	alias, op, field, denominator string
	scale                         *big.Rat
	when                          string
}

// processGrouping 是一次分组：分组字段、指标，以及行转列时各行所属的列号 split。
type processGrouping struct {
	groups  []string
	metrics []aggregateMetric
	split   string
	// always 表示没有分组字段时总是得到一行，即使没有输入行。
	always bool
	// bare 表示不需要还原来源行。
	bare bool
}

// aggregate 翻译分组汇总。
func (c *processCompiler) aggregate(atom *processAtom, columns []engine.Column, sample []body) error {
	groups, _ := atom.detail["groupBy"].([]string)
	metrics, _ := atom.detail["metrics"].([]body)
	list := make([]aggregateMetric, len(metrics))
	for k, m := range metrics {
		one := &list[k]
		one.op, _ = m["op"].(string)
		one.alias, _ = m["alias"].(string)
		one.field, _ = m["field"].(string)
		if one.op == "ratio_of_sums" {
			// 说明中没有比例，从原请求取得。
			var err error
			if one.field, one.denominator, one.scale, err = resolveRatioOfSums(columns, sample, atom.step.Metrics[k]); err != nil {
				return datafusion.No("步骤未通过校验")
			}
		}
	}
	picks := map[string]*int{}
	for _, m := range list {
		if m.op != "max" && m.op != "min" {
			continue
		}
		n, err := c.namePicks(groups, m.field)
		if err != nil {
			return err
		}
		picks[m.alias] = n
	}
	c.prog.after = append(c.prog.after, func() {
		var aliases []string
		for alias, n := range picks {
			if *n > 0 {
				aliases = append(aliases, alias)
			}
		}
		// 只在确有问题时写入说明，供 verdictProblems 提示。
		if slices.Sort(aliases); len(aliases) > 0 {
			atom.detail[namePickKey] = aliases
		}
	})
	if _, err := c.group(processGrouping{groups: groups, metrics: list, always: true}); err != nil {
		return err
	}
	count := c.rel.count
	c.prog.after = append(c.prog.after, func() { atom.detail["groups"] = *count })
	return nil
}

// namePickKey 是步骤说明中记录「按文字取最值而丢掉其他名称」的指标的键。
const namePickKey = "namePicks"

// namePicks 登记一个计数：各组内字段的不同名称比组数多出多少，大于 0 表示有的组含多个名称。对这样的字段取最大或最小值，
// 得到的是字符顺序靠后或靠前的一个，与业务上的名次无关。含数字的文字（日期、期间、编码）本身有先后，单个字符多为等级，均不计入。
func (c *processCompiler) namePicks(groups []string, field string) (*int, error) {
	text, err := c.text(c.lookup(field), codeText)
	if err != nil {
		return nil, err
	}
	key := "''"
	for _, g := range groups {
		list, err := c.keys(c.lookup(g))
		if err != nil {
			return nil, err
		}
		for _, k := range list {
			key += " || COALESCE(CAST(" + k + " AS VARCHAR), '') || CHR(1)"
		}
	}
	filter := " FILTER (WHERE CHARACTER_LENGTH(" + text + ") > 1 AND TRANSLATE(" + text + ", '0123456789', '') = " + text + ")"
	return c.measure("COUNT(DISTINCT " + key + " || " + text + ")" + filter + " - COUNT(DISTINCT " + key + ")" + filter), nil
}

// widened 放宽整数位，使按行数累加不会溢出。
func (c *processCompiler) widened(cell *processCell) (datafusion.Number, error) {
	n, err := c.number(cell)
	if err != nil {
		return n, err
	}
	n.N.I += len(strconv.Itoa(c.bound))
	if !n.N.Fits() {
		return n, datafusion.No("合计超过 %d 位", datafusion.MaxDigits)
	}
	n.SQL = datafusion.Cast(n.SQL, n.N)
	return n, nil
}

// size 是行数的位数上界。
func (c *processCompiler) size() datafusion.Digits {
	return datafusion.Digits{I: len(strconv.Itoa(c.bound))}
}

// group 执行一次分组，分组标识为组内首行的次序，因此各组自然按首次出现的次序排列，分组字段取首行的原值。
// 返回带分组标识 g 的明细表。
func (c *processCompiler) group(p processGrouping) (string, error) {
	c.flush()
	var keys []string
	for _, f := range p.groups {
		list, err := c.keys(c.lookup(f))
		if err != nil {
			return "", err
		}
		keys = append(keys, list...)
	}
	over := func(keys []string) string {
		if len(keys) == 0 {
			return ""
		}
		return "PARTITION BY " + strings.Join(keys, ", ")
	}
	single := len(p.groups) == 0 && p.always
	id := "CAST(0 AS BIGINT)"
	if !single {
		id = "MIN(o) OVER (" + over(keys) + ")"
	}
	list := append(c.live(), "o", id+" AS g")
	if p.split != "" {
		keys = append(slices.Clip(keys), p.split)
		list = append(list, p.split)
	}
	// 中位数先在组内排序编号，再取中间一行或两行。同一字段只编号一次。
	type middle struct{ row, count string }
	middles := map[string]middle{}
	for _, m := range p.metrics {
		if m.op != "median" || middles[m.field].row != "" {
			continue
		}
		n, err := c.number(c.lookup(m.field))
		if err != nil {
			return "", err
		}
		mid := middle{c.fresh(), c.fresh()}
		middles[m.field] = mid
		list = append(list, "CAST(ROW_NUMBER() OVER ("+over(keys)+" ORDER BY "+n.SQL+" ASC NULLS LAST, o) AS BIGINT) AS "+mid.row,
			"CAST(COUNT("+n.SQL+") OVER ("+over(keys)+") AS BIGINT) AS "+mid.count)
	}
	c.store("SELECT " + strings.Join(list, ", ") + " FROM " + c.rel.from)
	members := c.rel.from
	level := c.rel.level
	if !p.bare {
		c.prog.levels = append(c.prog.levels, c.origin(members, "g"))
		level = len(c.prog.levels) - 1
	}

	first := &renamer{c: c, seen: map[string]string{}, wrap: func(col string) string { return "FIRST_VALUE(" + col + " ORDER BY o)" }}
	cells := make(map[string]*processCell, len(p.groups)+len(p.metrics))
	for _, f := range p.groups {
		cells[f] = first.cell(c.lookup(f))
	}
	exprs := first.exprs
	// pending 是需要在汇总之后取整的指标。
	pending := map[string]datafusion.Number{}
	for _, m := range p.metrics {
		delete(pending, m.alias)
		cell, more, n, err := c.metric(m, middles[m.field].row, middles[m.field].count)
		if err != nil {
			return "", err
		}
		exprs = append(exprs, more...)
		if cells[m.alias] = cell; cell == nil {
			pending[m.alias] = n
		}
	}
	head, tail := "g AS i, g AS o", " GROUP BY g"
	if single {
		head, tail = "CAST(0 AS BIGINT) AS i, CAST(0 AS BIGINT) AS o", ""
	}
	from, err := c.build.Emit("SELECT " + strings.Join(append([]string{head}, exprs...), ", ") + " FROM " + members + tail)
	if err != nil {
		return "", err
	}
	c.rel = processRelation{from: from, cells: cells, level: level, count: new(int)}
	aliases := slices.Sorted(maps.Keys(pending))
	numbers := make([]datafusion.Number, len(aliases))
	for i, alias := range aliases {
		numbers[i] = pending[alias]
	}
	settled, err := c.settleAll(numbers)
	if err != nil {
		return "", err
	}
	for i, alias := range aliases {
		cells[alias] = settled[i]
	}
	at := c.store("SELECT o, " + strings.Join(c.live(), ", ") + " FROM " + c.rel.from)
	count := c.rel.count
	c.prog.assign[at] = func(got []int) { *count = got[0] }
	return members, nil
}

// metric 翻译一个指标，返回汇总时须计算的各列。cell 为空时结果是 n，须在汇总之后取整。row 与 count 供中位数使用。
func (c *processCompiler) metric(m aggregateMetric, row, count string) (cell *processCell, exprs []string, n datafusion.Number, err error) {
	add := func(sql string) string {
		name := c.fresh()
		exprs = append(exprs, sql+" AS "+name)
		return name
	}
	// where 合并指标自身的条件与所属列的条件。
	where := func(conds ...string) string {
		if m.when != "" {
			conds = append(conds, m.when)
		}
		if len(conds) == 0 {
			return ""
		}
		return " FILTER (WHERE " + strings.Join(conds, " AND ") + ")"
	}
	total := func(field string) (datafusion.Number, error) {
		n, err := c.widened(c.lookup(field))
		if err == nil {
			n.SQL = add(datafusion.Cast("SUM("+n.SQL+")"+where(), n.N))
		}
		return n, err
	}
	source := c.lookup(m.field)
	switch m.op {
	case "count":
		sql := "COUNT(*)"
		if m.field == "" {
			sql += where()
		} else {
			present, err := c.present(source)
			if err != nil {
				return nil, nil, n, err
			}
			sql += where(present)
		}
		if m.when != "" {
			sql = "NULLIF(" + sql + ", 0)"
		}
		cell = &processCell{form: cellCount, sql: add(sql), digits: c.size()}
	case "count_distinct":
		keys, err := c.keys(source)
		if err != nil {
			return nil, nil, n, err
		}
		for i, key := range keys {
			keys[i] = "COUNT(DISTINCT " + key + ")"
		}
		cell = &processCell{form: cellCount, sql: add(strings.Join(keys, " + ")), digits: c.size()}
	case "sum", "avg":
		if n, err = total(m.field); err == nil && m.op == "avg" {
			value, _ := c.number(source)
			n, err = withCount(n, add("NULLIF("+datafusion.Cast("COUNT("+value.SQL+")"+where(), c.size())+", 0)"), c.size())
		}
	case "median":
		if n, err = c.number(source); err != nil {
			return nil, nil, n, err
		}
		filter := where(row+" IN (("+count+" + 1) / 2, ("+count+" + 2) / 2)", n.SQL+" IS NOT NULL")
		if n.N.I++; !n.N.Fits() {
			return nil, nil, n, datafusion.No("合计超过 %d 位", datafusion.MaxDigits)
		}
		n.SQL = add(datafusion.Cast("SUM("+datafusion.Cast(n.SQL, n.N)+")"+filter, n.N))
		digits := datafusion.Digits{I: 1}
		n, err = withCount(n, add("NULLIF("+datafusion.Cast("COUNT(*)"+filter, digits)+", 0)"), digits)
	case "ratio_of_sums":
		num, err := total(m.field)
		if err != nil {
			return nil, nil, n, err
		}
		den, err := total(m.denominator)
		if err != nil {
			return nil, nil, n, err
		}
		n, err = c.scaled(num, den, m.scale)
		return nil, exprs, n, err
	case "min", "max":
		value, err := c.ordered(source, "取最值的")
		if err != nil {
			return nil, nil, n, err
		}
		if value == "" {
			return &processCell{form: cellLiteral}, nil, n, nil
		}
		direction := " ASC"
		if m.op == "max" {
			direction = " DESC"
		}
		best := &renamer{c: c, seen: map[string]string{}, wrap: func(col string) string {
			return "FIRST_VALUE(" + col + " ORDER BY " + value + direction + ", o)" + where(value+" IS NOT NULL")
		}}
		cell = best.cell(source)
		cell.transport = true
		exprs = append(exprs, best.exprs...)
	default:
		err = datafusion.No("指标 %s 未登记或不符合类型约束", m.op)
	}
	return cell, exprs, n, err
}

// withCount 平均值及中位数需要在整列公分母上继续乘以有效行数。
func withCount(n datafusion.Number, sql string, d datafusion.Digits) (datafusion.Number, error) {
	var err error
	n.Den, n.D, err = datafusion.Multiply(n.Den, n.D, sql, d)
	return n, err
}

// scaled 计算 num / den * scale，除数为零或任一为空时为空。
func (c *processCompiler) scaled(num, den datafusion.Number, scale *big.Rat) (datafusion.Number, error) {
	ratio, err := quotient(num, den)
	if err != nil {
		return ratio, err
	}
	factor, err := datafusion.Constant(scale)
	if err != nil {
		return ratio, err
	}
	return ratio.Times(factor)
}

// join 翻译按键带入字段。右侧同键的行合并为一行，取首行的字段；是否冲突由平台核对，见 processProgram.conflict。
func (c *processCompiler) join(atom *processAtom, columns, next []engine.Column, resolve mcpProcessResolver) error {
	c.flush()
	right, ok := resolve(atom.step.With)
	if !ok {
		return datafusion.No("步骤未通过校验")
	}
	at := len(c.prog.joins) + 1
	if at == len(c.tables) {
		c.tables = append(c.tables, &processTable{rows: right.Rows})
	}
	c.tables[at].rows = right.Rows
	table := c.tables[at]
	c.pairs += len(right.Rows)
	plan := processJoinPlan{table: at, right: right}
	plan.source, _ = atom.detail["source"].(string)
	on, _ := atom.detail["on"].([]body)
	var left, dict, match []string
	for _, k := range on {
		l, r := k["left"].(string), k["right"].(string)
		plan.keys = append(plan.keys, r)
		cell := &processCell{form: cellInput, table: at, field: r, ptr: "i", prefix: basePrefix(table.column(r).id)}
		a, b, err := c.pairKeys(c.lookup(l), cell)
		if err != nil {
			return err
		}
		left, dict = append(left, a...), append(dict, b...)
	}
	for i := range left {
		k := strconv.Itoa(i)
		match = append(match, "l.lk"+k+" IS NOT DISTINCT FROM r.rk"+k)
	}
	var codes []string
	outer := map[string]string{}
	fields, _ := atom.detail["fields"].(map[string]string)
	for f, name := range fields {
		outer[name] = f
	}
	for _, col := range next[len(columns):] {
		plan.fields = append(plan.fields, outer[col.Field])
	}
	for _, f := range plan.fields {
		table.column(f)
	}
	for _, f := range table.order {
		for _, kind := range c.codes(at, f) {
			codes = append(codes, basePrefix(table.columns[f].id)+string(kind))
		}
	}
	live := c.live()
	keyed := "PARTITION BY " + strings.Join(dict, ", ")
	source := c.rel.from
	c.store("SELECT " + strings.Join(append([]string{"i"}, codes...), ", ") + ", MIN(i) OVER (" + keyed + ") AS rep, CAST(COUNT(*) OVER (" + keyed + ") AS BIGINT) AS dup, " +
		strings.Join(numbered(dict, "rk"), ", ") + " FROM t" + strconv.Itoa(at))
	members := c.rel.from

	taken := c.fresh()
	list := []string{"l.o", "r.i AS " + taken}
	for _, col := range live {
		list = append(list, "l."+col)
	}
	brought := &renamer{c: c, seen: map[string]string{"i": taken}, wrap: func(col string) string { return "r." + col }}
	cells := maps.Clone(c.rel.cells)
	for _, f := range plan.fields {
		cells[fields[f]] = brought.cell(&processCell{form: cellInput, table: at, field: f, ptr: "i", prefix: basePrefix(table.columns[f].id)})
	}
	kind := "LEFT"
	if atom.detail["how"] == "inner" {
		kind = "INNER"
	}
	c.store("SELECT " + strings.Join(append(list, brought.exprs...), ", ") + " FROM (SELECT o, " + strings.Join(live, ", ") + ", " + strings.Join(numbered(left, "lk"), ", ") +
		" FROM " + source + ") l " + kind + " JOIN (SELECT * FROM " + members + " WHERE i = rep) r ON " + strings.Join(match, " AND "))
	c.prog.extra = append(c.prog.extra, c.build.Query("SELECT m.rep, m.i, q.f AS o FROM "+members+" m JOIN (SELECT "+taken+" AS u, MIN(o) AS f FROM "+c.rel.from+
		" WHERE "+taken+" IS NOT NULL GROUP BY "+taken+") q ON m.rep = q.u WHERE m.dup > 1 ORDER BY q.f, m.i"))
	plan.extra = len(c.prog.extra) - 1
	c.prog.joins = append(c.prog.joins, plan)
	k := len(c.prog.joins) - 1
	c.check(func(frames []*processFrame) error { return c.prog.joins[k].verify(frames[plan.extra]) })
	c.rel.cells = cells
	c.rel.joins = append(slices.Clip(c.rel.joins), processJoinRef{taken, len(c.prog.joins) - 1})
	in, matched := c.rel.count, c.measure("COUNT("+taken+")")
	if kind == "INNER" {
		c.rel.count = matched
	}
	c.prog.after = append(c.prog.after, func() {
		atom.detail["matchedRows"], atom.detail["unmatchedRows"] = *matched, *in-*matched
	})
	return nil
}

// value 按引擎返回的一行还原业务取值。
func (c *processCompiler) value(cell *processCell, f *processFrame, row int) any {
	var out any
	switch cell.form {
	case cellInput:
		if at := f.ints[cell.ptr][row]; at >= 0 {
			out = c.tables[cell.table].rows[at][cell.field]
		}
	case cellNumber:
		if x := f.numbers[cell.sql][row]; x != nil {
			out = formatRatValue(x)
		}
	case cellCount:
		if n := f.ints[cell.sql][row]; n >= 0 {
			out = n
		}
	case cellLiteral:
		out = cell.value
	case cellCase:
		if hit := f.ints[cell.hit][row]; hit >= 0 {
			out = c.value(cell.parts[hit], f, row)
		}
	case cellPhrase:
		text := ""
		for _, part := range cell.parts {
			v := c.value(part, f, row)
			if v == nil {
				return nil
			}
			text += fmt.Sprint(v)
		}
		out = text
	}
	if cell.transport {
		return transportScalar(out)
	}
	return out
}

// constantCell 解析一个写明的取值，用法与输入字段相同。
func constantCell(v any) (*processColumn, error) {
	col := scanProcessColumn(1, func(int) any { return v })
	if col.odd != "" {
		return nil, datafusion.No("步骤中的%s", col.odd)
	}
	return col, nil
}

// rational 返回解析所得的数值，不是数值时为 nil。
func (c *processColumn) rational() *big.Rat { return c.numbers[0] }

// failedProcessStep 生成原有的步骤报错。组合算子内的步骤另指明是其中第几步。
func failedProcessStep(atom *processAtom, err error) error {
	if atom.composite != nil {
		return &processStepError{index: atom.outer + 1, op: "custom", err: namedCompositeError(atom.composite.definition.Name, compositeError{atom.inner + 1, atom.name, err})}
	}
	return &processStepError{index: atom.outer + 1, op: atom.step.Op, err: err}
}
