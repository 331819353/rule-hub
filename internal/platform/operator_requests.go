package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"rulehub/internal/engine"
)

// 编排中缺少算子时的协作：编排智能体用 request_operator 提交需求，平台先查重，再启动算子编写智能体按需求开发通用算子，
// 通过测试、通用性检查与真实数据试跑后发布，并把用法作为这次工具调用的结果返回，编排在原对话中继续。
// 只在分析单元的编排预览中提供；对外服务执行已发布的链路，不会临时开发算子。

const (
	// operatorRequestLimit 是一次编排最多开发的算子数。
	operatorRequestLimit = 2
	// operatorDevelopBudget 是开发一个算子的时长；剩余时间不足 operatorDevelopMinimum 时不再开发。
	operatorDevelopBudget  = 90 * time.Second
	operatorDevelopMinimum = 45 * time.Second
	// operatorDevelopReserve 是开发完成后留给编排继续加工与撰写的时间。
	operatorDevelopReserve = 60 * time.Second
	// operatorDevelopAllowance 是为开发加给编排运行的时间，使开发不挤占编排本身。
	operatorDevelopAllowance = operatorRequestLimit * operatorDevelopBudget
	// hardcodedSample 是检查写死取值时，每个文本字段最多取用的不同取值数。
	hardcodedSample = 300
)

// operatorDemand 是编排智能体提交的需求。字段与取值只以通用名称描述，实际字段写在 field 中，只供平台试跑。
type operatorDemand struct {
	Name    string `json:"name"`
	Purpose string `json:"purpose"`
	Inputs  []struct {
		Name        string `json:"name"`
		Type        string `json:"type"`
		Field       string `json:"field"`
		Description string `json:"description"`
	} `json:"inputs"`
	Adjustable []struct {
		Name        string `json:"name"`
		Type        string `json:"type"`
		Value       any    `json:"value"`
		Description string `json:"description"`
	} `json:"adjustable"`
	Output   string `json:"output"`
	Dataset  string `json:"dataset"`
	RuleRef  string `json:"ruleRef"`
	Rejected []struct {
		Operator string `json:"operator"`
		Reason   string `json:"reason"`
	} `json:"rejected"`
}

// developedOperator 是本次编排中开发并发布的算子。
type developedOperator struct {
	Code    string `json:"code"`
	Version int    `json:"version"`
	Name    string `json:"name"`
	// Used 表示最终的加工结果用到了它；没有用到的在编排结束后停用。
	Used bool `json:"used"`
}

// operatorDeveloper 开发并发布一个算子。verify 在提交前执行通用性检查与试跑，返回需要修正的问题。
type operatorDeveloper func(ctx context.Context, demand operatorDemand, budget time.Duration, verify func(engine.CustomOperator) (string, error)) (*engine.CustomOperator, error)

// requestOperatorTool 是提交算子需求的工具。
func requestOperatorTool() mcpToolDefinition {
	text := func(description string) body { return body{"type": "string", "description": description} }
	return mcpToolDefinition{
		Name: "request_operator",
		Description: "内置步骤、自订算子与组合算子都无法表达规则要求的处理时，向算子开发智能体提交需求。平台先核对是否已有相近的算子；没有时由开发智能体编写、测试并发布，" +
			fmt.Sprintf("通常需要半分钟到一分半，完成后返回用法与可直接使用的 replacement 步骤，你在原任务中继续编排。一次编排最多 %d 个。", operatorRequestLimit) +
			"算子须能用于其他数据与场景：用通用说法描述处理，不要写业务对象、具体取值或当前字段名。",
		InputSchema: body{"type": "object", "properties": body{
			"name":    text("通用名称，例如「累计占比分级」"),
			"purpose": text("要做的处理：步骤、口径、边界与空值怎么处理。用通用说法，不写当前业务的字段名与取值"),
			"inputs": body{"type": "array", "minItems": 1, "description": "需要读取的输入字段", "items": body{"type": "object", "properties": body{
				"name":        text("通用名称，例如「数值字段」「分组字段」，将成为算子的字段参数"),
				"type":        body{"type": "string", "enum": []string{"string", "integer", "decimal", "date", "boolean"}},
				"field":       text("当前数据中对应的字段名，只用于试跑，不会告诉开发智能体"),
				"description": text("字段的含义"),
			}, "required": []string{"name", "type", "field"}}},
			"adjustable": body{"type": "array", "description": "需要可调整的取值，例如阈值、名次、新字段名称", "items": body{"type": "object", "properties": body{
				"name":        text("参数名称"),
				"type":        body{"type": "string", "enum": []string{"number", "text", "boolean", "date"}},
				"value":       body{"description": "当前规则要求的取值"},
				"description": text("含义"),
			}, "required": []string{"name", "type", "value"}}},
			"output":  text("输出结果：行数怎样变化，新增哪些字段，各取值代表什么"),
			"dataset": text("用来试跑的数据集，d1… 或 p1…"),
			"ruleRef": text("对应的规则编号"),
			"rejected": body{"type": "array", "description": "已核对但不适用的算子；平台返回相近算子后仍需开发时必填", "items": body{"type": "object", "properties": body{
				"operator": text("算子编码"), "reason": text("不适用的原因"),
			}, "required": []string{"operator", "reason"}}},
		}, "required": []string{"name", "purpose", "inputs", "output", "dataset"}},
	}
}

// requestOperator 处理 request_operator。同一时刻只开发一个，后到的需求可以用上刚发布的算子。
func (h *ruleConfigMCPHandler) requestOperator(ctx context.Context, raw json.RawMessage) mcpToolResult {
	if h.job.develop == nil {
		return mcpToolError(body{"error": "当前任务不能开发新算子，请用内置步骤或已有算子编排"})
	}
	var demand operatorDemand
	if err := json.Unmarshal(raw, &demand); err != nil {
		return mcpToolError(body{"error": "参数格式错误：" + err.Error()})
	}
	input, ok := h.resolveDataset(demand.Dataset)
	if !ok {
		return mcpToolError(body{"error": fmt.Sprintf("unknown dataset %q; available: %s", demand.Dataset, strings.Join(h.datasetChoices(), ", "))})
	}
	if problem := demand.check(input); problem != "" {
		return mcpToolError(body{"error": problem})
	}
	h.developing.Lock()
	defer h.developing.Unlock()
	if near := h.nearOperators(demand); len(near) > 0 {
		return mcpToolError(body{"error": "已有相近的算子，请先核对 description、parameters 与 output：适用就直接使用；确实不适用时，在 rejected 中逐个写明原因后重新提交。", "operators": matchCards(near)})
	}
	h.mu.Lock()
	count := h.operatorRequests
	h.mu.Unlock()
	if count >= operatorRequestLimit {
		return mcpToolError(body{"error": fmt.Sprintf("本次编排已开发 %d 个算子，不能再提交。请用现有算子与内置步骤尽量实现，仍无法实现的规则在结论中说明，不要编造结果。", count)})
	}
	budget := operatorDevelopBudget
	if !h.stageDeadline.IsZero() {
		budget = min(budget, time.Until(h.stageDeadline)-operatorDevelopReserve)
	}
	if budget < operatorDevelopMinimum {
		return mcpToolError(body{"error": "剩余时间不足以开发新算子，请用现有算子与内置步骤完成，无法实现的规则在结论中说明。"})
	}
	h.mu.Lock()
	h.operatorRequests++
	h.mu.Unlock()
	// 客户端断开不影响已开始的开发；运行整体被取消时随之停止。
	d, err := h.job.develop(ctx, demand, budget, func(d engine.CustomOperator) (string, error) { return h.verifyGeneral(ctx, demand, input, d) })
	if err != nil {
		return mcpToolError(body{"error": "算子开发没有完成：" + asProblem(err).Message + "。请改用内置步骤或已有算子；仍无法实现的规则在结论中说明，不要编造结果。"})
	}
	h.job.scripts.add(*d)
	h.mu.Lock()
	h.developed = append(h.developed, developedOperator{Code: d.Code, Version: d.Version, Name: d.Name})
	h.mu.Unlock()
	step := body{"op": "custom", "operator": d.Code, "version": d.Version, "args": demand.arguments(*d)}
	if demand.RuleRef != "" {
		step["ruleRef"] = demand.RuleRef
	}
	return mcpToolOK(body{"developed": scriptCard(*d), "step": step, "notice": "算子已发布并用当前数据试跑通过。把 step 写入 process_dataset 的 steps 继续编排；需要调整取值时修改 args。"})
}

// check 核对需求是否完整、字段是否存在，不完整时说明怎样修改。
func (demand *operatorDemand) check(input conclusionDatasetInput) string {
	demand.Name, demand.Purpose, demand.Output = strings.TrimSpace(demand.Name), strings.TrimSpace(demand.Purpose), strings.TrimSpace(demand.Output)
	if demand.Name == "" || utf8.RuneCountInString(demand.Purpose) < 10 || utf8.RuneCountInString(demand.Purpose) > 1500 || demand.Output == "" || utf8.RuneCountInString(demand.Output) > 600 {
		return "请写明 name、purpose（10 至 1500 字）与 output（不超过 600 字）"
	}
	if len(demand.Inputs) == 0 || len(demand.Inputs)+len(demand.Adjustable) > 12 {
		return "请列出 1 个以上的输入字段；输入与可调取值合计不超过 12 个"
	}
	seen := map[string]bool{}
	for i := range demand.Inputs {
		in := &demand.Inputs[i]
		in.Name = strings.TrimSpace(in.Name)
		if !scriptParameterName.MatchString(in.Name) || seen[in.Name] {
			return "输入名称「" + in.Name + "」无效或重复：以文字开头，只含文字、数字与下划线"
		}
		seen[in.Name] = true
		if _, ok := resolveDatasetColumn(input.Columns, firstRow(input.Rows), in.Field); !ok {
			return fmt.Sprintf("数据集 %s 中没有字段「%s」；可用字段：%s", input.ID, in.Field, columnFieldList(input.Columns, 40))
		}
	}
	for i := range demand.Adjustable {
		a := &demand.Adjustable[i]
		a.Name = strings.TrimSpace(a.Name)
		if !scriptParameterName.MatchString(a.Name) || seen[a.Name] {
			return "可调取值名称「" + a.Name + "」无效或重复"
		}
		seen[a.Name] = true
		if _, err := scriptValue(engine.ScriptParameter{Name: a.Name, Type: a.Type}, a.Value); err != nil {
			return err.Error()
		}
	}
	return ""
}

// nearOperators 返回可能已满足需求、且编排智能体没有说明为何不用的算子。
func (h *ruleConfigMCPHandler) nearOperators(demand operatorDemand) []operatorMatch {
	var out []operatorMatch
	for _, m := range rankOperators(h.job.scripts.all(), demand.Name+" "+demand.Purpose, "", h.job.semantic, 3) {
		answered := slices.ContainsFunc(demand.Rejected, func(r struct {
			Operator string `json:"operator"`
			Reason   string `json:"reason"`
		}) bool {
			return strings.TrimSpace(r.Operator) == m.definition.Code && strings.TrimSpace(r.Reason) != ""
		})
		if m.score >= operatorNearScore && !answered {
			out = append(out, m)
		}
	}
	return out
}

// arguments 把需求中的字段与取值对应到算子参数；开发时增加的其他参数使用默认值。
func (demand operatorDemand) arguments(d engine.CustomOperator) map[string]any {
	out := map[string]any{}
	for _, in := range demand.Inputs {
		out[in.Name] = in.Field
	}
	for _, a := range demand.Adjustable {
		if slices.ContainsFunc(d.Parameters, func(p engine.ScriptParameter) bool { return p.Name == a.Name }) {
			out[a.Name] = a.Value
		}
	}
	return out
}

var (
	// scriptNotes 匹配脚本中的三引号说明与注释，检查写死内容时忽略。
	scriptNotes = regexp.MustCompile(`(?s)""".*?"""|'''.*?'''|#[^\n]*`)
	// scriptLiterals 匹配脚本中的字符串。
	scriptLiterals = regexp.MustCompile(`"((?:[^"\\\n]|\\.)*)"|'((?:[^'\\\n]|\\.)*)'`)
)

// verifyGeneral 检查算子是否通用并能处理当前数据：参数与需求对应，脚本没有写死字段名与业务取值，
// 字段改名后结果不变，用当前数据集完整执行一次通过。返回的问题只含开发智能体自己写下的内容，不带数据取值。
func (h *ruleConfigMCPHandler) verifyGeneral(ctx context.Context, demand operatorDemand, input conclusionDatasetInput, d engine.CustomOperator) (string, error) {
	parameter := func(name string) *engine.ScriptParameter {
		for i := range d.Parameters {
			if d.Parameters[i].Name == name {
				return &d.Parameters[i]
			}
		}
		return nil
	}
	for _, in := range demand.Inputs {
		if p := parameter(in.Name); p == nil || p.Type != "field" {
			return "缺少需求中的字段参数「" + in.Name + "」：须以这个名称声明，type 为 field", nil
		}
	}
	for _, a := range demand.Adjustable {
		if p := parameter(a.Name); p == nil || p.Type != a.Type {
			return "缺少需求中的可调参数「" + a.Name + "」：须以这个名称声明，type 为 " + a.Type, nil
		}
	}
	if text := hardcoded(d, input); text != "" {
		return "脚本中写死了「" + text + "」：它是某份数据的字段名或取值，换一份数据就不适用。请改为参数，或换成不依赖具体业务的写法", nil
	}
	args := demand.arguments(d)
	plain, problem, err := h.trialOperator(ctx, d, input, args)
	if problem != "" || err != nil {
		return problem, err
	}
	renamed, names := renameFields(input)
	other := map[string]any{}
	for key, value := range args {
		other[key] = value
	}
	for _, in := range demand.Inputs {
		field, _ := resolveDatasetColumn(input.Columns, firstRow(input.Rows), in.Field)
		other[in.Name] = names[field]
	}
	again, problem, err := h.trialOperator(ctx, d, renamed, other)
	if err != nil {
		return "", err
	}
	if problem != "" || !sameRenamed(plain, again, names) {
		return "把数据的字段全部改名后结果不同，说明脚本依赖具体的字段名。请只通过字段参数读取，并原样保留其他字段", nil
	}
	return "", nil
}

// trialOperator 用给定数据完整执行一次算子。失败原因只给出类型与行号，避免把数据取值带给开发智能体。
func (h *ruleConfigMCPHandler) trialOperator(ctx context.Context, d engine.CustomOperator, input conclusionDatasetInput, args map[string]any) ([]processedRow, string, error) {
	d.Version = 1
	set := &scriptSet{ctx: ctx, list: []engine.CustomOperator{d}, run: h.job.scripts.run}
	var failure *scriptFailure
	set.run = func(ctx context.Context, task scriptTask) (scriptResult, error) {
		result, err := h.job.scripts.run(ctx, task)
		failure = result.Failure
		return result, err
	}
	steps := []mcpProcessStep{{Op: "custom", Operator: d.Code, Version: 1, Args: args}}
	if err := set.bind(steps); err != nil {
		return nil, "用实际数据试跑时参数无效：" + err.Error(), nil
	}
	rows := make([]processedRow, len(input.Rows))
	for i, row := range input.Rows {
		rows[i] = processedRow{data: row, src: []int{i + 1}}
	}
	out, _, _, err := processCustom(rows, slices.Clone(input.Columns), steps[0])
	switch {
	case failure != nil:
		return nil, fmt.Sprintf("用 %d 行实际数据试跑时，脚本第 %d 行出现 %s。请考虑空值、类型与边界情况", len(rows), failure.Line, failure.Type), nil
	case errors.As(err, new(missingFieldError)):
		return nil, "用实际数据试跑时字段参数无效：「字段」类型只用于已有的输入字段，新增字段的名称用文本类型", nil
	case err != nil:
		return nil, "", err
	}
	return out, "", nil
}

// hardcoded 返回脚本中写死的字段名或业务取值，没有时为空。参数名称本身不算。
func hardcoded(d engine.CustomOperator, input conclusionDatasetInput) string {
	names := map[string]bool{}
	add := func(text string) {
		if text = strings.TrimSpace(text); utf8.RuneCountInString(text) >= 2 {
			names[text] = true
		}
	}
	for _, c := range input.Columns {
		add(c.Field)
		add(c.Label)
		if c.Type != "string" && c.Type != "" {
			continue
		}
		seen := map[string]bool{}
		for _, row := range input.Rows {
			if len(seen) >= hardcodedSample {
				break
			}
			if text, ok := row[c.Field].(string); ok && !seen[text] {
				seen[text] = true
				add(text)
			}
		}
	}
	for _, p := range d.Parameters {
		delete(names, p.Name)
	}
	for _, m := range scriptLiterals.FindAllStringSubmatch(scriptNotes.ReplaceAllString(d.Script, ""), -1) {
		if text := m[1] + m[2]; names[strings.TrimSpace(text)] {
			return text
		}
	}
	return ""
}

// renameFields 把全部字段换成无业务含义的名称，返回新数据与原字段到新名称的对应。
func renameFields(input conclusionDatasetInput) (conclusionDatasetInput, map[string]string) {
	out := input
	out.Columns, out.Rows = make([]engine.Column, len(input.Columns)), make([]body, len(input.Rows))
	names := map[string]string{}
	for i, c := range input.Columns {
		name := fmt.Sprintf("Zq%dfx", i+1)
		names[c.Field] = name
		c.Field, c.Label, c.FieldID = name, name, name
		out.Columns[i] = c
	}
	for i, row := range input.Rows {
		next := body{}
		for field, value := range row {
			if name, ok := names[field]; ok {
				field = name
			}
			next[field] = value
		}
		out.Rows[i] = next
	}
	return out, names
}

// sameRenamed 比较改名前后的结果：行数、来源与取值一致。由字段名拼出的新字段按对应名称还原后比较；
// 名称出现在取值中（例如行转列后的字段名）同样还原。
func sameRenamed(plain, renamed []processedRow, names map[string]string) bool {
	if len(plain) != len(renamed) {
		return false
	}
	pairs := make([]string, 0, len(names)*2)
	for field, name := range names {
		pairs = append(pairs, name, field)
	}
	back := strings.NewReplacer(pairs...)
	for i := range plain {
		row := body{}
		for field, value := range renamed[i].data {
			if text, ok := value.(string); ok {
				value = back.Replace(text)
			}
			row[back.Replace(field)] = value
		}
		if !slices.Equal(plain[i].src, renamed[i].src) || jsonFingerprint(row) != jsonFingerprint(plain[i].data) {
			return false
		}
	}
	return true
}

// operatorDeveloperFor 返回为一次编排开发算子的方法。开发由算子编写技能完成，过程写入同一份工作日志；
// 发布在独立事务中进行，账号与编排者相同。
func (s *Server) operatorDeveloperFor(rq *request, unit string) operatorDeveloper {
	activityCtx := rq.r.Context()
	return func(_ context.Context, demand operatorDemand, budget time.Duration, verify func(engine.CustomOperator) (string, error)) (*engine.CustomOperator, error) {
		ctx, cancel := context.WithTimeout(activityCtx, budget+10*time.Second)
		defer cancel()
		prefix := "算子开发「" + demand.Name + "」· "
		log := func(stage, message string) { _ = rulePreviewStep(activityCtx, stage, "process", prefix+message) }
		log("executing", "没有可用的算子，已把需求交给算子开发智能体。")
		existing, err := s.ownedOperatorCodes(ctx, rq)
		if err != nil {
			return nil, err
		}
		inputs, adjustable := []body{}, []body{}
		for _, in := range demand.Inputs {
			inputs = append(inputs, body{"name": in.Name, "type": in.Type, "description": in.Description})
		}
		for _, a := range demand.Adjustable {
			adjustable = append(adjustable, body{"name": a.Name, "type": a.Type, "default": a.Value, "description": a.Description})
		}
		part := *rq
		part.r = rq.r.WithContext(ctx)
		source := "编排「" + unit + "」时自动开发"
		handler := &scriptAuthorHandler{
			request: body{"requirement": demand.Name + "：" + demand.Purpose + "\n输出：" + demand.Output, "generic": true, "inputs": inputs, "adjustable": adjustable,
				"categories": categoryNames(), "keepRows": false, "template": operatorTemplate, "modules": scriptModules(ctx), "existingOperators": existing},
			normalize: func(d engine.CustomOperator) (engine.CustomOperator, error) {
				d.Source = source
				return normalizeOperator(d, nil)
			},
			test:   func(d engine.CustomOperator, test scriptTest) (body, error) { return s.testScript(&part, d, test) },
			verify: verify, budget: budget,
		}
		meta := mcpSessionMeta{TenantID: rq.tenant.ID, Actor: rq.account.user, Mode: "preview"}
		outcome, err := s.runScriptAuthor(ctx, meta, demand.Name, handler, func(event piActivity) error {
			event.Message, event.Step = prefix+event.Message, "process"
			if stream, ok := activityCtx.Value(piPreviewActivityKey{}).(*previewStream); ok {
				return stream.sendPiActivity(event)
			}
			return nil
		})
		if err != nil {
			log("repairing", "开发没有完成，编排将改用其他方式。")
			return nil, err
		}
		if len(outcome.Questions) > 0 {
			return nil, issue(422, "OPERATOR_REQUEST_UNCLEAR", "需求不够明确："+strings.Join(outcome.Questions, "；"), "")
		}
		d, err := s.publishDeveloped(ctx, rq, *outcome, demand)
		if err != nil {
			return nil, err
		}
		log("executing", fmt.Sprintf("已通过测试、通用性检查与试跑，发布为「%s」v%d，继续编排。", d.Name, d.Version))
		return d, nil
	}
}

// ownedOperatorCodes 列出当前账号用过的算子编码（含草稿与已停用版本），开发时避免重名。
func (s *Server) ownedOperatorCodes(ctx context.Context, rq *request) ([]body, error) {
	rows, err := s.store.db.Query(ctx, `SELECT DISTINCT code,definition->>'name' FROM (
		SELECT code,definition FROM rulehub_operator_versions WHERE tenant_id=$1 AND owner_id=$2
		UNION ALL SELECT code,definition FROM rulehub_script_drafts WHERE tenant_id=$1 AND owner_id=$2) o ORDER BY code LIMIT 300`, rq.tenant.ID, rq.account.user)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (body, error) {
		var code, name string
		err := row.Scan(&code, &name)
		return body{"code": code, "name": name}, err
	})
}

// publishDeveloped 保存草稿并发布第一个版本。编码已被使用时自动加上序号。
func (s *Server) publishDeveloped(ctx context.Context, rq *request, outcome scriptAuthorOutcome, demand operatorDemand) (*engine.CustomOperator, error) {
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	part := *rq
	part.tx, part.r = tx, rq.r.WithContext(ctx)
	d := outcome.Definition
	base := d.Code
	for n := 2; ; n++ {
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM rulehub_operator_versions WHERE tenant_id=$1 AND owner_id=$2 AND code=$3)
			OR EXISTS(SELECT 1 FROM rulehub_script_drafts WHERE tenant_id=$1 AND owner_id=$2 AND code=$3)`, rq.tenant.ID, rq.account.user, d.Code).Scan(&taken); err != nil {
			return nil, err
		}
		if !taken {
			break
		}
		suffix := fmt.Sprintf("_%d", n)
		d.Code = base[:min(len(base), 48-len(suffix))] + suffix
	}
	d.Example = scriptUsage(d)
	history := []scriptTurn{{Requirement: d.Source + "。" + demand.Purpose, Reply: outcome.Summary}}
	if err := part.saveScriptDraft(d, outcome.Test, history, 0); err != nil {
		return nil, err
	}
	if d.Version, err = part.publishScript(d, "orchestrated:"+jsonFingerprint(d)); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.operatorVectors.index(s, rq.tenant.ID, rq.account.user, []engine.CustomOperator{d})
	slog.InfoContext(ctx, "operator developed for orchestration", "operator", d.Code, "version", d.Version)
	return &d, nil
}

// settleDeveloped 在编排结束后标出实际用到的算子，其余停用，避免清单堆积。停用失败只记录日志。
func (s *Server) settleDeveloped(rq *request, list []developedOperator, used []engine.CustomOperator) []developedOperator {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(rq.r.Context()), 5*time.Second)
	defer cancel()
	for i := range list {
		list[i].Used = slices.ContainsFunc(used, func(d engine.CustomOperator) bool { return d.Code == list[i].Code && d.Version == list[i].Version })
		if list[i].Used {
			continue
		}
		if _, err := s.store.db.Exec(ctx, `UPDATE rulehub_operator_versions SET retired_at=now() WHERE tenant_id=$1 AND owner_id=$2 AND code=$3 AND version=$4 AND retired_at IS NULL`,
			rq.tenant.ID, rq.account.user, list[i].Code, list[i].Version); err != nil {
			slog.Error("retire unused operator", "operator", list[i].Code, "error", err)
		}
	}
	return list
}

// currentOperatorCards 重新读取可用算子的说明，用于更新缓存键；读取失败时返回空列表，只影响下次能否命中缓存。
func (s *Server) currentOperatorCards(rq *request) []body {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(rq.r.Context()), 5*time.Second)
	defer cancel()
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil
	}
	defer tx.Rollback(ctx)
	part := *rq
	part.tx, part.r = tx, rq.r.WithContext(ctx)
	set, err := s.availableScripts(&part)
	if err != nil {
		return nil
	}
	return set.cards()
}
