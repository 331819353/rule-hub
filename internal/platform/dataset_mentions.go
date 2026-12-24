package platform

import (
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"rulehub/internal/engine"
)

// 作者在设计思路或规则草稿中写的数据集名称、数量，常与单元实际关联的数据集不一致（例如把「产业收入实际趋势」
// 「产业收入同比趋势」合称「产业收入趋势」）。编排时模型只能逐个查询来猜测。因此在润色时由技能找出这些写法并对应到
// 实际数据集，平台核对原文确实出现、数据集确实存在；技能拿不准的由作者在页面确认，确认结果在重新润色后保留。

// mentionSource 是可能提到数据集的一段原文：规则草稿带 ruleId，设计思路的 ruleId 为空。
type mentionSource struct {
	ruleID, text string
}

// mentionSources 收集设计思路与启用草稿的原文。
func mentionSources(design string, sent ruleDrafts) []mentionSource {
	out := []mentionSource{{text: comparableMention(design)}}
	for _, rule := range slices.Concat(sent.Logic, sent.Style) {
		out = append(out, mentionSource{ruleID: rule.RuleID, text: comparableMention(rule.Instruction)})
	}
	return out
}

// comparableMention 去掉空白与 Markdown 强调符号，使跨行或加粗的写法仍能与原文对应。
func comparableMention(text string) string {
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(" \t\r\n\u3000*`_", r) {
			return -1
		}
		return r
	}, text)
}

// settleDatasetMentions 核对技能给出的数据集对应关系并写回润色结果：
//   - 原文中没有出现的写法、本来就是实际名称的写法与重复项去掉；
//   - 不存在的数据集去掉，没有剩余数据集的改为待确认；
//   - 作者以前确认过、原文仍在且数据集仍存在的，以确认结果为准。
//
// ids 是单元现有数据集的顺序，names 是它们的实际名称。
func settleDatasetMentions(result *engine.RuleOptimization, previous *engine.RuleOptimization, design string, sent ruleDrafts, ids []string, names map[string]string) {
	sources := mentionSources(design, sent)
	actual := map[string]bool{}
	for name := range maps.Values(names) {
		actual[comparableMention(name)] = true
	}
	seen := map[string]bool{}
	settled := []engine.DatasetMention{}
	add := func(m engine.DatasetMention) {
		m.Text = strings.Trim(strings.TrimSpace(m.Text), "「」『』“”\"'《》")
		key := comparableMention(m.Text)
		if key == "" || utf8.RuneCountInString(key) > engine.MaxDatasetMentionRunes || actual[key] || seen[key] || len(settled) >= engine.MaxDatasetMentions {
			return
		}
		// 出处由平台按原文判断，不采用技能的说法。
		m.RuleIDs, m.InDesign = nil, false
		for _, source := range sources {
			if !strings.Contains(source.text, key) {
				continue
			}
			if source.ruleID == "" {
				m.InDesign = true
			} else {
				m.RuleIDs = append(m.RuleIDs, source.ruleID)
			}
		}
		if !m.InDesign && len(m.RuleIDs) == 0 {
			return
		}
		known := make([]string, 0, len(m.DatasetIDs))
		for _, id := range ids {
			if slices.Contains(m.DatasetIDs, id) {
				known = append(known, id)
			}
		}
		m.DatasetIDs = known
		if len(known) == 0 {
			if m.Status == engine.MentionConfirmed {
				return
			}
			m.Status = engine.MentionUnclear
		}
		seen[key] = true
		settled = append(settled, m)
	}
	if previous != nil {
		for _, m := range previous.DatasetMentions {
			if m.Status == engine.MentionConfirmed {
				add(m)
			}
		}
	}
	for _, m := range result.DatasetMentions {
		// 只有作者能确认，技能给出的一律视为自动对应或待确认。
		if m.Status != engine.MentionUnclear {
			m.Status = engine.MentionMapped
		}
		add(m)
	}
	result.DatasetMentions = settled
}

// datasetMentionEntries 是交给编排智能体的对应关系（数据集换成 d1… 编号）。待确认的不给出；
// 润色后原文已改、不再出现的写法也不给出，避免误导。
func (h *ruleConfigMCPHandler) datasetMentionEntries() []body {
	opt := h.ruleOptimization()
	texts := []string{comparableMention(h.job.design)}
	for _, card := range slices.Concat(opt.LogicCards, opt.StyleCards) {
		texts = append(texts, comparableMention(card.Instruction))
	}
	for _, metric := range opt.Metrics {
		texts = append(texts, comparableMention(metric.Name+"\x00"+metric.Instruction))
	}
	var out []body
	for _, m := range opt.DatasetMentions {
		key := comparableMention(m.Text)
		if m.Status == engine.MentionUnclear || key == "" || !slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(text, key) }) {
			continue
		}
		var ids []string
		for _, id := range m.DatasetIDs {
			if d, ok := h.job.ids[id]; ok && !slices.Contains(ids, d) {
				ids = append(ids, d)
			}
		}
		if len(ids) > 0 {
			out = append(out, body{"text": m.Text, "datasets": ids})
		}
	}
	return out
}
