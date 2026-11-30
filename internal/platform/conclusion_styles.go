package platform

import (
	"regexp"
	"strings"
	"unicode"

	"rulehub/internal/engine"

	"rulehub/internal/dbconnection"
)

// These are the presentation properties supported by the verified budget
// renderer. Optional fields preserve the fingerprint of existing releases.
type budgetPresentation struct {
	GapColors bool     `json:"gapColors"`
	Views     []string `json:"views,omitempty"`
}

func budgetInstruction(text string) string {
	return strings.TrimSuffix(strings.Join(strings.FieldsFunc(text, unicode.IsSpace), ""), "。")
}

// Consume complete clauses. A threshold, different color, or extra instruction
// must never be mistaken for the built-in gap >= 0 achievement policy.
var budgetColorClause = regexp.MustCompile(`^(未达标|未达成|达标|达成)(?:的指标|指标|的)?(?:使用|用|标记为|标示为|标注为|标为|显示为|标)(红|绿)色?$`)
var budgetNumberClause = regexp.MustCompile(`^金额(?:和|与|及)百分比(?:均|都|按实际数值)?保留(?:两|二|2)位小数$`)

func knownBudgetStyle(instruction string) bool {
	var met, below bool
	text := strings.Join(strings.Fields(instruction), "")
	for _, clause := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune("。，；,.;", r) }) {
		switch {
		case budgetNumberClause.MatchString(clause), clause == "指标名称用中文":
		case clause == "负差额及其达成率用红色":
			below = true
		case clause == "达标渠道的差额和达成率用绿色":
			met = true
		default:
			match := budgetColorClause.FindStringSubmatch(clause)
			if match == nil {
				return false
			}
			if strings.HasPrefix(match[1], "未") && match[2] == "红" {
				below = true
			} else if !strings.HasPrefix(match[1], "未") && match[2] == "绿" {
				met = true
			} else {
				return false
			}
		}
	}
	return met && below
}

func configuredBudgetColors(rules []engine.AgentRule, scope string) bool {
	enabled := false
	for _, rule := range rules {
		if rule.Enabled && rule.AppliesToDataset(scope) {
			if !knownBudgetStyle(rule.Instruction) {
				return false
			}
			enabled = true
		}
	}
	return enabled
}

// Text remains available for plain-text consumers. Rich clients render these
// segments only for fields whose values and styling both have verified origins.
type conclusionPart struct {
	Text       string `json:"text"`
	Tone       string `json:"tone,omitempty"`
	EvidenceID string `json:"evidenceId,omitempty"`
	Field      string `json:"field,omitempty"`
}

func budgetTone(enabled bool, g dbconnection.BudgetAggregate, field string) string {
	if !enabled {
		return ""
	}
	switch field {
	case "attainmentRate":
		if g.Attainment == nil {
			return ""
		}
	case "budgetGap", "budgetStatus":
	default:
		return ""
	}
	if g.Gap == "" {
		return ""
	}
	if strings.HasPrefix(g.Gap, "-") {
		return "below"
	}
	return "met"
}

func partsText(parts []conclusionPart) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

func hasStyledText(parts []conclusionPart) bool {
	for _, p := range parts {
		if p.Tone != "" {
			return true
		}
	}
	return false
}

// Unit summaries are assembled from typed values. Two equal display strings can
// refer to different metrics or evidence rows, each with its own presentation.
func budgetObservation(group body, enabled bool) body {
	var parts []conclusionPart
	write := func(s string) { parts = append(parts, conclusionPart{Text: s}) }
	metric := func(g dbconnection.BudgetAggregate, field, value string) {
		parts = append(parts, conclusionPart{Text: value, Field: field, Tone: budgetTone(enabled, g, field)})
	}
	rate := func(g dbconnection.BudgetAggregate) {
		if g.Attainment == nil {
			write("预算为零，达成率不适用")
			return
		}
		write("达成率 ")
		metric(g, "attainmentRate", scaledBudgetValue(*g.Attainment)+"%")
	}
	var evidence any
	if pair, ok := group["evidence"].([]dbconnection.BudgetAggregate); ok {
		direction := map[string]string{"up": "上升", "flat": "持平", "down": "下降"}[group["direction"].(string)]
		write(pair[1].Channel + "在 " + pair[0].Period + " 和 " + pair[1].Period + " 的达成率" + direction + "，分别为 ")
		metric(pair[0], "attainmentRate", scaledBudgetValue(*pair[0].Attainment)+"%")
		write(" 和 ")
		metric(pair[1], "attainmentRate", scaledBudgetValue(*pair[1].Attainment)+"%")
		write("。")
		evidence = []body{budgetDataRecord(pair[0]), budgetDataRecord(pair[1])}
	} else {
		g := group["evidence"].(dbconnection.BudgetAggregate)
		if group["kind"] == "largestBudgetGap" {
			write(g.Period + " 缺口最大的渠道为" + g.Channel + "，预算差额为 ")
		} else {
			if group["kind"] == "periodBudgetStatus" {
				write(g.Period + " ")
			}
			write("净收入为 " + scaledBudgetValue(g.Actual) + "，预算差额为 ")
		}
		metric(g, "budgetGap", scaledBudgetValue(g.Gap))
		write("，")
		rate(g)
		write("。")
		evidence = budgetDataRecord(g)
	}
	o := body{"kind": group["kind"], "summary": partsText(parts), "evidence": evidence}
	if hasStyledText(parts) {
		o["summaryParts"] = parts
	}
	return o
}
