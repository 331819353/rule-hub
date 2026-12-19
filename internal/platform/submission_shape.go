package platform

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
)

// 智能体提交的结论偶尔与工具声明的类型不完全一致：表格单元格写成数字、要点写成单个字符串、整段 sections 被
// 编码成字符串、引用写成 "d1.3"。这些都能无损还原，不应让整份结论因解析失败反复退回直至用完提交次数。
// 这里只调整形状，不改动内容；无法识别的引用直接丢弃，与平台对无效引用的处理一致。

// citationText 匹配写成文字的引用：d1.3、p1#2、p1 第 2 行。
var citationText = regexp.MustCompile(`^\s*([dp]\d+)\s*[.#:：]?\s*(?:第\s*)?(\d+)\s*行?\s*$`)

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
		for _, item := range items {
			section, ok := item.(map[string]any)
			if !ok {
				continue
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
