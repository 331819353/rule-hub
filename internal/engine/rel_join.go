package engine

import (
	"errors"
	"slices"
	"strings"
)

// relJoinKey 只对非空键建索引。SQL 等值关联时两个 NULL 也不匹配。
func relJoinKey(row []any, keys []int) (string, bool) {
	for _, i := range keys {
		if row[i] == nil {
			return "", false
		}
	}
	return relKey(row, keys), true
}

// join 等值条件采用哈希索引，复合谓词走有预算的逐对比较。外连接只在整批匹配结束后补空。
func (r *relRun) join(l, t RelTable, s RelStep) (RelTable, error) {
	out := RelTable{Columns: slices.Clone(l.Columns)}
	bad := errors.New("关联需要左右等长、类型相同的键，方式为 inner、left、right、full、semi 或 anti")
	a := s.Args
	kind, prefix := "inner", "r_"
	var lk, rk []int
	var predicate *relExpr
	var err error
	switch s.Op {
	case "crossJoin":
		if len(a) > 1 {
			return out, bad
		}
		kind = "cross"
		if len(a) > 0 {
			prefix = a[0]
		}
	case "joinOn":
		if len(a) < 1 || len(a) > 3 {
			return out, bad
		}
		if len(a) > 1 {
			kind = strings.ToLower(a[1])
		}
		if len(a) > 2 {
			prefix = a[2]
		}
	default:
		if len(a) < 2 || len(a) > 4 {
			return out, bad
		}
		lk, err = relFind(l.Columns, a[0])
		if err != nil {
			return out, err
		}
		rk, err = relFind(t.Columns, a[1])
		if err != nil {
			return out, err
		}
		if len(lk) != len(rk) || len(lk) == 0 {
			return out, bad
		}
		for i, x := range lk {
			u, v := l.Columns[x].Type, t.Columns[rk[i]].Type
			if u != v && !(relNumber(u) && relNumber(v)) {
				return out, bad
			}
		}
		if s.Op == "semiJoin" || s.Op == "antiJoin" {
			if len(a) != 2 {
				return out, bad
			}
			kind = strings.TrimSuffix(s.Op, "Join")
		} else {
			if len(a) > 2 {
				kind = strings.ToLower(a[2])
			}
			if len(a) > 3 {
				prefix = a[3]
			}
		}
	}
	if !slices.Contains([]string{"inner", "left", "right", "full", "semi", "anti"}, kind) && s.Op != "crossJoin" {
		return out, bad
	}
	exists := kind == "semi" || kind == "anti"
	// 等值半连接和反连接只返回左表。其他连接遇到重名别名时，右列使用稳定字段 ID 消歧。
	if !exists || s.Op == "joinOn" {
		for j, c := range t.Columns {
			suffix := c.Name
			if i, err := relSchema(t.Columns).index(suffix); err != nil || i != j {
				suffix = c.ID
			}
			out.Columns = append(out.Columns, relColumn(prefix+suffix, c.Type))
		}
	}
	if err = r.validate(out); err != nil {
		return RelTable{}, err
	}
	if s.Op == "joinOn" {
		predicate, err = relCondition(out.Columns, RelStep{Op: "where", Args: a[:1]})
		if err != nil {
			return out, err
		}
	}
	if exists {
		out.Columns = l.Columns
	}
	if r.joinSpec != nil {
		*r.joinSpec = joinSpec{kind, lk, rk, predicate}
	}
	if r.dry {
		return out, nil
	}
	index := map[string][]int{}
	all := relIDs(len(t.Rows))
	if len(lk) != 0 {
		for j, v := range t.Rows {
			if key, ok := relJoinKey(v, rk); ok {
				index[key] = append(index[key], j)
			}
		}
	} else if len(l.Rows)*len(t.Rows) > 1000000 {
		return out, errors.New("非等值关联超过 100 万次比较，请先过滤或改用等值关联")
	}
	matched := make([]bool, len(t.Rows))
	for _, u := range l.Rows {
		if err = r.check(1); err != nil {
			return RelTable{}, err
		}
		candidates := all
		if len(lk) > 0 {
			key, _ := relJoinKey(u, lk)
			candidates = index[key]
		}
		hit := false
		for _, j := range candidates {
			if err = r.check(len(out.Columns)); err != nil {
				return RelTable{}, err
			}
			var row []any
			if !exists || predicate != nil {
				row = slices.Concat(u, t.Rows[j])
			}
			if predicate != nil {
				ok, e := predicate.eval(row)
				if e != nil {
					return RelTable{}, e
				}
				if ok != true {
					continue
				}
			}
			hit = true
			matched[j] = true
			if exists {
				break
			}
			if err = relAppend(&out, row); err != nil {
				return RelTable{}, err
			}
		}
		if exists && hit == (kind == "semi") {
			out.Rows = append(out.Rows, u)
		}
		if !hit && (kind == "left" || kind == "full") {
			if err = relAppend(&out, slices.Concat(u, make([]any, len(t.Columns)))); err != nil {
				return RelTable{}, err
			}
		}
	}
	if kind == "right" || kind == "full" {
		for j, v := range t.Rows {
			if !matched[j] {
				if err = relAppend(&out, slices.Concat(make([]any, len(l.Columns)), v)); err != nil {
					return RelTable{}, err
				}
			}
		}
	}
	return out, nil
}

// set 以列位置对齐，输出沿用左侧名称。ALL 变体按实际出现次数取交或做差。
func (r *relRun) set(l, t RelTable, op string) (RelTable, error) {
	out := RelTable{Columns: slices.Clone(l.Columns)}
	if len(t.Columns) != len(l.Columns) {
		return out, errors.New("集合运算列数不一致")
	}
	for i, f := range t.Columns {
		typ := commonType(f.Type, l.Columns[i].Type)
		if typ == "" {
			return out, errors.New("集合运算列类型不一致")
		}
		out.Columns[i].Type = typ
	}
	ids := relIDs(len(l.Columns))
	counts := map[string]int{}
	if strings.HasPrefix(op, "union") {
		l.Rows = slices.Concat(l.Rows, t.Rows)
	} else {
		for _, row := range t.Rows {
			counts[relKey(row, ids)]++
		}
	}
	seen := map[string]bool{}
	for _, row := range l.Rows {
		if err := r.check(len(row)); err != nil {
			return RelTable{}, err
		}
		key := relKey(row, ids)
		if op != "unionAllRows" && !strings.HasSuffix(op, "All") {
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		match := counts[key] > 0
		if match {
			counts[key]--
		}
		if strings.HasPrefix(op, "intersect") && !match || strings.HasPrefix(op, "except") && match {
			continue
		}
		if err := relAppend(&out, row); err != nil {
			return RelTable{}, err
		}
	}
	return out, nil
}
