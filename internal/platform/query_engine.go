package platform

import (
	"context"
	"reflect"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/datafusion"
)

// 本文件让 query_dataset 使用与加工步骤相同的编码、编译与执行。
// 查询没有血缘与步骤记录，只取行号、分组与数值，因此不经过 processState。校验、字段解析与结果组装仍在 mcp_query.go。

// run 计算一次查询。模式与加工步骤相同，由 RULEHUB_DATAFUSION_PROCESS 决定。
func (q mcpQueryPlan) run(ctx context.Context, ds conclusionDatasetInput) (queryResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	o, enabled := processEngineSettings(ctx).Ready()
	if !enabled {
		return q.legacy(ds)
	}
	report := datafusion.Report{Mode: o.Mode, Engine: "datafusion", Rows: len(ds.Rows)}
	observe := observeQueryEngine(ctx)
	timed := func(ms *int64, run func() (queryResult, error)) (queryResult, error) {
		start := time.Now()
		out, err := run()
		*ms = time.Since(start).Milliseconds()
		return out, err
	}
	legacy := func() (queryResult, error) { return q.legacy(ds) }
	native := func() (queryResult, error) { return q.execute(ctx, o, ds, &report) }
	if o.Mode == datafusion.Dual {
		report.Engine = "legacy"
		want, failed := timed(&report.LegacyMillis, legacy)
		got, err := timed(&report.DataFusionMillis, native)
		if err != nil {
			report.Reason = processReason(err)
		} else {
			report.Compared, report.Mismatch = true, queryDifference(want, got)
		}
		observe(report)
		return want, failed
	}
	got, err := timed(&report.DataFusionMillis, native)
	if err == nil {
		observe(report)
		return got, nil
	}
	if ctx.Err() != nil {
		return queryResult{}, ctx.Err()
	}
	report.Engine, report.Reason = "legacy", processReason(err)
	got, err = timed(&report.LegacyMillis, legacy)
	observe(report)
	return got, err
}

// queryDifference 返回两份结果首个不同之处，一致时为空串。明细行只比较行号：行的内容都取自同一份数据。
func queryDifference(want, got queryResult) string {
	switch {
	case want.matched != got.matched:
		return "满足条件的行数"
	case want.total != got.total:
		return "组数"
	case len(want.rows) != len(got.rows) || len(want.groups) != len(got.groups):
		return "行数"
	}
	for i := range want.rows {
		if want.rows[i].rowNum != got.rows[i].rowNum {
			return "行号 第 " + strconv.Itoa(i+1) + " 行"
		}
	}
	for i := range want.groups {
		if !reflect.DeepEqual(want.groups[i], got.groups[i]) {
			return "取值 第 " + strconv.Itoa(i+1) + " 行"
		}
	}
	return ""
}

// 汇总结果中固定附带的两项：组内行数与前几行的行号。
const (
	queryRowCount = "_rowCount"
	querySamples  = "_sampleRows"
)

// execute 在 DataFusion 中计算。任何错误都表示改用现有引擎。
func (q mcpQueryPlan) execute(ctx context.Context, o datafusion.Options, ds conclusionDatasetInput, report *datafusion.Report) (out queryResult, err error) {
	needs := map[processNeed]bool{}
	main := &processTable{rows: ds.Rows}
	var c *processCompiler
	var matched *int
	for {
		c = &processCompiler{tables: []*processTable{main}, needs: needs, bound: max(1, len(ds.Rows))}
		if matched, err = c.query(q); err != nil {
			return out, err
		}
		if !c.dirty {
			break
		}
	}
	frames, err := c.send(ctx, o, report)
	if err != nil {
		return out, err
	}
	out.matched = *matched
	f := frames[len(frames)-1]
	if !q.grouped {
		rows := make([]indexedRow, f.rows)
		for i, at := range f.ints["i"] {
			rows[i] = indexedRow{rowNum: at + 1, data: ds.Rows[at]}
		}
		if out.rows = rows; q.sample > 0 {
			out.rows = deterministicSampleRows(rows, q.sample)
		}
		return out, nil
	}
	samples := map[int][]int{}
	for i, g := range frames[0].ints["g"] {
		samples[g] = append(samples[g], frames[0].ints["i"][i]+1)
	}
	out.total, out.groups = *c.rel.count, make([]body, f.rows)
	for i := range out.groups {
		row := make(body, len(c.rel.cells)+1)
		for field, cell := range c.rel.cells {
			row[field] = c.value(cell, f, i)
		}
		if row[querySamples] = samples[f.ints["i"][i]]; samples[f.ints["i"][i]] == nil {
			row[querySamples] = []int{}
		}
		out.groups[i] = row
	}
	return out, nil
}

// query 编译一次查询，返回满足条件的行数。明细结果只取行号；抽样的位置由平台按总行数推算，因此取回全部行号。
func (c *processCompiler) query(q mcpQueryPlan) (matched *int, err error) {
	if err := c.begin(); err != nil {
		return nil, err
	}
	if len(q.filters) > 0 {
		if err := c.filter(q.filters, false); err != nil {
			return nil, err
		}
	}
	matched = c.rel.count
	page := " LIMIT " + strconv.Itoa(q.limit) + " OFFSET " + strconv.Itoa(q.offset)
	if q.grouped {
		p := processGrouping{groups: q.groups, always: true, bare: true}
		for _, m := range q.metrics {
			if m.alias == querySamples {
				return nil, datafusion.No("指标与固定附带的列重名")
			}
			p.metrics = append(p.metrics, aggregateMetric{alias: m.alias, op: m.op, field: m.field})
		}
		// 行数最后登记：与指标重名时以行数为准，和现有引擎一致。
		p.metrics = append(p.metrics, aggregateMetric{alias: queryRowCount, op: "count"})
		members, err := c.group(p)
		if err != nil {
			return nil, err
		}
		for _, f := range q.groups {
			// 查询结果中数字一律以文字交付。指标与分组字段重名时该列已是指标，不改。
			if cell := c.rel.cells[f]; cell.form == cellInput {
				cell.transport = true
			}
		}
		if err := c.sorted(q.orders); err != nil {
			return nil, err
		}
		c.prog.extra = append(c.prog.extra, c.build.Query("SELECT m.g, m.i FROM (SELECT g, i, ROW_NUMBER() OVER (PARTITION BY g ORDER BY o) AS nth FROM "+members+
			") m JOIN (SELECT i AS picked FROM "+c.rel.from+" ORDER BY o"+page+") p ON m.g = p.picked WHERE m.nth <= "+strconv.Itoa(mcpMaxSampleRowRefs)+" ORDER BY m.g, m.nth"))
		c.prog.sql = c.build.Query("SELECT " + strings.Join(c.delivered(), ", ") + " FROM " + c.rel.from + " ORDER BY o" + page)
		return matched, c.finish()
	}
	if err := c.sorted(q.orders); err != nil {
		return nil, err
	}
	c.flush()
	if q.sample > 0 {
		page = ""
	}
	c.prog.sql = c.build.Query("SELECT i FROM " + c.rel.from + " ORDER BY o" + page)
	return matched, c.finish()
}

// sorted 按给定字段排序，没有排序字段时保持原次序。
func (c *processCompiler) sorted(order []orderSpec) error {
	if len(order) == 0 {
		return nil
	}
	return c.sort(order)
}
