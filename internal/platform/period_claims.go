package platform

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// 本文件核对「本月」「今年」这类相对期间。数字溯源只看数值，结论把两个月的合计写成「本月销售额」时数字全对、期间却错了。
// 数据字段、取数条件、参数、规则与设计思路都没有给出期间时，这类用语没有依据，须删去。

// periodWord 是一类相对期间用语与能够支持它的文字。
type periodWord struct {
	claim, evidence *regexp.Regexp
}

var periodWords = []periodWord{
	{regexp.MustCompile(`本月|当月|上月|上个月|这个月`), regexp.MustCompile(`本月|当月|上月|当前月|分析月|月累计|月度|月份`)},
	{regexp.MustCompile(`本季|当季|上季|这个季度`), regexp.MustCompile(`季`)},
	{regexp.MustCompile(`本周|当周|上周|这一周`), regexp.MustCompile(`本周|当周|上周|周度|周次|每周`)},
	{regexp.MustCompile(`今年|本年|去年|上年`), regexp.MustCompile(`今年|本年|去年|上年|同期|年累计|年度|年份`)},
	{regexp.MustCompile(`今日|今天|昨日|昨天|当日`), regexp.MustCompile(`今日|今天|昨日|昨天|当日|当天|每日`)},
}

// explicitPeriod 匹配写明的年月，如 2026-11、11 月、十一月、2026Q3；已写明期间时，相对用语有所指。
var explicitPeriod = regexp.MustCompile(`(?i)(?:19|20)\d{2}\s*(?:[-/.年]|q[1-4]|(?:0[1-9]|1[0-2])(?:\D|$))|\d{1,2}\s*月|[一二三四五六七八九十]月`)

// periodProblem 核对一段文字中的相对期间，没有依据时返回需要改写的说明。
// stated 是作者写明的文字与本次参数。数据带有期间字段时可能指其中一期，没有数据时无从核对，均不作判断。
func periodProblem(text string, inputs []conclusionDatasetInput, stated []string) string {
	if len(inputs) == 0 || explicitPeriod.MatchString(text) {
		return ""
	}
	for _, word := range periodWords {
		if claim := word.claim.FindString(text); claim != "" && !periodStated(word, inputs, stated) {
			return fmt.Sprintf("「%s」没有依据：本次数据、取数条件与规则都没有说明期间。请删去这个期间用语，其余文字与数字保持不变，也不要换成其他期间。", claim)
		}
	}
	return ""
}

// periodStated 判断作者的文字、参数、取数条件或数据字段是否给出了期间。
func periodStated(word periodWord, inputs []conclusionDatasetInput, stated []string) bool {
	supports := func(text string) bool { return word.evidence.MatchString(text) || explicitPeriod.MatchString(text) }
	if slices.ContainsFunc(stated, supports) {
		return true
	}
	return slices.ContainsFunc(inputs, func(in conclusionDatasetInput) bool {
		if supports(in.scope) {
			return true
		}
		for _, c := range in.Columns {
			name := cmp.Or(strings.TrimSpace(c.Label), c.Field)
			if c.Type == "date" || c.Type == "datetime" || periodValue.MatchString(name) || periodValue.MatchString(c.Field) || word.evidence.MatchString(name) {
				return true
			}
		}
		return false
	})
}
