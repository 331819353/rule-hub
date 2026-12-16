package platform

import (
	"context"
	"fmt"
	"time"

	"rulehub/internal/engine"
)

// verifiedChains 要求每一条建议都能重新解析并通过覆盖矩阵、字段和单位检查。任何一条无效就拒绝整组。
func (d chainDictionary) verifiedChains(items []engine.RuleChain, rules []engine.RuleCoverage) ([]engine.Measure, error) {
	if len(items) == 0 || len(items) > 48 {
		return nil, fmt.Errorf("需提供 1 至 48 条完整指标链")
	}
	ms, err := d.compileProposals(items)
	if err != nil {
		return nil, err
	}
	if err = engine.CheckMeasures(ms, rules, d.types); err != nil {
		return nil, err
	}
	return ms, nil
}

// polishChains 根据采纳后的卡片和授权算子清单生成建议。未能确定计算口径时，保留原始卡片和需确认的问题。
func (s *Server) polishChains(rq *request, cfg engine.Config, d chainDictionary, result *engine.RuleOptimization) {
	result.OperatorChains = nil
	result.ChainNote = ""
	if len(result.LogicCards) == 0 || len(d.Fields) == 0 {
		result.ChainNote = "缺少可核对的计算规则或可读字段，请检查规则及数据范围。"
		return
	}
	cfg.RuleOptimization = result
	rules, source, err := reviewCoverage(cfg)
	if err != nil || source != "optimized" {
		result.ChainNote = "请先核对规则覆盖范围，再生成算子链。"
		return
	}
	review := &ruleReview{Rules: rules, Datasets: d.Datasets}
	prompt, err := d.designInput(rq, cfg, review)
	if err != nil {
		result.ChainNote = "无法读取授权字典，请检查数据集。"
		return
	}
	if rq.previewStream != nil {
		if err := rq.previewStream.sendPiActivity(piActivity{Stage: "validating", Message: "正在按已授权字段和已发布算子串接指标，校验规则覆盖范围。"}); err != nil {
			return
		}
	}
	ctx, cancel := context.WithTimeout(rq.r.Context(), 60*time.Second)
	defer cancel()
	raw, _, err := s.meteredChat(rq, jsonFingerprint(prompt))(ctx, "polish-chain", planInstruction+measureLanguage, prompt, 4096)
	var proposal designProposal
	if err != nil || decodePlan(raw, &proposal) != nil {
		result.ChainNote = "本次未取得有效的指标链。可重新润色或在发布核验时编制。"
		return
	}
	if len(proposal.Questions) > 0 {
		result.ChainNote = truncateRunes(proposal.Questions[0], 180)
		return
	}
	ms, err := d.verifiedChains(proposal.Measures, rules)
	if err != nil {
		result.ChainNote = truncateRunes(err.Error(), 180)
		return
	}
	for i, m := range ms {
		item := proposal.Measures[i]
		item.Chain = d.expression(m)
		item.Unit = m.Unit
		item.Precision = m.Precision
		result.OperatorChains = append(result.OperatorChains, item)
	}
}
