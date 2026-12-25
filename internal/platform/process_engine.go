package platform

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"

	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/datafusion"
	"rulehub/internal/engine"
)

// processEngineSettings 加工与查询和明细链共用配额、套接字及上层截止时间。
func processEngineSettings(ctx context.Context) datafusion.Options {
	return datafusion.Options{Observe: observeProcessEngine(ctx)}.Defaults()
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
			if r.Reason != "" {
				level = slog.LevelError
			}
			slog.Log(ctx, level, name, "engine", r.Engine, "reason", r.Reason, "rows", r.Rows, "steps", r.Steps, "stages", r.Stages, "queueMs", r.QueueMillis, "dataFusionMs", r.DataFusionMillis, "peakRssBytes", r.PeakRSS, "inputBytes", r.InputBytes)

		}
	}
}

// run 执行全部步骤，更新 st。reuse 只在主流程与独立重算中提供。
func (st *processState) run(args mcpProcessDatasetArgs, resolve mcpProcessResolver, reuse *processReuse) error {
	ctx := args.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	o := processEngineSettings(ctx)
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	for at := 0; at < len(args.Steps); {
		if err := ctx.Err(); err != nil {
			return err
		}
		to := at
		for to < len(args.Steps) && !scriptBoundary(args.Steps[to]) {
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
		if err := st.compute(ctx, o, plan, reuse); err != nil {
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

// clone 复制状态，仅在完整执行成功后提交。行与列只会整体替换，不会原地修改。
func (st *processState) clone() *processState {
	out := *st
	out.names = maps.Clone(st.names)
	out.logs = slices.Clone(st.logs)
	return &out
}

// compute 前面只有筛选的首个汇总单独成段，以便复用已完成的 DataFusion 结果。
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

// attempt 执行一段，所有结果到齐后才更新状态。
func (st *processState) attempt(ctx context.Context, o datafusion.Options, p processPlan, reuse *processReuse) error {
	if p.from == p.to {
		return nil
	}
	report := datafusion.Report{Engine: "datafusion", Rows: len(st.rows), Steps: p.to - p.from}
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
	report.Reason = processReason(err)
	o.Observe(report)
	return err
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
	// 相同的请求在此排队，只计算一次。
	defer slot.mu.Unlock()
	p.to = at + 1
	// 未命中时只执行一次，失败不写入复用槽。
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

// execute 在 DataFusion 中执行一段并更新 st。第一个返回值是业务错误，第二个表示编译或执行故障。
//
// 行转列的列由数据决定：每遇到一次，先查出该字段的不同取值，再重新编译，因此有 n 次行转列时共执行 n+1 次。
func (st *processState) execute(ctx context.Context, o datafusion.Options, p processPlan, report *datafusion.Report) (failed, err error) {
	p.pivots = map[[2]int][]any{}
	for {
		c, err := compileProcess(p)
		if err != nil || c.failed != nil {
			var business *processStepError
			if errors.As(err, &business) {
				return business, nil
			}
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

// processSingle 组合试算与整体指标派生也走声明式编译。脚本由 run 识别并且仅调用一次。
func processSingle(ctx context.Context, rows []processedRow, cols []engine.Column, step mcpProcessStep) ([]processedRow, []engine.Column, body, error) {
	state := processState{rows: rows, columns: cols, names: map[string]string{}}
	if err := state.run(mcpProcessDatasetArgs{ctx: ctx, Steps: []mcpProcessStep{step}}, nil, nil); err != nil {
		if e, ok := err.(*processStepError); ok {
			return nil, nil, nil, e.err
		}
		return nil, nil, nil, err
	}
	return state.rows, state.columns, state.logs[0].Detail, nil
}
