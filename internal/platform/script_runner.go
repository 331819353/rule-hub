package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"rulehub/internal/engine"
)

// 脚本算子在独立的执行器容器中运行（见 sandbox/ 与 compose.yaml 的 scripts 服务）：没有网络与密钥，只经 unix socket 往来。
// 平台只把当前步骤的行与参数交给它，并按返回的行继续加工。

const (
	scriptSeconds   = 30
	scriptRowLimit  = 50000
	scriptBodyLimit = 48 << 20
	// scriptRowKey 是交给脚本的行号字段。输出行保留它时，仍能追溯到原始数据。
	scriptRowKey = "_row"
)

// scriptTask 是一次脚本执行的输入。Decimals 列出以文本传入、应转为 Decimal 的小数字段。
type scriptTask struct {
	Script   string         `json:"script"`
	Rows     []body         `json:"rows"`
	Params   map[string]any `json:"params"`
	Decimals []string       `json:"decimals,omitempty"`
	// Template 要求脚本符合算子模板，只在测试时核对；已发布的版本照常执行。
	Template bool `json:"template,omitempty"`
}

// scriptFailure 是脚本自身的问题，Line 为脚本中的行号，没有时为 0。
type scriptFailure struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Line    int    `json:"line,omitempty"`
}

// Error 给出可直接展示的失败原因。
func (f *scriptFailure) Error() string {
	text := f.Message
	if f.Line > 0 {
		text = fmt.Sprintf("第 %d 行：%s", f.Line, text)
	}
	if f.Type != "" && f.Type != "timeout" && f.Type != "output" && f.Type != "input" && f.Type != "busy" && f.Type != "crash" {
		text += "（" + f.Type + "）"
	}
	return text
}

// scriptResult 是一次执行的结果；Failure 非空时没有行。
type scriptResult struct {
	Rows    []body
	Columns []string
	Log     string
	Millis  int
	Failure *scriptFailure
}

// scriptRunner 执行一次脚本。返回的 error 只表示执行器不可用，脚本自身的问题放在 Failure 中。
type scriptRunner func(context.Context, scriptTask) (scriptResult, error)

// errScriptsDisabled 表示当前部署没有启用脚本执行器。
var errScriptsDisabled = issue(503, "SCRIPT_RUNNER_UNAVAILABLE", "脚本执行服务暂不可用，请稍后重试", "")

// scriptClient 只通过指定的 unix socket 通信。
func scriptClient(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", path)
	}}}
}

// scriptModule 是 sandbox/requirements.txt 声明的一个可用模块。
type scriptModule struct {
	Name    string   `json:"name"`
	Version string   `json:"version"`
	Imports []string `json:"imports"`
}

// scriptModules 读取执行器中可用的第三方模块。执行器不可用时返回空列表，不影响页面打开。
func scriptModules(ctx context.Context) []scriptModule {
	out := struct {
		Modules []scriptModule `json:"modules"`
	}{Modules: []scriptModule{}}
	path := os.Getenv("RULEHUB_SCRIPT_SOCKET")
	if path == "" {
		return out.Modules
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://scripts/modules", nil)
	if err != nil {
		return out.Modules
	}
	resp, err := scriptClient(path).Do(req)
	if err != nil {
		return out.Modules
	}
	defer resp.Body.Close()
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out) != nil || out.Modules == nil {
		return []scriptModule{}
	}
	return out.Modules
}

// runScript 经 unix socket 调用执行器。执行器不可用时不回退到其他方式运行脚本。
func runScript(ctx context.Context, task scriptTask) (scriptResult, error) {
	var out scriptResult
	path := os.Getenv("RULEHUB_SCRIPT_SOCKET")
	if path == "" {
		return out, errScriptsDisabled
	}
	raw, err := json.Marshal(task)
	if err != nil {
		return out, err
	}
	if len(raw) > scriptBodyLimit {
		out.Failure = &scriptFailure{Type: "input", Message: "输入数据过大，请先筛选或汇总后再使用脚本算子。"}
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, (2*scriptSeconds+10)*time.Second)
	defer cancel()
	client := scriptClient(path)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://scripts/run", bytes.NewReader(raw))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Seconds", strconv.Itoa(scriptSeconds))
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		return out, errScriptsDisabled
	}
	defer resp.Body.Close()
	var answer struct {
		OK      bool           `json:"ok"`
		Rows    []body         `json:"rows"`
		Columns []string       `json:"columns"`
		Log     string         `json:"log"`
		Millis  int            `json:"millis"`
		Error   *scriptFailure `json:"error"`
	}
	decoder := json.NewDecoder(io.LimitReader(resp.Body, scriptBodyLimit+1<<20))
	decoder.UseNumber()
	if err := decoder.Decode(&answer); err != nil {
		return out, errScriptsDisabled
	}
	out.Log, out.Millis = answer.Log, answer.Millis
	if !answer.OK {
		out.Failure = answer.Error
		if out.Failure == nil {
			out.Failure = &scriptFailure{Type: "crash", Message: "脚本没有返回结果。"}
		}
		return out, nil
	}
	// 小数以 {"$decimal":"…"} 返回，还原为精确数字。
	for _, row := range answer.Rows {
		for key, value := range row {
			if boxed, ok := value.(map[string]any); ok {
				text, _ := boxed["$decimal"].(string)
				row[key] = json.Number(text)
			}
		}
	}
	out.Rows, out.Columns = answer.Rows, answer.Columns
	return out, nil
}

// scriptSet 是一次加工可以调用的脚本算子及其执行方式。
// 编排途中可以加入新开发的算子，分组并行时由多个会话共用，因此读取须经 all。
type scriptSet struct {
	mu   sync.RWMutex
	ctx  context.Context
	list []engine.CustomOperator
	run  scriptRunner
}

// all 返回当前可用算子的副本；set 为空时没有可用算子。
func (set *scriptSet) all() []engine.CustomOperator {
	if set == nil {
		return nil
	}
	set.mu.RLock()
	defer set.mu.RUnlock()
	return slices.Clone(set.list)
}

// add 加入一个刚发布的算子，之后的步骤即可调用。
func (set *scriptSet) add(d engine.CustomOperator) {
	set.mu.Lock()
	defer set.mu.Unlock()
	set.list = append(set.list, d)
}

// scriptCall 是绑定到一个步骤的算子定义与已核对的参数值。
type scriptCall struct {
	set        *scriptSet
	definition engine.CustomOperator
	params     map[string]any
}

// usesScript 判断步骤中是否调用了脚本算子。
func usesScript(steps []mcpProcessStep) bool {
	return slices.ContainsFunc(steps, func(s mcpProcessStep) bool { return strings.EqualFold(strings.TrimSpace(s.Op), "custom") })
}

// bind 为 custom 步骤找到算子版本并核对参数。没有可用算子时，含 custom 的步骤会被拒绝。
func (set *scriptSet) bind(steps []mcpProcessStep) error {
	for i := range steps {
		s := &steps[i]
		s.call = nil
		if !strings.EqualFold(strings.TrimSpace(s.Op), "custom") {
			continue
		}
		var found *engine.CustomOperator
		if set != nil {
			for _, d := range set.all() {
				if d.Code == s.Operator && d.Version == s.Version {
					found = &d
				}
			}
		}
		if found == nil {
			return fmt.Errorf("第 %d 步的自订算子 %s v%d 不存在或已停用", i+1, s.Operator, s.Version)
		}
		params, err := scriptArguments(*found, s.Args)
		if err != nil {
			return fmt.Errorf("第 %d 步的自订算子「%s」：%w", i+1, found.Name, err)
		}
		s.call = &scriptCall{set: set, definition: *found, params: params}
	}
	return nil
}

// cards 是提供给编排智能体的算子说明，不含脚本内容。
func (set *scriptSet) cards() []body {
	if set == nil {
		return nil
	}
	out := []body{}
	for _, d := range set.all() {
		out = append(out, scriptCard(d))
	}
	return out
}

// missingFieldError 表示 field 参数填写的字段不在数据中，属于填写问题，可以原样告诉编写者。
type missingFieldError struct{ message string }

// Error 返回面向编写者的说明。
func (e missingFieldError) Error() string { return e.message }

// scriptCard 汇总一个算子的用途、参数、输出结果与用法，并给出可以直接照用的加工步骤。
func scriptCard(d engine.CustomOperator) body {
	card := body{"operator": d.Code, "version": d.Version, "name": d.Name, "category": categoryName(d.Category), "description": d.Description,
		"parameters": d.Parameters, "output": d.Output, "usage": scriptUsage(d), "step": scriptStep(d)}
	// 组合算子已经封装好多个步骤，编排时整体相符就应优先使用。
	if len(d.Flow) > 0 {
		card["composite"] = true
	}
	return card
}

// usedScripts 返回在用加工结果调用过的脚本算子定义，供发布链路时封存。
func (h *ruleConfigMCPHandler) usedScripts() []engine.CustomOperator {
	if h.job.scripts == nil {
		return nil
	}
	var out []engine.CustomOperator
	for _, p := range h.processed {
		for _, step := range p.Steps {
			code, _ := step.Detail["operator"].(string)
			version, _ := step.Detail["version"].(int)
			if step.Op != "custom" || slices.ContainsFunc(out, func(d engine.CustomOperator) bool { return d.Code == code && d.Version == version }) {
				continue
			}
			for _, d := range h.job.scripts.all() {
				if d.Code == code && d.Version == version {
					out = append(out, d)
				}
			}
		}
	}
	return out
}

// scriptArguments 按声明核对参数：拒绝未声明的名称，补上默认值，必填参数缺失时报错。
func scriptArguments(d engine.CustomOperator, args map[string]any) (map[string]any, error) {
	out := map[string]any{}
	for name := range args {
		if !slices.ContainsFunc(d.Parameters, func(p engine.ScriptParameter) bool { return p.Name == name }) {
			return nil, fmt.Errorf("没有名为「%s」的参数", name)
		}
	}
	for _, p := range d.Parameters {
		value, given := args[p.Name]
		if !given || value == nil || value == "" {
			value = p.Default
		}
		if value == nil || value == "" {
			if p.Required {
				return nil, fmt.Errorf("缺少参数「%s」", p.Name)
			}
			out[p.Name] = nil
			continue
		}
		converted, err := scriptValue(p, value)
		if err != nil {
			return nil, err
		}
		out[p.Name] = converted
	}
	return out, nil
}

// scriptValue 把参数值转为声明的类型。数字以 JSON 数字传给脚本，小数在脚本中为 Decimal。
func scriptValue(p engine.ScriptParameter, value any) (any, error) {
	text := strings.TrimSpace(fmt.Sprint(value))
	switch p.Type {
	case "number":
		if f, ok := value.(float64); ok {
			text = strconv.FormatFloat(f, 'f', -1, 64)
		}
		if _, ok := parseMCPRat(json.Number(text)); !ok || !json.Valid([]byte(text)) {
			return nil, fmt.Errorf("参数「%s」应为数字", p.Name)
		}
		return json.Number(text), nil
	case "boolean":
		switch text {
		case "true", "是":
			return true, nil
		case "false", "否":
			return false, nil
		}
		return nil, fmt.Errorf("参数「%s」应为是或否", p.Name)
	case "date":
		if _, err := time.Parse(time.DateOnly, text); err != nil {
			return nil, fmt.Errorf("参数「%s」应为 YYYY-MM-DD 格式的日期", p.Name)
		}
	}
	return text, nil
}

// checkFieldArguments 核对 field 参数指定的字段都在数据中，名称或标识均可。
func checkFieldArguments(d engine.CustomOperator, params map[string]any, columns []engine.Column) error {
	names, fields := scriptNames(columns)
	for _, p := range d.Parameters {
		if name, ok := params[p.Name].(string); ok && p.Type == "field" {
			if _, exists := fields[name]; !exists && names[name] == "" {
				return missingFieldError{fmt.Sprintf("自订算子「%s」的参数「%s」指定的字段「%s」不在数据中", d.Name, p.Name, name)}
			}
		}
	}
	return nil
}

// processCustom 执行一个脚本算子步骤；组合算子交给 processComposite 逐步执行。行以字段的业务名称交给脚本，返回后换回原字段；
// 输出行保留 _row 时沿用对应输入行的血缘，否则整个结果视为来自全部输入行。
func processCustom(rows []processedRow, columns []engine.Column, step mcpProcessStep) ([]processedRow, []engine.Column, body, error) {
	if step.call == nil {
		return nil, nil, nil, errors.New("自订算子不可用")
	}
	d := step.call.definition
	if len(d.Flow) > 0 {
		out, cols, detail, err := processComposite(rows, columns, step.call, nil)
		var at compositeError
		if errors.As(err, &at) {
			err = fmt.Errorf("组合算子「%s」%w", d.Name, err)
		}
		return out, cols, detail, err
	}
	if len(rows) > scriptRowLimit {
		return nil, nil, nil, fmt.Errorf("自订算子「%s」最多处理 %d 行，请先筛选或汇总", d.Name, scriptRowLimit)
	}
	names, fields := scriptNames(columns)
	task := scriptTask{Script: d.Script, Params: step.call.params, Rows: make([]body, len(rows))}
	for _, c := range columns {
		if c.Type == "decimal" || c.Type == "number" {
			task.Decimals = append(task.Decimals, names[c.Field])
		}
	}
	if err := checkFieldArguments(d, step.call.params, columns); err != nil {
		return nil, nil, nil, err
	}
	for _, p := range d.Parameters {
		// 参数可以写字段标识，交给脚本的始终是字段名称。
		if name, ok := step.call.params[p.Name].(string); ok && p.Type == "field" && names[name] != "" {
			step.call.params[p.Name] = names[name]
		}
	}
	for i, row := range rows {
		item := body{scriptRowKey: i + 1}
		for field, name := range names {
			item[name] = row.data[field]
		}
		task.Rows[i] = item
	}
	result, err := step.call.set.run(step.call.set.ctx, task)
	if err != nil {
		return nil, nil, nil, err
	}
	if result.Failure != nil {
		return nil, nil, nil, fmt.Errorf("自订算子「%s」执行失败：%s", d.Name, result.Failure.Error())
	}
	traced := true
	out := make([]processedRow, len(result.Rows))
	for i, row := range result.Rows {
		position := scriptRowNumber(row[scriptRowKey], len(rows))
		traced = traced && position > 0
		data := body{}
		for name, value := range row {
			if name != scriptRowKey {
				if field, ok := fields[name]; ok {
					name = field
				}
				data[name] = value
			}
		}
		out[i] = processedRow{data: data}
		if position > 0 {
			out[i].src, out[i].joined = rows[position-1].src, rows[position-1].joined
		}
	}
	if !traced {
		// 全部输出行共用同一份合并后的来源，避免按行复制。
		var all []int
		var joined map[string][]int
		for _, row := range rows {
			all = append(all, row.src...)
			joined = mergeJoined(joined, row.joined)
		}
		all = uniqueSortedInts(all)
		for i := range out {
			out[i].src, out[i].joined = all, joined
		}
	}
	detail := body{"operator": d.Code, "version": d.Version, "name": d.Name, "args": step.call.params, "traced": traced, "millis": result.Millis}
	return out, scriptColumns(columns, names, fields, result, out), detail, nil
}

// scriptNames 为每个字段选定交给脚本的名称：优先用业务名称，为空或重名时用字段标识。
func scriptNames(columns []engine.Column) (names, fields map[string]string) {
	names, fields = map[string]string{}, map[string]string{}
	for _, c := range columns {
		name := strings.TrimSpace(c.Label)
		if _, taken := fields[name]; name == "" || taken {
			name = c.Field
		}
		names[c.Field], fields[name] = name, c.Field
	}
	return names, fields
}

// scriptRowNumber 读取输出行保留的行号，不是有效行号时返回 0。
func scriptRowNumber(value any, count int) int {
	n, err := strconv.Atoi(fmt.Sprint(value))
	if err != nil || n < 1 || n > count {
		return 0
	}
	return n
}

// scriptColumns 排出输出列：原有字段保持顺序与类型，新增字段按返回顺序排在后面并按取值推断类型。
// 没有输出行时保留原有字段，后续步骤仍可引用。
func scriptColumns(columns []engine.Column, names, fields map[string]string, result scriptResult, rows []processedRow) []engine.Column {
	if len(rows) == 0 {
		return slices.Clone(columns)
	}
	var out []engine.Column
	for _, c := range columns {
		if slices.Contains(result.Columns, names[c.Field]) {
			if kind := scriptColumnType(rows, c.Field); kind != "" && (kind == "string") != (c.Type != "decimal" && c.Type != "integer" && c.Type != "number" && c.Type != "boolean") {
				// 脚本改变了字段的含义，例如把数字换成等级文字。
				c.Type = kind
			}
			out = append(out, c)
		}
	}
	for _, name := range result.Columns {
		if _, existing := fields[name]; !existing && name != scriptRowKey {
			kind := scriptColumnType(rows, name)
			if kind == "" {
				kind = "string"
			}
			out = append(out, engine.Column{Field: name, Label: name, Type: kind})
		}
	}
	return out
}

// scriptColumnType 按取值推断类型：全为空时返回空串，整数与小数混用时为小数，其余混用时为文本。
func scriptColumnType(rows []processedRow, field string) string {
	kind := ""
	for _, row := range rows {
		next := ""
		switch v := row.data[field].(type) {
		case nil:
			continue
		case bool:
			next = "boolean"
		case json.Number:
			next = "integer"
			if strings.ContainsAny(v.String(), ".eE") {
				next = "decimal"
			}
		default:
			next = "string"
		}
		switch {
		case kind == "" || kind == next:
			kind = next
		case kind != "string" && kind != "boolean" && next != "string" && next != "boolean":
			kind = "decimal"
		default:
			return "string"
		}
	}
	return kind
}

// describeScriptStep 给出流程图中自订算子步骤的名称与参数说明。
func describeScriptStep(list []engine.CustomOperator, detail body) (title, summary string) {
	code, _ := detail["operator"].(string)
	version := fmt.Sprint(detail["version"])
	title = code
	var parts []string
	args, _ := detail["args"].(map[string]any)
	for _, d := range list {
		if d.Code == code && strconv.Itoa(d.Version) == version {
			title = d.Name
			for _, p := range d.Parameters {
				if value, ok := args[p.Name]; ok {
					parts = append(parts, p.Name+" "+fmt.Sprint(value))
				}
			}
		}
	}
	return title + " v" + version, strings.Join(parts, "、")
}
