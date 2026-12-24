package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// 加工方案：智能体只编排，平台负责执行。数据集较多时，逐次调用 process_dataset 会让智能体变成调度员：提交一步、等结果、
// 记编号、再提交下一步，对话随「规则数 × 数据集数」增长，漏做、重复与关联错数据集都由此而来。这里改为：
//
//	归类    字段、唯一键与适用规则都相同的数据集为一类（planClasses），上下文按类给出，不逐个重复
//	编排    智能体用 run_processing_plan 一次交出全部步骤，每步写适用的类，用名称引用上游结果
//	试算    每类先取一个数据集执行，出错即按步骤退回，不展开
//	执行    试算通过后套用到全部数据集，由平台保证覆盖、顺序与关联对象
//	核验    沿用原有核验，同类问题合并成一条；智能体查看汇总、抽样与异常，确认后提交
//
// 每次执行都在独立的状态中从头计算，确认后才整体并入单元的执行状态。并入的结果与逐个加工完全相同（同样的 call、血缘与编号），
// 因此撰写、核对数字、预览与发布重放都不变。方案没有完成时沿用原有的逐步加工流程。

const (
	// mcpProcessingPlanPath 与 mcpProcessingPlanDomain 是加工方案技能的 MCP 入口与会话域。
	mcpProcessingPlanPath   = "/internal/v1/mcp/processing-plan"
	mcpProcessingPlanDomain = "processing-plan"

	// processingPlanBudget 是制定方案的总时限，processingPlanMinimum 是启用所需的时限；时限取剩余时间的三分之一，把其余留给撰写与回退。
	processingPlanBudget  = 6 * time.Minute
	processingPlanMinimum = 2 * time.Minute
	// planRecipesMost 与 planResultsMost 限制一份方案的步骤套数与展开后的结果数，避免占用过多内存。
	planRecipesMost = 60
	planResultsMost = 3000
	// planRejectsMost 是方案未通过时提交的退回次数。
	planRejectsMost = 2
	// planSampleRows 是每套步骤返回的抽样行数。
	planSampleRows = 2
	// planSampleValues 是每个判定字段各取一行的取值种数上限。
	planSampleValues = 4
	// planBatchesMost 是方案执行后仍分批撰写的批数上限。各批依次撰写，再多时用时过长，由一个会话按结果表汇总撰写。
	planBatchesMost = 8
	// planContextRunes 是附上结果行之后上下文的字数上限，低于智能体端单次工具结果的截断长度。
	planContextRunes = 46_000
	// planShownRows 是随上下文附上的单份结果的行数上限，更长的明细按需查询。
	planShownRows = 12
)

// planClass 是一类数据集：字段、单位、唯一键与适用规则都相同，可以共用一套步骤。
type planClass struct {
	ID       string
	Datasets []string
	Rules    []string
}

// planRecipe 是方案中的一套步骤。Input 是上游步骤的名称，为空时从原始数据集开始；Datasets 是适用的类或数据集。
type planRecipe struct {
	Name     string                    `json:"name"`
	Input    string                    `json:"input,omitempty"`
	Datasets []string                  `json:"datasets,omitempty"`
	Steps    json.RawMessage           `json:"steps"`
	Vars     map[string]map[string]any `json:"vars,omitempty"`
}

// planWaiver 是对规则的豁免，可一次覆盖多个类或数据集。
type planWaiver struct {
	RuleRef  string   `json:"ruleRef"`
	Datasets []string `json:"datasets,omitempty"`
	Reason   string   `json:"reason"`
}

// processingPlanHandler 提供制定方案的工具。inner 是单元的执行状态，方案确认后结果才写入其中。
type processingPlanHandler struct {
	inner   *ruleConfigMCPHandler
	classes []planClass

	mu      sync.Mutex
	recipes []planRecipe
	waivers []planWaiver
	// last 是最近一次完整执行的状态，built 按步骤名称与数据集记录其结果编号；passed 表示当前方案已通过核验。
	last       *ruleConfigMCPHandler
	built      map[string]map[string]string
	passed     bool
	shown      map[string]string // 各步骤最近一次返回的摘要，内容不变时不再重复
	warned     map[string]bool   // 已就空关联退回过一次的步骤
	runs       int
	rejections int
	done       bool
}

// newProcessingPlanHandler 建立方案会话的处理器。
func newProcessingPlanHandler(inner *ruleConfigMCPHandler) *processingPlanHandler {
	return &processingPlanHandler{inner: inner, classes: inner.planClasses(), shown: map[string]string{}, warned: map[string]bool{}}
}

// planClasses 按字段、唯一键与适用规则把数据集归类，类与类内的顺序都与数据集顺序一致。
func (h *ruleConfigMCPHandler) planClasses() []planClass {
	rules := map[string][]string{}
	for _, ref := range h.chainCardRefs() {
		for _, id := range ref.Datasets {
			rules[id] = append(rules[id], ref.ID)
		}
	}
	at := map[string]int{}
	var out []planClass
	for _, in := range h.stageInputs() {
		columns := make([][3]string, len(in.Columns))
		for i, c := range in.Columns {
			columns[i] = [3]string{c.Field, c.Type, c.Unit}
		}
		key := jsonFingerprint([]any{columns, in.key.Fields, rules[in.ID]})
		i, ok := at[key]
		if !ok {
			i = len(out)
			at[key] = i
			out = append(out, planClass{ID: fmt.Sprintf("k%d", i+1), Rules: rules[in.ID]})
		}
		out[i].Datasets = append(out[i].Datasets, in.ID)
	}
	return out
}

// finished 判断方案是否已确认并入。
func (h *processingPlanHandler) finished() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.done
}

// tools 只提供读取、执行方案与提交；没有逐个加工和撰写结论的工具。
func (h *processingPlanHandler) tools() []mcpToolDefinition {
	keep := []string{"get_unit_context", "get_unit_context_part", "query_dataset", "declare_assertions", "search_operators", "request_operator"}
	var out []mcpToolDefinition
	for _, t := range h.inner.tools() {
		if slices.Contains(keep, t.Name) {
			out = append(out, t)
		}
	}
	steps := processStepSchema()
	steps["properties"].(body)["with"] = body{"type": "string", "description": "join：要关联的对象。写方案中另一套步骤的名称时，每个数据集关联自己的那份结果；写「名称@d2」时固定关联 d2 的结果；写 d2 时关联原始数据集"}
	scope := body{"type": "array", "items": body{"type": "string"}, "description": "适用的类（k1…）或数据集（d1…）。省略时取步骤所标规则适用的全部数据集；有 input 时不超出上游的范围"}
	return append(out,
		mcpToolDefinition{
			Name: "run_processing_plan",
			Description: "提交加工方案并由平台执行、核验。recipes 列出全部步骤，每套步骤只写一次，平台先用每类的一个数据集试算，通过后套用到该类全部数据集。" +
				"平台会记住方案：修正时只提交要改的步骤（同名即取代），平台重新计算全部受影响的结果。返回各步骤的抽样与行数、尚未落实的规则（missing）和合并后的核验问题。",
			InputSchema: body{"type": "object", "properties": body{
				"recipes": body{"type": "array", "maxItems": planRecipesMost, "items": body{"type": "object", "properties": body{
					"name":     body{"type": "string", "description": "这套步骤的业务名称，在方案内唯一，供 input 与 with 引用，例如「门店金额合计」"},
					"input":    body{"type": "string", "description": "上游步骤的名称；省略时从原始数据集开始"},
					"datasets": scope,
					"steps":    body{"type": "array", "minItems": 1, "maxItems": mcpProcessMaxSteps, "description": "按顺序执行的加工步骤", "items": steps},
					"vars":     body{"type": "object", "additionalProperties": body{"type": "object", "additionalProperties": true}, "description": "步骤中占位 [[名称]] 的内容，按类或数据集填写，例如 {\"k1\":{\"指标\":\"收入\"},\"d7\":{\"指标\":\"利润\"}}"},
				}, "required": []string{"name", "steps"}}},
				"remove": body{"type": "array", "items": body{"type": "string"}, "description": "从方案中删去的步骤名称"},
				"waivers": body{"type": "array", "description": "规则在某些数据集上无需加工的理由。计算规则与指标至少要在一个数据集上算出，不能整条豁免", "items": body{"type": "object", "properties": body{
					"ruleRef":  body{"type": "string"},
					"datasets": body{"type": "array", "items": body{"type": "string"}, "description": "类或数据集；省略表示全部适用数据集"},
					"reason":   body{"type": "string"},
				}, "required": []string{"ruleRef", "reason"}}},
				"context": body{"type": "object", "additionalProperties": body{"type": "string"}, "description": "表述核对所需的上下文取值（见 polishedRules.statementContext）"},
			}},
		},
		mcpToolDefinition{
			Name:        "submit_processing_plan",
			Description: "最近一次 run_processing_plan 已通过，且抽样结果符合规则原意时提交，平台采用这次执行的全部结果。不需要重复方案内容。",
			InputSchema: body{"type": "object", "properties": body{"notes": body{"type": "string", "description": "规则可能有另一种理解时说明；没有则省略"}}},
		})
}

// call 分派一次工具调用。智能体端逐个执行调用，这里用锁保证方案与执行结果一致。
func (h *processingPlanHandler) call(ctx context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	switch name {
	case "get_unit_context":
		return mcpToolOK(h.context())
	case "query_dataset":
		return h.query(rawArgs)
	case "declare_assertions":
		// 断言变化后，之前的核验不再作数，须重新执行方案。
		h.mu.Lock()
		h.passed = false
		h.mu.Unlock()
		return h.inner.dispatch(ctx, name, rawArgs)
	case "get_unit_context_part", "search_operators", "request_operator":
		return h.inner.dispatch(ctx, name, rawArgs)
	case "run_processing_plan":
		return h.run(ctx, rawArgs)
	case "submit_processing_plan":
		return h.submit(ctx, rawArgs)
	}
	return mcpToolError(body{"error": "unknown tool: " + name})
}

// context 是制定方案的上下文：数据集按类给出，字段与样例每类只写一次；只与撰写有关的内容不提供。
func (h *processingPlanHandler) context() body {
	payload := h.inner.unitContext()
	for _, key := range []string{"structureRequirement", "expectedSections", "sectionRequirements", "deliveryNotice"} {
		delete(payload, key)
	}
	h.byClass(payload)
	payload["datasetClassesNotice"] = "datasetClasses 把字段、唯一键与适用规则都相同的数据集归为一类：每类只需编排一套步骤，datasets 填类编号，平台套用到类内全部数据集。sampleRows 取自类内第一个数据集。"
	h.mu.Lock()
	if len(h.recipes) > 0 {
		payload["savedPlan"] = body{"recipes": h.recipes, "passed": h.passed,
			"notice": "上次会话已提交的方案仍然有效，不要从头重做：直接用 run_processing_plan 提交要改的步骤，没有要改的就提交空的 recipes 重新核验。"}
	}
	h.mu.Unlock()
	return h.inner.fitUnitContext(payload)
}

// byClass 把上下文中逐个列出的数据集改为按类给出：字段与样例每类只写一次，规则卡片中的数据集与断言也按类合并。
func (h *processingPlanHandler) byClass(payload body) {
	for _, key := range []string{"datasets", "datasetRules", "datasetRulesNotice"} {
		delete(payload, key)
	}
	samples := mcpContextSampleRowLimit
	if len(h.classes) > 10 {
		samples = min(samples, planSampleRows)
	}
	classes := make([]body, 0, len(h.classes))
	for _, class := range h.classes {
		first, _ := h.inner.resolveDataset(class.Datasets[0])
		columns := make([]body, 0, len(first.Columns))
		for _, c := range first.Columns {
			columns = append(columns, columnContext(c))
		}
		members := make([]body, 0, len(class.Datasets))
		for _, id := range class.Datasets {
			in, _ := h.inner.resolveDataset(id)
			member := body{"id": id, "name": in.Name, "rowCount": len(in.Rows)}
			if in.Partial {
				member["partial"] = true
			}
			if aliases := h.inner.job.aliasesOf(id); len(aliases) > 0 {
				member["aliases"] = aliases
			}
			members = append(members, member)
		}
		rows := make([]body, 0, samples)
		for _, row := range first.Rows[:min(len(first.Rows), samples)] {
			shown := body{}
			for k, v := range row {
				shown[k] = transportScalar(v)
			}
			rows = append(rows, shown)
		}
		entry := body{"id": class.ID, "rules": append([]string{}, class.Rules...), "datasets": members, "columns": columns, "sampleRows": rows}
		if first.keys.locked {
			entry["uniqueKey"] = first.key
		}
		classes = append(classes, entry)
	}
	payload["datasetClasses"] = classes
	if rules, ok := payload["polishedRules"].(body); ok {
		for _, key := range []string{"logicCards", "styleCards", "metrics"} {
			cards, _ := rules[key].([]body)
			for _, card := range cards {
				h.condense(card)
			}
		}
	}
}

// condense 把规则卡片中的数据集编号写成类，并合并只有数据集不同的断言。
func (h *processingPlanHandler) condense(card body) {
	if ids, ok := card["datasets"].([]string); ok {
		card["datasets"] = h.scopeLabel(ids)
	}
	checks, _ := card["assertions"].([]body)
	if len(checks) < 2 {
		return
	}
	var merged []body
	datasets := map[string][]string{}
	for _, check := range checks {
		key := fmt.Sprint(check["kind"], "|", check["description"])
		if _, seen := datasets[key]; !seen {
			merged = append(merged, body{"kind": check["kind"], "description": check["description"]})
			datasets[key] = []string{}
		}
		if id, ok := check["dataset"].(string); ok {
			datasets[key] = append(datasets[key], id)
		}
	}
	for _, check := range merged {
		if ids := datasets[fmt.Sprint(check["kind"], "|", check["description"])]; len(ids) > 0 {
			check["datasets"] = h.scopeLabel(ids)
		}
	}
	card["assertions"] = merged
}

// scopeLabel 简写一组数据集：全部数据集写「全部」，整类写类编号，其余逐个列出。
func (h *processingPlanHandler) scopeLabel(ids []string) string {
	have := map[string]bool{}
	for _, id := range ids {
		have[id] = true
	}
	var parts []string
	whole := true
	for _, class := range h.classes {
		own := slices.DeleteFunc(slices.Clone(class.Datasets), func(id string) bool { return !have[id] })
		if len(own) == len(class.Datasets) {
			parts = append(parts, class.ID)
			continue
		}
		whole = false
		parts = append(parts, own...)
	}
	if whole && len(h.classes) > 1 {
		return "全部"
	}
	return strings.Join(parts, "、")
}

// scopeIDs 把类编号、数据集编号或名称展开为数据集编号，按数据集顺序去重。
func (h *processingPlanHandler) scopeIDs(selectors []string) ([]string, string) {
	have := map[string]bool{}
	for _, selector := range selectors {
		selector = strings.TrimSpace(selector)
		if at := slices.IndexFunc(h.classes, func(c planClass) bool { return strings.EqualFold(c.ID, selector) }); at >= 0 {
			for _, id := range h.classes[at].Datasets {
				have[id] = true
			}
			continue
		}
		if selector == "全部" || strings.EqualFold(selector, "all") {
			for _, in := range h.inner.stageInputs() {
				have[in.ID] = true
			}
			continue
		}
		in, ok := h.inner.resolveDataset(selector)
		if !ok {
			return nil, fmt.Sprintf("没有名为 %q 的类或数据集；可用的类：%s", selector, h.classLabels())
		}
		have[in.ID] = true
	}
	return h.ordered(have), ""
}

// ordered 按数据集顺序列出集合中的编号。
func (h *processingPlanHandler) ordered(have map[string]bool) []string {
	var out []string
	for _, in := range h.inner.stageInputs() {
		if have[in.ID] {
			out = append(out, in.ID)
		}
	}
	return out
}

// classLabels 列出各类及其数据集数量，供报错时选择。
func (h *processingPlanHandler) classLabels() string {
	labels := make([]string, len(h.classes))
	for i, c := range h.classes {
		labels[i] = fmt.Sprintf("%s（%d 个数据集）", c.ID, len(c.Datasets))
	}
	return strings.Join(labels, "、")
}

// planReservedName 匹配平台使用的编号，步骤名称不能与之相同。
var planReservedName = regexp.MustCompile(`(?i)^[dkpc]\d+$`)

// planStep 是解析后的一套步骤：依赖已确定，适用范围已展开。
type planStep struct {
	planRecipe
	steps []any
	scope []string
}

// planProblem 是一套步骤的错误，datasets 为出错的数据集。
type planProblem struct {
	recipe, message string
	datasets        []string
}

// run 更新方案并执行：检查引用与范围，每类试算一个数据集，全部通过后套用到其余数据集并核验。
func (h *processingPlanHandler) run(ctx context.Context, rawArgs json.RawMessage) mcpToolResult {
	var args struct {
		Recipes []planRecipe   `json:"recipes"`
		Remove  []string       `json:"remove"`
		Waivers []planWaiver   `json:"waivers"`
		Context map[string]any `json:"context"`
	}
	if err := decodeNumbers(rawArgs, &args); err != nil {
		return mcpToolError(body{"error": "参数格式不正确：recipes 与 steps 须直接写成 JSON 数组，不要整体加引号写成字符串。（" + err.Error() + "）"})
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	started := time.Now()
	h.inner.recordContext(args.Context)
	h.merge(args.Recipes, args.Remove, args.Waivers)
	h.passed = false
	if len(h.recipes) == 0 {
		return mcpToolError(body{"error": "方案中还没有步骤，请在 recipes 中列出"})
	}
	plan, problems := h.resolve()
	results := 0
	for _, step := range plan {
		results += len(step.scope)
	}
	if len(problems) == 0 && results > planResultsMost {
		return mcpToolError(body{"error": fmt.Sprintf("方案展开后有 %d 份结果，最多 %d 份：请合并同一数据集上的步骤", results, planResultsMost)})
	}
	h.runs++
	var scratch *ruleConfigMCPHandler
	var built map[string]map[string]string
	if len(problems) == 0 {
		scratch = h.scratch()
		built, problems = h.execute(scratch, plan)
	}
	if len(problems) > 0 {
		out := body{"status": "failed", "errors": h.problemEntries(problems),
			"notice": "以上步骤没有执行成功，其余步骤已保存在方案中。只修正并重新提交出错的步骤（沿用原名称），不要重交整份方案。"}
		if missing := h.missing(plan, h.waived(nil)); len(missing) > 0 {
			out["missing"] = missing
		}
		h.log(ctx, plan, results, "errors", len(problems), started)
		return mcpToolError(out)
	}
	notes, problem := h.applyWaivers(scratch)
	if problem != "" {
		return mcpToolError(body{"error": problem})
	}
	h.last, h.built = scratch, built
	report := scratch.runVerification()
	failures := slices.DeleteFunc(slices.Clone(report.Failures), func(f verificationIssue) bool { return f.Code == "RULE_NOT_IMPLEMENTED" })
	missing := h.missing(plan, h.waived(scratch))
	h.passed = len(failures)+len(missing) == 0
	out := body{"status": "passed", "results": results, "recipes": h.summaries(scratch, plan, built)}
	if h.passed {
		out["notice"] = "全部规则都已落实并通过核验。请对照规则原文查看各步骤的抽样、行数与 warnings：符合原意时调用 submit_processing_plan；发现口径不对时只重交要改的步骤。"
	} else {
		out["status"] = "failed"
		out["notice"] = "只修正 failures 与 missing 指出的步骤并重新提交，其余步骤已保存，不要重交。"
	}
	if len(failures) > 0 {
		out["failures"] = h.groupIssues(scratch, built, failures)
	}
	if len(missing) > 0 {
		out["missing"] = missing
		out["missingNotice"] = "missing 是还没有步骤落实的规则与数据集。补上步骤并在 ruleRef 标注规则编号；规则在某些数据集上确实无需加工时用 waivers 说明，计算规则与指标至少要在一个数据集上算出。"
	}
	if len(report.Warnings) > 0 {
		out["warnings"] = h.groupIssues(scratch, built, report.Warnings)
	}
	if len(notes) > 0 {
		out["waiverNotes"] = notes
	}
	h.log(ctx, plan, results, out["status"].(string), len(failures)+len(missing), started)
	return mcpToolOK(out)
}

// log 记录一次执行的规模与结果，不写规则原文和业务数值。
func (h *processingPlanHandler) log(ctx context.Context, plan []planStep, results int, status string, issues int, started time.Time) {
	slog.InfoContext(ctx, "processing plan run", "request_id", h.inner.job.requestID, "run", h.runs, "recipes", len(plan),
		"classes", len(h.classes), "results", results, "status", status, "issues", issues, "duration_ms", time.Since(started).Milliseconds())
}

// merge 把本次提交并入方案：同名步骤取代原来的，其余追加；豁免按规则与范围取代。调用方须持有 h.mu。
func (h *processingPlanHandler) merge(recipes []planRecipe, remove []string, waivers []planWaiver) {
	for _, name := range remove {
		h.recipes = slices.DeleteFunc(h.recipes, func(r planRecipe) bool { return r.Name == strings.TrimSpace(name) })
	}
	for _, r := range recipes {
		r.Name, r.Input = strings.TrimSpace(r.Name), strings.TrimSpace(r.Input)
		if at := slices.IndexFunc(h.recipes, func(old planRecipe) bool { return old.Name == r.Name }); at >= 0 {
			h.recipes[at] = r
		} else {
			h.recipes = append(h.recipes, r)
		}
	}
	for _, w := range waivers {
		w.RuleRef = strings.TrimSpace(w.RuleRef)
		h.waivers = slices.DeleteFunc(h.waivers, func(old planWaiver) bool {
			return old.RuleRef == w.RuleRef && slices.Equal(old.Datasets, w.Datasets)
		})
		h.waivers = append(h.waivers, w)
	}
}

// resolve 解析方案：核对名称与引用，按依赖排序，并确定每套步骤的适用数据集。全部问题一次返回。
func (h *processingPlanHandler) resolve() ([]planStep, []planProblem) {
	if len(h.recipes) > planRecipesMost {
		return nil, []planProblem{{recipe: h.recipes[planRecipesMost].Name, message: fmt.Sprintf("方案最多 %d 套步骤，请合并后用 remove 删去多余的", planRecipesMost)}}
	}
	var problems []planProblem
	fail := func(name, format string, args ...any) {
		problems = append(problems, planProblem{recipe: name, message: fmt.Sprintf(format, args...)})
	}
	byName := map[string]*planStep{}
	names := make([]string, 0, len(h.recipes))
	for _, r := range h.recipes {
		step := &planStep{planRecipe: r}
		switch {
		case r.Name == "" || planReservedName.MatchString(r.Name) || strings.Contains(r.Name, "@"):
			fail(r.Name, "名称不能为空、不能含 @，也不能写成 d1、p1、k1 这样的编号，请改用业务名称")
		case decodeNumbers(r.Steps, &step.steps) != nil || len(step.steps) == 0:
			fail(r.Name, "steps 须是至少一步的 JSON 数组")
		}
		byName[r.Name] = step
		names = append(names, r.Name)
	}
	needs := func(step *planStep) []string {
		var out []string
		if step.Input != "" {
			out = append(out, step.Input)
		}
		for _, value := range step.steps {
			fields, _ := value.(map[string]any)
			with, _ := fields["with"].(string)
			if name, _, _ := strings.Cut(strings.TrimSpace(with), "@"); byName[name] != nil {
				out = append(out, name)
			}
		}
		return out
	}
	var order []planStep
	state := map[string]int{} // 1 为正在展开，2 为已完成
	var visit func(name string)
	visit = func(name string) {
		step := byName[name]
		state[name] = 1
		for _, need := range needs(step) {
			switch {
			case byName[need] == nil:
				fail(name, "input 引用的步骤「%s」不在方案中；已有步骤：%s", need, strings.Join(names, "、"))
			case state[need] == 1:
				fail(name, "与步骤「%s」互相引用，无法确定先后", need)
			case state[need] == 0:
				visit(need)
			}
		}
		state[name] = 2
		if len(problems) == 0 {
			if scope, problem := h.scopeOf(step, byName); problem != "" {
				fail(name, "%s", problem)
			} else {
				step.scope = scope
			}
		}
		order = append(order, *step)
	}
	for _, name := range names {
		if state[name] == 0 {
			visit(name)
		}
	}
	return order, problems
}

// scopeOf 确定一套步骤的适用数据集。写明时照用；省略时从上游的范围（或全部数据集）中，留下每个带规则编号的步骤都有适用规则的数据集。
func (h *processingPlanHandler) scopeOf(step *planStep, byName map[string]*planStep) ([]string, string) {
	if len(step.Datasets) > 0 {
		scope, problem := h.scopeIDs(step.Datasets)
		return scope, problem
	}
	var scope []string
	if step.Input != "" {
		scope = slices.Clone(byName[step.Input].scope)
	} else {
		for _, in := range h.inner.stageInputs() {
			scope = append(scope, in.ID)
		}
	}
	applies := map[string][]string{}
	for _, ref := range h.inner.chainCardRefs() {
		applies[ref.ID] = ref.Datasets
	}
	cited := false
	for _, value := range step.steps {
		fields, _ := value.(map[string]any)
		text, _ := fields["ruleRef"].(string)
		refs := slices.DeleteFunc(ruleRefs(text), func(ref string) bool { return applies[ref] == nil })
		if len(refs) == 0 {
			continue
		}
		cited = true
		scope = slices.DeleteFunc(scope, func(id string) bool {
			return !slices.ContainsFunc(refs, func(ref string) bool { return slices.Contains(applies[ref], id) })
		})
	}
	switch {
	case !cited && step.Input == "" && len(h.classes) > 1:
		return nil, "没有标注规则编号，无法判断适用范围，请在 datasets 中写明类：" + h.classLabels()
	case len(scope) == 0:
		return nil, "所标规则没有共同适用的数据集：把不同范围的规则拆成多套步骤，后一套用 input 接在前一套之后"
	}
	return scope, ""
}

// scratch 建立一次执行所用的独立状态，沿用已声明的断言与上下文取值。
func (h *processingPlanHandler) scratch() *ruleConfigMCPHandler {
	next := newRuleConfigMCPHandler(h.inner.job)
	next.plannedResults = planResultsMost
	h.inner.mu.Lock()
	next.declared, next.context = maps.Clone(h.inner.declared), maps.Clone(h.inner.context)
	h.inner.mu.Unlock()
	return next
}

// planRun 是方案的一次执行。built 按步骤名称与数据集记录结果编号，pilot 表示处于试算阶段。
type planRun struct {
	h       *processingPlanHandler
	scratch *ruleConfigMCPHandler
	steps   map[string]planStep
	scopes  map[string][]string
	built   map[string]map[string]string
	pilot   bool
}

// execute 按依赖顺序执行方案，返回各步骤在各数据集上的结果编号。先在每类中取一个数据集试算，有错误时不再展开。
func (h *processingPlanHandler) execute(scratch *ruleConfigMCPHandler, plan []planStep) (map[string]map[string]string, []planProblem) {
	r := &planRun{h: h, scratch: scratch, steps: map[string]planStep{}, scopes: map[string][]string{}, built: map[string]map[string]string{}}
	for _, card := range scratch.chainCardRefs() {
		r.scopes[card.ID] = card.Datasets
	}
	for _, step := range plan {
		r.steps[step.Name], r.built[step.Name] = step, map[string]string{}
	}
	first := h.pilots()
	var problems []planProblem
	for _, pilot := range []bool{true, false} {
		r.pilot = pilot
		failed := map[string]bool{}
		for _, step := range plan {
			if failed[step.Input] || slices.ContainsFunc(joinedSteps(step), func(name string) bool { return failed[name] }) {
				failed[step.Name] = true // 上游有错时不再报告由此引起的错误
				continue
			}
			for _, source := range step.scope {
				if pilot && !first(step.scope, source) {
					continue
				}
				_, problem := r.result(step.Name, source)
				if problem == "" {
					continue
				}
				failed[step.Name] = true
				// 同一错误只写一次，附上出错的数据集。
				at := slices.IndexFunc(problems, func(p planProblem) bool { return p.recipe == step.Name && p.message == problem })
				if at < 0 {
					problems = append(problems, planProblem{recipe: step.Name, message: problem})
					at = len(problems) - 1
				}
				problems[at].datasets = append(problems[at].datasets, source)
			}
		}
		if len(problems) > 0 {
			return nil, problems
		}
	}
	return r.built, nil
}

// pilots 返回判断数据集是否用于试算的函数：每类在适用范围内取第一个有数据行的，都没有数据时取第一个。
func (h *processingPlanHandler) pilots() func(scope []string, id string) bool {
	class, filled := map[string]int{}, map[string]bool{}
	for i, c := range h.classes {
		for _, id := range c.Datasets {
			in, _ := h.inner.resolveDataset(id)
			class[id], filled[id] = i, len(in.Rows) > 0
		}
	}
	return func(scope []string, id string) bool {
		first := ""
		for _, other := range scope {
			if class[other] == class[id] && (first == "" || !filled[first] && filled[other]) {
				first = other
			}
		}
		return first == id
	}
}

// joinedSteps 返回步骤中 join 引用的其他步骤名称。
func joinedSteps(step planStep) []string {
	var out []string
	for _, value := range step.steps {
		fields, _ := value.(map[string]any)
		if with, _ := fields["with"].(string); with != "" {
			name, _, _ := strings.Cut(strings.TrimSpace(with), "@")
			out = append(out, name)
		}
	}
	return out
}

// result 返回一套步骤在 source 上的结果编号，还没有执行时先执行。上下游的试算数据集可能不同，因此下游会按需补做上游。
func (r *planRun) result(name, source string) (string, string) {
	if id := r.built[name][source]; id != "" {
		return id, ""
	}
	step := r.steps[name]
	if !slices.Contains(step.scope, source) {
		return "", fmt.Sprintf("步骤「%s」没有覆盖 %s（它适用于 %s），请扩大它的 datasets 或缩小本步骤的范围", name, source, r.h.scopeLabel(step.scope))
	}
	id, problem := r.build(step, source)
	if problem == "" {
		r.built[name][source] = id
	}
	return id, problem
}

// build 在一个数据集上执行一套步骤：把 input 与 with 的步骤名称换成该数据集的结果编号，再按单个加工执行。
func (r *planRun) build(step planStep, source string) (string, string) {
	input := source
	if step.Input != "" {
		id, problem := r.result(step.Input, source)
		if problem != "" {
			return "", problem
		}
		input = id
	}
	// 类的占位内容先填，数据集单独写明的优先。
	vars := map[string]any{}
	for _, class := range r.h.classes {
		if slices.Contains(class.Datasets, source) {
			maps.Copy(vars, step.Vars[class.ID])
		}
	}
	maps.Copy(vars, step.Vars[source])

	steps := slices.Clone(step.steps)
	for i, value := range steps {
		fields, _ := value.(map[string]any)
		with, _ := fields["with"].(string)
		if with == "" {
			continue
		}
		id, problem := r.joinTarget(strings.TrimSpace(with), source, vars)
		if problem != "" {
			return "", fmt.Sprintf("第 %d 步 join：%s", i+1, problem)
		}
		fields = maps.Clone(fields)
		fields["with"] = id
		steps[i] = fields
	}
	name := step.Name
	if len(step.scope) > 1 {
		in, _ := r.h.inner.resolveDataset(source)
		name += " · " + in.Name
	}
	result, problem := r.scratch.processBatchEntry(processBatchItem{Dataset: input, Name: name, Vars: vars}, name, steps, nil, r.scopes)
	if problem != "" {
		return "", problem
	}
	// 试算时就指出关联不到任何行，不必展开。确实没有匹配对象也可能成立，因此同样的步骤只退回一次。
	if notice, _ := result["emptyJoin"].(string); notice != "" && r.pilot {
		if key := jsonFingerprint([]any{step.Name, step.steps}); !r.h.warned[key] {
			r.h.warned[key] = true
			return "", notice + "若确认没有匹配的对象正是预期结果，原样重新提交即可。"
		}
	}
	id, _ := result["dataset"].(string)
	return id, ""
}

// joinTarget 把 with 换成关联对象的编号：步骤名称取本数据集自己的结果，「名称@d2」固定取 d2 的，其余按原始数据集解析。
func (r *planRun) joinTarget(with, source string, vars map[string]any) (string, string) {
	var unfilled []string
	with = strings.TrimSpace(fmt.Sprint(fillPlaceholders(with, vars, &unfilled)))
	name, on, fixed := strings.Cut(with, "@")
	if _, ok := r.steps[name]; !ok {
		in, ok := r.h.inner.resolveDataset(with)
		if !ok {
			return "", fmt.Sprintf("with %q 既不是方案中的步骤名称，也不是数据集编号", with)
		}
		return in.ID, ""
	}
	if fixed {
		in, ok := r.h.inner.resolveDataset(on)
		if !ok {
			return "", fmt.Sprintf("%s：没有数据集 %q", with, on)
		}
		source = in.ID
	}
	id, problem := r.result(name, source)
	if problem != "" && !fixed {
		problem += "。要让各数据集都关联同一份结果时，写「" + name + "@d1」这样的形式"
	}
	return id, problem
}

// problemEntries 把错误整理为返回内容。
func (h *processingPlanHandler) problemEntries(problems []planProblem) []body {
	out := make([]body, 0, len(problems))
	for _, p := range problems {
		entry := body{"recipe": p.recipe, "error": p.message}
		if len(p.datasets) > 0 {
			entry["datasets"] = strings.Join(p.datasets, "、")
		}
		out = append(out, entry)
	}
	return out
}

// applyWaivers 把豁免写入执行状态。须在执行之后调用：计算规则是否已有结果决定豁免是否有效。
func (h *processingPlanHandler) applyWaivers(scratch *ruleConfigMCPHandler) ([]string, string) {
	var all []processingWaiver
	for _, w := range h.waivers {
		if len(w.Datasets) == 0 {
			all = append(all, processingWaiver{RuleRef: w.RuleRef, Reason: w.Reason})
			continue
		}
		ids, problem := h.scopeIDs(w.Datasets)
		if problem != "" {
			return nil, "waivers：" + problem
		}
		for _, id := range ids {
			all = append(all, processingWaiver{RuleRef: w.RuleRef, DatasetID: id, Reason: w.Reason})
		}
	}
	notes, problem := scratch.recordWaivers(all)
	return slices.Compact(notes), problem
}

// waived 返回判断规则在数据集上是否已豁免的函数。scratch 为 nil（方案还没有执行）时按提交的豁免判断。
func (h *processingPlanHandler) waived(scratch *ruleConfigMCPHandler) func(rule, dataset string) bool {
	accepted := map[string]bool{}
	if scratch != nil {
		scratch.mu.Lock()
		for key := range scratch.waivers {
			accepted[key] = true
		}
		scratch.mu.Unlock()
	} else {
		for _, w := range h.waivers {
			ids, _ := h.scopeIDs(w.Datasets)
			if len(w.Datasets) == 0 {
				accepted[waiverKey(w.RuleRef, "")] = true
			}
			for _, id := range ids {
				accepted[waiverKey(w.RuleRef, id)] = true
			}
		}
	}
	return func(rule, dataset string) bool {
		return accepted[waiverKey(rule, "")] || accepted[waiverKey(rule, dataset)]
	}
}

// missing 对照规则的适用范围列出方案没有落实的部分，口径与核验的 RULE_NOT_IMPLEMENTED 相同。
func (h *processingPlanHandler) missing(plan []planStep, waived func(rule, dataset string) bool) []body {
	covered := map[string]bool{}
	for _, step := range plan {
		for _, value := range step.steps {
			fields, _ := value.(map[string]any)
			text, _ := fields["ruleRef"].(string)
			for _, ref := range ruleRefs(text) {
				for _, id := range step.scope {
					covered[ref+"|"+id] = true
				}
			}
		}
	}
	filled := map[string]bool{}
	for _, in := range h.inner.stageInputs() {
		filled[in.ID] = len(in.Rows) > 0
	}
	var out []body
	for _, ref := range h.inner.chainCardRefs() {
		if ref.Card.Rendered() {
			continue
		}
		var ids []string
		for _, id := range ref.Datasets {
			if filled[id] && !covered[ref.ID+"|"+id] && !waived(ref.ID, id) {
				ids = append(ids, id)
			}
		}
		if len(ids) > 0 {
			out = append(out, body{"rule": ref.ID, "title": ref.Card.Title, "datasets": h.scopeLabel(ids)})
		}
	}
	return out
}

// groupIssues 把核验问题按步骤、代码与规则合并：同一套步骤在各数据集上的相同问题只写一次，附数据集。
func (h *processingPlanHandler) groupIssues(scratch *ruleConfigMCPHandler, built map[string]map[string]string, issues []verificationIssue) []body {
	type origin struct{ recipe, source string }
	from := map[string]origin{}
	for recipe, results := range built {
		for source, id := range results {
			from[id] = origin{recipe, source}
		}
	}
	at := map[string]int{}
	datasets := map[int][]string{}
	var out []body
	for _, issue := range issues {
		where := from[issue.Dataset]
		if where.source == "" {
			where.source = issue.Dataset
		}
		key := strings.Join([]string{issue.Code, issue.RuleRef, where.recipe}, "|")
		i, seen := at[key]
		if !seen {
			i = len(out)
			at[key] = i
			entry := body{"code": issue.Code, "message": issue.Message}
			if issue.RuleRef != "" {
				entry["rule"] = issue.RuleRef
			}
			if where.recipe != "" {
				entry["recipe"] = where.recipe
			}
			out = append(out, entry)
		}
		if where.source != "" && !slices.Contains(datasets[i], where.source) {
			datasets[i] = append(datasets[i], where.source)
		}
	}
	for i, ids := range datasets {
		out[i]["datasets"] = strings.Join(ids, "、")
	}
	return out
}

// summaries 返回各步骤的抽样：字段、行数范围与试算数据集的前几行。与上次返回相同的步骤只写名称。
func (h *processingPlanHandler) summaries(scratch *ruleConfigMCPHandler, plan []planStep, built map[string]map[string]string) []body {
	byID := map[string]*processedDataset{}
	for _, p := range scratch.stageProcessed() {
		byID[p.ID] = p
	}
	pilots := h.pilots()
	out := make([]body, 0, len(plan))
	for _, step := range plan {
		entry := body{"name": step.Name, "datasets": h.scopeLabel(step.scope), "results": len(step.scope)}
		least, most := -1, 0
		var empty []string
		var sample *processedDataset
		for _, source := range step.scope {
			p := byID[built[step.Name][source]]
			if p == nil {
				continue
			}
			if least < 0 || len(p.Rows) < least {
				least = len(p.Rows)
			}
			most = max(most, len(p.Rows))
			if len(p.Rows) == 0 {
				empty = append(empty, source)
			}
			if sample == nil && pilots(step.scope, source) {
				sample = p
			}
		}
		entry["rowCount"] = fmt.Sprint(most)
		if least != most {
			entry["rowCount"] = fmt.Sprintf("%d–%d", least, most)
		}
		if len(empty) > 0 {
			entry["emptyDatasets"] = strings.Join(empty, "、")
		}
		if sample != nil {
			rows := make([]body, 0, planSampleRows)
			for _, row := range planSamples(sample) {
				shown := body{}
				for _, c := range sample.Columns {
					shown[c.Field] = transportScalar(row[c.Field])
				}
				rows = append(rows, shown)
			}
			entry["columns"] = columnFields(sample)
			entry["sample"] = body{"dataset": sample.Source, "rows": rows}
		}
		if digest := jsonFingerprint(entry); h.shown[step.Name] == digest {
			entry = body{"name": step.Name, "unchanged": true}
		} else {
			h.shown[step.Name] = digest
		}
		out = append(out, entry)
	}
	return out
}

// planSamples 取开头几行，另为每种判定结果或文案各补一行。判定方向写反时没有断言可以发现，
// 看到命中某个结论的实际数值，智能体才能对照规则核对。
func planSamples(p *processedDataset) []map[string]any {
	at := map[int]bool{}
	for i := range min(len(p.Rows), planSampleRows) {
		at[i] = true
	}
	for _, step := range p.Steps {
		field, _ := step.Detail["field"].(string)
		if step.Op != "derive" || step.Detail["cases"] == nil {
			continue
		}
		seen := map[string]bool{}
		for i := range p.Rows {
			value := fmt.Sprint(p.Rows[i][field])
			if len(seen) < planSampleValues && !seen[value] {
				seen[value] = true
				at[i] = true
			}
		}
	}
	out := make([]map[string]any, 0, len(at))
	for _, i := range slices.Sorted(maps.Keys(at)) {
		out = append(out, p.Rows[i])
	}
	return out
}

// query 查询原始数据集或方案的结果。dataset 写步骤名称时取抽样数据集的结果，写「名称@d2」时取指定数据集的。
func (h *processingPlanHandler) query(rawArgs json.RawMessage) mcpToolResult {
	var args map[string]any
	if err := decodeNumbers(rawArgs, &args); err != nil {
		return mcpToolError(body{"error": "invalid query_dataset arguments: " + err.Error()})
	}
	selector, _ := args["dataset"].(string)
	name, on, fixed := strings.Cut(strings.TrimSpace(selector), "@")
	h.mu.Lock()
	defer h.mu.Unlock()
	results := h.built[name]
	if len(results) == 0 {
		return h.inner.queryDataset(rawArgs)
	}
	source := ""
	if fixed {
		if in, ok := h.inner.resolveDataset(on); ok {
			source = in.ID
		}
	} else {
		have := map[string]bool{}
		for id := range results {
			have[id] = true
		}
		source = h.ordered(have)[0]
	}
	if results[source] == "" {
		return mcpToolError(body{"error": fmt.Sprintf("步骤「%s」在 %q 上没有结果", name, on)})
	}
	args["dataset"] = results[source]
	raw, err := json.Marshal(args)
	if err != nil {
		return mcpToolError(body{"error": err.Error()})
	}
	return h.last.queryDataset(raw)
}

// submit 确认方案：最近一次执行已通过时并入单元的执行状态。未通过时退回，次数用尽后结束，由原有流程接手。
func (h *processingPlanHandler) submit(ctx context.Context, rawArgs json.RawMessage) mcpToolResult {
	var args struct {
		Notes string `json:"notes"`
		Final bool   `json:"platformFinalSubmission"`
	}
	if len(rawArgs) > 0 {
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return mcpToolError(body{"accepted": false, "feedback": "无法读取提交内容，请检查格式。"})
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.passed {
		h.rejections++
		feedback := "方案还没有通过核验，不能提交：先用 run_processing_plan 执行，修正返回的 errors、failures 与 missing，status 为 passed 后再提交。"
		if args.Final || h.rejections > planRejectsMost {
			feedback = "方案没有通过核验，本次制定到此结束。"
		}
		return mcpToolError(body{"accepted": false, "errors": []string{feedback}, "feedback": feedback})
	}
	h.adopt()
	h.done = true
	return mcpToolOK(body{"accepted": true, "conclusion": body{"submitted": true}, "notice": "方案已采用。"})
}

// adopt 把最近一次执行的结果整体并入单元的执行状态。调用方须持有 h.mu。
func (h *processingPlanHandler) adopt() {
	next := h.last
	next.mu.Lock()
	defer next.mu.Unlock()
	h.inner.mu.Lock()
	defer h.inner.mu.Unlock()
	h.inner.processed, h.inner.owners = next.processed, next.owners
	h.inner.waivers = next.waivers
	h.inner.plannedResults = len(next.processed)
	h.inner.offered = ""
}

// salvage 在方案没有完成时并入最近一次完整执行的结果，原有流程从中接着修正，不必从头加工。返回并入的结果数。
func (h *processingPlanHandler) salvage() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.done || h.last == nil {
		return 0
	}
	h.adopt()
	return len(h.last.processed)
}

// writeWholeAfterPlan 判断方案执行后是否由一个会话直接撰写，并记下结果供核验工具使用。
// 逐步加工用去大部分时限，结果表很多时本来就不够时间分批；加工变快后须明确保持这一做法，否则数百张表会被逐批撰写。
func (h *ruleConfigMCPHandler) writeWholeAfterPlan() bool {
	h.writeWhole = len(h.planBatches()) > planBatchesMost
	return h.writeWhole
}

// planLocks 判断工具是否因方案已采用而停用。结果已通过核验，撰写会话再自行加工既重复，也可能算出不一致的数值；
// 只有平台要求补做计算时才重新开放。
func (h *ruleConfigMCPHandler) planLocks(tool string) bool {
	if !h.planned || !slices.Contains([]string{"process_dataset", "declare_assertions", "search_operators", "request_operator"}, tool) {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.repairing) == 0
}

// withPlanResults 在上下文中附上方案算出的结果行。逐步加工时，撰写者在加工过程中已看过各结果；
// 方案由另一个会话制定，不附上就只能逐份查询，数百次查询会挤掉较早的内容，甚至停滞。
// 按步骤归组，每组只写一次字段名；从内容最少的一组开始放，放不下的整组省略并说明。
// 数据集同样改为按类列出，否则数十个数据集的字段与样例会占满上下文，放不下结果。
func (h *ruleConfigMCPHandler) withPlanResults(payload body) body {
	if !h.writeWhole {
		return h.fitUnitContext(payload)
	}
	delete(payload, "resume") // 结果在下方直接给出，不再列出清单
	newProcessingPlanHandler(h).byClass(payload)
	payload["datasetClassesNotice"] = "datasetClasses 把字段与适用规则都相同的数据集归为一类，规则中的 k 编号指类内全部数据集。结论须覆盖全部数据集，并写实际名称，不写 k 编号。"
	payload = h.fitUnitContext(payload)
	type recipeRows struct {
		name    string
		columns []string
		results []body
	}
	h.mu.Lock()
	summaries := make([]processedDatasetSummary, len(h.processed))
	for i, p := range h.processed {
		summaries[i] = p.summary(0)
	}
	skip := intermediateIDs(summaries)
	at := map[string]int{}
	var groups []recipeRows
	var long []string
	for i, p := range h.processed {
		if summaries[i].SupersededBy != "" || skip[p.ID] {
			continue
		}
		name, _, _ := strings.Cut(p.Name, " · ")
		if len(p.Rows) > planShownRows {
			if !slices.Contains(long, name) {
				long = append(long, name)
			}
			continue
		}
		fields := columnFields(p)
		key := name + "|" + strings.Join(fields, "|")
		g, seen := at[key]
		if !seen {
			g = len(groups)
			at[key] = g
			groups = append(groups, recipeRows{name: name, columns: fields})
		}
		rows := make([][]any, len(p.Rows))
		for r, row := range p.Rows {
			for _, field := range fields {
				rows[r] = append(rows[r], transportScalar(row[field]))
			}
		}
		groups[g].results = append(groups[g].results, body{"id": p.ID, "dataset": p.Source, "rows": rows})
	}
	h.mu.Unlock()

	size := func(value any) int {
		encoded, _ := json.Marshal(value)
		return utf8.RuneCount(encoded)
	}
	entries := make([]body, len(groups))
	for i, g := range groups {
		entries[i] = body{"name": g.name, "columns": g.columns, "results": g.results}
	}
	slices.SortStableFunc(entries, func(a, b body) int { return size(a) - size(b) })
	room := planContextRunes - size(payload)
	shown := []body{}
	for _, entry := range entries {
		need := size(entry)
		if need > room {
			long = append(long, entry["name"].(string))
			continue
		}
		room -= need
		shown = append(shown, entry)
	}
	notice := "planResults 是平台已算出的完整结果：每份的 rows 按 columns 的次序列出该数据集的全部行，行号从 1 起，可用 id 与行号引用。加工已通过核验，直接依据这些数据撰写并提交，不要再逐份查询。"
	if len(long) > 0 {
		notice += "「" + strings.Join(slices.Compact(long), "」「") + "」内容较多没有附上，结论用到时再用 query_dataset 查询。"
	}
	payload["planResults"], payload["planResultsNotice"] = shown, notice
	slog.Info("processing plan results shown", "request_id", h.job.requestID, "groups", len(shown), "omitted", len(long), "characters", size(payload))
	return payload
}

// ConfigureProcessingPlan 设置加工方案流程：on（默认）在数据集较多时启用，off 沿用逐步加工。
func (s *Server) ConfigureProcessingPlan(mode string) error {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "on":
		s.stepwiseProcessing = false
	case "off":
		s.stepwiseProcessing = true
	default:
		return fmt.Errorf("RULEHUB_PROCESSING_PLAN must be on or off")
	}
	return nil
}

// planEligible 判断单元是否先制定加工方案：编排预览、数据集较多，且没有沿用上次的结果。
// 数据集少时加工与撰写在同一会话完成更快；增量编排只补做少数数据集。
func (h *ruleConfigMCPHandler) planEligible() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stage == unitStageSingle && h.job.orchestrating && !h.job.compiled && len(h.job.inputs) > compactInputs &&
		len(h.seeded) == 0 && len(h.processed) == 0
}

// runProcessingPlan 由智能体制定加工方案、平台统一执行，返回方案是否已采用。
// 没有采用时不算失败：保留最近一次执行的结果，由原有的逐步加工流程继续；只有调用方取消时返回错误。
func (s *Server) runProcessingPlan(ctx context.Context, job *unitAnalysisJob, handler *ruleConfigMCPHandler) (bool, error) {
	agent := s.skillAgent()
	if s.stepwiseProcessing || agent == nil || !handler.planEligible() {
		return false, nil
	}
	budget := processingPlanBudget
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline)/3)
	}
	if budget < processingPlanMinimum {
		return false, nil
	}
	if job.develop != nil {
		budget += operatorDevelopAllowance
	}
	plan := newProcessingPlanHandler(handler)
	if err := rulePreviewStep(ctx, "executing", "process", fmt.Sprintf("%d 个数据集归为 %d 类，正在制定加工方案，由平台统一执行。", len(job.inputs), len(plan.classes))); err != nil {
		return false, err
	}
	started := time.Now()
	token, cleanup := s.mcp.register(mcpProcessingPlanDomain, job.meta, plan, 2*budget)
	defer cleanup()
	runCtx, cancel := context.WithTimeout(withoutConclusionRelay(ctx), budget)
	defer cancel()
	runCtx = context.WithValue(runCtx, piBudgetKey{}, budget)
	runCtx = context.WithValue(runCtx, piBudgetAllowanceKey{}, time.Duration(0))
	var returned json.RawMessage
	err := agent.runSkill(runCtx, unifiedAgentRequest{
		accepted: plan.finished,
		Skill:    mcpProcessingPlanDomain, MCPURL: s.mcpEndpointURL(mcpProcessingPlanDomain), ExecutionToken: token,
		Task: &unifiedAgentTask{Title: job.title, Mode: "preview", Notes: job.missing},
	}, &returned, func() error {
		if !plan.finished() {
			return invalidPiOutput()
		}
		return nil
	})
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	adopted := plan.finished()
	kept := 0
	message := "加工方案已执行并通过核验。"
	handler.planned = adopted
	if !adopted {
		kept = plan.salvage()
		message = "加工方案没有完成，改为逐步加工。"
	}
	slog.InfoContext(ctx, "processing plan finished", "request_id", job.requestID, "title", job.title, "adopted", adopted, "runs", plan.runs,
		"recipes", len(plan.recipes), "classes", len(plan.classes), "datasets", len(job.inputs), "salvaged", kept, "duration_ms", time.Since(started).Milliseconds(), "error", err)
	return adopted, rulePreviewStep(ctx, "executing", "process", message)
}
