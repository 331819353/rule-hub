package platform

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// 本文件检查加工步骤有没有把「本次数据算出来的答案」写死。链路发布后会用新的数据和参数重放：规则写的是
// 「达成率低于 90% 的区域」，步骤却筛选「区域 = 华南」，换个月份就只会拆解华南，真正未达标的区域反而漏掉。
// 判断依据是筛选值有没有出处：规则、指标需求或设计思路写明的取值可以直接使用，其余的须由步骤算出或取自统一参数。

// invariantPinned 是筛选值被写死的核验编号。
const invariantPinned = "FILTER_VALUE_PINNED"

var (
	// pinnedPeriod 匹配年、年月或日期形式的取值，首个分组为年份。
	pinnedPeriod = regexp.MustCompile(`^((?:19|20)\d{2})(?:年?|[-/.年]?(?:0?[1-9]|1[0-2])月?(?:[-/.]?(?:0?[1-9]|[12]\d|3[01])日?)?)$`)
	// pinnedExpr 匹配表达式条件中字段与文本的相等比较：{区域} == "华南"。
	pinnedExpr = regexp.MustCompile(`\{([^{}]+)\}\s*(?:==|!=)\s*["']([^"']+)["']`)
)

// pinnedValue 是一处没有出处的筛选值。
type pinnedValue struct {
	Rule, Field, Value string
	Period             bool
}

// filterLiterals 列出一个条件中直接写出的取值，按字段返回；引用统一参数或上下文的不算。
func filterLiterals(c mcpDatasetFilter) []pinnedValue {
	var out []pinnedValue
	add := func(field string, value any) {
		text := strings.TrimSpace(fmt.Sprint(value))
		if value != nil && text != "" && !strings.Contains(text, "{") {
			out = append(out, pinnedValue{Field: field, Value: text, Period: pinnedPeriod.MatchString(text)})
		}
	}
	for _, m := range pinnedExpr.FindAllStringSubmatch(c.Expr, -1) {
		add(m[1], m[2])
	}
	switch c.Op {
	case "eq", "ne", "in", "not_in", "starts_with":
		if list, ok := c.Value.([]any); ok {
			for _, v := range list {
				add(c.Field, v)
			}
		} else {
			add(c.Field, c.Value)
		}
	}
	return out
}

// groupingFields 汇总各次加工用作分组的字段。只有这些字段的取值才是「对象」；状态码之类的取值常由业务说法换算而来，
// 规则里不会原样出现，不作判断。
func groupingFields(calls []mcpProcessDatasetArgs) map[string]bool {
	out := map[string]bool{}
	for _, call := range calls {
		for _, step := range call.Steps {
			for _, f := range slices.Concat(step.GroupBy, step.PartitionBy) {
				out[f] = true
			}
		}
	}
	return out
}

// pinnedValues 找出落实规则的加工步骤中没有出处的筛选值。text 是规则、指标需求与设计思路的全部文字。
// 期间只要求写明年份；没有标注规则编号的结果集不作要求，因为它不代表规则结果。
func pinnedValues(call mcpProcessDatasetArgs, groups map[string]bool, text string) []pinnedValue {
	var out []pinnedValue
	for _, step := range call.Steps {
		if step.Op != "filter" || step.RuleRef == "" {
			continue
		}
		for _, c := range step.Conditions {
			for _, v := range filterLiterals(c) {
				want := v.Value
				if v.Period {
					want = pinnedPeriod.FindStringSubmatch(v.Value)[1]
				} else if !groups[v.Field] {
					continue
				}
				v.Rule = step.RuleRef
				if !strings.Contains(text, want) && !slices.Contains(out, v) {
					out = append(out, v)
				}
			}
		}
	}
	return out
}

// message 说明写死的取值及改法；有取值相同的统一参数时直接给出引用写法。
func (v pinnedValue) message(id string, params []unitParameter) string {
	head := fmt.Sprintf("%s 把「%s」写死为「%s」，但规则和设计思路没有写明这个取值；数据或参数变化后，这一步会得到错误结果。", id, v.Field, v.Value)
	for _, p := range params {
		if p.Value != nil && fmt.Sprint(p.Value) == v.Value {
			return head + fmt.Sprintf("该值与统一参数「%s」相同，请改为引用 {param:%s}。", p.Name, p.Code)
		}
	}
	if v.Period {
		return head + "需要最新一期时，先用 window 的 dense_rank 按期间倒序得到名次，再筛选名次等于 1；需要与上期或同期比较时用 compare_period。"
	}
	return head + "请由步骤算出符合规则条件的对象：先在汇总结果集上按规则条件 filter，再把明细用 join（how=inner）按该字段关联到它。"
}

// ruleText 汇总本次分析可作为取值出处的文字：标题、设计思路、规则草稿、润色后的规则与指标需求。
func (h *ruleConfigMCPHandler) ruleText() string {
	parts := []string{h.job.title, h.job.design}
	for _, r := range slices.Concat(h.job.logic, h.job.style) {
		parts = append(parts, r.Name, r.Instruction)
	}
	opt := h.ruleOptimization()
	for _, c := range slices.Concat(opt.LogicCards, opt.StyleCards) {
		parts = append(parts, c.Title, c.Instruction)
	}
	for _, m := range opt.Metrics {
		parts = append(parts, m.Name, m.Instruction)
	}
	return strings.Join(parts, "\n")
}

// pinnedIssues 检查在用的加工结果集；only 不为空时只返回该结果集的问题，分组字段仍取自全部结果集。
func (h *ruleConfigMCPHandler) pinnedIssues(only string) []verificationIssue {
	h.mu.Lock()
	processed := slices.Clone(h.processed)
	h.mu.Unlock()
	var ids []string
	var calls []mcpProcessDatasetArgs
	for _, p := range processed {
		var call mcpProcessDatasetArgs
		// 使用提交时的参数：执行时统一参数已换成实际取值，无法分辨是否写死。
		if p.SupersededBy == "" && json.Unmarshal(p.Call, &call) == nil {
			ids, calls = append(ids, p.ID), append(calls, call)
		}
	}
	groups, text := groupingFields(calls), h.ruleText()
	var out []verificationIssue
	for i, call := range calls {
		if only != "" && ids[i] != only {
			continue
		}
		for _, v := range pinnedValues(call, groups, text) {
			out = append(out, verificationIssue{Code: invariantPinned, RuleRef: v.Rule, Dataset: ids[i], Message: v.message(ids[i], h.job.params)})
		}
	}
	return out
}
