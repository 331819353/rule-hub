package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"log/slog"
	"maps"
	"slices"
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
}

// compiledResult 保存本次请求中的证据，授权复核只需要来源指纹，不保留原始行。
type compiledResult struct {
	rows     []body
	facts    []engine.VerifiedFact
	samples  []effectSample
	stats    *engine.OperatorStats
	bindings []body
}

// blockedPlan 防止在数据缺口、版本不符、原始与下推结果不一致时输出推测结论。
func blockedPlan(msg string) error { return issue(422, "PLAN_VERIFICATION_FAILED", msg, "") }

// compareMeasures 用同一份只读输入独立计算，并按规则、粒度、数值、分支与证据笔数核对。
// 文案不同不造成误报，数值或阈值不同即使恰好没有命中也不能发布。
func compareMeasures(ms []engine.Measure, vs []engine.MeasureValue) string {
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
		keys = append(keys, jsonFingerprint([]any{m, rows}))
	}
	slices.Sort(keys)
	return jsonFingerprint(keys)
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
			}
			run, e := engine.NewOperatorRun(resolved)
			if e != nil {
				return out, blockedPlan(e.Error())
			}
			defer run.Close()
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
	var err error
	if operators {
		vs, err = runs[0].Finish(ctx, totals)
		if err == nil && in.trial {
			var other []engine.MeasureValue
			other, err = runs[1].Finish(ctx, nil)
			if err == nil && compareMeasures(measures, vs) != compareMeasures(in.independent, other) {
				return out, blockedPlan("两路对算子、输入、阈值或结果有分歧，请核对后重新编制")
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
		if jsonFingerprint(a) != jsonFingerprint(vs) || compareMeasures(measures, a) != compareMeasures(in.independent, b) {
			return out, blockedPlan("两路对口径、分组、阈值或结果有分歧，请明确规则后重编")
		}
	}
	for _, v := range vs {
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
		f := engine.VerifiedFact{ID: key, Period: v.Period, Object: name, Metric: m.Label, Definition: name + " · " + m.Label, DecisionValue: v.Value, DisplayValue: v.Value + m.Unit, Unit: m.Unit, Branch: v.Notice, Complete: true}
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
	if in.unit.reference().Kind == "scenes" {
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
	result, err := s.runCompiled(rq, in)
	if err != nil {
		return unit, nil, err
	}
	if len(result.rows) == 0 {
		return unit, nil, blockedPlan("没有可核验的指标")
	}
	report := &topicConclusionReport{Title: in.unit.Title, Method: "compiled"}
	block := topicConclusionBlock{Heading: in.unit.Title, Layout: "table", Columns: []string{"对象", "期间", "指标", "结果", "业务提示"}}
	for i, r := range result.rows {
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
	report.Sections = []topicConclusionBlock{block}
	for _, f := range result.facts {
		f.Section = unit.SectionCode
		f.ID = unit.SectionCode + "/" + f.ID
		unit.facts = append(unit.facts, f)
		report.Evidence = append(report.Evidence, topicConclusionEvidence{ID: f.ID, SectionCode: f.Section, Values: map[string]string{"指标": f.Definition, "期间": f.Period, "结果": f.DisplayValue}})
	}
	unit.Report = report
	return unit, result.samples, nil
}

// countUnit 纯单元按当前组织和字段范围读取，公开报告仅交付已确认的笔数，不泄漏明细。
func (s *Server) countUnit(rq *request, in compiledRequest, unit topicUnitConclusion) (topicUnitConclusion, []effectSample, error) {
	block := topicConclusionBlock{Heading: unit.Unit, Layout: "table", Columns: []string{"数据集", "授权记录数"}}
	report := &topicConclusionReport{Title: unit.Unit, Method: "compiled"}
	var markers []effectSample
	for i, ds := range sceneDatasets(in.cfg) {
		var sample effectSample
		var partial *partialRead
		var err error
		if in.actor != nil {
			index := slices.IndexFunc(in.selected, func(d plannedConclusionDataset) bool { return d.dataset.DatasetID == ds.DatasetID })
			if index < 0 {
				continue
			}
			d := in.selected[index]
			if d.public == nil || d.unavailable != nil {
				return unit, nil, denied()
			}
			var proof resultDatasetProof
			sample, proof, partial, err = s.publishedRawDataset(rq, in.actor, d.datasetConfig, d.binding, *d.public, d.applied)
			sample.table = d.binding.Table
			sample.access = in.actor.Data[sample.table.ID]
			sample.sourceScope = proof.scope
		} else {
			sample, partial, err = s.topicRawDataset(rq, in.topic, in.unit, in.cfg, ds, in.params, in.explicit)
		}
		if err != nil {
			return unit, nil, err
		}
		if partial != nil || sample.Truncated || sample.ScanLimited || len(sample.Rows) > 50000 {
			return unit, nil, blockedPlan("纯单元数据超过限额或读取不完整")
		}
		name := effectDatasetName(ds, sample.table.Name, i)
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
	payload.Title = html.EscapeString(payload.Title)
	for i := range payload.Sections {
		b := &payload.Sections[i]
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
