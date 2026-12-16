package platform

import (
	"encoding/json"

	"fmt"
	"net/http"
	"slices"
	"strings"

	"time"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

// executionPackage 只保存已核准的技术定义，不保存试算行、口令和运行时授权。
type executionPackage struct {
	Plan                   engine.CompiledRulePlan
	Profile, Period, Scope string
	Measures               []engine.Measure
	Summary                string
	Usage                  []modelUsage
	Seals                  []string
	Verification           string
	Changes                []string `json:"changes,omitempty"`
}

// compilationCandidate 将业务确认和验证结果绑定到同一操作人、修订和授权范围。B 路只用于发布前。
type compilationCandidate struct {
	Package        executionPackage
	Review, Grants string
	Independent    []engine.Measure
	// 仅候选保留上一个摘要。编辑和撤销时，撤销离开分支的试算凭证，已发布版本不受影响。
	Parent       string `json:"parent,omitempty"`
	VerifiedFrom string `json:"verifiedFrom,omitempty"`
}

// planDependencies 将版本输入和实际登记表、参数一起散列。运行期不接受隐式跟随新表定义。
func (s *Server) planDependencies(t *tenantState, cfg engine.Config, raw json.RawMessage) string {
	inputs := body{"config": jsonDigest(raw), "protocol": "measures/v1"}
	if err := s.addDatasetDependencies(inputs, t, cfg, "param/"); err != nil {
		return ""
	}
	return jsonFingerprint(inputs)
}

// addDatasetDependencies 让规则审阅与执行计划核对相同的表、实际取数端点以及参数资产。
// 保留两种既有摘要的参数前缀，未使用接口的版本无需因这次调整重新发布。
func (s *Server) addDatasetDependencies(inputs body, t *tenantState, cfg engine.Config, paramPrefix string) error {
	addParameter := func(id string) error {
		asset, ok := t.ParameterAssets[id]
		if !ok {
			return badConfig("/config/unifiedParameterBindings", "引用的参数已不可用")
		}
		asset.References = nil
		inputs[paramPrefix+id] = asset
		return nil
	}
	for _, ds := range sceneDatasets(cfg) {
		b, ok := s.resolveTable(t, ds.TableID)
		if !ok || b.Disabled {
			return badConfig("/config/datasets", "数据表或数据源已不可用，请重新核对")
		}
		inputs["table/"+ds.TableID] = b.Table
		if b.Asset != nil {
			inputs["asset/"+ds.TableID] = b.Asset
		}
		if b.Registration != nil {
			inputs["relation/"+ds.TableID] = b.Registration.Relation
			if b.Registration.API != nil {
				inputs["api/"+ds.TableID] = b.Registration.API
			}
		}
		sourceID := b.Table.SourceID
		if paramPrefix == "param/" {
			sourceID = ds.SourceID
		}
		inputs["source/"+sourceID] = t.Sources[sourceID]
		for _, id := range ds.APIParameterIDs() {
			if err := addParameter(id); err != nil {
				return err
			}
		}
	}
	for _, binding := range cfg.UnifiedParameterBindings {
		if err := addParameter(binding.ParameterID); err != nil {
			return err
		}
	}
	return nil
}

// modelDictionary 仅暴露可读取且可使用的逻辑字典，不传连接名、物理列、明细或试跑结果。
func (s *Server) modelDictionary(rq *request, cfg engine.Config, review *ruleReview, list operatorCatalog) (chainDictionary, error) {
	dict := chainDictionary{Parameters: availableParameters(rq, cfg), Datasets: review.Datasets, Fields: map[string][]chainField{}, Months: map[string][]string{}, Library: list.cards(false), catalog: list, types: map[string]map[string]string{}}
	grants := rq.userDataGrants()
	for _, ds := range sceneDatasets(cfg) {
		b, ok := s.resolveTable(rq.tenant, ds.TableID)
		g := grants[ds.TableID]
		if !ok || b.Disabled || g.Revoked {
			return chainDictionary{}, denied()
		}
		dict.types[ds.DatasetID] = map[string]string{}
		dict.addInputScope(s, rq, cfg, ds, b)
		if b.Registration != nil && b.Registration.API != nil && len(monthPaths(ds)) > 0 {
			dict.Months[ds.DatasetID] = monthPaths(ds)
		}
		part, _ := cfg.ForDataset(ds.DatasetID)
		for _, f := range b.Table.Fields {
			if !slices.Contains(g.Readable, f.ID) || !slices.Contains(g.Usable, f.ID) {
				continue
			}
			if len(part.Columns) > 0 && !slices.ContainsFunc(part.Columns, func(c engine.ConfigColumn) bool { return c.Visible && c.FieldID == f.ID }) {
				continue
			}
			dict.types[ds.DatasetID][f.ID] = f.Type
			dict.Fields[ds.DatasetID] = append(dict.Fields[ds.DatasetID], chainField{f.ID, f.Alias, f.Type})
		}
		// 派生字段仍由权限引擎计算，不能进入物理列下推语句。
		for _, f := range part.DerivedFields {
			if len(part.Columns) > 0 && !slices.ContainsFunc(part.Columns, func(c engine.ConfigColumn) bool { return c.Visible && c.FieldID == f.FieldID }) {
				continue
			}
			dict.types[ds.DatasetID][f.FieldID] = f.Type
			dict.Fields[ds.DatasetID] = append(dict.Fields[ds.DatasetID], chainField{f.FieldID, f.Alias, f.Type})
		}
		if len(dict.Fields[ds.DatasetID]) == 0 {
			return chainDictionary{}, denied()
		}
	}
	return dict, nil
}

// designInput 为两个角色生成同一份授权清单。固定模板的专用验算题不改变。
func (d chainDictionary) designInput(rq *request, cfg engine.Config, review *ruleReview) (string, error) {
	// 固定模板已绑定字典。只传规则、逻辑数据集和选中的层级，避免把所有历史列误当成额外汇总要求。
	if review.Pilot != "" {
		raw, err := json.Marshal(body{"rules": review.Rules, "datasets": review.Datasets, "scope": map[string]string{"retail": "选定月份及单一大区下各家门店", "domestic": "选定月份及单一父级下的产业明细，不含父级汇总行", "overseas": "选定月份及单一海外父级下的产业明细，不含父级汇总行"}[review.Pilot]})
		return string(raw), err
	}
	raw, err := json.Marshal(body{"rules": review.Rules, "datasets": review.Datasets, "fields": d.Fields, "apiMonthInputs": d.Months, "operators": d.Library, "description": cfg.RuleDescription, "parameters": d.Parameters, "apiInputs": d.APIInputs, "design": cfg.AnalysisMarkdown})
	return string(raw), err
}

// canPushRollup 只对无组织、参数、派生列及过滤条件的登记表下推。其余路径复用授权引擎。
func canPushRollup(cfg engine.Config, b registeredTable, g grant, src sourceRegistration) bool {
	return b.Asset == nil && b.Registration != nil && b.Registration.API == nil && len(b.Registration.Organizations) == 0 && b.Table.OrganizationFieldID == "" && len(g.Organizations) == 0 &&
		cfg.DataScope.FixedFilter == nil && len(cfg.Parameters()) == 0 && len(cfg.UnifiedParameterBindings) == 0 && len(cfg.DerivedFields) == 0 && len(cfg.LogicRules) == 0 && len(cfg.StyleRules) == 0 &&
		src.Connection != nil && dbconnection.SharedBusinessTarget(*src.Connection)
}

// buildBlocks 将相同的聚合输入合并。每个块准确记录来源规则与数据集对应关系，避免重复读表。
func (s *Server) buildBlocks(rq *request, cfg engine.Config, ms []engine.Measure) ([]engine.QueryBlock, error) {
	var blocks []engine.QueryBlock
	seen := map[string]int{}
	for _, m := range ms {
		for _, in := range m.SourceInputs() {
			key := in.InputKey()
			i, exists := seen[key]
			if !exists {
				part, ok := cfg.ForDataset(in.Dataset)
				if !ok {
					return nil, denied()
				}
				table := part.DataScope.TableID
				b, ok := s.resolveTable(rq.tenant, table)
				if !ok || b.Disabled {
					return nil, denied()
				}
				src := rq.tenant.Sources[b.Table.SourceID]
				i = len(blocks)
				seen[key] = i
				block := engine.QueryBlock{ID: fmt.Sprintf("q%d", i+1), Input: &in, RuleInputs: map[string][]string{}, DatasetIDs: []string{in.Dataset}, Grain: slices.Clone(in.By), Scoped: true}
				if in.Month != "" {
					block.Grain = append(block.Grain, in.Month)
				}
				if len(block.Grain) == 0 {
					block.Grain = []string{"all"}
				}
				// 原生日期包含日粒度，不能直接按整列分组。可空计数与空输入也交给 Go 区分。
				detail := slices.ContainsFunc(in.Where, func(w engine.Predicate) bool { return w.Param != nil }) || in.Op == "rows" || in.Derive != nil || in.SplitMonthInput != "" || slices.ContainsFunc(b.Table.Fields, func(f engine.Field) bool {
					return f.ID == in.Month && f.Type != "string" || f.ID == in.Field && (in.Op == "count" || in.Op == "distinct") && f.Nullable
				})
				if !detail && len(cfg.UnifiedParameterBindings) == 0 && canPushRollup(part, b, rq.userDataGrants()[table], src) {
					query, args, err := dbconnection.CompileAggregation(src.Connection.ConnectorType, b.Registration.Relation, b.Table, in)
					if err != nil {
						return nil, err
					}
					block.SQL = query
					block.Scoped = false
					for j := range args {
						block.Parameters = append(block.Parameters, fmt.Sprintf("v%d", j+1))
					}
				}
				blocks = append(blocks, block)
			}
			for _, id := range m.Rules {
				blocks[i].RuleInputs[id] = []string{in.Dataset}
			}
		}
	}
	// 同一数据集有多个不同聚合时只读一次授权明细，同时分发给各个算子。
	counts := map[string]int{}
	for _, block := range blocks {
		counts[block.Input.Dataset]++
	}
	for i := range blocks {
		if counts[blocks[i].Input.Dataset] > 1 {
			blocks[i].SQL = ""
			blocks[i].Scoped = true
			blocks[i].Parameters = nil
		}
	}
	return blocks, nil
}

// saveCandidate 限时保存服务端方案。只清理过期候选，不清理历史版本。
func (s *Server) saveCandidate(rq *request, code string, c compilationCandidate, replaced string, registryWrite bool) (string, error) {
	ctx := rq.r.Context()
	key := jsonFingerprint(c)
	exec := s.store.db.Exec
	if registryWrite {
		exec = rq.tx.Exec
	}
	_, err := exec(ctx, `WITH expired AS (DELETE FROM rulehub_compilation_candidates
 WHERE (tenant_id,actor,code,digest)<>($1,$2,$3,$4) AND (expires_at<now() OR
 (tenant_id=$1 AND actor=$2 AND code=$3 AND payload->>'verifiedFrom'=NULLIF($6::text,''))))
 INSERT INTO rulehub_compilation_candidates(tenant_id,actor,code,digest,payload,expires_at)
 VALUES($1,$2,$3,$4,$5,now()+interval '30 minutes')
 ON CONFLICT(tenant_id,actor,code,digest) DO UPDATE SET expires_at=excluded.expires_at`, rq.tenant.ID, rq.account.user, code, key, c, replaced)
	return key, err
}

// ruleGrantScope 仅绑定分析单元选用的修订及其全部祖先。其他人增删无关定义时，当前候选仍可核验。
// 任何依赖的字段、组织权限、连接或状态变化都会改变摘要，撤销之后不能使用旧凭证。
func (s *Server) ruleGrantScope(rq *request, cfg engine.Config) string {
	grants := rq.userDataGrants()
	ids := map[string]bool{}
	for _, ds := range sceneDatasets(cfg) {
		rq.tenant.markAssetLineage(ids, ds.TableID)
	}
	selected := make(map[string]grant, len(ids))
	for id := range ids {
		g, ok := grants[id]
		if !ok {
			g = grant{Revoked: true}
		}
		selected[id] = g
	}
	return s.dataGrantScope(rq.tenant, selected)
}

// loadCandidate 重算摘要，拒绝过期、跨人、旧修订、旧授权和跳过试跑的候选。
func (s *Server) loadCandidate(rq *request, code, key string, review *ruleReview, cfg engine.Config, verified bool) (compilationCandidate, error) {
	var c compilationCandidate
	err := rq.tx.QueryRow(rq.r.Context(), "SELECT payload FROM rulehub_compilation_candidates WHERE tenant_id=$1 AND actor=$2 AND code=$3 AND digest=$4 AND expires_at>now()", rq.tenant.ID, rq.account.user, code, key).Scan(&c)
	if err != nil || key == "" || jsonFingerprint(c) != key || c.Review != review.Digest || c.Grants != s.ruleGrantScope(rq, cfg) || (c.Package.Verification != "") != verified {
		return c, issue(409, "COMPILATION_STALE", "审核候选已过期、权限有变化或尚未完成验证，请重新编制", "/verifiedDigest")
	}
	return c, nil
}

// compileRequest 先对同一份草稿生成两份独立方案。业务确认后再查询真实授权数据，按键逐项核对。
func (s *Server) compileRequest(rq *request, code, action string) (any, int, error) {
	var input struct {
		DraftRevision                                    int
		RuleReviewDigest, CandidateDigest, Period, Scope string
		Config                                           json.RawMessage
		Params                                           map[string]any
		Edit                                             *operatorEdit
		Undo                                             bool
		VerifiedDigest                                   string
		Retire                                           *operatorRef
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	if (action == "rule-adjust") != (input.Edit != nil || input.Undo) || input.Undo && input.Edit != nil {
		return nil, 0, invalid("请通过调整计算方案提交一个明确的修改", "/edit")
	}
	if (action == "rule-retire") != (input.Retire != nil) || (action == "rule-register") != (input.VerifiedDigest != "") {
		return nil, 0, invalid("自定义算子操作参数不完整", "/verifiedDigest")
	}
	obj := rq.tenant.Resources[ruleConfigurations][code]
	if obj == nil || obj.DeletedAt != nil || obj.Disabled || rq.objectAccess(obj) != "edit" || ruleConfigurationAccess(rq, code) != "edit" || !s.editableConfig(rq, ruleConfigurations, obj.Config) {
		return nil, 0, denied()
	}
	if err := checkRevision(obj, input.DraftRevision); err != nil {
		return nil, 0, err
	}
	raw := obj.Config
	rev := obj.DraftRevision
	var err error
	if len(input.Config) > 0 {
		raw, err = s.prepareRuleConfiguration(rq, code, input.Config)
		if err != nil {
			return nil, 0, err
		}
		rev++
	}
	raw, err = ruleReleaseConfig(rq.tenant, dropStaleRuleOptimization(ruleConfigurations, raw))
	if err != nil {
		return nil, 0, err
	}
	if !s.editableConfig(rq, ruleConfigurations, raw) {
		return nil, 0, denied()
	}
	if err = s.validate(rq, ruleConfigurations, raw); err != nil {
		return nil, 0, err
	}
	if err = requireEnabledRule(raw); err != nil {
		return nil, 0, err
	}
	if err = requireNoRuleConflicts(raw); err != nil {
		return nil, 0, err
	}
	review, err := s.prepareRuleReview(rq, obj, raw, rev)
	if err != nil {
		return nil, 0, err
	}
	if err = confirmRuleReview(review, input.RuleReviewDigest); err != nil {
		return nil, 0, err
	}
	cfg, err := engine.DecodeConfig(raw)
	if err != nil {
		return nil, 0, err
	}
	ctx := rq.r.Context()
	rq.w.Header().Set("Cache-Control", "no-store")
	// 独立下架只需要本人目录和当前可编辑的规则范围，无需为此重新调用编制模型。
	if action == "rule-retire" && input.CandidateDigest == "" {
		if err = rq.retireOperator(*input.Retire); err != nil {
			return nil, 0, err
		}
		return body{"retired": true}, 200, rq.tx.Commit(ctx)
	}
	_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(150 * time.Second))
	c := compilationCandidate{Review: review.Digest, Grants: s.ruleGrantScope(rq, cfg)}
	replaced := ""
	registryWrite := action == "rule-register" || action == "rule-retire"
	if action == "rule-verify" || action == "rule-adjust" || registryWrite {
		c, err = s.loadCandidate(rq, code, input.CandidateDigest, review, cfg, false)
		if err != nil {
			return nil, 0, err
		}
		if action == "rule-adjust" {
			replaced = input.CandidateDigest
			if input.Undo {
				c, err = s.loadCandidate(rq, code, c.Parent, review, cfg, false)
				if err != nil {
					return nil, 0, err
				}
			}
		}
	}
	if registryWrite {
		if c.Package.Plan.Format != engine.OperatorFormat || !s.validExecutionPlan(rq.tenant, cfg, raw, c.Package, review.Rules) {
			return nil, 0, blockedPlan("待登记候选无效")
		}
		if action == "rule-register" {
			err = s.registerOperator(rq, code, &c, review, cfg, raw, input.CandidateDigest, input.VerifiedDigest)
		} else {
			err = rq.retireOperator(*input.Retire)
		}
		if err != nil {
			return nil, 0, err
		}
		replaced = input.CandidateDigest
	}
	var catalog operatorCatalog
	if review.Pilot == "" && action != "rule-verify" {
		if catalog, err = rq.operatorCatalog(); err != nil {
			return nil, 0, err
		}
	}
	if !registryWrite {
		// 编制和手动调整在释放事务后执行。预先获取允许的路径，避免继续用已提交的事务读取凭据。
		if review.Pilot == "" {
			for _, ds := range sceneDatasets(cfg) {
				if b, ok := s.resolveTable(rq.tenant, ds.TableID); ok && b.Registration != nil && b.Registration.API != nil {
					rq.queryInputScope(s, b.Table.SourceID)
				}
			}
		}
		if err = rq.tx.Commit(ctx); err != nil {
			return nil, 0, err
		}
	}
	p := &c.Package
	var rows []body
	var stats *engine.OperatorStats
	var bindings []body
	if action == "rule-adjust" {
		if p.Plan.Format != engine.OperatorFormat || !s.validExecutionPlan(rq.tenant, cfg, raw, *p, review.Rules) {
			return nil, 0, blockedPlan("只有当前的通用算子方案可调整")
		}
		if !input.Undo {
			if input.Edit.Chain != "" || input.Edit.Link != "" {
				err = s.resolveChainEdit(rq, cfg, review, &c, input.Edit, catalog)
			} else {
				err = s.resolveOperatorEdit(rq, &c, input.Edit, catalog)
			}
			if err != nil {
				return nil, 0, err
			}
			if err = applyOperatorEdit(&c, *input.Edit); err != nil {
				return nil, 0, err
			}
			c.Parent = input.CandidateDigest
			if err = s.freezeOperators(rq, cfg, raw, review, &c); err != nil {
				return nil, 0, err
			}
		}
	} else if action == "rule-compile" {
		p.Profile = review.Pilot
		p.Plan = engine.CompiledRulePlan{Format: "rule-plan/v1", Compiler: "measures/v1", InputDigest: s.planDependencies(rq.tenant, cfg, raw)}
		if p.Profile != "" {
			if !slices.Contains([]string{"2026-10", "2026-11"}, input.Period) || p.Profile == "retail" && !slices.Contains([]string{"华东", "华南", "华北"}, input.Scope) || p.Profile == "domestic" && input.Scope != "BU01" || p.Profile == "overseas" && !slices.Contains([]string{"OVS0102", "OVS0103", "OVS0105", "OVS0107"}, input.Scope) {
				return nil, 0, invalid("请核对试点期间和范围", "/scope")
			}
			p.Period, p.Scope, p.Plan.Compiler = input.Period, input.Scope, "oracle-pilot/v1"
			p.Plan.QueryBlocks, err = dbconnection.CompileOraclePilot(p.Profile, p.Period)
			if err != nil {
				return nil, 0, err
			}
		}
		dict, err := s.modelDictionary(rq, cfg, review, catalog)
		if err != nil {
			return nil, 0, err
		}
		prompt, err := dict.designInput(rq, cfg, review)
		if err != nil {
			return nil, 0, err
		}
		seals, err := designIndependently(ctx, s.meteredChat(rq, review.Digest), p.Profile, prompt, true)
		if err != nil {
			return nil, 0, issue(422, "DESIGN_REVIEW_FAILED", err.Error(), "")
		}
		var resolved [2][]engine.Measure
		for i, seal := range seals {
			p.Usage = append(p.Usage, seal.Usage)
			p.Seals = append(p.Seals, jsonFingerprint(seal.Proposal))
			if p.Profile == "" {
				// 两路各自解析原始调用，校验时只从当前用户的清单绑定已发布的确切版本。
				if resolved[i], err = dict.compileProposals(seal.Proposal.Measures); err != nil {
					return nil, 0, badConfig("/rules", err.Error())
				}
			}
		}
		p.Summary = seals[0].Proposal.Summary
		if p.Profile == "" {
			p.Measures = resolved[0]
			// 保留两路独立编制。已采纳的链与手工修订都重新解析，并以独立方案核对正式试算结果。
			if opt := cfg.RuleOptimization; review.Source == "optimized" && opt != nil && len(opt.OperatorChains) > 0 {
				p.Measures, err = dict.verifiedChains(opt.OperatorChains, review.Rules)
				if err != nil {
					return nil, 0, badConfig("/ruleOptimization/operatorChains", err.Error())
				}
				p.Changes = append(p.Changes, "采用已核对的润色指标链，试算时与独立编制结果比对")
			}
			c.Independent = resolved[1]
			err = s.freezeOperators(rq, cfg, raw, review, &c)
			if err != nil {
				return nil, 0, err
			}
		}
		if err = p.Plan.CheckCoverage(review.Rules); err != nil {
			return nil, 0, badConfig("/rules", err.Error())
		}
	} else if action == "rule-verify" {
		allowed := trialParameters(rq, cfg, p.Measures...)
		for key := range input.Params {
			if _, ok := allowed[key]; !ok {
				return nil, 0, invalid("试算参数未在分析单元中声明", "/params")
			}
		}
		result, e := s.runCompiled(rq, compiledRequest{cfg: cfg, raw: raw, review: review, p: *p, trial: true, independent: c.Independent, params: input.Params})
		if e != nil {
			return nil, 0, e
		}
		rows = result.rows
		stats = result.stats
		bindings = result.bindings
		if len(rows) == 0 {
			return nil, 0, issue(422, "EMPTY_TRIAL", "没有可核验的结果，请核对参数及范围", "")
		}
		p.Verification = jsonFingerprint([]any{input.CandidateDigest, input.Params, result.facts})
		c.VerifiedFrom = input.CandidateDigest
		c.Independent = nil
	}
	if err = s.reloadPreviewAccess(rq); err != nil {
		return nil, 0, err
	}
	obj = rq.tenant.Resources[ruleConfigurations][code]
	if obj == nil || obj.Disabled || obj.DeletedAt != nil || rq.objectAccess(obj) != "edit" || ruleConfigurationAccess(rq, code) != "edit" || obj.DraftRevision != input.DraftRevision || c.Grants != s.ruleGrantScope(rq, cfg) || !s.validExecutionPlan(rq.tenant, cfg, raw, *p, review.Rules) {
		return nil, 0, denied()
	}
	fresh, err := s.prepareRuleReview(rq, obj, raw, rev)
	if err != nil || fresh.Digest != review.Digest {
		return nil, 0, issue(409, "COMPILATION_STALE", "审核期间版本发生变化，请重新编制", "")
	}
	key, err := s.saveCandidate(rq, code, c, replaced, registryWrite)
	if err != nil {
		return nil, 0, err
	}
	if action == "rule-verify" {
		return body{"verifiedDigest": key, "rows": rows, "matches": len(rows), "operators": stats, "bindings": bindings}, 200, nil
	}
	if registryWrite {
		if err = rq.tx.Commit(ctx); err != nil {
			return nil, 0, err
		}
	}
	view := s.operatorView(rq, cfg, review, *p)
	if view != nil {
		view["catalog"] = catalog
		view["library"] = catalog.cards(false)
	}
	return body{"candidateDigest": key, "summary": p.Summary, "checks": s.businessChecks(rq, cfg, review, *p), "parameters": trialParameters(rq, cfg, p.Measures...), "blocks": len(p.Plan.QueryBlocks), "roles": len(p.Seals), "period": p.Period, "scope": p.Scope, "operators": view}, 200, nil
}

// businessChecks 按已生成结构反向解释口径，避免仅让人核对模型自己写的摘要。
func (s *Server) businessChecks(rq *request, cfg engine.Config, review *ruleReview, p executionPackage) []string {
	if p.Profile == "retail" {
		return []string{"同月同店合计销售额，面积只取一次，按坪效降序。", "完成率先保留两位。89.99% 未达标，90% 不提醒，110% 超额，新店免考核。"}
	}
	if p.Profile != "" {
		return []string{"只看所选父级下的产业。80% 提醒，90% 省略，100% 达标。", "负目标按 2 减实际与目标之比，年内首次亏损需核对之前所有月份。"}
	}
	var lines []string
	for _, m := range p.Measures {
		text := fmt.Sprintf("%s，%s，保留 %d 位小数", m.Label, map[string]string{"value": "单项汇总", "percent": "占比", "profitPercent": "负目标修正完成率", "ratio": "比值", "sum": "两项相加", "difference": "两项相减", "mom": "环比", "yoy": "同比", "union": "合并后去重", "unionAll": "合并并保留重复"}[m.Formula], m.Precision)
		if m.Unit != "" {
			text += "，单位为" + m.Unit
		}
		if m.Join == "manyToOne" {
			text += "。按右侧分组键与左侧对应前缀多对一关联"
		}
		for i, x := range m.Inputs() {
			if x.Relation != nil {
				text += "。明细处理 " + (chainDictionary{Datasets: review.Datasets}).relationText(x.Relation)
			}
			part, _ := cfg.ForDataset(x.Dataset)
			b, _ := s.resolveTable(rq.tenant, part.DataScope.TableID)
			names := map[string]string{"": "记录"}
			for _, f := range b.Table.Fields {
				names[f.ID] = f.Alias
			}
			for _, f := range part.DerivedFields {
				names[f.FieldID] = f.Alias
			}
			if x.Relation != nil {
				if cols, e := x.Relation.Schema(nil); e == nil {
					for _, f := range cols {
						names[f.ID] = f.Name
					}
				}
			}
			op := map[string]string{"sum": "合计", "avg": "平均", "count": "计数", "distinct": "去重计数", "max": "最大值", "min": "最小值", "unique": "唯一值"}[x.Op]
			side := "取"
			if m.Right != nil {
				side = []string{"左项取", "右项取"}[i]
			}
			text += "。" + side + "「" + review.Datasets[x.Dataset] + "」的" + names[x.Field] + op
			if len(x.By) > 0 {
				var group []string
				for _, k := range x.By {
					group = append(group, names[k])
				}
				text += "，按" + strings.Join(group, "、") + "分组"
			}
			if x.Month != "" {
				text += "，期间取" + names[x.Month]
			}
			if len(x.APIInputs) > 0 {
				text += "，接口入参 " + inputCalls(x.APIInputs)
			}
			if x.SplitMonthInput != "" {
				text += "，按已授权的月份列表逐月读取"
			}
			if x.Derive != nil {
				text += "，" + describeTransform(*x.Derive, names)
			}
			for _, filter := range x.Where {
				text += "，限定" + names[filter.Field] + map[string]string{"eq": "等于", "ne": "不等于", "gte": "不低于", "gt": "高于", "lte": "不高于", "lt": "低于"}[filter.Op] + fmt.Sprint(paramText(filter.Param, filter.Value))
			}
		}
		if m.Scale != "" {
			text += "，结果乘以 " + fmt.Sprint(paramText(m.ScaleParam, m.Scale))
		}
		if m.Order != "" {
			text += "，按" + map[string]string{"asc": "升序", "desc": "降序"}[m.Order] + "排列"
		}
		if m.Rank {
			text += "，同值并列"
		}
		for _, d := range m.Decisions {
			text += "，" + map[string]string{"lte": "不高于", "lt": "低于", "gt": "高于", "gte": "达到", "eq": "等于", "ne": "不等于"}[d.Op] + d.Value + m.Unit + " 时" + d.Notice
		}
		for _, step := range m.Steps {
			text += "。" + describeStep(step)
		}
		lines = append(lines, text)
	}
	return lines
}

// trialParameters 只提供分析单元的参数名称与类型，试算值不进入模型和正式执行包。
func trialParameters(rq *request, cfg engine.Config, ms ...engine.Measure) map[string]body {
	out := map[string]body{}
	for _, ds := range sceneDatasets(cfg) {
		part, _ := cfg.ForDataset(ds.DatasetID)
		for _, decl := range part.Parameters() {
			out[decl.Name] = body{"name": decl.Name, "type": decl.Type, "required": decl.Required && decl.Default == nil}
		}
		for _, id := range ds.APIParameterIDs() {
			if a, ok := rq.tenant.ParameterAssets[id]; ok {
				out[a.Code] = body{"name": a.Name, "type": a.Type, "shape": a.Shape}
			}
		}
	}
	for _, binding := range cfg.UnifiedParameterBindings {
		if a, ok := rq.tenant.ParameterAssets[binding.ParameterID]; ok {
			out[a.Code] = body{"name": a.Name, "type": a.Type, "shape": a.Shape}
		}
	}
	for _, u := range rq.tenant.sceneChainUses(cfg, ms) {
		p := u.Param
		item := out[p.Name]
		if item == nil {
			name := rq.tenant.ParameterAssets[p.ID].Name
			if name == "" {
				name = p.Name
			}
			item = body{"name": name, "type": p.Type, "shape": p.Shape}
			out[p.Name] = item
		}
		parameterLimits(u.Method, u.Detail).addLimits(item)
		if chainRequired(p) {
			item["required"] = true
		}
	}
	return out
}
