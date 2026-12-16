package engine

import (
	"errors"
	"slices"
	"strings"
)

// joinSpec 来自关系编译器，包含键索引、外连接方式及可选复合条件。
type joinSpec struct {
	kind        string
	left, right []int
	predicate   *relExpr
}

// streamSet 对两个已排序的输入按键段比较出现次数，按原序号还原左侧行。保留重复的联集可直接串接。
func streamSet(l, r, out *rowStore, s RelStep) error {
	copyRows := func(dst, src *rowStore) error {
		return src.scan(0, src.n, func(_ int, row []any) error { return dst.add(row) })
	}
	if s.Op == "unionAllRows" {
		if e := copyRows(out, l); e != nil {
			return e
		}
		return copyRows(out, r)
	}
	keys := relIDs(len(l.cols))
	if r == nil && len(s.Args) > 0 {
		var e error
		keys, e = relFind(l.cols, strings.Join(s.Args, ","))
		if e != nil {
			return e
		}
	}
	cmp := keyed(keys)
	a, e := l.sorted(cmp, true)
	if e != nil {
		return e
	}
	defer a.close()
	var b *rowStore
	if r != nil {
		b, e = r.sorted(cmp, true)
		if e != nil {
			return e
		}
		defer b.close()
	}
	selected := l.s.table(nil)
	defer selected.close()
	i, j := 0, 0
	for i < a.n || b != nil && j < b.n {
		var x, y []any
		if i < a.n {
			x, e = a.at(i)
			if e != nil {
				return e
			}
		}
		if b != nil && j < b.n {
			y, e = b.at(j)
			if e != nil {
				return e
			}
		}
		c := 1
		if y == nil {
			c = -1
		} else if x != nil {
			c = cmp(x, y)
		}
		u, v := i, j
		if c <= 0 {
			u, e = a.endGroup(i, a.n, cmp)
			if e != nil {
				return e
			}
		}
		if c >= 0 {
			v, e = b.endGroup(j, b.n, cmp)
			if e != nil {
				return e
			}
		}
		start, take := i, 0
		switch s.Op {
		case "distinct", "distinctRows", "unionRows":
			if c <= 0 {
				take = 1
			} else if s.Op == "unionRows" {
				z := slices.Clone(y)
				z[len(z)-1] = l.n + y[len(y)-1].(int)
				if e = selected.add(z); e != nil {
					return e
				}
			}
		case "intersect":
			if c == 0 {
				take = 1
			}
		case "intersectAll":
			take = min(u-i, v-j)
		case "except":
			if c < 0 {
				take = 1
			}
		case "exceptAll":
			start += min(u-i, v-j)
			take = u - start
		}
		if e = a.scan(start, start+take, func(_ int, row []any) error { return selected.add(row) }); e != nil {
			return e
		}
		i, j = u, v
	}
	a.close()
	if b != nil {
		b.close()
	}
	return selected.restore(out)
}

// streamJoin 等值关联使用稳定外排序及键段归并，同一热点键可以跨任意多页。
// 对极小右表及非等值条件直接逐块比较。匹配标记按右侧原序号保存，全部左行完成后再补空。
func streamJoin(l, r, out *rowStore, s RelStep) error {
	var spec joinSpec
	check := relRun{dry: true, ctx: l.s.ctx, joinSpec: &spec}
	if _, e := check.join(RelTable{Columns: l.cols}, RelTable{Columns: r.cols}, s); e != nil {
		return e
	}
	exists := spec.kind == "semi" || spec.kind == "anti"
	outer := spec.kind == "right" || spec.kind == "full"
	matched := make([]bool, r.n)
	a, b := l, r
	indexed := len(spec.left) > 0
	var err error
	target := out
	if indexed {
		a, err = l.sorted(keyed(spec.left), true)
		if err != nil {
			return err
		}
		defer a.close()
		b, err = r.sorted(keyed(spec.right), true)
		if err != nil {
			return err
		}
		defer b.close()
		target = l.s.table(out.cols)
		defer target.close()
	} else if l.n > 0 && r.n > l.s.res.limits.Work/l.n {
		return errors.New("条件关联超过比较预算，请使用等值键或缩小范围")
	}
	j, end := 0, 0
	var previous []any
	for i := 0; i < a.n; i++ {
		u, e := a.at(i)
		if e != nil {
			return e
		}
		first, last := 0, b.n
		if indexed {
			// 右游标单调向前。相同左键重复使用上一个右键区间，无须复制整个匹配集合。
			if previous == nil || byKeys(previous, u, spec.left, spec.left) != 0 {
				j = end
				for j < b.n {
					v, e := b.at(j)
					if e != nil {
						return e
					}
					if byKeys(u, v, spec.left, spec.right) <= 0 {
						break
					}
					j++
				}
				end = j
				if _, ok := relJoinKey(u, spec.left); ok {
					for end < b.n {
						v, e := b.at(end)
						if e != nil {
							return e
						}
						if byKeys(u, v, spec.left, spec.right) != 0 {
							break
						}
						end++
					}
				}
				previous = u
			}
			first, last = j, end
		}
		left := u[:len(l.cols)]
		write := func(row []any) error {
			if indexed {
				row = append(slices.Clip(row), u[len(l.cols)])
			}
			return target.add(row)
		}
		hit := false
		for k := first; k < last; k++ {
			if e = l.s.res.charge(l.s.ctx, 1); e != nil {
				return e
			}
			v, e := b.at(k)
			if e != nil {
				return e
			}
			var row []any
			if !exists || spec.predicate != nil {
				row = slices.Concat(left, v[:len(r.cols)])
			}
			if spec.predicate != nil {
				ok, e := spec.predicate.eval(row)
				if e != nil {
					return e
				}
				if ok != true {
					continue
				}
			}
			hit = true
			if outer {
				idx := k
				if indexed {
					idx = v[len(r.cols)].(int)
				}
				matched[idx] = true
			}
			if exists {
				break
			}
			if e = write(row); e != nil {
				return e
			}
		}
		if exists && hit == (spec.kind == "semi") {
			if e = write(left); e != nil {
				return e
			}
		}
		if !hit && (spec.kind == "left" || spec.kind == "full") {
			if e = write(slices.Concat(left, make([]any, len(r.cols)))); e != nil {
				return e
			}
		}
	}
	if indexed {
		a.close()
		b.close()
		if err = target.restore(out); err != nil {
			return err
		}
		target.close()
	}
	if outer {
		return r.scan(0, r.n, func(i int, row []any) error {
			if matched[i] {
				return nil
			}
			return out.add(slices.Concat(make([]any, len(l.cols)), row))
		})
	}
	return nil
}
