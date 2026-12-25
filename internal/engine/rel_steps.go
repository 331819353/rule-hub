package engine

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// step 严格按链的先后顺序执行，不把分页、去重或筛选提前到来源各页。
func (r *relRun) step(t RelTable, s RelStep, right RelTable) (RelTable, error) {
	a := s.Args
	var out RelTable
	bad := errors.New("明细算子参数不匹配")
	if s.Right != nil && !slices.Contains([]string{"join", "joinOn", "crossJoin", "semiJoin", "antiJoin", "unionRows", "unionAllRows", "intersect", "intersectAll", "except", "exceptAll"}, s.Op) {
		return out, bad
	}
	switch s.Op {
	case "with":
		if len(a) != 1 || strings.TrimSpace(a[0]) == "" || len(r.saved) >= 8 {
			return out, bad
		}
		if _, ok := r.saved[a[0]]; ok {
			return out, errors.New("命名结果重复")
		}
		r.saved[a[0]] = t
		return t, nil
	case "select", "derive", "rename", "drop":
		return r.project(t, s)
	case "where", "filter", "isNull", "isNotNull", "like", "notLike", "between", "notBetween", "in", "notIn", "qualify", "having":
		x, err := relCondition(t.Columns, s)
		if err != nil {
			return out, err
		}
		out.Columns = t.Columns
		for _, row := range t.Rows {
			if err = r.check(1); err != nil {
				return RelTable{}, err
			}
			v, e := x.eval(row)
			if e != nil {
				return RelTable{}, e
			}
			if v == true {
				out.Rows = append(out.Rows, row)
			}
		}
		return out, nil
	case "distinctRows", "distinct":
		keys := relIDs(len(t.Columns))
		if len(a) > 0 {
			var err error
			keys, err = relFind(t.Columns, strings.Join(a, ","))
			if err != nil || len(keys) == 0 {
				return out, bad
			}
		}
		seen := map[string]bool{}
		out.Columns = t.Columns
		for _, row := range t.Rows {
			k := relKey(row, keys)
			if !seen[k] {
				out.Rows = append(out.Rows, row)
				seen[k] = true
			}
		}
		return out, nil
	case "orderBy":
		order, err := relOrdering(t.Columns, strings.Join(a, ","))
		if err != nil {
			return out, err
		}
		out = RelTable{Columns: t.Columns, Rows: slices.Clone(t.Rows)}
		sort.SliceStable(out.Rows, func(i, j int) bool { return order.compare(out.Rows[i], out.Rows[j]) < 0 })
		return out, nil
	case "offset", "limitRows", "limit":
		if len(a) != 1 {
			return out, bad
		}
		n, err := strconv.Atoi(a[0])
		if err != nil || n < 0 || n > MaxOperatorRows {
			return out, bad
		}
		n = min(n, len(t.Rows))
		if s.Op == "offset" {
			t.Rows = t.Rows[n:]
		} else {
			t.Rows = t.Rows[:n]
		}
		return t, nil
	case "join", "joinOn", "crossJoin", "semiJoin", "antiJoin", "unionRows", "unionAllRows", "intersect", "intersectAll", "except", "exceptAll":
		if s.Right == nil {
			if len(a) == 0 {
				return out, bad
			}
			var found bool
			right, found = r.saved[a[0]]
			if !found {
				return out, errors.New("找不到已声明的命名结果")
			}
			s.Args = a[1:]
		}
		if strings.Contains(strings.ToLower(s.Op), "join") {
			return r.join(t, right, s)
		}
		if len(s.Args) != 0 {
			return out, bad
		}
		return r.set(t, right, s.Op)
	case "aggregate", "rollup", "cube", "groupingSets":
		return r.aggregate(t, s)
	case "window":
		return r.window(t, s)
	case "unpivot", "pivot":
		return r.reshape(t, s)

	}
	return out, fmt.Errorf("未知明细步骤 %s", s.Op)
}

// relCondition 单独传入的筛选值始终作为字面量，不拼接进表达式。
func relCondition(cols relSchema, s RelStep) (*relExpr, error) {
	a := s.Args
	bad := errors.New("条件参数不完整")
	if len(a) == 0 {
		return nil, bad
	}
	if s.Op == "where" || s.Op == "having" || s.Op == "qualify" {
		if len(a) != 1 {
			return nil, bad
		}
		x, _, err := relParseExpr(a[0], cols, false)
		if err != nil {
			return nil, err
		}
		if x.kind != "boolean" && x.kind != "null" {
			return nil, errors.New("筛选需要布尔表达式")
		}
		return x, nil
	}
	i, e := cols.index(a[0])
	if e != nil {
		return nil, e
	}
	f := cols[i]
	for _, p := range s.Params {
		if !p.acceptsField(f.Type) {
			return nil, errors.New("筛选参数与明细字段类型不匹配")
		}
	}
	args := []*relExpr{relField(i, f)}
	op := strings.ToLower(s.Op)
	neg := strings.HasPrefix(op, "not") || op == "isnotnull"
	op = strings.TrimPrefix(op, "not")
	if op == "isnotnull" {
		op = "isnull"
	}
	if op == "filter" {
		op = "="
		if len(a) == 3 {
			op = map[string]string{"eq": "=", "ne": "<>", "gt": ">", "gte": ">=", "lt": "<", "lte": "<=", "like": "like", "contains": "contains"}[a[1]]
			a = a[1:]
		}
		if op == "" || len(a) != 2 {
			return nil, bad
		}
	}
	for _, raw := range a[1:] {
		v, err := relCast(raw, f.Type)
		if err != nil {
			return nil, err
		}
		args = append(args, relLiteral(v, f.Type))
	}
	p := relParser{}
	x := p.call(op, args...)
	if neg {
		x = p.call("not", x)
	}
	return x, p.err
}

// project 每次派生都读取上一步的列。SELECT 内多个表达式共享同一输入，避免隐式依赖。
func (r *relRun) project(t RelTable, s RelStep) (RelTable, error) {
	var out RelTable
	a := s.Args
	cols := relSchema(t.Columns)
	if len(a) == 0 {
		return out, errors.New("至少选择一个字段")
	}
	exprs := []*relExpr{}
	add := func(x *relExpr, c RelColumn) { out.Columns = append(out.Columns, c); exprs = append(exprs, x) }
	switch s.Op {
	case "drop", "rename", "derive":
		if len(a) != 2 && s.Op != "drop" {
			return out, errors.New("请填写字段与名称或表达式")
		}
		ids := []int{}
		if s.Op != "derive" {
			fields := a
			if s.Op == "rename" {
				fields = a[:1]
			}
			for _, f := range fields {
				i, e := cols.index(f)
				if e != nil {
					return out, e
				}
				ids = append(ids, i)
			}
		}
		for i, c := range cols {
			next := c
			if slices.Contains(ids, i) {
				if s.Op == "drop" {
					continue
				}
				next = relColumn(a[1], c.Type)
			}
			add(relField(i, c), next)
		}
		if s.Op == "derive" {
			x, _, e := relParseExpr(a[1], cols, false)
			if e != nil {
				return out, e
			}
			add(x, relColumn(a[0], x.kind))
		}
	case "select":
		for _, v := range a {
			if v == "*" {
				for i, c := range cols {
					add(relField(i, c), c)
				}
				continue
			}
			if i, e := cols.index(v); e == nil {
				add(relField(i, cols[i]), cols[i])
				continue
			}
			x, name, e := relParseExpr(v, cols, true)
			if e != nil {
				return out, e
			}
			if name == "" {
				if x.op != "field" {
					return out, errors.New("计算列请使用 AS 指定名称")
				}
				add(x, cols[x.index])
			} else {
				add(x, relColumn(name, x.kind))
			}
		}
	}
	if err := r.validate(out); err != nil {
		return RelTable{}, err
	}
	if r.projectSpec != nil {
		*r.projectSpec = exprs
	}
	memory := 0
	for _, row := range t.Rows {
		if err := r.check(len(exprs)); err != nil {
			return RelTable{}, err
		}
		next := make([]any, len(exprs))
		for i, x := range exprs {
			v, e := x.eval(row)
			if e != nil {
				return RelTable{}, e
			}
			next[i] = v
			if str, ok := v.(string); ok {
				memory += len(str)
				if memory > 64<<20 {
					return RelTable{}, errors.New("派生文本超过预算")
				}
			}
		}
		if e := relAppend(&out, next); e != nil {
			return RelTable{}, e
		}
	}
	return out, nil
}

type relSortKey struct {
	index            int
	desc, nullsFirst bool
}
type relOrder []relSortKey

// relOrdering 允许多列独立指定 ASC、DESC 和 NULLS FIRST/LAST，默认升序空值在后。
func relOrdering(cols relSchema, text string) (relOrder, error) {
	var order relOrder
	for _, item := range strings.Split(text, ",") {
		tokens := strings.Fields(item)
		end := len(tokens)
		explicit := end >= 3 && strings.EqualFold(tokens[end-2], "nulls")
		first := false
		if explicit {
			first = strings.EqualFold(tokens[end-1], "first")
			if !first && !strings.EqualFold(tokens[end-1], "last") {
				return nil, errors.New("请指定 NULLS FIRST 或 LAST")
			}
			end -= 2
		}
		desc := end > 1 && strings.EqualFold(tokens[end-1], "desc")
		if desc || end > 1 && strings.EqualFold(tokens[end-1], "asc") {
			end--
		}
		idx, err := cols.index(relIdent(strings.Join(tokens[:end], " ")))
		if err != nil {
			return nil, err
		}
		order = append(order, relSortKey{idx, desc, first || desc && !explicit})
	}
	if len(order) > 16 {
		return nil, errors.New("排序至多 16 列")
	}
	return order, nil
}

// compare 相同排序键保持来源顺序，排名依据不附加隐式打破并列的键。
func (o relOrder) compare(a, b []any) int {
	for _, k := range o {
		v, w := a[k.index], b[k.index]
		c := relCompare(v, w)
		if c == 0 {
			continue
		}
		if v == nil || w == nil {
			if !k.nullsFirst {
				c = -c
			}
		} else if k.desc {
			c = -c
		}
		return c
	}
	return 0
}
