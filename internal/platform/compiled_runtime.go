package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"log/slog"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

// compiledRequest 统一试算、后台预览和对外调用的输入。对外调用须额外满足服务公开字段约束。
type compiledRequest struct {
	cfg         engine.Config
	raw         json.RawMessage
	review      *ruleReview
	p           executionPackage
	trial       bool
	independent []engine.Measure
	topic       topicConfig
	unit        section
	params      map[string]any
	explicit    map[string]bool
	actor       *caller
	selected    []plannedConclusionDataset
	// allRows 为真时明细输出保留全部行，供数据与图表接口使用；结论只需要前 engine.DetailRowLimit 行。
	allRows bool
}

// compiledResult 保存本次请求中的证据，授权复核只需要来源指纹，不保留原始行。
type compiledResult struct {
	rows []body
	// tables 是明细输出，按指标顺序交付；报告中各占一个表格章节。
	tables   []detailOutput
	facts    []engine.VerifiedFact
	samples  []effectSample
	stats    *engine.OperatorStats
	bindings []body
}

// detailOutput 是一个明细输出的交付内容：指标名称与明细表。
type detailOutput struct {
	Label string
	Table engine.DetailTable
	// Dataset 是明细来源的数据集，用于选取适用的样式渲染规则。
	Dataset string
	// units 是各列的金额等单位；scope 与 selection 说明取数条件与入选对象。撰写时须与预览看到的一致。
	units            map[string]string
	scope, selection string
}

// naturalGroupOrder 让没有指定结果顺序的分组指标按分组值的自然顺序输出：数值按大小（2 在 10 之前），其余按文本。
// 指标中含排序、排名、截取或自定义算子时，其顺序由算子链决定，保持不变。只影响展示，不改变取值、核对与证据。
func naturalGroupOrder(vs []engine.MeasureValue, measures []engine.Measure) []engine.MeasureValue {
	out := slices.Clone(vs)
	ordered := func(m engine.Measure) bool {
		return m.Rank || m.Order != "" || slices.ContainsFunc(m.Steps, func(s engine.OperatorStep) bool {
			return !slices.Contains([]string{"compute", "having", "threshold", "distinct"}, s.Op)
		})
	}
	for start := 0; start < len(out); {
		end := start + 1
		for end < len(out) && out[end].Metric == out[start].Metric {
			end++
		}
		if !ordered(measures[out[start].Metric]) {
			slices.SortStableFunc(out[start:end], func(a, b engine.MeasureValue) int {
				return cmp.Or(strings.Compare(a.Period, b.Period), slices.CompareFunc(a.Object, b.Object, compareGroupKey))
			})
		}
		start = end
	}
	return out
}

// compareGroupKey 比较两个分组值：都是数值时按大小，否则按文本。
func compareGroupKey(a, b string) int {
	x, okX := new(big.Rat).SetString(a)
	y, okY := new(big.Rat).SetString(b)
	if okX && okY {
		return x.Cmp(y)
	}
	return strings.Compare(a, b)
}

// detailCell 把明细取值转为报告中的文本，空值显示为空串。
func detailCell(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// detailTableBody 生成接口返回的明细表：列名与行文本，最多 limit 行，并带完整行数。
func detailTableBody(d detailOutput, limit int) body {
	columns := make([]string, len(d.Table.Columns))
	for i, c := range d.Table.Columns {
		columns[i] = cmp.Or(c.Name, c.ID)
	}
	rows := make([][]string, 0, min(limit, len(d.Table.Rows)))
	for _, row := range d.Table.Rows[:min(limit, len(d.Table.Rows))] {
		cells := make([]string, len(row))
		for j, v := range row {
			cells[j] = detailCell(v)
		}
		rows = append(rows, cells)
	}
	return body{"label": d.Label, "columns": columns, "rows": rows, "total": d.Table.Total}
}

// blockedPlan 防止在数据缺口、版本不符、原始与下推结果不一致时输出推测结论。
func blockedPlan(msg string) error { return issue(422, "PLAN_VERIFICATION_FAILED", msg, "") }

// compareMeasures 用同一份只读输入独立计算，并按规则、粒度、数值、分支与证据笔数核对。
// 文案不同不造成误报，数值或阈值不同即使恰好没有命中也不能发布。
func compareMeasures(ms []engine.Measure, vs []engine.MeasureValue, tables ...engine.DetailTable) string {
	var keys []string
	for i, m := range ms {
		m.Label = ""
		m.Rules = slices.Sorted(slices.Values(m.Rules))
		m.Decisions = slices.Clone(m.Decisions)
		m.Steps = slices.Clone(m.Steps)
		for j := range m.Steps {
			m.Steps[j].Notice = ""
		}
		for j := range m.Decisions {
			m.Decisions[j].Notice = ""
		}
		var rows []engine.MeasureValue
		for _, v := range vs {
			if v.Metric == i {
				v.Metric = 0
				v.Notice = ""
				rows = append(rows, v)
			}
		}
		// 明细输出按列类型与逐行取值核对；列名可以不同，取值与行序必须一致。
		var detail []any
		for _, t := range tables {
			if t.Metric == i {
				types := make([]string, len(t.Columns))
				for j, c := range t.Columns {
					types[j] = c.Type
				}
				detail = append(detail, types, t.Rows, t.Total)
			}
		}
		if m.Detail() {
			m.Left.Relation = nil
		}
		keys = append(keys, jsonFingerprint([]any{m, rows, detail}))
	}
	slices.Sort(keys)
	return jsonFingerprint(keys)
}

// countUnits 是计数类指标可互换的量词：「31 条」与「31 个」不影响数值与口径。
var countUnits = []string{"", "条", "个", "笔", "项", "次", "件", "行", "单"}

// comparableMeasures 去掉两路方案中不影响计算的写法差异，避免误报分歧：计数指标的量词，以及展示与样式规则
// 标注在哪个指标上（它们不能独立取数，是否落实由覆盖检查与结果行序核对）。计算、过滤规则与指标需求的归属、
// 筛选、公式、阈值、换算和其他单位仍逐项核对。
func comparableMeasures(ms []engine.Measure, rules []engine.RuleCoverage) []engine.Measure {
	presentation := map[string]bool{}
	for _, r := range rules {
		presentation[r.RuleID] = r.Kind == "style" || len(r.Steps) > 0 && !slices.ContainsFunc(r.Steps, func(s engine.CoverageStep) bool { return s.Category != engine.CardDisplay })
	}
	out := slices.Clone(ms)
	for i := range out {
		m := &out[i]
		m.Rules = slices.DeleteFunc(slices.Clone(m.Rules), func(id string) bool { return presentation[id] })
		if m.Formula == "value" && slices.Contains([]string{"count", "distinct"}, m.Left.Op) && slices.Contains(countUnits, m.Unit) {
			m.Unit = ""
		}
	}
	return out
}

// measureDifferences 说明两路方案在哪些指标的哪些方面不同，供编制人判断该把哪条规则写清楚；只列方面，不含数据。
func measureDifferences(a, b []engine.Measure, rules []engine.RuleCoverage) string {
	if len(a) != len(b) {
		return fmt.Sprintf("（指标数量不同：%d 项与 %d 项）", len(a), len(b))
	}
	aspects := []struct{ key, name string }{{"rules", "对应规则"}, {"left", "取数、筛选或分组"}, {"right", "另一侧取数"}, {"formula", "公式"}, {"join", "关联方式"},
		{"steps", "结果算子"}, {"decisions", "阈值"}, {"unit", "单位"}, {"precision", "小数位"}, {"scale", "换算"}, {"order", "排序"}, {"sameSnapshot", "快照要求"}}
	fields := func(m engine.Measure) map[string]json.RawMessage {
		m.Rules = slices.Sorted(slices.Values(m.Rules))
		raw, _ := json.Marshal(m)
		var out map[string]json.RawMessage
		_ = json.Unmarshal(raw, &out)
		return out
	}
	x, y := comparableMeasures(a, rules), comparableMeasures(b, rules)
	var notes []string
	for i := range x {
		left, right := fields(x[i]), fields(y[i])
		var diff []string
		for _, aspect := range aspects {
			if string(left[aspect.key]) != string(right[aspect.key]) {
				diff = append(diff, aspect.name)
			}
		}
		if len(diff) > 0 {
			notes = append(notes, "「"+x[i].Label+"」的"+strings.Join(diff, "、"))
		}
	}
	if len(notes) == 0 {
		return "（计算结果或顺序不同）"
	}
	return "（" + strings.Join(notes[:min(len(notes), 5)], "；") + "）"
}

// compiledSource 使用短事务解开已登记来源的凭据，避免将平台锁带入慢查询。
func (s *Server) compiledSource(rq *request, src sourceRegistration) (dbconnection.ResultTarget, string, error) {
	ctx := rq.r.Context()
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return dbconnection.ResultTarget{}, "", err
	}
	defer tx.Rollback(ctx)
	part := *rq
	part.tx = tx
	return s.sourceDBTarget(&part, src)
}

// runCompiled 逐块重新取本次授权。组织、参数或字段需要额外限制时只能走既有权限引擎。
func (s *Server) runCompiled(rq *request, in compiledRequest) (compiledResult, error) {
	var out compiledResult
	p, cfg, ctx := in.p, in.cfg, rq.r.Context()
	if in.review == nil || !s.validExecutionPlan(rq.tenant, cfg, in.raw, p, in.review.Rules) || !in.trial && p.Verification == "" {
		return out, blockedPlan("发布依据或来源已变化，请重新编制")
	}
	operators := p.Plan.Format == engine.OperatorFormat
	var runs []*engine.OperatorRun
	complete := false
	started := time.Now()
	if operators {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(streamContext(ctx), rq.operatorTimeout())
		defer cancel()
		work := *rq
		work.r = rq.r.WithContext(ctx)
		rq = &work
	}
	grants := rq.userDataGrants()
	selection := map[string]plannedConclusionDataset{}
	if in.actor != nil {
		grants = in.actor.Data
		for _, ds := range in.selected {
			if ds.unavailable != nil {
				return out, ds.unavailable
			}
			selection[ds.dataset.DatasetID] = ds
		}
	}
	data := map[string]engine.Result{}
	totals := map[string][]engine.Rollup{}
	// 收入块只依赖一个数据集，可以单独交付。利润、门店等关联计算不能偷读未选输入。
	_, hasRevenue := selection["revenue"]
	revenueOnly := in.actor != nil && p.Profile != "" && p.Profile != "retail" && len(selection) == 1 && hasRevenue
	needed := map[string]bool{}
	measures := p.Measures
	var bound *chainExecution
	unitParams := in.params
	if p.Profile == "" {
		if !operators && p.Plan.Compiler != "measures/v1" {
			return out, blockedPlan("计算版本不受支持")
		}
		if in.actor != nil {
			measures = nil
			for _, m := range p.Measures {
				if !slices.ContainsFunc(m.SourceInputs(), func(x engine.MeasureInput) bool { _, ok := selection[x.Dataset]; return !ok }) {
					measures = append(measures, m)
				}
			}
			if len(measures) == 0 {
				return out, blockedPlan("该指标需要其他数据集，请选择完整章节")
			}
		}
		for _, m := range measures {
			for _, x := range m.SourceInputs() {
				needed[x.InputKey()] = true
			}
		}
		if operators {
			resolved, execution, e := bindMeasures(measures, in.params)
			if e != nil {
				return out, e
			}
			bound = execution
			out.bindings = bound.report
			unitParams = rq.tenant.compiledParams(cfg, measures, in.params)
			for _, ds := range sceneDatasets(cfg) {
				if in.actor != nil {
					if _, ok := selection[ds.DatasetID]; !ok {
						continue
					}
				}
				if _, flows, e := bindMeasures(rq.tenant.assetFlows(ds.TableID), in.params); e != nil {
					return out, e
				} else {
					out.bindings = append(out.bindings, flows.report...)
				}
				report, e := rq.tenant.checkSQLParams(in.params, ds.TableID)
				if e != nil {
					return out, e
				}
				out.bindings = append(out.bindings, report...)
			}
			run, e := engine.NewOperatorRun(resolved)
			if e != nil {
				return out, blockedPlan(e.Error())
			}
			defer run.Close()
			run.AllDetailRows = in.allRows
			runs = []*engine.OperatorRun{run}
			if in.trial {
				independent, _, e := bindMeasures(in.independent, in.params)
				if e != nil {
					return out, e
				}
				other, e := engine.NewOperatorRun(independent)
				if e != nil {
					return out, blockedPlan(e.Error())
				}
				defer other.Close()
				runs = append(runs, other)
			}
			out.stats = &run.Stats
			// 即使授权或后页失败也留下中断位置，日志不包含字段、取值、令牌或连接地址。
			defer func() {
				run.Stats.Millis = time.Since(started).Milliseconds()
				slog.InfoContext(ctx, "operator execution", "request_id", rq.id, "format", p.Plan.Format, "trial", in.trial, "stats", run.Stats, "complete", complete)
				for _, node := range run.Trace {
					slog.DebugContext(ctx, "operator node", "request_id", rq.id, "node", *node)
				}
			}()
		}
	}
	// 各数据集使用独立的认证与字段条件，但物理流量和页数合并计量。
	var consumed operatorRead
	for _, ds := range sceneDatasets(cfg) {
		id := ds.DatasetID
		if revenueOnly && id != "revenue" {
			continue
		}
		var blocks []engine.QueryBlock
		for _, b := range p.Plan.QueryBlocks {
			if b.Input != nil && b.Input.Dataset == id && needed[b.Input.InputKey()] {
				blocks = append(blocks, b)
			}
		}
		if len(blocks) == 0 && p.Profile == "" {
			continue
		}
		g, ok := grants[ds.TableID]
		if !ok || g.Revoked {
			return out, denied()
		}
		part, ok := cfg.ForDataset(id)
		if !ok {
			return out, denied()
		}
		var applied map[string]any
		var public []string
		if in.actor != nil {
			sel, ok := selection[id]
			if !ok || sel.public == nil {
				return out, blockedPlan("跨数据集指标需要完整章节")
			}
			part, applied, public = sel.datasetConfig, sel.applied, sel.public.Fields
			if len(public) == 0 {
				return out, denied()
			}
		} else if in.trial {
			var err error
			part, applied, _, err = s.prepareUnitPreview(rq, cfg, part, id, unitParams)
			if err != nil {
				return out, err
			}
			part.APIParameterValues = rq.tenant.flowParams(ds.TableID, part.APIParameterValues, in.params)
			part, err = rulePreviewDefaultParameters(part, applied)
			if err != nil {
				return out, err
			}
		} else {
			part.ParameterBindings = slices.Clone(part.ParameterBindings)
			for i := range part.ParameterBindings {
				part.ParameterBindings[i].Required = false
			}
			var err error
			part, applied, err = in.topic.datasetSearchWithExplicit(part, in.unit.Code, id, in.params, in.explicit, nil, s.automaticParameters(rq, part, grants))
			if err != nil {
				return out, err
			}
		}
		b, _, _, err := s.prepareDatasetQuery(rq, part, id, grants, applied, engine.Options{PublicFieldIDs: public})
		if err != nil {
			return out, err
		}
		if b.Table.ID != ds.TableID {
			return out, denied()
		}
		sample := effectSample{table: b.Table, access: g, scope: effectCardScope(b.Table, g), sourceScope: sourceEffectScope(rq, b, g)}
		out.samples = append(out.samples, sample)
		src := rq.tenant.Sources[ds.SourceID]
		push := canPushRollup(part, b, g, src) && len(applied) == 0 && len(cfg.UnifiedParameterBindings) == 0
		if p.Profile != "" {
			if !push {
				return out, denied()
			}
			for _, f := range b.Table.Fields {
				if in.actor != nil && !slices.Contains(public, f.ID) {
					return out, denied()
				}
			}
			continue
		}
		for _, block := range blocks {
			if block.Scoped {
				push = false
			}
			for _, key := range block.Input.FieldIDs() {
				derived := block.Scoped && slices.ContainsFunc(part.DerivedFields, func(f engine.DerivedField) bool { return f.FieldID == key })
				if !derived && (!slices.Contains(g.Readable, key) || !slices.Contains(g.Usable, key)) || in.actor != nil && !slices.Contains(public, key) {
					return out, denied()
				}
			}
		}
		readStarted := time.Now()
		if operators && (in.trial || !push) {
			for _, group := range readGroups(blocks) {
				key := group[0].Input.ScanKey()
				readPart, e := bound.sourceConfig(part, key)
				if e != nil {
					return out, e
				}
				scan, e := planOperatorRead(ds, b, group)
				if e != nil {
					return out, e
				}
				scan.filters = runs[0].FilterFields(key)
				scan.rows, scan.bytes = consumed.rows, consumed.bytes
				scan.budget.Pages, scan.budget.Rows, scan.budget.Bytes = consumed.budget.Pages, consumed.budget.Rows, consumed.budget.Bytes
				e = s.readOperators(rq, readPart, id, key, grants, applied, public, scan, in.trial, runs...)
				runs[0].RecordRead(key, readStarted, time.Now())
				readStarted = time.Now()
				consumed = *scan
				out.stats.Pages = scan.budget.Pages
				out.stats.APIBytes = scan.budget.Bytes
				out.stats.PeakBufferBytes = max(out.stats.PeakBufferBytes, scan.order.PeakBufferBytes)
				out.stats.PeakTempBytes = max(out.stats.PeakTempBytes, scan.order.PeakTempBytes)
				out.stats.SourceRows = scan.rows
				out.stats.SourceBytes = scan.bytes
				if e != nil {
					return out, e
				}
			}
		} else if in.trial || !push {
			var raw effectSample
			var partial *partialRead
			if in.actor != nil {
				raw, _, partial, err = s.publishedRawDataset(rq, in.actor, part, b, *selection[id].public, applied)
			} else if in.trial {
				raw, partial, err = s.readAnalysisDataset(rq, cfg, id, in.params)
			} else {
				raw, partial, err = s.topicRawDataset(rq, in.topic, in.unit, cfg, ds, in.params, in.explicit)
			}
			if err != nil {
				return out, err
			}
			if partial != nil || raw.Truncated || raw.ScanLimited {
				return out, blockedPlan("来源不完整，不允许用样本外推")
			}
			data[id] = raw.Result
		}
		if push {
			target, password, e := s.compiledSource(rq, src)
			if e != nil {
				return out, e
			}
			values, e := target.ReadRollups(ctx, password, b.Registration.Relation, b.Table, blocks)
			if operators {
				runs[0].RecordRead(id, readStarted, time.Now())
			}
			if e != nil {
				return out, resultSourceError(ctx, e)
			}
			maps.Copy(totals, values)
		}
	}
	if p.Profile != "" {
		src, bindings, ok := pilotAccess(rq, cfg, p.Profile, grants, in.trial, revenueOnly)
		if !ok {
			return out, denied()
		}
		target, password, err := s.compiledSource(rq, src)
		if err != nil {
			return out, err
		}
		var rows []dbconnection.TrialRow
		if in.trial {
			rows, err = target.OracleTrial(ctx, password, p.Profile, p.Period, p.Scope, p.Plan.InputDigest, in.review.Rules, bindings)
		} else {
			rows, err = target.PublishedPilot(ctx, password, p.Profile, p.Period, p.Scope, p.Plan, in.review.Rules, bindings)
		}
		if err == dbconnection.ErrTrialMismatch {
			return out, blockedPlan("来源不完整、关联重复或两路结果有差异，无法确认")
		}
		if err != nil {
			return out, resultSourceError(ctx, err)
		}
		mode := "direct"
		if p.Profile != "retail" {
			mode = "template"
		}
		out.rows, err = fixedTrialReport(engine.CompiledTopicPlan{Format: "topic-plan/v1", Mode: mode, Sections: []string{p.Profile}, InputDigest: p.Plan.InputDigest}, rows, p.Period, p.Scope)
		if err != nil {
			return out, blockedPlan("证据不完整或期间不符")
		}
		for i, row := range rows {
			out.rows[i]["period"] = p.Period
			out.rows[i]["scope"] = p.Scope
			for _, f := range row.Facts {
				metric := map[string]string{"q_revenue": "收入", "q_profit": "利润"}[f.Block]
				f.Definition = row.Name + " · " + metric + f.Definition
				if f.Metric == "loss" {
					f.Definition = row.Name + " · 年内亏损情况"
					f.DecisionValue = map[string]string{"FIRST": "首次亏损", "REPEAT": "此前有亏损", "NONE": "当月未亏损"}[f.Branch]
					f.DisplayValue = f.DecisionValue
				}
				out.facts = append(out.facts, f)
			}
		}
		return out, nil
	}
	var vs []engine.MeasureValue
	var tables []engine.DetailTable
	var err error
	if operators {
		vs, err = runs[0].Finish(ctx, totals)
		tables = runs[0].Tables()
		if err == nil && in.trial {
			var other []engine.MeasureValue
			other, err = runs[1].Finish(ctx, nil)
			if err == nil && compareMeasures(comparableMeasures(measures, in.review.Rules), vs, tables...) != compareMeasures(comparableMeasures(in.independent, in.review.Rules), other, runs[1].Tables()...) {
				return out, blockedPlan("两路对算子、输入、阈值或结果有分歧" + measureDifferences(measures, in.independent, in.review.Rules) + "，请核对后重新编制")
			}
		}
	} else {
		vs, err = engine.Evaluate(measures, data, totals)
	}
	if err != nil {
		return out, blockedPlan(err.Error())
	}
	if in.trial && !operators {
		a, e := engine.ExecuteMeasures(measures, data)
		if e != nil {
			return out, blockedPlan(e.Error())
		}
		b, e := engine.ExecuteMeasures(in.independent, data)
		if e != nil {
			return out, blockedPlan(e.Error())
		}
		if jsonFingerprint(a) != jsonFingerprint(vs) || compareMeasures(comparableMeasures(measures, in.review.Rules), a) != compareMeasures(comparableMeasures(in.independent, in.review.Rules), b) {
			return out, blockedPlan("两路对口径、分组、阈值或结果有分歧，请明确规则后重编")
		}
	}
	for _, v := range naturalGroupOrder(vs, measures) {
		m := measures[v.Metric]
		name := strings.Join(v.Object, " / ")
		if name == "" {
			name = "合计"
		}
		if v.Rank > 0 {
			name = fmt.Sprintf("第 %d 名 · %s", v.Rank, name)
		}
		key := jsonFingerprint([]any{v.Metric, v.Object, v.Period})
		if v.Side != 0 {
			key = jsonFingerprint([]any{v.Metric, v.Object, v.Period, v.Side})
		}
		// 比值公式不乘 100：单位为 % 时展示换算为百分数，判定值仍保留比值，阈值比较不受影响。
		ratio := engine.RatioAsPercent(m.Formula, m.Unit)
		f := engine.VerifiedFact{ID: key, Period: v.Period, Object: name, Metric: m.Label, Definition: name + " · " + m.Label, DecisionValue: v.Value, DisplayValue: engine.FormatDisplay(v.Value, m.Unit, ratio), Unit: m.Unit, Branch: v.Notice, Complete: true, Ratio: ratio}
		if operators {
			f.DecisionValue = v.Exact
			f.Precision = &m.Precision
		}
		expect := len(m.Inputs())
		if v.Side == 1 || v.Side == 2 {
			expect = 1
		}
		for i, x := range m.Inputs() {
			if v.Side == 1 && i == 1 || v.Side == 2 && i == 0 {
				continue
			}
			rowIndex := i
			if v.Side == 2 {
				rowIndex = 0
			}
			sources := x.Sources()
			expect += len(sources) - 1
			for _, src := range sources {
				for _, block := range p.Plan.QueryBlocks {
					if block.Input != nil && block.Input.InputKey() == src.InputKey() {
						if f.Block == "" {
							f.Block = block.ID
						}
						f.Evidence = append(f.Evidence, fmt.Sprintf("%s/%s/%s/%d", src.Dataset, block.ID, key, v.Rows[rowIndex]))
						if operators && (m.Formula == "yoy" || m.Formula == "mom") {
							f.Evidence = append(f.Evidence, fmt.Sprintf("%s/%s/%s/base/%d", src.Dataset, block.ID, key, v.Rows[1]))
							expect++
						}
					}
				}
			}
		}
		if len(f.Evidence) != expect {
			return out, blockedPlan("计算缺少完整证据")
		}
		out.facts = append(out.facts, f)
		out.rows = append(out.rows, body{"name": name, "values": []string{m.Label}, "period": v.Period, "rate": f.DisplayValue, "notice": v.Notice, "tone": v.Tone})
	}
	// 明细输出：以完整行数作为可核验事实，明细表另行交付；证据指向各来源的读取块。
	for _, t := range tables {
		m := measures[t.Metric]
		count := strconv.Itoa(t.Total)
		key := jsonFingerprint([]any{t.Metric, "rows"})
		f := engine.VerifiedFact{ID: key, Object: m.Label, Metric: "rows", Definition: m.Label + " · 明细行数", DecisionValue: count, DisplayValue: count + " 条", Unit: " 条", Complete: true}
		for _, src := range m.Left.Sources() {
			for _, block := range p.Plan.QueryBlocks {
				if block.Input != nil && block.Input.InputKey() == src.InputKey() {
					f.Block = cmp.Or(f.Block, block.ID)
					f.Evidence = append(f.Evidence, fmt.Sprintf("%s/%s/%s/%d", src.Dataset, block.ID, key, t.Total))
				}
			}
		}
		if len(f.Evidence) == 0 {
			return out, blockedPlan("明细输出缺少读取证据")
		}
		out.facts = append(out.facts, f)
		out.tables = append(out.tables, detailOutput{Label: m.Label, Table: t, Dataset: m.Left.Dataset})
		out.rows = append(out.rows, body{"name": m.Label, "values": []string{"明细"}, "rate": f.DisplayValue, "detail": true})
	}
	complete = true
	return out, nil
}

// compiledUnit 只读取已发布的规则版本。重建文本和结构化证据时为每一节建立独立命名空间。
func (s *Server) compiledUnit(rq *request, v *version, in compiledRequest) (topicUnitConclusion, []effectSample, error) {
	unit := topicUnitConclusion{SectionCode: in.unit.Code, Unit: in.unit.Title, Status: unitStatusComplete}
	plan := in.topic.Compiled
	if plan == nil || !slices.Contains(plan.Sections, in.unit.Code) {
		return unit, nil, blockedPlan("章节未获批准")
	}
	if !hasRulePackage(v) {
		if plan.Bindings[in.unit.Code] == "" || plan.Bindings[in.unit.Code] != s.planDependencies(rq.tenant, in.cfg, v.Config) {
			return unit, nil, blockedPlan("纯单元绑定已变化")
		}
		return s.countUnit(rq, in, unit)
	}
	if plan.Bindings != nil && plan.Bindings[in.unit.Code] != jsonDigest(v.RulePackage) {
		return unit, nil, blockedPlan("章节执行包已变化，请重新核对")
	}
	in.raw, in.review = v.Config, v.RuleReview
	if json.Unmarshal(v.RulePackage, &in.p) != nil {
		return unit, nil, blockedPlan("该单元未发布计算包，请先编制规则")
	}
	if in.p.Chain != nil {
		return s.replayUnit(rq, v, in, unit)
	}
	result, err := s.runCompiled(rq, in)
	// 旧版计算包按指标计算，没有逐步加工的链路，步骤数留空。
	unit.run.OutputRows = len(result.rows)
	if result.stats != nil {
		unit.run.SourceRows = result.stats.SourceRows
	}
	if err != nil {
		return unit, nil, err
	}
	if len(result.rows) == 0 {
		return unit, nil, blockedPlan("没有可核验的指标")
	}
	report := &topicConclusionReport{Title: in.unit.Title, Method: "compiled"}
	block := topicConclusionBlock{Heading: in.unit.Title, Layout: "table", Columns: []string{"对象", "期间", "指标", "结果", "业务提示"}}
	for _, r := range result.rows {
		// 明细输出不进入指标表，下面按明细表单独成节。
		if detail, _ := r["detail"].(bool); detail {
			continue
		}
		i := len(block.Rows)
		period, _ := r["period"].(string)
		scope, _ := r["scope"].(string)
		notice, _ := r["notice"].(string)
		tone, _ := r["tone"].(string)
		rate := r["rate"].(string)
		if in.p.Profile != "" {
			rate = "完成率 " + rate
		}
		block.Rows = append(block.Rows, []string{r["name"].(string), strings.TrimSpace(period + " " + scope), strings.Join(r["values"].([]string), " · "), rate, notice})
		if tone != "" && notice != "" {
			report.setStyledText(fmt.Sprintf("/sections/0/rows/%d/4", i), []conclusionPart{{Text: notice, Tone: map[string]string{"positive": "met", "warning": "below", "muted": "muted"}[tone]}})
		}
	}
	effective := publishedEffectRules(in.cfg)
	unit.design = rulePreviewAnalysis(in.cfg, v.Config)
	style := publishedAmountStyle(unit.design, effective)
	// 指标表放在第一节（样式路径按第一节编排），只有明细输出时不建空的指标表。
	// 展示用的一份按规则整理写法，block 保留原值供撰写与核对。
	if len(block.Rows) > 0 {
		shown := block
		shown.Rows = style.tidyMetrics(block.Rows)
		report.Sections = []topicConclusionBlock{shown}
	}
	// 明细表按样式渲染规则逐行套用颜色、加粗与标签。
	for _, d := range result.tables {
		report.Sections = append(report.Sections, detailSection(d, renderSetsFor(effective, d.Dataset), style))
	}
	for _, f := range result.facts {
		f.Section = unit.SectionCode
		f.ID = unit.SectionCode + "/" + f.ID
		unit.facts = append(unit.facts, f)
		report.Evidence = append(report.Evidence, topicConclusionEvidence{ID: f.ID, SectionCode: f.Section, Values: map[string]string{"指标": f.Definition, "期间": f.Period, "结果": f.DisplayValue}})
	}
	unit.Report = report
	unit.material = compiledWritingJob(in.unit.Title, unit.design, effective, block, result.tables, resolveUnitParameters(in.cfg, rq.tenant.ParameterAssets, in.params, in.explicit))
	// 发布时确认过设计思路的章节，另由智能体依据这些结果撰写结论；指标表留作核对与回退。
	if slices.Contains(plan.Written, in.unit.Code) {
		unit.analysis = unit.material
	}
	return unit, result.samples, nil
}

// detailSection 把明细输出排成表格章节，单元格按样式渲染规则套用样式（并统一转义为安全行内 HTML）；
// 行数超过交付上限时在标题注明完整行数。
// 金额按 style 书写，与撰写的结论一致。
func detailSection(d detailOutput, sets []renderRuleSet, style amountStyle) topicConclusionBlock {
	t := detailTableBody(d, engine.DetailRowLimit)
	heading := d.Label
	if d.Table.Truncated() {
		heading = fmt.Sprintf("%s（共 %d 条，展示前 %d 条）", d.Label, d.Table.Total, len(d.Table.Rows))
	} else {
		heading = fmt.Sprintf("%s（%d 条）", d.Label, d.Table.Total)
	}
	columns, texts := t["columns"].([]string), t["rows"].([][]string)
	// 金额列按规则折亿、注明单位；样式条件仍按原值判断。
	for j, c := range d.Table.Columns {
		unit := d.units[c.ID]
		if moneyMagnitude(unit) == 0 {
			continue
		}
		cells := make([]string, len(texts))
		for i, row := range texts {
			cells[i] = row[j]
		}
		columns[j], cells = style.moneyCells(columns[j], unit, cells)
		for i, row := range texts {
			row[j] = cells[i]
		}
	}
	rows := renderDetailRows(d.Table.Columns, texts, d.Table.Rows, sets)
	return topicConclusionBlock{Heading: heading, Layout: "table", Columns: columns, Rows: rows, markup: markupCells}
}

// countUnit 纯单元按当前组织和字段范围读取，单元结论仅交付已确认的笔数；没有规则可加工，
// 授权范围内的数据原样作为主题综合的材料。
func (s *Server) countUnit(rq *request, in compiledRequest, unit topicUnitConclusion) (topicUnitConclusion, []effectSample, error) {
	block := topicConclusionBlock{Heading: unit.Unit, Layout: "table", Columns: []string{"数据集", "授权记录数"}}
	report := &topicConclusionReport{Title: unit.Unit, Method: "compiled"}
	unit.design = in.cfg.AnalysisMarkdown
	unit.material = &unitAnalysisJob{title: unit.Unit, params: resolveUnitParameters(in.cfg, rq.tenant.ParameterAssets, in.params, in.explicit)}
	statements := configUnitStatements(in.cfg, unit.design)
	var markers []effectSample
	for i, ds := range sceneDatasets(in.cfg) {
		sample, ok, err := s.compiledDataset(rq, in, ds)
		if err != nil {
			return unit, nil, err
		}
		if !ok {
			continue
		}
		name := effectDatasetName(ds, sample.table.Name, i)
		unit.material.add(in.unit.Code, unit.Unit, rulePreviewScope(in.cfg, ds.DatasetID), name, sample.withStatedUnits(rq.tenant, ds.DatasetID, statements))
		count := fmt.Sprint(len(sample.Rows))
		id := in.unit.Code + "/" + ds.DatasetID + "/rows"
		f := engine.VerifiedFact{ID: id, Section: in.unit.Code, Block: "count", Object: ds.DatasetID, Metric: "rows", Definition: name + "授权记录数", DecisionValue: count, DisplayValue: count + " 条", Unit: " 条", Evidence: []string{ds.DatasetID + "/" + id}, Complete: true}
		unit.facts = append(unit.facts, f)
		report.Evidence = append(report.Evidence, topicConclusionEvidence{ID: id, SectionCode: in.unit.Code, DatasetID: ds.DatasetID, Values: map[string]string{"数据集": name, "授权记录数": count}})
		block.Rows = append(block.Rows, []string{name, count})
		markers = append(markers, effectSample{table: sample.table, access: sample.access, scope: effectCardScope(sample.table, sample.access), sourceScope: sample.sourceScope})
	}
	if len(markers) == 0 {
		return unit, nil, blockedPlan("没有可用的数据集")
	}
	report.Sections = []topicConclusionBlock{block}
	unit.Report = report
	return unit, markers, nil
}

// compiledPayload 在对外 HTML 边界转义所有标题、业务标签和来源值。样式仅由受控枚举产生。
// 历史结果保存已转义的最终结构，回放不会再次渲染或请求模型。
func compiledPayload(report *topicConclusionReport) conclusionPayload {
	payload := conclusionPayloadFromReport(report)
	// 按设计思路撰写的单个章节与主题综合，标题也来自已净化的结论。
	if report.Method != "unit-analysis" && report.Method != topicAnalysisMethod {
		payload.Title = html.EscapeString(payload.Title)
	}
	for i := range payload.Sections {
		b := &payload.Sections[i]
		if b.markup == markupAll {
			continue
		}
		b.Heading = html.EscapeString(b.Heading)
		b.Items = slices.Clone(b.Items)
		b.Columns = slices.Clone(b.Columns)
		b.Rows = slices.Clone(b.Rows)
		for k, x := range b.Items {
			b.Items[k] = html.EscapeString(x)
		}
		for k, x := range b.Columns {
			b.Columns[k] = html.EscapeString(x)
		}
		if b.markup == markupCells {
			continue
		}
		for r, row := range b.Rows {
			b.Rows[r] = slices.Clone(row)
			for c, value := range row {
				text := html.EscapeString(value)
				parts := report.StyledText[fmt.Sprintf("/sections/%d/rows/%d/%d", i, r, c)]
				if len(parts) == 1 && parts[0].Text == value {
					switch parts[0].Tone {
					case "below":
						text = `<strong style="color:#B42318">` + text + "</strong>"
					case "met":
						text = `<span style="color:#067647">` + text + "</span>"
					case "muted":
						text = `<span style="color:#596579">` + text + "</span>"
					}
				}
				b.Rows[r][c] = text
			}
		}
	}
	return payload
}
