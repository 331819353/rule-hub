package platform

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/design"
	"rulehub/internal/engine"
)

// 链路流程：把一个已发布的链路版本还原成可以画成流程图的步骤。按效果预览发布的链路直接取加工调用；
// 旧版计算包按指标保存，先还原成算子链文本，再逐个调用拆成步骤。两者输出同一种结构，只读，不执行计算。

// chainFlowStep 是流程图中的一步。Title 与 Summary 由旧版算子链给出；加工调用留空，由页面按 Detail 描述。
type chainFlowStep struct {
	Index   int    `json:"index"`
	Op      string `json:"op"`
	RuleRef string `json:"ruleRef,omitempty"`
	Note    string `json:"note,omitempty"`
	Title   string `json:"title,omitempty"`
	Summary string `json:"summary,omitempty"`
	Detail  body   `json:"detail,omitempty"`
	// Steps 是组合算子展开后的步骤。
	Steps []chainFlowStep `json:"steps,omitempty"`
}

// chainFlowDataset 是一组连续步骤及其结果；Input 是直接输入，Source 是最初的数据集。
type chainFlowDataset struct {
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	Input   string            `json:"input"`
	Source  string            `json:"source"`
	Columns []processedColumn `json:"columns"`
	Steps   []chainFlowStep   `json:"steps"`
	// Output 是对结果的说明，例如单位与小数位。
	Output string `json:"output,omitempty"`
}

// chainFlowRule 是步骤的设计依据：规则或指标的原文、类别，以及它服务的指标。
type chainFlowRule struct {
	Ref   string `json:"ruleRef"`
	Title string `json:"title"`
	// Kind 是规则卡片的类别，设计思路中的指标为 metric。
	Kind        string   `json:"kind,omitempty"`
	Instruction string   `json:"instruction,omitempty"`
	Metrics     []string `json:"metrics,omitempty"`
}

// chainFlow 是一个链路版本的完整流程。Datasets 为空时 Note 说明原因。
type chainFlow struct {
	Datasets []chainFlowDataset `json:"datasets"`
	Names    map[string]string  `json:"names"`
	Rules    []chainFlowRule    `json:"rules,omitempty"`
	Note     string             `json:"note,omitempty"`
	// Design 是加工设计：各份输出的粒度、字段与用途。早于加工设计发布的链路没有。
	Design *chainFlowDesign `json:"design,omitempty"`
}

// chainFlowDesign 是页面展示的加工设计。YAML 是完整设计的文字形式，供查看与导出，平台不读取它。
type chainFlowDesign struct {
	Outputs []chainFlowOutput `json:"outputs"`
	Unmet   []design.Gap      `json:"unmet,omitempty"`
	YAML    string            `json:"yaml"`
}

// chainFlowOutput 是一份输出：来自哪套步骤、一行代表什么、有哪些字段，以及用在哪些图形与结论问题上。
type chainFlowOutput struct {
	From    string           `json:"from"`
	Grain   []string         `json:"grain"`
	Fields  []string         `json:"fields"`
	Charts  []chainFlowChart `json:"charts"`
	Focuses []string         `json:"focuses"`
}

// chainFlowChart 是一张图：Card 为图形类型的中文名称，没有指定类型时为空，由平台按数据选择。
type chainFlowChart struct {
	Intent string `json:"intent"`
	Card   string `json:"card,omitempty"`
}

// designView 整理一份加工设计供页面使用；没有设计或无法输出时返回 nil。
func designView(d *design.Design) *chainFlowDesign {
	if d == nil {
		return nil
	}
	text, err := d.YAML()
	if err != nil {
		return nil
	}
	view := &chainFlowDesign{Outputs: []chainFlowOutput{}, Unmet: d.Unmet, YAML: text}
	for _, o := range d.Outputs {
		out := chainFlowOutput{From: o.From, Grain: append([]string{}, o.Grain...), Fields: append([]string{}, o.Fields...), Charts: []chainFlowChart{}, Focuses: []string{}}
		for _, use := range o.UsedBy {
			switch use.Type {
			case design.UseChart:
				chart := chainFlowChart{Intent: use.Intent}
				if use.Card != "" {
					chart.Card = cardTypeName(use.Card)
				}
				out.Charts = append(out.Charts, chart)
			case design.UseConclusion:
				out.Focuses = append(out.Focuses, use.Focus)
			}
		}
		view.Outputs = append(view.Outputs, out)
	}
	return view
}

// chainFlow 还原链路版本 c 的流程，名称取自它所依据的单元版本。
func (s *Server) chainFlow(rq *request, o *object, c *operatorChain) chainFlow {
	flow := chainFlow{Datasets: []chainFlowDataset{}, Names: map[string]string{}}
	unit := o.Versions[c.UnitVersion]
	var p executionPackage
	if unit == nil || json.Unmarshal(c.Package, &p) != nil {
		flow.Note = "无法读取该链路版本的步骤。"
		return flow
	}
	cfg, err := engine.DecodeConfig(unit.Config)
	if err != nil {
		flow.Note = "无法读取该链路所依据的单元版本。"
		return flow
	}
	dict := chainDictionary{Datasets: map[string]string{}, Fields: map[string][]chainField{}}
	for i, ds := range sceneDatasets(cfg) {
		binding, _ := s.resolveTable(rq.tenant, ds.TableID)
		scope := rulePreviewScope(cfg, ds.DatasetID)
		dict.Datasets[scope] = effectDatasetName(ds, binding.Table.Name, i)
		for _, f := range binding.Table.Fields {
			dict.Fields[scope] = append(dict.Fields[scope], chainField{f.ID, f.Alias, f.Type})
		}
		part, _ := cfg.ForDataset(ds.DatasetID)
		for _, f := range part.DerivedFields {
			dict.Fields[scope] = append(dict.Fields[scope], chainField{f.FieldID, f.Alias, f.Type})
		}
	}
	switch {
	case p.Chain != nil:
		flow.addCalls(p.Chain, dict)
		flow.addRules(publishedEffectRules(cfg))
		flow.Design = designView(p.Chain.Design)
	case len(p.Measures) > 0:
		for i, m := range p.Measures {
			flow.addMeasure(fmt.Sprintf("m%d", i+1), m, dict)
		}
	default:
		// 固定模板由专用程序计算，没有可以逐步展示的算子。
		flow.Note = strings.TrimSpace("该链路使用固定计算模板，没有逐步的算子。" + p.Summary)
	}
	return flow
}

// addCalls 按执行顺序加入加工调用。步骤可以用编号、数据集标识或名称引用数据集，统一换成编号。
func (f *chainFlow) addCalls(chain *previewChain, dict chainDictionary) {
	alias, source := map[string]string{}, map[string]string{}
	fields := map[string][]chainField{}
	for id, scope := range chain.Inputs {
		f.Names[id] = dict.Datasets[scope]
		source[id], fields[id] = id, dict.Fields[scope]
		for _, key := range []string{id, scope, dict.Datasets[scope]} {
			alias[key] = id
		}
	}
	resolve := func(key string) string {
		if id, ok := alias[strings.TrimSpace(key)]; ok {
			return id
		}
		return key
	}
	for _, call := range chain.Calls {
		var args struct {
			Dataset, Name string
			Steps         []body
		}
		if json.Unmarshal(call.Args, &args) != nil {
			f.Note = "部分步骤无法读取。"
			continue
		}
		input := resolve(args.Dataset)
		out := chainFlowDataset{ID: call.ID, Name: args.Name, Input: input, Source: source[input], Columns: []processedColumn{}, Steps: []chainFlowStep{}}
		if out.Source == "" {
			out.Source = input
		}
		for i, detail := range args.Steps {
			step := chainFlowStep{Index: i + 1, Detail: detail}
			step.Op, _ = detail["op"].(string)
			step.Op = strings.ToLower(strings.TrimSpace(step.Op))
			step.RuleRef, _ = detail["ruleRef"].(string)
			step.Note, _ = detail["note"].(string)
			if step.Op == "custom" {
				step.Title, step.Summary = describeScriptStep(chain.Operators, detail)
				if d := composedOperator(chain.Operators, detail); d != nil && len(d.Flow) > 0 {
					args, _ := detail["args"].(map[string]any)
					step.Steps = compositeFlowSteps(*d, args)
				}
			}
			if with, ok := detail["with"].(string); ok {
				detail["with"] = resolve(with)
			}
			out.Steps = append(out.Steps, step)
		}
		// 步骤可能以字段编号引用，只给出实际出现的字段名称，不列出数据集的其他字段。
		for _, field := range fields[out.Source] {
			if strings.Contains(string(call.Args), field.ID) {
				out.Columns = append(out.Columns, processedColumn{Field: field.ID, Label: field.Name, Type: field.Type})
			}
		}
		source[call.ID] = out.Source
		alias[call.ID] = call.ID
		if args.Name != "" {
			alias[args.Name] = call.ID
		}
		f.Datasets = append(f.Datasets, out)
	}
}

// addRules 列出步骤中引用的规则与指标，编号与编排时一致：L 为逻辑规则，S 为样式规则，M 为设计思路中的指标。
func (f *chainFlow) addRules(opt engine.RuleOptimization) {
	used := map[string]bool{}
	for _, d := range f.Datasets {
		for _, step := range d.Steps {
			for _, ref := range strings.FieldsFunc(step.RuleRef, func(r rune) bool { return !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') }) {
				used[ref] = true
			}
		}
	}
	add := func(rule chainFlowRule) {
		if used[rule.Ref] {
			f.Rules = append(f.Rules, rule)
		}
	}
	// 口径由规则规定的指标没有自己的步骤，通过来源草稿对应到实现它的规则卡片。
	metrics := func(card engine.RuleCard) (names []string) {
		for _, metric := range opt.Metrics {
			if slices.ContainsFunc(metric.RuleIDs, func(id string) bool { return slices.Contains(card.SourceRuleIDs, id) }) {
				names = append(names, metric.Name)
			}
		}
		return names
	}
	for i, card := range opt.LogicCards {
		add(chainFlowRule{"L" + strconv.Itoa(i+1), card.Title, card.Category, card.Instruction, metrics(card)})
	}
	for i, card := range opt.StyleCards {
		add(chainFlowRule{"S" + strconv.Itoa(i+1), card.Title, card.Category, card.Instruction, metrics(card)})
	}
	for i, metric := range opt.Metrics {
		add(chainFlowRule{metricRef(i), metric.Name, "metric", metric.Instruction, []string{metric.Name}})
	}
}

// addMeasure 把一个指标的算子链拆成步骤。公式与关联的右侧子链单独成组，再由对应的步骤汇入。
func (f *chainFlow) addMeasure(id string, m engine.Measure, dict chainDictionary) {
	calls, _, err := readFlowCalls(dict.expression(m))
	if err != nil || len(calls) == 0 {
		f.Note = "部分步骤无法读取。"
		return
	}
	custom := map[string]string{}
	for _, step := range m.Steps {
		if step.Custom != nil {
			custom[step.Custom.Code] = step.Custom.Name
		}
	}
	output := fmt.Sprintf("保留 %d 位小数", m.Precision)
	if m.Unit != "" {
		output = "单位 " + m.Unit + "，" + output
	}
	f.addBranch(id, m.Label, output, calls, custom)
}

// addBranch 加入一条以取数开头的链，子链先于使用它的链加入。
func (f *chainFlow) addBranch(id, name, output string, calls []flowCall, custom map[string]string) {
	source := ""
	if len(calls[0].args) > 0 {
		source = calls[0].args[0].text
	}
	out := chainFlowDataset{ID: id, Name: name, Input: source, Source: source, Output: output, Columns: []processedColumn{}, Steps: []chainFlowStep{}}
	for i, call := range calls[1:] {
		step := chainFlowStep{Index: i + 1, Op: call.method, Title: call.title(custom), Summary: call.summary()}
		for j, arg := range call.args {
			if len(arg.chain) > 0 {
				branch := fmt.Sprintf("%s.%d.%d", id, i+1, j)
				f.addBranch(branch, step.Title+"的右侧数据", "", arg.chain, custom)
				step.Op, step.Detail = "join", body{"with": branch}
			}
		}
		out.Steps = append(out.Steps, step)
	}
	f.Datasets = append(f.Datasets, out)
}

// flowCall 是算子链文本中的一次调用，参数保留文字形式；chain 非空表示该参数是一条子链。
type flowCall struct {
	method string
	args   []flowArg
}

type flowArg struct {
	text  string
	chain []flowCall
}

// readFlowCalls 拆分由平台自己生成的算子链文本，返回调用与剩余文本。只用于展示：不校验清单、授权与参数类型，
// 因此下架的自订算子和已移除的字段也能照原样显示。
func readFlowCalls(text string) ([]flowCall, string, error) {
	var calls []flowCall
	for {
		open := strings.IndexByte(text, '(')
		if open < 0 {
			return nil, text, fmt.Errorf("invalid chain text")
		}
		call := flowCall{method: text[:open]}
		text = text[open+1:]
		for !strings.HasPrefix(text, ")") {
			arg, rest, err := readFlowArg(text)
			if err != nil {
				return nil, text, err
			}
			call.args = append(call.args, arg)
			text = strings.TrimPrefix(rest, ",")
		}
		calls = append(calls, call)
		text = text[1:]
		if !strings.HasPrefix(text, ".") {
			return calls, text, nil
		}
		text = text[1:]
	}
}

// readFlowArg 读取一个参数：子链、参数引用，或 JSON 字面量。
func readFlowArg(text string) (flowArg, string, error) {
	if strings.HasPrefix(text, "datasource(") {
		chain, rest, err := readFlowCalls(text)
		return flowArg{chain: chain}, rest, err
	}
	if strings.HasPrefix(text, "param(") {
		calls, rest, err := readFlowCalls(text)
		if err != nil || len(calls[0].args) == 0 {
			return flowArg{}, rest, fmt.Errorf("invalid parameter reference")
		}
		return flowArg{text: "参数「" + calls[0].args[0].text + "」"}, rest, nil
	}
	// 自订算子的具名实参含参数引用，不是合法 JSON，按配对的花括号整体跳过。
	if strings.HasPrefix(text, "{") {
		depth, quoted := 0, false
		for i := 0; i < len(text); i++ {
			switch c := text[i]; {
			case quoted && c == '\\':
				i++
			case c == '"':
				quoted = !quoted
			case !quoted && c == '{':
				depth++
			case !quoted && c == '}':
				if depth--; depth == 0 {
					return flowArg{}, text[i+1:], nil
				}
			}
		}
		return flowArg{}, text, fmt.Errorf("unclosed object")
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return flowArg{}, text, err
	}
	return flowArg{text: fmt.Sprint(value)}, text[decoder.InputOffset():], nil
}

// title 返回算子清单中的名称；自订算子使用发布时的名称与版本。
func (c flowCall) title(custom map[string]string) string {
	if c.method == "use" && len(c.args) > 1 {
		name := custom[c.args[0].text]
		if name == "" {
			name = c.args[0].text
		}
		return name + " v" + c.args[1].text
	}
	if i := slices.IndexFunc(operatorLibrary, func(e operatorEntry) bool { return e.Method == c.method }); i >= 0 {
		return operatorLibrary[i].Name
	}
	return c.method
}

// summary 用业务文字概括参数：比较符与排序方向译为中文，子链不在此展开。
func (c flowCall) summary() string {
	words := map[string]string{"eq": "等于", "ne": "不等于", "gt": "大于", "gte": "大于等于", "lt": "小于", "lte": "小于等于"}
	var parts []string
	for _, arg := range c.args {
		if arg.text != "" {
			parts = append(parts, arg.text)
		}
	}
	compare := func(op string) string {
		if word, ok := words[op]; ok {
			return word
		}
		return op
	}
	switch c.method {
	case "use":
		return ""
	case "filter":
		if len(parts) == 2 {
			return parts[0] + " 等于 " + parts[1]
		}
		if len(parts) == 3 {
			return parts[0] + " " + compare(parts[1]) + " " + parts[2]
		}
	case "having":
		if len(parts) == 2 {
			return compare(parts[0]) + " " + parts[1]
		}
	case "threshold":
		if len(parts) >= 3 {
			return compare(parts[0]) + " " + parts[1] + " 时提示「" + parts[2] + "」"
		}
	case "sort", "rank", "rowNumber", "denseRank":
		if len(parts) == 1 {
			return map[string]string{"asc": "从小到大", "desc": "从大到小"}[parts[0]]
		}
	case "limit":
		if len(parts) == 2 {
			return "前 " + parts[0] + " 项" + map[string]string{"true": "，保留末位并列"}[parts[1]]
		}
	case "ratio", "percent", "profitPercent", "add", "difference":
		return map[bool]string{true: "多对一匹配"}[slices.Contains(parts, "manyToOne")]
	}
	return strings.Join(parts, "、")
}
