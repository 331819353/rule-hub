package engine

import (
	"errors"
	"slices"
	"strings"
)

// joinSpec 固定关联类型、等值键与可选的条件表达式。
type joinSpec struct {
	kind        string
	left, right []int
	predicate   *relExpr
}

// join 校验关联键并为两侧列绑定不会冲突的名称。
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
	return out, nil
}
