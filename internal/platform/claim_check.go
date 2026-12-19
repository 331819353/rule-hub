package platform

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// 比较用语核对：结论常写「年内次低」「均高于华东」「三个区域超预算」，其中的数字都有出处，错的是判断，数字溯源发现不了。
// 平台先用固定规则找出这类用语（不调用模型），由 claim-check 技能把它们写成可计算的声明，再由平台在本次数据上算出真假。
// 智能体只负责对应到数据集、对象与指标，不判断对错。

const (
	claimRank    = "rank"    // 某对象按指标排第几：最高、次低、第三高、居首
	claimCount   = "count"   // 满足条件的有几个：三个超预算、唯一下滑、均未达标
	claimCompare = "compare" // 某对象的指标与其他对象或另一指标相比
	claimSkip    = "skip"    // 无法用本次数据核对，须写明原因

	claimMaxSteps = 8  // 声明中的准备步骤数
	claimFactRows = 12 // 计算依据中最多列出的行数
)

// claimPhrase 匹配需要核对的比较用语。「平均」「均价」不是比较；「连续回落」等区间趋势由 trend_claims.go 核对。
var claimPhrase = regexp.MustCompile(`最[高低大小多少快慢好差强弱佳优]|次[高低大小]|第[一二三四五六七八九十\d]+[高低大小多]|排名第[一二三四五六七八九十\d]+|居首|首位|垫底|末位|领先|领跑|唯一|仅有|全部(?:超|未|低|高|下|上|实|达)|均(?:高于|低于|超|未|实现|同比|环比|较|达|为正|为负|下滑|下降|增长|上升)|[一二两三四五六七八九十][个条类家](?:区域|产品线|渠道|大区|门店|品类|产品|省|城市|部门)?(?:[^，。；、\d]{0,6}在[^，。；]{1,8}以[上下]|(?:均|都|合计)?(?:超|未|达[标成到]|低于|高于|不足|下滑|下降|增长|上升|回落))|仅[^，。；、\d次有]{1,6}(?:超|未|达[标成到]|下滑|下降|增长|上升|回落|为正|为负)|仅次于|创[^，。；]{0,6}新[高低]|高于|低于|多于|少于|优于|不及`)

// claimCounting 匹配说明个数或全体的用语。
var claimCounting = regexp.MustCompile(`唯一|仅|只有|全(?:部|都|线|数|超|未|达)|均|都|各|皆|没有|无一|[一二两三四五六七八九十\d]+\s*[个条类家项]`)

// conclusionClaim 是一条可计算的声明。
type conclusionClaim struct {
	// Text 是所在文字的编号，Quote 是结论原文中的用语。
	Text  string `json:"text"`
	Quote string `json:"quote"`
	Kind  string `json:"kind"`
	// Dataset 与 Steps 给出核对所用的行：Steps 写法与 process_dataset 相同，用于筛选范围、派生单价或重新汇总。
	Dataset string           `json:"dataset,omitempty"`
	Steps   []mcpProcessStep `json:"steps,omitempty"`
	// Subject 定位对象所在的一行；Measure 是比较的字段。
	Subject map[string]any `json:"subject,omitempty"`
	Measure string         `json:"measure,omitempty"`
	// Order 与 Position 用于 rank：desc 为从高到低，第 1 即最高。
	Order    string `json:"order,omitempty"`
	Position int    `json:"position,omitempty"`
	// Conditions 与 Expected 用于 count；All 表示原文称全部对象都满足。
	Conditions []mcpDatasetFilter `json:"conditions,omitempty"`
	Match      string             `json:"match,omitempty"`
	Expected   *int               `json:"expected,omitempty"`
	All        bool               `json:"all,omitempty"`
	// Op、Against 与 AgainstMeasure 用于 compare：与其他对象的同一指标，或同一对象的另一指标相比。
	Op             string           `json:"op,omitempty"`
	Against        []map[string]any `json:"against,omitempty"`
	AgainstMeasure string           `json:"againstMeasure,omitempty"`
	// AgainstValue 是原文写明的数字（「低于全年 28.87%」），AgainstAverage 表示与全部对象的平均值相比。
	AgainstValue   any    `json:"againstValue,omitempty"`
	AgainstAverage bool   `json:"againstAverage,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

// key 标识一处用语，重新提交同一处时覆盖之前的声明。
func (c conclusionClaim) key() string { return c.Text + "|" + c.Quote }

// claimText 是一段含比较用语的结论文字。
type claimText struct {
	ID      string   `json:"id"`
	Section string   `json:"section,omitempty"`
	Text    string   `json:"text"`
	Phrases []string `json:"phrases"`
	path    string
}

// findClaimTexts 找出含比较用语的文字；only 不为空时只看这些路径（修正后复核）。表头不是判断，不核对。
func findClaimTexts(report *topicConclusionReport, only map[string]bool) []claimText {
	var out []claimText
	for _, pt := range conclusionTexts(report) {
		path, text := pt[0], pt[1]
		if only != nil && !only[path] || strings.Contains(path, "/columns/") {
			continue
		}
		var phrases []string
		for _, p := range claimPhrase.FindAllString(text, -1) {
			if !slices.Contains(phrases, p) {
				phrases = append(phrases, p)
			}
		}
		if len(phrases) == 0 {
			continue
		}
		t := claimText{ID: fmt.Sprintf("t%d", len(out)+1), Text: text, Phrases: phrases, path: path}
		var section int
		if _, err := fmt.Sscanf(path, "/sections/%d", &section); err == nil && section < len(report.Sections) {
			t.Section = stripConclusionInlineHTML(report.Sections[section].Heading)
		}
		out = append(out, t)
	}
	return out
}

// claimVerdict 是平台的计算结果，Fact 用业务语言写明依据，供确认对应关系与修正文字。
type claimVerdict struct {
	OK   bool   `json:"ok"`
	Fact string `json:"fact"`
}

// claimRows 取得声明所用的行。只允许内置步骤，结果不保存，也不进入数字台账。
func (h *ruleConfigMCPHandler) claimRows(c conclusionClaim, extra ...mcpProcessStep) (conclusionDatasetInput, error) {
	in, ok := h.resolveDataset(c.Dataset)
	if !ok {
		return in, fmt.Errorf("没有数据集 %q，可用：%s", c.Dataset, strings.Join(h.datasetChoices(), "、"))
	}
	if in.Partial {
		return in, fmt.Errorf("数据集 %s 只读取了部分数据，不能用于比较，请改用其他数据集或标为 skip", c.Dataset)
	}
	if len(c.Steps) > claimMaxSteps {
		return in, fmt.Errorf("steps 最多 %d 步", claimMaxSteps)
	}
	// 步骤中的条件会就地换成参数取值，先复制以免改动声明本身。
	raw, err := json.Marshal(slices.Concat(c.Steps, extra))
	if err != nil {
		return in, err
	}
	var steps []mcpProcessStep
	if err := json.Unmarshal(raw, &steps); err != nil {
		return in, err
	}
	if len(steps) == 0 {
		return in, nil
	}
	for _, step := range steps {
		if step.Op == "custom" || step.Op == "sql" {
			return in, fmt.Errorf("steps 只能使用内置步骤")
		}
	}
	if err := substituteParamSteps(steps, h.job.params); err != nil {
		return in, err
	}
	out, err := executeMCPProcessWith("", in, mcpProcessDatasetArgs{Dataset: c.Dataset, Steps: steps}, h.resolveDataset)
	if err != nil {
		return in, err
	}
	in.Columns, in.Rows = out.Columns, out.Rows
	return in, nil
}

// claimColumn 按字段名或业务标签找到列。
func claimColumn(in conclusionDatasetInput, name string) (engine.Column, error) {
	for _, c := range in.Columns {
		if c.Field == name || c.Label == name {
			return c, nil
		}
	}
	names := make([]string, len(in.Columns))
	for i, c := range in.Columns {
		names[i] = c.Field
	}
	return engine.Column{}, fmt.Errorf("没有字段 %q，可用：%s", name, strings.Join(names, "、"))
}

// claimSubject 定位对象所在的唯一一行。
func claimSubject(in conclusionDatasetInput, subject map[string]any) (int, error) {
	if len(subject) == 0 {
		return 0, fmt.Errorf("请用 subject 指明对象，例如 {\"区域\":\"华南\"}")
	}
	found := -1
	for i, row := range in.Rows {
		same := true
		for name, want := range subject {
			c, err := claimColumn(in, name)
			if err != nil {
				return 0, err
			}
			got, text := row[c.Field], strings.TrimSpace(fmt.Sprint(want))
			if strings.TrimSpace(fmt.Sprint(got)) != text {
				a, okA := parseMCPRat(got)
				b, okB := parseMCPRat(want)
				if !okA || !okB || a.Cmp(b) != 0 {
					same = false
					break
				}
			}
		}
		if same && found >= 0 {
			return 0, fmt.Errorf("subject %v 对应多行，请补充条件或先用 steps 汇总", subject)
		}
		if same {
			found = i
		}
	}
	if found < 0 {
		return 0, fmt.Errorf("没有 subject %v 对应的行", subject)
	}
	return found, nil
}

// claimLabel 用 subject 中的字段说明一行是谁。
func claimLabel(in conclusionDatasetInput, row body, fields []string) string {
	var parts []string
	for _, f := range fields {
		if c, err := claimColumn(in, f); err == nil {
			parts = append(parts, fmt.Sprint(row[c.Field]))
		}
	}
	if len(parts) == 0 {
		for _, c := range in.Columns {
			if _, number := parseMCPRat(row[c.Field]); !number && !isMCPNull(row[c.Field]) {
				parts = append(parts, fmt.Sprint(row[c.Field]))
			}
		}
	}
	return strings.Join(parts, "·")
}

// subjectFields 按名称排序列出定位字段，保证说明稳定。
func subjectFields(subject map[string]any) []string {
	out := make([]string, 0, len(subject))
	for f := range subject {
		out = append(out, f)
	}
	slices.Sort(out)
	return out
}

// basis 说明声明使用的数据集与条件，附在计算依据中，供修正时判断是否对应原文。
func (h *ruleConfigMCPHandler) basis(c conclusionClaim) string {
	in, _ := h.resolveDataset(c.Dataset)
	out := "数据「" + in.Name + "」"
	conditions := c.Conditions
	for _, step := range c.Steps {
		conditions = append(slices.Clone(step.Conditions), conditions...)
	}
	names := map[string]string{"eq": "=", "ne": "≠", "gt": ">", "gte": "≥", "lt": "<", "lte": "≤", "in": "属于", "not_in": "不属于"}
	var parts []string
	for _, f := range conditions {
		if f.Expr != "" {
			parts = append(parts, f.Expr)
		} else {
			parts = append(parts, strings.TrimSpace(fmt.Sprintf("%s %s %v", f.Field, cmp.Or(names[f.Op], f.Op), f.Value)))
		}
	}
	if len(parts) > 0 {
		out += "，条件：" + strings.Join(parts, "，")
	}
	return out + "。"
}

// evaluateClaim 在本次数据上计算一条声明。error 表示声明写得不可计算，须退回修改；真假由返回值给出。
func (h *ruleConfigMCPHandler) evaluateClaim(c conclusionClaim) (claimVerdict, error) {
	var v claimVerdict
	var err error
	switch c.Kind {
	case claimRank:
		v, err = h.evaluateRank(c)
	case claimCount:
		v, err = h.evaluateCount(c)
	case claimCompare:
		v, err = h.evaluateCompare(c)
	case claimSkip:
		if strings.TrimSpace(c.Reason) == "" {
			return claimVerdict{}, fmt.Errorf("kind=skip 时请在 reason 写明为什么无法用本次数据核对")
		}
		return claimVerdict{OK: true}, nil
	default:
		return claimVerdict{}, fmt.Errorf("kind 只能是 rank、count、compare 或 skip")
	}
	if err == nil {
		v.Fact = h.basis(c) + v.Fact
	}
	return v, err
}

// evaluateRank 核对名次。并列时同名次，因此并列最高也算最高。
func (h *ruleConfigMCPHandler) evaluateRank(c conclusionClaim) (claimVerdict, error) {
	if c.Position < 1 || c.Order != "asc" && c.Order != "desc" {
		return claimVerdict{}, fmt.Errorf("rank 须给出 order（desc 从高到低，asc 从低到高）与从 1 开始的 position")
	}
	in, err := h.claimRows(c)
	if err != nil {
		return claimVerdict{}, err
	}
	col, err := claimColumn(in, c.Measure)
	if err != nil {
		return claimVerdict{}, err
	}
	at, err := claimSubject(in, c.Subject)
	if err != nil {
		return claimVerdict{}, err
	}
	own, ok := parseMCPRat(in.Rows[at][col.Field])
	if !ok {
		return claimVerdict{}, fmt.Errorf("该对象的「%s」不是数值", c.Measure)
	}
	type entry struct {
		label string
		value *big.Rat
		text  string
	}
	var list []entry
	rank := 1
	fields := subjectFields(c.Subject)
	for _, row := range in.Rows {
		v, ok := parseMCPRat(row[col.Field])
		if !ok {
			continue
		}
		list = append(list, entry{claimLabel(in, row, fields), v, fmt.Sprint(row[col.Field])})
		if order := v.Cmp(own); c.Order == "desc" && order > 0 || c.Order == "asc" && order < 0 {
			rank++
		}
	}
	slices.SortStableFunc(list, func(a, b entry) int {
		if c.Order == "desc" {
			return b.value.Cmp(a.value)
		}
		return a.value.Cmp(b.value)
	})
	var shown []string
	for i, e := range list[:min(len(list), claimFactRows)] {
		shown = append(shown, fmt.Sprintf("%d. %s %s", i+1, e.label, e.text))
	}
	direction := map[string]string{"desc": "从高到低", "asc": "从低到高"}[c.Order]
	return claimVerdict{OK: rank == c.Position, Fact: fmt.Sprintf("「%s」%s，共 %d 个：%s；「%s」排第 %d", c.Measure, direction, len(list), strings.Join(shown, "，"), claimLabel(in, in.Rows[at], fields), rank)}, nil
}

// evaluateCount 核对满足条件的对象个数；给出 subject 时（如「华南是唯一未达标的区域」）该对象也须满足条件。
func (h *ruleConfigMCPHandler) evaluateCount(c conclusionClaim) (claimVerdict, error) {
	// 只有说明个数的用语才能计数。把「低于全年 28.87%」当作计数会误判正确的句子。
	if !claimCounting.MatchString(c.Quote) {
		return claimVerdict{}, fmt.Errorf("原文没有说有几个，不能用 count；与写明的数字比较请用 compare 加 againstValue，与平均值比较用 againstAverage")
	}
	if len(c.Conditions) == 0 || c.Expected == nil && !c.All {
		return claimVerdict{}, fmt.Errorf("count 须给出 conditions，以及 expected（个数）或 all=true（全部满足）")
	}
	all, err := h.claimRows(c)
	if err != nil {
		return claimVerdict{}, err
	}
	hit, err := h.claimRows(c, mcpProcessStep{Op: "filter", Match: c.Match, Conditions: c.Conditions})
	if err != nil {
		return claimVerdict{}, err
	}
	var names []string
	for _, row := range hit.Rows[:min(len(hit.Rows), claimFactRows)] {
		names = append(names, claimLabel(all, row, subjectFields(c.Subject)))
	}
	v := claimVerdict{Fact: fmt.Sprintf("共 %d 个对象，满足条件的有 %d 个：%s", len(all.Rows), len(hit.Rows), strings.Join(names, "、"))}
	if len(hit.Rows) == 0 {
		v.Fact = fmt.Sprintf("共 %d 个对象，没有满足条件的", len(all.Rows))
	}
	if !c.All && *c.Expected > len(all.Rows) {
		return claimVerdict{}, fmt.Errorf("范围内只有 %d 个对象，少于原文说的 %d 个，请检查 steps 的筛选与 subject", len(all.Rows), *c.Expected)
	}
	v.OK = c.All && len(hit.Rows) == len(all.Rows) && len(all.Rows) > 0 || !c.All && len(hit.Rows) == *c.Expected
	if len(c.Subject) > 0 {
		if _, err := claimSubject(all, c.Subject); err != nil {
			return claimVerdict{}, err
		}
		if _, err := claimSubject(hit, c.Subject); err != nil {
			v.OK = false
			v.Fact += fmt.Sprintf("；不包括 %v", c.Subject)
		}
	}
	return v, nil
}

// evaluateCompare 核对大小关系。须与列出的每个对象都成立。
func (h *ruleConfigMCPHandler) evaluateCompare(c conclusionClaim) (claimVerdict, error) {
	if c.Op != "gt" && c.Op != "lt" || len(c.Against) == 0 && c.AgainstMeasure == "" && c.AgainstValue == nil && !c.AgainstAverage {
		return claimVerdict{}, fmt.Errorf("compare 须给出 op（gt 高于、lt 低于）以及 against（其他对象）、againstMeasure（同一对象的另一字段）、againstValue（原文写明的数字）或 againstAverage 之一")
	}
	in, err := h.claimRows(c)
	if err != nil {
		return claimVerdict{}, err
	}
	fields := subjectFields(c.Subject)
	value := func(subject map[string]any, measure string) (*big.Rat, string, error) {
		col, err := claimColumn(in, measure)
		if err != nil {
			return nil, "", err
		}
		at, err := claimSubject(in, subject)
		if err != nil {
			return nil, "", err
		}
		v, ok := parseMCPRat(in.Rows[at][col.Field])
		if !ok {
			return nil, "", fmt.Errorf("%v 的「%s」不是数值", subject, measure)
		}
		return v, fmt.Sprintf("%s「%s」%v", claimLabel(in, in.Rows[at], fields), measure, in.Rows[at][col.Field]), nil
	}
	own, fact, err := value(c.Subject, c.Measure)
	if err != nil {
		return claimVerdict{}, err
	}
	out, facts := claimVerdict{OK: true}, []string{fact}
	if c.AgainstValue != nil {
		v, ok := parseMCPRat(strings.TrimRight(strings.ReplaceAll(fmt.Sprint(c.AgainstValue), ",", ""), "%元 "))
		if !ok {
			return claimVerdict{}, fmt.Errorf("againstValue 须是数字，与数据中该字段的单位一致")
		}
		facts = append(facts, fmt.Sprintf("原文写明的数字 %v", c.AgainstValue))
		if order := own.Cmp(v); c.Op == "gt" && order <= 0 || c.Op == "lt" && order >= 0 {
			out.OK = false
		}
	}
	if c.AgainstAverage {
		// 「整体毛利率」「全国达成率」是加权口径，用各对象的简单平均代替会误判。
		if !strings.Contains(c.Quote, "平均") && !strings.Contains(c.Quote, "均值") {
			return claimVerdict{}, fmt.Errorf("原文没有说平均，不能用 againstAverage；与整体或全国相比时，用 againstValue 填写结论或数据中的整体数值，或用 steps 汇总得出")
		}
		col, _ := claimColumn(in, c.Measure)
		total, n := new(big.Rat), int64(0)
		for _, row := range in.Rows {
			if v, ok := parseMCPRat(row[col.Field]); ok {
				total.Add(total, v)
				n++
			}
		}
		average := total.Quo(total, big.NewRat(max(n, 1), 1))
		facts = append(facts, fmt.Sprintf("%d 个对象平均 %s", n, average.FloatString(2)))
		if order := own.Cmp(average); c.Op == "gt" && order <= 0 || c.Op == "lt" && order >= 0 {
			out.OK = false
		}
	}
	others, measure := c.Against, c.Measure
	if c.AgainstMeasure != "" {
		measure = c.AgainstMeasure
		if len(others) == 0 {
			others = []map[string]any{c.Subject}
		}
	}
	for _, other := range others {
		v, text, err := value(other, measure)
		if err != nil {
			return claimVerdict{}, err
		}
		facts = append(facts, text)
		if order := own.Cmp(v); c.Op == "gt" && order <= 0 || c.Op == "lt" && order >= 0 {
			out.OK = false
		}
	}
	out.Fact = strings.Join(facts, "；")
	return out, nil
}
