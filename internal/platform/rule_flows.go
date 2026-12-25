package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"rulehub/internal/engine"
)

// 按数据集整理规则：四类卡片确定后，由 rule-polish 技能把它们排成每个数据集的加工步骤（engine.DatasetFlow）。
// 数据集逐个进行，每个用单独的会话，完成一个再开始下一个，页面随即显示已完成的数据集；规则复核同时在后台进行。
// 平台核对适用于该数据集的每条规则都有步骤，且没有用到不适用的数据集。某个数据集整理失败时继续下一个，
// 规则本身不受影响；全部失败时页面改按规则类别展示。

const (
	// arrangeFlows 是整理任务的标识，技能据此只整理步骤，不重新润色。
	arrangeFlows = "arrange_steps"
	// flowBudget 是整理一个数据集的时长；flowReserve 是任务时限中留给收尾的时间，不足时不再开始下一个数据集。
	flowBudget  = 240 * time.Second
	flowReserve = 2 * time.Minute
	// flowIssuesMost 是一次最多退回的问题数，避免反馈过长。
	flowIssuesMost = 30
)

// flowRule 是须落实为步骤的一条规则：L 逻辑规则、S 样式规则、M 由字段直接统计的指标。
type flowRule struct {
	ID       string
	Title    string
	Text     string
	Category string
	// Datasets 是规则适用的数据集。
	Datasets []string
}

// flowRules 按卡片次序列出规则，编号与加工设计一致；datasets 为空的规则不列出。
func flowRules(opt engine.RuleOptimization, datasets []string) []flowRule {
	var out []flowRule
	add := func(id, title, text, category string, applies func(string) bool) {
		rule := flowRule{ID: id, Title: title, Text: text, Category: category}
		for _, ds := range datasets {
			if applies(ds) {
				rule.Datasets = append(rule.Datasets, ds)
			}
		}
		if len(rule.Datasets) > 0 {
			out = append(out, rule)
		}
	}
	for i, c := range opt.LogicCards {
		add("L"+strconv.Itoa(i+1), c.Title, c.Instruction, c.Category, c.AppliesToDataset)
	}
	for i, c := range opt.StyleCards {
		add("S"+strconv.Itoa(i+1), c.Title, c.Instruction, c.Category, c.AppliesToDataset)
	}
	for i, m := range opt.Metrics {
		if m.Chained() {
			add("M"+strconv.Itoa(i+1), m.Name, m.Instruction, "metric", func(ds string) bool { return slices.Contains(m.DatasetIDs, ds) })
		}
	}
	return out
}

// flowWork 是一次润色的整理进度：各数据集共用的规则与编号，以及已经整理好的用途。
type flowWork struct {
	rules  []flowRule
	order  []string // 数据集的整理次序，与单元中的次序一致
	fields map[string]optimizationDataset
	// short 与 ids 在数据集标识和会话中的短编号（d1…）之间换算，避免长标识重复输出时写错。
	short, ids map[string]string
	// previous 是重新润色前保存的结果，规则没有变化时沿用其写法。
	previous *engine.RuleOptimization
	flows    []engine.DatasetFlow
	skips    []engine.FlowSkip
}

// newFlowWork 准备一次整理；order 中没有字段信息的数据集不参与。
func newFlowWork(opt engine.RuleOptimization, previous *engine.RuleOptimization, order []string, fields map[string]optimizationDataset) *flowWork {
	w := &flowWork{fields: fields, short: map[string]string{}, ids: map[string]string{}, previous: previous}
	for _, id := range order {
		if _, ok := fields[id]; ok && w.short[id] == "" {
			w.order = append(w.order, id)
			w.short[id] = "d" + strconv.Itoa(len(w.order))
			w.ids[w.short[id]] = id
		}
	}
	w.rules = flowRules(opt, w.order)
	return w
}

// applied 列出适用于一个数据集的规则编号。
func (w *flowWork) applied(dataset string) []string {
	out := []string{}
	for _, r := range w.rules {
		if slices.Contains(r.Datasets, dataset) {
			out = append(out, r.ID)
		}
	}
	return out
}

// mergeWording 匹配规则中表示一个数值要同时用到几个数据集的说法。
var mergeWording = regexp.MustCompile(`合计|总计|相加|加总|之和|除以|÷|占|比重|差额|相减|减去|关联|匹配|对应|合并|同一|对比|相比|对照`)

// combines 判断用途的合并步骤有没有规则依据：几个数据集只是各自汇总、并列展示时不需要合并。
func (w *flowWork) combines(f engine.DatasetFlow) bool {
	return !f.Merged() || slices.ContainsFunc(f.Steps, func(s engine.FlowStep) bool {
		return s.Category == engine.FlowMerge && slices.ContainsFunc(w.rules, func(r flowRule) bool {
			return slices.Contains(s.Rules, r.ID) && mergeWording.MatchString(r.Text)
		})
	})
}

// covered 列出一个数据集上已有步骤的规则：先整理的数据集若把它纳入合并用途，相关规则不必重复整理。
func (w *flowWork) covered(dataset string) map[string]bool {
	out := map[string]bool{}
	for _, f := range w.flows {
		if f.Uses(dataset) {
			for _, s := range f.Steps {
				for _, ref := range s.Rules {
					out[ref] = true
				}
			}
		}
	}
	return out
}

// shorten 把用途中的数据集标识换成短编号，不改动原来的用途。
func (w *flowWork) shorten(flows []engine.DatasetFlow, keep func(engine.DatasetFlow) bool) []engine.DatasetFlow {
	out := []engine.DatasetFlow{}
	for _, f := range flows {
		if !keep(f) {
			continue
		}
		datasets := make([]engine.FlowDataset, 0, len(f.Datasets))
		for _, d := range f.Datasets {
			if id := w.short[d.DatasetID]; id != "" {
				datasets = append(datasets, engine.FlowDataset{DatasetID: id, Role: d.Role})
			}
		}
		f.Datasets = datasets
		out = append(out, f)
	}
	return out
}

// handler 准备整理一个数据集的会话；适用的规则都已有步骤时返回 nil。
func (w *flowWork) handler(dataset string) *flowHandler {
	covered := w.covered(dataset)
	h := &flowHandler{work: w, focus: dataset, covered: covered, asked: map[string]bool{}}
	rules := []body{}
	partners := map[string]bool{dataset: true}
	pending := false
	for _, r := range w.rules {
		if !slices.Contains(r.Datasets, dataset) {
			continue
		}
		pending = pending || !covered[r.ID]
		names := make([]string, 0, len(r.Datasets))
		for _, id := range r.Datasets {
			names, partners[id] = append(names, w.short[id]), true
		}
		rules = append(rules, body{"id": r.ID, "title": r.Title, "category": r.Category, "instruction": r.Text, "datasets": names})
	}
	if !pending {
		return nil
	}
	entries := []body{}
	for _, id := range w.order {
		if !partners[id] {
			continue
		}
		columns := make([]string, 0, len(w.fields[id].Fields))
		for _, f := range w.fields[id].Fields {
			name := f.Field
			if f.Label != "" && f.Label != f.Field {
				name += "（" + f.Label + "）"
			}
			columns = append(columns, name)
		}
		entries = append(entries, body{"id": w.short[id], "name": w.fields[id].Name, "fields": columns})
	}
	h.request = body{"task": arrangeFlows, "focus": body{"id": w.short[dataset], "name": w.fields[dataset].Name}, "rules": rules, "datasets": entries}
	if arranged := w.shorten(w.flows, func(f engine.DatasetFlow) bool { return f.Uses(dataset) }); len(arranged) > 0 {
		h.request["arranged"] = arranged
	}
	// 规则完全相同的数据集沿用相同的名称与说法，读者才看得出它们的加工方式一致。
	mine := w.applied(dataset)
	for _, id := range w.order {
		if id == dataset {
			break
		}
		if slices.Equal(w.applied(id), mine) {
			if similar := w.shorten(w.flows, func(f engine.DatasetFlow) bool { return f.Uses(id) && !f.Merged() }); len(similar) > 0 {
				h.request["similar"] = similar
				break
			}
		}
	}
	if w.previous != nil {
		if before := w.shorten(w.previous.Flows, func(f engine.DatasetFlow) bool { return f.Uses(dataset) }); len(before) > 0 {
			old := []body{}
			for _, r := range flowRules(*w.previous, []string{dataset}) {
				old = append(old, body{"id": r.ID, "instruction": r.Text})
			}
			h.request["previous"] = body{"flows": before, "rules": old}
		}
	}
	return h
}

// flowHandler 为整理一个数据集提供读取与提交两个工具，工具名称与润色相同。
type flowHandler struct {
	work    *flowWork
	focus   string
	covered map[string]bool
	// asked 是已提醒过一次的合并用途。
	asked   map[string]bool
	request body

	mu    sync.Mutex
	done  bool
	flows []engine.DatasetFlow
	skips []engine.FlowSkip
}

// flowSchema 是用途列表的提交结构。
func flowSchema() body {
	text := func(description string) body { return body{"type": "string", "description": description} }
	var categories, kinds, labels, windows []string
	for _, c := range engine.FlowCategories {
		categories, labels = append(categories, c.Key), append(labels, c.Key+" "+c.Label)
	}
	for _, k := range engine.FlowWindowKinds {
		kinds, windows = append(kinds, k.Key), append(windows, k.Key+" "+k.Label)
	}
	return body{"type": "array", "maxItems": engine.MaxDatasetFlows, "items": body{"type": "object", "properties": body{
		"name":  text("用途的业务名称，例如「各区域销售汇总」，不重复"),
		"grain": text("结果每一行代表什么，例如「每行一个区域」「每行一张工单」"),
		"datasets": body{"type": "array", "description": "没有 merge 步骤时只写 focus；有 merge 步骤时写参与合并的全部数据集，包括 focus", "items": body{"type": "object", "properties": body{
			"datasetId": text("数据集编号 d1…"), "role": text("仅合并用途：它在合并中的作用，例如「提供各区域的预算」")}, "required": []string{"datasetId"}}},
		"steps": body{"type": "array", "maxItems": engine.MaxFlowSteps, "description": "按实际应用的先后排列", "items": body{"type": "object", "properties": body{
			"category": body{"type": "string", "enum": categories, "description": strings.Join(labels, "；")},
			"text":     text("这一步做什么，写明字段、条件或算式"),
			"window": body{"type": "object", "description": "仅 window 步骤", "properties": body{
				"kind": body{"type": "string", "enum": kinds, "description": strings.Join(windows, "；")}, "within": text("在什么范围内算，例如「每个区域内」「全部记录」"),
				"order": text("按什么顺序，例如「销售金额从高到低」；占比与组内合计可省略"), "result": text("得到什么，例如「产品线的区域内名次」")}, "required": []string{"kind", "within", "result"}},
			"operator": text("仅 operator 步骤：算子名称"),
			"rules":    body{"type": "array", "items": body{"type": "string"}, "description": "依据的规则编号 L1、S1、M1"},
		}, "required": []string{"category", "text", "rules"}}},
	}, "required": []string{"name", "grain", "datasets", "steps"}}}
}

// tools 列出整理任务的工具。
func (h *flowHandler) tools() []mcpToolDefinition {
	return []mcpToolDefinition{
		{
			Name: "get_polish_context",
			Description: "读取整理任务（task 为 arrange_steps）：focus（本次要整理的数据集）、rules（适用于它的已润色规则、类别与适用数据集）、datasets（相关数据集的编号、名称与字段）；" +
				"另可能含 arranged（已包含它的合并用途）、similar（规则相同的数据集已整理的用途）、previous（重新润色前的步骤与规则）。",
			InputSchema: body{"type": "object", "properties": body{}, "additionalProperties": false},
		},
		{
			Name:        "submit_polished_rules",
			Description: "提交 focus 数据集的全部用途 flows。rules 中的每条规则都要有步骤（arranged 已包含的除外），确实用不到的写入 skips。未通过时按反馈修正后重新提交全部内容。",
			InputSchema: body{"type": "object", "properties": body{"flows": flowSchema(), "skips": body{"type": "array", "description": "规则在 focus 上确实用不到时说明原因；没有则为空数组", "items": body{"type": "object", "properties": body{
				"rule": body{"type": "string"}, "reason": body{"type": "string", "description": "用业务语言说明，例如「该数据集没有区域字段」"},
			}, "required": []string{"rule", "reason"}}}}, "required": []string{"flows"}},
		},
	}
}

// call 分派一次工具调用。
func (h *flowHandler) call(_ context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	switch name {
	case "get_polish_context":
		return mcpToolOK(h.request)
	case "submit_polished_rules":
		return h.submit(rawArgs)
	}
	return mcpToolError(body{"error": "unknown tool: " + name})
}

// finished 判断整理结果是否已被接受。
func (h *flowHandler) finished() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.done
}

// submit 核对并保存整理结果。最后一次提交只保留没有问题的用途，缺少步骤的规则由页面列出，不再退回。
func (h *flowHandler) submit(rawArgs json.RawMessage) mcpToolResult {
	var args struct {
		Flows []engine.DatasetFlow `json:"flows"`
		Skips []engine.FlowSkip    `json:"skips"`
		Final bool                 `json:"platformFinalSubmission"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return mcpToolError(body{"accepted": false, "feedback": "参数格式错误：" + err.Error()})
	}
	flows, skips, issues := h.check(args.Flows, args.Skips)
	if len(issues) > 0 && (!args.Final || len(flows) == 0) {
		if more := len(issues) - flowIssuesMost; more > 0 {
			issues = append(issues[:flowIssuesMost], fmt.Sprintf("另有 %d 项同类问题", more))
		}
		return mcpToolError(body{"accepted": false, "errors": issues, "feedback": "步骤未通过核对，请修正后重新提交全部内容：\n- " + strings.Join(issues, "\n- ")})
	}
	h.mu.Lock()
	h.flows, h.skips, h.done = flows, skips, true
	h.mu.Unlock()
	return mcpToolOK(body{"accepted": true, "conclusion": body{"flows": len(flows)}})
}

// check 整理并核对一个数据集的用途，返回没有问题的用途、有效的跳过说明与问题列表。
func (h *flowHandler) check(submitted []engine.DatasetFlow, skipped []engine.FlowSkip) ([]engine.DatasetFlow, []engine.FlowSkip, []string) {
	w := h.work
	name := func(id string) string { return w.fields[id].Name }
	rules := map[string]flowRule{}
	for _, r := range w.rules {
		if slices.Contains(r.Datasets, h.focus) {
			rules[r.ID] = r
		}
	}
	var flows []engine.DatasetFlow
	var skips []engine.FlowSkip
	var issues []string
	if len(submitted) > engine.MaxDatasetFlows {
		issues = append(issues, fmt.Sprintf("一个数据集至多 %d 种用途，按同一对象汇总的指标请写在同一种用途中", engine.MaxDatasetFlows))
		submitted = submitted[:engine.MaxDatasetFlows]
	}
	covered := maps.Clone(h.covered)
	names := map[string]bool{}
	for _, f := range w.flows {
		if f.Uses(h.focus) {
			names[f.Name] = true
		}
	}
	for i, f := range submitted {
		f.Normalize()
		problems := f.Problems()
		if names[f.Name] {
			problems = append(problems, "用途名称重复；arranged 中已有的用途不要再提交")
		}
		names[f.Name] = true
		seen := map[string]bool{}
		for j := range f.Datasets {
			d := &f.Datasets[j]
			id, ok := w.ids[strings.TrimSpace(d.DatasetID)]
			if !ok || seen[id] {
				problems = append(problems, "数据集 "+d.DatasetID+" 不存在或重复")
				continue
			}
			seen[id], d.DatasetID, d.Role = true, id, strings.TrimSpace(d.Role)
			if !f.Merged() {
				d.Role = ""
			}
		}
		if !seen[h.focus] || !f.Merged() && len(seen) > 1 {
			problems = append(problems, "本次只整理「"+name(h.focus)+"」：没有合并步骤的用途只写这一个数据集，合并用途须包含它")
		}
		used := map[string]bool{}
		reached := map[string]bool{}
		for j, s := range f.Steps {
			if len(s.Rules) == 0 {
				problems = append(problems, fmt.Sprintf("第 %d 步没有写明依据的规则 rules", j+1))
			}
			slices.Sort(s.Rules)
			f.Steps[j].Rules = slices.Compact(s.Rules)
			for _, ref := range f.Steps[j].Rules {
				r, ok := rules[ref]
				if !ok {
					problems = append(problems, fmt.Sprintf("第 %d 步的规则 %s 不适用于「%s」", j+1, ref, name(h.focus)))
					continue
				}
				used[ref] = true
				for _, id := range r.Datasets {
					reached[id] = true
				}
			}
		}
		for _, id := range slices.Sorted(maps.Keys(seen)) {
			if len(used) > 0 && !reached[id] {
				problems = append(problems, "「"+name(id)+"」参与了合并，但没有任何一步依据的规则适用于它")
			}
		}
		// 说法无法穷举，因此只提醒一次；再次提交仍为合并时采用。
		if key := "merge:" + f.Name; len(problems) == 0 && !w.combines(f) && !h.asked[key] {
			h.asked[key] = true
			problems = append(problems, "依据的规则没有要求把这些数据集的数值合到一起计算，只是各自汇总。请改为只写「"+name(h.focus)+"」自己的步骤；规则确实要求合并时原样再提交一次")
		}
		if len(problems) > 0 {
			for _, p := range problems {
				issues = append(issues, fmt.Sprintf("flows[%d]「%s」：%s", i, f.Name, p))
			}
			continue
		}
		maps.Copy(covered, used)
		flows = append(flows, f)
	}
	for _, s := range skipped {
		r, ok := rules[s.Rule]
		s.Reason = strings.TrimSpace(s.Reason)
		if !ok || s.Reason == "" || len(s.Reason) > 1000 {
			issues = append(issues, "skips 中的规则 "+s.Rule+" 不存在，或没有写明原因")
			continue
		}
		if covered[s.Rule] {
			continue
		}
		before := 0
		for _, old := range w.skips {
			if old.Rule == s.Rule {
				before++
			}
		}
		if before+1 >= len(r.Datasets) {
			issues = append(issues, fmt.Sprintf("规则 %s 不能在全部适用的数据集上跳过，至少要落实到一种用途中", s.Rule))
			continue
		}
		covered[s.Rule] = true
		s.DatasetIDs = []string{h.focus}
		skips = append(skips, s)
	}
	for _, ref := range w.applied(h.focus) {
		if !covered[ref] {
			issues = append(issues, fmt.Sprintf("规则 %s「%s」还没有步骤", ref, rules[ref].Title))
		}
	}
	return flows, skips, issues
}

// arrangeProgress 是逐个整理时交给页面的进度：Done 为已处理的数据集，Failed 为没有整理出来的，Current 为正在整理的。
type arrangeProgress struct {
	Done    []string `json:"done"`
	Failed  []string `json:"failed"`
	Current string   `json:"current,omitempty"`
	Total   int      `json:"total"`
}

// arrange 逐个整理数据集，完成一个再开始下一个；每次变化都调用 report。任务剩余时间不足时停止，其余数据集留待重新润色。
func (v *skillReviewer) arrange(ctx context.Context, w *flowWork, report func(arrangeProgress)) {
	progress := arrangeProgress{Done: []string{}, Failed: []string{}, Total: len(w.order)}
	for i, dataset := range w.order {
		if deadline, ok := ctx.Deadline(); ctx.Err() != nil || ok && time.Until(deadline) < flowReserve {
			slog.WarnContext(ctx, "rule steps stopped early", "done", i, "datasets", len(w.order), "error", ctx.Err())
			break
		}
		progress.Current = dataset
		report(progress)
		if h := w.handler(dataset); h != nil {
			if v.activity != nil {
				_ = v.activity(piActivity{Stage: "executing", Message: fmt.Sprintf("正在整理「%s」的加工步骤（%d/%d）。", w.fields[dataset].Name, i+1, len(w.order))})
			}
			started := time.Now()
			err := v.run(ctx, mcpRulePolishDomain, h, flowBudget, h.finished)
			h.mu.Lock()
			w.flows, w.skips = append(w.flows, h.flows...), append(w.skips, h.skips...)
			slog.InfoContext(ctx, "rule steps arranged", "dataset", i+1, "datasets", len(w.order), "flows", len(h.flows), "duration_ms", time.Since(started).Milliseconds(), "error", err)
			h.mu.Unlock()
			if err != nil {
				progress.Failed = append(slices.Clone(progress.Failed), dataset)
			}
		}
		progress.Done, progress.Current = append(slices.Clone(progress.Done), dataset), ""
	}
	report(progress)
}

// arrangeRuleFlows 在后台逐个整理数据集的步骤，返回的函数等待完成并把结果写入 into。
// partial 不为空时，每完成一个数据集就收到当前的规则与步骤，供页面先行展示。
func (v *skillReviewer) arrangeRuleFlows(ctx context.Context, w *flowWork, into *engine.RuleOptimization, partial func(body) error) func() {
	// 复核会同时改写卡片中的断言，这里只取展示所需的内容。
	cards := func(group []engine.RuleCard) []engine.RuleCard {
		out := make([]engine.RuleCard, 0, len(group))
		for _, c := range group {
			out = append(out, engine.RuleCard{Title: c.Title, Instruction: c.Instruction, Category: c.Category, Renders: c.Renders, RuleDatasetScope: c.RuleDatasetScope, SourceRuleIDs: c.SourceRuleIDs})
		}
		return out
	}
	logic, style, metrics := cards(into.LogicCards), cards(into.StyleCards), into.Metrics
	var wg sync.WaitGroup
	wg.Go(func() {
		v.arrange(ctx, w, func(progress arrangeProgress) {
			if partial != nil {
				_ = partial(body{"logicCards": logic, "styleCards": style, "metrics": metrics, "flows": w.flows, "flowSkips": w.skips, "progress": progress})
			}
		})
	})
	return func() {
		wg.Wait()
		into.Flows, into.FlowSkips = w.flows, w.skips
	}
}

// sameFlows 把步骤完全相同、各自加工的用途合为一种，设计时只需编排一套步骤。合并用途本来只有一份，不变。
func sameFlows(flows []engine.DatasetFlow) []engine.DatasetFlow {
	at := map[string]int{}
	var out []engine.DatasetFlow
	for _, f := range flows {
		if !f.Merged() {
			key := jsonFingerprint([]any{f.Grain, f.Steps})
			if i, ok := at[key]; ok {
				out[i].Datasets = append(slices.Clone(out[i].Datasets), f.Datasets...)
				continue
			}
			at[key] = len(out)
		}
		out = append(out, f)
	}
	return out
}

// flowEntries 是加工设计上下文中的步骤清单：数据集换成本次编号，步骤写成一行文字以节省篇幅。
func (h *ruleConfigMCPHandler) flowEntries(label func([]string) string) []body {
	var out []body
	for _, f := range sameFlows(h.ruleOptimization().Flows) {
		ids := h.flowDatasets(f)
		if len(ids) == 0 {
			continue
		}
		steps := make([]string, 0, len(f.Steps))
		for _, s := range f.Steps {
			line := engine.FlowLabel(s.Category)
			if s.Operator != "" {
				line += "（" + s.Operator + "）"
			}
			line += "：" + s.Text
			if w := s.Window; w != nil {
				line += "（范围：" + w.Within
				if w.Order != "" {
					line += "；顺序：" + w.Order
				}
				line += "；得到：" + w.Result + "）"
			}
			steps = append(steps, line+" ["+strings.Join(s.Rules, ",")+"]")
		}
		entry := body{"name": f.Name, "grain": f.Grain, "datasets": label(ids), "steps": steps}
		if f.Merged() {
			roles := map[string]string{}
			for _, d := range f.Datasets {
				if id, ok := h.job.ids[d.DatasetID]; ok {
					roles[id] = d.Role
				}
			}
			entry["merged"] = roles
		}
		out = append(out, entry)
	}
	return out
}

// flowDatasets 把用途中的数据集换成本次编号；已移除的去掉，合并处理的相同数据集只留一个。
func (h *ruleConfigMCPHandler) flowDatasets(f engine.DatasetFlow) []string {
	var ids []string
	for _, d := range f.Datasets {
		if id, ok := h.job.ids[d.DatasetID]; ok {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b string) int { return datasetOrdinal(a) - datasetOrdinal(b) })
	return slices.Compact(ids)
}

// flowOps 是各类步骤在加工中可能对应的操作。没有列出的类别不核对：选取字段、展示格式与标色不改变计算，
// 字段计算与汇总后计算可以直接写在其他步骤的算式里，分组包含在汇总中。
var flowOps = map[string][]string{
	engine.FlowFilter:       {"filter"},
	engine.FlowMerge:        {"join"},
	engine.FlowAggregate:    {"aggregate", "pivot"},
	engine.FlowWindowStep:   {"window", "compare_period"},
	engine.FlowCompare:      {"compare_period", "window", "join", "derive", "pivot"},
	engine.FlowResultFilter: {"filter", "limit"},
	engine.FlowPivot:        {"pivot"},
	engine.FlowSort:         {"sort"},
	engine.FlowLimit:        {"limit", "filter"},
	engine.FlowOperator:     {"custom"},
}

// flowPathsMost 限制一份结果追溯的加工路径数，多层合并时不至于展开过多。
const flowPathsMost = 200

// flowPath 是从某个原始数据集到一份结果经过的操作。
type flowPath struct {
	source string
	ops    []string
}

// offFlow 找出没有按整理的步骤加工的用途，返回其名称与说明。waived 判断规则是否已说明无需加工。
// 只核对筛选、合并、汇总、窗口、排序等可以从执行记录判断的步骤是否齐全、先后是否一致；数值由规则断言另行核对。
func (h *ruleConfigMCPHandler) offFlow(processed []*processedDataset, waived func(rule, dataset string) bool) (names, details []string) {
	flows := sameFlows(h.ruleOptimization().Flows)
	if len(flows) == 0 {
		return nil, nil
	}
	paths := map[string][]flowPath{}
	known := map[string]bool{}
	for _, p := range processed {
		known[p.ID] = true
	}
	upstream := func(id string) []flowPath {
		if known[id] {
			return paths[id]
		}
		return []flowPath{{source: id}}
	}
	// 结果按生成次序排列，引用的上游总在前面。
	for _, p := range processed {
		current := slices.Clone(upstream(p.Input))
		for _, s := range p.Steps {
			op := s.Op
			if op == "sql" {
				op = "*"
			}
			if with, ok := s.Detail["with"].(string); ok && op == "join" {
				current = append(current, upstream(with)...)
			}
			for i := range current {
				current[i].ops = append(slices.Clone(current[i].ops), op)
			}
		}
		paths[p.ID] = current[:min(len(current), flowPathsMost)]
	}
	bySource := map[string][][]string{}
	for _, list := range paths {
		for _, p := range list {
			bySource[p.source] = append(bySource[p.source], p.ops)
		}
	}
	for _, f := range flows {
		ids := h.flowDatasets(f)
		if len(ids) == 0 || f.Merged() && len(ids) < 2 {
			continue
		}
		// 合并用途共同得到一份结果：其中一条路径含全部步骤即可；各自加工时每个数据集都要满足。
		var missed []string
		for _, id := range ids {
			want := expectedOps(f, id, waived)
			if !slices.ContainsFunc(bySource[id], func(ops []string) bool { return followsFlow(ops, want) }) {
				missed = append(missed, id)
			}
		}
		if len(missed) == 0 || f.Merged() && len(missed) < len(ids) {
			continue
		}
		names = append(names, f.Name)
		details = append(details, fmt.Sprintf("用途「%s」要求依次%s，%s 上没有这样的加工结果。请按 datasetFlows 的步骤与先后补齐；规则原文确实要求其他先后时，保持现有步骤再执行一次即可。",
			f.Name, strings.Join(flowOrder(f), "、"), strings.Join(missed, "、")))
	}
	return names, details
}

// expectedOps 列出一种用途在某个数据集上应依次出现的操作，已说明无需加工的规则不要求。
// 合并用途中，合并之前的筛选与汇总分属不同数据集，且先汇总再合并与先合并再汇总都可能正确，只要求合并及其后的步骤。
func expectedOps(f engine.DatasetFlow, dataset string, waived func(rule, dataset string) bool) [][]string {
	var want [][]string
	merged := !f.Merged()
	for _, s := range f.Steps {
		merged = merged || s.Category == engine.FlowMerge
		ops := flowOps[s.Category]
		if !merged || len(ops) == 0 || f.Merged() && s.Category == engine.FlowAggregate ||
			!slices.ContainsFunc(s.Rules, func(ref string) bool { return !waived(ref, dataset) }) {
			continue
		}
		want = append(want, ops)
	}
	return want
}

// followsFlow 判断操作序列是否依次包含要求的步骤。一次操作可以同时完成相邻的几步，例如一次筛选写多个条件、行转列同时汇总。
func followsFlow(ops []string, want [][]string) bool {
	at := 0
	for _, op := range ops {
		for at < len(want) && (op == "*" || slices.Contains(want[at], op)) {
			at++
		}
		// 平台不追踪 SQL 内部的先后，不据此判断不一致。
		if op == "*" {
			return true
		}
	}
	return at == len(want)
}

// flowOrder 列出一种用途中参与核对的步骤名称。
func flowOrder(f engine.DatasetFlow) []string {
	var out []string
	for _, s := range f.Steps {
		if label := engine.FlowLabel(s.Category); len(flowOps[s.Category]) > 0 && (len(out) == 0 || out[len(out)-1] != label) {
			out = append(out, label)
		}
	}
	return out
}
