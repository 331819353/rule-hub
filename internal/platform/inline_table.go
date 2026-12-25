package platform

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// 智能体有时把 <table> 或 Markdown 表格写进段落与要点。行内净化只保留文字，标签去掉后相邻单元格会连成一个数字，
// 既无法核对出处，也无法阅读。这里在核对之前把它们改成正式的表格板块；表格前后的文字保留原来的版式与次序。
// 不能可靠还原的表格（合并单元格、缺少表头等）说明原因后退回，不猜测内容。
//
// 拆出的表格仍属于原板块：同一板块的各部分 SplitFrom 相同，章节数量、标题与依据按原板块核对。
// 草稿保存拆分之前的内容，智能体再次修改时，板块序号与原文片段都和它自己提交的一致。

const maxTableColumns = 12

var (
	// tableMarkup 匹配表格的结构标签。
	tableMarkup = regexp.MustCompile(`(?i)<(/?)(table|thead|tbody|tfoot|tr|th|td|caption|colgroup|col)(?:\s[^<>]*)?/?>`)
	// markdownRule 匹配 Markdown 表头与数据之间的分隔行，至少两列。
	markdownRule = regexp.MustCompile(`^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)+\|?\s*$`)
	// bareNumber 匹配只有数字的单元格，用来识别没有表头的首行。
	bareNumber = regexp.MustCompile(`^[-+]?\d[\d,]*(\.\d+)?%?$`)
)

// inlinePart 是一段文字拆出的一部分：普通文字，或一张表格（Columns 非空）。
type inlinePart struct {
	Text    string
	Columns []string
	Rows    [][]string
}

// position 返回板块在智能体提交内容中的下标（从 0 开始），用于反馈中的序号；没有拆分时就是 index。
func (b topicConclusionBlock) position(index int) int {
	if b.SplitFrom > 0 {
		return b.SplitFrom - 1
	}
	return index
}

// continues 判断 sections[i] 是否与前一项同属一个板块。
func continues(sections []topicConclusionBlock, i int) bool {
	return i > 0 && sections[i].SplitFrom > 0 && sections[i].SplitFrom == sections[i-1].SplitFrom
}

// wholeSections 把拆开的各部分合回原板块，供核对章节使用；owner 给出每一项所属板块的下标。
// 合并后只要有文字就按文字板块处理，否则保持表格。
func wholeSections(sections []topicConclusionBlock) (whole []topicConclusionBlock, owner []int) {
	for i, b := range sections {
		if !continues(sections, i) {
			whole = append(whole, b)
		} else if last := &whole[len(whole)-1]; b.Layout != "table" {
			last.Layout = b.Layout
			last.Items = append(slices.Clone(last.Items), b.Items...)
		}
		owner = append(owner, len(whole)-1)
	}
	return whole, owner
}

// sectionsFull 判断加入 next 后板块数量是否超过上限；同一板块的后续部分不另计。
func sectionsFull(sections []topicConclusionBlock, next topicConclusionBlock, limit int) bool {
	whole, _ := wholeSections(append(slices.Clone(sections), next))
	return len(whole) > limit
}

// expandInlineTables 把提交内容中写在文字里的表格改成表格板块，并同步 tones 的路径。
// problems 逐条说明无法转换的表格及原因，对应内容保持原样。没有表格时原样返回。
func expandInlineTables(raw json.RawMessage) (expanded json.RawMessage, problems []string) {
	var args map[string]any
	if decodeNumbers(raw, &args) != nil || args == nil {
		return raw, nil
	}
	sections, _ := args["sections"].([]any)
	var out []any
	moved := map[string]string{} // 原路径 → 新路径，只记录位置有变化的文字
	converted, changed := 0, false
	for i, value := range sections {
		section, ok := value.(map[string]any)
		if !ok {
			out = append(out, value)
			continue
		}
		// 这一标记只由平台填写。
		if _, ok := section["splitFrom"]; ok {
			delete(section, "splitFrom")
			changed = true
		}
		for _, place := range misplacedTables(section) {
			problems = append(problems, fmt.Sprintf("第 %d 个板块的%s里写了表格，这里只能写文字：请把表格移到该板块的 items，单独占一条", i+1, place))
		}
		parts, found, issues := splitSection(section, i, len(out), moved)
		for _, issue := range issues {
			problems = append(problems, fmt.Sprintf("第 %d 个板块的%s", i+1, issue))
		}
		if found == 0 {
			// 声明为表格却只写了文字的板块会因没有数据行而整块消失，改按段落保留。
			items, _ := section["items"].([]any)
			rows, _ := section["rows"].([]any)
			if section["layout"] == "table" && len(rows) == 0 && len(items) > 0 {
				section["layout"], changed = "paragraphs", true
			}
			parts = []any{section}
		}
		converted += found
		out = append(out, parts...)
		for k := range parts {
			parts[k].(map[string]any)["splitFrom"] = i + 1
		}
	}
	if converted == 0 {
		if !changed && len(problems) == 0 {
			return raw, nil
		}
		for _, value := range out {
			if section, ok := value.(map[string]any); ok {
				delete(section, "splitFrom")
			}
		}
	} else if tones, ok := args["tones"].(map[string]any); ok {
		args["tones"] = moveTones(tones, sections, out, moved)
	}
	args["sections"] = out
	next, err := json.Marshal(args)
	if err != nil {
		return raw, problems
	}
	if converted > 0 {
		slog.Info("inline tables converted", "tables", converted, "sections", len(sections), "blocks", len(out))
	}
	return next, problems
}

// inlineTableFeedback 是表格无法转换时的退回说明。
func inlineTableFeedback(problems []string) string {
	return "正文中的表格无法转换成正式表格，结论暂不交付：\n- " + strings.Join(problems, "\n- ") +
		"\n请改正这些表格，仍放在原来的板块：写成完整的 <table>，首行用 th 写一层表头，每个对象一行、每格一个值，与表头逐列对应，不合并单元格。板块只有表格时，也可以把 layout 改为 table，填写 columns 与 rows。不要为表格另加板块。"
}

// misplacedTables 列出标题、表头与单元格中误写的表格所在位置。
func misplacedTables(section map[string]any) (places []string) {
	has := func(v any) bool { text, _ := v.(string); return tableMarkup.MatchString(text) }
	if has(section["heading"]) {
		places = append(places, "标题")
	}
	if columns, _ := section["columns"].([]any); slices.ContainsFunc(columns, has) {
		places = append(places, "表头")
	}
	rows, _ := section["rows"].([]any)
	if slices.ContainsFunc(rows, func(row any) bool { cells, _ := row.([]any); return slices.ContainsFunc(cells, has) }) {
		places = append(places, "单元格")
	}
	return places
}

// splitSection 把一个板块按文字与表格拆开，base 是第一部分在结果中的下标。found 是转换的表格数，为 0 时忽略 parts。
// 标题与设计依据留在第一部分。
func splitSection(section map[string]any, index, base int, moved map[string]string) (parts []any, found int, problems []string) {
	layout, _ := section["layout"].(string)
	if layout == "table" {
		// 声明为表格却把内容写进 items：转换后以其中的表格为准，文字按段落展示。
		layout = "paragraphs"
	}
	var texts []any
	flush := func() {
		if len(texts) > 0 {
			parts = append(parts, map[string]any{"heading": "", "layout": layout, "items": texts})
			texts = nil
		}
	}
	keep := func(text string) { texts = append(texts, text) }
	items, _ := section["items"].([]any)
	for _, group := range markdownGroups(items) {
		text := group.text
		pieces, issue := splitInlineTables(text)
		if issue != "" {
			problems = append(problems, fmt.Sprintf("第 %d 条%s", group.first+1, issue))
		}
		if len(pieces) == 0 {
			// 没有表格的条目只移动位置。
			moved[fmt.Sprintf("/sections/%d/items/%d", index, group.first)] = fmt.Sprintf("/sections/%d/items/%d", base+len(parts), len(texts))
			keep(text)
			continue
		}
		for _, piece := range pieces {
			if len(piece.Columns) == 0 {
				keep(piece.Text)
				continue
			}
			flush()
			found++
			parts = append(parts, map[string]any{"heading": "", "layout": "table", "columns": piece.Columns, "rows": piece.Rows})
		}
	}
	flush()
	if len(parts) > 0 {
		first := parts[0].(map[string]any)
		for _, key := range []string{"heading", "designBasis"} {
			if section[key] != nil {
				first[key] = section[key]
			}
		}
	}
	return parts, found, problems
}

// moveTones 按拆分后的位置改写语气样式的路径；已转成表格的条目没有对应的整段样式，去掉。
func moveTones(tones map[string]any, before, after []any, moved map[string]string) map[string]any {
	first := map[int]int{} // 原板块下标 → 拆分后第一部分的下标
	count := map[int]int{}
	for at, value := range after {
		if section, ok := value.(map[string]any); ok {
			from, _ := section["splitFrom"].(int)
			if _, ok := first[from-1]; !ok {
				first[from-1] = at
			}
			count[from-1]++
		}
	}
	out := map[string]any{}
	for path, tone := range tones {
		rest, ok := strings.CutPrefix(path, "/sections/")
		index, tail, _ := strings.Cut(rest, "/")
		from, err := strconv.Atoi(index)
		at, known := first[from]
		switch {
		case !ok || err != nil:
			out[path] = tone
		case !known || from >= len(before):
		case tail == "heading" || count[from] == 1 && !strings.HasPrefix(tail, "items/"):
			out[fmt.Sprintf("/sections/%d/%s", at, tail)] = tone
		case moved[path] != "":
			out[moved[path]] = tone
		}
	}
	return out
}

// textGroup 是一条文字；逐行拆成多条的 Markdown 表格合为一条，first 是第一行所在条目的下标。
type textGroup struct {
	text  string
	first int
}

// markdownGroups 把连续以竖线开头的条目合成一条，其他条目保持原样。只有其中含分隔行时才视为表格。
func markdownGroups(items []any) (groups []textGroup) {
	text := func(i int) string { s, _ := items[i].(string); return s }
	barred := func(i int) bool { return strings.HasPrefix(strings.TrimSpace(text(i)), "|") }
	for i := 0; i < len(items); i++ {
		end, ruled := i+1, false
		if barred(i) {
			for ; end < len(items) && barred(end); end++ {
				ruled = ruled || markdownRule.MatchString(text(end))
			}
		}
		if !ruled {
			groups = append(groups, textGroup{text: text(i), first: i})
			continue
		}
		var lines []string
		for k := i; k < end; k++ {
			lines = append(lines, text(k))
		}
		groups = append(groups, textGroup{text: strings.Join(lines, "\n"), first: i})
		i = end - 1
	}
	return groups
}

// splitInlineTables 把一条文字拆成文字与表格。没有表格时返回空；无法转换时返回原因，整条保持原样。
func splitInlineTables(text string) (parts []inlinePart, problem string) {
	addText := func(s string) {
		if strings.TrimSpace(stripConclusionInlineHTML(s)) != "" {
			parts = append(parts, inlinePart{Text: strings.TrimSpace(s)})
		}
	}
	tags := tableMarkup.FindAllStringSubmatchIndex(text, -1)
	if len(tags) == 0 {
		return splitMarkdownTables(text)
	}
	rest, open := 0, -1
	for _, tag := range tags {
		if name := strings.ToLower(text[tag[4]:tag[5]]); name != "table" {
			if open < 0 {
				return nil, "有表格的行或单元格标签，但没有写在完整的 <table>…</table> 里"
			}
			continue
		}
		switch closing := tag[2] != tag[3]; {
		case !closing && open >= 0:
			return nil, "的表格里又嵌套了表格"
		case !closing:
			addText(text[rest:tag[0]])
			open = tag[1]
		case open < 0:
			return nil, "有多余的 </table>，找不到对应的 <table>"
		default:
			table, caption, reason := parseHTMLTable(text[open:tag[0]])
			if reason != "" {
				return nil, "的表格" + reason
			}
			addText(caption)
			parts = append(parts, table)
			rest, open = tag[1], -1
		}
	}
	if open >= 0 {
		return nil, "的表格没有写完：缺少 </table>"
	}
	addText(text[rest:])
	return parts, ""
}

// tableRow 是解析中的一行。
type tableRow struct {
	cells  []string
	header bool // 位于 thead，或全部是 th
}

// parseHTMLTable 解析 <table> 之内的内容，单元格保留原有的行内样式。reason 说明不能转换的原因。
func parseHTMLTable(inner string) (table inlinePart, caption, reason string) {
	var rows []tableRow
	var current *tableRow
	inHead, cellStart, captionStart, headers := false, -1, -1, 0
	closeCell := func(end int) {
		if cellStart >= 0 && current != nil {
			current.cells = append(current.cells, strings.TrimSpace(inner[cellStart:end]))
		}
		cellStart = -1
	}
	closeRow := func(end int) {
		closeCell(end)
		if current != nil && len(current.cells) > 0 {
			current.header = inHead || headers == len(current.cells)
			rows = append(rows, *current)
		}
		current, headers = nil, 0
	}
	// 省略结束标签是合法写法：新的单元格、行或分组开始时结束前一个。
	for _, tag := range tableMarkup.FindAllStringSubmatchIndex(inner, -1) {
		closing := tag[2] != tag[3]
		switch name := strings.ToLower(inner[tag[4]:tag[5]]); name {
		case "caption":
			if closing && captionStart >= 0 {
				caption, captionStart = inner[captionStart:tag[0]], -1
			} else if !closing {
				captionStart = tag[1]
			}
		case "thead", "tbody", "tfoot":
			closeRow(tag[0])
			inHead = name == "thead" && !closing
		case "tr":
			closeRow(tag[0])
			if !closing {
				current = &tableRow{}
			}
		case "td", "th":
			closeCell(tag[0])
			if closing {
				continue
			}
			attributes := parseTagAttributes(strings.TrimRight(inner[tag[5]:tag[1]], "/>"))
			for _, span := range []string{"colspan", "rowspan"} {
				if n := strings.TrimSpace(attributes[span]); n != "" && n != "1" {
					return table, "", "合并了单元格（" + span + "=" + n + "），无法确定每格对应哪一列：请不要合并，每格都写出内容"
				}
			}
			if current == nil {
				current = &tableRow{}
			}
			if name == "th" {
				headers++
			}
			cellStart = tag[1]
		}
	}
	closeRow(len(inner))
	table, reason = assembleTable(rows)
	return table, caption, reason
}

// assembleTable 以首行为表头组成表格，并核对每行的格数。
func assembleTable(rows []tableRow) (table inlinePart, reason string) {
	if len(rows) == 0 {
		return table, "没有任何内容"
	}
	head := rows[0]
	plain := func(cell string) string { return strings.TrimSpace(stripConclusionInlineHTML(cell)) }
	if !head.header && slices.ContainsFunc(head.cells, func(cell string) bool { return bareNumber.MatchString(plain(cell)) }) {
		return table, "没有表头，首行就是数据：请补上每一列的名称"
	}
	for i, cell := range head.cells {
		if plain(cell) == "" {
			return table, fmt.Sprintf("第 %d 列没有列名：请补上", i+1)
		}
	}
	if len(head.cells) > maxTableColumns {
		return table, fmt.Sprintf("有 %d 列，最多 %d 列：请只保留需要的列，或拆成多张表格", len(head.cells), maxTableColumns)
	}
	if len(rows) == 1 {
		return table, "只有表头，没有数据行"
	}
	table.Columns = head.cells
	for i, row := range rows[1:] {
		if row.header && len(row.cells) > 1 {
			return inlinePart{}, "有多层表头：请合成一行，例如把「收入」与「本月」写成「本月收入」"
		}
		if len(row.cells) != len(head.cells) {
			return inlinePart{}, fmt.Sprintf("第 %d 行数据有 %d 格，表头有 %d 列：请逐列对应，没有数据的格子写「—」", i+1, len(row.cells), len(head.cells))
		}
		table.Rows = append(table.Rows, row.cells)
	}
	return table, ""
}

// splitMarkdownTables 拆出 Markdown 表格：分隔行之前一行是表头，之后连续含竖线的行是数据。
func splitMarkdownTables(text string) (parts []inlinePart, problem string) {
	if !strings.Contains(text, "|") {
		return nil, ""
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	addText := func(from, to int) {
		if s := strings.TrimSpace(strings.Join(lines[from:to], "\n")); s != "" {
			parts = append(parts, inlinePart{Text: s})
		}
	}
	rest, found := 0, false
	for i := 1; i < len(lines); i++ {
		if !markdownRule.MatchString(lines[i]) || i-1 < rest || !strings.Contains(lines[i-1], "|") {
			continue
		}
		rows := []tableRow{{cells: markdownCells(lines[i-1]), header: true}}
		end := i + 1
		for ; end < len(lines) && strings.Contains(lines[end], "|"); end++ {
			rows = append(rows, tableRow{cells: markdownCells(lines[end])})
		}
		table, reason := assembleTable(rows)
		if reason != "" {
			return nil, "的表格" + reason
		}
		addText(rest, i-1)
		parts = append(parts, table)
		rest, i, found = end, end, true
	}
	if !found {
		return nil, ""
	}
	addText(rest, len(lines))
	return parts, ""
}

// markdownCells 拆分一行 Markdown 单元格，还原转义的竖线。
func markdownCells(line string) []string {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "|")
	if strings.HasSuffix(line, "|") && !strings.HasSuffix(line, `\|`) {
		line = strings.TrimSuffix(line, "|")
	}
	var cells []string
	var cell strings.Builder
	for i := 0; i < len(line); i++ {
		switch {
		case line[i] == '\\' && i+1 < len(line) && line[i+1] == '|':
			cell.WriteByte('|')
			i++
		case line[i] == '|':
			cells = append(cells, strings.TrimSpace(cell.String()))
			cell.Reset()
		default:
			cell.WriteByte(line[i])
		}
	}
	return append(cells, strings.TrimSpace(cell.String()))
}
