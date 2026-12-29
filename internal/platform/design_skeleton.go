package platform

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
)

// 有些设计思路直接给出固定的输出骨架，例如「仅此骨架，逐行渲染」下逐行列出带占位符的文案。
// 板块核对（design_gate.go）只确认写出的板块有依据，少写几行不会被发现；这类设计又常要求「未命中不输出任何文字」，
// 于是未命中、缺少数据与漏写在结论中看起来完全一样。这里逐行核对骨架：
//
//	写出            → 通过
//	说明没有命中    → 平台按给出的条件查询，确实没有命中的行才通过
//	说明缺少数据    → 通过，并在预览中提示作者（平台无法核实）
//	没写也没有说明  → 退回补写；次数用完后照常交付，并在预览中提示作者
//
// 没有写出的行只记录在 MissingLines，不写进结论正文，也不随对外接口返回。

// skeletonMaxRejects 是因缺行而退回的最多次数，之后照常交付并提示作者。
const skeletonMaxRejects = 2

const (
	lineNoMatch     = "no_match"    // 数据齐全，本次没有对象命中
	lineNoData      = "no_data"     // 缺少写出这一行所需的数据
	lineUnexplained = "unexplained" // 没有写出，也没有可采信的说明
)

var (
	// skeletonHeading 匹配声明固定骨架的小标题。只写「输出格式」「文案模板」的不算：其中的各行常是互斥的分支。
	skeletonHeading = regexp.MustCompile(`骨架|(?:输出|结论|展示)(?:结构|格式|模板).*(?:逐行|固定|仅此|全部)`)
	// skeletonSlot 匹配文案中的占位符，例如 {产业}。
	skeletonSlot = regexp.MustCompile(`\{[^{}\n]*\}`)
	// skeletonNumber 是行首的列表序号。
	skeletonNumber = regexp.MustCompile(`^(?:\d+\s*[.、)）]|[-*•])\s*`)
	// skeletonNote 是行尾的括注，说明规则编号与取舍条件，不属于文案。
	skeletonNote = regexp.MustCompile(`\s*（[^（）]*）\s*$`)
	// skeletonLabel 匹配「—国内：」这类行首前缀。
	skeletonLabel = regexp.MustCompile(`^([\p{Han}A-Za-z]{1,12})\s*[：:]`)
	// skeletonWord 是占位符以外的固定文字。
	skeletonWord = regexp.MustCompile(`[\p{Han}A-Za-z]{2,}`)
	// lineExcuse 匹配没有数值、只交代为什么写不出的文字，例如「缺少成本字段，无法计算」「本次没有命中」。
	lineExcuse = regexp.MustCompile(`缺少|暂缺|暂无|无法|未命中|没有命中|未提供|未出现|不涉及|没有[^，。；]{0,12}(?:数据|字段|对象)`)
	// excuseAllowed 表示作者自己要求在正文注明缺少的内容。
	excuseAllowed = regexp.MustCompile(`暂缺|暂无|(?:注明|说明|标注)[^。；;\n]{0,8}(?:缺|无数据|没有数据)`)
	// conclusionBreak 是一条正文内部的换行。
	conclusionBreak = regexp.MustCompile(`(?i)<br\s*/?>|\r?\n`)
)

// skeletonLine 是骨架中的一行。
type skeletonLine struct {
	// Line 是在骨架中的序号，从 1 开始；Text 是作者写的文案（不含列表序号与行尾括注）。
	Line int    `json:"line"`
	Text string `json:"text"`
	// Note 是行尾括注，如「（O2，只列负增长产业）」，说明取舍条件，不属于输出文字。
	Note string `json:"note,omitempty"`
	// label 是行首前缀，words 是其余固定文字，用来认出结论中的对应行。
	label string
	words []string
}

// missingLine 是结论没有写出的一行及其原因，仅供预览提示。
type missingLine struct {
	Line   int    `json:"line"`
	Text   string `json:"text"`
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
}

// omittedLine 是智能体对没有写出的一行的说明。
type omittedLine struct {
	Line    int                `json:"line"`
	Reason  string             `json:"reason"`
	Dataset string             `json:"dataset"`
	Filters []mcpDatasetFilter `json:"filters"`
	Missing string             `json:"missing"`
}

// skeletonText 去除行内样式与行首符号，并统一为简体，便于比较。
func skeletonText(text string) string {
	return strings.TrimLeft(simplify(stripConclusionInlineHTML(text)), " \t　—–-•*·◆◇⯁♦●■▪▶►")
}

// designSkeleton 读取设计思路中的固定输出骨架；没有声明，或带占位符的行不足两行时返回 nil。
// 只读取第一个声明骨架的小节，后面的模板与示例通常是重复说明。
func designSkeleton(design string) []skeletonLine {
	var out []skeletonLine
	inside := false
	for _, raw := range strings.Split(design, "\n") {
		text := strings.TrimSpace(raw)
		if m := mdHeadingLinePattern.FindStringSubmatch(text); m != nil {
			if inside && len(out) > 0 {
				break
			}
			inside = skeletonHeading.MatchString(simplify(m[2]))
			continue
		}
		if !inside || !skeletonSlot.MatchString(text) {
			continue
		}
		text = skeletonNumber.ReplaceAllString(text, "")
		line := skeletonLine{Line: len(out) + 1, Note: strings.TrimSpace(skeletonNote.FindString(text)), Text: skeletonNote.ReplaceAllString(text, "")}
		// 占位符换成不会与文字相连的符号，两侧的固定文字因此保持分开。
		fixed := skeletonSlot.ReplaceAllString(skeletonText(line.Text), "|")
		if m := skeletonLabel.FindStringSubmatch(fixed); m != nil {
			line.label, fixed = m[1], fixed[len(m[0]):]
		}
		line.words = skeletonWord.FindAllString(fixed, -1)
		if line.label != "" || len(line.words) > 0 {
			out = append(out, line)
		}
	}
	if len(out) < 2 {
		return nil
	}
	return out
}

// score 判断结论中的一行是否对应骨架的这一行：0 为不对应，越大越吻合。
// 有前缀的行以前缀为准；没有前缀的须含首个固定用语，且固定用语过半相同（尾注等按条件出现的文字可以没有）。
func (l skeletonLine) score(text string) int {
	hits := 0
	for _, word := range l.words {
		if strings.Contains(text, word) {
			hits++
		}
	}
	if l.label != "" {
		if m := skeletonLabel.FindStringSubmatch(text); m == nil || m[1] != l.label {
			return 0
		}
		return 1 + hits
	}
	if !strings.Contains(text, l.words[0]) || hits*2 < len(l.words) {
		return 0
	}
	return 1 + hits
}

// conclusionLines 按顺序列出结论正文的各行。板块标题写成前缀（如「—国内」）时与第一条合为一行。
func conclusionLines(sections []topicConclusionBlock) []string {
	var out []string
	add := func(text string) {
		for _, part := range conclusionBreak.Split(text, -1) {
			if part = skeletonText(part); part != "" {
				out = append(out, part)
			}
		}
	}
	for _, section := range sections {
		items := slices.Clone(section.Items)
		for _, row := range section.Rows {
			items = append(items, strings.Join(row, " "))
		}
		if heading := strings.TrimRight(skeletonText(section.Heading), "：: "); heading != "" {
			if len(items) > 0 {
				items[0] = heading + "：" + skeletonText(items[0])
			} else {
				items = []string{heading}
			}
		}
		for _, item := range items {
			add(item)
		}
	}
	return out
}

// missingSkeletonLines 找出结论没有写到的骨架行。两边都按先后顺序对应，因此收入与利润下同名的「国内」行不会混淆；
// 对应的行数优先，其次取文字更吻合的一种。
func missingSkeletonLines(skeleton []skeletonLine, sections []topicConclusionBlock) []skeletonLine {
	lines := conclusionLines(sections)
	// 对应一行的分值须大于全部用语命中之和。
	weight := 1
	for _, l := range skeleton {
		weight += 1 + len(l.words)
	}
	best := make([][]int, len(skeleton)+1)
	for i := range best {
		best[i] = make([]int, len(lines)+1)
	}
	pair := func(i, j int) int {
		if s := skeleton[i].score(lines[j]); s > 0 {
			return weight + s
		}
		return 0
	}
	for i := len(skeleton) - 1; i >= 0; i-- {
		for j := len(lines) - 1; j >= 0; j-- {
			best[i][j] = max(best[i+1][j], best[i][j+1])
			if s := pair(i, j); s > 0 {
				best[i][j] = max(best[i][j], s+best[i+1][j+1])
			}
		}
	}
	var out []skeletonLine
	i, j := 0, 0
	for i < len(skeleton) {
		switch {
		case j < len(lines) && pair(i, j) > 0 && best[i][j] == pair(i, j)+best[i+1][j+1]:
			i, j = i+1, j+1
		case j < len(lines) && best[i][j] == best[i][j+1]:
			j++
		default:
			out = append(out, skeleton[i])
			i++
		}
	}
	return out
}

// excused 判断一行是否只交代原因而没有给出任何数值。行尾括注中的编号（如「（O4）」）不算数值。
func excused(line string) bool {
	line = skeletonNote.ReplaceAllString(line, "")
	return !strings.ContainsAny(line, "0123456789") && lineExcuse.MatchString(line)
}

// skeletonInstruction 是随上下文交给智能体的骨架要求；没有骨架时为空。
func skeletonInstruction(skeleton []skeletonLine) string {
	if len(skeleton) == 0 {
		return ""
	}
	return fmt.Sprintf("作者给出了固定的 %d 行输出骨架，见 outputSkeleton：每一行都是必须交付的内容，其中的明细行也是作者要求的，不属于「另外增加的明细」。"+
		"按顺序逐行写出，每行单独一条 item，保留 text 的行首前缀与固定文字，占位符换成真实数值；note 是取舍条件，只用来判断写哪些对象，不要写进正文；可以全部放在同一个板块，heading 留空。"+
		"行内某一部分没有命中时只省去那一部分，其余照写。"+
		"整行没有对象命中或缺少数据时，正文不写这一行，也不写「缺少数据」「无法计算」「没有命中」之类的说明（设计思路明确要求注明的除外），改在 omittedLines 中说明原因；这一条优先于其他关于在正文说明数据缺口的要求。没有写出又没有说明的行会被退回。", len(skeleton))
}

// omittedLinesSchema 是提交工具中 omittedLines 的定义。
func omittedLinesSchema() body {
	return body{
		"type":        "array",
		"description": "仅在上下文给出 outputSkeleton 且有整行没有写出时填写，逐行说明原因。只供核对与提示作者，不会写进结论",
		"items": body{
			"type": "object",
			"properties": body{
				"line":    body{"type": "integer", "minimum": 1, "description": "outputSkeleton 中的 line"},
				"reason":  body{"type": "string", "enum": []string{lineNoMatch, lineNoData}, "description": "no_match：数据齐全但没有对象命中，须给出 dataset 与 filters；no_data：没有写出这一行所需的数据，须给出 missing"},
				"dataset": body{"type": "string", "description": "no_match 时必填：判断所依据的数据集或加工结果标识，如 d1、p1"},
				"filters": body{"type": "array", "items": mcpConditionSchema(), "description": "no_match 时必填：命中这一行的条件，写法同 query_dataset。平台会照此查询，仍有命中的行时退回"},
				"missing": body{"type": "string", "description": "no_data 时必填：缺少哪些数据、字段或规则结果，写给配置单元的作者看"},
			},
			"required": []string{"line", "reason"},
		},
	}
}

// explain 核对对一行的说明。problem 非空时说明不成立；否则 detail 是给作者看的依据。
func (h *ruleConfigMCPHandler) explain(o omittedLine) (detail, problem string) {
	switch o.Reason {
	case lineNoData:
		if detail = strings.TrimSpace(o.Missing); detail == "" {
			return "", "请在 missing 写明缺少哪些数据"
		}
		return clipBytes(detail, 600), ""
	case lineNoMatch:
		ds, ok := h.resolveDataset(o.Dataset)
		if !ok {
			return "", fmt.Sprintf("dataset「%s」不存在，可用：%s", o.Dataset, strings.Join(h.datasetChoices(), "、"))
		}
		if len(o.Filters) == 0 {
			return "", "请在 filters 写明命中这一行的条件"
		}
		filters := slices.Clone(o.Filters)
		if err := substituteParamConditions(filters, h.job.params); err != nil {
			return "", "filters 无法执行：" + err.Error()
		}
		limit := 1
		res, err := executeMCPDatasetQuery(ds, mcpQueryDatasetArgs{Dataset: ds.ID, Filters: filters, Limit: &limit, ctx: h.job.ctx})
		if err != nil {
			return "", "filters 无法执行：" + err.Error()
		}
		if matched, _ := res["matchedRows"].(int); matched > 0 {
			return "", fmt.Sprintf("按给出的条件，%s 中仍有 %d 行命中，请写出这一行", ds.ID, matched)
		}
		name := ds.Name
		if name == "" {
			name = ds.ID
		}
		if len(ds.Rows) == 0 {
			return fmt.Sprintf("「%s」本次没有任何数据行", name), ""
		}
		return fmt.Sprintf("按「%s」在「%s」的 %d 行数据中查询，没有命中的行", conditionText(ds, filters), name, len(ds.Rows)), ""
	}
	return "", "reason 只能是 no_match 或 no_data"
}

// conditionText 把条件写成作者能看懂的文字，字段尽量使用业务名称。
func conditionText(ds conclusionDatasetInput, filters []mcpDatasetFilter) string {
	ops := map[string]string{"eq": "=", "ne": "≠", "gt": ">", "gte": "≥", "lt": "<", "lte": "≤", "in": "属于", "not_in": "不属于", "contains": "包含",
		"not_contains": "不包含", "starts_with": "开头为", "ends_with": "结尾为", "is_null": "为空", "is_not_null": "不为空"}
	var out []string
	for _, f := range filters {
		if f.Expr != "" {
			out = append(out, f.Expr)
			continue
		}
		field := f.Field
		for _, c := range ds.Columns {
			if c.Field == f.Field && c.Label != "" {
				field = c.Label
			}
		}
		text := field + " " + ops[f.Op]
		if f.Op != "is_null" && f.Op != "is_not_null" {
			value, _ := json.Marshal(f.Value)
			text += " " + strings.Trim(string(value), `"`)
		}
		out = append(out, text)
	}
	return clipBytes(strings.Join(out, "，且 "), 300)
}

// checkSkeleton 核对固定骨架是否逐行写出。返回非空 feedback 时应退回；否则没有写出的行及原因已记入 report.MissingLines。
func (h *ruleConfigMCPHandler) checkSkeleton(report *topicConclusionReport, omitted []omittedLine, final bool) (feedback string) {
	skeleton := designSkeleton(h.job.design)
	if len(skeleton) == 0 {
		return ""
	}
	var problems []string
	var missing []missingLine
	// 只交代原因的行不算写出，且须移出正文；作者要求在正文注明缺口时照常保留。
	if !excuseAllowed.MatchString(simplify(h.job.design)) {
		for _, text := range conclusionLines(report.Sections) {
			if excused(text) && slices.ContainsFunc(skeleton, func(l skeletonLine) bool { return l.score(text) > 0 }) {
				problems = append(problems, "正文中的「"+clipBytes(text, 120)+"」只交代了原因，请从正文删去，改在 omittedLines 中说明")
			}
		}
	}
	// 括注只说明取舍条件，抄进正文会让读者看到规则编号。
	for _, text := range conclusionLines(report.Sections) {
		if slices.ContainsFunc(skeleton, func(l skeletonLine) bool { return l.Note != "" && strings.HasSuffix(text, simplify(l.Note)) }) {
			problems = append(problems, "正文中的「"+clipBytes(skeletonNote.FindString(text), 120)+"」是设计思路的括注，不是输出文字，请删去")
		}
	}
	for _, line := range missingSkeletonLines(skeleton, report.Sections) {
		entry := missingLine{Line: line.Line, Text: line.Text + line.Note, Reason: lineUnexplained}
		problem := "没有写出，也没有在 omittedLines 说明原因"
		// 同一行有多条说明时以最后一条为准。
		for _, o := range slices.Backward(omitted) {
			if o.Line != line.Line {
				continue
			}
			var detail string
			if detail, problem = h.explain(o); problem == "" {
				entry.Reason, entry.Detail = o.Reason, detail
			}
			break
		}
		missing = append(missing, entry)
		if problem != "" {
			problems = append(problems, fmt.Sprintf("第 %d 行「%s」：%s", line.Line, line.Text, problem))
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(problems) > 0 && !final && h.skeletonRejections < skeletonMaxRejects {
		h.skeletonRejections++
		return "结论没有写全作者固定的输出骨架，暂不交付：\n- " + strings.Join(problems, "\n- ") +
			"\n请先查询数据：有对象命中就按骨架补写这一行，并保持原有顺序；确实没有命中填 reason=no_match、dataset 与 filters，缺少数据填 reason=no_data 与 missing。原因只写在 omittedLines，不要写进正文。"
	}
	if len(problems) > 0 {
		slog.Warn("conclusion delivered without some lines of the design skeleton", "title", h.job.title, "problems", strings.Join(problems, "；"))
	}
	report.MissingLines = missing
	return ""
}
