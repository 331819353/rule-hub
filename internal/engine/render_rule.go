package engine

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// 样式渲染规则作用的对象：整行或某个字段（单元格）。
const (
	RenderRow   = "row"
	RenderField = "field"
)

// RenderColors 是渲染规则可用的颜色，与结论中的安全行内样式对应。
var RenderColors = map[string]string{
	"red":    "#d93025",
	"orange": "#e8710a",
	"yellow": "#b58105",
	"green":  "#067647",
	"blue":   "#1a73e8",
	"gray":   "#596579",
}

// MaxCardRenders 限制一张渲染卡片的条件样式数量。
const MaxCardRenders = 12

// RenderRule 是样式渲染规则的结构化写法：数据行满足条件时，对整行或某个字段套用颜色、加粗或标签。
// 条件与作用字段使用数据集字段字典中的字段名；平台在结论输出时据此确定性套用样式，
// 并核对智能体写出的结论表格是否按规则标注。同一张卡片内按顺序取第一个命中的规则。
type RenderRule struct {
	// DatasetID 是条件字段所属的数据集；为空时适用于卡片的全部数据集。
	DatasetID   string               `json:"datasetId,omitempty"`
	Description string               `json:"description,omitempty"`
	Conditions  []AssertionCondition `json:"conditions,omitempty"`
	Match       string               `json:"match,omitempty"`
	Target      string               `json:"target"`
	Field       string               `json:"field,omitempty"`
	Color       string               `json:"color,omitempty"`
	Bold        bool                 `json:"bold,omitempty"`
	Badge       string               `json:"badge,omitempty"`
}

// Valid 检查渲染规则的结构：作用对象明确、至少有一种样式、颜色在调色板内、条件运算符可用。
// 字段是否存在由平台按字段字典另行核对。
func (r RenderRule) Valid() bool {
	switch r.Target {
	case RenderRow:
		if r.Field != "" {
			return false
		}
	case RenderField:
		if strings.TrimSpace(r.Field) == "" {
			return false
		}
	default:
		return false
	}
	if r.Color == "" && !r.Bold && r.Badge == "" {
		return false
	}
	if _, ok := RenderColors[r.Color]; r.Color != "" && !ok {
		return false
	}
	if utf8.RuneCountInString(r.Badge) > 12 || len(r.Description) > 600 || len(r.Conditions) > MaxAssertionConditions {
		return false
	}
	if !slices.Contains([]string{"", "all", "any"}, r.Match) {
		return false
	}
	for _, c := range r.Conditions {
		if strings.TrimSpace(c.Field) == "" || !slices.Contains(assertionOps, c.Op) {
			return false
		}
	}
	return true
}

// validRenders 只允许渲染卡片携带渲染规则，渲染卡片至少有一条，且数据集在卡片范围内。
func (card RuleCard) validRenders() bool {
	if card.Category != CardRender {
		return len(card.Renders) == 0
	}
	if len(card.Renders) == 0 || len(card.Renders) > MaxCardRenders {
		return false
	}
	for _, r := range card.Renders {
		if !r.Valid() || r.DatasetID != "" && !card.AppliesToDataset(r.DatasetID) {
			return false
		}
	}
	return true
}

// Rendered 判断这张卡片完全由平台在结论输出时套用：渲染卡片且带结构化渲染规则。
func (card RuleCard) Rendered() bool {
	return card.Category == CardRender && len(card.Renders) > 0
}
