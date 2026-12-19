package platform

import (
	"regexp"
	"strings"

	"rulehub/internal/engine"
)

// 规则写明「以元为单位」时，结论中的任何金额都不应改用万元、亿元。智能体撰写标题与概括时习惯换算成大单位，
// 仅靠提示无法完全避免，因此在提交时核对，与数字核对一起退回修改。没有写明单位，或规则要求以万元、亿元展示时不限制。

var (
	yuanRequired = regexp.MustCompile(`以\s*(?:人民币)?元\s*(?:为|作)?\s*(?:计量)?单位|单位\s*(?:统一)?\s*(?:为|是|用|：|:)\s*(?:人民币)?元(?:$|[^/／每])`)
	// convertedToYuan 匹配把来源金额换算为元的说明。
	convertedToYuan = regexp.MustCompile(`(?:换算|折算|转换)(?:成|为|到)\s*(?:人民币)?元`)
	largeMoney      = regexp.MustCompile(`[万亿]\s*元`)
	// largeUnitShown 匹配要求以万元、亿元展示的写法。只说明来源单位（「预算单位是万元，换算成元」）不算。
	largeUnitShown = regexp.MustCompile(`以\s*[万亿]\s*元?\s*(?:为|作)?\s*(?:计量)?单位|(?:换算|折算|转换)(?:成|为|到)\s*[万亿]\s*元|[万亿]\s*元\s*(?:来)?(?:展示|显示|表示|列示)|(?:展示|显示|列示)(?:成|为)\s*[万亿]\s*元`)
)

// requiresYuan 判断规则与设计思路是否统一要求金额以元为单位。
func requiresYuan(texts ...string) bool {
	all := strings.Join(texts, "\n")
	if !yuanRequired.MatchString(all) {
		return false
	}
	// 同一句中已说明换算为元的，万元只是来源数据的单位，不是展示要求。
	for _, sentence := range strings.FieldsFunc(all, func(r rune) bool { return strings.ContainsRune("。；;\n", r) }) {
		if largeUnitShown.MatchString(sentence) && !convertedToYuan.MatchString(sentence) {
			return false
		}
	}
	return true
}

// yuanNotice 随上下文告知智能体金额单位的要求，减少提交后的退回。
const yuanNotice = "规则要求金额以元为单位：标题、正文与表格都写完整的元金额并使用千分位，不得改用万元或亿元。"

// unitTexts 是分析单元中作者写明要求的文字：规则草稿与设计思路；发行版撰写时为已发布的规则。
func (job *unitAnalysisJob) unitTexts() []string {
	texts := append([]string{job.design}, job.requirements...)
	for _, rules := range [][]engine.AgentRule{job.logic, job.style} {
		for _, rule := range rules {
			if rule.Enabled {
				texts = append(texts, rule.Instruction)
			}
		}
	}
	return texts
}

// moneyUnitFindings 逐段列出不符合单位要求的位置，每段文字只列第一处。
func moneyUnitFindings(report *topicConclusionReport, requirements []string) []numberFinding {
	if !requiresYuan(requirements...) {
		return nil
	}
	var out []numberFinding
	for _, pt := range conclusionTexts(report) {
		if at := largeMoney.FindStringIndex(pt[1]); at != nil {
			before, after := []rune(pt[1][:at[0]]), []rune(pt[1][at[1]:])
			unit := pt[1][at[0]:at[1]]
			out = append(out, numberFinding{Path: pt[0], Text: unit, Context: string(before[max(0, len(before)-12):]) + unit + string(after[:min(len(after), 6)])})
		}
	}
	return out
}

// moneyUnitFeedback 列出不符合单位要求的位置；没有要求或没有问题时返回空串。
func moneyUnitFeedback(report *topicConclusionReport, requirements []string) string {
	var found []string
	for _, f := range moneyUnitFindings(report, requirements) {
		if len(found) < 8 {
			found = append(found, "「"+f.Context+"」")
		}
	}
	if len(found) == 0 {
		return ""
	}
	return "规则要求金额以元为单位，以下位置使用了万元或亿元：" + strings.Join(found, "、") +
		"。请改写为元并使用千分位，例如 36.14 万元写作工具返回的完整金额；没有出处的概数分档（如「低于 5 万元」）请删去，改用实际金额表述。其余内容保持不变，修正后重新提交完整结论。"
}
