package platform

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

// renderRuleSet 是一张样式渲染卡片在某个数据集上生效的条件样式，按卡片内顺序取第一个命中的规则。
type renderRuleSet struct {
	Ref   string // 卡片编号（S1、L2…），用于核验反馈
	Title string
	Rules []engine.RenderRule
}

// renderSetsFor 取出适用于数据集 datasetID 的样式渲染卡片。逻辑卡片编号 L1…、样式卡片 S1…，
// 与单元分析上下文中的编号一致；规则写明了其他数据集时不适用。
func renderSetsFor(opt engine.RuleOptimization, datasetID string) []renderRuleSet {
	var sets []renderRuleSet
	for g, group := range [][]engine.RuleCard{opt.LogicCards, opt.StyleCards} {
		for i, card := range group {
			if !card.Rendered() || datasetID != "" && !card.AppliesToDataset(datasetID) {
				continue
			}
			set := renderRuleSet{Ref: []string{"L", "S"}[g] + strconv.Itoa(i+1), Title: card.Title}
			for _, r := range card.Renders {
				if r.DatasetID == "" || datasetID == "" || r.DatasetID == datasetID {
					set.Rules = append(set.Rules, r)
				}
			}
			if len(set.Rules) > 0 {
				sets = append(sets, set)
			}
		}
	}
	return sets
}

// renderMatches 判断一行数据是否满足渲染规则的条件；没有条件的规则匹配全部行。
// 行以字段名为键，缺少条件字段时视为不满足。
func renderMatches(r engine.RenderRule, row map[string]any) bool {
	if len(r.Conditions) == 0 {
		return true
	}
	anyMatch := r.Match == "any"
	for _, c := range r.Conditions {
		value, ok := row[c.Field]
		hit := ok && matchMCPFilter(value, c.Op, c.Value)
		if anyMatch && hit {
			return true
		}
		if !anyMatch && !hit {
			return false
		}
	}
	return !anyMatch
}

// renderTargets 计算一行数据命中的样式：每张卡片按顺序取第一条命中规则，整行样式与字段样式分开；
// 多张卡片作用于同一对象时以先列出的卡片为准。
func renderTargets(sets []renderRuleSet, row map[string]any) (rowStyle *engine.RenderRule, fields map[string]engine.RenderRule) {
	fields = map[string]engine.RenderRule{}
	for _, set := range sets {
		seen := map[string]bool{}
		for _, r := range set.Rules {
			key := r.Target + "\x00" + r.Field
			if seen[key] || !renderMatches(r, row) {
				continue
			}
			seen[key] = true
			switch r.Target {
			case engine.RenderRow:
				if rowStyle == nil {
					rule := r
					rowStyle = &rule
				}
			case engine.RenderField:
				if _, taken := fields[r.Field]; !taken {
					fields[r.Field] = r
				}
			}
		}
	}
	return rowStyle, fields
}

// renderBadgeClass 是标签的安全样式类，按颜色取语义色调。
func renderBadgeClass(color string) string {
	switch color {
	case "red":
		return "badge critical"
	case "orange", "yellow":
		return "badge warning"
	case "green":
		return "badge met"
	case "blue":
		return "badge info"
	}
	return "badge muted"
}

// styledCell 把单元格文字转为安全行内 HTML：先转义文字，再按规则套用颜色与加粗，标签附在文字后。
func styledCell(text string, r *engine.RenderRule, badge bool) string {
	escaped := escapeInlineHTMLText(text)
	if r == nil {
		return escaped
	}
	var style []string
	if hex := engine.RenderColors[r.Color]; hex != "" {
		style = append(style, "color:"+hex)
	}
	if r.Bold {
		style = append(style, "font-weight:bold")
	}
	if len(style) > 0 && escaped != "" {
		escaped = `<span style="` + strings.Join(style, ";") + `">` + escaped + "</span>"
	}
	if badge && r.Badge != "" {
		escaped += ` <span class="` + renderBadgeClass(r.Color) + `">` + escapeInlineHTMLText(r.Badge) + "</span>"
	}
	return escaped
}

// renderDetailRows 按样式渲染规则输出明细表单元格。条件与作用字段按列的业务名称或编号匹配；
// 整行样式作用于每个单元格，标签只附在首列；字段样式优先于整行样式。没有规则时只做转义。
func renderDetailRows(columns []engine.RelColumn, rows [][]string, raw [][]any, sets []renderRuleSet) [][]string {
	out := make([][]string, len(rows))
	for i, cells := range rows {
		row := map[string]any{}
		for j, c := range columns {
			if j < len(raw[i]) {
				row[c.Name] = raw[i][j]
				row[c.ID] = raw[i][j]
			}
		}
		rowStyle, fields := renderTargets(sets, row)
		styled := make([]string, len(cells))
		for j, text := range cells {
			var rule *engine.RenderRule
			if f, ok := fields[columns[j].Name]; ok {
				rule = &f
			} else if f, ok := fields[columns[j].ID]; ok {
				rule = &f
			} else {
				rule = rowStyle
			}
			styled[j] = styledCell(text, rule, rule != rowStyle || j == 0)
		}
		out[i] = styled
	}
	return out
}

var (
	cssColorPattern  = regexp.MustCompile(`(?i)color\s*:\s*([^;"']+)`)
	cssClassPattern  = regexp.MustCompile(`(?i)class\s*=\s*"([^"]*)"`)
	boldMarkPattern  = regexp.MustCompile(`(?i)<(strong|b)[\s>]|font-weight\s*:\s*(bold|[6-9]00)`)
	hexColorPattern  = regexp.MustCompile(`^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)
	namedRenderColor = map[string]string{
		"red": "red", "crimson": "red", "darkred": "red", "maroon": "red",
		"orange": "orange", "coral": "orange", "yellow": "yellow", "gold": "yellow",
		"green": "green", "darkgreen": "green", "olive": "green", "teal": "green",
		"blue": "blue", "navy": "blue", "darkblue": "blue", "cyan": "blue",
		"gray": "gray", "grey": "gray",
	}
	classRenderColor = map[string]string{"critical": "red", "below": "red", "warning": "orange", "met": "green", "info": "blue", "muted": "gray"}
)

// hexRenderColor 按色相把十六进制颜色归入调色板；低饱和度归为灰色。
func hexRenderColor(hex string) string {
	h := strings.TrimPrefix(hex, "#")
	if len(h) == 3 {
		h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
	}
	v, err := strconv.ParseUint(h, 16, 32)
	if err != nil {
		return ""
	}
	r, g, b := float64(v>>16&0xff)/255, float64(v>>8&0xff)/255, float64(v&0xff)/255
	mx, mn := max(r, g, b), min(r, g, b)
	if mx-mn < 0.15 {
		return "gray"
	}
	var hue float64
	switch mx {
	case r:
		hue = 60 * (g - b) / (mx - mn)
	case g:
		hue = 60*(b-r)/(mx-mn) + 120
	default:
		hue = 60*(r-g)/(mx-mn) + 240
	}
	if hue < 0 {
		hue += 360
	}
	switch {
	case hue < 18 || hue >= 330:
		return "red"
	case hue < 38:
		return "orange"
	case hue < 70:
		return "yellow"
	case hue < 170:
		return "green"
	case hue < 270:
		return "blue"
	}
	return "red"
}

// cellRenderColors 读出单元格 HTML 中出现的颜色（行内样式与语义样式类），归入调色板名称。
func cellRenderColors(cell string) map[string]bool {
	out := map[string]bool{}
	for _, m := range cssColorPattern.FindAllStringSubmatch(cell, -1) {
		v := strings.ToLower(strings.TrimSpace(m[1]))
		if hexColorPattern.MatchString(v) {
			out[hexRenderColor(v)] = true
		} else if c := namedRenderColor[v]; c != "" {
			out[c] = true
		}
	}
	for _, m := range cssClassPattern.FindAllStringSubmatch(cell, -1) {
		for _, cls := range strings.Fields(m[1]) {
			if c := classRenderColor[cls]; c != "" {
				out[c] = true
			}
		}
	}
	return out
}

// colorShown 判断单元格是否显示了期望颜色；橙色与黄色在行内样式中常被混用，视为相符。
func colorShown(colors map[string]bool, want string) bool {
	if colors[want] {
		return true
	}
	return (want == "orange" || want == "yellow") && (colors["orange"] || colors["yellow"])
}

// cellMeetsRender 判断单元格是否按规则标注：颜色、加粗与标签文字均须出现。
func cellMeetsRender(cell string, r engine.RenderRule) bool {
	if r.Color != "" && !colorShown(cellRenderColors(cell), r.Color) {
		return false
	}
	if r.Bold && !boldMarkPattern.MatchString(cell) {
		return false
	}
	return r.Badge == "" || strings.Contains(stripConclusionInlineHTML(cell), r.Badge)
}

// renderCheckIssue 是一处未按样式渲染规则标注的表格单元。
type renderCheckIssue struct {
	Ref     string
	Message string
}

// checkConclusionRenders 核对结论表格是否按样式渲染规则标注。只核对列中包含全部条件字段（以及作用字段）
// 的表格：按表格中的取值判断每行应命中的样式，再检查对应单元格（整行时任一单元格）是否带有该样式。
// aliases 把字段名映射到它可能使用的表头（字段名与业务标签）。每张卡片至多报告 3 处。
func checkConclusionRenders(report *topicConclusionReport, sets []renderRuleSet, aliases map[string][]string) []renderCheckIssue {
	if report == nil {
		return nil
	}
	var issues []renderCheckIssue
	for _, set := range sets {
		reported := 0
		for _, block := range report.Sections {
			if block.Layout != "table" || len(block.Columns) == 0 {
				continue
			}
			index := map[string]int{}
			for j, col := range block.Columns {
				header := strings.TrimSpace(stripConclusionInlineHTML(col))
				for field, names := range aliases {
					for _, n := range append([]string{field}, names...) {
						if n != "" && header == n {
							index[field] = j
						}
					}
				}
			}
			// 一张卡片只核对包含它引用的全部字段（条件字段与作用字段）的表格；「其余」这类无条件规则
			// 随卡片一起适用。卡片不引用任何字段时（例如全部行标色）无法判断表格是否相关，不核对。
			referenced := 0
			usable := set.Rules
			for _, r := range set.Rules {
				names := []string{}
				for _, c := range r.Conditions {
					names = append(names, c.Field)
				}
				if r.Target == engine.RenderField {
					names = append(names, r.Field)
				}
				for _, n := range names {
					referenced++
					if !hasColumn(index, n) {
						usable = nil
					}
				}
			}
			if referenced == 0 || len(usable) == 0 {
				continue
			}
			for i, cells := range block.Rows {
				row := map[string]any{}
				for field, j := range index {
					if j < len(cells) {
						row[field] = strings.TrimSpace(strings.ReplaceAll(stripConclusionInlineHTML(cells[j]), ",", ""))
					}
				}
				rowStyle, fields := renderTargets([]renderRuleSet{{Rules: usable}}, row)
				var misses []engine.RenderRule
				if rowStyle != nil && !anyCellMeets(cells, *rowStyle) {
					misses = append(misses, *rowStyle)
				}
				for field, r := range fields {
					if j := index[field]; j < len(cells) && !cellMeetsRender(cells[j], r) {
						misses = append(misses, r)
					}
				}
				for _, r := range misses {
					if reported >= 3 {
						break
					}
					reported++
					issues = append(issues, renderCheckIssue{Ref: set.Ref, Message: fmt.Sprintf("表格「%s」第 %d 行（%s）应按 %s「%s」%s", block.Heading, i+1,
						truncateRunes(stripConclusionInlineHTML(firstCell(cells)), 40), set.Ref, set.Title, renderEffect(r))})
				}
			}
		}
	}
	return issues
}

// hasColumn 判断字段在表格中有对应列。
func hasColumn(index map[string]int, field string) bool {
	_, ok := index[field]
	return ok
}

// anyCellMeets 判断整行样式至少落在该行的一个单元格上。
func anyCellMeets(cells []string, r engine.RenderRule) bool {
	for _, c := range cells {
		if cellMeetsRender(c, r) {
			return true
		}
	}
	return false
}

// firstCell 返回行的首个单元格，用于在反馈中指认这一行。
func firstCell(cells []string) string {
	if len(cells) == 0 {
		return ""
	}
	return cells[0]
}

// renderColorNames 是调色板颜色的中文名称，用于反馈。
var renderColorNames = map[string]string{"red": "红色", "orange": "橙色", "yellow": "黄色", "green": "绿色", "blue": "蓝色", "gray": "灰色"}

// renderEffect 用业务语言描述一条渲染规则要求的样式。
func renderEffect(r engine.RenderRule) string {
	var parts []string
	target := "整行"
	if r.Target == engine.RenderField {
		target = "「" + r.Field + "」"
	}
	if r.Color != "" {
		parts = append(parts, "标为"+renderColorNames[r.Color])
	}
	if r.Bold {
		parts = append(parts, "加粗")
	}
	if r.Badge != "" {
		parts = append(parts, "加标签「"+r.Badge+"」")
	}
	text := target + strings.Join(parts, "、")
	if r.Description != "" {
		text += "（" + r.Description + "）"
	}
	if hex := engine.RenderColors[r.Color]; hex != "" {
		text += "，请用安全行内 HTML 标注，例如 <span style=\"color:" + hex + "\">取值</span>"
	}
	return text
}
