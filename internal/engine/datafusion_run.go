package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"time"

	"rulehub/internal/datafusion"
)

// EngineMode、DataFusionOptions 与 DataFusionReport 沿用共用层的定义，设置与诊断的格式只有一份。
type (
	EngineMode        = datafusion.Mode
	DataFusionOptions = datafusion.Options
	DataFusionReport  = datafusion.Report
)

const (
	// EngineLegacy 只用现有引擎。
	EngineLegacy = datafusion.Legacy
	// EngineDual 两边都算，逐值比对，始终交付现有引擎的结果。
	EngineDual = datafusion.Dual
	// EngineDataFusion 由 DataFusion 计算，不支持或引擎故障时改用现有引擎。
	EngineDataFusion = datafusion.On
)

type dataFusionKey struct{}

// WithDataFusion 为本次执行选择计算引擎。未调用时行为与原来完全相同。
func WithDataFusion(ctx context.Context, o DataFusionOptions) context.Context {
	return context.WithValue(ctx, dataFusionKey{}, o)
}

// dataFusionOptions 读取本次执行的设置。没有服务地址时视为关闭。
func dataFusionOptions(ctx context.Context) (DataFusionOptions, bool) {
	o, _ := ctx.Value(dataFusionKey{}).(DataFusionOptions)
	return o.Ready()
}

// dfStepError 是编译结果判定的业务错误，文字与现有引擎相同，不得回退。
type dfStepError struct{ error }

// Unwrap 保留原错误链。
func (e dfStepError) Unwrap() error { return e.error }

// evaluate 是明细链唯一的执行入口，按设置选择引擎。
// 业务校验错误照常返回；只有不支持、服务不可用、资源不足与引擎故障才改用现有引擎，并写明原因。
func (s *RelationStream) evaluate(q *Relation) (*rowStore, error) {
	o, enabled := dataFusionOptions(s.scope.ctx)
	if !enabled {
		return s.run(q)
	}
	report := DataFusionReport{Mode: o.Mode, Engine: "legacy", Steps: len(q.Steps)}
	defer func() {
		if o.Observe != nil {
			o.Observe(report)
		}
	}()
	if o.Mode == EngineDataFusion {
		f, traces, err := s.viaDataFusion(s.scope, q, o, &report)
		var business dfStepError
		if err == nil || errors.As(err, &business) {
			report.Engine = "datafusion"
			if s.trace != nil {
				for _, t := range traces {
					t.ID = fmt.Sprintf("r%d", len(s.trace)+1)
					s.trace[t.ID] = &t
				}
			}
			if f != nil {
				report.Rows = f.n
			}
			return f, err
		}
		if e := s.scope.ctx.Err(); e != nil {
			return nil, e
		}
		report.Reason = err.Error()
		return s.runTimed(q, &report)
	}
	// 先得到要交付的结果，再另开预算比对。DataFusion 的任何故障都不影响本次交付。
	if s.trace == nil {
		// 调用方不需要逐步记录时，也保留一份供比对。
		s.trace = map[string]*OperatorTrace{}
		defer func() { s.trace = nil }()
	}
	before := len(s.trace)
	want, failed := s.runTimed(q, &report)
	if s.scope.ctx.Err() != nil {
		return want, failed
	}
	ctx := s.scope.ctx
	if end, ok := ctx.Deadline(); ok {
		// 比对至多占用剩余时间的一半，给后续步骤留出余量。
		o.Timeout = min(o.Timeout, time.Until(end)/2)
	}
	side := newSpillScope(WithStreamLimits(ctx, s.scope.res.limits))
	defer side.close()
	got, traces, err := s.viaDataFusion(side, q, o, &report)
	var business dfStepError
	if err != nil && !errors.As(err, &business) {
		report.Reason = err.Error()
		return want, failed
	}
	report.Compared = true
	switch {
	case err != nil || failed != nil:
		if err == nil || failed == nil || err.Error() != failed.Error() {
			report.Mismatch = "报错不一致"
		}
	default:
		if report.Mismatch, err = dfDifference(want, got); err != nil {
			report.Compared, report.Reason = false, err.Error()
		}
	}
	if report.Compared && report.Mismatch == "" {
		report.Mismatch = s.traceDifference(before, traces)
	}
	return want, failed
}

// traceDifference 核对逐步的算子、输入行数与输出行数。before 为本次执行之前已有的记录数。
func (s *RelationStream) traceDifference(before int, traces []OperatorTrace) string {
	if len(s.trace)-before != len(traces) {
		return "已完成的步骤数不同"
	}
	for i, got := range traces {
		want := s.trace[fmt.Sprintf("r%d", before+i+1)]
		if want == nil || want.Op != got.Op || want.Input != got.Input || want.Output != got.Output {
			return fmt.Sprintf("第 %d 条逐步行数（%s）不同", i+1, got.Op)
		}
	}
	return ""
}

// runTimed 执行现有引擎并计时。
func (s *RelationStream) runTimed(q *Relation, report *DataFusionReport) (*rowStore, error) {
	start := time.Now()
	f, err := s.run(q)
	report.LegacyMillis = time.Since(start).Milliseconds()
	if f != nil {
		report.Rows = f.n
	}
	return f, err
}

// dfDifference 逐行逐列比较两份结果，返回首个差异的位置。类型、行序和精确值都须相同，不设容差。
func dfDifference(want, got *rowStore) (string, error) {
	if len(want.cols) != len(got.cols) {
		return "列数不同", nil
	}
	for i := range want.cols {
		if want.cols[i] != got.cols[i] {
			return fmt.Sprintf("第 %d 列的结构不同", i+1), nil
		}
	}
	if want.n != got.n {
		return fmt.Sprintf("行数不同：现有引擎 %d 行，DataFusion %d 行", want.n, got.n), nil
	}
	found := errors.New("mismatch")
	where := ""
	err := want.scan(0, want.n, func(k int, a []any) error {
		b, err := got.at(k)
		if err != nil {
			return err
		}
		for i := range a {
			if !dfSame(a[i], b[i]) {
				where = fmt.Sprintf("第 %d 行第 %d 列（%s）不同", k+1, i+1, want.cols[i].Type)
				return found
			}
		}
		return nil
	})
	if errors.Is(err, found) {
		err = nil
	}
	return where, err
}

// dfSame 要求类型与取值都相同。时间戳还须保留原来的时区偏移。
func dfSame(a, b any) bool {
	switch x := a.(type) {
	case *big.Rat:
		y, ok := b.(*big.Rat)
		return ok && x.Cmp(y) == 0
	case relTimestamp:
		y, ok := b.(relTimestamp)
		return ok && x.String() == y.String()
	}
	return a == b
}

// viaDataFusion 编译、发送并取回一条链的结果。全部行到齐且没有出错行时才返回，不会交付半份结果。
func (s *RelationStream) viaDataFusion(scope *spillScope, q *Relation, o DataFusionOptions, report *DataFusionReport) (out *rowStore, traces []OperatorTrace, err error) {
	start := time.Now()
	defer func() { report.DataFusionMillis = time.Since(start).Milliseconds() }()
	defer func() {
		// 编解码的意外错误只影响本次尝试，由现有引擎接手。
		if p := recover(); p != nil {
			err = fmt.Errorf("DataFusion 接入异常：%v", p)
		}
		if err != nil && out != nil {
			out.close()
			out = nil
		}
	}()
	keys, names := []string{}, map[string]string{}
	inputs := map[string]dfInput{}
	var visit func(*Relation) error
	visit = func(q *Relation) error {
		key := q.scanKey()
		f := s.data[key]
		if _, ok := s.schema[key]; !ok || f == nil {
			return dfNo("来源未读取完整")
		}
		if names[key] == "" {
			names[key] = fmt.Sprintf("t%d", len(keys))
			keys = append(keys, key)
			in := dfInput{cols: f.cols, rows: f.n, digits: make([]dfDigits, len(f.cols))}
			for i := range in.digits {
				in.digits[i] = dfDigits{I: 1, S: 0}
			}
			inputs[key] = in
		}
		for _, step := range q.Steps {
			if step.Right != nil {
				if err := visit(step.Right); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err = visit(q); err != nil {
		return nil, nil, err
	}
	// 先按最小位数试编译，不支持的算子不必扫描数据。
	if _, err = compileDataFusion(scope.ctx, q, inputs, names, scope.res.limits.Rows); err != nil {
		return nil, nil, err
	}
	for _, key := range keys {
		if inputs[key], err = dfMeasure(s.data[key]); err != nil {
			return nil, nil, err
		}
	}
	prog, err := compileDataFusion(scope.ctx, q, inputs, names, scope.res.limits.Rows)
	if err != nil {
		return nil, nil, err
	}
	report.Stages = len(prog.stages)
	plan := datafusion.Plan{Version: 2, Stages: prog.stages, SQL: prog.sql}
	var writes []func(io.Writer) error
	for _, key := range keys {
		plan.Tables = append(plan.Tables, names[key])
		writes = append(writes, func(w io.Writer) error { return dfWrite(w, s.data[key], inputs[key]) })
	}
	// failed 是编译结果判定的业务错误，与引擎故障分开返回。
	var failed error
	err = datafusion.Execute(scope.ctx, o, plan, writes, report, func(reply datafusion.Reply) (func(int, io.Reader) error, error) {
		rows := make([]*int, len(reply.Rows))
		for i, raw := range reply.Rows {
			if err := json.Unmarshal(raw, &rows[i]); err != nil {
				return nil, err
			}
		}
		if step := max(reply.Step, -reply.Step); step != 0 {
			var err error
			if traces, err = prog.traces(rows, -1, step-1, start); err == nil {
				failed = prog.failure(step, reply.Step > 0)
			}
			return nil, err
		}
		out = scope.table(relColumnsOf(prog.out))
		return func(_ int, r io.Reader) error {
			fail, total, err := dfRead(r, prog.out, out.add)
			if err != nil {
				return err
			}
			done := len(prog.steps)
			if fail > 0 {
				done = fail - 1
			}
			if traces, err = prog.traces(rows, total, done, start); err == nil && fail > 0 {
				failed = prog.failure(fail, true)
				return datafusion.ErrStop
			}
			return err
		}, nil
	})
	if err == nil {
		err = failed
	}
	return out, traces, err
}

// relColumnsOf 取交付列的契约。
func relColumnsOf(t dfTable) []RelColumn { return t.schema() }

// traces 还原前 done 步的逐步行数。rows 为各段返回的行数，final 为交付的行数，-1 表示没有交付。
// 多个步骤合并在一条查询中执行，没有单独的耗时：Nanos 为 0，起止时间为整条链的起止时间，并注明引擎。
func (p *dfProgram) traces(rows []*int, final, done int, start time.Time) ([]OperatorTrace, error) {
	sizes := make([]int, len(p.sizes))
	for i, s := range p.sizes {
		n := -1
		switch s.op {
		case "known":
			n = s.n
		case "stage":
			if s.n < len(rows) && rows[s.n] != nil {
				n = *rows[s.n]
			}
		case "take", "skip":
			if n = sizes[s.from]; n >= 0 {
				if n = min(n, s.n); s.op == "skip" {
					n = sizes[s.from] - n
				}
			}
		case "final":
			n = final
		}
		sizes[i] = n
	}
	if done > len(p.steps) {
		return nil, errDataFusionResult
	}
	var out []OperatorTrace
	end := time.Now().UnixMilli()
	for _, step := range p.steps[:done] {
		t := OperatorTrace{Op: step.op, Engine: "datafusion", Input: sizes[step.in], Output: sizes[step.out], StartedAt: start.UnixMilli(), FinishedAt: end}
		if t.Input < 0 || t.Output < 0 || step.right >= 0 && sizes[step.right] < 0 {
			return nil, errDataFusionResult
		}
		if step.right >= 0 {
			t.Input += sizes[step.right]
		}
		out = append(out, t)
	}
	return out, nil
}

// failure 还原与现有引擎相同的报错。divide 为真表示除零，否则为中间结果超出行数。
func (p *dfProgram) failure(step int, divide bool) error {
	if step > len(p.steps) {
		return errDataFusionResult
	}
	err := errors.New("中间结果超过任务行数预算")
	if divide {
		err = errDivideByZero
	}
	label := p.steps[step-1]
	return dfStepError{fmt.Errorf("第 %d 个明细步骤 %s，%w", label.index, label.op, err)}
}
