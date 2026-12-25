package platform

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/datafusion"
)

// 加工步骤由哪个引擎计算，由 RULEHUB_DATAFUSION_PROCESS 决定，与明细链的 RULEHUB_DATAFUSION 分开：
//
//	off  只用现有引擎（默认）
//	dual 两边都算并逐值比对，始终交付现有引擎的结果
//	on   由 DataFusion 计算，不支持或引擎故障时改用现有引擎
//
// 一次加工以脚本算子为界分段，脚本照常在隔离环境中执行。每段在 DataFusion 中整段完成，段内任一步不能翻译时整段改用现有引擎。

// processTimeout 是一段加工等待引擎的时限。输入已在内存中，正常情况远低于此。
const processTimeout = time.Minute

// processEngineSettings 读取加工步骤的引擎设置。服务地址与配额和明细链共用。
func processEngineSettings(ctx context.Context) datafusion.Options {
	o := datafusion.Options{Mode: datafusion.Mode(os.Getenv("RULEHUB_DATAFUSION_PROCESS"))}
	switch o.Mode {
	case "", datafusion.Legacy:
		return datafusion.Options{}
	case datafusion.Dual, datafusion.On:
	default:
		slog.WarnContext(ctx, "RULEHUB_DATAFUSION_PROCESS must be off, dual or on; using the existing engine")
		return datafusion.Options{}
	}
	o.Socket = os.Getenv("RULEHUB_DATAFUSION_SOCKET")
	o.Memory = dataFusionSetting("MEMORY_MIB", 256, 4096) << 20
	o.Temp = dataFusionSetting("TEMP_MIB", 512, 102400) << 20
	o.Timeout = processTimeout
	o.Observe = observeProcessEngine(ctx)
	return o
}

// observeProcessEngine 与 observeQueryEngine 分别记录每段加工、每次数据集查询由谁计算。
var (
	observeProcessEngine = logStepEngine("processing engine")
	observeQueryEngine   = logStepEngine("dataset query engine")
)

// logStepEngine 以给定名称写日志。内容不含字段名与取值。
func logStepEngine(name string) func(context.Context) func(datafusion.Report) {
	return func(ctx context.Context) func(datafusion.Report) {
		return func(r datafusion.Report) {
			level := slog.LevelInfo
			if r.Mismatch != "" {
				level = slog.LevelError
			}
			slog.Log(ctx, level, name, "mode", r.Mode, "engine", r.Engine, "compared", r.Compared, "reason", r.Reason, "mismatch", r.Mismatch,
				"rows", r.Rows, "steps", r.Steps, "legacyMs", r.LegacyMillis, "dataFusionMs", r.DataFusionMillis, "peakRssBytes", r.PeakRSS, "inputBytes", r.InputBytes)
		}
	}
}

// run 执行全部步骤，更新 st。reuse 只在主流程与独立重算中提供。
func (st *processState) run(args mcpProcessDatasetArgs, resolve mcpProcessResolver, reuse *processReuse) error {
	ctx := args.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	o, enabled := processEngineSettings(ctx).Ready()
	for at := 0; at < len(args.Steps); {
		to := at
		for enabled && to < len(args.Steps) && !scriptBoundary(args.Steps[to]) {
			to++
		}
		if to == at {
			if err := st.step(args.Steps, at, resolve, reuse); err != nil {
				return err
			}
			at++
			continue
		}
		plan := processPlan{state: st, steps: args.Steps, from: at, to: to, resolve: resolve}
		var err error
		if o.Mode == datafusion.Dual {
			err = st.dual(ctx, o, plan, reuse)
		} else {
			err = st.compute(ctx, o, plan, reuse)
		}
		if err != nil {
			return err
		}
		at = to
	}
	return nil
}

// scriptBoundary 判断步骤是否须在引擎之外执行：脚本算子，以及内部含脚本的组合算子。
func scriptBoundary(s mcpProcessStep) bool {
	if !strings.EqualFold(strings.TrimSpace(s.Op), "custom") {
		return false
	}
	return s.call == nil || len(s.call.definition.Flow) == 0 ||
		slices.ContainsFunc(s.call.definition.Flow, func(item map[string]any) bool { op, _ := item["op"].(string); return op == "custom" })
}

// legacy 用现有引擎执行一段。
func (st *processState) legacy(p processPlan, reuse *processReuse) error {
	for i := p.from; i < p.to; i++ {
		if err := st.step(p.steps, i, p.resolve, reuse); err != nil {
			return err
		}
	}
	return nil
}

// clone 复制状态，使两种引擎从同一处开始且互不影响。行与列只会整体替换，不会原地修改。
func (st *processState) clone() *processState {
	out := *st
	out.names = maps.Clone(st.names)
	out.logs = slices.Clone(st.logs)
	return &out
}

// dual 先由现有引擎执行并交付，再用 DataFusion 从同一状态重算比对。
func (st *processState) dual(ctx context.Context, o datafusion.Options, p processPlan, reuse *processReuse) error {
	other := st.clone()
	report := datafusion.Report{Mode: o.Mode, Engine: "legacy", Rows: len(st.rows), Steps: p.to - p.from}
	start := time.Now()
	want := st.legacy(p, reuse)
	report.LegacyMillis = time.Since(start).Milliseconds()
	start = time.Now()
	p.state = other
	got, err := other.execute(ctx, o, p, &report)
	report.DataFusionMillis = time.Since(start).Milliseconds()
	switch {
	case err != nil:
		report.Reason = processReason(err)
	case (want == nil) != (got == nil) || want != nil && want.Error() != got.Error():
		report.Compared, report.Mismatch = true, "报错"
	default:
		report.Compared = true
		if want == nil {
			report.Mismatch = processDifference(st, other, slices.ContainsFunc(p.steps[p.to:], limitsAgain))
		}
	}
	o.Observe(report)
	return want
}

// compute 由 DataFusion 执行一段，不能执行时改用现有引擎。
//
// 主流程中相同前缀的汇总可以复用：前面只有筛选的首个汇总单独成段，结果留给之后的加工，与现有引擎的复用规则相同。
func (st *processState) compute(ctx context.Context, o datafusion.Options, p processPlan, reuse *processReuse) error {
	if reuse != nil && p.from == 0 {
		at := slices.IndexFunc(p.steps[:p.to], func(s mcpProcessStep) bool { return !strings.EqualFold(strings.TrimSpace(s.Op), "filter") })
		if at >= 0 && strings.EqualFold(strings.TrimSpace(p.steps[at].Op), "aggregate") {
			step := p.steps[at]
			step.Op = "aggregate"
			if slot := reuse.aggregate(st.input, p.steps[:at], step, len(st.rows)); slot != nil {
				if err := st.reused(ctx, o, p, at, slot, reuse); err != nil {
					return err
				}
				p.from = at + 1
			}
		}
	}
	return st.attempt(ctx, o, p, reuse)
}

// attempt 执行一段并记录由谁计算。取消时直接返回，不改用现有引擎。
func (st *processState) attempt(ctx context.Context, o datafusion.Options, p processPlan, reuse *processReuse) error {
	if p.from == p.to {
		return nil
	}
	report := datafusion.Report{Mode: o.Mode, Engine: "datafusion", Rows: len(st.rows), Steps: p.to - p.from}
	start := time.Now()
	next := st.clone()
	p.state = next
	failed, err := next.execute(ctx, o, p, &report)
	report.DataFusionMillis = time.Since(start).Milliseconds()
	if err == nil {
		o.Observe(report)
		if failed == nil {
			*st = *next
		}
		return failed
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	report.Engine, report.Reason = "legacy", processReason(err)
	start = time.Now()
	p.state = st
	failed = st.legacy(p, reuse)
	report.LegacyMillis = time.Since(start).Milliseconds()
	o.Observe(report)
	return failed
}

// reused 执行到首个汇总为止。已有相同汇总时只执行前面的筛选，再取用已有结果；否则计算后留存。
func (st *processState) reused(ctx context.Context, o datafusion.Options, p processPlan, at int, slot *aggregateSlot, reuse *processReuse) error {
	slot.mu.Lock()
	if slot.aliases != nil {
		slot.mu.Unlock()
		p.to = at
		if err := st.attempt(ctx, o, p, reuse); err != nil {
			return err
		}
		return st.step(p.steps, at, p.resolve, reuse)
	}
	// 相同的请求在此排队，与现有引擎一样只计算一次。
	defer slot.mu.Unlock()
	p.to = at + 1
	// 段内改用现有引擎时不再经过 reuse，避免重复加锁。
	if err := st.attempt(ctx, o, p, nil); err != nil {
		return err
	}
	if len(st.rows) <= 2048 {
		var aliases []string
		list, _ := st.logs[len(st.logs)-1].Detail["metrics"].([]body)
		for _, m := range list {
			alias, _ := m["alias"].(string)
			aliases = append(aliases, alias)
		}
		slot.rows, slot.aliases = st.rows, aliases
	}
	return nil
}

// processReason 返回可写入诊断的原因，不含取值。
func processReason(err error) string {
	var no datafusion.Unsupported
	if errors.As(err, &no) || strings.HasPrefix(err.Error(), "DataFusion") {
		return err.Error()
	}
	return "DataFusion 执行失败"
}

// execute 在 DataFusion 中执行一段并更新 st。第一个返回值是业务错误，第二个表示须改用现有引擎。
//
// 行转列的列由数据决定：每遇到一次，先查出该字段的不同取值，再重新编译，因此有 n 次行转列时共执行 n+1 次。
func (st *processState) execute(ctx context.Context, o datafusion.Options, p processPlan, report *datafusion.Report) (failed, err error) {
	p.pivots = map[[2]int][]any{}
	for {
		c, err := compileProcess(p)
		if err != nil || c.failed != nil {
			return c.failure(), err
		}
		frames, err := c.send(ctx, o, report)
		if err != nil {
			return nil, err
		}
		if failed, err := c.verify(frames); failed != nil || err != nil {
			return failed, err
		}
		if c.wanted == nil {
			return nil, c.apply(st, p, frames)
		}
		p.pivots[[2]int{c.wanted.outer, c.wanted.inner}] = c.distinctValues(frames[len(frames)-1])
	}
}

// failure 返回编译时已经确定的业务报错。
func (c *processCompiler) failure() error {
	if c == nil {
		return nil
	}
	return c.failed
}

// send 执行编译结果，返回各份附加结果与正式结果，并写回计数。
func (c *processCompiler) send(ctx context.Context, o datafusion.Options, report *datafusion.Report) ([]*processFrame, error) {
	report.Stages += len(c.prog.stages)
	plan := datafusion.Plan{Version: 3, Stages: c.prog.stages, Extra: c.prog.extra, SQL: c.prog.sql}
	var writes []func(io.Writer) error
	for i, table := range c.tables {
		plan.Tables = append(plan.Tables, "t"+strconv.Itoa(i))
		writes = append(writes, func(w io.Writer) error { return table.write(w, i, c.needs) })
	}
	frames := make([]*processFrame, len(plan.Extra)+1)
	err := datafusion.Execute(ctx, o, plan, writes, report, func(reply datafusion.Reply) (func(int, io.Reader) error, error) {
		if len(reply.Rows) != len(plan.Stages) || reply.Step != 0 {
			return nil, datafusion.ErrResult
		}
		if err := c.prog.count(reply.Rows); err != nil {
			return nil, err
		}
		return func(k int, r io.Reader) (err error) {
			frames[k], err = readProcessFrame(r)
			return err
		}, nil
	})
	return frames, err
}

// verify 按步骤次序核对数据，返回首个业务报错。
func (c *processCompiler) verify(frames []*processFrame) (failed, err error) {
	for _, atom := range c.prog.atoms {
		if atom.sampled && *atom.in == 0 {
			return nil, datafusion.No("空数据下无法解析未声明的字段")
		}
	}
	for _, check := range c.prog.checks {
		if err := check.run(frames); err != nil {
			return failedProcessStep(check.atom, err), nil
		}
	}
	return nil, nil
}

// count 把各段返回的计数写回对应的步骤。
func (p *processProgram) count(rows []json.RawMessage) error {
	for at, assign := range p.assign {
		var got []int
		raw := rows[at]
		if p.stages[at].Kind == "table" {
			var n int
			if err := json.Unmarshal(raw, &n); err != nil {
				return err
			}
			got = []int{n}
		} else if err := json.Unmarshal(raw, &got); err != nil {
			return err
		}
		if p.stages[at].Kind == "values" && len(got) == 0 {
			return datafusion.ErrResult
		}
		assign(got)
	}
	for _, f := range p.after {
		f()
	}
	return nil
}

// apply 用引擎返回的行号、计数与数值更新状态：还原血缘、步骤记录与交付的行。
func (c *processCompiler) apply(st *processState, p processPlan, frames []*processFrame) error {
	prog := &c.prog
	// groups 依次还原各次汇总后每一组的来源。
	groups := make([]map[int]processedRow, len(prog.levels))
	trace := func(o processOrigin, f *processFrame, row int) processedRow {
		var out processedRow
		if at := f.ints["i"][row]; o.level < 0 {
			out = processedRow{src: st.rows[at].src, joined: st.rows[at].joined}
		} else {
			out = groups[o.level][at]
		}
		for _, j := range o.joins {
			var same []int
			plan := prog.joins[j.join]
			if rep := f.ints[j.col][row]; rep >= 0 {
				if same = plan.hits[rep]; same == nil {
					same = []int{rep}
				}
			}
			out = joinedRow(out, plan.right, same, plan.source, st.source)
		}
		return out
	}
	for k, level := range prog.levels {
		f := frames[level.extra]
		groups[k] = map[int]processedRow{}
		for i := range f.rows {
			g := f.ints["g"][i]
			row, into := trace(level, f, i), groups[k][g]
			into.src = append(into.src, row.src...)
			into.joined = mergeJoined(into.joined, row.joined)
			groups[k][g] = into
		}
		for g, row := range groups[k] {
			row.src = uniqueSortedInts(row.src)
			groups[k][g] = row
		}
	}
	entering := func(atom *processAtom) []processedRow {
		if atom.entering == nil {
			return nil
		}
		f := frames[atom.entering.extra]
		out := make([]processedRow, f.rows)
		for i := range out {
			out[i] = trace(*atom.entering, f, i)
		}
		return out
	}

	columns := st.columns
	for at := 0; at < len(prog.atoms); {
		first := prog.atoms[at]
		to := at
		for to < len(prog.atoms) && prog.atoms[to].outer == first.outer {
			to++
		}
		step := p.steps[first.outer]
		op := strings.ToLower(strings.TrimSpace(step.Op))
		log := st.startLog(first.outer, step, op)
		log.InputRows, log.OutputRows, log.Detail = *first.in, *prog.atoms[to-1].out, first.detail
		if op == "custom" {
			log.Detail = compositeDetail(step.call, prog.atoms[at:to], entering)
		}
		if err := st.keys.apply(op, log.Detail, p.resolve, columns); err != nil {
			return datafusion.No("步骤未通过校验")
		}
		rows := entering(first)
		st.cut.observe(op, rows, log.Detail)
		if op == "limit" {
			if first.tied != nil && *first.tied > 0 {
				st.ties.found = &limitTie{Count: step.Count, Field: st.ties.field, Dropped: *first.tied}
				log.Detail["tied"] = *first.tied
			}
		} else {
			st.ties.observe(op, nil, log.Detail, step.Count)
		}
		st.grouped = st.grouped || op == "aggregate"
		if op == "filter" && st.grouped && st.beforeGroupFilter == nil && log.OutputRows < log.InputRows {
			st.beforeGroupFilter = lineageUnion(rows)
		}
		st.logs = append(st.logs, log)
		at = to
	}

	f := frames[len(frames)-1]
	last := processOrigin{level: prog.out.level, joins: prog.out.joins}
	if f.rows != *prog.out.count {
		return datafusion.ErrResult
	}
	rows := make([]processedRow, f.rows)
	for i := range rows {
		rows[i] = trace(last, f, i)
		if prog.out.whole {
			rows[i].data = st.rows[f.ints["i"][i]].data
			if len(prog.out.cells) == 0 {
				continue
			}
			rows[i].data = cloneBody(rows[i].data)
		} else {
			rows[i].data = make(body, len(prog.out.cells))
		}
		for field, cell := range prog.out.cells {
			rows[i].data[field] = c.value(cell, f, i)
		}
	}
	st.rows, st.columns = rows, prog.columns
	// 关联来源的名称由列与说明推出，与执行结果无关，故在成功之后才登记。
	for k := range prog.joins {
		right := prog.joins[k].right
		name := right.Name
		if right.lineageSource != "" {
			name = right.lineageSourceName
		}
		if prog.joins[k].source != st.source {
			st.names[prog.joins[k].source] = name
		}
		for ds, name := range right.joinedNames {
			if ds != st.source {
				st.names[ds] = name
			}
		}
	}
	return nil
}

// compositeDetail 汇总组合算子内部各步的执行情况，结构与 processComposite 的说明一致。
func compositeDetail(call *scriptCall, atoms []*processAtom, entering func(*processAtom) []processedRow) body {
	cut := limitTracker{}
	steps := []body{}
	for _, atom := range atoms {
		cut.observe(atom.step.Op, entering(atom), atom.detail)
		steps = append(steps, body{"op": atom.step.Op, "name": atom.name, "inputRows": *atom.in, "outputRows": *atom.out, "detail": atom.detail})
	}
	d := call.definition
	return body{"operator": d.Code, "version": d.Version, "name": d.Name, "args": call.params, "traced": true, "millis": 0, "steps": steps, limitedRowsKey: cut}
}

// processDifference 比较两种引擎的状态，返回首个差异的位置，一致时为空串。位置只含行号、步骤序号与项目名称。
// superseded 表示后面的步骤会使截取记录作废，此时 DataFusion 不取回截取前的来源，两边不必相同。
func processDifference(want, got *processState, superseded bool) string {
	if !reflect.DeepEqual(want.columns, got.columns) {
		return "列"
	}
	if len(want.logs) != len(got.logs) {
		return "步骤数"
	}
	for i := range want.logs {
		a, b := want.logs[i], got.logs[i]
		a.Detail, b.Detail = withoutMillis(a.Detail), withoutMillis(b.Detail)
		if !reflect.DeepEqual(a, b) {
			return "步骤记录 " + strconv.Itoa(i+1)
		}
	}
	if len(want.rows) != len(got.rows) {
		return "行数"
	}
	for i := range want.rows {
		at := " 第 " + strconv.Itoa(i+1) + " 行"
		switch {
		case !reflect.DeepEqual(want.rows[i].data, got.rows[i].data):
			return "取值" + at
		case !reflect.DeepEqual(want.rows[i].src, got.rows[i].src):
			return "来源行" + at
		case !reflect.DeepEqual(want.rows[i].joined, got.rows[i].joined):
			return "关联来源" + at
		}
	}
	switch {
	case !reflect.DeepEqual(want.ties, got.ties):
		return "截取并列"
	case !reflect.DeepEqual(want.beforeGroupFilter, got.beforeGroupFilter):
		return "分组筛选前的来源"
	case !superseded && !reflect.DeepEqual(want.cut.rows(), got.cut.rows()):
		return "截取前的来源"
	case !reflect.DeepEqual(want.keys, got.keys):
		return "唯一键"
	case !reflect.DeepEqual(want.names, got.names):
		return "关联来源名称"
	}
	return ""
}

// withoutMillis 去掉耗时，其他内容不变。
func withoutMillis(detail body) body {
	if _, ok := detail["millis"]; !ok {
		return detail
	}
	out := maps.Clone(detail)
	delete(out, "millis")
	return out
}
