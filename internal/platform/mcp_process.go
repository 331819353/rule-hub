package platform

import (
	"cmp"
	"context"
	"encoding/json"

	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

// Limits for the process_dataset MCP tool. A unit analysis produces a handful
// of processed datasets; the caps keep one execution's memory and the
// returned previews bounded.
const (
	mcpProcessMaxSteps          = 20
	mcpProcessMaxDatasets       = 20
	mcpProcessMaxCases          = 50
	mcpProcessDefaultLimit      = 50
	mcpProcessSourceRefsPerRow  = 5
	processedSummaryRowLimit    = 100
	processedSummarySourceLimit = 20
	// 效果预览的「数据」页展示加工后的全部数据：单个结果集与一次预览合计的行数上限，
	// 防止超大结果撑大预览历史与缓存；超出时标记 Truncated，页面注明只展示部分。
	previewProcessedRowLimit      = 5000
	previewProcessedTotalRowLimit = 20000
	evidenceSourceRowLimit        = 20
)

// mcpProcessStep is one declarative processing step. Op selects which of the
// other fields apply:
//
//	filter    conditions + match ("all" | "any")
//	derive    field + expr, or field + cases/default
//	aggregate groupBy + metrics
//	sort      orderBy
//	select    fields
//	limit     count
//	join      with + on (+ fields, prefix, how): bring fields of another
//	          dataset (d1… or p1…, even the same one) into each row by key
//	window    partitionBy + orderBy + windows: row_number, rank, cumsum,
//	          lag/lead, share, partition totals (mcp_process_ops.go)
//	compare_period  period + mode (mom|yoy) + partitionBy + fields: the
//	          previous period's value and the change in percent
//	pivot     groupBy + field + one metric: field's values become columns
type mcpProcessStep struct {
	Op         string             `json:"op"`
	RuleRef    string             `json:"ruleRef,omitempty"`
	Note       string             `json:"note,omitempty"`
	Match      string             `json:"match,omitempty"`
	Conditions []mcpDatasetFilter `json:"conditions,omitempty"`
	Field      string             `json:"field,omitempty"`
	Expr       string             `json:"expr,omitempty"`
	Cases      []mcpDeriveCase    `json:"cases,omitempty"`
	Default    any                `json:"default,omitempty"`
	GroupBy    []string           `json:"groupBy,omitempty"`
	Metrics    []mcpDatasetMetric `json:"metrics,omitempty"`
	OrderBy    []mcpDatasetOrder  `json:"orderBy,omitempty"`
	Fields     []string           `json:"fields,omitempty"`
	Count      int                `json:"count,omitempty"`
	With       string             `json:"with,omitempty"`
	On         []mcpJoinKey       `json:"on,omitempty"`
	Prefix     string             `json:"prefix,omitempty"`
	How        string             `json:"how,omitempty"`
	// PartitionBy and Windows apply to window (PartitionBy also to
	// compare_period); Period and Mode to compare_period.
	PartitionBy []string        `json:"partitionBy,omitempty"`
	Windows     []mcpWindowFunc `json:"windows,omitempty"`
	Period      string          `json:"period,omitempty"`
	Mode        string          `json:"mode,omitempty"`
	// 仅为读取历史记录保留字段。执行器拒绝 sql。
	SQL    string   `json:"sql,omitempty"`
	Tables []string `json:"tables,omitempty"`
	// Operator、Version 与 Args 用于 custom：调用一个已发布的脚本算子版本。
	Operator string         `json:"operator,omitempty"`
	Version  int            `json:"version,omitempty"`
	Args     map[string]any `json:"args,omitempty"`
	// call 由服务端在执行前绑定（见 scriptSet.bind），请求中无法提供。
	call *scriptCall
}

// mcpJoinKey pairs a key field of the working rows (Left) with one of the
// joined dataset (Right; the same name when empty).
type mcpJoinKey struct {
	Left  string `json:"left"`
	Right string `json:"right,omitempty"`
}

// mcpDeriveCase is one branch of a categorizing derive step: the first case
// whose conditions match sets the value. A string value of the form "{字段}"
// copies that field instead of a literal.
type mcpDeriveCase struct {
	When  []mcpDatasetFilter `json:"when"`
	Match string             `json:"match,omitempty"`
	Value any                `json:"value"`
}

type mcpProcessDatasetArgs struct {
	Dataset string `json:"dataset"`
	Name    string `json:"name,omitempty"`
	// Replaces names an earlier processed dataset this one corrects; the
	// replaced dataset is no longer verified or treated as a rule result.
	Replaces string           `json:"replaces,omitempty"`
	Steps    []mcpProcessStep `json:"steps"`
	Limit    *int             `json:"limit,omitempty"`
	// ctx 由服务端设置，任务取消时停止等待引擎；为空时不受取消影响。
	ctx context.Context
}

// processedStepLog records what one step did, for the agent's own checks and
// for later verification: the input and output row counts let a reviewer see
// exactly where rows were dropped or merged.
type processedStepLog struct {
	Index      int    `json:"index"`
	Op         string `json:"op"`
	RuleRef    string `json:"ruleRef,omitempty"`
	Note       string `json:"note,omitempty"`
	InputRows  int    `json:"inputRows"`
	OutputRows int    `json:"outputRows"`
	Detail     body   `json:"detail,omitempty"`
}

// processedDataset is the result of one process_dataset call. Every row keeps
// its lineage: the 1-based row numbers of the original authorized dataset
// (Source) it was derived from, even when the input was another processed
// dataset.
type processedDataset struct {
	requestKey string // 仅在本次任务内识别重送，不随版本持久化。
	ID         string
	Name       string
	Input      string // dataset the steps ran on (d1 or p1)
	Source     string // original authorized dataset id (d1)
	SourceName string
	Dataset    string // source dataset scope, for evidence
	Section    string
	Unit       string
	Partial    bool
	Steps      []processedStepLog
	Columns    []engine.Column
	Rows       []body
	Lineage    [][]int
	// InputSource lists the source rows the steps started from: every row
	// of an authorized input, or the lineage union of a processed input.
	// Assertions recompute expected values over these rows.
	InputSource []int
	// BeforeLimit 是截取之前已纳入的源行：「取前几名」之后仍可据此核对有没有漏行。
	// 没有截取，或截取之后又筛选、再次截取时为空。
	BeforeLimit []int
	// BeforeGroupFilter 是按汇总结果筛选（如只保留收入超过 100 万的组合）之前已纳入的源行，没有这类筛选时为空。
	// 筛选后各对象的合计不再等于全量合计，完整性须按筛选之前核对。
	BeforeGroupFilter []int
	// LimitTie 记录截取处的并列：最后保留的一行与未保留的行排序值相同，取舍没有业务依据，须提示使用者。
	LimitTie *limitTie
	// keys 是由锁定的唯一键与各步骤推出的结果唯一键，见 dataset_keys.go。
	keys         keyTracker
	Replaces     string
	SupersededBy string
	// overall 是各数值列按同一口径重算的整体值，见 overall_values.go。
	overall map[string]*big.Rat
	// selection 说明结果只包含入选对象，见 relation_claims.go。
	selection string
	// scope 是汇总之前的取数条件，见 relation_claims.go。
	scope string
	// JoinedLineage records, per row, the rows of other source datasets that
	// join steps took fields from; JoinedNames names those datasets.
	JoinedLineage []map[string][]int
	JoinedNames   map[string]string
	// Metamorphic lists the relations the dataset violated when its steps
	// were re-run on transformed inputs (metamorphic.go).
	Metamorphic []metamorphicFinding
	// Call is the submitted process_dataset arguments, before parameter
	// substitution, so a release can replay the step on later data.
	Call json.RawMessage
}

// hasJoined reports whether any row took fields from another source.
func (p *processedDataset) hasJoined() bool {
	for _, j := range p.JoinedLineage {
		if len(j) > 0 {
			return true
		}
	}
	return false
}

// processedRow is a working row during processing: its values, the source
// row numbers it came from and, after a join, the rows of other source
// datasets it took fields from (keyed by source dataset id).
type processedRow struct {
	data   body
	src    []int
	joined map[string][]int
}

// mergeJoined unions joined lineage maps (nil when both are empty).
func mergeJoined(into map[string][]int, from map[string][]int) map[string][]int {
	if len(from) == 0 {
		return into
	}
	if into == nil {
		into = map[string][]int{}
	}
	for ds, rows := range from {
		into[ds] = uniqueSortedInts(append(into[ds], rows...))
	}
	return into
}

// mcpProcessResolver looks up another dataset for a join step.
type mcpProcessResolver func(selector string) (conclusionDatasetInput, bool)

// processedDatasetSummary is the bounded, serializable view of a processed
// dataset attached to a unit conclusion for preview and later topic use.
type processedDatasetSummary struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Input        string `json:"input"`
	Replaces     string `json:"replaces,omitempty"`
	SupersededBy string `json:"supersededBy,omitempty"`
	Source       string `json:"source"`
	SourceName   string `json:"sourceName,omitempty"`
	Partial      bool   `json:"partial,omitempty"`
	// Trust is "downgraded" when a sql step built the dataset: its rows
	// carry no row-level lineage.
	Trust     string             `json:"trust,omitempty"`
	RowCount  int                `json:"rowCount"`
	Truncated bool               `json:"truncated,omitempty"`
	Columns   []processedColumn  `json:"columns"`
	Steps     []processedStepLog `json:"steps"`
	// RowJoinedSources lists, per row, the rows of joined source datasets.
	RowJoinedSources []map[string][]int `json:"rowJoinedSources,omitempty"`
	JoinedNames      map[string]string  `json:"joinedNames,omitempty"`
	Rows             []body             `json:"rows"`
	RowSources       [][]int            `json:"rowSources,omitempty"`
	// Call replays this dataset in a release (preview only).
	Call json.RawMessage `json:"call,omitempty"`
}

type processedColumn struct {
	Unit  string `json:"unit,omitempty"`
	Field string `json:"field"`
	Label string `json:"label,omitempty"`
	Type  string `json:"type,omitempty"`
}

// asInput exposes a processed dataset to query_dataset and to evidence
// grounding under its own id (p1), carrying lineage back to the source rows.
func (p *processedDataset) asInput() conclusionDatasetInput {
	return conclusionDatasetInput{
		ID:                p.ID,
		Section:           p.Section,
		Dataset:           p.Dataset,
		Unit:              p.Unit,
		Name:              p.Name,
		Columns:           p.Columns,
		Partial:           p.Partial,
		Rows:              p.Rows,
		lineage:           p.Lineage,
		lineageSource:     p.Source,
		lineageSourceName: p.SourceName,
		joinedLineage:     p.JoinedLineage,
		joinedNames:       p.JoinedNames,
		overall:           p.overall,
		selection:         p.selection,
		scope:             p.scope,
		keys:              p.keys,
	}
}

// summary returns the bounded view of the dataset used in reports, with at
// most rowLimit rows. Row sources are kept for the first
// processedSummaryRowLimit rows only: they serve the row-by-row trace view,
// not the full data listing.
func (p *processedDataset) summary(rowLimit int) processedDatasetSummary {
	cols := make([]processedColumn, 0, len(p.Columns))
	for _, c := range p.Columns {
		cols = append(cols, processedColumn{Unit: c.Unit, Field: c.Field, Label: c.Label, Type: c.Type})
	}
	n := min(len(p.Rows), rowLimit)
	traced := min(n, processedSummaryRowLimit)
	rows := make([]body, 0, n)
	sources := make([][]int, 0, traced)
	for i := 0; i < n; i++ {
		row := body{}
		for k, v := range p.Rows[i] {
			row[k] = transportScalar(v)
		}
		rows = append(rows, row)
		if i >= traced {
			continue
		}
		src := p.Lineage[i]
		sources = append(sources, slices.Clone(src[:min(len(src), processedSummarySourceLimit)]))
	}
	var joined []map[string][]int
	if p.hasJoined() {
		joined = make([]map[string][]int, traced)
		for i := 0; i < traced; i++ {
			for ds, rows := range p.JoinedLineage[i] {
				if joined[i] == nil {
					joined[i] = map[string][]int{}
				}
				joined[i][ds] = slices.Clone(rows[:min(len(rows), processedSummarySourceLimit)])
			}
		}
	}
	return processedDatasetSummary{
		ID:           p.ID,
		Name:         p.Name,
		Input:        p.Input,
		Replaces:     p.Replaces,
		SupersededBy: p.SupersededBy,
		Source:       p.Source,
		SourceName:   p.SourceName,
		Partial:      p.Partial,
		Trust:        p.trust(),
		RowCount:     len(p.Rows),
		Truncated:    len(p.Rows) > n,
		Columns:      cols,
		Steps:        p.Steps,
		Rows:         rows,
		RowSources:   sources,

		RowJoinedSources: joined,
		JoinedNames:      p.JoinedNames,
	}
}

// executeMCPProcess runs the steps over the input dataset and returns the new
// processed dataset. Input may be an authorized dataset or an earlier
// processed dataset; lineage always points at the original source rows.
func executeMCPProcess(id string, input conclusionDatasetInput, args mcpProcessDatasetArgs) (*processedDataset, error) {
	return executeMCPProcessWith(id, input, args, nil)
}

// executeMCPProcessWith is executeMCPProcess with a resolver for the datasets
// join steps name; without one, join steps are rejected.
func executeMCPProcessWith(id string, input conclusionDatasetInput, args mcpProcessDatasetArgs, resolve mcpProcessResolver) (*processedDataset, error) {
	return executeProcessPlan(id, input, args, resolve, nil)
}

// executeProcessPlan 仅在主流程或独立重算自身的任务内复用已验证的公共前缀。
func executeProcessPlan(id string, input conclusionDatasetInput, args mcpProcessDatasetArgs, resolve mcpProcessResolver, reuse *processReuse) (*processedDataset, error) {
	if len(args.Steps) == 0 {
		return nil, fmt.Errorf("steps must contain at least one processing step")
	}
	if len(args.Steps) > mcpProcessMaxSteps {
		return nil, fmt.Errorf("steps supports at most %d entries", mcpProcessMaxSteps)
	}

	source, sourceName := input.ID, input.Name
	if input.lineageSource != "" {
		source = input.lineageSource
		sourceName = input.lineageSourceName
	}
	state := &processState{input: input.ID, source: source, names: map[string]string{}, keys: input.keys}
	state.rows = make([]processedRow, len(input.Rows))
	inputSource := make([]int, 0, len(input.Rows))
	for i, r := range input.Rows {
		var src []int
		if input.lineage != nil {
			src = input.lineage[i]
		} else {
			src = []int{i + 1}
		}
		state.rows[i] = processedRow{data: r, src: src}
		if i < len(input.joinedLineage) {
			state.rows[i].joined = input.joinedLineage[i]
		}
		inputSource = append(inputSource, src...)
	}
	for ds, name := range input.joinedNames {
		state.names[ds] = name
	}
	inputSource = uniqueSortedInts(inputSource)
	state.columns = slices.Clone(input.Columns)
	state.logs = make([]processedStepLog, 0, len(args.Steps))
	state.grouped = slices.ContainsFunc(input.lineage, func(src []int) bool { return len(src) > 1 })
	if err := state.run(args, resolve, reuse); err != nil {
		return nil, err
	}
	rows, columns, logs, keys := state.rows, state.columns, state.logs, state.keys

	name := strings.TrimSpace(args.Name)
	if name == "" {
		name = cmp.Or(input.Name, input.ID) + "（加工结果）"
	}
	out := &processedDataset{
		ID:                id,
		Name:              clipBytes(name, 200),
		Input:             input.ID,
		Source:            source,
		SourceName:        sourceName,
		Dataset:           input.Dataset,
		Section:           input.Section,
		Unit:              input.Unit,
		Partial:           input.Partial,
		Steps:             logs,
		Columns:           columns,
		Rows:              make([]body, len(rows)),
		Lineage:           make([][]int, len(rows)),
		InputSource:       inputSource,
		BeforeLimit:       state.cut.rows(),
		BeforeGroupFilter: state.beforeGroupFilter,
		LimitTie:          state.ties.found,
		keys:              keys,
		Replaces:          strings.TrimSpace(args.Replaces),
	}
	summarized := slices.ContainsFunc(input.lineage, func(src []int) bool { return len(src) > 1 })
	out.selection = selectionOf(logs, input.selection, summarized)
	out.scope = scopeOf(logs, input.scope, summarized)
	joined := false
	for i, r := range rows {
		out.Rows[i] = r.data
		out.Lineage[i] = r.src
		joined = joined || len(r.joined) > 0
	}
	if joined {
		out.JoinedLineage = make([]map[string][]int, len(rows))
		for i, r := range rows {
			out.JoinedLineage[i] = r.joined
		}
		out.JoinedNames = state.names
	}
	return out, nil
}

// processState 是一次加工执行到某一步时的状态。现有引擎逐步更新它，DataFusion 每次更新一段。
type processState struct {
	input, source string
	rows          []processedRow
	columns       []engine.Column
	logs          []processedStepLog
	cut           limitTracker
	ties          tieTracker
	keys          keyTracker
	grouped       bool
	// beforeGroupFilter 见 processedDataset.BeforeGroupFilter。
	beforeGroupFilter []int
	// names 是关联来源的名称。
	names map[string]string
}

// startLog 建立一个步骤的执行记录。
func (st *processState) startLog(i int, step mcpProcessStep, op string) processedStepLog {
	return processedStepLog{Index: i + 1, Op: op, RuleRef: strings.TrimSpace(step.RuleRef), Note: clipBytes(strings.TrimSpace(step.Note), 400), InputRows: len(st.rows)}
}

// step 用现有引擎执行第 i 个步骤。steps 为全部步骤。
func (st *processState) step(steps []mcpProcessStep, i int, resolve mcpProcessResolver, reuse *processReuse) error {
	step := steps[i]
	op := strings.ToLower(strings.TrimSpace(step.Op))
	log := st.startLog(i, step, op)
	var (
		detail body
		err    error
	)
	// A failed step returns no columns; keep the step's input columns
	// so an error can list the fields that were available.
	stepColumns := st.columns
	step.Op = op
	entering := st.rows
	rows, columns := st.rows, st.columns
	if op == "aggregate" && reuse != nil {
		slot := reuse.aggregate(st.input, steps[:i], step, len(rows))
		rows, columns, detail, err = aggregateWithSlot(rows, columns, step, reuse, slot)
	} else {
		rows, columns, detail, err = runProcessStep(rows, columns, step, resolve, st.source, st.names)
	}
	if err == nil {
		err = st.keys.apply(op, detail, resolve, stepColumns)
	}
	if err == nil {
		st.cut.observe(op, entering, detail)
		st.ties.observe(op, entering, detail, step.Count)
		st.grouped = st.grouped || op == "aggregate"
		if op == "filter" && st.grouped && st.beforeGroupFilter == nil && len(rows) < len(entering) {
			st.beforeGroupFilter = lineageUnion(entering)
		}
	}
	if err != nil {
		// A wrong field name is the commonest mistake once a result set
		// has been narrowed by select/aggregate; name what the step sees.
		if strings.Contains(err.Error(), "unknown field") {
			return &processStepError{index: i + 1, op: op, err: err, hint: fmt.Sprintf("; fields available at this step (input %s): %s", st.input, columnFieldList(stepColumns, 40))}
		}
		return &processStepError{index: i + 1, op: op, err: err}
	}
	st.rows, st.columns = rows, columns
	log.OutputRows = len(rows)
	log.Detail = detail
	st.logs = append(st.logs, log)
	return nil
}

// limitTie 是一次「取前 N」在截取处遇到的并列。
type limitTie struct {
	Count   int
	Field   string
	Dropped int
}

// tieTracker 跟踪当前行序所依据的首个排序字段，并在截取时检查并列。
type tieTracker struct {
	field string
	found *limitTie
}

// observe 在每一步执行后更新。只有明确排序后的截取才有「第 N 名」可言；会改变行序或重组行的步骤使排序失效。
func (t *tieTracker) observe(op string, entering []processedRow, detail body, count int) {
	switch op {
	case "sort":
		t.field = ""
		if order, ok := detail["orderBy"].([]body); ok && len(order) > 0 {
			t.field, _ = order[0]["field"].(string)
		}
	case "limit":
		if t.field == "" || count < 1 || count >= len(entering) {
			return
		}
		last := entering[count-1].data[t.field]
		if last == nil {
			return
		}
		dropped := 0
		for _, row := range entering[count:] {
			if row.data[t.field] == nil || compareMCPValues(last, row.data[t.field]) != 0 {
				break
			}
			dropped++
		}
		if dropped > 0 {
			t.found = &limitTie{Count: count, Field: t.field, Dropped: dropped}
			detail["tied"] = dropped
		}
	case "filter", "derive", "select", "window":
	default:
		t.field = ""
	}
}

// limitTracker 记录一条链路中唯一一次截取之前的来源行。
type limitTracker struct {
	before  []int
	seen    bool
	invalid bool
}

// limitedRowsKey 是组合算子在执行说明中临时带出内部截取情况的键，读取后即删除，不进入记录。
const limitedRowsKey = "limitTracker"

// observe 在每一步执行后更新记录。entering 是进入这一步的行；组合算子以内部的记录为准。
func (t *limitTracker) observe(op string, entering []processedRow, detail body) {
	next := limitTracker{}
	if inner, ok := detail[limitedRowsKey].(limitTracker); ok {
		delete(detail, limitedRowsKey)
		next = inner
	} else if op == "limit" {
		next.seen = true
		for _, row := range entering {
			next.before = append(next.before, row.src...)
		}
	}
	// 截取之后再筛选、截取或运行脚本，行数的减少不再只由这次截取造成，无法核对。
	if t.seen && (next.seen || op == "filter" || op == "custom" && !next.seen) {
		t.invalid = true
	}
	if next.seen {
		t.seen, t.before, t.invalid = true, next.before, t.invalid || next.invalid
	}
}

// rows 返回截取前的来源行，无法据此核对时为空。
func (t *limitTracker) rows() []int {
	if !t.seen || t.invalid {
		return nil
	}
	return uniqueSortedInts(t.before)
}

// lineageUnion 合并各行的来源行号。
func lineageUnion(rows []processedRow) []int {
	var out []int
	for _, row := range rows {
		out = append(out, row.src...)
	}
	return uniqueSortedInts(out)
}

// runProcessStep 执行一个加工步骤，返回新的行、列与说明。分析单元的加工与组合算子共用；
// resolve 为空时不能使用 join，source 与 joinedNames 只供 join 记录血缘。
func runProcessStep(rows []processedRow, columns []engine.Column, step mcpProcessStep, resolve mcpProcessResolver, source string, joinedNames map[string]string) ([]processedRow, []engine.Column, body, error) {
	var detail body
	var err error
	switch step.Op {
	case "filter":
		rows, detail, err = processFilter(rows, columns, step)
	case "derive":
		rows, columns, detail, err = processDerive(rows, columns, step)
	case "aggregate":
		rows, columns, detail, err = processAggregate(rows, columns, step)
	case "sort":
		rows, detail, err = processSort(rows, columns, step)
	case "select":
		rows, columns, detail, err = processSelect(rows, columns, step)
	case "limit":
		rows, detail, err = processLimit(rows, step)
	case "join":
		rows, columns, detail, err = processJoin(rows, columns, step, resolve, source, joinedNames)
	case "window":
		rows, columns, detail, err = processWindow(rows, columns, step)
	case "compare_period":
		rows, columns, detail, err = processComparePeriod(rows, columns, step)
	case "pivot":
		rows, columns, detail, err = processPivot(rows, columns, step)
	case "custom":
		rows, columns, detail, err = processCustom(rows, columns, step)
	case "sql":
		err = fmt.Errorf("已停用临时 SQL 加工，请使用声明式计算步骤")
	default:
		err = fmt.Errorf("unsupported op %q (allowed: filter, derive, aggregate, sort, select, limit, join, window, compare_period, pivot, custom)", step.Op)
	}
	return rows, columns, detail, err
}

// compiledCondition is one resolved filter condition: a field comparison,
// or (when expr is set) an expression that must hold.
type compiledCondition struct {
	field string
	op    string
	value any
	expr  mcpExprNode
	text  string
}

// compileConditions resolves conditions against a working dataset.
func compileConditions(columns []engine.Column, rows []processedRow, conditions []mcpDatasetFilter) ([]compiledCondition, error) {
	return compileFilterConditions(columns, sampleBodies(rows), conditions)
}

// compileFilterConditions resolves field conditions and compiles expression
// conditions against the given columns (sample rows help resolve fields that
// are not declared columns). A condition has either field + op or expr.
func compileFilterConditions(columns []engine.Column, sample []body, conditions []mcpDatasetFilter) ([]compiledCondition, error) {
	out := make([]compiledCondition, 0, len(conditions))
	for _, c := range conditions {
		if expr := strings.TrimSpace(c.Expr); expr != "" {
			if strings.TrimSpace(c.Field) != "" {
				return nil, fmt.Errorf("a condition takes either field + op or expr, not both")
			}
			node, _, err := compileMCPExpr(expr, func(name string) (string, bool) {
				return resolveDatasetColumn(columns, sample, name)
			})
			if err != nil {
				// 只回显开头，超长的条件不必整段送回模型。
				return nil, fmt.Errorf("condition expr %q: %w", truncateRunes(expr, 120), exprRewriteHint(err, true))
			}
			out = append(out, compiledCondition{expr: node, text: expr})
			continue
		}
		field, ok := resolveDatasetColumn(columns, sample, c.Field)
		if !ok {
			return nil, fmt.Errorf("unknown field %q", c.Field)
		}
		op, ok := normalizeFilterOp(c.Op)
		if !ok {
			return nil, fmt.Errorf("unsupported operator %q", c.Op)
		}
		out = append(out, compiledCondition{field: field, op: op, value: c.Value})
	}
	return out, nil
}

// matchConditions applies "all" (default) or "any" semantics.
func matchConditions(row body, conds []compiledCondition, anyMatch bool) bool {
	if len(conds) == 0 {
		return true
	}
	for _, c := range conds {
		var hit bool
		if c.expr != nil {
			hit = mcpExprHolds(c.expr.eval(row))
		} else {
			hit = matchMCPFilter(row[c.field], c.op, c.value)
		}
		if anyMatch && hit {
			return true
		}
		if !anyMatch && !hit {
			return false
		}
	}
	return !anyMatch
}

func parseMatch(match string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(match)) {
	case "", "all", "and":
		return false, nil
	case "any", "or":
		return true, nil
	}
	return false, fmt.Errorf("match must be \"all\" or \"any\"")
}

func processFilter(rows []processedRow, columns []engine.Column, step mcpProcessStep) ([]processedRow, body, error) {
	if len(step.Conditions) == 0 {
		return nil, nil, fmt.Errorf("filter requires at least one condition")
	}
	anyMatch, err := parseMatch(step.Match)
	if err != nil {
		return nil, nil, err
	}
	conds, err := compileConditions(columns, rows, step.Conditions)
	if err != nil {
		return nil, nil, err
	}
	kept := make([]processedRow, 0, len(rows))
	for _, r := range rows {
		if matchConditions(r.data, conds, anyMatch) {
			kept = append(kept, r)
		}
	}
	return kept, body{
		"match":       map[bool]string{false: "all", true: "any"}[anyMatch],
		"conditions":  describeConditions(conds),
		"droppedRows": len(rows) - len(kept),
	}, nil
}

func describeConditions(conds []compiledCondition) []body {
	out := make([]body, 0, len(conds))
	for _, c := range conds {
		if c.expr != nil {
			out = append(out, body{"expr": c.text})
			continue
		}
		entry := body{"field": c.field, "op": c.op}
		if c.value != nil {
			entry["value"] = c.value
		}
		out = append(out, entry)
	}
	return out
}

// existingFieldHint 说明新增列与已有列重名时该怎么做。只提示换名时，智能体常以同名原样重试。
const existingFieldHint = "当前数据已有该列，原样重试仍会失败。口径相同：删去这一步，后续步骤直接引用该列；口径要改：从没有该列的上游数据集重新加工，并用 replaces 取代旧结果；确实是另一个指标：换一个能说明区别的名称"

func processDerive(rows []processedRow, columns []engine.Column, step mcpProcessStep) ([]processedRow, []engine.Column, body, error) {
	field := strings.TrimSpace(step.Field)
	if field == "" {
		return nil, nil, nil, fmt.Errorf("derive requires field (the new column name)")
	}
	if strings.HasPrefix(field, "_") {
		return nil, nil, nil, fmt.Errorf("field must not start with \"_\"")
	}
	sample := sampleBodies(rows)
	// 对同一列取整不改变口径，直接更新该列：另起一个展示列再删去原列会多两步，且让两条链的同一指标换了名字。
	inPlace := false
	if existing, ok := resolveDatasetColumn(columns, sample, field); ok && roundedField(step.Expr) == existing {
		inPlace, field = true, existing
	} else if ok {
		return nil, nil, nil, fmt.Errorf("field %q already exists as %q; %s", field, existing, existingFieldHint)
	}
	hasExpr := strings.TrimSpace(step.Expr) != ""
	if hasExpr == (len(step.Cases) > 0) {
		return nil, nil, nil, fmt.Errorf("derive requires exactly one of expr or cases")
	}
	resolve := func(name string) (string, bool) { return resolveDatasetColumn(columns, sample, name) }

	out := make([]processedRow, len(rows))
	detail := body{"field": field}
	colType := "string"
	var unit string
	if hasExpr {
		node, refs, err := compileMCPExpr(step.Expr, resolve)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("expr: %w", exprRewriteHint(err, false))
		}
		unit, err = derivedUnit(node, columns, field)
		if err != nil {
			return nil, nil, nil, err
		}
		nulls := 0
		for i, r := range rows {
			data := cloneBody(r.data)
			if v, ok := node.eval(r.data); ok {
				data[field] = formatRatValue(v)
			} else {
				data[field] = nil
				nulls++
			}
			out[i] = processedRow{data: data, src: r.src, joined: r.joined}
		}
		colType = "decimal"
		detail["expr"] = step.Expr
		detail["fields"] = refs
		detail["nullRows"] = nulls
	} else {
		if len(step.Cases) > mcpProcessMaxCases {
			return nil, nil, nil, fmt.Errorf("cases supports at most %d entries", mcpProcessMaxCases)
		}
		type compiledCase struct {
			conds    []compiledCondition
			anyMatch bool
			value    any
			ref      string
		}
		cases := make([]compiledCase, 0, len(step.Cases))
		values := make([]any, 0, len(step.Cases)+1)
		for j, c := range step.Cases {
			if len(c.When) == 0 {
				return nil, nil, nil, fmt.Errorf("case %d requires when conditions", j+1)
			}
			anyMatch, err := parseMatch(c.Match)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("case %d: %w", j+1, err)
			}
			conds, err := compileConditions(columns, rows, c.When)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("case %d: %w", j+1, err)
			}
			ref, err := deriveValueRef(c.Value, resolve)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("case %d: %w", j+1, err)
			}
			cases = append(cases, compiledCase{conds: conds, anyMatch: anyMatch, value: c.Value, ref: ref})
			values = append(values, c.Value)
		}
		defaultRef, err := deriveValueRef(step.Default, resolve)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("default: %w", err)
		}
		values = append(values, step.Default)
		counts := make([]int, len(cases)+1)
		for i, r := range rows {
			data := cloneBody(r.data)
			hit := len(cases)
			for j, c := range cases {
				if matchConditions(r.data, c.conds, c.anyMatch) {
					hit = j
					break
				}
			}
			counts[hit]++
			if hit < len(cases) {
				data[field] = caseValue(r.data, cases[hit].value, cases[hit].ref)
			} else {
				data[field] = caseValue(r.data, step.Default, defaultRef)
			}
			out[i] = processedRow{data: data, src: r.src, joined: r.joined}
		}
		if allNumeric(values) {
			colType = "decimal"
		}
		caseDetail := make([]body, 0, len(cases))
		for j, c := range cases {
			caseDetail = append(caseDetail, body{"when": describeConditions(c.conds), "value": c.value, "rows": counts[j]})
		}
		detail["cases"] = caseDetail
		detail["default"] = step.Default
		detail["defaultRows"] = counts[len(cases)]
	}
	if inPlace {
		return out, columns, detail, nil
	}
	columns = append(slices.Clone(columns), engine.Column{Unit: unit, Field: field, Label: field, Type: colType})
	return out, columns, detail, nil
}

// roundedExpr 匹配只引用一列、不改变口径的表达式：原值或按小数位取整。
var roundedExpr = regexp.MustCompile(`^\s*(?:\{([^{}]+)\}|round\(\s*\{([^{}]+)\}\s*(?:,\s*\d+\s*)?\))\s*$`)

// roundedField 返回表达式取整或照搬的那一列，其他表达式返回空串。
func roundedField(expr string) string {
	m := roundedExpr.FindStringSubmatch(expr)
	if m == nil {
		return ""
	}
	return strings.TrimSpace(m[1] + m[2])
}

// deriveValueRef recognizes a "{字段}" case value and resolves it.
func deriveValueRef(v any, resolve func(string) (string, bool)) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", nil
	}
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") {
		return "", nil
	}
	name := strings.TrimSpace(s[1 : len(s)-1])
	field, ok := resolve(name)
	if !ok {
		return "", fmt.Errorf("unknown field %s", s)
	}
	return field, nil
}

func caseValue(row body, literal any, ref string) any {
	if ref != "" {
		return row[ref]
	}
	return literal
}

func allNumeric(values []any) bool {
	seen := false
	for _, v := range values {
		if v == nil {
			continue
		}
		if s, ok := v.(string); ok && strings.HasPrefix(strings.TrimSpace(s), "{") {
			return false
		}
		if _, ok := parseMCPRat(v); !ok {
			return false
		}
		seen = true
	}
	return seen
}

func processAggregate(rows []processedRow, columns []engine.Column, step mcpProcessStep) ([]processedRow, []engine.Column, body, error) {
	return aggregateWithSlot(rows, columns, step, nil, nil)
}

// aggregateWithSlot 先完整验证请求，再决定是否需要实际分组；每次独立生成本次列名和操作记录。
func aggregateWithSlot(rows []processedRow, columns []engine.Column, step mcpProcessStep, reuse *processReuse, slot *aggregateSlot) ([]processedRow, []engine.Column, body, error) {
	if len(step.GroupBy) > mcpMaxGroupByFields {
		return nil, nil, nil, fmt.Errorf("groupBy supports at most %d fields", mcpMaxGroupByFields)
	}
	if len(step.Metrics) == 0 {
		return nil, nil, nil, fmt.Errorf("aggregate requires at least one metric")
	}
	if len(step.Metrics) > mcpMaxGroupMetrics {
		return nil, nil, nil, fmt.Errorf("metrics supports at most %d aggregations", mcpMaxGroupMetrics)
	}
	sample := sampleBodies(rows)
	groupFields := make([]string, 0, len(step.GroupBy))
	for _, g := range step.GroupBy {
		field, ok := resolveDatasetColumn(columns, sample, g)
		if !ok {
			return nil, nil, nil, fmt.Errorf("unknown groupBy field %q", g)
		}
		if !slices.Contains(groupFields, field) {
			groupFields = append(groupFields, field)
		}
	}
	type metric struct {
		alias, op, field, denominator string
		scale                         *big.Rat
	}
	metrics := make([]metric, 0, len(step.Metrics))
	used := map[string]bool{}
	for _, f := range groupFields {
		used[f] = true
	}
	for _, m := range step.Metrics {
		op := strings.ToLower(strings.TrimSpace(m.Op))
		if op == "distinct" {
			op = "count_distinct"
		}
		switch op {
		case "count", "sum", "avg", "min", "max", "count_distinct", "ratio_of_sums", "median":
		default:
			return nil, nil, nil, fmt.Errorf("unsupported metric op %q (allowed: count, sum, avg, min, max, median, count_distinct, ratio_of_sums)", m.Op)
		}
		field := ""
		var denominator string
		var scale *big.Rat
		if op == "ratio_of_sums" {
			var err error
			if field, denominator, scale, err = resolveRatioOfSums(columns, sample, m); err != nil {
				return nil, nil, nil, err
			}
		} else if raw := strings.TrimSpace(m.Field); raw != "" && raw != "*" {
			f, ok := resolveDatasetColumn(columns, sample, raw)
			if !ok {
				return nil, nil, nil, fmt.Errorf("unknown metric field %q", m.Field)
			}
			field = f
		} else if op != "count" {
			return nil, nil, nil, fmt.Errorf("metric %q requires a field", op)
		}
		alias := strings.TrimSpace(m.Alias)
		if alias == "" {
			alias = op
			if field != "" {
				alias += "_" + field
			}
		}
		if used[alias] {
			return nil, nil, nil, fmt.Errorf("duplicate output column %q; give the metric a unique alias", alias)
		}
		used[alias] = true
		metrics = append(metrics, metric{alias: alias, op: op, field: field, denominator: denominator, scale: scale})
	}

	var out []processedRow
	var aliases []string
	if slot != nil {
		for _, m := range metrics {
			aliases = append(aliases, m.alias)
		}
		slot.mu.Lock()
		defer slot.mu.Unlock()
	}
	if slot != nil && slot.aliases != nil {
		out = slot.project(groupFields, aliases)
		reuse.mu.Lock()
		reuse.hits++
		reuse.mu.Unlock()
	} else {
		type bucket struct {
			keys   []any
			rows   []indexedRow
			src    []int
			joined map[string][]int
		}
		buckets := map[string]*bucket{}
		order := make([]*bucket, 0)
		for i, r := range rows {
			parts := make([]string, len(groupFields))
			keys := make([]any, len(groupFields))
			for j, f := range groupFields {
				keys[j] = r.data[f]
				parts[j] = canonicalKeyString(r.data[f])
			}
			key := strings.Join(parts, "\x00")
			b := buckets[key]
			if b == nil {
				b = &bucket{keys: keys}
				buckets[key] = b
				order = append(order, b)
			}
			b.rows = append(b.rows, indexedRow{rowNum: i + 1, data: r.data})
			b.src = append(b.src, r.src...)
			b.joined = mergeJoined(b.joined, r.joined)
		}
		// An ungrouped aggregate over zero rows still yields one total row.
		if len(groupFields) == 0 && len(order) == 0 {
			order = append(order, &bucket{})
		}

		out = make([]processedRow, 0, len(order))
		for _, b := range order {
			data := body{}
			for j, f := range groupFields {
				data[f] = b.keys[j]
			}
			for _, m := range metrics {
				if m.op == "ratio_of_sums" {
					data[m.alias] = ratioOfSums(b.rows, m.field, m.denominator, m.scale)
					continue
				}
				v, err := computeMCPMetric(b.rows, m.op, m.field)
				if err != nil {
					return nil, nil, nil, err
				}
				data[m.alias] = v
			}
			out = append(out, processedRow{data: data, src: uniqueSortedInts(b.src), joined: b.joined})
		}

		if slot != nil && len(out) <= 2048 {
			slot.rows, slot.aliases = out, aliases
		}
	}
	newCols := make([]engine.Column, 0, len(groupFields)+len(metrics))
	for _, f := range groupFields {
		col := engine.Column{Field: f, Label: f, Type: "string"}
		if i := slices.IndexFunc(columns, func(c engine.Column) bool { return c.Field == f }); i >= 0 {
			col = columns[i]
		}
		newCols = append(newCols, col)
	}
	metricDetail := make([]body, 0, len(metrics))
	for _, m := range metrics {
		colType := "decimal"
		if m.op == "count" || m.op == "count_distinct" {
			colType = "integer"
		} else if m.op == "min" || m.op == "max" {
			if i := slices.IndexFunc(columns, func(c engine.Column) bool { return c.Field == m.field }); i >= 0 {
				colType = columns[i].Type
			}
		}
		unit, unitErr := summedUnit(columns, m.op, m.field, m.alias)
		if unitErr != nil {
			return nil, nil, nil, unitErr
		}
		newCols = append(newCols, engine.Column{Unit: unit, Field: m.alias, Label: m.alias, Type: colType})
		entry := body{"alias": m.alias, "op": m.op}
		if m.field != "" {
			entry["field"] = m.field
		}
		if m.denominator != "" {
			entry["denominator"] = m.denominator
		}
		metricDetail = append(metricDetail, entry)
	}
	return out, newCols, body{"groupBy": groupFields, "metrics": metricDetail, "groups": len(out)}, nil
}

func processSort(rows []processedRow, columns []engine.Column, step mcpProcessStep) ([]processedRow, body, error) {
	if len(step.OrderBy) == 0 {
		return nil, nil, fmt.Errorf("sort requires orderBy")
	}
	sample := sampleBodies(rows)
	type spec struct {
		field string
		desc  bool
	}
	specs := make([]spec, 0, len(step.OrderBy))
	described := make([]body, 0, len(step.OrderBy))
	for _, o := range step.OrderBy {
		field, ok := resolveDatasetColumn(columns, sample, o.Field)
		if !ok {
			return nil, nil, fmt.Errorf("unknown orderBy field %q", o.Field)
		}
		dir := strings.ToLower(strings.TrimSpace(o.Direction))
		if dir != "" && dir != "asc" && dir != "desc" {
			return nil, nil, fmt.Errorf("invalid orderBy direction %q", o.Direction)
		}
		specs = append(specs, spec{field: field, desc: dir == "desc"})
		described = append(described, body{"field": field, "direction": cmp.Or(dir, "asc")})
	}
	sorted := slices.Clone(rows)
	slices.SortStableFunc(sorted, func(a, b processedRow) int {
		for _, s := range specs {
			c := compareMCPValues(a.data[s.field], b.data[s.field])
			if c != 0 {
				if s.desc {
					return -c
				}
				return c
			}
		}
		return 0
	})
	return sorted, body{"orderBy": described}, nil
}

func processSelect(rows []processedRow, columns []engine.Column, step mcpProcessStep) ([]processedRow, []engine.Column, body, error) {
	if len(step.Fields) == 0 {
		return nil, nil, nil, fmt.Errorf("select requires fields")
	}
	sample := sampleBodies(rows)
	fields := make([]string, 0, len(step.Fields))
	for _, name := range step.Fields {
		field, ok := resolveDatasetColumn(columns, sample, name)
		if !ok {
			return nil, nil, nil, fmt.Errorf("unknown field %q", name)
		}
		if !slices.Contains(fields, field) {
			fields = append(fields, field)
		}
	}
	newCols := make([]engine.Column, 0, len(fields))
	for _, f := range fields {
		col := engine.Column{Field: f, Label: f}
		if i := slices.IndexFunc(columns, func(c engine.Column) bool { return c.Field == f }); i >= 0 {
			col = columns[i]
		}
		newCols = append(newCols, col)
	}
	out := make([]processedRow, len(rows))
	for i, r := range rows {
		data := make(body, len(fields))
		for _, f := range fields {
			data[f] = r.data[f]
		}
		out[i] = processedRow{data: data, src: r.src, joined: r.joined}
	}
	return out, newCols, body{"fields": fields}, nil
}

func processLimit(rows []processedRow, step mcpProcessStep) ([]processedRow, body, error) {
	if step.Count < 1 {
		return nil, nil, fmt.Errorf("limit requires count >= 1")
	}
	n := min(step.Count, len(rows))
	return rows[:n], body{"count": step.Count}, nil
}

// sampleBodies returns up to one row for resolveDatasetColumn's fallback
// lookup of fields that are not declared columns.
func sampleBodies(rows []processedRow) []body {
	if len(rows) == 0 {
		return nil
	}
	return []body{rows[0].data}
}

func cloneBody(in body) body {
	out := make(body, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}

func uniqueSortedInts(in []int) []int {
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

// processedDatasetResponse is what process_dataset returns to the agent: the
// step log, the columns and a page of rows with each row's source refs.
func processedDatasetResponse(p *processedDataset, limit int) body {
	n := min(limit, len(p.Rows))
	rows := make([]body, 0, n)
	for i := 0; i < n; i++ {
		row := body{"_row": i + 1}
		for k, v := range p.Rows[i] {
			row[k] = transportScalar(v)
		}
		src := p.Lineage[i]
		row["_src"] = slices.Clone(src[:min(len(src), mcpProcessSourceRefsPerRow)])
		row["_srcCount"] = len(src)
		if i < len(p.JoinedLineage) && len(p.JoinedLineage[i]) > 0 {
			joined := body{}
			for ds, rows := range p.JoinedLineage[i] {
				joined[ds] = slices.Clone(rows[:min(len(rows), mcpProcessSourceRefsPerRow)])
			}
			row["_joinedSrc"] = joined
		}
		rows = append(rows, row)
	}
	cols := make([]body, 0, len(p.Columns))
	for _, c := range p.Columns {
		cols = append(cols, columnContext(c))
	}
	return body{
		"dataset":      p.ID,
		"name":         p.Name,
		"input":        p.Input,
		"source":       p.Source,
		"rowCount":     len(p.Rows),
		"returnedRows": len(rows),
		"partial":      p.Partial,
		"columns":      cols,
		"steps":        p.Steps,
		"rows":         rows,
		"replaces":     p.Replaces,
		"hint":         "加工结果集 " + p.ID + " 已保存；可用 query_dataset 以 dataset=\"" + p.ID + "\" 继续查询，或作为 process_dataset 的输入；引用证据时使用 {dataset:\"" + p.ID + "\", row:_row}。",
	}
}

// nextProcessedID returns "p1", "p2", ... for the n-th processed dataset.
func nextProcessedID(n int) string { return "p" + strconv.Itoa(n+1) }

// processJoin brings fields of another dataset into each working row by key.
// The joined dataset may be an authorized dataset (d2), a processed one (p3)
// or the input itself. Each key must resolve to one set of joined values, so a
// join never multiplies rows: repeated keys are merged when the joined fields
// are identical and rejected when they differ. how "left" (default) keeps unmatched rows with empty fields,
// "inner" drops them. Lineage: joined rows from the main source are added to
// the row's source rows; rows of another source are recorded under that
// source's id, so evidence traces both datasets.
func processJoin(rows []processedRow, columns []engine.Column, step mcpProcessStep, resolve mcpProcessResolver,
	mainSource string, names map[string]string) ([]processedRow, []engine.Column, body, error) {
	if resolve == nil {
		return nil, nil, nil, fmt.Errorf("join is not available here")
	}
	if strings.TrimSpace(step.With) == "" || len(step.On) == 0 {
		return nil, nil, nil, fmt.Errorf("join requires with (a dataset id) and on (key fields)")
	}
	inner := false
	switch strings.ToLower(strings.TrimSpace(step.How)) {
	case "", "left":
	case "inner":
		inner = true
	default:
		return nil, nil, nil, fmt.Errorf("how must be \"left\" or \"inner\"")
	}
	right, ok := resolve(step.With)
	if !ok {
		return nil, nil, nil, fmt.Errorf("unknown dataset %q", step.With)
	}
	rightSource, rightName := right.ID, right.Name
	if right.lineageSource != "" {
		rightSource, rightName = right.lineageSource, right.lineageSourceName
	}

	// Resolve the key pairs on both sides.
	sample := sampleBodies(rows)
	leftKeys := make([]string, len(step.On))
	rightKeys := make([]string, len(step.On))
	on := make([]body, len(step.On))
	for i, k := range step.On {
		l, ok := resolveDatasetColumn(columns, sample, k.Left)
		if !ok {
			return nil, nil, nil, fmt.Errorf("unknown key field %q", k.Left)
		}
		r, ok := resolveDatasetColumn(right.Columns, right.Rows, cmp.Or(strings.TrimSpace(k.Right), k.Left))
		if !ok {
			return nil, nil, nil, fmt.Errorf("unknown key field %q in %s", cmp.Or(k.Right, k.Left), right.ID)
		}
		leftKeys[i], rightKeys[i] = l, r
		on[i] = body{"left": l, "right": r}
	}
	keyOf := func(row body, fields []string) string {
		parts := make([]string, len(fields))
		for i, f := range fields {
			parts[i] = canonicalKeyString(row[f])
		}
		return strings.Join(parts, "\x00")
	}

	// Fields to bring in: the requested ones, or every non-key column.
	var fields []string
	if len(step.Fields) == 0 {
		for _, c := range right.Columns {
			if !slices.Contains(rightKeys, c.Field) {
				fields = append(fields, c.Field)
			}
		}
	} else {
		for _, f := range step.Fields {
			r, ok := resolveDatasetColumn(right.Columns, right.Rows, f)
			if !ok {
				return nil, nil, nil, fmt.Errorf("unknown field %q in %s", f, right.ID)
			}
			fields = append(fields, r)
		}
	}
	if len(fields) == 0 {
		return nil, nil, nil, fmt.Errorf("join brings no fields from %s", right.ID)
	}
	prefix := strings.TrimSpace(step.Prefix)
	outField := make(map[string]string, len(fields))
	newCols := slices.Clone(columns)
	for _, f := range fields {
		name := prefix + f
		if slices.ContainsFunc(newCols, func(c engine.Column) bool { return c.Field == name }) {
			return nil, nil, nil, fmt.Errorf("field %q already exists; set prefix (e.g. \"趋势_\") to rename joined fields", name)
		}
		outField[f] = name
		col := engine.Column{Field: name, Label: prefix + f}
		if i := slices.IndexFunc(right.Columns, func(c engine.Column) bool { return c.Field == f }); i >= 0 {
			col.Label = prefix + cmp.Or(right.Columns[i].Label, f)
			col.Type = right.Columns[i].Type
		}
		newCols = append(newCols, col)
	}

	// 同键多行时，带入的字段全部相同才合并，血缘保留每一行；取值不同则无从取舍，用到该键时报错。
	index := make(map[string][]int, len(right.Rows))
	for i, r := range right.Rows {
		k := keyOf(r, rightKeys)
		index[k] = append(index[k], i)
	}
	checked := map[string]bool{}

	out := make([]processedRow, 0, len(rows))
	matched := 0
	for _, r := range rows {
		k := keyOf(r.data, leftKeys)
		hits := index[k]
		hit := len(hits) > 0
		if len(hits) > 1 && !checked[k] {
			if err := duplicateKeyError(right, rightKeys, fields, hits); err != nil {
				return nil, nil, nil, err
			}
			checked[k] = true
		}
		if !hit && inner {
			continue
		}
		data := cloneBody(r.data)
		row := joinedRow(processedRow{data: data, src: r.src, joined: r.joined}, right, hits, rightSource, mainSource)
		if !hit {
			for _, f := range fields {
				data[outField[f]] = nil
			}
			out = append(out, row)
			continue
		}
		matched++
		for _, f := range fields {
			data[outField[f]] = right.Rows[hits[0]][f]
		}
		out = append(out, row)
	}
	if rightSource != mainSource {
		names[rightSource] = rightName
	}
	for ds, name := range right.joinedNames {
		if ds != mainSource {
			names[ds] = name
		}
	}
	return out, newCols, body{
		"with":          right.ID,
		"source":        rightSource,
		"on":            on,
		"how":           map[bool]string{false: "left", true: "inner"}[inner],
		"fields":        outField,
		"matchedRows":   matched,
		"unmatchedRows": len(rows) - matched,
	}, nil
}

// duplicateKeyError 检查关联数据中同键的各行，带入的字段取值不同时返回原因。
func duplicateKeyError(right conclusionDatasetInput, keys, fields []string, hits []int) error {
	first := right.Rows[hits[0]]
	for _, j := range hits[1:] {
		if diff := joinConflict(first, right.Rows[j], fields); len(diff) > 0 {
			return fmt.Errorf("%s「%s」中 %s 对应第 %d 行与第 %d 行，且「%s」取值不同，无法确定取哪一行。%s。请把区分字段加入关联键，或先筛选、汇总",
				right.ID, right.Name, describeKey(first, keys), hits[0]+1, j+1, columnLabels(right.Columns, diff[:min(len(diff), 6)]),
				distinguishingHint(right, keys, first, right.Rows[j]))
		}
	}
	return nil
}

// joinedRow 把关联所取各行的来源并入 row。同一来源的行并入主血缘，其他来源按数据集分开记录。
func joinedRow(row processedRow, right conclusionDatasetInput, hits []int, rightSource, mainSource string) processedRow {
	row.joined = mergeJoined(nil, row.joined)
	if len(hits) == 0 {
		return row
	}
	var rsrc []int
	for _, j := range hits {
		if right.lineage != nil {
			rsrc = append(rsrc, right.lineage[j]...)
		} else {
			rsrc = append(rsrc, j+1)
		}
	}
	rsrc = uniqueSortedInts(rsrc)
	if rightSource == mainSource {
		row.src = uniqueSortedInts(append(slices.Clone(row.src), rsrc...))
	} else {
		row.joined = mergeJoined(row.joined, map[string][]int{rightSource: rsrc})
	}
	for _, j := range hits {
		if j < len(right.joinedLineage) {
			row.joined = mergeJoined(row.joined, right.joinedLineage[j])
		}
	}
	return row
}

// describeKey renders a key for error messages, e.g. 产业=BU0102.
func describeKey(row body, fields []string) string {
	parts := make([]string, len(fields))
	for i, f := range fields {
		parts[i] = fmt.Sprintf("%s=%v", f, row[f])
	}
	return strings.Join(parts, ", ")
}

// columnFieldList lists column fields (with labels where they differ) for
// error messages, at most limit of them.
func columnFieldList(columns []engine.Column, limit int) string {
	parts := make([]string, 0, min(len(columns), limit))
	for i, c := range columns {
		if i == limit {
			parts = append(parts, fmt.Sprintf("…（共 %d 个）", len(columns)))
			break
		}
		if c.Label != "" && c.Label != c.Field {
			parts = append(parts, c.Field+"("+c.Label+")")
		} else {
			parts = append(parts, c.Field)
		}
	}
	return strings.Join(parts, ", ")
}
