package platform

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// 一个主题常按入参分支：整体入参输出整体报告，某个产业入参只输出该产业的内容。只在设计思路里写「只输出命中分支」
// 无法约束执行——每个单元照样取数、撰写并进入综合。章节可以设置执行条件，由平台按本次入参决定执行哪些单元，
// 未命中的单元不取数、不撰写、不进入综合，预览与上线共用同一个判断。

const (
	conditionIn    = "in"
	conditionNotIn = "not_in"
	// conditionMaxValues 是一个执行条件最多列出的取值数。
	conditionMaxValues = 200
)

// sectionCondition 是章节的执行条件：主题检索参数 Parameter 的取值属于（或不属于）Values 时执行。
type sectionCondition struct {
	Parameter string   `json:"parameter"`
	Op        string   `json:"op,omitempty"`
	Values    []string `json:"values"`
}

// issue 说明条件本身的问题，没有问题时返回空串。
func (c *sectionCondition) issue() string {
	switch {
	case c == nil:
		return ""
	case strings.TrimSpace(c.Parameter) == "":
		return "请选择执行条件所依据的检索参数"
	case c.Op != "" && c.Op != conditionIn && c.Op != conditionNotIn:
		return "执行条件仅支持「属于」与「不属于」"
	case len(c.Values) == 0 || len(c.Values) > conditionMaxValues || slices.ContainsFunc(c.Values, func(v string) bool { return strings.TrimSpace(v) == "" }):
		return fmt.Sprintf("请填写 1 至 %d 个执行条件的取值", conditionMaxValues)
	}
	return ""
}

// holds 判断本次入参是否满足条件。params 须已补齐默认值，见 effective。
// 参数有多个取值时，任意一个属于即为属于；没有传入也没有默认值时不属于任何取值。
func (c *sectionCondition) holds(params map[string]any) bool {
	if c == nil {
		return true
	}
	hit := slices.ContainsFunc(parameterTexts(params[c.Parameter]), func(v string) bool {
		return slices.ContainsFunc(c.Values, func(want string) bool { return strings.EqualFold(strings.TrimSpace(want), v) })
	})
	return hit != (c.Op == conditionNotIn)
}

// parameterTexts 把一个入参展开为文本取值。
func parameterTexts(v any) []string {
	switch x := v.(type) {
	case nil:
		return nil
	case []any:
		var out []string
		for _, item := range x {
			out = append(out, parameterTexts(item)...)
		}
		return out
	case []string:
		return slices.Clone(x)
	case map[string]any:
		var out []string
		for _, key := range slices.Sorted(maps.Keys(x)) {
			out = append(out, parameterTexts(x[key])...)
		}
		return out
	case string:
		return []string{strings.TrimSpace(x)}
	case json.Number:
		return []string{x.String()}
	}
	return []string{strings.TrimSpace(fmt.Sprint(v))}
}

// branchInput 是判断分支所需的本次入参。assets 提供省略参数时的默认值；explicit 标明哪些参数由调用方传入，
// 为 nil 时 params 中的参数都视为调用方传入。
type branchInput struct {
	params   map[string]any
	explicit map[string]bool
	assets   map[string]parameterAsset
}

// effective 返回某个章节实际使用的参数值，供执行条件判断。省略的参数不一定出现在 params 中：算子引用的参数会留空，
// 由章节取自己封存的默认值；字段绑定也可以有自己的默认值。这里按取数时的先后次序补齐：
// 调用方传入 > 数据集绑定的默认值 > 章节封存的默认值 > 参数库默认值。只用于判断与展示，不写回 params。
func (topic topicConfig) effective(section string, in branchInput) (map[string]any, error) {
	values := maps.Clone(in.params)
	if values == nil {
		values = map[string]any{}
	}
	for _, p := range topic.SearchParameters {
		_, given := in.params[p.Name]
		if p.ParameterID == "" || given && (in.explicit == nil || in.explicit[p.Name]) {
			continue
		}
		field := "params." + p.Name
		bound, err := p.boundDefault(section, field)
		if err != nil {
			return nil, err
		}
		if bound != nil {
			values[p.Name] = bound
			continue
		}
		if given {
			continue
		}
		asset := in.assets[p.ParameterID]
		raw := p.chainDefaults[section]
		if len(raw) == 0 {
			raw = asset.Default
		}
		if len(raw) == 0 {
			continue
		}
		value, err := (parameterAsset{Type: p.Type, Shape: p.Shape}).normalizeDefault(raw, p.inputShape(), field)
		if err != nil {
			return nil, err
		}
		if value != nil {
			values[p.Name] = value
		}
	}
	return values, nil
}

// boundDefault 返回章节内字段绑定共同声明的默认值。各数据集的默认值不一致，或只有部分数据集声明时返回 nil，
// 此时没有唯一的章节取值，沿用参数自身的默认值。
func (p topicSearchParameter) boundDefault(section, field string) (any, error) {
	var out any
	for _, b := range p.Bindings {
		if b.SectionCode != section || b.Chain || b.APIInput != "" {
			continue
		}
		if b.Default == nil {
			return nil, nil
		}
		value, err := normalizeTopicBindingDefault(p, b, field)
		if err != nil {
			return nil, err
		}
		if value == nil || out != nil && !slices.Equal(parameterTexts(out), parameterTexts(value)) {
			return nil, nil
		}
		out = value
	}
	return out, nil
}

// topicBranch 是一次执行的分支结果。
type topicBranch struct {
	// input 是判断所用的入参，复查时以同一份入参重新判断。
	input branchInput
	// params 是命中单元实际使用的参数值（含省略时的默认值），写入分支说明。
	params map[string]any
	// skipped 是没有命中的章节标题；note 是附在设计思路之后的说明，见 branchDesign。
	skipped []string
	note    string
	// declared 表示分支由执行条件决定；为假时只能依据设计思路的文字。
	declared bool
}

// branchTextRule 匹配设计思路中「只输出命中分支」「未命中的分支不输出」这类要求。
var branchTextRule = regexp.MustCompile(`(?:只|仅)(?:需|能|允许)?(?:输出|展示|执行|保留|写|生成)[^。；;\n]{0,10}(?:命中|对应)[^。；;\n]{0,6}(?:分支|单元|板块)|(?:未命中|没有命中|非命中)[^。；;\n]{0,12}(?:不输出|不得|不展示|跳过|不执行|禁止|不写)`)

// 分支说明的开头，随设计思路传给撰写与核对的各个环节；设计思路声明的板块此时只要求输出命中的部分。
const (
	branchDeclaredMark = "【本次入参命中的分支】"
	branchTextMark     = "【本次入参】"
)

// conditional 判断主题是否有章节设置了执行条件。
func (topic topicConfig) conditional() bool {
	return topic.branch != nil && topic.branch.declared || slices.ContainsFunc(topic.Sections, func(s section) bool { return s.When != nil })
}

// forParams 按本次入参（省略时按实际生效的默认值）只保留命中的章节，返回新的配置，不改动原配置。only 是调用方指定的章节编码。
// 没有章节命中，或指定的章节不适用于本次入参时报错，不会退回执行全部章节。
func (topic topicConfig) forParams(in branchInput, only string) (topicConfig, error) {
	declared := topic.conditional()
	branch := &topicBranch{input: in, declared: declared}
	if declared {
		var kept []section
		for _, s := range topic.Sections {
			params, err := topic.effective(s.Code, in)
			if err != nil {
				return topic, sectionError(err, s.Code, true)
			}
			if s.When.holds(params) {
				kept = append(kept, s)
				continue
			}
			if s.Code == only {
				return topic, sectionError(issue(422, "SECTION_NOT_APPLICABLE", "该章节不适用于本次入参", "/sectionCode"), s.Code, true)
			}
			branch.skipped = append(branch.skipped, s.Title)
		}
		if len(kept) == 0 {
			return topic, issue(422, "NO_APPLICABLE_SECTION", "本次入参没有命中任何分析单元的执行条件，请检查入参或主题的单元执行条件", "/params")
		}
		topic.Sections = kept
		if topic.Compiled != nil {
			plan := *topic.Compiled
			active := func(code string) bool {
				return slices.ContainsFunc(kept, func(s section) bool { return s.Code == code })
			}
			plan.Sections, plan.Written = keepCodes(plan.Sections, active), keepCodes(plan.Written, active)
			// 输出计划按全部单元编制，不适用于其中一个分支。
			plan.Output = nil
			topic.Compiled = &plan
		}
	}
	if len(topic.Sections) > 0 {
		params, err := topic.effective(topic.Sections[0].Code, in)
		if err != nil {
			return topic, err
		}
		branch.params = params
	}
	branch.note = topic.branchNote(branch)
	topic.branch = branch
	return topic, nil
}

// keepCodes 返回满足条件的章节编码，不改动原切片。
func keepCodes(codes []string, keep func(string) bool) []string {
	var out []string
	for _, code := range codes {
		if keep(code) {
			out = append(out, code)
		}
	}
	return out
}

// branchNote 写出本次入参与命中的单元，供撰写者判断分支。没有执行条件的主题只给出入参。
func (topic topicConfig) branchNote(branch *topicBranch) string {
	var params []string
	for _, name := range slices.Sorted(maps.Keys(branch.params)) {
		values := parameterTexts(branch.params[name])
		if len(values) == 0 {
			continue
		}
		label := name
		for _, p := range topic.SearchParameters {
			if p.Name == name && strings.TrimSpace(p.Label) != "" && p.Label != name {
				label = p.Label + "（" + name + "）"
			}
		}
		params = append(params, label+" = "+truncateRunes(strings.Join(values, "、"), 200))
	}
	given := "本次入参：" + strings.Join(params, "；") + "。"
	if len(params) == 0 {
		given = "本次没有传入参数。"
	}
	if !branch.declared {
		return branchTextMark + given + "设计思路要求只输出命中的分支：请先按入参判断命中哪个分支，只写该分支的板块；其他分支的单元、对象与结论一概不写，也不要说明没有写。"
	}
	names := make([]string, len(topic.Sections))
	for i, s := range topic.Sections {
		names[i] = s.Title
	}
	return branchDeclaredMark + given + "命中的单元：「" + strings.Join(names, "」「") + "」。只输出与这些单元对应的板块，设计思路中其他分支的内容一概不写，也不要说明没有写。"
}

// branchDesign 在设计思路之后附上分支说明。没有分支要求，或没有设计思路时原样返回。
func (topic topicConfig) branchDesign(design string) string {
	if strings.TrimSpace(design) == "" || topic.branch == nil || !topic.branch.declared && !branchTextRule.MatchString(simplify(design)) {
		return design
	}
	return strings.TrimSpace(design + "\n\n" + topic.branch.note)
}

// splitBranchDesign 分开设计思路与分支说明；没有说明时后者为空。
func splitBranchDesign(design string) (text, note string) {
	for _, mark := range []string{branchDeclaredMark, branchTextMark} {
		if at := strings.LastIndex(design, mark); at >= 0 {
			return strings.TrimSpace(design[:at]), design[at:]
		}
	}
	return design, ""
}

// undeclaredBranch 判断分支只写在文字里：平台不知道哪些单元命中，不能要求写全，也不能自动补写。
func undeclaredBranch(design string) bool {
	_, note := splitBranchDesign(design)
	return strings.HasPrefix(note, branchTextMark)
}

// branchNotices 是预览页对分支执行情况的说明。design 为不含分支说明的设计思路。
func (topic topicConfig) branchNotices(design string) []string {
	if topic.branch == nil {
		return nil
	}
	if len(topic.branch.skipped) > 0 {
		return []string{"按执行条件，本次入参没有执行「" + strings.Join(topic.branch.skipped, "」「") + "」。"}
	}
	if !topic.branch.declared && len(topic.Sections) > 1 && branchTextRule.MatchString(simplify(design)) {
		return []string{"设计思路要求只输出命中的分支，但各单元没有设置执行条件，仍会执行全部单元，分支只能由智能体按文字判断。请在「单元配置」中为各分支的单元设置执行条件。"}
	}
	return nil
}

// checkConditions 核对执行条件引用的参数是否存在于主题的检索参数中。须在检索参数解析之后调用。
func (topic topicConfig) checkConditions() error {
	for i, s := range topic.Sections {
		if s.When == nil {
			continue
		}
		path := fmt.Sprintf("/config/sections/%d/when", i)
		if reason := s.When.issue(); reason != "" {
			return badConfig(path, "「"+s.Title+"」"+reason)
		}
		known := slices.ContainsFunc(topic.SearchParameters, func(p topicSearchParameter) bool { return p.Name == s.When.Parameter })
		if topic.AutomaticSearch != nil {
			for _, p := range topic.AutomaticSearch.UnitParameters {
				known = known || p.Name == s.When.Parameter
			}
		}
		if !known {
			return badConfig(path+"/parameter", "「"+s.Title+"」的执行条件引用了主题中不存在的检索参数「"+s.When.Parameter+"」")
		}
	}
	return nil
}
