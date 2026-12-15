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
}

// compilationCandidate 将业务确认和验证结果绑定到同一操作人、修订和授权范围。B 路只用于发布前。
type compilationCandidate struct {
	Package        executionPackage
	Review, Grants string
	Independent    []engine.Measure
}

// planDependencies 将版本输入和实际登记表、参数一起散列。运行期不接受隐式跟随新表定义。
func (s *Server) planDependencies(t *tenantState, cfg engine.Config, raw json.RawMessage) string {
	inputs := body{"config": jsonDigest(raw), "protocol": "measures/v1"}
	for _, ds := range sceneDatasets(cfg) {
		b, ok := s.resolveTable(t, ds.TableID)
		if !ok || b.Disabled {
			return ""
		}
		inputs["table/"+ds.TableID] = b.Table
		if b.Registration != nil {
			inputs["relation/"+ds.TableID] = b.Registration.Relation
		}
		inputs["source/"+ds.SourceID] = t.Sources[ds.SourceID]
	}
	for _, binding := range cfg.UnifiedParameterBindings {
		asset, ok := t.ParameterAssets[binding.ParameterID]
		if !ok {
			return ""
		}
		asset.References = nil
		inputs["param/"+binding.ParameterID] = asset
	}
	return jsonFingerprint(inputs)
}

// modelDictionary 仅暴露可读取且可使用的逻辑字典，不传连接名、物理列、明细或试跑结果。
func (s *Server) modelDictionary(rq *request, cfg engine.Config, review *ruleReview) (string, map[string]map[string]string, error) {
	dict := map[string][]body{}
	fields := map[string]map[string]string{}
	grants := rq.userDataGrants()
	for _, ds := range sceneDatasets(cfg) {
		b, ok := s.resolveTable(rq.tenant, ds.TableID)
		g := grants[ds.TableID]
		if !ok || b.Disabled || g.Revoked {
			return "", nil, denied()
		}
		fields[ds.DatasetID] = map[string]string{}
		part, _ := cfg.ForDataset(ds.DatasetID)
		for _, f := range b.Table.Fields {
			if !slices.Contains(g.Readable, f.ID) || !slices.Contains(g.Usable, f.ID) {
				continue
			}
			if len(part.Columns) > 0 && !slices.ContainsFunc(part.Columns, func(c engine.ConfigColumn) bool { return c.Visible && c.FieldID == f.ID }) {
				continue
			}
			fields[ds.DatasetID][f.ID] = f.Type
			dict[ds.DatasetID] = append(dict[ds.DatasetID], body{"id": f.ID, "name": f.Alias, "type": f.Type})
		}
		// 派生字段仍由权限引擎计算，不能进入物理列下推语句。
		for _, f := range part.DerivedFields {
			if len(part.Columns) > 0 && !slices.ContainsFunc(part.Columns, func(c engine.ConfigColumn) bool { return c.Visible && c.FieldID == f.FieldID }) {
				continue
			}
			fields[ds.DatasetID][f.FieldID] = f.Type
			dict[ds.DatasetID] = append(dict[ds.DatasetID], body{"id": f.FieldID, "name": f.Alias, "type": f.Type})
		}
		if len(dict[ds.DatasetID]) == 0 {
			return "", nil, denied()
		}
	}
	// 固定模板已绑定字典。只传规则、逻辑数据集和选中的层级，避免把所有历史列误当成额外汇总要求。
	if review.Pilot != "" {
		raw, err := json.Marshal(body{"rules": review.Rules, "datasets": review.Datasets, "scope": map[string]string{"retail": "选定月份及单一大区下各家门店", "domestic": "选定月份及单一父级下的产业明细，不含父级汇总行", "overseas": "选定月份及单一海外父级下的产业明细，不含父级汇总行"}[review.Pilot]})
		return string(raw), fields, err
	}
	raw, err := json.Marshal(body{"rules": review.Rules, "datasets": review.Datasets, "fields": dict, "description": cfg.RuleDescription, "parameters": trialParameters(rq, cfg), "design": cfg.AnalysisMarkdown})
	return string(raw), fields, err
}

// canPushRollup 只对无组织、参数、派生列及过滤条件的登记表下推。其余路径复用授权引擎。
func canPushRollup(cfg engine.Config, b registeredTable, g grant, src sourceRegistration) bool {
	return b.Registration != nil && b.Registration.API == nil && len(b.Registration.Organizations) == 0 && b.Table.OrganizationFieldID == "" && len(g.Organizations) == 0 &&
		cfg.DataScope.FixedFilter == nil && len(cfg.Parameters()) == 0 && len(cfg.UnifiedParameterBindings) == 0 && len(cfg.DerivedFields) == 0 && len(cfg.LogicRules) == 0 && len(cfg.StyleRules) == 0 &&
		src.Connection != nil && dbconnection.SharedBusinessTarget(*src.Connection)
}

// buildBlocks 将相同的聚合输入合并。每个块准确记录来源规则与数据集对应关系，避免重复读表。
func (s *Server) buildBlocks(rq *request, cfg engine.Config, ms []engine.Measure) ([]engine.QueryBlock, error) {
	var blocks []engine.QueryBlock
	seen := map[string]int{}
	for _, m := range ms {
		for _, in := range m.Inputs() {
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
				if len(cfg.UnifiedParameterBindings) == 0 && canPushRollup(part, b, rq.userDataGrants()[table], src) {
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
	return blocks, nil
}

// saveCandidate 限时保存服务端方案。只清理过期候选，不清理历史版本。
func (s *Server) saveCandidate(rq *request, code string, c compilationCandidate) (string, error) {
	ctx := rq.r.Context()
	key := jsonFingerprint(c)
	_, err := s.store.db.Exec(ctx, `WITH expired AS (DELETE FROM rulehub_compilation_candidates WHERE expires_at<now())
 INSERT INTO rulehub_compilation_candidates(tenant_id,actor,code,digest,payload,expires_at)
 VALUES($1,$2,$3,$4,$5,now()+interval '30 minutes')
 ON CONFLICT(tenant_id,actor,code,digest) DO UPDATE SET expires_at=excluded.expires_at`, rq.tenant.ID, rq.account.user, code, key, c)
	return key, err
}

// loadCandidate 重算摘要，拒绝过期、跨人、旧修订、旧授权和跳过试跑的候选。
func (s *Server) loadCandidate(rq *request, code, key string, review *ruleReview, verified bool) (compilationCandidate, error) {
	var c compilationCandidate
	err := rq.tx.QueryRow(rq.r.Context(), "SELECT payload FROM rulehub_compilation_candidates WHERE tenant_id=$1 AND actor=$2 AND code=$3 AND digest=$4 AND expires_at>now()", rq.tenant.ID, rq.account.user, code, key).Scan(&c)
	if err != nil || key == "" || jsonFingerprint(c) != key || c.Review != review.Digest || c.Grants != s.dataGrantScope(rq.tenant, rq.userDataGrants()) || (c.Package.Verification != "") != verified {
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
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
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
	_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(150 * time.Second))
	c := compilationCandidate{Review: review.Digest, Grants: s.dataGrantScope(rq.tenant, rq.userDataGrants())}
	if action == "rule-verify" {
		c, err = s.loadCandidate(rq, code, input.CandidateDigest, review, false)
		if err != nil {
			return nil, 0, err
		}
	}
	if err = rq.tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	p := &c.Package
	var rows []body
	if action == "rule-compile" {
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
		prompt, fields, err := s.modelDictionary(rq, cfg, review)
		if err != nil {
			return nil, 0, err
		}
		seals, err := designIndependently(ctx, s.meteredChat(rq, review.Digest), p.Profile, prompt, true)
		if err != nil {
			return nil, 0, issue(422, "DESIGN_REVIEW_FAILED", err.Error(), "")
		}
		for _, seal := range seals {
			p.Usage = append(p.Usage, seal.Usage)
			p.Seals = append(p.Seals, jsonFingerprint(seal.Proposal))
			if p.Profile == "" {
				if err = engine.CheckMeasures(seal.Proposal.Measures, review.Rules, fields); err != nil {
					return nil, 0, badConfig("/rules", err.Error())
				}
			}
		}
		p.Summary = seals[0].Proposal.Summary
		if p.Profile == "" {
			p.Measures = seals[0].Proposal.Measures
			c.Independent = seals[1].Proposal.Measures
			p.Plan.QueryBlocks, err = s.buildBlocks(rq, cfg, p.Measures)
			if err != nil {
				return nil, 0, err
			}
		}
		if err = p.Plan.CheckCoverage(review.Rules); err != nil {
			return nil, 0, badConfig("/rules", err.Error())
		}
	} else {
		allowed := trialParameters(rq, cfg)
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
		if len(rows) == 0 {
			return nil, 0, issue(422, "EMPTY_TRIAL", "没有可核验的结果，请核对参数及范围", "")
		}
		p.Verification = jsonFingerprint([]any{input.CandidateDigest, input.Params, result.facts})
		c.Independent = nil
	}
	if err = s.reloadPreviewAccess(rq); err != nil {
		return nil, 0, err
	}
	obj = rq.tenant.Resources[ruleConfigurations][code]
	if obj == nil || obj.Disabled || obj.DeletedAt != nil || rq.objectAccess(obj) != "edit" || ruleConfigurationAccess(rq, code) != "edit" || obj.DraftRevision != input.DraftRevision || c.Grants != s.dataGrantScope(rq.tenant, rq.userDataGrants()) || p.Plan.InputDigest != s.planDependencies(rq.tenant, cfg, raw) {
		return nil, 0, denied()
	}
	fresh, err := s.prepareRuleReview(rq, obj, raw, rev)
	if err != nil || fresh.Digest != review.Digest {
		return nil, 0, issue(409, "COMPILATION_STALE", "审核期间版本发生变化，请重新编制", "")
	}
	key, err := s.saveCandidate(rq, code, c)
	if err != nil {
		return nil, 0, err
	}
	if action == "rule-verify" {
		return body{"verifiedDigest": key, "rows": rows, "matches": len(rows)}, 200, nil
	}
	return body{"candidateDigest": key, "summary": p.Summary, "checks": s.businessChecks(rq, cfg, review, *p), "parameters": trialParameters(rq, cfg), "blocks": len(p.Plan.QueryBlocks), "roles": len(p.Seals), "period": p.Period, "scope": p.Scope}, 200, nil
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
		text := fmt.Sprintf("%s，%s，保留 %d 位%s", m.Label, map[string]string{"value": "单项汇总", "percent": "占比", "profitPercent": "负目标修正完成率", "ratio": "比值", "sum": "两项相加", "difference": "两项相减", "mom": "环比", "yoy": "同比"}[m.Formula], m.Precision, m.Unit)
		for i, x := range m.Inputs() {
			part, _ := cfg.ForDataset(x.Dataset)
			b, _ := s.resolveTable(rq.tenant, part.DataScope.TableID)
			names := map[string]string{"": "记录"}
			for _, f := range b.Table.Fields {
				names[f.ID] = f.Alias
			}
			for _, f := range part.DerivedFields {
				names[f.FieldID] = f.Alias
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
			for _, filter := range x.Where {
				text += "，限定" + names[filter.Field] + map[string]string{"eq": "等于", "ne": "不等于", "gte": "不低于", "gt": "高于", "lte": "不高于", "lt": "低于"}[filter.Op] + filter.Value
			}
		}
		if m.Scale != "" {
			text += "，结果乘以 " + m.Scale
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
		lines = append(lines, text)
	}
	return lines
}

// trialParameters 只提供分析单元的参数名称与类型，试算值不进入模型和正式执行包。
func trialParameters(rq *request, cfg engine.Config) map[string]body {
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
	return out
}
