package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// 对外 MCP 的使用说明书：每个数据集、分析单元与分析主题各有一份，只写该对象自己的参数、填写方式、调用示例与返回内容，
// 全部取自授权的发行版。没有各对象共用的说明书；工具本身的用法写在工具说明中。

// mcpManualURI 返回一个对象的说明书资源地址。
func mcpManualURI(kind, code string) string { return mcpManualPrefix + kind + "/" + code }

// parseManualURI 从资源地址取出对象。
func parseManualURI(uri string) (mcpTarget, bool) {
	rest, ok := strings.CutPrefix(uri, mcpManualPrefix)
	kind, code, found := strings.Cut(rest, "/")
	return mcpTarget{Kind: kind, Code: code}, ok && found
}

// mcpInstructionObjects 是握手说明中列出的对象数，其余由 list_objects 查看。
const mcpInstructionObjects = 20

// document 由发行版的接口说明填写对象的参数、章节与公开字段。
func (o mcpObject) document(version int, operations []topicAPIOperation) mcpObject {
	first := operations[0]
	o.ServiceVersion, o.parameters, o.constraints = version, first.Parameters, first.Constraints
	if o.Kind == subjectTopic {
		o.sections = first.Sections
	}
	for _, output := range mcpOutputs {
		if slices.ContainsFunc(operations, func(op topicAPIOperation) bool { return op.Output == output }) {
			o.Outputs = append(o.Outputs, output)
		}
	}
	if o.Kind == subjectDataset {
		for _, field := range first.Fields {
			if name, ok := strings.CutPrefix(field.Path, "datasets[].rows[]."); ok {
				o.fields = append(o.fields, topicAPIField{name, field.Type, field.Description})
			}
		}
	}
	return o
}

// mustFill 判断参数是否必须填写：声明为必填且没有默认值。
func mustFill(p body) bool { return p["required"] == true && p["default"] == nil }

// mcpBaseValue 按参数的类型与格式给出单个示例值，优先使用可选值与默认值；不能举例的文字用尖括号占位。
func mcpBaseValue(p body) any {
	format, _ := p["inputFormat"].(string)
	// 可选值与默认值在不同来源中的元素类型不同，统一经 JSON 读取。
	for _, name := range []string{"enum", "default"} {
		var value any
		raw, err := json.Marshal(p[name])
		if err != nil || json.Unmarshal(raw, &value) != nil {
			continue
		}
		if options, ok := value.([]any); ok {
			if len(options) == 0 {
				continue
			}
			value = options[0]
		}
		if _, nested := value.(map[string]any); !nested && value != nil {
			return value
		}
	}
	if low := p["min"]; low != nil {
		if raw, err := json.Marshal(low); err == nil && string(raw) != "null" {
			return low
		}
	}
	pick := func(values map[string]string, other string) string {
		if value := values[format]; value != "" {
			return value
		}
		return other
	}
	switch p["type"] {
	case "integer":
		return 1
	case "decimal":
		return "1.00"
	case "boolean":
		return true
	case "json":
		return body{}
	case "date":
		return pick(map[string]string{"YYYYMMDD": "20260131", "YYYY/MM/DD": "2026/01/31"}, "2026-01-31")
	case "timestamp":
		return pick(map[string]string{"epochSeconds": "1769817600", "epochMilliseconds": "1769817600000"}, "2026-01-31T00:00:00+08:00")
	}
	label, _ := p["label"].(string)
	if label = strings.TrimSpace(label); label == "" {
		label, _ = p["name"].(string)
	}
	return "<" + label + ">"
}

// mcpRange 组成区间示例。上限优先使用声明的最大值，下限是通用示例值时换成更大的值，避免看起来像单个值。
func mcpRange(p body, low any) body {
	high := low
	if raw := mcpJSON(p["max"], ""); raw != "null" {
		high = p["max"]
	} else if next, ok := map[string]any{`1`: 100, `"1.00"`: "100.00", `"2026-01-31"`: "2026-02-28", `"20260131"`: "20260228", `"2026/01/31"`: "2026/02/28",
		`"2026-01-31T00:00:00+08:00"`: "2026-02-28T00:00:00+08:00", `"1769817600"`: "1772236800", `"1769817600000"`: "1772236800000"}[mcpJSON(low, "")]; ok {
		high = next
	}
	return body{"min": low, "max": high}
}

// mcpExampleValue 按参数的形状组成可直接提交的示例值。
func mcpExampleValue(p body) any {
	value := mcpBaseValue(p)
	switch p["shape"] {
	case "list":
		return []any{value}
	case "range":
		return mcpRange(p, value)
	}
	return value
}

// mcpFillText 写出一个参数的填写方式。筛选参数有多种写法，逐一列出。
func mcpFillText(p body) string {
	code := func(value any) string { return "`" + strings.ReplaceAll(mcpJSON(value, ""), "`", "'") + "`" }
	value := mcpBaseValue(p)
	switch p["shape"] {
	case "list":
		return "清单 " + code([]any{value})
	case "range":
		return "区间 " + code(mcpRange(p, value))
	case filterShape:
		text := "等于 " + code(value) + "；任一匹配 " + code([]any{value})
		if kind := p["type"]; kind == "integer" || kind == "decimal" || kind == "date" || kind == "timestamp" {
			text += "；区间 " + code(mcpRange(p, value)) + "，加 `\"exclusiveMax\": true` 不含上限"
		}
		return text
	}
	return code(value)
}

// mcpJSON 编码示例，保留尖括号等字符；indent 为空时写成一行。
func mcpJSON(value any, indent string) string {
	var text strings.Builder
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", indent)
	if err := encoder.Encode(value); err != nil {
		return "null"
	}
	return strings.TrimSpace(text.String())
}

// instructions 是握手时返回的简要说明，客户端通常直接放进模型的上下文，因此只写要点与可用对象。
func (h *publicMCPHandler) instructions(ctx context.Context) string {
	text := "Rule Hub 提供已授权的数据集、分析单元与分析主题。每个对象都有自己的参数和使用说明书，互不通用：" +
		"调用某个对象之前，先用 get_manual 读取该对象的说明书，再用 query_objects 调用。" +
		"query_objects 一次可提交多个对象，每一项的 params 只作用于该项。返回 status=running 的项用 get_results 取回，不要重新提交。"
	objects, err := h.gate.objects(ctx, "")
	if err != nil || len(objects) == 0 {
		return text
	}
	names := []string{}
	for i, o := range objects {
		if i == mcpInstructionObjects {
			names = append(names, fmt.Sprintf("等共 %d 个，用 list_objects 查看全部", len(objects)))
			break
		}
		names = append(names, fmt.Sprintf("%s（%s %s）", o.Name, o.Kind, o.Code))
	}
	return text + "\n当前可用：" + strings.Join(names, "、")
}

// getManual 逐个返回所选对象的说明书，每个对象一段独立内容；不可用的对象说明原因。
func (h *publicMCPHandler) getManual(ctx context.Context, rawArgs json.RawMessage, fail func(error) mcpToolResult) mcpToolResult {
	var input struct {
		Objects []mcpTarget `json:"objects"`
	}
	if err := decodeToolInput(rawArgs, &input); err != nil {
		return fail(err)
	}
	if len(input.Objects) == 0 || len(input.Objects) > mcpMaxCalls {
		return fail(invalid("objects 须包含 1 到 "+strconv.Itoa(mcpMaxCalls)+" 个对象，每个对象有自己的说明书", "objects"))
	}
	if err := h.gate.meter(ctx); err != nil {
		return fail(err)
	}
	result, failed := mcpToolResult{}, 0
	for _, target := range input.Objects {
		text, err := h.objectManual(ctx, target)
		if err != nil {
			p := asProblem(err)
			text = fmt.Sprintf("# %s %s\n\n无法读取说明书：%s（%s）。%s", mcpCell(target.Kind), mcpCell(target.Code), p.Message, p.Code, mcpHint(p))
			failed++
		}
		result.Content = append(result.Content, mcpContentBlock{Type: "text", Text: text})
	}
	result.IsError = failed == len(input.Objects)
	return result
}

// objectManual 生成一个对象的说明书。
func (h *publicMCPHandler) objectManual(ctx context.Context, target mcpTarget) (string, error) {
	key, err := target.key()
	if err != nil {
		return "", err
	}
	object, err := h.gate.describe(ctx, key)
	if err != nil {
		return "", err
	}
	return object.manual(), nil
}

// manuals 列出各对象的说明书资源。
func (h *publicMCPHandler) manuals(ctx context.Context) ([]body, error) {
	objects, err := h.gate.objects(ctx, "")
	if err != nil {
		return nil, err
	}
	out := []body{}
	for _, o := range objects {
		out = append(out, body{"uri": mcpManualURI(o.Kind, o.Code), "name": o.Kind + "/" + o.Code, "title": o.Name + " 使用说明书",
			"description": subjectNames[o.Kind] + "「" + o.Name + "」的参数、填写方式、调用示例与返回内容", "mimeType": "text/markdown"})
	}
	return out, nil
}

// readManual 按资源地址返回说明书，计入调用次数。
func (h *publicMCPHandler) readManual(ctx context.Context, uri string) (string, error) {
	target, ok := parseManualURI(uri)
	if !ok {
		return "", missing()
	}
	if err := h.gate.meter(ctx); err != nil {
		return "", err
	}
	return h.objectManual(ctx, target)
}

// manual 写出对象的说明书：参数、各种内容的调用方法与返回、章节。没有的部分不写。
func (o mcpObject) manual() string {
	w := &strings.Builder{}
	fmt.Fprintf(w, "# %s\n\n%s，发行版 %d。调用时 `kind` 填 `%s`，`code` 填 `%s`。\n\n", mcpCell(o.Name), subjectNames[o.Kind], o.ServiceVersion, o.Kind, o.Code)
	o.writeParameters(w)
	w.WriteString("## 调用方法\n\n")
	for _, output := range o.Outputs {
		o.writeOutput(w, output)
	}
	o.writeSections(w)
	return strings.TrimSpace(w.String()) + "\n"
}

// writeParameters 写出参数表与参数之间的约束。
func (o mcpObject) writeParameters(w *strings.Builder) {
	w.WriteString("## 参数\n\n")
	if len(o.parameters) == 0 {
		w.WriteString("没有参数，`params` 填 `{}`。\n\n")
		return
	}
	titles := map[string]string{}
	for _, section := range o.sections {
		titles[section.Code] = section.Title
	}
	w.WriteString("| 参数 | 类型 | 必填 | 填写方式 | 说明 |\n| --- | --- | --- | --- | --- |\n")
	for _, p := range o.parameters {
		required := "否"
		if mustFill(p) {
			required = "是"
		}
		kind, _ := p["type"].(string)
		if format, _ := p["inputFormat"].(string); format != "" {
			kind += " " + format
		}
		fmt.Fprintf(w, "| `%s` | %s | %s | %s | %s |\n", p["name"], mcpCell(kind), required, strings.ReplaceAll(mcpFillText(p), "|", "\\|"), mcpCell(mcpParameterNote(p, titles)))
	}
	w.WriteString("\n")
	words := map[string]string{"lt": "须小于", "lte": "须小于或等于", "gt": "须大于", "gte": "须大于或等于", "eq": "须等于", "ne": "不能等于", "neq": "不能等于"}
	for _, c := range o.constraints {
		if word := words[c.Operator]; word != "" {
			fmt.Fprintf(w, "- `%s` %s `%s`。\n", c.Left, word, c.Right)
		}
	}
	if slices.ContainsFunc(o.parameters, func(p body) bool { return !mustFill(p) }) {
		w.WriteString("- 选填的参数不需要时直接省略，不要填 `null`。\n")
	}
	w.WriteString("- 只接受上表中的参数，其他名称会被拒绝。\n\n")
}

// example 组成一项调用，填写全部必填参数与 extra 指定的参数。
func (o mcpObject) example(output serviceOutput, extra ...body) body {
	params := body{}
	for _, p := range o.parameters {
		if mustFill(p) {
			params[p["name"].(string)] = mcpExampleValue(p)
		}
	}
	for _, p := range extra {
		params[p["name"].(string)] = mcpExampleValue(p)
	}
	return body{"kind": o.Kind, "code": o.Code, "output": output, "params": params}
}

// writeCall 写出一段工具调用示例。
func writeCall(w *strings.Builder, lead, tool, list string, item body) {
	fmt.Fprintf(w, "%s，调用 `%s`：\n\n```json\n%s\n```\n\n", lead, tool, mcpJSON(body{list: []body{item}}, "  "))
}

// writeOutput 写出一种内容的调用示例、返回内容与后续取用方法。
func (o mcpObject) writeOutput(w *strings.Builder, output serviceOutput) {
	switch output {
	case outputData:
		w.WriteString("### 取得数据\n\n")
		writeCall(w, "示例", "query_objects", "calls", o.example(output))
		// 数据集多为选填的筛选参数，另举一个带条件的示例。
		optional := slices.DeleteFunc(slices.Clone(o.parameters), mustFill)
		if o.Kind == subjectDataset && len(optional) > 0 {
			writeCall(w, "加上筛选条件", "query_objects", "calls", o.example(output, optional[:min(2, len(optional))]...))
		}
		resultID := "<datasets[].resultId>"
		if o.Kind == subjectDataset {
			resultID = datasetResultID
			w.WriteString("返回的 `datasets[0].rows` 是数据行，`total` 是总行数。每行包含以下字段，数值以字符串返回以保持精度：\n\n| 字段 | 类型 | 含义 |\n| --- | --- | --- |\n")
			for _, f := range o.fields {
				fmt.Fprintf(w, "| `%s` | %s | %s |\n", mcpCell(f.Path), mcpCell(f.Type), mcpCell(f.Description))
			}
			fmt.Fprintf(w, "\n一次调用最多匹配 %d 行，超出时增加筛选条件。\n\n", datasetServiceRows)
		} else {
			w.WriteString("返回的 `datasets[]` 是按规则加工后的数据，可能有多份：`name` 是名称，`columns` 说明各列，`rows` 是数据行，`total` 是总行数。数值以字符串返回以保持精度。\n\n")
		}
		page := body{"kind": o.Kind, "code": o.Code, "executionId": "<executionId>", "resultId": resultID, "page": 2}
		writeCall(w, fmt.Sprintf("每页默认 %d 行，用 `pageSize` 调整，最多 %d 行。`totalPages` 大于 1 时，用返回的 `executionId` 读取其他页", defaultResultPageSize, maxResultPageSize), "get_results", "items", page)
	case outputCharts:
		w.WriteString("### 取得图形卡片\n\n")
		writeCall(w, "示例", "query_objects", "calls", o.example(output))
		w.WriteString("返回的 `charts[]` 每项是一张卡片：`title` 是标题，`cardType` 是图形类型，`categories` 与 `series` 是类目和各指标的数值。需要可嵌入网页的卡片时，在该项加 `\"includeHtml\": true`。\n\n")
	case outputConclusions:
		w.WriteString("### 取得结论\n\n")
		writeCall(w, "示例", "query_objects", "calls", o.example(output))
		w.WriteString("返回的 `title` 与 `sections` 是已核对的结论，引用时保留原有的数字与单位。\n\n")
		writeCall(w, "结论需要撰写与核对，可能要几分钟。返回 `running` 时，用其中的 `jobId` 取回", "get_results", "items", body{"kind": o.Kind, "code": o.Code, "jobId": "<jobId>"})
	}
}

// writeSections 写出主题的章节与只调用一个章节的示例。
func (o mcpObject) writeSections(w *strings.Builder) {
	if len(o.sections) == 0 {
		return
	}
	w.WriteString("## 章节\n\n默认使用全部章节。\n\n| 章节 | `sectionCode` | 数据集（`datasetId`） |\n| --- | --- | --- |\n")
	for _, section := range o.sections {
		datasets := []string{}
		for _, d := range section.Datasets {
			datasets = append(datasets, mcpCell(d.Name)+" `"+d.ID+"`")
		}
		fmt.Fprintf(w, "| %s | `%s` | %s |\n", mcpCell(section.Title), section.Code, strings.Join(datasets, "、"))
	}
	w.WriteString("\n")
	// 只作用于其他章节的参数不放进示例。
	section, item := o.sections[0], o.example(o.Outputs[0])
	for _, p := range o.parameters {
		if codes := parameterSections(p); len(codes) > 0 && !slices.Contains(codes, section.Code) {
			delete(item["params"].(body), p["name"].(string))
		}
	}
	item["sectionCode"] = section.Code
	writeCall(w, "只使用其中一个章节时填写 `sectionCode`，还可以用 `datasetId` 只使用该章节的一个数据集。例如「"+mcpCell(section.Title)+"」", "query_objects", "calls", item)
}

// parameterSections 返回参数适用的章节，空表示全部章节。
func parameterSections(p body) []string {
	codes, _ := p["sectionCodes"].([]string)
	return codes
}

// mcpParameterNote 合并参数的名称、说明、默认值、可选值与适用章节。
func mcpParameterNote(p body, titles map[string]string) string {
	notes := []string{}
	label, _ := p["label"].(string)
	description, _ := p["description"].(string)
	if p["shape"] == filterShape {
		// 通用的筛选写法已在「填写方式」中按该字段的类型列出。
		description = "按此字段筛选"
	}
	for _, text := range []string{label, description} {
		if text = strings.TrimSuffix(strings.TrimSpace(text), "。"); text != "" && text != p["name"] && !slices.Contains(notes, text) {
			notes = append(notes, text)
		}
	}
	for _, item := range [][2]string{{"default", "默认"}, {"enum", "可选值"}, {"min", "最小"}, {"max", "最大"}} {
		if value := p[item[0]]; value != nil {
			if text := mcpJSON(value, ""); text != "null" {
				notes = append(notes, item[1]+" "+text)
			}
		}
	}
	if codes := parameterSections(p); len(codes) > 0 {
		names := []string{}
		for _, code := range codes {
			if title := titles[code]; title != "" {
				code = title
			}
			names = append(names, code)
		}
		notes = append(notes, "只作用于章节 "+strings.Join(names, "、"))
	}
	return strings.Join(notes, "；")
}

// mcpCell 去掉会破坏 Markdown 表格与标题的字符。名称与说明由业务人员填写，不能影响说明书的结构。
func mcpCell(text string) string {
	return strings.NewReplacer("|", "\\|", "\r", " ", "\n", " ", "`", "'").Replace(strings.TrimSpace(text))
}

// mcpAccess 返回一份 API Key 的 MCP 接入信息与可用对象；target 不为空时返回该对象的说明书，供管理员查看并交给调用方。
func (s *Server) mcpAccess(rq *request, keyID string, target *mcpTarget) (any, int, error) {
	ctx := rq.r.Context()
	key, err := scanAPIKey(s.store.db.QueryRow(ctx, "SELECT "+apiKeyColumns+" FROM rulehub_api_keys WHERE key_id=$1", keyID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, missing()
	}
	if err != nil {
		return nil, 0, err
	}
	if !key.active() {
		return nil, 0, issue(http.StatusConflict, "API_KEY_REVOKED", "凭据已撤销，不能再接入", "")
	}
	handler := &publicMCPHandler{gate: &mcpKeyGate{server: s, key: key}}
	if target != nil {
		manual, err := handler.objectManual(ctx, *target)
		if err != nil {
			return nil, 0, err
		}
		return body{"kind": target.Kind, "code": target.Code, "manual": manual}, http.StatusOK, nil
	}
	objects, err := handler.gate.objects(ctx, "")
	if err != nil {
		return nil, 0, err
	}
	tools := []body{}
	for _, tool := range handler.tools() {
		tools = append(tools, body{"name": tool.Name, "title": tool.Annotations["title"]})
	}
	return body{"endpoint": mcpPublicPath, "shared": key.MCPShared, "iamConfigured": s.haierIAM != nil, "objects": objects, "tools": tools}, http.StatusOK, nil
}

// shareMCP 指定或取消对外 MCP 使用的授权。指定新的一份时，原来的一份同时停用。
func (s *Server) shareMCP(rq *request, keyID string, shared bool) (any, int, error) {
	ctx := rq.r.Context()
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	// 串行化并发的指定操作，始终只有一份生效。
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('rulehub_mcp_shared'))"); err != nil {
		return nil, 0, err
	}
	if shared {
		if _, err := tx.Exec(ctx, "UPDATE rulehub_api_keys SET mcp_shared=false WHERE mcp_shared AND key_id<>$1", keyID); err != nil {
			return nil, 0, err
		}
	}
	key, err := scanAPIKey(tx.QueryRow(ctx, "UPDATE rulehub_api_keys SET mcp_shared=$2 WHERE key_id=$1 RETURNING "+apiKeyColumns, keyID, shared))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, missing()
	}
	if err != nil {
		return nil, 0, err
	}
	if shared && !key.active() {
		return nil, 0, issue(http.StatusConflict, "API_KEY_REVOKED", "凭据已撤销，不能再接入", "")
	}
	action := "apiKey.mcp.disable"
	if shared {
		action = "apiKey.mcp.enable"
	}
	for _, scope := range slices.Compact(slices.Sorted(maps.Values(key.Topics))) {
		if _, err := tx.Exec(ctx, `INSERT INTO rulehub_audit_events(scope_id,request_id,actor,action,object_code,occurred_at) VALUES($1,$2,$3,$4,$5,now())`,
			scope, rq.id, rq.account.user, action, key.ID); err != nil {
			return nil, 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	return key, http.StatusOK, nil
}
