package platform

import (
	"fmt"
	"slices"
	"strings"
)

// 续做加工：智能体会话中断后，平台重试时沿用同一份执行状态，上次建立的结果集仍然有效并占用名额。
// 新会话看不到上次的对话，若不说明已有结果，就会从头重做，直到触及结果集上限。这里把已有结果与尚缺的规则写进上下文。

// resumeContext 在上下文中列出本阶段已有的加工结果和还没有实现的规则。没有可续做的结果时原样返回。
// 沿用上次编排的数据集由 incrementalContext 说明，补做计算由 repairContext 说明，这里不重复。
func (h *ruleConfigMCPHandler) resumeContext(payload body) body {
	if !h.job.orchestrating || h.writing() || h.stage == unitStageMerge || payload["repair"] != nil {
		return payload
	}
	h.mu.Lock()
	var results []body
	var groups resultGroups
	for _, p := range h.processed {
		if p.SupersededBy != "" || h.owners[p.ID] != h.group || h.seeded[p.Source] {
			continue
		}
		groups.add(p)
		results = append(results, body{"id": p.ID, "name": p.Name, "input": p.Input, "source": p.Source, "rowCount": len(p.Rows), "rules": p.citedRules(), "fields": columnFields(p)})
	}
	h.mu.Unlock()
	if len(results) == 0 {
		return payload
	}
	missing := []string{}
	for _, f := range h.runVerification().Failures {
		if f.Code == "RULE_NOT_IMPLEMENTED" && !slices.Contains(missing, f.RuleRef) {
			missing = append(missing, f.RuleRef)
		}
	}
	notice := "这些加工结果在本次任务中已经建立并仍然有效，占用结果集名额。请直接使用，不要从头重做；需要更正时用 replaces 取代。"
	if len(missing) > 0 {
		notice += "先为 missingRules 列出的规则补上加工，再调用 verify_processing。"
	} else {
		notice += "全部规则都已有加工结果，请直接调用 verify_processing 并按其结果继续。"
	}
	resume := body{"processedDatasets": results, "missingRules": missing, "notice": notice}
	// 结果很多时逐个列出会占满上下文，规则与字段相同的合并为一条。
	if len(results) > resumeListMost {
		delete(resume, "processedDatasets")
		resume["processedGroups"] = groups.list
		resume["notice"] = notice + "processedGroups 把规则与字段相同的结果合并列出，results 中「p1←d1」表示 p1 由 d1 加工而来。"
	}
	if remaining := h.remainingRules(); len(remaining) > 0 {
		resume["remaining"] = remaining
	}
	payload["resume"] = resume
	return payload
}

// resumeListMost 是逐个列出已有结果的数量上限，超过时按规则与字段合并。
const resumeListMost = 20

// resultGroups 把实现的规则与字段都相同的结果集合并为一条。
type resultGroups struct {
	list []body
	at   map[string]int
}

// add 计入一个结果集。
func (g *resultGroups) add(p *processedDataset) {
	rules, fields := p.citedRules(), columnFields(p)
	key := jsonFingerprint([]any{rules, fields})
	if g.at == nil {
		g.at = map[string]int{}
	}
	i, ok := g.at[key]
	if !ok {
		i = len(g.list)
		g.at[key] = i
		g.list = append(g.list, body{"rules": rules, "fields": fields, "results": []string{}})
	}
	g.list[i]["results"] = append(g.list[i]["results"].([]string), p.ID+"←"+p.Source)
}

// ownActiveLabels 列出本阶段有效的结果集及其名称、来源与规则，供达到上限时选择沿用或取代。调用方须持有 h.mu。
func (h *ruleConfigMCPHandler) ownActiveLabels() []string {
	var out []string
	for _, p := range h.processed {
		if p.SupersededBy != "" || h.owners[p.ID] != h.group {
			continue
		}
		label := fmt.Sprintf("%s「%s」来自 %s", p.ID, p.Name, p.Source)
		if rules := p.citedRules(); len(rules) > 0 {
			label += "，实现 " + strings.Join(rules, "、")
		}
		out = append(out, label)
	}
	return out
}

// existingFieldSource 在新增列重名、且输入是加工结果时，指明该结果由哪个数据集加工而来，便于从上游重做。
func (h *ruleConfigMCPHandler) existingFieldSource(input string, err error) string {
	if !strings.Contains(err.Error(), existingFieldHint) {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range h.processed {
		if p.ID == input {
			return fmt.Sprintf("。输入 %s 由 %s 加工而来，已有字段：%s", p.ID, p.Input, strings.Join(columnFields(p), "、"))
		}
	}
	return ""
}

// columnFields 返回结果集的字段名称。
func columnFields(p *processedDataset) []string {
	fields := make([]string, 0, len(p.Columns))
	for _, c := range p.Columns {
		fields = append(fields, c.Field)
	}
	return fields
}
