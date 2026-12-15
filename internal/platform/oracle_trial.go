package platform

import (
	_ "embed"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

// 只包含两组试点的业务定义。没有明细、预计算值或授权信息。
//
//go:embed oracle_pilot_rules.json
var pilotDefinitions []byte

// oraclePilotProfile 逐项比对版本化的业务定义。仅接受未附加筛选、派生、参数、
// 润色或独立展示配置的原始试点，不能根据名称或相同的规则编号套用旧模板。
func oraclePilotProfile(raw json.RawMessage, cfg engine.Config) string {
	var keys map[string]json.RawMessage
	if json.Unmarshal(raw, &keys) != nil {
		return ""
	}
	for key := range keys {
		switch key {
		case "analysisUnitCode", "analysisUnitVersion", "analysisUnitFollowCurrent", "name", "datasets", "agentLogicRules", "agentStyleRules":
		default:
			return ""
		}
	}
	if len(cfg.AgentStyleRules) != 1 || len(cfg.AgentLogicRules) == 0 {
		return ""
	}
	var definitions map[string][]engine.AgentRule
	if json.Unmarshal(pilotDefinitions, &definitions) != nil {
		return ""
	}
	for profile, rules := range definitions {
		if len(rules) != len(cfg.AgentLogicRules)+1 || jsonFingerprint(rules) != jsonFingerprint(slices.Concat(cfg.AgentLogicRules, cfg.AgentStyleRules)) {
			continue
		}
		var datasets []map[string]json.RawMessage
		if json.Unmarshal(keys["datasets"], &datasets) != nil || len(datasets) != len(dbconnection.OraclePilotTables(profile)) {
			return ""
		}
		for _, ds := range datasets {
			for key := range ds {
				if !slices.Contains([]string{"datasetId", "tableId", "sourceId", "name"}, key) {
					return ""
				}
			}
		}
		return profile
	}
	return ""
}

// oraclePilotBindings 每次按请求人重新检查逻辑表、真实表、来源及每列的读用授权。
// 仅放行本人可管理、无组织切片的专属试点表。任何部分授权均不能走整表模板。
func oraclePilotBindings(rq *request, cfg engine.Config, profile string) (sourceRegistration, map[string]dbconnection.OraclePilotBinding, bool) {
	return pilotAccess(rq, cfg, profile, rq.userDataGrants(), true, false)
}

// pilotAccess 在正式调用中采用调用方授权。管理端申请新模板还需有来源管理权限。
func pilotAccess(rq *request, cfg engine.Config, profile string, grants map[string]grant, manage, revenueOnly bool) (sourceRegistration, map[string]dbconnection.OraclePilotBinding, bool) {
	tables := dbconnection.OraclePilotTables(profile)
	if len(tables) == 0 || len(tables) != len(cfg.Datasets) {
		return sourceRegistration{}, nil, false
	}

	var source sourceRegistration
	bindings := map[string]dbconnection.OraclePilotBinding{}
	for _, ds := range cfg.Datasets {
		if revenueOnly && ds.DatasetID != "revenue" {
			continue
		}
		entry, ok := rq.tenant.ResultRegistrations[ds.TableID]
		g, allowed := grants[ds.TableID]
		if !ok || !allowed || g.Revoked || len(g.Organizations) > 0 || len(entry.Organizations) > 0 || entry.Table.OrganizationFieldID != "" ||
			entry.Table.ID != ds.TableID || entry.Table.SourceID != ds.SourceID || entry.Relation.Schema != "MOCK_APP" || entry.Relation.Table != tables[ds.DatasetID] ||
			entry.API != nil || len(entry.Table.Fields) == 0 || len(entry.Table.Fields) != len(entry.Relation.Columns) {
			return sourceRegistration{}, nil, false
		}
		for _, f := range entry.Table.Fields {
			if !slices.Contains(g.Readable, f.ID) || !slices.Contains(g.Usable, f.ID) {
				return sourceRegistration{}, nil, false
			}
		}
		if source.ID == "" {
			source = rq.tenant.Sources[ds.SourceID]
		}
		if source.ID != ds.SourceID || manage && !rq.canManageSource(source) || source.Disabled || source.Connection == nil ||
			source.Connection.ConnectorType != "oracle" || !dbconnection.SharedBusinessTarget(*source.Connection) {
			return sourceRegistration{}, nil, false
		}
		bindings[ds.DatasetID] = dbconnection.OraclePilotBinding{Table: entry.Table, Relation: entry.Relation}
	}
	if revenueOnly {
		return source, bindings, !manage && len(bindings) == 1 && tables["revenue"] != ""
	}
	return source, bindings, len(bindings) == len(tables)
}

// oracleRuleTrial 在只读校验事务中取凭证，先释放平台连接，再执行有界 Oracle 快照查询。
// 不保存试跑行，也不把试跑结果当作正式发布包或替代业务人员确认。
func (s *Server) oracleRuleTrial(rq *request, code string) (any, int, error) {
	var input struct {
		DraftRevision int    `json:"draftRevision"`
		Digest        string `json:"ruleReviewDigest"`
		Period        string `json:"period"`
		Scope         string `json:"scope"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	obj := rq.tenant.Resources[ruleConfigurations][code]
	if obj == nil || obj.DeletedAt != nil || obj.Disabled || ruleConfigurationAccess(rq, code) != "edit" || rq.objectAccess(obj) != "edit" || !s.editableConfig(rq, ruleConfigurations, obj.Config) {
		return nil, 0, denied()
	}
	if err := checkRevision(obj, input.DraftRevision); err != nil {
		return nil, 0, err
	}
	raw, err := ruleReleaseConfig(rq.tenant, obj.Config)
	if err != nil {
		return nil, 0, err
	}
	if !s.editableConfig(rq, ruleConfigurations, raw) {
		return nil, 0, denied()
	}
	if err := s.validate(rq, ruleConfigurations, raw); err != nil {
		return nil, 0, err
	}
	review, err := s.prepareRuleReview(rq, obj, raw, obj.DraftRevision)
	if err != nil {
		return nil, 0, err
	}
	if err = confirmRuleReview(review, input.Digest); err != nil {
		return nil, 0, err
	}
	cfg, err := engine.DecodeConfig(raw)
	if err != nil {
		return nil, 0, badConfig("/config", "无法读取规则配置")
	}
	source, bindings, ok := oraclePilotBindings(rq, cfg, review.Pilot)
	if !ok {
		return nil, 0, denied()
	}
	if input.Period != "2026-11" && input.Period != "2026-10" {
		return nil, 0, invalid("请选择试点月份", "/period")
	}
	if review.Pilot == "retail" && !slices.Contains([]string{"华东", "华南", "华北"}, input.Scope) || review.Pilot == "domestic" && input.Scope != "BU01" || review.Pilot == "overseas" && !slices.Contains([]string{"OVS0102", "OVS0103", "OVS0105", "OVS0107"}, input.Scope) {
		return nil, 0, invalid("所选范围不适用于本次试点", "/scope")
	}
	target, password, err := s.sourceDBTarget(rq, source)
	if err != nil {
		return nil, 0, err
	}
	ctx := rq.r.Context()
	if err = rq.tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	rows, err := target.OracleTrial(ctx, password, review.Pilot, input.Period, input.Scope, review.InputDigest, review.Rules, bindings)
	if errors.Is(err, dbconnection.ErrTrialMismatch) {
		return nil, 0, issue(422, "TRIAL_MISMATCH", "数据不完整或两路计算不一致，请先检查来源和规则口径", "")
	}
	if err != nil {
		return nil, 0, resultSourceError(ctx, err)
	}
	mode := "direct"
	if review.Pilot != "retail" {
		mode = "template"
	}
	topic := engine.CompiledTopicPlan{Format: "topic-plan/v1", Mode: mode, InputDigest: review.Digest, Sections: []string{review.Pilot}}
	report, err := fixedTrialReport(topic, rows, input.Period, input.Scope)
	if err != nil {
		return nil, 0, issue(422, "TRIAL_EVIDENCE_INVALID", "当前结果无法与完整证据对应，请重新核对", "")
	}
	rq.w.Header().Set("Cache-Control", "no-store")
	return body{"mode": mode, "period": input.Period, "scope": input.Scope, "rows": report, "ruleReviewDigest": review.Digest}, 200, nil
}

// fixedTrialReport 只展示当前章节的已核对事实。按指标核验对象和期间，
// 仅返回业务文字和受控的样式标记，不向浏览器返回内部字段、证据或 SQL。
func fixedTrialReport(plan engine.CompiledTopicPlan, rows []dbconnection.TrialRow, period, scope string) ([]body, error) {
	fail := errors.New("缺少同一对象的完整试跑证据")
	limit, err := plan.CallLimit()
	if err != nil || limit != 0 || plan.Format != "topic-plan/v1" || plan.InputDigest == "" || len(plan.Sections) != 1 || len(rows) == 0 {
		return nil, fail
	}
	seen := map[string]bool{}
	var result []body
	for _, row := range rows {
		if len(row.Facts) == 0 || row.Name == "" {
			return nil, fail
		}
		first := row.Facts[0]
		key := first.Block + "/" + first.Object
		if seen[key] || first.Object == "" {
			return nil, fail
		}
		seen[key] = true
		facts := map[string]engine.VerifiedFact{}
		for _, f := range row.Facts {
			if !f.Complete || f.Section != plan.Sections[0] || f.Block != first.Block || f.Object != first.Object || f.Period != period || f.ID == "" ||
				f.DisplayValue == "" || len(f.Evidence) == 0 || facts[f.Metric].ID != "" {
				return nil, fail
			}
			expectedID := strings.Join([]string{f.Section, scope, period, f.Block, f.Object, f.Metric}, "/")
			if f.ID != expectedID || f.DecisionValue == "" || f.DisplayValue != f.DecisionValue+f.Unit {
				return nil, fail
			}
			// 必须提供这个事实实际使用的每一侧来源，不能用同名指标或另一门店的单侧证据顶替。
			var sources []string
			switch f.Block {
			case "q_store_kpi":
				sources = []string{"sales"}
				if f.Metric == "rate" || f.Metric == "gap" {
					sources = append(sources, "targets")
				}
			case "q_revenue":
				sources = []string{"revenue"}
			case "q_profit":
				sources = []string{"profit"}
				if f.Metric == "loss" {
					sources = append(sources, "trend")
				}
			default:
				return nil, fail
			}
			if len(f.Evidence) != len(sources) {
				return nil, fail
			}
			for _, ds := range sources {
				if !slices.Contains(f.Evidence, ds+"/"+expectedID) {
					return nil, fail
				}
			}
			facts[f.Metric] = f
		}
		rate := facts["rate"]
		if rate.Unit != "%" {
			return nil, fail
		}
		label, tone := "", ""
		var values []string
		if plan.Mode == "direct" {
			if first.Block != "q_store_kpi" || facts["density"].Unit != "元/㎡" || facts["amount"].Unit != "万元" {
				return nil, fail
			}
			values = []string{"销售额 " + facts["amount"].DisplayValue, "坪效 " + facts["density"].DisplayValue}
			switch rate.Branch {
			case "BELOW_TARGET":
				if facts["gap"].Unit != "万元" {
					return nil, fail
				}
				label, tone = "未达标，差额 "+facts["gap"].DisplayValue, "warning"
			case "OVER_TARGET":
				label, tone = "超额", "positive"
			case "NEW_STORE_EXEMPT":
				label, tone = "新店免考核", "muted"
			case "NORMAL_OMIT_ALERT":
			default:
				return nil, fail
			}
		} else {
			metric := map[string]string{"q_revenue": "收入", "q_profit": "利润"}[first.Block]
			if metric == "" || facts["month"].Unit != "万元" || facts["ytd"].Unit != "万元" {
				return nil, fail
			}
			values = []string{"当月" + metric + " " + facts["month"].DisplayValue, "年累计 " + facts["ytd"].DisplayValue}
			switch rate.Branch {
			case "LOW":
				label, tone = "完成率不高于 80%", "warning"
			case "MET":
				label, tone = "已完成目标", "positive"
			case "OMIT":
			default:
				return nil, fail
			}
			if first.Block == "q_profit" {
				switch facts["loss"].Branch {
				case "FIRST":
					label, tone = strings.TrimPrefix(label+"，年内首次亏损", "，"), "warning"
				case "NONE", "REPEAT":
				default:
					return nil, fail
				}
			}
		}
		result = append(result, body{"name": row.Name, "values": values, "rate": rate.DisplayValue, "notice": label, "tone": tone})
	}
	return result, nil
}
