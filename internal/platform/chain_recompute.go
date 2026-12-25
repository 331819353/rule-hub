package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math/big"
	"reflect"
	"regexp"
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
	// chainRecomputeBudget 只防失控。独立重算与主编排并行，主编排完成后最多再等 chainRecomputeWait 就会取消，
	// 因此在主编排仍在进行时按较短的固定时限停止，既不省时间，又会丢掉即将完成的核对。
	chainRecomputeBudget = 5 * time.Minute
	// chainRecomputeWait 是主编排完成后最多再等待的时间。
	chainRecomputeWait = 25 * time.Second
	// chainRecomputeRejects 是加工核验未通过时的退回次数。
	chainRecomputeRejects = 2
	chainMaxDifferences   = 20
	// recomputeCardsMost 与 recomputeCardsBytes 是独立重算能处理的规则条数与文字体积。
	recomputeCardsMost  = 24
	recomputeCardsBytes = 48 << 10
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

// chainRecomputeHandler 为独立重算提供工具：与编排同样用 run_processing_plan 提交步骤，但数据状态完全独立，
// 不要求输出与用途，也不提供断言声明与算子。
type chainRecomputeHandler struct {
	plan *processingPlanHandler
	stop context.CancelFunc // 仅停止独立复核，不能取消主链。

	mu         sync.Mutex
	rejections int
	exhausted  bool
	notes      string
	done       bool
}

// newChainRecomputeHandler 建立独立重算的处理器，job 须由 independentJob 得到。
func newChainRecomputeHandler(job *unitAnalysisJob) *chainRecomputeHandler {
	inner := newRuleConfigMCPHandler(job)
	inner.independent = true
	plan := newProcessingPlanHandler(inner)
	plan.independent = true
	return &chainRecomputeHandler{plan: plan}
}

// finished 判断是否已有被接受的提交。
func (h *chainRecomputeHandler) finished() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.done
}

// tools 只开放读取、执行与查询，没有结论相关的工具。
func (h *chainRecomputeHandler) tools() []mcpToolDefinition {
	return append(h.plan.tools(), mcpToolDefinition{
		Name:        "submit_recompute",
		Description: "全部逻辑规则都已用 run_processing_plan 落实、返回 passed 后提交，平台据此比较。未通过时退回修正。",
		InputSchema: body{"type": "object", "properties": body{"notes": body{"type": "string", "description": "规则可能有另一种理解时说明；没有则省略"}}},
	})
}

// call 分派一次工具调用。
func (h *chainRecomputeHandler) call(ctx context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	switch name {
	case "get_unit_context", "get_unit_context_part", "run_processing_plan", "query_dataset":
		return h.plan.call(ctx, name, rawArgs)
	case "submit_recompute":
		var input struct {
			Notes string `json:"notes"`
			Final bool   `json:"platformFinalSubmission"`
		}
		if err := json.Unmarshal(rawArgs, &input); err != nil {
			return mcpToolError(body{"accepted": false, "feedback": "无法读取重算提交，请检查提交格式。"})
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		// 最后一轮只能结束复核，不能把缺失的加工步骤变为有效提交。
		if h.exhausted || !h.plan.verified() {
			h.exhausted = h.exhausted || input.Final || h.rejections >= chainRecomputeRejects
			if h.exhausted {
				if h.stop != nil {
					h.stop()
				}
				return mcpToolError(body{"accepted": false, "feedback": "独立重算未通过加工核验，已停止本次核对。"})
			}
			h.rejections++
			feedback := "还没有通过核验，不能提交：用 run_processing_plan 修正返回的 errors、failures 与 missing，status 为 passed 后再提交。"
			return mcpToolError(body{"accepted": false, "errors": []string{feedback}, "feedback": feedback})
		}
		h.plan.settle()
		h.notes, h.done = truncateRunes(input.Notes, 600), true
		return mcpToolOK(body{"accepted": true, "conclusion": body{"submitted": true}})
	}
	return mcpToolError(body{"error": "unknown tool: " + name})
}

// independentJob 复制编排任务，只留下作者写的逻辑规则草稿。润色后的规则已经替作者选定了一种理解，读它就发现不了
// 「平均毛利率是逐行平均还是整体比率」这类歧义；断言、指标需求、设计思路与自订算子同样不提供。没有草稿时才用规则卡片。
func independentJob(job *unitAnalysisJob) *unitAnalysisJob {
	logic := job.logic
	// 草稿即使已编辑，主编排仍按上次生效的润色执行。两边必须依据同一版原文。
	if job.optimization != nil && len(job.optimization.SourceLogicRules) > 0 {
		logic = job.optimization.SourceLogicRules
	}
	opt := draftRuleOptimization(ruleDrafts{Logic: logic})
	if len(opt.LogicCards) == 0 {
		opt = newRuleConfigMCPHandler(job).ruleOptimization()
	}
	next := &unitAnalysisJob{title: job.title, inputs: job.inputs, ids: job.ids, folded: job.folded, missing: job.missing, params: job.params, meta: job.meta, optimization: &engine.RuleOptimization{}}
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
	// 规则过多时，独立会话难以在时限内完整落实，不做这项核对。
	if cards := len(next.optimization.LogicCards); cards == 0 || cards > recomputeCardsMost || encodedSize(next.optimization.LogicCards) > recomputeCardsBytes {
		return nil
	}
	started := time.Now()
	h := newChainRecomputeHandler(next)
	runCtx, cancel := context.WithCancel(ctx)
	h.stop, next.ctx = cancel, runCtx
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
		default:
			// 主结论已就绪时才向用户说明正在等待，已完成的独立任务不额外显示等待。
			_ = rulePreviewStep(ctx, "executing", "recompute", "正在等待独立重算并比对结果。")
			select {
			case err = <-done:
			case <-ctx.Done():
				return nil
			case <-time.After(chainRecomputeWait):
				err = context.DeadlineExceeded
			}
		}
		report := &chainRecomputeReport{Status: recomputeNotRun}
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.exhausted {
			report.Notes = "独立重算没有完整落实规则，未采用本次结果。"
		} else if err == nil && h.done {
			report = compareChains(main, h.plan.inner)
			report.Notes = h.notes
		}
		report.Millis = time.Since(started).Milliseconds()
		slog.InfoContext(ctx, "chain recomputed", "title", job.title, "status", report.Status, "compared", report.Compared,
			"differences", len(report.Differences), "uncompared", len(report.Uncompared), "duration_ms", report.Millis, "error", err)
		return report
	}
}

// chainTable 保存终态数据的维度、数值列和对应的聚合依据。展示文字不参与键的拼接。
type chainTable struct {
	data                     *processedDataset
	rules, dimensions, order []string
	keys                     map[string]body
	measures                 []engine.Column
	aggregates               map[string][3]string
	annotations              map[string]bool
	// rates 是比率列的写法：rateForm 的返回值，由计算式判断。
	rates map[string]string
}

// 比率的两种写法：19.15（百分数）与 0.1915（小数）表示同一个数。
const (
	ratePercent = "percent"
	rateDecimal = "decimal"
)

var (
	// timesHundred 匹配算式中的「× 100」，不含换算金额单位的 10000。
	timesHundred = regexp.MustCompile(`\*\s*100(\.0+)?([^0-9.]|$)|(^|[^0-9.])100(\.0+)?\s*\*|\b(pct|growth)\s*\(`)
	// rateName 匹配表示比率的指标名。均价、人均等也是相除得到，但乘 100 后不是同一个数，不能放行。
	rateName = regexp.MustCompile(`(率|占比|比例|比重|百分比|份额)$`)
)

// rateForm 从计算式判断比率列写成百分数还是小数；既没有乘 100 也没有相除时无法判断，返回空。
func rateForm(expr string) string {
	switch {
	case timesHundred.MatchString(expr):
		return ratePercent
	case strings.Contains(expr, "/"):
		return rateDecimal
	}
	return ""
}

// rateScale 返回把 o 的 oc 列换算成 t 的 c 列写法的倍率：两列都是比率，且依计算式一边是百分数、一边是小数。
// 其他情形返回 nil，仍按原有规则比较，不试探倍率。
func (t chainTable) rateScale(c engine.Column, o chainTable, oc engine.Column) *big.Rat {
	if !rateName.MatchString(measureName(c)) || !rateName.MatchString(measureName(oc)) {
		return nil
	}
	switch a, b := t.rates[c.Field], o.rates[oc.Field]; {
	case a == ratePercent && b == rateDecimal:
		return big.NewRat(100, 1)
	case a == rateDecimal && b == ratePercent:
		return big.NewRat(1, 100)
	}
	return nil
}

// newChainTable 按字段名排序并编码维度元组，区分空值、空串、分隔符和维度互换。无维度的总计也有独立的键。
func newChainTable(p *processedDataset) (chainTable, bool) {
	t := chainTable{data: p, keys: map[string]body{}, aggregates: map[string][3]string{}, annotations: map[string]bool{}, rates: map[string]string{}}
	for _, step := range p.Steps {
		for _, ref := range ruleRefs(step.RuleRef) {
			if ref[0] == 'L' && !slices.Contains(t.rules, ref) {
				t.rules = append(t.rules, ref)
			}
		}
		// 分组后才计算的分类标注是待核对的结果，不是另一条链必须具备的分组键。
		// 如果后面再次按标注汇总，标注已成为新的真实分组列，恢复按维度匹配。
		if step.Op == "derive" && step.Detail["cases"] != nil && len(t.aggregates) > 0 {
			if field, ok := step.Detail["field"].(string); ok && field != "" {
				t.annotations[field] = true
			}
		}
		// 取整或改名后的列仍是同一个汇总指标，沿用其聚合依据，否则改了名就无从比对。
		if step.Op == "derive" {
			expr, _ := step.Detail["expr"].(string)
			field, _ := step.Detail["field"].(string)
			if basis, ok := t.aggregates[roundedField(expr)]; ok && field != "" {
				t.aggregates[field] = basis
			}
			if field != "" {
				t.rates[field] = cmp.Or(t.rates[roundedField(expr)], rateForm(expr))
			}
		}
		if step.Op == "aggregate" {
			clear(t.annotations)
			clear(t.aggregates)
			metrics, _ := step.Detail["metrics"].([]body)
			for _, m := range metrics {
				name, _ := m["alias"].(string)
				op, _ := m["op"].(string)
				field, _ := m["field"].(string)
				denominator, _ := m["denominator"].(string)
				t.aggregates[name] = [3]string{op, field, denominator}
			}
		}
	}
	in := conclusionDatasetInput{Columns: p.Columns, Rows: p.Rows}
	for _, c := range p.Columns {
		if t.annotations[c.Field] {
			t.measures = append(t.measures, c)
			continue
		}
		if orderColumn.MatchString(c.Label) || orderColumn.MatchString(c.Field) {
			continue
		}
		if identifier(c) || codeColumn.MatchString(c.Label) || codeColumn.MatchString(c.Field) || !measureColumn(in, c) {
			t.dimensions = append(t.dimensions, c.Field)
		} else {
			t.measures = append(t.measures, c)
		}
	}
	slices.Sort(t.dimensions)
	for _, row := range p.Rows {
		parts := make([]any, len(t.dimensions))
		for i, f := range t.dimensions {
			if !isMCPNull(row[f]) {
				parts[i] = strings.TrimSpace(fmt.Sprint(row[f]))
			}
		}
		encoded, _ := json.Marshal(parts)
		key := string(encoded)
		if t.keys[key] != nil {
			return t, false
		}
		t.keys[key] = row
		t.order = append(t.order, key)
	}
	return t, len(t.keys) > 0 && !p.Partial
}

// objectLabel 为作者展示对象名称，内部键的编码与显示格式互不影响。
func (t chainTable) objectLabel(k string) string {
	var parts []string
	for _, f := range t.dimensions {
		parts = append(parts, f+"="+categoryText(t.keys[k][f]))
	}
	return cmp.Or(strings.Join(parts, "、"), "总计")
}

// sameScope 限制来源、关联来源与分组维度，防止无关数据的相同数值互相作证。
func (t chainTable) sameScope(o chainTable) bool {
	return t.data.Source == o.data.Source && t.data.Dataset == o.data.Dataset && maps.Equal(t.data.JoinedNames, o.data.JoinedNames) && slices.Equal(t.dimensions, o.dimensions)
}

// 同一范围内检查对象集合，不依赖输出行的排列。
func (t chainTable) sameKeys(o chainTable) bool {
	return len(t.keys) == len(o.keys) && !slices.ContainsFunc(t.order, func(k string) bool { return o.keys[k] == nil })
}

// onlyObjects 给出当前结果独有的对象，限制展示条数。
func (t chainTable) onlyObjects(o chainTable) string {
	var out []string
	for _, k := range t.order {
		if o.keys[k] == nil && len(out) < 6 {
			out = append(out, t.objectLabel(k))
		}
	}
	return fmt.Sprintf("%d 个，多出：%s", len(t.keys), cmp.Or(strings.Join(out, "、"), "无"))
}

// measureParts 只消去已知的展示标记和单位，保留「境内」「不含税」等口径限定。
func measureParts(c engine.Column) (name, unit string) {
	name = strings.TrimSpace(cmp.Or(c.Label, c.Field))
	name = strings.NewReplacer("（", "(", "）", ")", "％", "%").Replace(name)
	// 仅在剥离聚合、展示或单位后缀时消去相邻分隔符，原名中的其他字符保持不变。
	name = trimMeasureSuffix(name)
	for _, u := range []string{"万元", "元", "%"} {
		for _, suffix := range []string{"(" + u + ")", u} {
			if trimmed, ok := strings.CutSuffix(name, suffix); ok && trimmed != "" {
				return trimMeasureSuffix(strings.TrimRight(trimmed, " _-·")), u
			}
		}
	}
	return name, c.Unit
}

// trimMeasureSuffix 规范输出别名中的显示性后缀，不改变基础指标名或范围限定。
func trimMeasureSuffix(name string) string {
	for _, suffix := range []string{"展示", "合计", "总计"} {
		if before, ok := strings.CutSuffix(name, suffix); ok && before != "" {
			name = strings.TrimRight(before, " _-·")
		}
	}
	return name
}

// measureName 返回用于匹配的业务名称。
func measureName(c engine.Column) string { name, _ := measureParts(c); return name }

// measureScales 按明确的单位确定从右列到左列的换算方向。两边单位相同（含均未标注）时禁止试探任意倍率。
// 兼容既有省略单位的展示列，但至少一边须明确给出换算单位，且整列只能使用同一倍率。
func measureScales(c, oc engine.Column) []*big.Rat {
	_, a := measureParts(c)
	_, b := measureParts(oc)
	same := []*big.Rat{big.NewRat(1, 1)}
	if a == b {
		return same
	}
	if a != "" && b != "" {
		if a == "元" && b == "万元" {
			return []*big.Rat{big.NewRat(10000, 1)}
		}
		if b == "元" && a == "万元" {
			return []*big.Rat{big.NewRat(1, 10000)}
		}
		return nil
	}
	factor := big.NewRat(10000, 1)
	switch cmp.Or(a, b) {
	case "万元":
		factor.Inv(factor)
	case "%":
		factor.SetInt64(100)
	}
	if a == "" {
		factor.Inv(factor)
	}
	return append(same, factor)
}

// differingKey 返回首个不一致的对象。比较标志与对象键分开，总计或空字段不会被误作相等。
func (t chainTable) differingKey(c engine.Column, o chainTable, oc engine.Column) (string, bool) {
	tolerance, _ := new(big.Rat).SetString(recomputeTolerance)
	first := ""
	scales := measureScales(c, oc)
	if scale := t.rateScale(c, o, oc); scale != nil {
		scales = []*big.Rat{scale}
		// 允许的舍入差按百分数计；以小数比较时同步缩小，否则相差一个百分点也会被当成一致。
		if scale.Cmp(big.NewRat(1, 1)) < 0 {
			tolerance.Mul(tolerance, scale)
		}
	}
	for _, scale := range scales {
		bad := ""
		for _, k := range t.order {
			// 标注必须逐字相同。非数字不能因为两次数字解析都失败就被视为一致。
			left, right := t.keys[k][c.Field], o.keys[k][oc.Field]
			if t.annotations[c.Field] || o.annotations[oc.Field] {
				if t.annotations[c.Field] != o.annotations[oc.Field] || !reflect.DeepEqual(left, right) {
					bad = k
					break
				}
				continue
			}
			a, okA := parseMCPRat(t.keys[k][c.Field])
			b, okB := parseMCPRat(o.keys[k][oc.Field])
			if !okA && !okB {
				if !isMCPNull(left) || !isMCPNull(right) {
					bad = k
					break
				}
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
	return cmp.Or(first, t.order[0]), false
}

// finalChainTables 对称地排除中间步骤、被替换和不完整的结果。存在不可比较的终态时保留覆盖缺口。
func finalChainTables(h *ruleConfigMCPHandler, side string, report *chainRecomputeReport) []chainTable {
	h.mu.Lock()
	defer h.mu.Unlock()
	summaries := make([]processedDatasetSummary, len(h.processed))
	byID := map[string]*processedDataset{}
	for i, p := range h.processed {
		byID[p.ID] = p
		summaries[i] = p.summary(0)
	}
	skip := intermediateIDs(summaries)
	var out []chainTable
	for _, p := range h.processed {
		if p.SupersededBy != "" || skip[p.ID] {
			continue
		}
		t, ok := newChainTable(p)
		// 排序、选列和取前几项可独立成一步。只沿不改写数值的步骤回溯聚合依据，避免别名导致漏比。
		for previous, depth := p, 0; ok && depth < len(byID) && len(t.aggregates) == 0; depth++ {
			if slices.ContainsFunc(previous.Steps, func(step processedStepLog) bool {
				return !slices.Contains([]string{"select", "sort", "limit", "filter"}, step.Op)
			}) {
				break
			}
			previous = byID[previous.Input]
			if previous == nil || previous.Source != p.Source {
				break
			}
			upstream := *previous
			upstream.Rows = nil // 只读取步骤元数据，不再扫描上游行。
			lineage, _ := newChainTable(&upstream)
			t.aggregates = lineage.aggregates
			if len(t.rates) == 0 {
				t.rates = lineage.rates
			}
			if len(t.rules) == 0 {
				t.rules = lineage.rules
			}
		}
		if len(t.rules) == 0 {
			continue
		}
		if !ok {
			report.Uncompared = append(report.Uncompared, side+" "+p.Name)
			continue
		}
		out = append(out, t)
	}
	return out
}

// compareChains 在同一来源和维度内优先一对一匹配同名列。改名的列必须有相同的聚合算子和源字段，
// 且候选唯一。不能用另一列碰巧相等的值覆盖同名差异，也不能用同一个结果证明多个指标。
func compareChains(main, independent *ruleConfigMCPHandler) *chainRecomputeReport {
	report := &chainRecomputeReport{}
	current := finalChainTables(main, "本次编排", report)
	other := finalChainTables(independent, "独立重算", report)
	type columnRef struct {
		data  *processedDataset
		field string
	}
	used := map[columnRef]bool{}
	for _, t := range other {
		rule := "逻辑草稿 " + strings.ReplaceAll(strings.Join(t.rules, "、"), "L", "")
		scopeReported := false
		for _, c := range t.measures {
			best, count := 0, 0
			var match chainTable
			var col engine.Column
			for _, o := range current {
				if !t.sameScope(o) {
					continue
				}
				same := t.sameKeys(o)
				for _, oc := range o.measures {
					score := 0
					a, aOK := t.aggregates[c.Field]
					b, bOK := o.aggregates[oc.Field]
					if aOK && bOK && a == b && a[1] != "" && same && measureName(c) == measureName(oc) {
						score = 5
					} else if measureName(c) == measureName(oc) {
						score = 3
					} else if key, ok := t.aggregates[c.Field]; ok && key == o.aggregates[oc.Field] && same {
						// 同表已有明确同名的指标时，不得先被别名占用。
						if slices.ContainsFunc(t.measures, func(x engine.Column) bool { return measureName(x) == measureName(oc) }) {
							continue
						}
						score = 1
					} else {
						continue
					}
					if same {
						score++
					}
					if score > best {
						best, count, match, col = score, 1, o, oc
					} else if score == best {
						count++
					}
				}
			}
			ref := columnRef{match.data, col.Field}
			if count != 1 || used[ref] {
				report.Uncompared = append(report.Uncompared, rule+" "+measureName(c))
				continue
			}
			used[ref] = true
			if !t.sameKeys(match) {
				if !scopeReported {
					report.Differences = append(report.Differences, chainDifference{RuleRef: rule, Measure: "对象范围", Current: match.onlyObjects(t), Independent: t.onlyObjects(match)})
					scopeReported = true
				}
				continue
			}
			if k, equal := t.differingKey(c, match, col); equal {
				report.Compared++
			} else {
				report.Differences = append(report.Differences, chainDifference{RuleRef: rule, Measure: measureName(c), Object: t.objectLabel(k), Current: fmt.Sprint(match.keys[k][col.Field]), Independent: fmt.Sprint(t.keys[k][c.Field])})
			}
		}
	}
	for _, t := range current {
		for _, c := range t.measures {
			if !used[columnRef{t.data, c.Field}] {
				report.Uncompared = append(report.Uncompared, "本次编排 "+measureName(c))
			}
		}
	}
	report.Differences = report.Differences[:min(len(report.Differences), chainMaxDifferences)]
	switch {
	case len(report.Differences) > 0:
		report.Status = recomputeDiffer
	case report.Compared == 0:
		report.Status = recomputeNothing
	case len(report.Uncompared) > 0:
		report.Status = recomputePartial
	default:
		report.Status = recomputeAgree
	}
	return report
}
