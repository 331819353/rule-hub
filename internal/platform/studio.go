package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/engine"
)

// studioSpec 是一条加工链的试算定义，链上每一个来源都必须在目录中。
type studioSpec struct {
	Code        string `json:"code"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Chain       string `json:"chain"`
	Unit        string `json:"unit,omitempty"`
	Precision   int    `json:"precision"`
	Expected    string `json:"expected,omitempty"`
}
type dataFlow struct {
	studioSpec
	Revision int       `json:"revision"`
	Parents  []string  `json:"parents"`
	Owner    string    `json:"owner"`
	Updated  time.Time `json:"updated"`
	Output   string    `json:"output,omitempty"`
}
type studioRun struct {
	ID        string               `json:"id"`
	Owner     string               `json:"owner"`
	At        time.Time            `json:"at"`
	Spec      studioSpec           `json:"spec"`
	Digest    string               `json:"digest"`
	Stats     engine.OperatorStats `json:"stats"`
	Count     int                  `json:"count"`
	Error     string               `json:"error,omitempty"`
	Revision  int                  `json:"revision"`
	Mode      string               `json:"mode"`
	Published bool                 `json:"published,omitempty"`
}

// studioDictionary 以最新资产的业务编号解析输入，编译后始终改用不可变表标识。旧流程固定版本不走名称重绑定。
func (s *Server) studioDictionary(rq *request, list operatorCatalog) chainDictionary {
	d := chainDictionary{Parameters: availableParameters(rq, engine.Config{}), Datasets: map[string]string{}, DatasetNames: map[string]string{}, Fields: map[string][]chainField{}, types: map[string]map[string]string{}, Library: list.cards(false), catalog: list}
	latest := map[string]*businessAsset{}
	for _, a := range rq.tenant.Datasets {
		if other := latest[a.Code]; other == nil || other.Revision < a.Revision {
			latest[a.Code] = a
		}
	}
	g := rq.userDataGrants()
	for _, a := range latest {
		id := a.Table.ID
		if _, ok := g[id]; !ok || rq.tenant.assetBinding(a).Disabled {
			continue
		}
		d.Datasets[id] = a.Code
		d.DatasetNames[id] = a.Name
		d.addInputScope(s, rq, engine.Config{}, engine.Dataset{DatasetID: id}, rq.tenant.assetBinding(a))
		d.types[id] = map[string]string{}
		for _, f := range a.Table.Fields {
			d.Fields[id] = append(d.Fields[id], chainField{f.ID, f.Alias, f.Type})
			d.types[id][f.ID] = f.Type
		}
	}
	return d
}

// studioCompile 按授权字典编译并核对一条加工链，返回它用到的来源。
func (d chainDictionary) studioCompile(input studioSpec) (engine.Measure, []string, error) {
	m, e := d.compileChain(input.Chain, engine.Measure{Label: "试算", Rules: []string{"studio"}, Unit: input.Unit, Precision: input.Precision})
	// 加工允许只选来源或过滤明细。规则编制依旧要求一个可核验的指标。
	if e != nil {
		calls, err := d.read(input.Chain, false)
		if err != nil || len(calls) == 0 || slices.ContainsFunc(calls[1:], func(c chainCall) bool { return c.Method != "filter" && c.Method != "input" }) {
			return m, nil, e
		}
		q, err := d.bindRelation(calls)
		if err != nil {
			return m, nil, err
		}
		m.Left = engine.MeasureInput{Dataset: q.Dataset, Op: "rows", Relation: q}
		if err = validateChainDefaults(m); err != nil {
			return m, nil, err
		}
	}
	var parents []string
	for _, src := range m.SourceInputs() {
		if !slices.Contains(parents, src.Dataset) {
			parents = append(parents, src.Dataset)
		}
	}
	if len(parents) > 16 {
		return m, nil, fmt.Errorf("来源超过 16 个")
	}
	if m.Left.Op == "rows" {
		if m.Left.Relation == nil || m.Right != nil || len(m.Steps) > 0 || m.Scale != "" || m.Formula != "value" {
			return m, nil, fmt.Errorf("明细链不能直接应用数值结果步骤")
		}
		_, e = m.Left.Relation.Schema(d.types)
		return m, parents, e
	}
	e = engine.CheckMeasures([]engine.Measure{m}, []engine.RuleCoverage{{RuleID: "studio", Kind: "logic", Applied: parents}}, d.types)
	return m, parents, e
}

// processMeasure 共用引擎的精确计算和来源预算。同一输入只读取一次，左右输入分别聚合后按键对齐。
func (s *Server) processMeasure(rq *request, m engine.Measure, g map[string]grant, params map[string]any, plan *operatorRead) ([]engine.MeasureValue, *engine.OperatorRun, error) {
	ms, bound, e := bindMeasures([]engine.Measure{m}, params)
	if e != nil {
		return nil, nil, e
	}
	m = ms[0]
	run, e := engine.NewOperatorRun(ms)
	if e != nil {
		return nil, nil, e
	}
	defer run.Close()
	ctx := rq.r.Context()
	seen := map[string]bool{}
	for _, in := range m.SourceInputs() {
		id := in.Dataset
		key := in.ScanKey()
		if seen[key] {
			continue
		}
		seen[key] = true
		a := rq.tenant.Datasets[id]
		if a == nil {
			return nil, nil, missing()
		}
		start := time.Now()
		e = engine.ScanOperators(ctx, key, func(push func(engine.Result) error) error {
			// 参数仅交给数据集定义解析，不把其他上游的参数误当作当前投影的查询声明。
			plan, restore := plan.withFilters(engine.SourceFilterFields([]engine.Measure{m}, key))
			defer restore()
			return s.walkAssetResults(rq, a, g, params, bound.inputs[key], plan, func(batch engine.Result) error {
				if err := push(batch); err != nil {
					return blockedPlan(err.Error())
				}
				return nil
			})
		}, run)
		if e != nil {
			return nil, run, e
		}
		run.RecordRead(key, start, time.Now())
	}
	rows, e := run.Finish(ctx, nil)
	if e != nil {
		return nil, run, blockedPlan(e.Error())
	}
	return rows, run, nil
}

// outputAsset 根据分组键及结果口径生成输出结构，保存封装的计算定义，不缓存运行行。
func (t *tenantState) outputAsset(rq *request, m engine.Measure, spec studioSpec, parents []string) (*businessAsset, error) {
	if !codePattern.MatchString(spec.Code) || strings.TrimSpace(spec.Name) == "" || len([]rune(spec.Name)) > 40 {
		return nil, invalid("请填写有效的流程编码和名称", "/name")
	}
	a := &businessAsset{assetSpec: assetSpec{Code: spec.Code, Name: spec.Name, Kind: "processed", Description: spec.Description}, Parents: parents, Revision: 1, Created: time.Now().UTC(), Flow: &m, Owner: rq.account.user, Chain: spec.Chain}
	for _, other := range t.Datasets {
		if other.Code != a.Code {
			continue
		}
		if other.Flow == nil || !rq.owns(other.Owner) {
			return nil, invalid("输出编码已被占用", "/code")
		}
		a.Revision = max(a.Revision, other.Revision+1)
	}
	left := t.Datasets[m.Left.Dataset]
	a.Table = engine.Table{ID: "tbl_" + randomToken()[:16], SourceID: left.Table.SourceID, MetadataRevision: a.Revision, Kind: "processed", Name: a.Name}
	add := func(id, alias, kind string) {
		for slices.ContainsFunc(a.Table.Fields, func(f engine.Field) bool { return f.Alias == alias }) {
			alias += "_"
		}
		a.Table.Fields = append(a.Table.Fields, engine.Field{ID: id, Alias: alias, Type: kind, ColumnName: id})
		a.Fields = append(a.Fields, assetField{ID: id, Name: alias})
	}
	if m.Left.Op == "rows" {
		cols, e := m.Left.Relation.Schema(nil)
		if e != nil {
			return nil, e
		}
		for i, c := range cols {
			add("col"+strconv.Itoa(i+1), c.Name, c.Type)
			a.Table.Fields[i].Nullable = true
		}
	} else {
		var columns []engine.RelColumn
		if m.Left.Relation != nil {
			columns, _ = m.Left.Relation.Schema(nil)
		} else {
			for _, f := range left.Table.Fields {
				columns = append(columns, engine.RelColumn{ID: f.ID, Name: f.Alias})
			}
		}
		for i, key := range m.Left.By {
			for _, f := range columns {
				if f.ID == key {
					add("key"+strconv.Itoa(i+1), f.Name, "string")
				}
			}
		}
		if m.Left.Month != "" {
			add("period", "期间", "string")
		}
		add("value", "结果值", "decimal")
		a.Fields[len(a.Fields)-1].Unit = m.Unit
		add("rank", "排名", "integer")
		add("notice", "提示", "string")
	}
	t.Datasets[a.Table.ID] = a
	a.SourceDigest = t.assetSourceDigest(a.Table.ID)
	if a.SourceDigest == "" {
		return nil, blockedPlan("上游依赖过深或已失效")
	}
	return a, nil
}

// operatorConsumers 单次扫描已发布的加工和规则快照，按封存定义的指纹索引下游。
// 同一版本在多个指标或多个步骤出现时，只列一项引用，不返回内部执行包。
func operatorConsumers(rq *request) map[string][]string {
	used := map[string][]string{}
	add := func(ms []engine.Measure, label string) {
		for _, m := range ms {
			for _, step := range m.Steps {
				if step.Custom == nil {
					continue
				}
				key := jsonFingerprint(*step.Custom)
				if !slices.Contains(used[key], label) {
					used[key] = append(used[key], label)
				}
			}
		}
	}
	for _, a := range rq.tenant.Datasets {
		if a.Flow != nil && rq.owns(a.Owner) {
			add([]engine.Measure{*a.Flow}, a.Name+" · "+a.Code+" v"+strconv.Itoa(a.Revision))
		}
	}
	for code, obj := range rq.tenant.Resources["scenes"] {
		if obj.DeletedAt != nil || !rq.owns(obj.OwnerID) {
			continue
		}
		for number, v := range obj.Versions {
			if v == nil {
				continue
			}
			if v = v.withChain(obj.chainFor(v)); len(v.RulePackage) == 0 {
				continue
			}
			var p struct {
				Measures []engine.Measure
				Chain    *previewChain `json:"chain"`
			}
			if json.Unmarshal(v.RulePackage, &p) == nil {
				if p.Chain != nil {
					// 脚本算子直接封存在链路中，按一个虚拟步骤登记引用。
					for i := range p.Chain.Operators {
						add([]engine.Measure{{Steps: []engine.OperatorStep{{Op: "custom", Custom: &p.Chain.Operators[i]}}}}, "分析单元 "+nameOf(obj.Config)+" · "+code+" v"+strconv.Itoa(number))
					}
				}
				add(p.Measures, "分析单元 "+nameOf(obj.Config)+" · "+code+" v"+strconv.Itoa(number))
			}
		}
	}
	return used
}

// studioIndex 只列出当前操作者可用的版本、草稿和运行，停用记录可供核对但不会进入可选清单。
func (s *Server) studioIndex(rq *request, d chainDictionary) (any, int, error) {
	versions := []body{}
	consumers := operatorConsumers(rq)
	if e := rq.composedIn(consumers); e != nil {
		return nil, 0, e
	}
	rows, e := rq.tx.Query(rq.r.Context(), "SELECT definition,published_at,retired_at FROM rulehub_operator_versions WHERE tenant_id=$1 AND owner_id=$2 ORDER BY published_at DESC", rq.tenant.ID, rq.account.user)
	if e != nil {
		return nil, 0, e
	}
	defer rows.Close()
	for rows.Next() {
		var def engine.CustomOperator
		var retired *time.Time
		var at time.Time
		if e := rows.Scan(&def, &at, &retired); e != nil {
			return nil, 0, e
		}
		// 旧的数值组合算子已全部停用且不再提供编辑，只供历史规则执行，不列出。
		if def.Script == "" && len(def.Flow) == 0 {
			continue
		}
		refs := consumers[jsonFingerprint(def)]
		slices.Sort(refs)
		versions = append(versions, body{"definition": def, "published": at, "retired": retired, "references": refs})
	}
	if e = rows.Err(); e != nil {
		return nil, 0, e
	}
	flows := []*dataFlow{}
	for _, v := range rq.tenant.Workflows {
		if rq.owns(v.Owner) {
			flows = append(flows, v)
		}
	}
	slices.SortFunc(flows, func(a, b *dataFlow) int { return b.Updated.Compare(a.Updated) })
	runs := []studioRun{}
	for _, v := range rq.tenant.StudioRuns {
		if rq.owns(v.Owner) {
			runs = append(runs, v)
		}
	}
	names := map[string]string{}
	// 输入预览仅接收所选修订实际声明的参数，不能混入下游步骤的参数。
	datasetParameters := map[string]map[string]previewParameter{}
	for id, a := range rq.tenant.Datasets {
		if _, ok := d.Datasets[id]; ok {
			names[id] = fmt.Sprintf("%s · v%d", a.Name, a.Revision)
			if params := rq.tenant.previewParameters([]string{id}); len(params) > 0 {
				datasetParameters[id] = params
			}
		}
	}
	return body{"names": names, "operators": documentOperators(d.Library), "operatorCategories": operatorCategories, "versions": versions, "flows": flows, "runs": runs, "datasets": d.Datasets, "fields": d.Fields, "apiInputs": d.APIInputs, "parameters": d.Parameters, "datasetParameters": datasetParameters}, 200, nil
}

type studioInput struct {
	Job            string         `json:"job"`
	Spec           studioSpec     `json:"spec"`
	Proof          string         `json:"proof"`
	Revision       int            `json:"revision"`
	Params         map[string]any `json:"params"`
	Ref            operatorRef    `json:"ref"`
	Mode           string         `json:"mode"`
	RefreshParents bool           `json:"refreshParents"`
}

// studioRequest 为编排、调试和发布提供相同的受控执行入口。测试凭证绑定账号、全部定义、参数及授权。
func (s *Server) studioRequest(rq *request, parts []string) (any, int, error) {
	if len(parts) == 2 && strings.HasPrefix(parts[1], "script") {
		return s.scriptRequest(rq, parts[1])
	}
	t := rq.tenant
	list, e := rq.operatorCatalog()
	if e != nil {
		return nil, 0, e
	}
	d := s.studioDictionary(rq, list)
	if len(parts) == 1 && rq.r.Method == http.MethodGet {
		return s.studioIndex(rq, d)
	}
	// GET studio/operators?category=&q= 按类别与关键词检索可用算子（含已发布的自订算子），
	// 供 Agent 按用途查找算子，避免每次都读取完整清单。
	if len(parts) == 2 && parts[1] == "operators" && rq.r.Method == http.MethodGet {
		q := rq.r.URL.Query()
		return body{"categories": operatorCategories, "operators": searchOperators(d.Library, q.Get("category"), q.Get("q"))}, 200, nil
	}
	if len(parts) != 2 || rq.r.Method != http.MethodPost {
		return nil, 0, missing()
	}
	var input studioInput
	if e = rq.decode(&input); e != nil {
		return nil, 0, e
	}
	action, spec := parts[1], input.Spec
	if action == "status" || action == "cancel" {
		return s.studioTaskStatus(rq, d, input.Job, action == "cancel")
	}
	if e = s.ensureStudioLimit(spec); e != nil {
		return nil, 0, e
	}
	if !slices.Contains([]string{"step", "debug", "test", "replay"}, input.Mode) {
		input.Mode = "test"
	}
	key := rq.account.user + "/" + spec.Code
	old := t.Workflows[key]
	if action == "retire" {
		if e = rq.retireOperator(input.Ref); e != nil {
			return nil, 0, e
		}
		rq.audit("operator.retire", input.Ref.Code)
		return body{"retired": true}, 200, nil
	}
	// 流程草稿载入后若上游已更新，须明确选择是否切到新修订。旧发布输出始终使用冻结的父标识。
	if old != nil && input.Revision == old.Revision && !input.RefreshParents && action != "remove" {
		for _, id := range old.Parents {
			if _, ok := d.Datasets[id]; !ok {
				return nil, 0, issue(409, "VERSION_CONFLICT", "上游修订已变更或不可用，请核对后切换最新修订", "/parents")
			}
		}
	}
	if action == "remove" {
		if old == nil || old.Revision != input.Revision {
			return nil, 0, issue(409, "VERSION_CONFLICT", "请刷新后再操作", "")
		}
		delete(t.Workflows, key)
		rq.audit("flow.deleteDraft", spec.Code)
		return body{"deleted": true}, 200, nil
	}
	if !slices.Contains([]string{"save", "test", "publish", "check", "start"}, action) {
		return nil, 0, missing()
	}
	m, parents, e := d.studioCompile(spec)
	if e != nil {
		return nil, 0, invalid(e.Error(), "/chain")
	}
	if err := t.verifyAssetParams(parents, input.Params, m); err != nil {
		return nil, 0, err
	}
	all := append([]engine.Measure{m}, t.assetFlows(parents...)...)
	if action == "check" {
		x := &chainExecution{}
		if len(input.Params) > 0 {
			_, x, e = bindMeasures(all, input.Params)
			if e != nil {
				return nil, 0, e
			}
		}
		return body{"chain": d.expression(m), "parents": parents, "bindings": x.report, "previewParameters": t.previewParameters(parents, m)}, 200, nil
	}
	if action != "save" {
		if _, _, e = bindMeasures(all, input.Params); e != nil {
			return nil, 0, e
		}
		if _, e = t.checkSQLParams(input.Params, parents...); e != nil {
			return nil, 0, e
		}
	}
	g := rq.userDataGrants()
	signature, e := studioDigest(rq, input, m, parents, g)
	if e != nil {
		return nil, 0, e
	}
	if action == "start" {
		return s.startStudioTask(rq, input, signature)
	}
	if action == "test" {
		ctx, cancel := context.WithTimeout(streamContext(rq.r.Context()), apiResultTimeout)
		defer cancel()
		part := *rq
		part.r = rq.r.WithContext(ctx)
		reply := s.trialResult(&part, d, input, m, g, signature)
		rq.saveTrial(reply["run"].(studioRun))
		return reply, 200, nil
	}
	if !codePattern.MatchString(spec.Code) || strings.TrimSpace(spec.Name) == "" || len([]rune(spec.Name)) > 60 {
		return nil, 0, invalid("请填写名称和有效编码", "/code")
	}
	if old == nil && input.Revision != 0 || old != nil && input.Revision != old.Revision {
		return nil, 0, issue(409, "VERSION_CONFLICT", "草稿已更新，请先打开最新版本", "/revision")
	}
	if t.Workflows == nil {
		t.Workflows = map[string]*dataFlow{}
	}
	item := &dataFlow{studioSpec: spec, Parents: parents, Owner: rq.account.user, Updated: time.Now().UTC(), Revision: input.Revision + 1}
	if old != nil {
		item.Output = old.Output
	}
	if action == "publish" {
		n := slices.IndexFunc(t.StudioRuns, func(v studioRun) bool {
			return v.ID == input.Proof && v.Digest == signature && v.Owner == rq.account.user && !v.Published && v.Error == "" && time.Since(v.At) < 30*time.Minute
		})
		if n < 0 || t.StudioRuns[n].Mode == "step" {
			return nil, 0, blockedPlan("请先使用当前配置完成试算并核对结果")
		}
		t.StudioRuns[n].Published = true
		a, err := t.outputAsset(rq, m, spec, parents)
		if err != nil {
			return nil, 0, err
		}
		item.Output = a.Table.ID
		rq.audit("flow.publish", spec.Code)
	} else {
		rq.audit("flow.save", spec.Code)
	}
	t.Workflows[key] = item
	return item, 200, nil
}

// ensureStudioLimit 避免将无界的说明和预期文本放入运行记录。
func (s *Server) ensureStudioLimit(spec studioSpec) error {
	if len(spec.Chain) > 16384 || len(spec.Unit) > 120 || len(spec.Name) > 240 || len(spec.Code) > 64 || len(spec.Description) > 3000 || len(spec.Expected) > 160 {
		return invalid("名称、说明或预期值超过允许长度", "/spec")
	}
	return nil
}

// studioDigest 将试算绑定至参与运算的授权、已解析定义和用户。完成时重新计算以拦截运行期间的变更。
func studioDigest(rq *request, input studioInput, m engine.Measure, parents []string, g map[string]grant) (string, error) {
	t, spec := rq.tenant, input.Spec
	// 凭证只绑定本链实际依赖的授权。无关数据集有增删时，不影响当前试算。
	access := map[string]grant{}
	for _, id := range parents {
		access[id] = g[id]
		roots, err := t.assetRoots(id)
		if err != nil {
			return "", err
		}
		for _, pid := range roots {
			access[pid] = g[pid]
		}
	}
	return jsonFingerprint([]any{spec, m, input.Params, access, rq.account.user}), nil
}

// saveTrial 只保存执行统计和验证凭证，结果样本仅提供给发起人。
func (rq *request) saveTrial(record studioRun) {
	t := rq.tenant
	t.StudioRuns = append([]studioRun{record}, t.StudioRuns[:min(199, len(t.StudioRuns))]...)
	rq.audit("flow.test", record.Spec.Code)
}

// trialResult 同步与后台任务执行同一完整链。任何失败都不得交付已读批次。
func (s *Server) trialResult(rq *request, d chainDictionary, input studioInput, m engine.Measure, g map[string]grant, signature string) body {
	spec := input.Spec
	start := time.Now()
	read := &operatorRead{}
	if rq.task != nil {
		// 只显示组织授权后的行数，不公开上游未授权记录的数量。
		read.budget.OnPage = func(pages, _, size int) { rq.task.observe(pages, read.rows, size) }
	}
	var rows []engine.MeasureValue
	var run *engine.OperatorRun
	var err error
	var grid *relationOutput
	if m.Left.Op == "rows" {
		grid, run, err = s.processTable(rq, m, g, input.Params, read)
	} else {
		rows, run, err = s.processMeasure(rq, m, g, input.Params, read)
	}
	record := studioRun{ID: randomToken()[:24], Owner: rq.account.user, At: start.UTC(), Spec: spec, Revision: input.Revision, Mode: input.Mode, Digest: signature, Count: len(rows)}
	if grid != nil {
		record.Count = grid.Count
	}
	var trace map[string]*engine.OperatorTrace
	if run != nil {
		record.Stats = run.Stats
		trace = run.Trace
	}
	record.Stats.SourceRows = read.rows
	record.Stats.SourceBytes = read.bytes
	record.Stats.Pages = read.budget.Pages
	record.Stats.APIBytes = read.budget.Bytes
	record.Stats.PeakBufferBytes = max(record.Stats.PeakBufferBytes, read.order.PeakBufferBytes)
	record.Stats.PeakTempBytes = max(record.Stats.PeakTempBytes, read.order.PeakTempBytes)
	record.Stats.Millis = time.Since(start).Milliseconds()
	if rq.task != nil {
		record.At = time.Now().UTC()
	}
	if err != nil {
		record.Error = asProblem(err).Message
		rows = nil
	} else if record.Count == 0 {
		record.Error = "没有可核验的输出，请检查条件"
	} else if spec.Expected != "" {
		var first string
		if grid != nil {
			first = fmt.Sprint(grid.Rows[0][0])
		} else {
			first = rows[0].Value
		}
		if first != spec.Expected {
			record.Error = "首项实际值与预期不一致"
		}
	}
	// 核验采用完整结果，浏览器只接收有限预览。
	rows = rows[:min(100, len(rows))]
	reply := body{"run": record, "rows": rows, "trace": trace, "chain": d.expression(m)}
	if x, e := newChainExecution(append([]engine.Measure{m}, rq.tenant.assetFlows(measureDatasets(m)...)...), input.Params); e == nil {
		reply["bindings"] = x.report
	}
	if grid != nil && err == nil {
		grid.Rows = grid.Rows[:min(100, len(grid.Rows))]
		reply["table"] = grid
	}
	return reply
}
