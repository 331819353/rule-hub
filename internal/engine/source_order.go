package engine

import (
	"context"
	"slices"
)

// A source may use a different collation or arbitrary ordering across HTTP
// pages. Sort bounded runs, then merge them, before handing data to the rules.
// One private file holds each merge pass. Integer-key SQL streams bypass sorting.
const sourceRunSize = 1024
const sourceRunBytes = 8 << 20
const maxMergeInputs = 16

type sourceItem struct {
	row RawRow
	key []any
}

type sourceOrder []Field

func (order sourceOrder) item(row RawRow) (sourceItem, error) {
	key := make([]any, len(order))
	for i, f := range order {
		raw := row[f.ID]
		if raw == nil {
			// Registered fields are never required, so a null key value is kept
			// and ordered after every value.
			key[i] = nil
			continue
		}
		v, ok := normalized(f.Type, raw)
		if !ok {
			return sourceItem{}, sourceConfigurationError("源行的稳定键不符合登记契约")
		}
		key[i] = v
	}
	return sourceItem{row: row, key: key}, nil
}

// SourceOrderBudget 记录来源排序的实际暂存峰值及缓冲估算。
type SourceOrderBudget struct {
	PeakBufferBytes, PeakTempBytes, activeBytes int
}

// WalkSourceRows emits authorized rows in the engine's global stable-key order.
// knownOrder may be set only when the connector's ordering is known to match.
// A producer or visitor failure aborts the entire scan.
func WalkSourceRows(ctx context.Context, table Table, orgs []string, knownOrder bool, read func(func(RawRow) error) error, visit func(RawRow) error) error {
	return WalkSourceRowsWithBudget(ctx, table, orgs, knownOrder, read, visit, nil)
}

// WalkSourceRowsWithBudget 沿用相同的组织过滤、稳定键和释放路径，按请求统计排序开销。
func WalkSourceRowsWithBudget(ctx context.Context, table Table, orgs []string, knownOrder bool, read func(func(RawRow) error) error, visit func(RawRow) error, budget *SourceOrderBudget) error {
	order := make(sourceOrder, 0, len(table.SortKeyFieldIDs))
	fields := fieldTypes(Config{}, table)
	for _, id := range table.SortKeyFieldIDs {
		f, ok := fields[id]
		if !ok || !supportedType(f.Type) || f.Type == "stringList" {
			return sourceConfigurationError("结果表的排序键无效")
		}
		order = append(order, f)
	}
	if len(order) == 0 {
		return sourceConfigurationError("结果表缺少稳定排序键")
	}
	scope := newSpillScope(ctx)
	defer scope.close()
	defer func() {
		if budget != nil {
			budget.PeakBufferBytes = max(budget.PeakBufferBytes, scope.peakBuffer)
			budget.PeakTempBytes = max(budget.PeakTempBytes, scope.res.peak)
		}
	}()
	raw := scope.table(nil)
	var last []any
	emit := func(item sourceItem) error {
		if err := ctx.Err(); err != nil {
			return queryError(err)
		}
		if last != nil {
			cmp := compareKey(order, last, item.key)
			if (!table.NonUniqueSortKey && cmp >= 0) || (table.NonUniqueSortKey && cmp > 0) {
				return sourceConfigurationError("源端稳定键重复或顺序不符合登记契约")
			}
		}
		last = item.key
		return visit(item.row)
	}
	err := read(func(row RawRow) error {
		if err := ctx.Err(); err != nil {
			return queryError(err)
		}
		if table.OrganizationFieldID != "" {
			org, ok := row[table.OrganizationFieldID].(string)
			// A row whose organization value is missing or null belongs to no
			// authorized scope, so it is skipped instead of failing the scan.
			if !ok || !slices.Contains(orgs, org) {
				return nil
			}
		}
		item, err := order.item(row)
		if err != nil {
			return err
		}
		if knownOrder {
			return emit(item)
		}
		// 排序键已规范化，后面保留原始字段名、值及类型。行间不要求映射迭代顺序相同。
		record := make([]any, len(item.key), len(item.key)+len(row)*2)
		copy(record, item.key)
		for key, value := range row {
			record = append(record, key, value)
		}
		return raw.add(record)
	})
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return queryError(err)
	}
	if knownOrder {
		return nil
	}
	sorted, err := raw.sorted(func(a, b []any) int { return compareKey(order, a, b) }, false)
	if err != nil {
		return err
	}
	raw.close()
	return sorted.scan(0, sorted.n, func(_ int, record []any) error {
		row := make(RawRow, (len(record)-len(order))/2)
		for i := len(order); i < len(record); i += 2 {
			row[record[i].(string)] = record[i+1]
		}
		return emit(sourceItem{key: record[:len(order)], row: row})
	})
}
