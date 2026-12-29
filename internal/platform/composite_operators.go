package platform

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/engine"
)

// 组合算子：把 2 至 8 个内置加工步骤或已发布的自订算子按顺序串成一个算子，对外只有一组统一入参。
// 步骤里的取值有三种来源：统一入参（写作 {input:名称}）、前面步骤产生的字段、固定值。
// 调用时先把入参代入各步骤，再由与分析单元相同的加工引擎逐步执行，因此血缘、精度与报错都与直接编排一致。

const (
	compositeMinSteps = 2
	compositeMaxSteps = 8
	// compositePreviewRows 是测试时每一步展示的行数。
	compositePreviewRows = 20
	// compositeStepLimit 限制单个步骤定义的大小。
	compositeStepLimit = 16 << 10
)

// compositeOps 是组合算子可以使用的步骤。关联需要另一个数据集，不在其中；custom 只能是脚本算子，不能嵌套组合算子。
var compositeOps = []string{"filter", "derive", "aggregate", "sort", "select", "limit", "window", "compare_period", "pivot", "custom"}

var (
	// compositeInput 匹配步骤中对统一入参的引用。
	compositeInput = regexp.MustCompile(`\{input:([^{}]+)\}`)
	// compositeField 匹配表达式中的字段引用。
	compositeField = regexp.MustCompile(`\{([^{}]+)\}`)
	// unknownField 匹配加工引擎的字段不存在报错，换成面向用户的说法。
	unknownField = regexp.MustCompile(`unknown[^"]*field "([^"]*)"`)
)

// compositeSlot 说明步骤中一个位置接受什么内容，决定入参类型是否相符以及怎样代入。
type compositeSlot string

const (
	slotFixed   compositeSlot = "fixed"   // 只能是固定内容，例如步骤类型与比较符
	slotField   compositeSlot = "field"   // 数据中的字段
	slotName    compositeSlot = "name"    // 新字段名称或其他文字
	slotNumber  compositeSlot = "number"  // 数字
	slotBoolean compositeSlot = "boolean" // 是或否
	slotDate    compositeSlot = "date"    // 日期
	slotValue   compositeSlot = "value"   // 筛选条件的比较值
	slotCopy    compositeSlot = "copy"    // 分类结果：固定值，或取某个字段的值
	slotExpr    compositeSlot = "expr"    // 表达式
)

// slotOf 判断步骤中一个键的位置类型。parent 为所在的数组或对象名称，顶层为空。
func slotOf(op, parent, key string) compositeSlot {
	switch key {
	case "field":
		if parent == "" && op == "derive" {
			return slotName
		}
		return slotField
	case "groupBy", "partitionBy", "fields", "period", "denominator":
		return slotField
	case "alias", "prefix":
		return slotName
	case "count", "offset", "scale":
		return slotNumber
	case "value":
		if parent == "cases" {
			return slotCopy
		}
		return slotValue
	case "default":
		return slotCopy
	case "expr":
		return slotExpr
	}
	return slotFixed
}

// mapStep 复制一个步骤，并对其中每个取值调用 visit，用返回值替换；arg 表示它是 custom 步骤的参数。child 是 custom 步骤对应的算子定义。
func mapStep(step map[string]any, child *engine.CustomOperator, visit func(slot compositeSlot, arg bool, value any) (any, error)) (map[string]any, error) {
	op, _ := step["op"].(string)
	var walk func(parent, key string, value any) (any, error)
	walk = func(parent, key string, value any) (any, error) {
		switch v := value.(type) {
		case map[string]any:
			out := map[string]any{}
			for _, name := range sortedKeys(v) {
				next, err := walk(key, name, v[name])
				if err != nil {
					return nil, err
				}
				out[name] = next
			}
			return out, nil
		case []any:
			out := make([]any, len(v))
			for i, item := range v {
				next, err := walk(parent, key, item)
				if err != nil {
					return nil, err
				}
				out[i] = next
			}
			return out, nil
		}
		return visit(slotOf(op, parent, key), false, value)
	}
	out := map[string]any{}
	for _, key := range sortedKeys(step) {
		if key != "args" {
			next, err := walk("", key, step[key])
			if err != nil {
				return nil, err
			}
			out[key] = next
			continue
		}
		args, _ := step[key].(map[string]any)
		filled := map[string]any{}
		for _, name := range sortedKeys(args) {
			slot := slotName
			if child != nil {
				if i := slices.IndexFunc(child.Parameters, func(p engine.ScriptParameter) bool { return p.Name == name }); i >= 0 && child.Parameters[i].Type != "text" {
					slot = compositeSlot(child.Parameters[i].Type)
				}
			}
			next, err := visit(slot, true, args[name])
			if err != nil {
				return nil, err
			}
			filled[name] = next
		}
		out[key] = filled
	}
	return out, nil
}

// sortedKeys 返回对象的键，保证遍历与报错顺序稳定。
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// stepInteger 读取步骤中的整数；数据库往返后为 float64，请求中为 json.Number。
func stepInteger(value any) int {
	n, _ := strconv.Atoi(fmt.Sprint(value))
	return n
}

// composedOperator 找到 custom 步骤引用的算子定义。
func composedOperator(list []engine.CustomOperator, step map[string]any) *engine.CustomOperator {
	code, _ := step["operator"].(string)
	version := stepInteger(step["version"])
	for i := range list {
		if list[i].Code == code && list[i].Version == version {
			return &list[i]
		}
	}
	return nil
}

// compositeStepName 是步骤的中文名称，用于报错、测试结果与流程图。
func compositeStepName(list []engine.CustomOperator, step map[string]any) string {
	op, _ := step["op"].(string)
	if op != "custom" {
		return cmp.Or(processOperatorNames[op], op)
	}
	if d := composedOperator(list, step); d != nil {
		return d.Name
	}
	code, _ := step["operator"].(string)
	return cmp.Or(code, "自订算子")
}

// inputFits 判断入参类型能否用在某个位置；whole 表示整个取值就是这个入参，而不是嵌在文字里。
func inputFits(slot compositeSlot, kind string, whole bool) bool {
	switch slot {
	case slotField:
		return kind == "field"
	case slotNumber, slotBoolean, slotDate:
		return whole && kind == string(slot)
	case slotName:
		return kind == "text" || kind == "field" || kind == "date" || kind == "number"
	case slotValue:
		return kind != "field"
	case slotCopy, slotExpr:
		return true
	}
	return false
}

// slotNames 用于说明某个位置需要什么类型的入参。
var slotNames = map[compositeSlot]string{slotField: "字段", slotNumber: "数字", slotBoolean: "是或否", slotDate: "日期", slotName: "文本", slotValue: "文本、数字、日期或是否", slotFixed: "固定内容"}

// normalizeComposite 校验组合算子的步骤，并从当前账号已发布的算子中封存所用版本的完整定义。catalog 不含已停用的版本；
// known 是原定义中封存的算子，只用来在报错中显示已停用算子的名称。
func normalizeComposite(out *engine.CustomOperator, flow []map[string]any, catalog, known []engine.CustomOperator) error {
	if len(flow) < compositeMinSteps || len(flow) > compositeMaxSteps {
		return invalid(fmt.Sprintf("组合算子需要 %d 至 %d 个步骤", compositeMinSteps, compositeMaxSteps), "/definition/flow")
	}
	kinds := map[string]string{}
	for _, p := range out.Parameters {
		kinds[p.Name] = p.Type
	}
	used := map[string]bool{}
	for i, step := range flow {
		fail := func(format string, args ...any) error {
			return invalid(fmt.Sprintf("第 %d 步「%s」：", i+1, compositeStepName(append(slices.Clone(catalog), known...), step))+fmt.Sprintf(format, args...), "/definition/flow/"+strconv.Itoa(i))
		}
		if raw, _ := json.Marshal(step); len(raw) > compositeStepLimit {
			return fail("内容过长")
		}
		op, _ := step["op"].(string)
		if !slices.Contains(compositeOps, op) {
			if op == "join" {
				return fail("组合算子只处理传入的数据，不能关联其他数据集；请在分析单元中先关联再调用")
			}
			return fail("不支持的步骤")
		}
		var child *engine.CustomOperator
		if op == "custom" {
			if child = composedOperator(catalog, step); child == nil {
				return fail("所选的算子版本不存在或已停用，请重新选择")
			}
			if len(child.Flow) > 0 {
				return fail("组合算子中不能再放组合算子")
			}
			if composedOperator(out.Operators, step) == nil {
				out.Operators = append(out.Operators, *child)
			}
			args, _ := step["args"].(map[string]any)
			for name := range args {
				if !slices.ContainsFunc(child.Parameters, func(p engine.ScriptParameter) bool { return p.Name == name }) {
					return fail("没有名为「%s」的参数", name)
				}
			}
			for _, p := range child.Parameters {
				if value, given := args[p.Name]; p.Required && p.Default == nil && (!given || value == nil || value == "") {
					return fail("请填写参数「%s」", p.Name)
				}
			}
		}
		if _, err := mapStep(step, child, func(slot compositeSlot, arg bool, value any) (any, error) {
			text, ok := value.(string)
			if !ok {
				return value, nil
			}
			if strings.Contains(text, "{param:") {
				return nil, fail("请改用统一入参，不能直接引用分析单元的参数")
			}
			for _, m := range compositeInput.FindAllStringSubmatch(text, -1) {
				kind, declared := kinds[m[1]]
				if !declared {
					return nil, fail("没有名为「%s」的统一入参", m[1])
				}
				if !inputFits(slot, kind, m[0] == strings.TrimSpace(text)) {
					return nil, fail("入参「%s」的类型不符，这里需要%s", m[1], slotNames[slot])
				}
				used[m[1]] = true
			}
			return value, nil
		}); err != nil {
			return err
		}
		// 以占位取值试着读取一次，拒绝多余的内容与写错的结构。
		sample := map[string]any{}
		for _, p := range out.Parameters {
			sample[p.Name] = map[string]any{"number": json.Number("1"), "boolean": true, "date": "2026-01-01"}[p.Type]
			if sample[p.Name] == nil {
				sample[p.Name] = p.Name
			}
		}
		if _, err := fillStep(step, child, compositeValues(*out, sample)); err != nil {
			return fail("%s", err.Error())
		}
	}
	for _, p := range out.Parameters {
		if !used[p.Name] {
			return invalid("统一入参「"+p.Name+"」没有用在任何步骤，请删除或用到步骤中", "/definition/parameters")
		}
	}
	out.Flow = flow
	return nil
}

// fillStep 把统一入参的取值代入一个步骤，得到加工引擎可以执行的步骤。
func fillStep(step map[string]any, child *engine.CustomOperator, params map[string]any) (mcpProcessStep, error) {
	var out mcpProcessStep
	filled, err := mapStep(step, child, func(slot compositeSlot, arg bool, value any) (any, error) {
		text, ok := value.(string)
		if !ok {
			return value, nil
		}
		return fillInputs(slot, arg, text, params)
	})
	if err != nil {
		return out, err
	}
	raw, err := json.Marshal(filled)
	if err != nil {
		return out, err
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&out); err != nil {
		var kind *json.UnmarshalTypeError
		if errors.As(err, &kind) && kind.Type.Kind().String() == "int" {
			return out, fmt.Errorf("「%s」需要整数", map[string]string{"count": "取前几行", "offset": "偏移行数"}[kind.Field[strings.LastIndex(kind.Field, ".")+1:]])
		}
		return out, errors.New("步骤内容的格式不正确")
	}
	return out, nil
}

// fillInputs 代入一个取值中的入参。整个取值就是一个入参时保留原类型，否则拼成文字。
// 可选入参没有取值时，算子参数沿用其默认值，其余位置报错；
// 表达式中字段写成字段引用，数字加括号，文字加引号。
func fillInputs(slot compositeSlot, arg bool, text string, params map[string]any) (any, error) {
	whole := compositeInput.FindStringSubmatch(text)
	if whole != nil && whole[0] == strings.TrimSpace(text) && slot != slotExpr {
		value := params[whole[1]]
		if value == nil && !arg && (slot == slotField || slot == slotName || slot == slotNumber) {
			return nil, fmt.Errorf("入参「%s」没有取值", whole[1])
		}
		if name, ok := value.(compositeFieldName); ok {
			if slot == slotCopy {
				return "{" + string(name) + "}", nil
			}
			return string(name), nil
		}
		return value, nil
	}
	var failure error
	out := compositeInput.ReplaceAllStringFunc(text, func(m string) string {
		name := compositeInput.FindStringSubmatch(m)[1]
		value := params[name]
		if slot != slotExpr {
			if value == nil {
				failure = fmt.Errorf("入参「%s」没有取值", name)
			}
			// 文案中夹用的字段入参写成字段引用，执行时取该字段的值。
			if field, ok := value.(compositeFieldName); ok && slot == slotCopy {
				return "{" + string(field) + "}"
			}
			return fmt.Sprint(value)
		}
		switch v := value.(type) {
		case nil:
			return "null"
		case compositeFieldName:
			return "{" + string(v) + "}"
		case json.Number:
			return "(" + v.String() + ")"
		case bool:
			return map[bool]string{true: "1", false: "0"}[v]
		}
		raw, _ := json.Marshal(fmt.Sprint(value))
		return string(raw)
	})
	return out, failure
}

// compositeFieldName 标记取值为字段名称的入参，代入表达式时写成字段引用。
type compositeFieldName string

// compositeValues 把已核对的参数值整理为代入步骤用的取值。
func compositeValues(d engine.CustomOperator, params map[string]any) map[string]any {
	out := map[string]any{}
	for _, p := range d.Parameters {
		out[p.Name] = params[p.Name]
		if text, ok := params[p.Name].(string); ok && p.Type == "field" {
			out[p.Name] = compositeFieldName(text)
		}
	}
	return out
}

// compositeTrace 是一步执行后的情况，供测试时逐步展示。
type compositeTrace struct {
	index         int
	step          map[string]any
	before, after []engine.Column
	inputRows     int
	rows          []processedRow
}

// compositeError 指明组合算子中出错的步骤。
type compositeError struct {
	index int
	name  string
	cause error
}

// Error 给出步骤序号、名称与原因。
func (e compositeError) Error() string {
	text := unknownField.ReplaceAllString(e.cause.Error(), "字段「$1」不存在")
	return fmt.Sprintf("第 %d 步「%s」：%s", e.index, e.name, text)
}

// namedCompositeError 在内部步骤的报错前写明是哪个组合算子。
func namedCompositeError(name string, err error) error {
	return fmt.Errorf("组合算子「%s」%w", name, err)
}

// processComposite 依次执行组合算子的各步骤。入参已由 bind 核对；observe 非空时在每一步后调用。
func processComposite(rows []processedRow, columns []engine.Column, call *scriptCall, observe func(compositeTrace) error) ([]processedRow, []engine.Column, body, error) {
	d := call.definition
	if err := checkFieldArguments(d, call.params, columns); err != nil {
		return nil, nil, nil, err
	}
	values := compositeValues(d, call.params)
	inner := &scriptSet{ctx: call.set.ctx, run: call.set.run, list: d.Operators}
	started := time.Now()
	traced := true
	cut := limitTracker{}
	steps := []body{}
	for i, step := range d.Flow {
		fail := func(err error) error { return compositeError{i + 1, compositeStepName(d.Operators, step), err} }
		filled, err := fillStep(step, composedOperator(d.Operators, step), values)
		if err != nil {
			return nil, nil, nil, fail(err)
		}
		list := []mcpProcessStep{filled}
		if err := inner.bind(list); err != nil {
			return nil, nil, nil, fail(err)
		}
		before, count, entering := columns, len(rows), rows
		var detail body
		rows, columns, detail, err = processSingle(call.set.ctx, rows, columns, list[0])
		if err != nil {
			return nil, nil, nil, fail(err)
		}
		cut.observe(filled.Op, entering, detail)
		if kept, ok := detail["traced"].(bool); ok && !kept {
			traced = false
		}
		steps = append(steps, body{"op": filled.Op, "name": compositeStepName(d.Operators, step), "inputRows": count, "outputRows": len(rows), "detail": detail})
		if observe != nil {
			if err := observe(compositeTrace{i + 1, step, before, columns, count, rows}); err != nil {
				return nil, nil, nil, fail(err)
			}
		}
	}
	return rows, columns, body{"operator": d.Code, "version": d.Version, "name": d.Name, "args": call.params, "traced": traced,
		"millis": int(time.Since(started).Milliseconds()), "steps": steps, limitedRowsKey: cut}, nil
}

// expandSteps 把组合算子的执行记录换成它内部的各步，供加工核验逐步检查：内部的截取、汇总与公式和直接编排时
// 受到同样的核对。序号与规则编号沿用外层步骤，报错时才能指到智能体写的那一步。
func expandSteps(steps []processedStepLog) []processedStepLog {
	out := make([]processedStepLog, 0, len(steps))
	for _, step := range steps {
		inner, _ := step.Detail["steps"].([]body)
		if step.Op != "custom" || len(inner) == 0 {
			out = append(out, step)
			continue
		}
		for _, item := range inner {
			log := processedStepLog{Index: step.Index, RuleRef: step.RuleRef, Note: step.Note}
			log.Op, _ = item["op"].(string)
			log.InputRows, _ = item["inputRows"].(int)
			log.OutputRows, _ = item["outputRows"].(int)
			log.Detail, _ = item["detail"].(body)
			out = append(out, log)
		}
	}
	return out
}

// literalFields 列出步骤中直接写出名称的字段（不含统一入参与由入参拼出的名称）。
func literalFields(step map[string]any, child *engine.CustomOperator) []string {
	var out []string
	_, _ = mapStep(step, child, func(slot compositeSlot, arg bool, value any) (any, error) {
		text, ok := value.(string)
		if !ok {
			return value, nil
		}
		switch slot {
		case slotField:
			if !compositeInput.MatchString(text) && strings.TrimSpace(text) != "" {
				out = append(out, strings.TrimSpace(text))
			}
		case slotExpr, slotCopy:
			for _, m := range compositeField.FindAllStringSubmatch(text, -1) {
				if !strings.HasPrefix(m[1], "input:") {
					out = append(out, strings.TrimSpace(m[1]))
				}
			}
		}
		return value, nil
	})
	return out
}

// testComposite 用测试输入逐步执行组合算子，返回每一步的行数与样例。输入数据的字段必须经统一入参传入：
// 步骤里直接写死输入字段的名称，换一份数据就无法使用，因此作为未通过处理。
func (s *Server) testComposite(rq *request, d engine.CustomOperator, test scriptTest, run scriptRunner) (body, error) {
	started := time.Now()
	failed := func(message string, step int, steps []body) body {
		return body{"ok": false, "error": &scriptFailure{Message: message}, "message": message, "step": step, "steps": steps, "millis": int(time.Since(started).Milliseconds())}
	}
	params, err := scriptArguments(d, test.Params)
	if err != nil {
		return failed(err.Error(), 0, nil), nil
	}
	input := testColumns(test.Rows)
	rows := make([]processedRow, len(test.Rows))
	for i, row := range test.Rows {
		rows[i] = processedRow{data: row, src: []int{i + 1}}
	}
	created := map[string]bool{}
	steps := []body{}
	call := &scriptCall{definition: d, params: params, set: &scriptSet{ctx: rq.r.Context(), run: run}}
	output, columns, detail, err := processComposite(rows, input, call, func(t compositeTrace) error {
		for _, name := range literalFields(t.step, composedOperator(d.Operators, t.step)) {
			field, ok := resolveDatasetColumn(t.before, nil, name)
			if ok && !created[field] {
				return fmt.Errorf("直接使用了输入数据的字段「%s」，请改为「字段」类型的统一入参", name)
			}
		}
		names := make([]body, 0, len(t.after))
		for _, c := range t.after {
			if !slices.ContainsFunc(t.before, func(b engine.Column) bool { return b.Field == c.Field }) {
				created[c.Field] = true
			}
			names = append(names, body{"name": cmp.Or(c.Label, c.Field), "type": c.Type})
		}
		steps = append(steps, body{"index": t.index, "name": compositeStepName(d.Operators, t.step), "inputRows": t.inputRows, "outputRows": len(t.rows),
			"columns": names, "rows": previewCells(t.rows, t.after, compositePreviewRows), "changes": columnChanges(t.before, t.after)})
		return nil
	})
	if err != nil {
		var at compositeError
		if errors.As(err, &at) {
			if errors.Is(at.cause, errScriptsDisabled) {
				return nil, at.cause
			}
			return failed(at.Error(), at.index, steps), nil
		}
		return failed(err.Error(), 0, steps), nil
	}
	names := make([]body, 0, len(columns))
	for _, c := range columns {
		names = append(names, body{"name": cmp.Or(c.Label, c.Field), "type": c.Type})
	}
	return body{"ok": true, "inputRows": len(rows), "outputRows": len(output), "columns": names, "rows": previewCells(output, columns, 100), "millis": detail["millis"],
		"traced": detail["traced"], "changes": columnChanges(input, columns), "steps": steps, "agentCard": scriptCard(d), "proof": s.scriptProof(rq, d, time.Now())}, nil
}

// previewCells 取前若干行，按列顺序排成表格。
func previewCells(rows []processedRow, columns []engine.Column, limit int) [][]any {
	table := make([][]any, 0, min(len(rows), limit))
	for _, row := range rows[:min(len(rows), limit)] {
		cells := make([]any, len(columns))
		for i, c := range columns {
			cells[i] = transportScalar(row.data[c.Field])
		}
		table = append(table, cells)
	}
	return table
}

// compositeFlowSteps 把组合算子展开为流程图可以显示的步骤。取值按本次调用的参数代入，没有给出的用默认值。
func compositeFlowSteps(d engine.CustomOperator, args map[string]any) []chainFlowStep {
	values := map[string]any{}
	for _, p := range d.Parameters {
		value := args[p.Name]
		if value == nil || value == "" {
			value = p.Default
		}
		if text, ok := value.(string); ok && p.Type == "field" {
			value = compositeFieldName(text)
		}
		values[p.Name] = value
	}
	out := []chainFlowStep{}
	for i, step := range d.Flow {
		child := composedOperator(d.Operators, step)
		detail, err := mapStep(step, child, func(slot compositeSlot, arg bool, value any) (any, error) {
			if text, ok := value.(string); ok {
				if filled, err := fillInputs(slot, arg, text, values); err == nil {
					return filled, nil
				}
			}
			return value, nil
		})
		if err != nil {
			continue
		}
		item := chainFlowStep{Index: i + 1, Detail: detail}
		item.Op, _ = step["op"].(string)
		if child != nil {
			item.Title, item.Summary = describeScriptStep(d.Operators, detail)
		}
		out = append(out, item)
	}
	return out
}

// composedIn 列出引用了各自订算子版本的组合算子，键为被引用定义的指纹。
func (rq *request) composedIn(into map[string][]string) error {
	rows, err := rq.tx.Query(rq.r.Context(), `SELECT definition FROM rulehub_operator_versions
		WHERE tenant_id=$1 AND owner_id=$2 AND definition ? 'flow' ORDER BY code,version`, rq.tenant.ID, rq.account.user)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var d engine.CustomOperator
		if err := rows.Scan(&d); err != nil {
			return err
		}
		for _, child := range d.Operators {
			key := jsonFingerprint(child)
			into[key] = append(into[key], fmt.Sprintf("组合算子 %s v%d", d.Name, d.Version))
		}
	}
	return rows.Err()
}

// useComposites 把提交的加工调用中与已发布组合算子逐步相同的内置步骤换成该组合算子，返回改写后的调用与用到的算子名称。
// 步骤类型与固定内容须一致，入参能对应到唯一取值。排序允许多出靠后的并列次序，由调用方核对结果逐行一致后才采用。
func (set *scriptSet) useComposites(raw json.RawMessage) (json.RawMessage, []string) {
	if set == nil || !slices.ContainsFunc(set.all(), func(d engine.CustomOperator) bool { return len(d.Flow) > 0 }) {
		return raw, nil
	}
	var call map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	if decoder.Decode(&call) != nil {
		return raw, nil
	}
	steps, _ := call["steps"].([]any)
	var names []string
	for _, d := range set.all() {
		if len(d.Flow) == 0 {
			continue
		}
		for from := 0; from+len(d.Flow) <= len(steps); from++ {
			if step := composedStep(d, steps[from:from+len(d.Flow)]); step != nil {
				steps = slices.Concat(steps[:from], []any{step}, steps[from+len(d.Flow):])
				names = append(names, d.Name)
			}
		}
	}
	if len(names) == 0 {
		return raw, nil
	}
	call["steps"] = steps
	out, err := json.Marshal(call)
	if err != nil {
		return raw, nil
	}
	return out, names
}

// composedStep 在一段步骤与组合算子逐步相同时返回等价的调用，规则编号合并到这一步；不同时返回 nil。
func composedStep(d engine.CustomOperator, given []any) map[string]any {
	args := map[string]any{}
	var refs []string
	for i, step := range d.Flow {
		item, _ := given[i].(map[string]any)
		if item == nil || !unifyStep(step, item, args) {
			return nil
		}
		ref, _ := item["ruleRef"].(string)
		for _, one := range ruleRefs(ref) {
			if !slices.Contains(refs, one) {
				refs = append(refs, one)
			}
		}
	}
	out := map[string]any{"op": "custom", "operator": d.Code, "version": d.Version, "args": args}
	if len(refs) > 0 {
		out["ruleRef"] = strings.Join(refs, "、")
	}
	return out
}

// unifyStep 判断一个提交的步骤是否等于组合算子中的步骤，并把入参对应的取值记入 args；同一入参须处处相同。
func unifyStep(template, given map[string]any, args map[string]any) bool {
	var same func(key string, want, got any) bool
	same = func(key string, want, got any) bool {
		switch w := want.(type) {
		case map[string]any:
			g, ok := got.(map[string]any)
			return ok && sameKeys(w, g, func(name string) bool { return same(name, w[name], g[name]) })
		case []any:
			g, ok := got.([]any)
			if !ok || len(g) < len(w) || len(g) > len(w) && key != "orderBy" {
				return false
			}
			for i := range w {
				if !same(key, w[i], g[i]) {
					return false
				}
			}
			return true
		}
		if text, ok := want.(string); ok {
			if m := compositeInput.FindStringSubmatch(text); m != nil {
				if m[0] != strings.TrimSpace(text) || got == nil {
					return false
				}
				if bound, exists := args[m[1]]; exists {
					return fmt.Sprint(bound) == fmt.Sprint(got)
				}
				args[m[1]] = got
				return true
			}
		}
		a, b := strings.TrimSpace(fmt.Sprint(want)), strings.TrimSpace(fmt.Sprint(got))
		if key == "op" {
			if x, ok := normalizeFilterOp(a); ok {
				a = x
			}
			if y, ok := normalizeFilterOp(b); ok {
				b = y
			}
		}
		return a == b
	}
	return sameKeys(template, given, func(name string) bool { return same(name, template[name], given[name]) })
}

// sameKeys 比较两个对象的内容；说明类的键不影响计算，省略的默认值视为已写出。
func sameKeys(want, got map[string]any, same func(string) bool) bool {
	defaults := map[string]any{"match": "all", "direction": "asc"}
	for _, m := range []map[string]any{want, got} {
		for key := range m {
			if key == "ruleRef" || key == "note" {
				continue
			}
			_, a := want[key]
			_, b := got[key]
			if a && b {
				if !same(key) {
					return false
				}
			} else if value, ok := defaults[key]; !ok || m[key] != value {
				return false
			}
		}
	}
	return true
}
