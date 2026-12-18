package platform

import (
	"regexp"
	"strings"

	"rulehub/internal/engine"
)

// 规则写明「以元为单位」时，结论中的任何金额都不应改用万元、亿元。智能体撰写标题与概括时习惯换算成大单位，
// 仅靠提示无法完全避免，因此在提交时核对，与数字核对一起退回修改。没有写明单位，或规则自己提到万元、亿元时不限制。

var (
	yuanRequired = regexp.MustCompile(`以\s*(?:人民币)?元\s*(?:为|作)?\s*(?:计量)?单位|单位\s*(?:统一)?\s*(?:为|是|用|：|:)\s*(?:人民币)?元(?:$|[^/／每])`)
	largeMoney   = regexp.MustCompile(`[万亿]\s*元`)
	// largeUnitNamed 覆盖「万元」与「以万为单位」两种写法。
	largeUnitNamed = regexp.MustCompile(`[万亿]\s*元|以\s*[万亿]\s*为\s*单位`)
)

// requiresYuan 判断规则与设计思路是否统一要求金额以元为单位。
func requiresYuan(texts ...string) bool {
	all := strings.Join(texts, "\n")
	return yuanRequired.MatchString(all) && !largeUnitNamed.MatchString(all)
}

// unitTexts 是分析单元中作者写明要求的文字：规则草稿与设计思路。
func (job *unitAnalysisJob) unitTexts() []string {
	texts := []string{job.design}
	for _, rules := range [][]engine.AgentRule{job.logic, job.style} {
		for _, rule := range rules {
			if rule.Enabled {
				texts = append(texts, rule.Instruction)
			}
		}
	}
	return texts
}

// moneyUnitFeedback 列出不符合单位要求的位置；没有要求或没有问题时返回空串。
func moneyUnitFeedback(report *topicConclusionReport, requirements []string) string {
	if !requiresYuan(requirements...) {
		return ""
	}
	var found []string
	check := func(text string) {
		plain := stripConclusionInlineHTML(text)
		if at := largeMoney.FindStringIndex(plain); at != nil && len(found) < 8 {
			before, after := []rune(plain[:at[0]]), []rune(plain[at[1]:])
			found = append(found, "「"+string(before[max(0, len(before)-12):])+plain[at[0]:at[1]]+string(after[:min(len(after), 6)])+"」")
		}
	}
	check(report.Title)
	for _, section := range report.Sections {
		check(section.Heading)
		for _, group := range append([][]string{section.Items, section.Columns}, section.Rows...) {
			for _, text := range group {
				check(text)
			}
		}
	}
	if len(found) == 0 {
		return ""
	}
	return "规则要求金额以元为单位，以下位置使用了万元或亿元：" + strings.Join(found, "、") +
		"。请改写为元并使用千分位，例如 36.14 万元写作工具返回的完整金额；没有出处的概数分档（如「低于 5 万元」）请删去，改用实际金额表述。其余内容保持不变，修正后重新提交完整结论。"
}
