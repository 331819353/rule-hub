package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"rulehub/internal/datafusion"
)

// DataFusionOptions 与 DataFusionReport 供调用方设置预算并观察执行结果。
type DataFusionOptions = datafusion.Options
type DataFusionReport = datafusion.Report

type dataFusionKey struct{}

// WithDataFusion 给当前请求绑定连接、配额和诊断回调。
func WithDataFusion(ctx context.Context, o DataFusionOptions) context.Context {
	return context.WithValue(ctx, dataFusionKey{}, o)
}

// dataFusionOptions 在没有显式注入时也使用同一服务。
func dataFusionOptions(ctx context.Context) DataFusionOptions {
	o, _ := ctx.Value(dataFusionKey{}).(DataFusionOptions)
	return o.Defaults()
}

// dfStepError 标识引擎已判定的业务错误，与传输错误分开记录。
type dfStepError struct{ error }

func (e dfStepError) Unwrap() error { return e.error }

// evaluate 只接受 DataFusion 的完整结果，失败时不重复执行，不交付部分输出。
func (s *RelationStream) evaluate(q *Relation) (*rowStore, error) {
	o := dataFusionOptions(s.scope.ctx)
	report := DataFusionReport{Engine: "datafusion", Steps: len(q.Steps)}
	f, traces, err := s.viaDataFusion(s.scope, q, o, &report)
	if s.trace != nil {
		for _, t := range traces {
			t.ID = fmt.Sprintf("r%d", len(s.trace)+1)
			s.trace[t.ID] = &t
		}
	}
	if f != nil {
		report.Rows = f.n
	}
	var business dfStepError
	if err != nil && !errors.As(err, &business) {
		report.Reason = "DataFusion 执行失败"
		if strings.HasPrefix(err.Error(), "DataFusion") || errors.As(err, new(dfUnsupported)) {
			report.Reason = err.Error()
		}
	}
	if o.Observe != nil {
		o.Observe(report)
	}
	return f, err
}

// viaDataFusion 编译、发送并取回一条链的结果。全部行到齐且没有出错行时才返回，不会交付半份结果。
func (s *RelationStream) viaDataFusion(scope *spillScope, q *Relation, o DataFusionOptions, report *DataFusionReport) (out *rowStore, traces []OperatorTrace, err error) {
	start := time.Now()
	defer func() { report.DataFusionMillis = time.Since(start).Milliseconds() }()
	defer func() {
		// 编解码失败时丢弃结果，避免泄露行内容。
		if p := recover(); p != nil {
			err = errors.New("DataFusion 编解码异常")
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
	plan := datafusion.Plan{Work: max(0, scope.res.limits.Work-scope.res.work), Version: 2, Stages: prog.stages, SQL: prog.sql}
	var writes []func(io.Writer) error
	for _, key := range keys {
		plan.Tables = append(plan.Tables, names[key])
		writes = append(writes, func(w io.Writer) error { return dfWrite(w, s.data[key], inputs[key]) })
	}
	// failed 是编译结果判定的业务错误，与引擎故障分开返回。
	var failed error
	err = datafusion.Execute(scope.ctx, o, plan, writes, report, func(reply datafusion.Reply) (func(int, io.Reader) error, error) {
		if e := scope.res.charge(scope.ctx, reply.Work); e != nil {
			return nil, e
		}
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

// failure 还原原有的报错。divide 为真表示除零，否则为中间结果超出行数。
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
