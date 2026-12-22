package engine

import (
	"context"
	"slices"
)

// FilterFields 返回本次运行中某个来源被过滤条件引用的字段编号。
func (r *OperatorRun) FilterFields(key string) []string { return SourceFilterFields(r.measures, key) }

// SourceFilterFields 汇总指标条件和明细链筛选步骤对指定来源（ScanKey）的字段引用。
// 只收集直接作用在来源列上的条件；关联、聚合或派生之后的列已不对应单一来源列。
func SourceFilterFields(ms []Measure, key string) []string {
	var ids []string
	for _, m := range ms {
		for _, in := range m.Inputs() {
			if in.Relation == nil {
				if in.ScanKey() == key {
					for _, w := range in.Where {
						ids = append(ids, w.Field)
					}
				}
				continue
			}
			in.Relation.collectFilters(key, &ids)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// collectFilters 按步骤推进列结构，记录筛选引用的来源列。列结构用空行推导，与静态检查共用同一套解析器。
// 无法解析的条件由编译和执行阶段报错，这里直接跳过。
func (q *Relation) collectFilters(key string, ids *[]string) {
	if q == nil {
		return
	}
	for _, step := range q.Steps {
		step.Right.collectFilters(key, ids)
	}
	if q.scanKey() != key {
		return
	}
	run := relRun{ctx: context.Background(), dry: true, saved: map[string]RelTable{}}
	table := RelTable{Columns: q.Fields}
	for _, step := range q.Steps {
		switch step.Op {
		case "where", "filter", "isNull", "isNotNull", "like", "notLike", "between", "notBetween", "in", "notIn":
			if x, err := relCondition(table.Columns, step); err == nil {
				x.columns(func(i int) {
					// 派生列以别名为编号，只有仍属于来源投影的列才需要上游返回。
					if id := table.Columns[i].ID; slices.ContainsFunc(q.Fields, func(f RelColumn) bool { return f.ID == id }) {
						*ids = append(*ids, id)
					}
				})
			}
		case "select", "derive", "rename", "drop":
			next, err := run.project(table, step)
			if err != nil {
				return
			}
			table = next
		case "with", "distinctRows", "distinct", "orderBy", "offset", "limitRows", "limit":
			// 不改变列结构。
		default:
			return
		}
	}
}

// columns 遍历表达式引用的列下标。
func (x *relExpr) columns(visit func(int)) {
	if x == nil {
		return
	}
	if x.op == "field" {
		visit(x.index)
	}
	for _, arg := range x.args {
		arg.columns(visit)
	}
}
