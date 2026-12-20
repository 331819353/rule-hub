package platform

import (
	"cmp"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

// 本文件核对「1—6月逐月走高」「7—10月连续回落」这类区间趋势。智能体容易只比较首尾两个月就下结论，其中的数字又都有出处，
// 数字溯源发现不了。平台用本次数据中的月度序列逐月比较，只在能够证明说法不成立时退回。

var (
	// trendClaim 匹配月份区间、连续性用语与方向。区间与方向须在同一分句内。
	trendClaim = regexp.MustCompile(`(?:^|[^\d\-—–])(\d{1,2})\s*月?\s*(?:[—–\-~～至到]{1,2})\s*(\d{1,2})\s*月[^，。；：、,;:\n（）()]{0,10}?(?:逐月|连续|持续|一路|逐步|稳步)[^，。；：、,;:\n（）()]{0,8}?(走高|上升|上行|增长|攀升|回升|提高|抬升|下降|下滑|回落|走低|走弱|下行|减少)`)
	trendDown  = regexp.MustCompile(`下|落|低|弱|减`)
	// trendSpan 匹配以半年、季度说明的区间。
	trendSpan  = regexp.MustCompile(`(上半年|下半年|[一二三四]季度)[^，。；：、,;:\n（）()]{0,10}?(?:逐月|连续|持续|一路|逐步|稳步)[^，。；：、,;:\n（）()]{0,8}?(走高|上升|上行|增长|攀升|回升|提高|抬升|下降|下滑|回落|走低|走弱|下行|减少)`)
	trendSpans = map[string][2]int{"上半年": {1, 6}, "下半年": {7, 12}, "一季度": {1, 3}, "二季度": {4, 6}, "三季度": {7, 9}, "四季度": {10, 12}}
	// trendMonth 匹配年月形式的期间取值。
	trendMonth = regexp.MustCompile(`^((?:19|20)\d{2})[-/.年]?(0[1-9]|1[0-2]|[1-9])月?$`)
	trendRate  = regexp.MustCompile(`增速|增幅|增长率|降幅|涨幅`)
	// trendMetric 是分句中可能指明的指标；数据中没有该指标时无从核对。
	trendMetric = regexp.MustCompile(`收入|销售额|毛利率|毛利|利润率|利润|成本|费用|订单|销量|客单价|增速|增幅|增长率|环比|同比|占比|达成率`)
)

// monthSeries 是一列按月取值的数字，键为「年×12+月」。
type monthSeries struct {
	label  string // 列名与字段，用于匹配说法中的指标
	name   string // 展示给作者的指标名称
	values map[int]*big.Rat
}

// monthlySeries 从数据中取出月度序列：某列全部是互不重复的年月，其余数值列各成一条序列。
// 同一个月有多行的明细不取，因为合计口径不明。
func monthlySeries(columns []engine.Column, rows []body) []monthSeries {
	if len(rows) < 3 {
		return nil
	}
	for _, c := range columns {
		months, seen := make([]int, len(rows)), map[int]bool{}
		for i, row := range rows {
			m := trendMonth.FindStringSubmatch(strings.TrimSpace(fmt.Sprint(row[c.Field])))
			if m == nil {
				break
			}
			year, _ := strconv.Atoi(m[1])
			month, _ := strconv.Atoi(m[2])
			months[i] = year*12 + month
			seen[months[i]] = true
		}
		if len(seen) != len(rows) {
			continue
		}
		var out []monthSeries
		for _, v := range columns {
			s := monthSeries{label: v.Label + v.Field, name: cmp.Or(v.Label, v.Field), values: map[int]*big.Rat{}}
			for i, row := range rows {
				if n, ok := parseMCPRat(row[v.Field]); ok && v.Field != c.Field {
					s.values[months[i]] = n
				}
			}
			if len(s.values) >= 3 {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// breaks 返回区间内第一个与方向不符的月份；区间不完整时 known 为假。
func (s monthSeries) breaks(year, from, to int, down bool) (month int, known bool) {
	for m := from; m <= to; m++ {
		if s.values[year*12+m] == nil {
			return 0, false
		}
	}
	for m := from + 1; m <= to; m++ {
		step := s.values[year*12+m].Cmp(s.values[year*12+m-1])
		if down && step >= 0 || !down && step <= 0 {
			return m, true
		}
	}
	return 0, true
}

// trendProblem 判断一处区间趋势是否与全部相关序列矛盾，返回说明；任一序列相符或无从核对时为空。
func trendProblem(series []monthSeries, clause string, from, to int, down bool) string {
	// 「连续同比增长」说的是每个月都高于去年同月，逐月数值的升降不能证明或证伪。
	if strings.Contains(clause, "同比") {
		return ""
	}
	// 「连续四个月环比增长」说的是数值逐月上升，不是环比增长率逐月升高；写明增速、增幅时才比较增长率。
	if !trendRate.MatchString(clause) {
		clause = strings.ReplaceAll(clause, "环比", "")
		series = slices.DeleteFunc(slices.Clone(series), func(s monthSeries) bool { return strings.Contains(s.label, "环比") })
	}
	for _, word := range trendMetric.FindAllString(clause, -1) {
		series = slices.DeleteFunc(slices.Clone(series), func(s monthSeries) bool { return !strings.Contains(s.label, word) })
	}
	problem := ""
	for _, s := range series {
		years := map[int]bool{}
		for at := range s.values {
			years[(at-1)/12] = true
		}
		for year := range years {
			at, known := s.breaks(year, from, to, down)
			if !known {
				continue
			}
			if at == 0 {
				return ""
			}
			direction := "低于或等于"
			if down {
				direction = "高于或等于"
			}
			problem = fmt.Sprintf("逐月比较不成立：%d 月%s %d 月", at, direction, at-1)
		}
	}
	return problem
}

// checkTrendClaims 核对结论中的区间趋势。句子提到具体对象时，说的是该对象的走势，月度合计不能证伪，不作判断。
func (h *ruleConfigMCPHandler) checkTrendClaims(report *topicConclusionReport, x *attributionIndex) []attributionFinding {
	var series []monthSeries
	for _, in := range h.job.inputs {
		if !in.Partial {
			series = append(series, monthlySeries(in.Columns, in.Rows)...)
		}
	}
	h.mu.Lock()
	processed := slices.Clone(h.processed)
	h.mu.Unlock()
	for _, p := range processed {
		if p.SupersededBy == "" && !p.Partial {
			series = append(series, monthlySeries(p.Columns, p.Rows)...)
		}
	}
	if len(series) == 0 {
		return nil
	}
	var out []attributionFinding
	for _, pt := range conclusionTexts(report) {
		path, text := pt[0], pt[1]
		claims := trendClaim.FindAllStringSubmatchIndex(text, -1)
		// 半年与季度写法补成同样的下标：区间由名称决定，方向是最后一个分组。
		for _, m := range trendSpan.FindAllStringSubmatchIndex(text, -1) {
			claims = append(claims, []int{m[0], m[1], m[2], m[3], m[2], m[3], m[4], m[5]})
		}
		for _, m := range claims {
			from, _ := strconv.Atoi(text[m[2]:m[3]])
			to, _ := strconv.Atoi(text[m[4]:m[5]])
			if span, ok := trendSpans[text[m[2]:m[3]]]; ok {
				from, to = span[0], span[1]
			}
			if from < 1 || to > 12 || from >= to {
				continue
			}
			start := strings.LastIndexAny(text[:m[2]], "。；;\n")
			sentence := text[start+1 : m[1]]
			if slices.ContainsFunc(x.mentions(sentence), func(e entityMention) bool { return !pinnedPeriod.MatchString(e.entity.name) }) {
				continue
			}
			clause := text[max(strings.LastIndexAny(text[:m[2]], "，。；：、,;:\n")+1, 0):m[1]]
			if problem := trendProblem(series, clause, from, to, trendDown.MatchString(text[m[6]:m[7]])); problem != "" {
				claim := strings.TrimSpace(text[m[2]:m[1]])
				out = append(out, attributionFinding{hard: true, numberFinding: numberFinding{Path: path, Text: claim, Context: claim, Source: problem}})
			}
		}
	}
	return out
}
