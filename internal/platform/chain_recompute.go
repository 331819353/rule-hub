package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/big"
	"slices"
	"strings"
	"sync"
	"time"

	"rulehub/internal/engine"
)

// 独立重算：编排单元时，另一个智能体同时只依据规则文字与同一份数据再编一条链，平台比较两边结果。它用来发现
// 「规则理解错了、但数字前后一致」的问题，这类问题没有任何信号，只能靠第二次独立编排发现。
//
//   - 只在单元预览（编排）时运行，与主编排并行，正式请求重放已核对的链路，不再重算；
//   - 使用平台内置算子，不另建数据库；
//   - 不一致时只列出差异，不裁决：两边理解不同通常说明规则有歧义，由作者确认口径。

const (
	// mcpChainRecomputePath / mcpChainRecomputeDomain 是独立重算技能的 MCP 入口与会话域。
	mcpChainRecomputePath   = "/internal/v1/mcp/chain-recompute"
	mcpChainRecomputeDomain = "chain-recompute"
	chainRecomputeBudget    = 110 * time.Second
	// chainRecomputeWait 是主编排完成后最多再等待的时间。
	chainRecomputeWait = 25 * time.Second
	// chainRecomputeRejects 是加工核验未通过时的退回次数。
	chainRecomputeRejects = 2
	chainMaxDifferences   = 20
)

const (
	recomputeAgree     = "agree"   // 可比较的指标全部一致
	recomputeDiffer    = "differ"  // 有指标或范围不同
	recomputeNotRun    = "notrun"  // 未能在时限内完成
	recomputeNothing   = "nothing" // 两边没有可以比较的结果
	recomputeTolerance = "0.00501" // 两位小数展示的舍入差
)

// chainDifference 是两条链结果的一处不同。
type chainDifference struct {
	// RuleRef 是依据的规则草稿，如「逻辑草稿 1、2」。
	RuleRef     string `json:"ruleRef"`
	Measure     string `json:"measure"`
	Object      string `json:"object,omitempty"`
	Current     string `json:"current"`
	Independent string `json:"independent"`
}

// chainRecomputeReport 是独立重算的比较结果，随预览保存供作者确认，不随对外接口返回。
type chainRecomputeReport struct {
	Status string `json:"status"`
	// Compared 是一致的指标数；Uncompared 是对方没有对应结果、无法比较的指标。
	Compared    int               `json:"compared"`
	Uncompared  []string          `json:"uncompared,omitempty"`
	Differences []chainDifference `json:"differences,omitempty"`
	Notes       string            `json:"notes,omitempty"`
	Millis      int64             `json:"millis"`
}

// chainRecomputeHandler 为独立重算提供加工工具，复用规则配置域的实现，但数据状态完全独立。
type chainRecomputeHandler struct {
	inner *ruleConfigMCPHandler

	mu         sync.Mutex
	rejections int
	notes      string
	done       bool
}

// finished 判断是否已有被接受的提交。
func (h *chainRecomputeHandler) finished() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.done
}

// tools 只开放读取、加工与查询，没有结论相关的工具。
func (h *chainRecomputeHandler) tools() []mcpToolDefinition {
	var out []mcpToolDefinition
	for _, t := range h.inner.tools() {
		if slices.Contains([]string{"get_unit_context", "get_unit_context_part", "process_dataset", "query_dataset"}, t.Name) {
			out = append(out, t)
		}
	}
	return append(out, mcpToolDefinition{
		Name:        "submit_recompute",
		Description: "全部逻辑规则都已用 process_dataset 落实后提交，平台据此比较。加工核验未通过时退回修正。",
		InputSchema: body{"type": "object", "properties": body{"notes": body{"type": "string", "description": "规则可能有另一种理解时说明；没有则省略"}}},
	})
}

// verification 核验独立编排的加工。规则常标为适用于全部数据集，但只有含相关字段的数据集才能落实；这里没有申报豁免的工具，
// 因此每条规则在任一数据集上落实即可，不逐个数据集要求。
func (h *chainRecomputeHandler) verification() verificationReport {
	report := h.inner.runVerification()
	implemented := map[string]bool{}
	for _, rule := range report.Rules {
		implemented[rule.RuleRef] = len(rule.Implementations) > 0
	}
	report.Failures = slices.DeleteFunc(report.Failures, func(f verificationIssue) bool {
		return f.Code == "RULE_NOT_IMPLEMENTED" && implemented[f.RuleRef]
	})
	if len(report.Failures) == 0 && report.Status == verificationFailed {
		report.Status = verificationWarnings
	}
	return report
}

// call 分派一次工具调用。
func (h *chainRecomputeHandler) call(ctx context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	switch name {
	case "get_unit_context", "get_unit_context_part", "process_dataset", "query_dataset":
		return h.inner.call(ctx, name, rawArgs)
	case "submit_recompute":
		var input struct {
			Notes string `json:"notes"`
			Final bool   `json:"platformFinalSubmission"`
		}
		_ = json.Unmarshal(rawArgs, &input)
		report := h.verification()
		h.mu.Lock()
		defer h.mu.Unlock()
		if report.Status == verificationFailed && !input.Final && h.rejections < chainRecomputeRejects {
			h.rejections++
			feedback := strings.Replace(report.gateFeedback(), "重新提交结论", "重新提交", 1)
			return mcpToolError(body{"accepted": false, "errors": []string{feedback}, "feedback": feedback})
		}
		h.notes, h.done = truncateRunes(input.Notes, 600), true
		return mcpToolOK(body{"accepted": true, "conclusion": body{"submitted": true}})
	}
	return mcpToolError(body{"error": "unknown tool: " + name})
}

// independentJob 复制编排任务，只留下作者写的逻辑规则草稿。润色后的规则已经替作者选定了一种理解，读它就发现不了
// 「平均毛利率是逐行平均还是整体比率」这类歧义；断言、指标需求、设计思路与自订算子同样不提供。没有草稿时才用规则卡片。
func independentJob(job *unitAnalysisJob) *unitAnalysisJob {
	opt := draftRuleOptimization(ruleDrafts{Logic: job.logic})
	if len(opt.LogicCards) == 0 {
		opt = newRuleConfigMCPHandler(job).ruleOptimization()
	}
	next := &unitAnalysisJob{title: job.title, inputs: job.inputs, ids: job.ids, missing: job.missing, params: job.params, meta: job.meta, optimization: &engine.RuleOptimization{}}
	for _, card := range opt.LogicCards {
		card.Assertions, card.Statements = nil, nil
		next.optimization.LogicCards = append(next.optimization.LogicCards, card)
	}
	return next
}

// startChainRecompute 与主编排同时开始独立重算，返回的函数在主编排完成后取得比较结果；不需要重算时返回 nil。
func (s *Server) startChainRecompute(ctx context.Context, job *unitAnalysisJob) func(*ruleConfigMCPHandler) *chainRecomputeReport {
	if !job.orchestrating {
		return nil
	}
	next := independentJob(job)
	if len(next.optimization.LogicCards) == 0 || newRuleConfigMCPHandler(next).planUnitGroups() != nil {
		return nil
	}
	started := time.Now()
	h := &chainRecomputeHandler{inner: newRuleConfigMCPHandler(next)}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	runner := &conclusionReviewer{s: s, meta: job.meta, title: job.title}
	go func() {
		done <- runner.run(runCtx, mcpChainRecomputeDomain, h, chainRecomputeBudget, h.finished)
	}()
	return func(main *ruleConfigMCPHandler) *chainRecomputeReport {
		defer cancel()
		var err error
		if main == nil {
			return nil
		}
		select {
		case err = <-done:
		case <-ctx.Done():
			return nil
		case <-time.After(chainRecomputeWait):
			err = context.DeadlineExceeded
		}
		report := &chainRecomputeReport{Status: recomputeNotRun}
		if err == nil {
			report = compareChains(main, h.inner)
			report.Notes = h.notes
		}
		report.Millis = time.Since(started).Milliseconds()
		slog.InfoContext(ctx, "chain recomputed", "title", job.title, "status", report.Status, "compared", report.Compared,
			"differences", len(report.Differences), "uncompared", len(report.Uncompared), "duration_ms", report.Millis, "error", err)
		return report
	}
}

// chainTable 是一个结果集按对象整理后的形式：键为各文本字段取值的组合，顺序无关。
type chainTable struct {
	data  *processedDataset
	rules []string
	keys  map[string]body
	order []string
}

// newChainTable 整理一个结果集；同一对象有多行时无法逐个比较，返回 false。
func newChainTable(p *processedDataset) (chainTable, bool) {
	t := chainTable{data: p, keys: map[string]body{}}
	for _, step := range p.Steps {
		for _, ref := range ruleRefs(step.RuleRef) {
			if ref[0] == 'L' && !slices.Contains(t.rules, ref) {
				t.rules = append(t.rules, ref)
			}
		}
	}
	var names []string
	for _, c := range p.Columns {
		if !measureColumn(conclusionDatasetInput{Columns: p.Columns, Rows: p.Rows}, c) {
			names = append(names, c.Field)
		}
	}
	for _, row := range p.Rows {
		var parts []string
		for _, f := range names {
			if !isMCPNull(row[f]) {
				parts = append(parts, strings.TrimSpace(fmt.Sprint(row[f])))
			}
		}
		slices.Sort(parts)
		key := strings.Join(parts, "·")
		if t.keys[key] != nil {
			return t, false
		}
		t.keys[key] = row
		t.order = append(t.order, key)
	}
	return t, len(t.keys) > 0
}

// measures 列出可比较的数值列，名次与序号不是规则要求的指标。
func (t chainTable) measures() []engine.Column {
	var out []engine.Column
	for _, c := range t.data.Columns {
		if measureColumn(conclusionDatasetInput{Columns: t.data.Columns, Rows: t.data.Rows}, c) && !orderColumn.MatchString(c.Label) && !orderColumn.MatchString(c.Field) {
			out = append(out, c)
		}
	}
	return out
}

// comparableScope 判断另一结果集是否含有全部指标，且至少有一个共同对象：这时对象不同才说明范围理解不一致，
// 而不是按另一个维度（如产品线）统计的结果。
func (t chainTable) comparableScope(o chainTable) bool {
	names := map[string]bool{}
	for _, c := range o.measures() {
		names[measureName(c)] = true
	}
	own := t.measures()
	if len(own) == 0 || slices.ContainsFunc(own, func(c engine.Column) bool { return !names[measureName(c)] }) {
		return false
	}
	return slices.ContainsFunc(t.order, func(k string) bool { return o.keys[k] != nil })
}

// sameKeys 判断两个结果集的对象是否完全相同。
func (t chainTable) sameKeys(o chainTable) bool {
	if len(t.keys) != len(o.keys) {
		return false
	}
	for k := range t.keys {
		if o.keys[k] == nil {
			return false
		}
	}
	return true
}

// differingKey 返回两列第一个取值不同的对象；全部一致时返回空串与 true。元与万元、比率与百分数视为同一指标。
func (t chainTable) differingKey(c engine.Column, o chainTable, oc engine.Column) (string, bool) {
	tolerance, _ := new(big.Rat).SetString(recomputeTolerance)
	first := ""
	for _, scale := range []*big.Rat{big.NewRat(1, 1), big.NewRat(100, 1), big.NewRat(1, 100), big.NewRat(10000, 1), big.NewRat(1, 10000)} {
		bad := ""
		for _, k := range t.order {
			a, okA := parseMCPRat(t.keys[k][c.Field])
			b, okB := parseMCPRat(o.keys[k][oc.Field])
			if !okA && !okB {
				continue
			}
			if okA != okB {
				bad = k
				break
			}
			gap := new(big.Rat).Sub(a, new(big.Rat).Mul(b, scale))
			if gap.Abs(gap).Cmp(tolerance) > 0 {
				bad = k
				break
			}
		}
		if bad == "" {
			return "", true
		}
		first = cmp.Or(first, bad)
	}
	return first, false
}

// measureName 去掉单位与展示用的后缀，使「收入预算元」「收入预算」视为同名。
func measureName(c engine.Column) string {
	name := cmp.Or(c.Label, c.Field)
	if i := strings.IndexAny(name, "（("); i > 0 {
		name = name[:i]
	}
	for _, suffix := range []string{"展示", "合计", "万元", "元", "率(%)"} {
		if trimmed := strings.TrimSuffix(name, suffix); trimmed != "" {
			name = trimmed
		}
	}
	return name
}

// compareChains 逐个指标比较两条链的结果。先按对象找到范围相同的结果集，再按取值对应指标，因此两边命名不同也能比较；
// 只有名称相同而取值不同，或同一规则的对象范围不同，才列为差异。
func compareChains(main, independent *ruleConfigMCPHandler) *chainRecomputeReport {
	tables := func(h *ruleConfigMCPHandler, finalsOnly bool) []chainTable {
		h.mu.Lock()
		processed := slices.Clone(h.processed)
		h.mu.Unlock()
		summaries := make([]processedDatasetSummary, len(processed))
		for i, p := range processed {
			summaries[i] = p.summary(0)
		}
		skip := intermediateIDs(summaries)
		var out []chainTable
		for _, p := range processed {
			if p.SupersededBy != "" || finalsOnly && skip[p.ID] {
				continue
			}
			if t, ok := newChainTable(p); ok && len(t.rules) > 0 {
				out = append(out, t)
			}
		}
		return out
	}
	report := &chainRecomputeReport{}
	current := tables(main, false)
	for _, t := range tables(independent, true) {
		// 独立重算按草稿编号，页面沿用「逻辑草稿 1」的说法。
		rule := "逻辑草稿 " + strings.ReplaceAll(strings.Join(t.rules, "、"), "L", "")
		var same []chainTable
		for _, o := range current {
			if t.sameKeys(o) {
				same = append(same, o)
			}
		}
		if len(same) == 0 {
			// 指标相同而对象不同：范围理解不一致。
			for _, o := range current {
				if t.comparableScope(o) {
					only := func(a, b chainTable) string {
						var out []string
						for _, k := range a.order {
							if b.keys[k] == nil && len(out) < 6 {
								out = append(out, k)
							}
						}
						return cmp.Or(strings.Join(out, "、"), "无")
					}
					report.Differences = append(report.Differences, chainDifference{RuleRef: rule, Measure: "对象范围",
						Current: fmt.Sprintf("%d 个，多出：%s", len(o.keys), only(o, t)), Independent: fmt.Sprintf("%d 个，多出：%s", len(t.keys), only(t, o))})
					break
				}
			}
		}
		for _, c := range t.measures() {
			matched := false
			var named *chainDifference
			for _, o := range same {
				for _, oc := range o.measures() {
					at, equal := t.differingKey(c, o, oc)
					if equal {
						matched = true
						break
					}
					if named == nil && measureName(c) == measureName(oc) {
						named = &chainDifference{RuleRef: rule, Measure: measureName(c), Object: at, Current: fmt.Sprint(o.keys[at][oc.Field]), Independent: fmt.Sprint(t.keys[at][c.Field])}
					}
				}
				if matched {
					break
				}
			}
			switch {
			case matched:
				report.Compared++
			case named != nil:
				report.Differences = append(report.Differences, *named)
			default:
				report.Uncompared = append(report.Uncompared, rule+" "+measureName(c))
			}
		}
	}
	report.Differences = report.Differences[:min(len(report.Differences), chainMaxDifferences)]
	switch {
	case len(report.Differences) > 0:
		report.Status = recomputeDiffer
	case report.Compared == 0:
		report.Status = recomputeNothing
	default:
		report.Status = recomputeAgree
	}
	return report
}
