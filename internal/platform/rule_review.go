package platform

import (
	"encoding/json"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// ruleReview 只记录业务口径和数据集范围，不代表已通过 SQL 试跑。运行时不能当作可执行包。
// UnitVersion 是本次发布将生成的分析单元版本号，仅用于展示。
type ruleReview struct {
	Pilot       string                `json:"pilot,omitempty"`
	Format      string                `json:"format"`
	UnitVersion int                   `json:"unitVersion"`
	Source      string                `json:"source"`
	Datasets    map[string]string     `json:"datasets"`
	Rules       []engine.RuleCoverage `json:"rules"`
	Changes     []string              `json:"changes,omitempty"`
	// Gaps 是设计思路要求、但口径不明确而不会计算的指标；DesignChanged 表示设计思路在整理指标需求后又有修改。
	Gaps          []string `json:"gaps,omitempty"`
	DesignChanged bool     `json:"designChanged,omitempty"`
	InputDigest   string   `json:"inputDigest"`
	Digest        string   `json:"digest"`
}

// reviewCoverage 使用正式执行相同的草稿、润色与冲突处理策略。
// 单独检查适用矩阵，避免一张缩小范围的卡片让整条来源规则通过校验。
func reviewCoverage(cfg engine.Config) ([]engine.RuleCoverage, string, error) {
	drafts := ruleDrafts{Logic: cfg.AgentLogicRules, Style: cfg.AgentStyleRules}
	effective := draftRuleOptimization(drafts)
	source := "draft"
	if executed, ok := standingPolish(cfg.RuleOptimization, drafts.Logic, drafts.Style, cfg.RuleDatasetIDs()); ok {
		effective = executed
		source = "optimized"
	}
	rows, issues := cfg.CompileRuleCoverage(effective)
	if len(issues) > 0 {
		p := issue(422, "RULE_SCOPE_INCOMPLETE", issues[0].Message, issues[0].Field)
		p.Issues = issues
		return nil, "", p
	}
	return rows, source, nil
}

// coverageDigest 是规则业务内容与范围的摘要。名称由内容生成、类别只影响展示分组，均不计入，
// 避免与旧版本比较时把没有改动的规则列为调整。
func coverageDigest(r engine.RuleCoverage) string {
	r.Name = ""
	r.Steps = slices.Clone(r.Steps)
	for i := range r.Steps {
		r.Steps[i].Category = ""
	}
	return jsonFingerprint(r)
}

// reviewChanges 比较稳定编号及采用的业务内容。移除项按上版顺序列出，保证摘要可重建。
func reviewChanges(previous, current []engine.RuleCoverage) []string {
	old := make(map[string]string, len(previous))
	for _, r := range previous {
		old[r.RuleID] = coverageDigest(r)
	}
	var changes []string
	for _, r := range current {
		if hash, ok := old[r.RuleID]; !ok {
			changes = append(changes, "新增「"+r.Name+"」")
		} else if hash != coverageDigest(r) {
			changes = append(changes, "调整「"+r.Name+"」的口径或适用范围")
		}
		delete(old, r.RuleID)
	}
	for _, r := range previous {
		if _, ok := old[r.RuleID]; ok {
			changes = append(changes, "移除「"+r.Name+"」")
		}
	}
	return changes
}

// designDemands 返回口径不明确的指标，以及设计思路是否需要重新整理：修改过设计思路，或填写了设计思路但规则未润色。
func designDemands(cfg engine.Config, design, source string) ([]string, bool) {
	design = strings.TrimSpace(design)
	if source != "optimized" {
		return nil, design != ""
	}
	var gaps []string
	for _, m := range cfg.RuleOptimization.Metrics {
		if m.Basis == engine.MetricMissing {
			gaps = append(gaps, m.Name+"："+m.Note)
		}
	}
	return gaps, design != strings.TrimSpace(cfg.RuleOptimization.SourceDesign)
}

// prepareRuleReview 在校验和发布时重建同一份候选。关联版本、配置、字典、来源及参数只参与
// 摘要，不把连接、原始值或权限明细发给审阅人。绑定当前操作人，不能跨用户复用确认。
func (s *Server) prepareRuleReview(rq *request, o *object, raw json.RawMessage, revision int) (*ruleReview, error) {
	cfg, err := engine.DecodeConfig(raw)
	if err != nil {
		return nil, badConfig("/config", "无法读取规则配置")
	}
	rows, source, err := reviewCoverage(cfg)
	if err != nil {
		return nil, err
	}
	t := rq.tenant
	next := 1
	for published := range o.Versions {
		next = max(next, published+1)
	}
	out := &ruleReview{Format: "rule-scope/v1", UnitVersion: next, Source: source,
		Datasets: s.optimizationDatasetNames(rq, cfg), Rules: rows}
	out.Gaps, out.DesignChanged = designDemands(cfg, rulePreviewAnalysis(cfg, raw), source)
	inputs := body{"tenant": t.ID, "actor": rq.account.user, "code": o.Code, "revision": revision, "base": o.CurrentVersion,
		"config": jsonDigest(raw)}
	if err := s.addDatasetDependencies(inputs, t, cfg, "parameter/"); err != nil {
		return nil, err
	}
	if o.CurrentVersion != nil {
		if v := o.Versions[*o.CurrentVersion]; v != nil {
			if v.RuleReview != nil {
				out.Changes = reviewChanges(v.RuleReview.Rules, rows)
				if jsonFingerprint(v.RuleReview.Datasets) != jsonFingerprint(out.Datasets) {
					out.Changes = append(out.Changes, "数据集名称或成员已调整，请重新核对")
				}
			} else if prev, err := engine.DecodeConfig(v.Config); err == nil {
				if prior, _, err := reviewCoverage(prev); err == nil {
					out.Changes = reviewChanges(prior, rows)
				}
			}
		}
	}
	if profile := oraclePilotProfile(raw, cfg); profile != "" {
		if profile == "domestic" {
			if _, _, overseas := oraclePilotBindings(rq, cfg, "overseas"); overseas {
				profile = "overseas"
			}
		}
		if _, _, ok := oraclePilotBindings(rq, cfg, profile); ok {
			out.Pilot = profile
			inputs["trialCompiler"] = "oracle-pilot/v1"
		}
	}
	out.InputDigest = jsonFingerprint(inputs)
	out.Digest = jsonFingerprint(out)
	return out, nil
}

// confirmRuleReview 只接受服务端重建出的摘要。缺少确认和候选过期分别引导重新核对。
func confirmRuleReview(review *ruleReview, digest string) error {
	if strings.TrimSpace(digest) == "" {
		return issue(422, "RULE_REVIEW_REQUIRED", "请先核对规则口径和数据集范围，再确认发布", "/ruleReviewDigest")
	}
	if review == nil || digest != review.Digest {
		return issue(409, "RULE_REVIEW_CHANGED", "规则、数据集或发布依赖已改变，请重新核对", "/ruleReviewDigest")
	}
	return nil
}
