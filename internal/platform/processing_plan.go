package platform

import (
	"cmp"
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

	"rulehub/internal/design"
)

// 加工设计：任何单元在加工之前，都先由智能体写明输入源、加工步骤、输出以及每份输出的用途，再由平台执行。
// 智能体不逐个调用加工，也不在撰写时临时补算：
//
//	归类    字段、唯一键与适用规则都相同的数据集为一类（planClasses），上下文按类给出，不逐个重复
//	设计    用 run_processing_plan 一次交出全部步骤与输出，每步写适用的类，用名称引用上游结果
//	试算    每类先取一个数据集执行，出错即按步骤退回，不展开
//	执行    试算通过后套用到全部数据集，由平台保证覆盖、顺序与关联对象
//	核验    规则是否落实、断言是否通过，以及输出的字段、粒度与图形是否成立（见 processing_outputs.go）
//
// 每次执行都在独立的状态中从头计算，确认后才整体并入单元的执行状态，设计随报告、预览与算子链路保存。
// 之后的撰写会话只使用这些结果。编排中的独立重算使用同一套方式，只是不要求输出（independent）。

const (
	// mcpProcessingPlanPath 与 mcpProcessingPlanDomain 是加工设计技能的 MCP 入口与会话域。
	mcpProcessingPlanPath   = "/internal/v1/mcp/processing-plan"
	mcpProcessingPlanDomain = "processing-plan"

	// processingPlanBudget 与 processingPlanRetry 是首次与重试的时限。请求的剩余时间较少时按剩余的一半与四分之一计，
	// 把其余留给撰写。没有完成设计就没有结论，因此重试沿用已提交的设计继续修正。
	processingPlanBudget = 9 * time.Minute
	processingPlanRetry  = 5 * time.Minute
	// planRecipesMost 与 planResultsMost 限制一份设计的步骤套数与展开后的结果数，避免占用过多内存。
	planRecipesMost = 60
	planResultsMost = 3000
	// planRejectsMost 是设计未通过时提交的退回次数。
	planRejectsMost = 2
	// writingContextRunes 是撰写上下文连同结果行的字数上限，与智能体端单次工具结果的上限（48000 字）留出余量。
	writingContextRunes = 46000
	// writingRows 是上下文中一份结果附带的行数；结果很多时只附行数不超过 writingShortRows 的，其余由撰写者按需查询。
	writingRows      = mcpProcessDefaultLimit
	writingShortRows = 12
	// planSampleRows 是每套步骤返回的抽样行数。
	planSampleRows = 2
	// planSampleValues 是每个判定字段各取一行的取值种数上限。
	planSampleValues = 4
)

// planClass 是一类数据集：字段、单位、唯一键与适用规则都相同，可以共用一套步骤。
type planClass struct {
	ID       string
	Datasets []string
	Rules    []string
}

// planRecipe 与 planWaiver 沿用加工设计中的定义。
type (
	planRecipe = design.Recipe
	planWaiver = design.Waiver
)

// processingPlanHandler 提供制定设计的工具。inner 是单元的执行状态，设计确认后结果才写入其中。
type processingPlanHandler struct {
	inner   *ruleConfigMCPHandler
	classes []planClass
	// independent 表示独立重算：只比较数值，不要求输出与用途，规则在任一数据集上落实即可。
	independent bool

	mu      sync.Mutex
	recipes []planRecipe
	waivers []planWaiver
	outputs []design.Output
	unmet   []design.Gap
	// inherited 说明沿用的上次设计有哪些变化，不为空时智能体只处理变化的部分。
	inherited string
	// confirmed 是已请智能体再次确认过的 unmet 项；settled 表示沿用的设计通过核验即可直接采用。
	confirmed map[string]bool
	settled   bool
	// last 是最近一次完整执行的状态，built 按步骤名称与数据集记录其结果编号；passed 表示当前设计已通过核验。
	last   *ruleConfigMCPHandler
	built  map[string]map[string]string
	passed bool
	// ran 是 last 对应的设计；gaps 是当时没有算出的计算规则。
	ran  *design.Design
	gaps []calculationGap
	// issues 与 repeats 记录最近一次执行的问题及其连续重复次数，用于识别没有进展的返工。
	issues     string
	repeats    int
	shown      map[string]string // 各步骤最近一次返回的摘要，内容不变时不再重复
	warned     map[string]bool   // 已就空关联退回过一次的步骤
	reminded   map[string]bool   // 已就步骤先后提醒过一次的用途
	runs       int
	rejections int
	done       bool
}

// newProcessingPlanHandler 建立设计会话的处理器。
func newProcessingPlanHandler(inner *ruleConfigMCPHandler) *processingPlanHandler {
	return &processingPlanHandler{inner: inner, classes: inner.planClasses(), shown: map[string]string{}, warned: map[string]bool{}, reminded: map[string]bool{}, confirmed: map[string]bool{}}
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
	for _, in := range h.job.inputs {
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

// finished 判断设计是否已确认并入。
func (h *processingPlanHandler) finished() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.done
}

// verified 判断最近一次执行是否已通过核验。
func (h *processingPlanHandler) verified() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.passed
}

// tools 只提供读取、执行设计与提交；没有逐个加工和撰写结论的工具。
func (h *processingPlanHandler) tools() []mcpToolDefinition {
	keep := []string{"get_unit_context", "get_unit_context_part", "query_dataset", "declare_assertions", "search_operators", "request_operator"}
	var out []mcpToolDefinition
	if h.independent {
		keep = keep[:3]
	}
	for _, t := range h.inner.designTools() {
		if slices.Contains(keep, t.Name) {
			out = append(out, t)
		}
	}
	steps := processStepSchema()
	steps["properties"].(body)["with"] = body{"type": "string", "description": "join：要关联的对象。写设计中另一套步骤的名称时，每个数据集关联自己的那份结果；写「名称@d2」时固定关联 d2 的结果；写 d2 时关联原始数据集"}
	scope := body{"type": "array", "items": body{"type": "string"}, "description": "适用的类（k1…）或数据集（d1…）。省略时取步骤所标规则适用的全部数据集；有 input 时不超出上游的范围"}
	properties := body{
		"recipes": body{"type": "array", "maxItems": planRecipesMost, "items": body{"type": "object", "properties": body{
			"name":     body{"type": "string", "description": "这套步骤的业务名称，在设计内唯一，供 input 与 with 引用，例如「门店金额合计」"},
			"input":    body{"type": "string", "description": "上游步骤的名称；省略时从原始数据集开始"},
			"datasets": scope,
			"steps":    body{"type": "array", "minItems": 1, "maxItems": mcpProcessMaxSteps, "description": "按顺序执行的加工步骤", "items": steps},
			"vars":     body{"type": "object", "additionalProperties": body{"type": "object", "additionalProperties": true}, "description": "步骤中占位 [[名称]] 的内容，按类或数据集填写，例如 {\"k1\":{\"指标\":\"收入\"},\"d7\":{\"指标\":\"利润\"}}"},
		}, "required": []string{"name", "steps"}}},
		"remove": body{"type": "array", "items": body{"type": "string"}, "description": "从设计中删去的步骤名称"},
		"waivers": body{"type": "array", "description": "规则在某些数据集上无需加工的理由。计算规则与指标至少要在一个数据集上算出，不能整条豁免", "items": body{"type": "object", "properties": body{
			"ruleRef":  body{"type": "string"},
			"datasets": body{"type": "array", "items": body{"type": "string"}, "description": "类或数据集；省略表示全部适用数据集"},
			"reason":   body{"type": "string"},
		}, "required": []string{"ruleRef", "reason"}}},
		"context": body{"type": "object", "additionalProperties": body{"type": "string"}, "description": "表述核对所需的上下文取值（见 polishedRules.statementContext）"},
	}
	run := mcpToolDefinition{
		Name: "run_processing_plan",
		Description: "提交加工设计并由平台执行、核验。recipes 列出全部步骤，每套步骤只写一次，平台先用每类的一个数据集试算，通过后套用到该类全部数据集。" +
			"平台会记住设计：修正时只提交要改的步骤（同名即取代），平台重新计算全部受影响的结果。返回各步骤的抽样与行数、尚未落实的规则（missing）和合并后的核验问题。" +
			processStepGuide,
	}
	if !h.independent {
		properties["outputs"], properties["unmet"] = outputsSchema(), unmetSchema()
		run.Description += "outputs 写明哪些步骤的结果交付使用、各用在哪些图形与结论中；再次提交时整份取代，不改时省略。"
	}
	run.InputSchema = body{"type": "object", "properties": properties}
	if h.independent {
		return append(out, run)
	}
	return append(out, run, mcpToolDefinition{
		Name:        "submit_processing_plan",
		Description: "最近一次 run_processing_plan 已通过，且抽样结果符合规则原意时提交，平台采用这次执行的全部结果。不需要重复设计内容。",
		InputSchema: body{"type": "object", "properties": body{"notes": body{"type": "string", "description": "规则可能有另一种理解时说明；没有则省略"}}},
	})
}

// call 分派一次工具调用。智能体端逐个执行调用，这里用锁保证设计与执行结果一致。
func (h *processingPlanHandler) call(ctx context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	switch name {
	case "get_unit_context":
		return mcpToolOK(h.context())
	case "query_dataset":
		return h.query(rawArgs)
	case "declare_assertions":
		// 断言变化后，之前的核验不再作数，须重新执行设计。
		h.mu.Lock()
		h.passed = false
		h.mu.Unlock()
		return h.inner.designCall(ctx, name, rawArgs)
	case "get_unit_context_part", "search_operators", "request_operator":
		return h.inner.designCall(ctx, name, rawArgs)
	case "run_processing_plan":
		return h.run(ctx, rawArgs)
	case "submit_processing_plan":
		return h.submit(ctx, rawArgs)
	}
	return mcpToolError(body{"error": "unknown tool: " + name})
}

// context 是制定设计的上下文：数据集按类给出，字段与样例每类只写一次；版式等只与撰写有关的内容不提供，
// 设计思路保留，用来决定输出与图形。
func (h *processingPlanHandler) context() body {
	payload := h.inner.unitContext()
	for _, key := range []string{"structureRequirement", "outputSkeleton", "expectedSections", "sectionRequirements"} {
		delete(payload, key)
	}
	h.byClass(payload)
	payload["datasetClassesNotice"] = "datasetClasses 把字段、唯一键与适用规则都相同的数据集归为一类：每类只需编排一套步骤，datasets 填类编号，平台套用到类内全部数据集。sampleRows 取自类内第一个数据集。"
	if h.independent {
		return h.inner.fitUnitContext(payload)
	}
	if flows := h.inner.flowEntries(h.scopeLabel); len(flows) > 0 {
		payload["datasetFlows"] = flows
		payload["datasetFlowsNotice"] = "datasetFlows 是规则润色时按数据集整理、作者已看到的加工步骤：每种用途写明每行代表什么，steps 按应用先后排列，方括号内是依据的规则。" +
			"设计须为每种用途给出对应的结果，并保持步骤齐全、先后一致；没有 merged 的用途由各数据集分别加工。具体条件与算式以 polishedRules 的规则原文为准。"
	}
	if requests := chartRequests(h.inner.job.design); len(requests) > 0 {
		payload["chartRequests"] = requests
		payload["chartRequestsNotice"] = "chartRequests 是设计思路中写明的图形要求，每一项都须有 card 相同的图形用途对应，并在 basis 中摘录 text；现有字段确实算不出时才写入 unmet。"
	}
	h.mu.Lock()
	if len(h.recipes) > 0 {
		saved := body{"recipes": h.recipes, "outputs": h.outputs, "passed": h.passed,
			"notice": "上次会话已提交的设计仍然有效，不要从头重做：直接用 run_processing_plan 提交要改的步骤，没有要改的就提交空的 recipes 重新核验。"}
		if len(h.unmet) > 0 {
			saved["unmet"] = h.unmet
		}
		if h.inherited != "" && h.runs == 0 {
			saved["notice"] = h.inherited
		}
		payload["savedPlan"] = saved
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
	// 列名不同的合计分开列出，合并后仍须写明各自要求的结果列名。
	identity := func(check body) string {
		return fmt.Sprint(check["kind"], "|", check["description"], "|", check["resultField"])
	}
	for _, check := range checks {
		key := identity(check)
		if _, seen := datasets[key]; !seen {
			entry := body{"kind": check["kind"], "description": check["description"]}
			if name, ok := check["resultField"]; ok {
				entry["resultField"] = name
			}
			merged = append(merged, entry)
			datasets[key] = []string{}
		}
		if id, ok := check["dataset"].(string); ok {
			datasets[key] = append(datasets[key], id)
		}
	}
	for _, check := range merged {
		if ids := datasets[identity(check)]; len(ids) > 0 {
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
			for _, in := range h.inner.job.inputs {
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
	for _, in := range h.inner.job.inputs {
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

// run 更新设计并执行：检查引用与范围，每类试算一个数据集，全部通过后套用到其余数据集，再核验规则与输出。
func (h *processingPlanHandler) run(ctx context.Context, rawArgs json.RawMessage) mcpToolResult {
	var args struct {
		Recipes []planRecipe    `json:"recipes"`
		Remove  []string        `json:"remove"`
		Outputs []design.Output `json:"outputs"`
		Unmet   []design.Gap    `json:"unmet"`
		Waivers []planWaiver    `json:"waivers"`
		Context map[string]any  `json:"context"`
	}
	rawArgs = unquoteLists(rawArgs, "recipes", "steps", "outputs", "unmet", "waivers", "remove", "datasets")
	if err := decodeNumbers(rawArgs, &args); err != nil {
		return mcpToolError(body{"error": "参数格式不正确：recipes、steps 与 outputs 须直接写成 JSON 数组，不要整体加引号写成字符串。（" + err.Error() + "）"})
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	started := time.Now()
	h.inner.recordContext(args.Context)
	h.merge(args.Recipes, args.Remove, args.Waivers)
	if args.Outputs != nil {
		h.outputs = args.Outputs
	}
	if args.Unmet != nil {
		h.unmet = args.Unmet
	}
	h.passed = false
	if len(h.recipes) == 0 {
		return mcpToolError(body{"error": "设计中还没有步骤，请在 recipes 中列出"})
	}
	plan, problems := h.resolve()
	results := 0
	for _, step := range plan {
		results += len(step.scope)
	}
	if len(problems) == 0 && results > planResultsMost {
		return mcpToolError(body{"error": fmt.Sprintf("设计展开后有 %d 份结果，最多 %d 份：请合并同一数据集上的步骤", results, planResultsMost)})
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
			"notice": "以上步骤没有执行成功，其余步骤已保存在设计中。只修正并重新提交出错的步骤（沿用原名称），不要重交整份设计。"}
		if missing := h.missing(plan, nil, h.waived(nil)); len(missing) > 0 {
			out["missing"] = missing
		}
		if misplaced := misplacedVars(rawArgs); misplaced != "" {
			out["varsNotice"] = "vars 写在了 " + misplaced + "，平台没有读取。vars 须与 name、steps 并列，写在对应的那套步骤中"
			slog.Info("plan vars misplaced", "request_id", h.inner.job.requestID, "where", misplaced)
		}
		h.log(ctx, plan, results, "errors", len(problems), started)
		return mcpToolError(out)
	}
	notes := h.applyWaivers(scratch)
	h.last, h.built, h.ran = scratch, built, h.snapshot()
	assignRoles(scratch.processed, h.ran)
	report := scratch.runVerification()
	h.gaps = scratch.stageGaps(&report)
	failures := slices.DeleteFunc(slices.Clone(report.Failures), func(f verificationIssue) bool { return f.Code == "RULE_NOT_IMPLEMENTED" })
	missing := h.missing(plan, scratch, h.waived(scratch))
	var outputs []string
	if !h.independent {
		outputs = append(h.outputProblems(scratch, plan, built), h.flowProblems(&report)...)
	}
	outputs = append(outputs, verdictProblems(scratch.processed, scratch.chainCardRefs(), h.inner.job.inputs)...)
	issues := len(failures) + len(missing) + len(outputs)
	h.passed = issues == 0
	out := body{"status": "passed", "results": results, "recipes": h.summaries(scratch, plan, built)}
	if h.passed {
		out["notice"] = "全部规则都已落实并通过核验，输出与用途完整。请对照规则原文查看各步骤的抽样、行数与 warnings：符合原意时直接提交；发现口径不对时只重交要改的步骤。"
	} else {
		out["status"] = "failed"
		out["notice"] = "只修正 failures、missing 与 outputIssues 指出的内容并重新提交，其余步骤已保存，不要重交。"
	}
	if len(failures) > 0 {
		out["failures"] = h.groupIssues(scratch, built, failures)
	}
	if len(missing) > 0 {
		out["missing"] = missing
		out["missingNotice"] = "missing 是还没有步骤落实的规则与数据集。补上步骤并在 ruleRef 标注规则编号；规则在某些数据集上确实无需加工时用 waivers 说明，计算规则与指标至少要在一个数据集上算出。"
	}
	if len(outputs) > 0 {
		out["outputIssues"] = outputs
	}
	if h.stalled(failures, missing, outputs) && len(h.gaps) == 0 {
		out["stalled"] = true
		out["notice"] = "相同的未通过项已连续出现，继续重做不会有新的结果。请保留最符合规则原文的步骤直接提交；平台会标注未通过的核对项，由规则作者确认口径。"
	}
	if len(report.Warnings) > 0 {
		out["warnings"] = h.groupIssues(scratch, built, report.Warnings)
	}
	if len(notes) > 0 {
		out["waiverNotes"] = notes
	}
	h.log(ctx, plan, results, out["status"].(string), issues, started)
	return mcpToolOK(out)
}

// flowProblems 对没有按整理的步骤加工的用途提醒一次；再次执行仍不一致时采用现有设计，由结论标明。调用方须持有 h.mu。
func (h *processingPlanHandler) flowProblems(report *verificationReport) []string {
	var out []string
	for i, name := range report.OffFlow {
		if key := name + "\n" + report.offFlowDetails[i]; !h.reminded[key] {
			h.reminded[key] = true
			out = append(out, report.offFlowDetails[i])
		}
	}
	return out
}

// planRepeatsMost 是相同未通过项再次出现几次后不再要求重做。
const planRepeatsMost = 2

// stalled 判断相同的未通过项是否已连续出现多次。两次执行之间没有改善，通常是规则之间口径不一致，
// 应提交并由平台标注，把问题交给作者，而不是耗尽轮次。调用方须持有 h.mu。
func (h *processingPlanHandler) stalled(failures []verificationIssue, missing []body, outputs []string) bool {
	keys := slices.Clone(outputs)
	for _, f := range failures {
		keys = append(keys, strings.Join([]string{f.Code, f.RuleRef, f.Assertion}, "|"))
	}
	for _, m := range missing {
		keys = append(keys, fmt.Sprint(m["rule"], "|", m["datasets"]))
	}
	slices.Sort(keys)
	key := strings.Join(slices.Compact(keys), "\n")
	if key == "" || key != h.issues {
		h.issues, h.repeats = key, 0
		return false
	}
	h.repeats++
	return h.repeats >= planRepeatsMost
}

// log 记录一次执行的规模与结果，不写规则原文和业务数值。
func (h *processingPlanHandler) log(ctx context.Context, plan []planStep, results int, status string, issues int, started time.Time) {
	slog.InfoContext(ctx, "processing plan run", "request_id", h.inner.job.requestID, "run", h.runs, "recipes", len(plan),
		"classes", len(h.classes), "results", results, "status", status, "issues", issues, "duration_ms", time.Since(started).Milliseconds())
}

// merge 把本次提交并入设计：同名步骤取代原来的，其余追加；豁免按规则与范围取代。调用方须持有 h.mu。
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

// resolve 解析设计：核对名称与引用，按依赖排序，并确定每套步骤的适用数据集。全部问题一次返回。
func (h *processingPlanHandler) resolve() ([]planStep, []planProblem) {
	if len(h.recipes) > planRecipesMost {
		return nil, []planProblem{{recipe: h.recipes[planRecipesMost].Name, message: fmt.Sprintf("设计最多 %d 套步骤，请合并后用 remove 删去多余的", planRecipesMost)}}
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
		case r.Name == "" || planReservedName.MatchString(r.Name) || strings.Contains(r.Name, "@") || strings.Contains(r.Name, recipeSeparator):
			fail(r.Name, "名称不能为空、不能含 @ 或「 · 」，也不能写成 d1、p1、k1 这样的编号，请改用业务名称")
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
				fail(name, "input 引用的步骤「%s」不在设计中；已有步骤：%s", need, strings.Join(names, "、"))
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
		for _, in := range h.inner.job.inputs {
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
	next.independent = h.inner.independent
	h.inner.mu.Lock()
	next.declared, next.context = maps.Clone(h.inner.declared), maps.Clone(h.inner.context)
	h.inner.mu.Unlock()
	return next
}

// planRun 是设计的一次执行。built 按步骤名称与数据集记录结果编号，pilot 表示处于试算阶段。
type planRun struct {
	h       *processingPlanHandler
	scratch *ruleConfigMCPHandler
	steps   map[string]planStep
	scopes  map[string][]string
	built   map[string]map[string]string
	pilot   bool
}

// execute 按依赖顺序执行设计，返回各步骤在各数据集上的结果编号。先在每类中取一个数据集试算，有错误时不再展开。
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

// misplacedVars 指出写错位置的 vars：整份设计的顶层，或某个步骤之内。解码会忽略多余的键，不说明就只能看到「没有给出」。
func misplacedVars(rawArgs json.RawMessage) string {
	var args struct {
		Vars    json.RawMessage `json:"vars"`
		Recipes []struct {
			Name  string `json:"name"`
			Steps []struct {
				Vars json.RawMessage `json:"vars"`
			} `json:"steps"`
		} `json:"recipes"`
	}
	if json.Unmarshal(rawArgs, &args) != nil {
		return ""
	}
	var where []string
	if len(args.Vars) > 0 {
		where = append(where, "参数顶层")
	}
	for _, recipe := range args.Recipes {
		for i, step := range recipe.Steps {
			if len(step.Vars) > 0 {
				where = append(where, fmt.Sprintf("「%s」的第 %d 步", recipe.Name, i+1))
			}
		}
	}
	return strings.Join(where, "、")
}

// placeholders 合并适用于 source 的占位内容。键的写法与 datasets 相同（类、数据集编号或名称），范围小的优先：
// 类的内容先填，单个数据集写明的覆盖它。认不出的键不适用于任何数据集，由 placeholderHint 告知。
func (h *processingPlanHandler) placeholders(given map[string]map[string]any, source string) map[string]any {
	type match struct {
		key  string
		size int
	}
	var found []match
	for _, key := range slices.Sorted(maps.Keys(given)) {
		if ids, problem := h.scopeIDs([]string{key}); problem == "" && slices.Contains(ids, source) {
			found = append(found, match{key, len(ids)})
		}
	}
	slices.SortStableFunc(found, func(a, b match) int { return b.size - a.size })
	vars := map[string]any{}
	for _, m := range found {
		maps.Copy(vars, given[m.key])
	}
	return vars
}

// placeholderHint 说明这套步骤实际收到了哪些 vars 键，以及其中认不出的键，便于直接改对而不是反复重交。
func (h *processingPlanHandler) placeholderHint(given map[string]map[string]any) string {
	if len(given) == 0 {
		return "。这套步骤没有收到 vars；重新提交步骤时须连同 vars 一起写全"
	}
	var known, unknown []string
	for _, key := range slices.Sorted(maps.Keys(given)) {
		label := key + "（" + strings.Join(slices.Sorted(maps.Keys(given[key])), "、") + "）"
		if _, problem := h.scopeIDs([]string{key}); problem == "" {
			known = append(known, label)
		} else {
			unknown = append(unknown, label)
		}
	}
	out := "。已收到的 vars：" + strings.Join(known, "；")
	if len(unknown) > 0 {
		out += "。无法识别的键：" + strings.Join(unknown, "；") + "，键须是类或数据集编号，占位内容写在各编号之下"
	}
	return out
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
	vars := r.h.placeholders(step.Vars, source)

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
		name += recipeSeparator + in.Name
	}
	result, problem := r.scratch.processBatchEntry(processBatchItem{Dataset: input, Name: name, Vars: vars}, name, steps, nil, r.scopes)
	if strings.HasPrefix(problem, missingPlaceholders) {
		hint := r.h.placeholderHint(step.Vars)
		slog.Info("plan placeholders missing", "request_id", r.h.inner.job.requestID, "recipe", step.Name, "dataset", source, "problem", problem, "received", hint)
		problem += hint
	}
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
			return "", fmt.Sprintf("with %q 既不是设计中的步骤名称，也不是数据集编号", with)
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

// applyWaivers 把豁免写入执行状态，返回说明。须在执行之后调用：计算规则是否已有结果决定豁免是否有效。
// 写法无效的豁免（编号或数据集不存在、没有理由）从设计中移除并说明，不中断执行：留在设计中会使之后每次执行
// 都因同一条豁免失败，智能体无从删除，最终没有结论。没有落实的规则仍由 missing 列出，核验不会因此放宽。
func (h *processingPlanHandler) applyWaivers(scratch *ruleConfigMCPHandler) []string {
	var notes []string
	h.waivers = slices.DeleteFunc(slices.Clone(h.waivers), func(w planWaiver) bool {
		scope := []string{""}
		if len(w.Datasets) > 0 {
			ids, problem := h.scopeIDs(w.Datasets)
			if problem != "" {
				notes = append(notes, fmt.Sprintf("对 %s 的豁免无效，已移除：%s。", w.RuleRef, problem))
				return true
			}
			scope = ids
		}
		all := make([]processingWaiver, 0, len(scope))
		for _, id := range scope {
			all = append(all, processingWaiver{RuleRef: w.RuleRef, DatasetID: id, Reason: w.Reason})
		}
		said, problem := scratch.recordWaivers(all)
		notes = append(notes, said...)
		if problem != "" {
			notes = append(notes, fmt.Sprintf("对 %s 的豁免无效，已移除：%s。", w.RuleRef, problem))
		}
		return problem != ""
	})
	return slices.Compact(notes)
}

// waived 返回判断规则在数据集上是否已豁免的函数。scratch 为 nil（设计还没有执行）时按提交的豁免判断。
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

// missing 对照规则的适用范围列出设计没有落实的部分，口径与核验的 RULE_NOT_IMPLEMENTED 相同。
// scratch 为 nil 表示还没有执行，无从得知关联了哪些数据集，此时须先合计的规则落实一处即不列出。
func (h *processingPlanHandler) missing(plan []planStep, scratch *ruleConfigMCPHandler, waived func(rule, dataset string) bool) []body {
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
	for _, in := range h.inner.job.inputs {
		filled[in.ID] = len(in.Rows) > 0
	}
	cards := h.inner.chainCardRefs()
	var active []*processedDataset
	if scratch != nil {
		active = withJoinSources(slices.DeleteFunc(slices.Clone(scratch.processed), func(p *processedDataset) bool { return p.SupersededBy != "" }))
	}
	var out []body
	for _, ref := range cards {
		if ref.Card.Rendered() {
			continue
		}
		implemented := slices.ContainsFunc(ref.Datasets, func(id string) bool { return covered[ref.ID+"|"+id] })
		if scratch == nil && len(ref.together()) > 0 && implemented {
			continue
		}
		var ids []string
		for _, id := range ref.Datasets {
			if filled[id] && !covered[ref.ID+"|"+id] && !waived(ref.ID, id) && !coveredByCombined(active, cards, ref, id) {
				ids = append(ids, id)
			}
		}
		// 独立重算没有申报豁免的机会，规则在任一数据集上落实即可。
		if h.independent && implemented {
			continue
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
	for _, p := range scratch.processed {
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

// query 查询原始数据集或设计的结果。dataset 写步骤名称时取抽样数据集的结果，写「名称@d2」时取指定数据集的。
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

// submit 确认设计：最近一次执行已通过时并入单元的执行状态。未通过时退回；次数用尽、已是最后一次提交或反复没有进展时，
// 计算齐全的结果仍予采用并由核验结果标明，缺少计算的不采用。
func (h *processingPlanHandler) submit(_ context.Context, rawArgs json.RawMessage) mcpToolResult {
	var args struct {
		Final bool `json:"platformFinalSubmission"`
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
		if spent := args.Final || h.rejections > planRejectsMost || h.repeats >= planRepeatsMost; !spent || !h.usable() {
			feedback := "设计还没有通过核验，不能提交：先用 run_processing_plan 执行，修正返回的 errors、failures、missing 与 outputIssues，status 为 passed 后再提交。"
			return mcpToolError(body{"accepted": false, "errors": []string{feedback}, "feedback": feedback})
		}
	}
	h.adopt()
	return mcpToolOK(body{"accepted": true, "conclusion": body{"submitted": true}, "notice": "设计已采用。"})
}

// usable 判断最近一次完整执行能否在没有全部通过时采用：计算规则与指标都已算出。调用方须持有 h.mu。
func (h *processingPlanHandler) usable() bool { return h.last != nil && len(h.gaps) == 0 }

// adopt 把最近一次执行的结果与设计整体并入单元的执行状态。调用方须持有 h.mu。
func (h *processingPlanHandler) adopt() {
	next := h.last
	next.mu.Lock()
	defer next.mu.Unlock()
	h.inner.mu.Lock()
	defer h.inner.mu.Unlock()
	h.inner.processed, h.inner.owners = next.processed, next.owners
	h.inner.waivers, h.inner.context = next.waivers, next.context
	if !h.passed {
		h.repairOutputs()
	}
	h.inner.design = h.ran
	h.done = true
}

// settle 在会话结束却没有提交时，采用最近一次可用的执行结果；没有可用结果时返回假。
func (h *processingPlanHandler) settle() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.done && h.usable() {
		h.adopt()
	}
	return h.done
}

// inherit 载入上次的设计，只留下仍适用于当前规则与数据集的步骤，返回是否有可沿用的内容。
func (h *processingPlanHandler) inherit() bool {
	job := h.inner.job
	saved, changes, settled := job.inheritedDesign()
	if saved == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recipes, h.outputs, h.unmet, h.waivers = saved.Recipes, saved.Outputs, saved.Unmet, saved.Waivers
	h.settled = settled
	for _, gap := range saved.Unmet {
		h.confirmed[designKey(gap.Basis)] = true
	}
	h.inherited = "这是上次编排通过核验的设计，平台已换成本次的编号，并去掉了依据已改动或已移除的步骤。" + changes +
		"用 run_processing_plan 只提交需要新增或修改的步骤与受影响的 outputs，其余步骤直接沿用，不要重写。"
	return true
}

// failure 说明设计没有完成的原因：能指出缺少哪些计算时写明，否则沿用智能体的错误。
func (h *processingPlanHandler) failure(err error) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.gaps) > 0 {
		return issue(422, "CALCULATION_INCOMPLETE", "加工设计没有算出 "+gapTitles(h.gaps)+"，本次没有生成结论。请检查这些规则所需的字段是否齐全、口径是否写明，再重新编排。", "/agentLogicRules")
	}
	if err != nil {
		return err
	}
	return invalidPiOutput()
}

// writingContext 把单元上下文整理成撰写所需的内容：附上设计中各输出的结果行与用途，去掉只与加工有关的说明。
// 撰写者没有参与加工，不附上结果就只能逐份查询，数百次查询会挤掉较早的内容，甚至停滞。
// 结果按步骤归组，每组只写一次字段；从内容最少的一组开始放，放不下的整组省略并说明。
func (h *ruleConfigMCPHandler) writingContext(payload body) body {
	switch {
	case h.stage == unitStageBatch:
		h.batchContext(payload)
		return h.fitUnitContext(payload)
	case h.stage == unitStageMerge:
		h.batchFinalContext(payload)
		return h.fitUnitContext(payload)
	case h.design == nil:
		return h.fitUnitContext(payload)
	}
	tables := map[string]bool{}
	used := map[string]bool{}
	listed := h.resultTables()
	for _, t := range listed {
		tables[t.id] = true
	}
	h.mu.Lock()
	processed := slices.Clone(h.processed)
	h.mu.Unlock()
	for _, p := range processed {
		used[p.Source] = true
		for id := range p.JoinedNames {
			used[id] = true
		}
	}
	h.keepDatasets(payload, func(string) bool { return true })
	many := len(listed) > batchMoreThan
	if many {
		// 数十个数据集的字段与样例会占满上下文，放不下结果，因此按类列出。
		newProcessingPlanHandler(h).byClass(payload)
		payload["datasetClassesNotice"] = "datasetClasses 把字段与适用规则都相同的数据集归为一类，规则中的 k 编号指类内全部数据集。结论须覆盖全部数据集，并写实际名称，不写 k 编号。"
	} else if datasets, ok := payload["datasets"].([]body); ok {
		for _, ds := range datasets {
			if id, _ := ds["id"].(string); used[id] {
				delete(ds, "sampleRows")
			}
		}
	}
	silent, open := h.splitGaps()
	if len(open) > 0 {
		payload["unmet"] = open
		payload["unmetNotice"] = "unmet 是设计思路要求、但现有数据无法得到的内容，结论中只需简短说明缺口，不要用其他数字代替。"
	}
	if len(silent) > 0 {
		payload["silentGaps"] = silent
		payload["silentGapsNotice"] = silentGapsNotice
	}
	payload = h.fitUnitContext(payload)

	at := map[string]int{}
	var entries []body
	var long []string
	for _, p := range processed {
		if !tables[p.ID] {
			continue
		}
		name := recipeOf(p.Name)
		limit := writingRows
		if many {
			if limit = writingShortRows; len(p.Rows) > limit {
				if !slices.Contains(long, name) {
					long = append(long, name)
				}
				continue
			}
		}
		fields := columnFields(p)
		key := name + "|" + strings.Join(fields, "|")
		g, seen := at[key]
		if !seen {
			g = len(entries)
			at[key] = g
			columns := make([]body, 0, len(p.Columns))
			for _, c := range p.Columns {
				columns = append(columns, columnContext(c))
			}
			entry := body{"name": name, "columns": columns, "results": []body{}}
			if o := h.design.Output(name); o != nil {
				entry["grain"], entry["usedBy"] = o.Grain, o.UsedBy
			}
			entries = append(entries, entry)
		}
		rows := make([][]any, min(len(p.Rows), limit))
		for r := range rows {
			for _, field := range fields {
				rows[r] = append(rows[r], transportScalar(p.Rows[r][field]))
			}
		}
		result := body{"id": p.ID, "dataset": p.Source, "rowCount": len(p.Rows), "rows": rows}
		if p.selection != "" {
			result["selection"] = selectionNotice(p.selection, p.Columns)
		}
		if overall := overallContext(p.asInput()); overall != nil {
			result["overall"] = overall["values"]
		}
		entries[g]["results"] = append(entries[g]["results"].([]body), result)
	}
	size := func(value any) int {
		encoded, _ := json.Marshal(value)
		return utf8.RuneCount(encoded)
	}
	order := make([]int, len(entries))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return size(entries[a]) - size(entries[b]) })
	room := writingContextRunes - size(payload)
	fits := map[int]bool{}
	for _, i := range order {
		if need := size(entries[i]); need <= room {
			room -= need
			fits[i] = true
		} else {
			long = append(long, entries[i]["name"].(string))
		}
	}
	shown := []body{}
	for i, entry := range entries {
		if fits[i] {
			shown = append(shown, entry)
		}
	}
	notice := "results 是平台按加工设计算出的结果：每份的 rows 按 columns 的次序逐行列出，行号从 1 起，用 id 与行号引用；usedBy 说明这份结果用在哪些图形与结论的哪些问题上，每个 focus 都要在结论中回答。" +
		"加工已通过核验，直接依据这些数据撰写并提交，不需要也不能再加工；rows 少于 rowCount 时才用 query_dataset 读取其余行，派生数字用 compute 计算。"
	if len(long) > 0 {
		slices.Sort(long)
		notice += "「" + strings.Join(slices.Compact(long), "」「") + "」内容较多没有附上，结论用到时再用 query_dataset 查询。"
	}
	payload["results"], payload["resultsNotice"] = shown, notice
	slog.Info("writing context", "request_id", h.job.requestID, "groups", len(shown), "omitted", len(long), "characters", size(payload))
	return payload
}

// runProcessingDesign 由智能体制定加工设计、平台执行并采用。上次的设计仍然完整适用时直接采用，不发起会话。
// 没有得到可用的设计时返回错误：没有加工结果就没有依据可写。
func (s *Server) runProcessingDesign(ctx context.Context, job *unitAnalysisJob, handler *ruleConfigMCPHandler) error {
	plan := newProcessingPlanHandler(handler)
	started := time.Now()
	finish := func(source string, err error) {
		slog.InfoContext(ctx, "processing design finished", "request_id", job.requestID, "title", job.title, "source", source, "adopted", plan.finished(), "passed", plan.passed,
			"runs", plan.runs, "recipes", len(plan.recipes), "outputs", len(plan.outputs), "classes", len(plan.classes), "datasets", len(job.inputs), "duration_ms", time.Since(started).Milliseconds(), "error", err)
	}
	if plan.inherit() {
		// 例如只移除了数据集：原有步骤已覆盖全部规则，不必再请智能体设计。
		if plan.run(ctx, json.RawMessage(`{}`)); plan.passed && plan.settled {
			plan.settle()
			finish("inherited", nil)
			return rulePreviewStep(ctx, "executing", "process", "上次的加工设计仍然适用，已在本次数据上重新计算并通过核验。")
		}
		plan.runs, plan.issues, plan.repeats = 0, "", 0
	}
	if err := rulePreviewStep(ctx, "executing", "process", fmt.Sprintf("%d 个数据集归为 %d 类，正在设计加工步骤、输出与用途，由平台统一执行。", len(job.inputs), len(plan.classes))); err != nil {
		return err
	}
	budget := piAttemptPlan{First: processingPlanBudget, Retry: processingPlanRetry}
	if deadline, ok := ctx.Deadline(); ok {
		left := time.Until(deadline)
		budget.First, budget.Retry = min(budget.First, left/2), min(budget.Retry, left/4)
	}
	if job.develop != nil {
		// 等待算子开发的时间另外加给每次运行，不挤占设计本身。
		budget.First, budget.Retry = budget.First+operatorDevelopAllowance, budget.Retry+operatorDevelopAllowance
	}
	token, cleanup := s.mcp.register(mcpProcessingPlanDomain, job.meta, plan, stageTokenTTL(ctx))
	defer cleanup()
	var returned json.RawMessage
	err := s.skillAgent().runSkill(context.WithValue(withoutConclusionRelay(ctx), piAttemptPlanKey{}, budget), unifiedAgentRequest{
		accepted: plan.finished,
		Skill:    mcpProcessingPlanDomain, MCPURL: s.mcpEndpointURL(mcpProcessingPlanDomain), ExecutionToken: token,
		Task: &unifiedAgentTask{Title: job.title, Mode: cmp.Or(job.meta.Mode, "preview"), Notes: job.missing},
	}, &returned, func() error {
		if !plan.finished() {
			return invalidPiOutput()
		}
		return nil
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	adopted := plan.settle()
	finish("agent", err)
	if !adopted {
		return plan.failure(err)
	}
	message := "加工设计已执行并通过核验。"
	if !plan.passed {
		message = "加工设计已执行，部分核对项没有通过，将在结论中标明。"
	}
	return rulePreviewStep(ctx, "executing", "process", message)
}
