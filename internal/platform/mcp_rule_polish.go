package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"rulehub/internal/engine"
)

const (
	// mcpRulePolishPath / mcpRulePolishDomain 是规则润色技能的 MCP 入口与会话域。
	mcpRulePolishPath   = "/internal/v1/mcp/rule-polish"
	mcpRulePolishDomain = "rule-polish"
	// rulePolishAttemptBudget 是润色技能单次运行的时长；技能最多运行两次。
	rulePolishAttemptBudget = 240 * time.Second
)

// rulePolishTask 是一次润色交给技能的全部输入：只有规则草稿、数据集名称、字段字典（含少量样例取值）
// 与参数定义，不含业务数据行。
type rulePolishTask struct {
	Title string
	Input body
	Sent  ruleDrafts
	// Fields 是各数据集的字段字典，用于核对样式渲染规则引用的字段。
	Fields map[string]optimizationDataset
	// Design 表示单元填写了设计思路（Input 的 design），提交时须整理出指标需求。
	Design bool
}

// datasetNames 返回润色结果可用的数据集编号与名称，用于按口径对齐规则的适用数据集。
func (task rulePolishTask) datasetNames() map[string]string {
	names := make(map[string]string, len(task.Fields))
	for id, ds := range task.Fields {
		names[id] = ds.Name
	}
	return names
}

// rulePolishMCPHandler 为一次润色提供读取上下文与提交结果两个工具。提交由平台逐项校验，
// 通过后保存为本次润色结果；校验不通过时把具体问题退回给技能修正。
type rulePolishMCPHandler struct {
	task   rulePolishTask
	mu     sync.Mutex
	result *engine.RuleOptimization
}

// accepted 返回已通过校验的润色结果；尚未提交或未通过时返回 nil。
func (h *rulePolishMCPHandler) accepted() *engine.RuleOptimization {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.result == nil {
		return nil
	}
	copy := *h.result
	return &copy
}

// polishCardSchema 是四类规则卡片的结构；逻辑卡片另可带断言与表述断言（结构见技能说明）。
func polishCardSchema(style bool) body {
	categories := []string{engine.CardCalculation, engine.CardFilter, engine.CardDisplay, engine.CardRender}
	if style {
		categories = []string{engine.CardDisplay, engine.CardRender}
	}
	colors := make([]string, 0, len(engine.RenderColors))
	for c := range engine.RenderColors {
		colors = append(colors, c)
	}
	slices.Sort(colors)
	properties := body{
		"title":    body{"type": "string", "description": "卡片标题（业务语言）"},
		"category": body{"type": "string", "enum": categories, "description": "calculation 计算规则、filter 过滤规则、display 展示规则（加工结果的排序、取前几项、字段、单位与精度）、render 样式渲染规则（结论中按条件标色、加粗、加标签）"},
		"renders": body{"type": "array", "description": "仅 render 卡片必填：按顺序取第一个命中的条件样式", "items": body{
			"type": "object",
			"properties": body{
				"datasetId":   body{"type": "string", "description": "条件字段所属数据集 ID；卡片只适用一个数据集时可省略"},
				"description": body{"type": "string"},
				"conditions":  body{"type": "array", "items": mcpFieldConditionSchema(), "description": "数据行满足的条件；省略表示其余全部行"},
				"match":       body{"type": "string", "enum": []string{"all", "any"}},
				"target":      body{"type": "string", "enum": []string{engine.RenderRow, engine.RenderField}, "description": "row 整行，field 某个字段的单元格"},
				"field":       body{"type": "string", "description": "target=field 时作用的字段"},
				"color":       body{"type": "string", "enum": colors},
				"bold":        body{"type": "boolean"},
				"badge":       body{"type": "string", "description": "可选：标签文字，至多 12 字"},
			},
			"required": []string{"target"},
		}},
		"instruction":   body{"type": "string", "description": "润色后明确、无歧义的业务指令"},
		"sourceRuleIds": body{"type": "array", "items": body{"type": "string"}, "description": "来源草稿的 ruleId"},
	}
	if !style {
		properties["assertions"] = body{"type": "array", "items": body{"type": "object"}, "description": "可选：平台据此核对加工结果的断言"}
		properties["statements"] = body{"type": "array", "items": body{"type": "object"}, "description": "可选：平台据此核对结论表述的断言"}
	}
	return body{"type": "object", "properties": properties, "required": []string{"title", "category", "instruction", "sourceRuleIds"}}
}

// tools 列出润色域的工具。
func (h *rulePolishMCPHandler) tools() []mcpToolDefinition {
	notes := body{"type": "array", "items": body{"type": "string"}}
	return []mcpToolDefinition{
		{
			Name: "get_polish_context",
			Description: "读取本次润色任务：分析单元名称、逻辑规则草稿与样式规则草稿（ruleId、指令、适用数据集）、" +
				"各数据集名称与字段字典（字段、业务标签、类型、少量样例取值、接口固有入参）以及可引用的参数。" +
				"填写了设计思路时另含 design，用来整理指标需求 metrics。重新润色时另含 previous（已生成的润色规则：总结、四类规则卡片、指标需求与冲突）与可选的 suggestion（用户对已生成规则的修改建议）。",
			InputSchema: body{"type": "object", "properties": body{}, "additionalProperties": false},
		},
		{
			Name: "submit_polished_rules",
			Description: "提交润色结果。每条启用草稿都要被同分组卡片（逻辑草稿 → logicCards，样式草稿 → styleCards）或 conflicts 覆盖；" +
				"每张卡片标注类别：计算规则 calculation、过滤规则 filter、展示规则 display、样式渲染规则 render（样式卡片只能是 display 或 render；render 卡片须写 renders）。一条草稿同时含过滤与计算时拆成多张卡片。" +
				"平台校验覆盖、类别、适用范围与断言字段；未通过时按反馈修正后重新提交全部内容。",
			InputSchema: body{
				"type": "object",
				"properties": body{
					"summary":    body{"type": "string", "description": "用业务语言总结整体规则要点"},
					"logicCards": body{"type": "array", "items": polishCardSchema(false)},
					"styleCards": body{"type": "array", "items": polishCardSchema(true)},
					"metrics": body{"type": "array", "description": "上下文含 design 时必填（没有点名指标时为空数组）：设计思路要求的指标", "items": body{"type": "object", "properties": body{
						"name":        body{"type": "string", "description": "指标的业务名称"},
						"instruction": body{"type": "string", "description": "统计对象、统计方式、分组维度、单位与小数位"},
						"basis":       body{"type": "string", "enum": []string{engine.MetricByRule, engine.MetricByField, engine.MetricMissing}, "description": "rule 规则草稿已规定口径；field 规则未规定但可由字段直接统计；missing 口径不明确或缺少字段"},
						"datasetIds":  body{"type": "array", "items": body{"type": "string"}, "description": "统计所用的主数据集；basis=field 时必填"},
						"ruleIds":     body{"type": "array", "items": body{"type": "string"}, "description": "规定口径的草稿 ruleId；basis=rule 时必填"},
						"note":        body{"type": "string", "description": "basis=missing 时说明缺少什么、需要补充什么规则"},
					}, "required": []string{"name", "instruction", "basis"}}},
					"datasetMentions": body{"type": "array", "description": "设计思路与草稿中同实际数据集名称不一致的写法；全部一致时为空数组", "items": body{"type": "object", "properties": body{
						"text":       body{"type": "string", "description": "原文中的写法，逐字摘录，至多 100 字"},
						"datasetIds": body{"type": "array", "items": body{"type": "string"}, "description": "对应的全部数据集 ID；unclear 时填写可能的候选"},
						"status":     body{"type": "string", "enum": []string{engine.MentionMapped, engine.MentionUnclear}, "description": "mapped 可以确定；unclear 无法确定，交作者确认"},
						"note":       body{"type": "string", "description": "unclear 时说明为什么无法确定"},
					}, "required": []string{"text", "status"}}},
					"changes":   notes,
					"conflicts": body{"type": "array", "items": body{"type": "object", "properties": body{"sourceRuleIds": body{"type": "array", "items": body{"type": "string"}}, "message": body{"type": "string"}}, "required": []string{"sourceRuleIds", "message"}}},
					"fieldNotes": body{"type": "array", "items": body{"type": "object", "properties": body{"sourceRuleIds": body{"type": "array", "items": body{"type": "string"}}, "datasetIds": body{"type": "array", "items": body{"type": "string"}}, "message": body{"type": "string", "description": "哪里对不上"},
						"action":  body{"type": "string", "description": "怎样修改：改用哪个字段或取值，或需要关联什么数据"},
						"example": body{"type": "string", "description": "修改后的完整草稿文字；没有可用字段时省略"}}, "required": []string{"sourceRuleIds", "message", "action"}}},
					"advice": body{"type": "array", "description": "需要作者修改、补充或确认的事项；没有时为空数组", "items": body{"type": "object", "properties": body{
						"level":         body{"type": "string", "enum": []string{engine.AdviceRequired, engine.AdviceRecommended, engine.AdviceConfirm}, "description": "required 不改会影响结果；recommended 补充后更完整；confirm 已按默认口径处理，认可则不用改"},
						"target":        body{"type": "string", "enum": []string{engine.AdviceLogic, engine.AdviceStyle, engine.AdviceDesign, engine.AdviceDatasets, engine.AdviceParameters}, "description": "到哪里修改：logic 逻辑规则草稿；style 样式规则草稿；design 设计思路；datasets 关联的数据集；parameters 参数"},
						"title":         body{"type": "string", "description": "一句话写明要做什么，以动词开头，例如「补充利润走势的计算口径」"},
						"issue":         body{"type": "string", "description": "现在有什么问题、会造成什么影响"},
						"action":        body{"type": "string", "description": "具体怎样改：增加、删除或改写哪句话，写明字段、口径与取值"},
						"example":       body{"type": "string", "description": "target 为 logic 或 style 时填写：可以原样放进草稿的完整规则文字"},
						"sourceRuleIds": body{"type": "array", "items": body{"type": "string"}, "description": "要改写的草稿 ruleId；需要新增草稿时为空"},
						"datasetIds":    body{"type": "array", "items": body{"type": "string"}, "description": "涉及的数据集 ID；新增草稿时即适用的数据集"},
					}, "required": []string{"level", "target", "title", "issue", "action"}}},
					"statementContext": body{"type": "array", "items": body{"type": "object", "properties": body{"name": body{"type": "string"}, "description": body{"type": "string"}}, "required": []string{"name", "description"}}},
				},
				"required": []string{"logicCards", "styleCards", "changes", "conflicts"},
			},
		},
	}
}

// call 分派一次工具调用。
func (h *rulePolishMCPHandler) call(_ context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	switch name {
	case "get_polish_context":
		payload := body{"title": h.task.Title}
		for k, v := range h.task.Input {
			payload[k] = v
		}
		return mcpToolOK(payload)
	case "submit_polished_rules":
		return h.submit(rawArgs)
	default:
		return mcpToolError(body{"error": "unknown tool: " + name})
	}
}

// submit 先给出逐项可修正的问题（覆盖、分组、类别），再按平台既有规则校验结构、适用范围与断言。
func (h *rulePolishMCPHandler) submit(rawArgs json.RawMessage) mcpToolResult {
	rawArgs = normalizePolish(rawArgs)
	errs := append(polishSubmissionIssues(rawArgs, h.task.Sent, h.task.Fields), metricIssues(rawArgs, h.task)...)
	if len(errs) > 0 {
		feedback := "润色结果未通过校验，请修正后重新提交全部内容：\n- " + strings.Join(errs, "\n- ")
		return mcpToolError(body{"accepted": false, "errors": errs, "feedback": feedback})
	}
	result, feedback, ok := parsePolisherOutput(string(rawArgs), h.task.Sent)
	if ok {
		normalizeRenderFields(&result, h.task.Fields)
		// 规则文字写明要「同比口径」而卡片绑在「实际趋势」数据集上时，规则在数据上无法执行，
		// 这里按口径把卡片换到同一份数据的对应口径数据集，并一起调整断言的数据集（见 rule_measure_scope.go）。
		alignRuleScopes(&result, h.task.datasetNames())
		numberMetrics(&result)
		ok = engine.ValidateRuleOptimization(result, h.task.Sent.Logic, h.task.Sent.Style)
		feedback = "样式渲染规则不完整，或写明的数据集不在卡片的适用范围内"
	}
	if !ok {
		return mcpToolError(body{"accepted": false, "feedback": "润色结果未通过校验：" + feedback + "。请修正后重新提交全部内容。"})
	}
	h.mu.Lock()
	h.result = &result
	h.mu.Unlock()
	return mcpToolOK(body{"accepted": true, "conclusion": body{
		"logicCards": len(result.LogicCards), "styleCards": len(result.StyleCards), "conflicts": len(result.Conflicts),
	}})
}

// metricIssues 逐项核对指标需求：填写了设计思路时必须给出 metrics，没有设计思路时不得臆造。
func metricIssues(rawArgs json.RawMessage, task rulePolishTask) []string {
	var args struct {
		Metrics *[]engine.MetricDemand `json:"metrics"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return []string{"metrics 格式错误：" + err.Error()}
	}
	switch {
	case task.Design && args.Metrics == nil:
		return []string{"缺少 metrics：请整理设计思路（design）要求的指标；没有点名指标时提交空数组"}
	case args.Metrics == nil:
		return nil
	case !task.Design && len(*args.Metrics) > 0:
		return []string{"本单元没有填写设计思路，metrics 须为空"}
	case len(*args.Metrics) > engine.MaxMetricDemands:
		return []string{fmt.Sprintf("metrics 至多 %d 项，请合并同类指标", engine.MaxMetricDemands)}
	}
	rules := map[string]bool{}
	for _, rule := range slices.Concat(task.Sent.Logic, task.Sent.Style) {
		rules[rule.RuleID] = true
	}
	datasets := slices.Sorted(maps.Keys(task.Fields))
	var errs []string
	names := map[string]bool{}
	for i, item := range *args.Metrics {
		problem := item.Problem(datasets, rules)
		if problem == "" && names[strings.TrimSpace(item.Name)] {
			problem = "指标名称重复"
		}
		if problem != "" {
			errs = append(errs, fmt.Sprintf("metrics[%d]「%s」：%s", i, item.Name, problem))
		}
		names[strings.TrimSpace(item.Name)] = true
	}
	return errs
}

// numberMetrics 按名称生成稳定编号：重新润色后同名指标编号不变，发布时才能与上一版比较。
func numberMetrics(result *engine.RuleOptimization) {
	for i := range result.Metrics {
		item := &result.Metrics[i]
		item.Name = strings.TrimSpace(item.Name)
		item.ID = "metric_" + fingerprint(item.Name)[:12]
	}
}

// polishSubmissionIssues 列出提交中可以逐条指出的问题：卡片缺少字段或类别、类别与分组不符、
// 引用了不存在或其他分组的草稿、启用草稿未被覆盖。返回空表示交给结构校验继续检查。
func polishSubmissionIssues(rawArgs json.RawMessage, sent ruleDrafts, fields map[string]optimizationDataset) []string {
	var args struct {
		LogicCards []engine.RuleCard     `json:"logicCards"`
		StyleCards []engine.RuleCard     `json:"styleCards"`
		Conflicts  []engine.RuleConflict `json:"conflicts"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return []string{"JSON 参数格式错误：" + err.Error()}
	}
	group := map[string]string{}
	for _, r := range sent.Logic {
		group[r.RuleID] = "logic"
	}
	for _, r := range sent.Style {
		group[r.RuleID] = "style"
	}
	covered := map[string]bool{}
	var errs []string
	check := func(kind string, cards []engine.RuleCard) {
		for i, card := range cards {
			name := fmt.Sprintf("%s[%d]「%s」", map[string]string{"logic": "logicCards", "style": "styleCards"}[kind], i, card.Title)
			if strings.TrimSpace(card.Title) == "" || strings.TrimSpace(card.Instruction) == "" {
				errs = append(errs, name+"：标题与指令不能为空")
			}
			switch {
			case card.Category == "":
				errs = append(errs, name+"：缺少类别 category（calculation、filter 或 display）")
			case kind == "style" && card.Category != engine.CardDisplay && card.Category != engine.CardRender:
				errs = append(errs, name+"：样式草稿只能润色为展示规则（display）或样式渲染规则（render）")
			case !slices.Contains([]string{engine.CardCalculation, engine.CardFilter, engine.CardDisplay, engine.CardRender}, card.Category):
				errs = append(errs, name+"：类别只能是 calculation、filter、display 或 render")
			}
			errs = append(errs, renderIssues(name, card, fields)...)
			if len(card.SourceRuleIDs) == 0 {
				errs = append(errs, name+"：缺少来源草稿 sourceRuleIds")
			}
			for _, id := range card.SourceRuleIDs {
				switch group[id] {
				case "":
					errs = append(errs, fmt.Sprintf("%s：%s 不是本次的规则草稿", name, id))
				case kind:
					covered[id] = true
				default:
					errs = append(errs, fmt.Sprintf("%s：%s 属于另一组草稿，逻辑草稿放 logicCards，样式草稿放 styleCards", name, id))
				}
			}
		}
	}
	check("logic", args.LogicCards)
	check("style", args.StyleCards)
	for _, c := range args.Conflicts {
		for _, id := range c.SourceRuleIDs {
			covered[id] = true
		}
	}
	for _, rules := range [][]engine.AgentRule{sent.Logic, sent.Style} {
		for _, r := range rules {
			if !covered[r.RuleID] {
				errs = append(errs, fmt.Sprintf("草稿 %s「%s」没有被任何卡片或冲突覆盖", r.RuleID, r.Instruction))
			}
		}
	}
	return errs
}

// renderIssues 检查一张卡片的样式渲染规则：render 卡片必须写 renders，其他卡片不能写；
// 每条规则结构有效，引用的数据集与字段在字段字典中存在（字段名或业务标签均可）。
func renderIssues(name string, card engine.RuleCard, fields map[string]optimizationDataset) []string {
	if card.Category != engine.CardRender {
		if len(card.Renders) > 0 {
			return []string{name + "：只有样式渲染规则（render）可以写 renders"}
		}
		return nil
	}
	if len(card.Renders) == 0 {
		return []string{name + "：样式渲染规则须在 renders 中写明条件、作用对象（整行或字段）与样式"}
	}
	if len(card.Renders) > engine.MaxCardRenders {
		return []string{fmt.Sprintf("%s：renders 至多 %d 条", name, engine.MaxCardRenders)}
	}
	var errs []string
	for i, r := range card.Renders {
		label := fmt.Sprintf("%s.renders[%d]", name, i)
		if !r.Valid() {
			errs = append(errs, label+"：target 须为 row 或 field（field 须写字段），至少设置 color、bold、badge 之一，color 只能用调色板中的颜色，条件运算符须有效")
			continue
		}
		var scopes []optimizationDataset
		if r.DatasetID != "" {
			ds, ok := fields[r.DatasetID]
			if !ok {
				errs = append(errs, fmt.Sprintf("%s：数据集 %s 不存在", label, r.DatasetID))
				continue
			}
			scopes = append(scopes, ds)
		} else {
			for _, ds := range fields {
				scopes = append(scopes, ds)
			}
		}
		names := make([]string, 0, len(r.Conditions)+1)
		for _, c := range r.Conditions {
			names = append(names, c.Field)
		}
		if r.Target == engine.RenderField {
			names = append(names, r.Field)
		}
		for _, n := range names {
			if !slices.ContainsFunc(scopes, func(ds optimizationDataset) bool { _, ok := renderFieldName(ds, n); return ok || ds.Unavailable != "" }) {
				errs = append(errs, fmt.Sprintf("%s：字段「%s」不在字段字典中", label, n))
			}
		}
	}
	return errs
}

// renderFieldName 按字段名或业务标签在数据集字段字典中找到字段，返回规范字段名。
func renderFieldName(ds optimizationDataset, name string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", false
	}
	for _, f := range ds.Fields {
		if f.Field == name {
			return f.Field, true
		}
	}
	for _, f := range ds.Fields {
		if f.Label == name || strings.EqualFold(f.Field, name) {
			return f.Field, true
		}
	}
	return "", false
}

// normalizeRenderFields 把渲染规则中的字段统一为字段字典中的字段名；卡片只适用一个数据集时补上数据集。
func normalizeRenderFields(result *engine.RuleOptimization, fields map[string]optimizationDataset) {
	for _, group := range [][]engine.RuleCard{result.LogicCards, result.StyleCards} {
		for i := range group {
			card := &group[i]
			var scopes []string
			for id := range fields {
				if card.AppliesToDataset(id) {
					scopes = append(scopes, id)
				}
			}
			for j := range card.Renders {
				r := &card.Renders[j]
				if r.DatasetID == "" && len(scopes) == 1 {
					r.DatasetID = scopes[0]
				}
				ds, ok := fields[r.DatasetID]
				if !ok {
					continue
				}
				if n, ok := renderFieldName(ds, r.Field); ok {
					r.Field = n
				}
				for k := range r.Conditions {
					if n, ok := renderFieldName(ds, r.Conditions[k].Field); ok {
						r.Conditions[k].Field = n
					}
				}
			}
		}
	}
}

// runRulePolish 通过 DeerFlow 智能体运行规则润色技能，返回平台校验通过的润色结果。
// 技能只经 MCP 读取草稿与字段字典并提交结果，不接触业务数据行；运行过程推送到 activity。
func (s *Server) runRulePolish(ctx context.Context, meta mcpSessionMeta, task rulePolishTask, activity func(piActivity) error) (engine.RuleOptimization, error) {
	agent := s.skillAgent()
	if agent == nil {
		return engine.RuleOptimization{}, issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用规则润色智能体", "")
	}
	handler := &rulePolishMCPHandler{task: task}
	token, cleanup := s.mcp.register(mcpRulePolishDomain, meta, handler, 2*rulePolishAttemptBudget+time.Minute)
	defer cleanup()
	ctx = withoutConclusionRelay(ctx)
	ctx = context.WithValue(ctx, piBudgetKey{}, rulePolishAttemptBudget)
	ctx = context.WithValue(ctx, piBudgetAllowanceKey{}, time.Duration(0))
	reqBody := unifiedAgentRequest{
		accepted:       func() bool { return handler.accepted() != nil },
		Skill:          mcpRulePolishDomain,
		MCPURL:         s.mcpEndpointURL(mcpRulePolishDomain),
		ExecutionToken: token,
		Task:           &unifiedAgentTask{Title: task.Title, Mode: meta.Mode},
	}
	started := time.Now()
	var returned json.RawMessage
	err := agent.runSkillWithActivity(ctx, reqBody, &returned, activity, func() error {
		if handler.accepted() == nil {
			return invalidPiOutput()
		}
		return nil
	})
	slog.InfoContext(ctx, "rule polish run finished", "logic", len(task.Sent.Logic), "style", len(task.Sent.Style),
		"duration_ms", time.Since(started).Milliseconds(), "error", err)
	if result := handler.accepted(); result != nil {
		return *result, nil
	}
	if err == nil {
		err = invalidPiOutput()
	}
	return engine.RuleOptimization{}, err
}
