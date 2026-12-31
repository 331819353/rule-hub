package platform

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// 智能体提交的结论偶尔与工具声明的类型不完全一致：表格单元格写成数字、要点写成单个字符串、整段 sections 被
// 编码成字符串、引用写成 "d1.3"。这些都能无损还原，不应让整份结论因解析失败反复退回直至用完提交次数。
// 这里只调整形状，不改动内容；无法识别的引用直接丢弃，与平台对无效引用的处理一致。

// citationText 匹配写成文字的引用：d1.3、p1#2、p1 第 2 行。
var citationText = regexp.MustCompile(`^\s*([dp]\d+)\s*[.#:：]?\s*(?:第\s*)?(\d+)\s*行?\s*$`)

// parseSectionTexts 还原被逐项编码成字符串的板块：["{\"heading\":…}"] 或一个字符串里写了多个板块。
// 只接受能完整解析成对象的文字，任何一项不能还原就整体放弃，由调用方指出是第几项，不猜测也不丢内容。
func parseSectionTexts(items []any) (out []any, ok bool) {
	found := false
	for _, item := range items {
		text, isText := item.(string)
		if !isText {
			out = append(out, item)
			continue
		}
		text = strings.TrimSpace(text)
		if !strings.HasPrefix(text, "[") {
			text = "[" + text + "]"
		}
		var parsed []any
		if decodeNumbers([]byte(text), &parsed) != nil || len(parsed) == 0 {
			return nil, false
		}
		for _, value := range parsed {
			if _, isSection := value.(map[string]any); !isSection {
				return nil, false
			}
		}
		out, found = append(out, parsed...), true
	}
	return out, found
}

// submissionShapeFeedback 说明提交参数为什么无法读取。板块写成文字时指明是第几项，笼统的格式说明会让模型原样重交。
func submissionShapeFeedback(raw json.RawMessage) string {
	const shape = "请按 { title, sections, references?, tones? } 格式提交有效 JSON。"
	var args map[string]any
	if decodeNumbers(raw, &args) != nil {
		return shape
	}
	sections, _ := args["sections"].([]any)
	for i, section := range sections {
		if _, ok := section.(map[string]any); !ok {
			return fmt.Sprintf("sections 的第 %d 项不是板块对象（写成了文字，或其中的 JSON 不完整）。每一项须直接写成对象，不要加引号或转成字符串，"+
				"例如 {\"heading\":\"标题\",\"designBasis\":\"设计思路原文\",\"layout\":\"bullets\",\"items\":[\"第一条\"]}。%s", i+1, shape)
		}
	}
	return shape
}

// normalizeSubmission 把提交参数整理成声明的形状；不是 JSON 对象时原样返回，由调用方报告错误。
// rowCitations 为真时 references 是 {dataset,row}（单元结论），否则是证据编号（主题结论）。
func normalizeSubmission(raw json.RawMessage, rowCitations bool) json.RawMessage {
	var args map[string]any
	if decodeNumbers(raw, &args) != nil || args == nil {
		return raw
	}
	changed := false
	text := func(v any) any {
		switch x := v.(type) {
		case string:
			return x
		case json.Number:
			changed = true
			return x.String()
		case bool:
			changed = true
			return strconv.FormatBool(x)
		case nil:
			changed = true
			return ""
		}
		return v
	}
	// 列表参数被编码成字符串时还原；单个值按一项处理。
	list := func(v any) []any {
		if s, ok := v.(string); ok {
			var parsed []any
			if trimmed := strings.TrimSpace(s); strings.HasPrefix(trimmed, "[") && decodeNumbers([]byte(trimmed), &parsed) == nil {
				changed = true
				return parsed
			}
		}
		items, ok := v.([]any)
		if !ok && v != nil {
			changed = true
			return []any{v}
		}
		return items
	}
	texts := func(v any) []any {
		items := list(v)
		for i := range items {
			items[i] = text(items[i])
		}
		return items
	}
	args["title"] = text(args["title"])
	if sections, ok := args["sections"]; ok {
		items := list(sections)
		if parsed, ok := parseSectionTexts(items); ok {
			items, changed = parsed, true
		}
		for _, item := range items {
			section, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if liftSectionContent(section) {
				changed = true
			}
			section["heading"] = text(section["heading"])
			if _, ok := section["items"]; ok {
				section["items"] = texts(section["items"])
			}
			columns := texts(section["columns"])
			if _, ok := section["columns"]; ok {
				section["columns"] = columns
			}
			if _, ok := section["rows"]; !ok {
				continue
			}
			rows := list(section["rows"])
			for i, row := range rows {
				// 以列名为键的行按列顺序展开。
				if cells, ok := row.(map[string]any); ok {
					changed = true
					ordered := make([]any, len(columns))
					for j, column := range columns {
						name, _ := column.(string)
						ordered[j] = text(cells[stripConclusionInlineHTML(name)])
					}
					rows[i] = ordered
					continue
				}
				rows[i] = texts(row)
			}
			section["rows"] = rows
		}
		args["sections"] = items
	}
	if refs, ok := args["references"]; ok {
		kept := []any{}
		for _, ref := range list(refs) {
			switch x := ref.(type) {
			case string:
				if !rowCitations {
					kept = append(kept, x)
				} else if m := citationText.FindStringSubmatch(x); m != nil {
					changed = true
					kept = append(kept, body{"dataset": m[1], "row": json.Number(m[2])})
				} else {
					changed = true
				}
			case map[string]any:
				dataset, isText := x["dataset"].(string)
				row, err := strconv.Atoi(strings.TrimSpace(scalarText(x["row"])))
				if rowCitations && isText && err == nil {
					if _, number := x["row"].(json.Number); !number {
						changed = true
					}
					kept = append(kept, body{"dataset": dataset, "row": row})
				} else {
					changed = true
				}
			default:
				changed = true
			}
		}
		args["references"] = kept
	}
	if tones, ok := args["tones"]; ok {
		kept := map[string]any{}
		if values, ok := tones.(map[string]any); ok {
			for path, tone := range values {
				if _, ok := tone.(string); ok {
					kept[path] = tone
				}
			}
			changed = changed || len(kept) != len(values)
		} else {
			changed = true
		}
		args["tones"] = kept
	}
	if !changed {
		return raw
	}
	fixed, err := json.Marshal(args)
	if err != nil {
		return raw
	}
	slog.Info("conclusion submission reshaped", "bytes", len(raw))
	return fixed
}

// scalarText 返回数字或文字标量的文本。
func scalarText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	}
	return ""
}

// decodeNumbers 解码 JSON 并保留数字原文，金额不经过浮点数。
func decodeNumbers(raw []byte, dst any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	return decoder.Decode(dst)
}

// unquoteLists 还原被整体加上引号的列表。模型有时把 recipes、steps 等数组写成一段 JSON 文字，内容本身有效，
// 逐次退回只会耗尽轮次。keys 是应为数组的字段，逐层查找；文字不是有效的 JSON 数组时保持原样，由后续解码报错。
func unquoteLists(raw []byte, keys ...string) []byte {
	var root any
	if decodeNumbers(raw, &root) != nil {
		return raw
	}
	changed := false
	var visit func(v any)
	visit = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, item := range x {
				if text, ok := item.(string); ok && slices.Contains(keys, k) {
					var list []any
					if text = strings.TrimSpace(text); strings.HasPrefix(text, "[") && json.Valid([]byte(text)) && decodeNumbers([]byte(text), &list) == nil {
						x[k], item, changed = list, list, true
					}
				}
				visit(item)
			}
		case []any:
			for _, item := range x {
				visit(item)
			}
		}
	}
	visit(root)
	if !changed {
		return raw
	}
	out, err := json.Marshal(root)
	if err != nil {
		return raw
	}
	return out
}

// conclusionTableIssue 在补空格与截断列之前校验提交。标量列表会被规范成许多单列行，
// 无法从中可靠恢复每个对象的完整数据。历史快照中这一错位已被填成整片破折号，同样不能发布。
// 允许合法的单列、个别空值和零值。整张表没有可用的指标时，请改为说明数据缺口。
func conclusionTableIssue(sections []topicConclusionBlock) string {
	for i, section := range sections {
		if section.Layout != "table" || len(section.Rows) == 0 {
			continue
		}
		width := len(section.Columns)
		if width == 0 || len(nonBlankStyled(section.Columns, 12)) != width {
			return fmt.Sprintf("第 %d 个板块的表头应有 1 至 12 个非空列名：layout 为 table 时须同时填写 columns 与 rows，请核对后重新提交。", section.position(i)+1)
		}
		hasValue := false
		for j, row := range section.Rows {
			if len(row) != width {
				return fmt.Sprintf("第 %d 个板块的表格第 %d 行有 %d 格，表头有 %d 列。请按最终结果重新提交完整的二维数组，每个对象一行，与表头逐列对应。", section.position(i)+1, j+1, len(row), width)
			}
			for _, cell := range row[1:] {
				switch strings.TrimSpace(stripConclusionInlineHTML(cell)) {
				case "", "-", "—", "–":
				default:
					hasValue = true
				}
			}
		}
		if width > 1 && !hasValue {
			return fmt.Sprintf("第 %d 个板块的表格仅首列有内容。请按最终结果重新提交完整的二维数组，每个对象一行；确无数据时改用文字说明。", section.position(i)+1)
		}
	}
	return ""
}

// normalizePolish 整理润色结果：样式规则末尾「其余不标注」之类没有任何样式的条目去掉。
// 渲染按顺序取第一条命中的规则，排在前面的空样式条目用来豁免部分对象，有实际作用，仍退回由润色者改写条件。
func normalizePolish(raw json.RawMessage) json.RawMessage {
	var args map[string]any
	if decodeNumbers(raw, &args) != nil || args == nil {
		return raw
	}
	changed := false
	for _, key := range []string{"logicCards", "styleCards"} {
		cards, _ := args[key].([]any)
		for _, item := range cards {
			card, _ := item.(map[string]any)
			renders, _ := card["renders"].([]any)
			for len(renders) > 1 && emptyRender(renders[len(renders)-1]) {
				renders = renders[:len(renders)-1]
				card["renders"], changed = renders, true
			}
		}
	}
	if !changed {
		return raw
	}
	out, err := json.Marshal(args)
	if err != nil {
		return raw
	}
	return out
}

// emptyRender 判断一条渲染规则是否没有设置任何样式。
func emptyRender(v any) bool {
	r, ok := v.(map[string]any)
	if !ok {
		return false
	}
	bold, _ := r["bold"].(bool)
	return !bold && strings.TrimSpace(scalarText(r["color"])) == "" && strings.TrimSpace(scalarText(r["badge"])) == ""
}

// leadingJSON 取出文字开头的完整 JSON 值。模型偶尔在末尾多写括号或引号，这类多余符号可以忽略；
// 之后还有其他内容时不猜测，返回 false。
func leadingJSON(text string) (json.RawMessage, bool) {
	decoder := json.NewDecoder(strings.NewReader(text))
	var value json.RawMessage
	if decoder.Decode(&value) != nil {
		return nil, false
	}
	rest := text[decoder.InputOffset():]
	return value, strings.Trim(rest, " \t\r\n]}\",") == ""
}

// decodeEncodedArguments 还原被编码成字符串的列表与对象参数。只处理工具声明为 array 或 object 的顶层参数，
// 声明为文字的参数即使内容像 JSON 也保持原样。在 MCP 入口统一处理，各技能不必分别容错。
func decodeEncodedArguments(raw json.RawMessage, schema body) json.RawMessage {
	properties, _ := schema["properties"].(body)
	var args map[string]json.RawMessage
	if len(properties) == 0 || json.Unmarshal(raw, &args) != nil {
		return raw
	}
	changed := false
	for key, value := range args {
		property, _ := properties[key].(body)
		opening := map[any]string{"array": "[", "object": "{"}[property["type"]]
		var text string
		if opening == "" || json.Unmarshal(value, &text) != nil {
			continue
		}
		if text = strings.TrimSpace(text); !strings.HasPrefix(text, opening) {
			continue
		}
		if value, ok := leadingJSON(text); ok {
			args[key], changed = value, true
		}
	}
	if !changed {
		return raw
	}
	out, err := json.Marshal(args)
	if err != nil {
		return raw
	}
	return out
}
