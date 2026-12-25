package engine

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Relation 固定来源修订、可见字段及逐步转换。仅保存受限参数，明细只在一次授权执行内存在。
type Relation struct {
	APIInputs       []ChainInput `json:"apiInputs,omitempty"`
	Version         int          `json:"version"`
	Dataset         string       `json:"dataset"`
	Fields          []RelColumn  `json:"fields"`
	Steps           []RelStep    `json:"steps,omitempty"`
	Month           string       `json:"month,omitempty"`
	SplitMonthInput string       `json:"splitMonthInput,omitempty"`
}

// RelColumn 用编号绑定来源，业务名称仅用于解析。派生列以其别名作为后续步骤的编号。
type RelColumn struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// RelStep 的右输入只能是另一份已绑定的只读计划。Args 永远不会发送给数据库执行。
type RelStep struct {
	Params map[int]*ChainParam `json:"params,omitempty"`
	Op     string              `json:"op"`
	Args   []string            `json:"args,omitempty"`
	Right  *Relation           `json:"right,omitempty"`
}

// RelTable 提供发布所需的列顺序和完整行。行中的数字在最终输出前使用精确有理数。
type RelTable struct {
	Columns []RelColumn
	Rows    [][]any
}
type relSchema []RelColumn
type relRun struct {
	ctx     context.Context
	dry     bool
	data    map[string]Result
	trace   map[string]*OperatorTrace
	work    int
	nodes   int
	peak    int
	saved   map[string]RelTable
	sources map[string]*Relation
	// 空输入编译时提取已检查的参数，磁盘与内存执行器共享同一套表达式和类型校验。
	joinSpec   *joinSpec
	aggSpec    *aggSpec
	windowSpec *windowSpec
	// projectSpec 取出投影步骤已绑定的表达式，供 DataFusion 编译使用。
	projectSpec *[]*relExpr
}

// index 先匹配稳定编号，再按唯一业务名称解析；显式拒绝同名字段的隐式选择。
func (s relSchema) index(name string) (int, error) {
	found := -1
	for i, f := range s {
		if name == f.ID {
			return i, nil
		}
		if name == f.Name {
			if found != -1 {
				found = -2
			} else {
				found = i
			}
		}
	}
	if found == -2 {
		return -1, errors.New("字段名称重复，请改用编号")
	}
	if found < 0 {
		return -1, fmt.Errorf("字段 %q 不存在或未获授权", name)
	}
	return found, nil
}

// relColumn 统一派生字段的输出契约。
func relColumn(name, typ string) RelColumn { return RelColumn{ID: name, Name: name, Type: typ} }

// relNumber 保留整数与十进制的可比较性。
func relNumber(t string) bool { return t == "integer" || t == "decimal" }

// commonType 在编译时检查类型兼容性；无类型 NULL 由非空一侧决定。
func commonType(a, b string) string {
	if a == b || b == "null" {
		return a
	}
	if a == "null" {
		return b
	}
	if relNumber(a) && relNumber(b) {
		return "decimal"
	}
	if a == "string" && (b == "date" || b == "timestamp") || b == "string" && (a == "date" || a == "timestamp") {
		return "string"
	}
	return ""
}

// relTimestamp 保留请求给出的时区供日历函数使用，排序、键和去重按绝对时刻对齐。
type relTimestamp struct{ time.Time }

// String 保留原始时区的显示偏移与有效小数秒。
func (t relTimestamp) String() string { return t.Format(time.RFC3339Nano) }

// relHashValue 为同一时刻的不同偏移生成相同键，保留普通字符串和精确小数原有语义。
func relHashValue(v any) string {
	if t, ok := v.(relTimestamp); ok {
		return t.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprint(v)
}

// relText 仅在输出边界对循环小数舍入。业务比较和去重始终使用有理数。
func relText(v any) string {
	if n, ok := v.(*big.Rat); ok {
		if n.IsInt() {
			return n.Num().String()
		}
		d := new(big.Int).Set(n.Denom())
		p := 0
		for _, base := range []int64{2, 5} {
			count := 0
			for d.BitLen() > 1 && count < 64 && new(big.Int).Mod(d, big.NewInt(base)).Sign() == 0 {
				d.Quo(d, big.NewInt(base))
				count++
			}
			p = max(p, count)
		}
		if d.BitLen() > 1 {
			p = 24
		}
		return strings.TrimRight(strings.TrimRight(n.FloatString(max(p, 1)), "0"), ".")
	}
	return fmt.Sprint(v)
}

// Value 将精确值转换为平台直接支持的标量。大整数禁止经浏览器发生精度损失。
func (t RelTable) Value(row []any, i int) (any, error) {
	if row[i] == nil {
		return nil, nil
	}
	v := row[i]
	if stamp, ok := v.(relTimestamp); ok {
		v = stamp.String()
	}
	k := t.Columns[i].Type
	if n, ok := v.(*big.Rat); ok {
		if k == "integer" && n.IsInt() && n.Num().IsInt64() {
			v = n.Num().Int64()
		} else {
			v = relText(v)
		}
	}
	if _, ok := normalized(k, v); !ok {
		return nil, fmt.Errorf("输出列 %s 超出类型或精度范围", t.Columns[i].Name)
	}
	return v, nil
}

// relKey 使用长度和类型标记隔离 NULL、空字符串、分隔符和不同组合键。数值按约分结果去重。
func relKey(row []any, keys []int) string {
	var b strings.Builder
	for _, i := range keys {
		v := row[i]
		if v == nil {
			b.WriteString("N")
			continue
		}
		s := relHashValue(v)
		b.WriteString(strconv.Itoa(len(s)))
		b.WriteByte(':')
		b.WriteString(s)
	}
	return b.String()
}

// relIDs 返回顺序列索引，用于全行 DISTINCT 和集合运算。
func relIDs(count int) []int {
	ids := make([]int, count)
	for i := range ids {
		ids[i] = i
	}
	return ids
}

// relCompare 已在静态阶段检查类型兼容性，空值顺序由调用方指定。
func relCompare(a, b any) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		return -1
	}
	if b == nil {
		return 1
	}
	if n, ok := a.(*big.Rat); ok {
		if m, yes := b.(*big.Rat); yes {
			return n.Cmp(m)
		}
	}
	if x, ok := a.(relTimestamp); ok {
		if y, ok := b.(relTimestamp); ok {
			return x.Compare(y.Time)
		}
		if y, err := relParseDate(relText(b)); err == nil {
			return x.Compare(y)
		}
	} else if y, ok := b.(relTimestamp); ok {
		if x, err := relParseDate(relText(a)); err == nil {
			return x.Compare(y.Time)
		}
	}
	if s, ok := a.(string); ok {
		if t, ok := b.(string); ok {
			return strings.Compare(s, t)
		}
	}
	return strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
}

// check 控制操作放大和取消。不得以局部输出冒充完整结果。
func (r *relRun) check(work int) error {
	r.work += work
	if r.work > 24000000 {
		return errors.New("明细运算超过工作量预算，请缩小范围")
	}
	return r.ctx.Err()
}

// validate 检查每一步的字段输出、行数和暂存空间，阻止笛卡尔积或字符串扩展耗尽内存。
func (r *relRun) validate(t RelTable) error {
	if len(t.Columns) == 0 || len(t.Columns) > 256 || len(t.Rows) > MaxOperatorRows || len(t.Columns)*len(t.Rows) > 2000000 {
		return errors.New("明细输出超出字段、行数或单元格预算")
	}
	seen := map[string]bool{}
	for _, f := range t.Columns {
		if seen[f.ID] || strings.TrimSpace(f.ID) == "" || len(f.ID) > 256 || !supportedType(f.Type) || f.Type == "stringList" {
			return fmt.Errorf("输出字段 %s 为空、重复或类型无效", f.ID)
		}
		seen[f.ID] = true
	}
	n := len(t.Rows) * 24
	for _, row := range t.Rows {
		if len(row) != len(t.Columns) {
			return errors.New("行与字段数不一致")
		}
		for _, v := range row {
			n += 16
			switch x := v.(type) {
			case string:
				n += len(x)
			case *big.Rat:
				n += 64 + (x.Num().BitLen()+x.Denom().BitLen())/8
			}
		}
		if n > 64<<20 {
			return errors.New("明细运算超过 64 MiB 预算")
		}
	}
	r.peak = max(r.peak, n)
	return r.check(len(t.Rows) * len(t.Columns))
}

// bindRows 仅接收经过权限投影的完整批次。缺少字段与明确返回空值必须区分。
func (r *relRun) bindRows(q *Relation) (RelTable, error) {
	t := RelTable{Columns: q.Fields}
	if r.dry {
		return t, nil
	}
	src, ok := r.data[q.scanKey()]
	if !ok || src.Truncated || src.ScanLimited || len(src.Rows) > MaxOperatorRows {
		return t, errors.New("缺少完整明细输入")
	}
	byID := map[string]Column{}
	for _, c := range src.Columns {
		byID[c.FieldID] = c
	}
	names := make([]string, len(q.Fields))
	for i, f := range q.Fields {
		c, ok := byID[f.ID]
		if !ok || c.Type != f.Type {
			return t, errors.New("明细字段不可见或类型已变更")
		}
		names[i] = c.Field
	}
	for _, in := range src.Rows {
		if err := r.check(len(names)); err != nil {
			return t, err
		}
		row := make([]any, len(names))
		for i, k := range names {
			v, exists := in.Data[k]
			if !exists {
				return t, errors.New("明细缺少必要字段")
			}
			if v != nil && q.Fields[i].Type == "timestamp" {
				stamp, err := time.Parse(time.RFC3339Nano, fmt.Sprint(v))
				if err != nil {
					return t, errors.New("明细时间戳无效")
				}
				v = relTimestamp{stamp}
			}
			if v != nil && relNumber(q.Fields[i].Type) {
				n := decimalOperand(fmt.Sprint(v))
				if n == nil {
					return t, errors.New("明细包含无效十进制数")
				}
				v = n
			}
			row[i] = v
		}
		t.Rows = append(t.Rows, row)
	}
	return t, nil
}

// Schema 使用与执行相同的解析器做空输入静态检查。嵌套来源同样必须符合授权字典。
func (q *Relation) Schema(fields map[string]map[string]string) ([]RelColumn, error) {
	r := relRun{ctx: context.Background(), dry: true, saved: map[string]RelTable{}}
	t, err := r.execute(q, fields, 0)
	if err != nil {
		return nil, err
	}
	return t.Columns, nil
}

// Evaluate 执行已冻结的只读链。失败后不返回任何中间行。
func (q *Relation) Evaluate(ctx context.Context, data map[string]Result, trace map[string]*OperatorTrace) (RelTable, int, error) {
	r := relRun{ctx: ctx, data: data, trace: trace, saved: map[string]RelTable{}}
	t, err := r.execute(q, nil, 0)
	if err != nil {
		return RelTable{}, r.peak, err
	}
	return t, r.peak, nil
}

// execute 先求右侧子链再应用当前节点。独立计量每步，遇到错误保留定位信息。
func (r *relRun) execute(q *Relation, fields map[string]map[string]string, depth int) (RelTable, error) {
	var t RelTable
	if q == nil || q.Version != 1 || depth > 8 || q.Dataset == "" || len(q.Fields) > 256 {
		return t, errors.New("明细链的来源、版本或嵌套层级无效")
	}
	// 同源自连接共享一次扫描。不能让首个分支的月份或字段悄悄取代其他分支的读取要求。
	if r.sources == nil {
		r.sources = map[string]*Relation{}
	}
	if prev := r.sources[q.scanKey()]; prev != nil && (prev.Month != q.Month || prev.SplitMonthInput != q.SplitMonthInput || !slices.Equal(prev.Fields, q.Fields)) {
		return t, errors.New("同一数据集的读取字段、月份和分月输入必须一致")
	}
	r.sources[q.scanKey()] = q
	if len(r.sources) > 16 {
		return t, errors.New("明细来源超过 16 个")
	}
	if fields != nil {
		for _, f := range q.Fields {
			if fields[q.Dataset][f.ID] != f.Type {
				return t, errors.New("来源字段未授权或类型不匹配")
			}
		}
	}
	var err error
	t, err = r.bindRows(q)
	if err != nil {
		return RelTable{}, err
	}
	if err = r.validate(t); err != nil {
		return RelTable{}, err
	}
	for i, s := range q.Steps {
		r.nodes++
		// 参数清单在绑定后会展开为至多 500 个值，首项保留列名。
		maxArgs := 32
		if s.Op == "in" || s.Op == "notIn" {
			maxArgs = 501
		}
		if r.nodes > 80 || len(s.Args) > maxArgs {
			return RelTable{}, errors.New("明细节点或参数过多")
		}
		var right RelTable
		if s.Right != nil {
			right, err = r.execute(s.Right, fields, depth+1)
			if err != nil {
				return RelTable{}, err
			}
		}
		start := time.Now()
		count := len(t.Rows) + len(right.Rows)
		t, err = r.step(t, s, right)
		if err == nil {
			err = r.validate(t)
		}
		if r.trace != nil && !r.dry {
			id := fmt.Sprintf("r%d", len(r.trace)+1)
			r.trace[id] = &OperatorTrace{ID: id, Op: s.Op, Input: count, Output: len(t.Rows), StartedAt: start.UnixMilli(), FinishedAt: time.Now().UnixMilli(), Nanos: time.Since(start).Nanoseconds()}
		}
		if err != nil {
			return RelTable{}, fmt.Errorf("第 %d 个明细步骤 %s，%w", i+1, s.Op, err)
		}
	}
	return t, nil
}

// relAppend 对生成型节点在申请下一行之前拦截超额输出。
func relAppend(out *RelTable, row []any) error {
	if len(out.Rows) >= 50000 || (len(out.Rows)+1)*len(row) > 2000000 {
		return errors.New("明细输出超过 50000 行或 200 万单元格")
	}
	out.Rows = append(out.Rows, row)
	return nil
}

// relFind 解析逗号分隔的键；单个含逗号的业务列可以直接使用其稳定编号。
func relFind(cols []RelColumn, names string) ([]int, error) {
	if strings.TrimSpace(names) == "" {
		return nil, nil
	}
	var ids []int
	for _, k := range strings.Split(names, ",") {
		i, err := relSchema(cols).index(strings.TrimSpace(k))
		if err != nil {
			return nil, err
		}
		if slices.Contains(ids, i) {
			return nil, errors.New("重复指定字段")
		}
		ids = append(ids, i)
	}
	return ids, nil
}
