package platform

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
)

// 结论被退回时，问题通常只有一两处，而重写整份结论的输出量与首次撰写相同，是运行变慢的主要原因之一。
// 平台保留最近一次被退回的提交，智能体只交要改的部分（edits），由平台合并成完整结论后照常执行全部核对，
// 因此核对的范围与标准不变，只减少重复输出。单元结论与主题结论共用。

// editGuide 附在退回说明之后，告诉智能体怎样只改局部。
const editGuide = "\n\n上次提交的内容已保留，不要重写整份结论，只提交要改的部分：用 edits 逐条给出，改文字写 {\"find\":\"原文片段\",\"replace\":\"新文字\"}，" +
	"改一个板块写 {\"section\":板块序号,\"items\":[…]}（表格写 columns 与 rows，补充或更正设计依据写 designBasis），没有给出的字段沿用原板块，删除板块写 {\"section\":板块序号,\"remove\":true}。同时 title 照填，sections 与 references 填空数组 []，表示沿用上次的内容。没有列出的内容保持不变；references、context 有改动时才给出新值。"

// submissionStore 保存一个会话最近一次被退回的提交，自带锁，可被并发的工具请求安全读写。各分组阶段同时撰写，须各用一份。
// 为 nil 时不保留草稿，退回后仍须提交完整结论。
type submissionStore struct {
	mu  sync.Mutex
	raw json.RawMessage
}

// load 返回保存的草稿，没有时为空。
func (d *submissionStore) load() json.RawMessage {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.raw
}

// save 更新草稿。
func (d *submissionStore) save(raw json.RawMessage) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.raw = raw
}

// submissionEdit 是一处局部修改：给出 Find 时替换文字，否则按 Section 重写、追加或删除整个板块。
type submissionEdit struct {
	Find    string `json:"find"`
	Replace string `json:"replace"`
	All     bool   `json:"all"`
	// Section 是从 1 开始的板块序号，以修改前的顺序为准；与 Find 同时给出时只在该板块内查找。
	Section int  `json:"section"`
	Remove  bool `json:"remove"`
	// Content 是要写入板块的字段，字段名与 sections 的一项相同，直接写在本条修改中。
	Content map[string]any `json:"-"`
}

// UnmarshalJSON 读取一条修改，并收集其中的板块字段。板块字段不另设外层名称：参数中若出现 sections 没有的名称，
// 模型会在首次撰写时误用到 sections，使板块变成空的。模型自行包了一层 content 时同样接受。
func (e *submissionEdit) UnmarshalJSON(raw []byte) error {
	type plain submissionEdit
	if err := json.Unmarshal(raw, (*plain)(e)); err != nil {
		return err
	}
	var fields map[string]any
	if err := decodeNumbers(raw, &fields); err != nil {
		return err
	}
	liftSectionContent(fields)
	for _, key := range sectionFields {
		if value, ok := fields[key]; ok && value != nil {
			if e.Content == nil {
				e.Content = map[string]any{}
			}
			e.Content[key] = value
		}
	}
	return nil
}

// sectionFields 是一个板块可以包含的字段。
var sectionFields = []string{"heading", "designBasis", "layout", "items", "columns", "rows"}

// liftSectionContent 把误写在 content 里的正文还原到板块自身的字段，已有的字段不覆盖。返回是否有改动。
func liftSectionContent(section map[string]any) bool {
	content, ok := section["content"]
	if !ok {
		return false
	}
	delete(section, "content")
	missing := func(key string) bool {
		list, isList := section[key].([]any)
		return section[key] == nil || section[key] == "" || isList && len(list) == 0
	}
	switch x := content.(type) {
	case map[string]any:
		for _, key := range sectionFields {
			if x[key] != nil && missing(key) {
				section[key] = x[key]
			}
		}
	case string:
		if strings.TrimSpace(x) != "" && missing("items") {
			section["items"] = []any{x}
		}
	case []any:
		if len(x) > 0 && missing("items") && section["layout"] != "table" {
			section["items"] = x
		}
	}
	return true
}

// submissionEditsSchema 是提交工具中 edits 参数的声明。
func submissionEditsSchema() body {
	return body{
		"type":        "array",
		"description": "仅在提交被退回后使用：只写要改的部分，此时 sections 与 references 填空数组，其余内容沿用上次提交",
		"items": body{"type": "object", "properties": body{
			"find":        body{"type": "string", "description": "上次提交中的原文片段，逐字照抄，须足以唯一定位"},
			"replace":     body{"type": "string", "description": "替换后的文字，可含安全行内 HTML；删去片段时填空字符串"},
			"all":         body{"type": "boolean", "description": "片段出现多次且都要替换时填 true"},
			"section":     body{"type": "integer", "minimum": 1, "description": "板块序号（从 1 开始，按上次提交的顺序）；填最后一个序号加 1 并给出板块字段表示追加"},
			"heading":     body{"type": "string", "description": "修改该板块的标题"},
			"designBasis": body{"type": "string", "description": "补充或更正该板块的设计依据：要求它的设计思路原文片段或标题，逐字照抄"},
			"layout":      body{"type": "string", "enum": []string{"paragraphs", "bullets", "table"}, "description": "修改该板块的形式；追加板块时必填"},
			"items":       body{"type": "array", "items": body{"type": "string"}, "description": "重写该板块的全部条目"},
			"columns":     body{"type": "array", "items": body{"type": "string"}, "description": "重写该板块的表头"},
			"rows":        body{"type": "array", "items": body{"type": "array", "items": body{"type": "string"}}, "description": "重写该板块的全部数据行"},
			"remove":      body{"type": "boolean", "description": "删除该板块"},
		}},
	}
}

// mergeSubmission 把局部提交合并到上次被退回的提交，返回完整的提交参数。带有 sections 的提交是完整结论，原样返回。
// problem 非空时说明哪些修改无法套用；lenient 为真（最后一次提交）时跳过这些修改，避免因此丢失整份结论。
func mergeSubmission(raw, draft json.RawMessage, lenient bool) (merged json.RawMessage, problem string) {
	var args map[string]any
	if decodeNumbers(raw, &args) != nil || args == nil {
		return raw, ""
	}
	if sections, ok := args["sections"].([]any); ok && len(sections) > 0 {
		return raw, ""
	}
	if text, ok := args["sections"].(string); ok && strings.TrimSpace(text) != "" {
		return raw, "" // 被编码成字符串的 sections 由 normalizeSubmission 还原。
	}
	if len(draft) == 0 {
		if args["edits"] != nil {
			return nil, "还没有可修改的提交，请给出完整的 title、sections 与 references。"
		}
		return raw, ""
	}
	var input struct {
		Edits []submissionEdit `json:"edits"`
	}
	if err := json.Unmarshal(raw, &input); err != nil && !lenient {
		return nil, "edits 格式错误：" + err.Error() + "。每一项写 find 与 replace，或 section 与要改的板块字段。"
	}
	var next map[string]any
	if decodeNumbers(draft, &next) != nil {
		return raw, ""
	}
	previousTitle, _ := next["title"].(string)
	title, _ := args["title"].(string)
	// 标题每次都会随提交给出。修改前后的标题不同时，针对旧标题的替换已经由新标题完成，不必再套用。
	input.Edits = slices.DeleteFunc(input.Edits, func(e submissionEdit) bool {
		return e.Find != "" && e.Section == 0 && title != "" && title != previousTitle && strings.Contains(previousTitle, e.Find) &&
			!strings.Contains(submissionBody(next), e.Find)
	})
	for key, value := range args {
		// 空字符串与空数组只是为了满足必填声明，表示沿用上次的内容。
		if list, ok := value.([]any); ok && len(list) == 0 {
			continue
		}
		if key != "edits" && key != "sections" && value != nil && value != "" {
			next[key] = value
		}
	}
	problems := applySubmissionEdits(next, input.Edits)
	if len(problems) > 0 && !lenient {
		return nil, "以下修改无法套用，本次提交没有生效：\n- " + strings.Join(problems, "\n- ") + "\n请更正后重新提交全部 edits。"
	}
	// 按「找不到依据则删除」逐个删除，可能把板块删光；此时说明原因，否则只会得到「没有可输出的内容」，看不出错在删除。
	if left, _ := next["sections"].([]any); len(left) == 0 && len(input.Edits) > 0 && !lenient {
		return nil, "这些修改会删去全部板块，本次提交没有生效，上次提交的内容仍然保留。结论至少要有一个板块：请保留回答设计思路的板块，" +
			"用 {\"section\":板块序号,\"designBasis\":\"设计思路中的原文\"} 更正它的依据，不要删除。"
	}
	out, err := json.Marshal(next)
	if err != nil {
		return raw, ""
	}
	return out, ""
}

// submissionBody 拼接各板块的全部文字，用于判断片段是否出现在标题以外的地方。
func submissionBody(args map[string]any) string {
	var b strings.Builder
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			b.WriteString(x + "\n")
		case []any:
			for _, item := range x {
				walk(item)
			}
		case map[string]any:
			for _, item := range x {
				walk(item)
			}
		}
	}
	walk(args["sections"])
	return b.String()
}

// applySubmissionEdits 就地修改提交内容，返回无法套用的修改。先替换文字，再重写板块，最后删除板块，
// 使所有序号都以修改前的顺序为准。
func applySubmissionEdits(args map[string]any, edits []submissionEdit) (problems []string) {
	sections, _ := args["sections"].([]any)
	original := len(sections)
	var removed []int
	for i, e := range edits {
		label := fmt.Sprintf("第 %d 条", i+1)
		switch {
		case e.Section < 0 || e.Section > original+1 || e.Section == original+1 && e.Content == nil:
			problems = append(problems, fmt.Sprintf("%s：没有第 %d 个板块，上次提交共 %d 个", label, e.Section, original))
		case e.Find != "":
			if problem := replaceSubmissionText(args, sections, e); problem != "" {
				problems = append(problems, label+"："+problem)
			}
		case e.Section == 0 || !e.Remove && e.Content == nil:
			problems = append(problems, label+"：请写 find 与 replace，或 section 与要改的板块字段（heading、designBasis、items，或 columns 与 rows）、remove")
		case e.Remove:
			removed = append(removed, e.Section-1)
		}
	}
	for _, e := range edits {
		if e.Find != "" || e.Content == nil || e.Remove || e.Section < 1 || e.Section > original+1 {
			continue
		}
		if e.Section == original+1 {
			sections = append(sections, e.Content)
		} else {
			// 没有给出的字段沿用原板块，例如只重写数据行时保留表头与依据。
			section, ok := sections[e.Section-1].(map[string]any)
			if !ok {
				sections[e.Section-1] = e.Content
				continue
			}
			for key, value := range e.Content {
				section[key] = value
			}
		}
	}
	slices.Sort(removed)
	removed = slices.Compact(removed)
	for _, at := range slices.Backward(removed) {
		sections = slices.Delete(sections, at, at+1)
	}
	if len(removed) > 0 {
		// 语气样式按位置标注，删除板块后其后的位置全部错开，不再沿用。
		if tones, ok := args["tones"].(map[string]any); ok {
			for path := range tones {
				var at int
				if n, _ := fmt.Sscanf(path, "/sections/%d", &at); n == 1 && at >= removed[0] {
					delete(tones, path)
				}
			}
		}
	}
	args["sections"] = sections
	return problems
}

// replaceSubmissionText 在标题与各板块的文字中替换片段。出现多处而没有说明全部替换时不猜测，返回原因。
// 设计依据（designBasis）不展示，只在展示文字中找不到片段时才查找它：依据常与标题同文，一并计数会把原本唯一的片段判成多处，
// 全部替换时还会改坏依据。
func replaceSubmissionText(args map[string]any, sections []any, e submissionEdit) string {
	found, basis := 0, false
	// visit 遍历所有可展示的文字；write 为假时只计数，确认唯一后才改动。
	visit := func(write bool) {
		text := func(v any) any {
			s, ok := v.(string)
			if !ok || !strings.Contains(s, e.Find) {
				return v
			}
			if !write {
				found += strings.Count(s, e.Find)
				return v
			}
			return strings.ReplaceAll(s, e.Find, e.Replace)
		}
		list := func(v any) {
			items, _ := v.([]any)
			for i := range items {
				items[i] = text(items[i])
			}
		}
		if e.Section == 0 && !basis {
			args["title"] = text(args["title"])
		}
		for i, item := range sections {
			section, ok := item.(map[string]any)
			if !ok || e.Section > 0 && i != e.Section-1 {
				continue
			}
			if basis {
				if section["designBasis"] != nil {
					section["designBasis"] = text(section["designBasis"])
				}
				continue
			}
			if section["heading"] != nil {
				section["heading"] = text(section["heading"])
			}
			list(section["items"])
			list(section["columns"])
			rows, _ := section["rows"].([]any)
			for _, row := range rows {
				list(row)
			}
		}
	}
	visit(false)
	if found == 0 {
		basis = true
		visit(false)
	}
	switch {
	case found == 0:
		problem := "上次提交中没有「" + truncateRunes(e.Find, 60) + "」，请逐字照抄原文（含行内 HTML）"
		if near := nearestSubmissionText(args, sections, e); near != "" {
			problem += "。最接近的原文是「" + truncateRunes(near, 160) + "」：find 写这里现有的文字，replace 写改后的文字"
		}
		return problem
	case found > 1 && !e.All:
		return fmt.Sprintf("「%s」出现 %d 次，请照抄更长的片段、用 section 指明板块，或填 all=true 全部替换", truncateRunes(e.Find, 60), found)
	}
	visit(true)
	return ""
}

// nearestOverlap 是认定两段文字指同一处所需的最少连续相同字数。
const nearestOverlap = 6

// nearestSubmissionText 找出与 find 连续相同字数最多的一段展示文字。模型常把改后的文字当作原文填进 find，
// 只说「没有这段文字」时会原样重交；直接给出现有原文即可照抄。没有足够接近的文字时返回空文本。
func nearestSubmissionText(args map[string]any, sections []any, e submissionEdit) string {
	find := []rune(truncateRunes(e.Find, 200))
	best, most := "", nearestOverlap-1
	consider := func(v any) {
		text, _ := v.(string)
		row := make([]int, len(find)+1)
		for _, r := range text {
			// 从后往前更新，row[j] 是以当前字与 find 第 j 字结尾的连续相同字数。
			for j := len(find); j > 0; j-- {
				if find[j-1] != r {
					row[j] = 0
				} else if row[j] = row[j-1] + 1; row[j] > most {
					best, most = text, row[j]
				}
			}
		}
	}
	each := func(v any) {
		items, _ := v.([]any)
		for _, item := range items {
			consider(item)
		}
	}
	if e.Section == 0 {
		consider(args["title"])
	}
	for i, item := range sections {
		section, ok := item.(map[string]any)
		if !ok || e.Section > 0 && i != e.Section-1 {
			continue
		}
		consider(section["heading"])
		each(section["items"])
		rows, _ := section["rows"].([]any)
		for _, row := range rows {
			each(row)
		}
	}
	return best
}

// submissionDraft 从被退回的提交中取出可供局部修改的草稿；内容残缺、无法作为修改基础时返回 nil。
func submissionDraft(args json.RawMessage) json.RawMessage {
	var next map[string]any
	if decodeNumbers(args, &next) != nil {
		return nil
	}
	sections, _ := next["sections"].([]any)
	if len(sections) == 0 || slices.ContainsFunc(sections, func(v any) bool { _, ok := v.(map[string]any); return !ok }) {
		return nil
	}
	// 是否为最后一次提交由平台逐次给出，不随草稿保留。
	delete(next, "platformFinalSubmission")
	delete(next, "edits")
	out, err := json.Marshal(next)
	if err != nil {
		return nil
	}
	return out
}

// submitWithEdits 合并局部修改后执行 submit。被退回时更新草稿 store 并附上局部修改的写法。
func submitWithEdits(raw json.RawMessage, rowCitations bool, store *submissionStore, submit func(json.RawMessage) mcpToolResult) mcpToolResult {
	var flags struct {
		Final bool `json:"platformFinalSubmission"`
	}
	_ = json.Unmarshal(raw, &flags)
	var kept json.RawMessage
	if store != nil {
		kept = store.load()
	}
	merged, problem := mergeSubmission(raw, kept, flags.Final)
	if problem != "" {
		return mcpToolError(body{"accepted": false, "errors": []string{problem}, "feedback": problem})
	}
	merged = normalizeSubmission(merged, rowCitations)
	// 草稿保留拆分之前的内容，使后续修改的板块序号与原文片段都和智能体提交的一致。
	expanded, problems := expandInlineTables(merged)
	var result mcpToolResult
	if len(problems) > 0 && !flags.Final {
		feedback := inlineTableFeedback(problems)
		result = mcpToolError(body{"accepted": false, "errors": problems, "feedback": feedback})
	} else {
		// 最后一次提交不因表格格式丢失整份结论：无法转换的表格按文字交付，各格以空格分开。
		result = submit(expanded)
	}
	if !result.IsError {
		return result
	}
	draft := submissionDraft(merged)
	if draft == nil || store == nil {
		return result
	}
	store.save(draft)
	if out, ok := result.StructuredContent.(body); ok {
		if feedback, ok := out["feedback"].(string); ok {
			out["feedback"] = feedback + editGuide
			return mcpToolError(out)
		}
	}
	return result
}
