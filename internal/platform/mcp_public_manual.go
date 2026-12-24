package platform

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"errors"
	"github.com/jackc/pgx/v5"
)

// 对外 MCP 的使用说明书：固定的用法写在 mcp_public_manual.md，对象清单、参数与示例按凭据的授权生成，
// 因此智能体照着示例即可调用，不必猜测编码与参数名称。

//go:embed mcp_public_manual.md
var mcpManualText string

// mcpManualDetails 是说明书中逐个列出参数的对象数，超出的只列名称，由 describe_objects 查看。
const mcpManualDetails = 20

// document 由发行版的接口说明填写对象的参数、章节、公开字段与示例。
func (o mcpObject) document(version int, operations []topicAPIOperation) mcpObject {
	first := operations[0]
	o.ServiceVersion, o.Parameters = version, first.Parameters
	if len(first.Constraints) > 0 {
		o.Constraints = first.Constraints
	}
	if o.Kind == subjectTopic {
		o.Sections = first.Sections
	}
	for _, output := range mcpOutputs {
		for _, op := range operations {
			if op.Output == output {
				o.Outputs = append(o.Outputs, output)
			}
		}
	}
	if o.Kind == subjectDataset {
		for _, field := range first.Fields {
			if name, ok := strings.CutPrefix(field.Path, "datasets[].rows[]."); ok {
				o.Fields = append(o.Fields, topicAPIField{name, field.Type, field.Description})
			}
		}
	}
	params := body{}
	for _, p := range o.Parameters {
		if p["required"] == true && p["default"] == nil {
			params[p["name"].(string)] = mcpExampleValue(p)
		}
	}
	o.Example = body{"kind": o.Kind, "code": o.Code, "output": o.Outputs[0], "params": params}
	return o
}

// mcpExampleValue 按参数的类型与格式给出示例值，优先使用可选值。
func mcpExampleValue(p body) any {
	var value any
	format, _ := p["inputFormat"].(string)
	switch p["type"] {
	case "integer":
		value = 1
	case "decimal":
		value = "1.00"
	case "boolean":
		value = true
	case "date":
		value = map[string]string{"YYYYMMDD": "20260131", "YYYY/MM/DD": "2026/01/31"}[format]
		if value == "" {
			value = "2026-01-31"
		}
	case "timestamp":
		value = map[string]string{"epochSeconds": "1769817600", "epochMilliseconds": "1769817600000"}[format]
		if value == "" {
			value = "2026-01-31T00:00:00+08:00"
		}
	default:
		value = "<" + p["name"].(string) + ">"
	}
	if low, ok := p["min"]; ok && low != nil {
		value = low
	}
	// 可选值在不同来源中的元素类型不同，统一经 JSON 读取。
	if raw, err := json.Marshal(p["enum"]); err == nil {
		var options []any
		if json.Unmarshal(raw, &options) == nil && len(options) > 0 {
			value = options[0]
		}
	}
	switch p["shape"] {
	case "list":
		return []any{value}
	case "range":
		return body{"min": value, "max": value}
	}
	return value
}

// instructions 是握手时返回的简要说明，客户端通常直接放进模型的上下文，因此只写要点与可用对象。
func (h *publicMCPHandler) instructions(ctx context.Context) string {
	text := "Rule Hub 提供已授权的数据集、分析单元与分析主题。先用 list_objects 查看可用对象，用 describe_objects 查看各对象的参数，再用 query_objects 调用。" +
		"query_objects 一次可提交多个对象，每一项的 params 只作用于该项，各对象分别填写自己的参数。" +
		"返回 status=running 的项用 get_results 取回，不要重新提交。完整说明与示例见工具 get_manual 或资源 " + mcpManualURI + "。"
	objects, err := h.gate.objects(ctx, "")
	if err != nil || len(objects) == 0 {
		return text
	}
	names := []string{}
	for i, o := range objects {
		if i == mcpManualDetails {
			names = append(names, fmt.Sprintf("等共 %d 个", len(objects)))
			break
		}
		names = append(names, fmt.Sprintf("%s（%s %s）", o.Name, o.Kind, o.Code))
	}
	return text + "\n当前可用：" + strings.Join(names, "、")
}

// manual 返回说明书全文，计入调用次数。
func (h *publicMCPHandler) manual(ctx context.Context) (string, error) {
	if err := h.gate.meter(ctx); err != nil {
		return "", err
	}
	return h.renderManual(ctx)
}

// renderManual 把对象清单、参数表与多对象示例填入说明书。
func (h *publicMCPHandler) renderManual(ctx context.Context) (string, error) {
	objects, err := h.gate.objects(ctx, "")
	if err != nil {
		return "", err
	}
	var listing strings.Builder
	var calls []body
	for i, o := range objects {
		if i == mcpManualDetails {
			listing.WriteString("### 其他对象\n\n以下对象的参数请用 `describe_objects` 查看。\n\n")
		}
		if i >= mcpManualDetails {
			fmt.Fprintf(&listing, "- %s：`%s` `%s`\n", mcpCell(o.Name), o.Kind, o.Code)
			continue
		}
		described, err := h.gate.describe(ctx, subjectKey(o.Kind, o.Code))
		if err != nil {
			fmt.Fprintf(&listing, "### %s（%s `%s`）\n\n暂时无法读取说明：%s\n\n", mcpCell(o.Name), subjectNames[o.Kind], o.Code, asProblem(err).Message)
			continue
		}
		described.writeManual(&listing)
		if len(calls) < 3 {
			call := body{"id": strconv.Itoa(len(calls) + 1)}
			for name, value := range described.Example {
				call[name] = value
			}
			calls = append(calls, call)
		}
	}
	if len(objects) == 0 {
		listing.WriteString("当前授权没有可用的对象，请管理员检查授权的发行版是否仍对外开放。\n")
	}
	example := ""
	if len(calls) > 0 {
		var text strings.Builder
		encoder := json.NewEncoder(&text)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(body{"calls": calls}); err != nil {
			return "", err
		}
		example = "按当前授权的对象生成的示例，尖括号与日期等示例值请换成实际值：\n\n```json\n" + text.String() + "```"
	}
	return strings.NewReplacer(
		"{{maxCalls}}", strconv.Itoa(mcpMaxCalls), "{{pageSize}}", strconv.Itoa(defaultResultPageSize), "{{maxPageSize}}", strconv.Itoa(maxResultPageSize),
		"{{wait}}", strconv.Itoa(mcpDefaultWait), "{{maxWait}}", strconv.Itoa(mcpMaxWait), "{{example}}", example, "{{objects}}", strings.TrimSpace(listing.String()),
	).Replace(mcpManualText), nil
}

// writeManual 写出一个对象的小节：编码、可用内容、参数表与章节。
func (o mcpObject) writeManual(w *strings.Builder) {
	outputs := []string{}
	for _, output := range o.Outputs {
		outputs = append(outputs, "`"+string(output)+"`")
	}
	fmt.Fprintf(w, "### %s\n\n%s，`kind` 为 `%s`，`code` 为 `%s`，可用的 `output`：%s。\n\n", mcpCell(o.Name), subjectNames[o.Kind], o.Kind, o.Code, strings.Join(outputs, "、"))
	if len(o.Parameters) == 0 {
		w.WriteString("没有参数，`params` 传 `{}`。\n\n")
	} else {
		w.WriteString("| 参数 | 类型 | 必填 | 说明 |\n| --- | --- | --- | --- |\n")
		for _, p := range o.Parameters {
			kind, required := []string{}, "否"
			for _, name := range []string{"type", "shape", "inputFormat"} {
				if text, _ := p[name].(string); text != "" {
					kind = append(kind, text)
				}
			}
			if p["required"] == true && p["default"] == nil {
				required = "是"
			}
			fmt.Fprintf(w, "| `%s` | %s | %s | %s |\n", p["name"], strings.Join(kind, " "), required, mcpCell(mcpParameterNote(p)))
		}
		w.WriteString("\n")
	}
	if len(o.Sections) > 1 {
		w.WriteString("章节：")
		for i, section := range o.Sections {
			if i > 0 {
				w.WriteString("、")
			}
			fmt.Fprintf(w, "%s `%s`", mcpCell(section.Title), section.Code)
		}
		w.WriteString("\n\n")
	}
}

// mcpParameterNote 合并参数的名称、说明、默认值、可选值与适用章节。
func mcpParameterNote(p body) string {
	notes := []string{}
	label, _ := p["label"].(string)
	description, _ := p["description"].(string)
	for _, text := range []string{label, description} {
		if text = strings.TrimSpace(text); text != "" && (len(notes) == 0 || notes[0] != text) {
			notes = append(notes, strings.TrimSuffix(text, "。"))
		}
	}
	for _, item := range [][2]string{{"default", "默认"}, {"enum", "可选值"}, {"min", "最小"}, {"max", "最大"}, {"sectionCodes", "适用章节"}} {
		if value := p[item[0]]; value != nil {
			if raw, err := json.Marshal(value); err == nil && string(raw) != "null" {
				notes = append(notes, item[1]+" "+string(raw))
			}
		}
	}
	return strings.Join(notes, "；")
}

// mcpCell 去掉会破坏 Markdown 表格与标题的字符。名称与说明由业务人员填写，不能影响说明书的结构。
func mcpCell(text string) string {
	return strings.NewReplacer("|", "\\|", "\r", " ", "\n", " ", "`", "'").Replace(strings.TrimSpace(text))
}

// mcpAccess 返回一份 API Key 的 MCP 接入信息与说明书，供管理员在页面上查看并交给调用方。
func (s *Server) mcpAccess(rq *request, keyID string) (any, int, error) {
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
	manual, err := handler.renderManual(ctx)
	if err != nil {
		return nil, 0, err
	}
	tools := []body{}
	for _, tool := range handler.tools() {
		tools = append(tools, body{"name": tool.Name, "title": tool.Annotations["title"]})
	}
	return body{"endpoint": mcpPublicPath, "shared": key.MCPShared, "iamConfigured": s.haierIAM != nil, "manual": manual, "tools": tools}, http.StatusOK, nil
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
