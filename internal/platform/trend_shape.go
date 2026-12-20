package platform

import (
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

// 本文件核对「先升后降再回升」这类整段走势的概括。逐月趋势由 trend_claims.go 核对；概括句中没有数字，首月先降这类
// 反例容易被忽略。平台把说法拆成方向序列，与月度数据逐段比较，只在能够证明不成立时要求改写，并给出实际走势。

const (
	upWords   = `上升|回升|攀升|抬升|走高|上行|上涨|增长|反弹|升|涨|增|扬`
	downWords = `下降|下滑|回落|走低|走弱|下行|下跌|回调|减少|降|跌|落|减|抑`
	thenWords = `[，、]?(?:随后|而后|之后|后|再|又)`
	// shapeTolerance 是一段走势中允许的反向波动，占整段振幅的比例。小幅波动不影响「先升后降」的概括。
	shapeTolerance = 0.1
)

var (
	shapeClaim = regexp.MustCompile(`先[^先后再，。；：、]{0,4}?(` + upWords + `|` + downWords + `)[^先，。；：、]{0,4}?` + thenWords +
		`[^，。；：、]{0,4}?(` + upWords + `|` + downWords + `)(?:[^，。；：、]{0,3}?` + thenWords + `[^，。；：、]{0,4}?(` + upWords + `|` + downWords + `))?`)
	shapeDown  = regexp.MustCompile(`^(?:` + downWords + `)$`)
	shapeRange = regexp.MustCompile(`(?:^|[^\d\-—–])(\d{1,2})\s*月?\s*[—–\-~～至到]{1,2}\s*(\d{1,2})\s*月`)
	shapeStart = regexp.MustCompile(`(?:^|[^\d\-—–])(\d{1,2})\s*月(?:起|以来|开始|之后|以后|后)`)
	shapeLast  = regexp.MustCompile(`近([二两三四五六七八九十]|\d{1,2})个月`)
	shapeMonth = regexp.MustCompile(`\d{1,2}\s*月|(?:19|20)\d{2}[-/.]\d{1,2}`)
	// shapeOther 是月度数据不能核对的粒度。
	shapeOther = regexp.MustCompile(`季度内|逐季|各季度|按季|逐周|按周|周度|逐日|每日|日均|年度间|逐年|历年`)
	// shapeDerived 标记由其他期间推得的列，说法没有点名时不用它们核对。
	shapeDerived = regexp.MustCompile(`环比|同比|上月|上期|去年|上年|同期|累计|差额|占比`)
	// genericValue 是表示极值、合计的通用取值，不是具体对象。
	genericValue  = regexp.MustCompile(`^(?:最高|最低|最大|最小|合计|总计|小计|全国|整体|全部|上升|下降|持平|增长)$`)
	chineseMonths = map[string]int{"二": 2, "两": 2, "三": 3, "四": 4, "五": 5, "六": 6, "七": 7, "八": 8, "九": 9, "十": 10}
)

// shapeWindow 是走势说法所指的月份范围，to 为 0 表示到最后一个月，last 大于 0 表示最近若干个月。
type shapeWindow struct{ from, to, last int }

// shapeWindowOf 从说法之前的文字判断范围。提到了单个月份却看不出范围时返回假，不作核对。
func shapeWindowOf(before string) (shapeWindow, bool) {
	if m := shapeRange.FindAllStringSubmatch(before, -1); m != nil {
		from, _ := strconv.Atoi(m[len(m)-1][1])
		to, _ := strconv.Atoi(m[len(m)-1][2])
		return shapeWindow{from: from, to: to}, from >= 1 && to <= 12 && from < to
	}
	if m := shapeLast.FindStringSubmatch(before); m != nil {
		n := chineseMonths[m[1]]
		if n == 0 {
			n, _ = strconv.Atoi(m[1])
		}
		return shapeWindow{last: n}, n > 2
	}
	for name, span := range trendSpans {
		if strings.Contains(before, name) {
			return shapeWindow{from: span[0], to: span[1]}, true
		}
	}
	if m := shapeStart.FindStringSubmatch(before); m != nil {
		from, _ := strconv.Atoi(m[1])
		return shapeWindow{from: from}, from >= 1 && from <= 12
	}
	return shapeWindow{}, !shapeMonth.MatchString(before)
}

// points 取出一个范围内连续的月份与取值；缺月或不足三个月时为空。跨年数据按年各取一段，没有限定范围时另取全程。
func (s monthSeries) points(w shapeWindow) [][]int {
	months := slices.Sorted(maps.Keys(s.values))
	byYear := map[int][]int{}
	for _, m := range months {
		month := (m-1)%12 + 1
		if month >= w.from && (w.to == 0 || month <= w.to) {
			byYear[(m-1)/12] = append(byYear[(m-1)/12], m)
		}
	}
	spans := slices.Collect(maps.Values(byYear))
	if w.last > 0 {
		spans = [][]int{months[max(0, len(months)-w.last):]}
	} else if w.from == 0 && len(byYear) > 1 {
		spans = append(spans, months)
	}
	return slices.DeleteFunc(spans, func(span []int) bool {
		return len(span) < 3 || span[len(span)-1]-span[0] != len(span)-1
	})
}

// followsShape 判断数列能否分成与说法方向一致的若干段，每段内的反向波动不超过 tolerance。
func followsShape(values []float64, down []bool, tolerance float64) bool {
	if len(down) == 0 {
		return len(values) == 1
	}
	sign := 1.0
	if down[0] {
		sign = -1
	}
	peak := values[0] * sign
	for end := 1; end < len(values); end++ {
		at := values[end] * sign
		if peak-at > tolerance {
			return false
		}
		peak = max(peak, at)
		if at > values[0]*sign && followsShape(values[end:], down[1:], tolerance) {
			return true
		}
	}
	return false
}

// describeShape 用转折月份写出实际走势，小于 tolerance 的波动并入所在的一段。
func describeShape(months []int, values []float64, tolerance float64) string {
	turns, direction, extreme := []int{0}, 0, 0
	low, high := 0, 0
	for i := range values {
		switch {
		case direction == 0:
			if values[i] < values[low] {
				low = i
			}
			if values[i] > values[high] {
				high = i
			}
			if values[i]-values[low] > tolerance {
				direction, extreme = 1, i
				if low > 0 {
					turns = append(turns, low)
				}
			} else if values[high]-values[i] > tolerance {
				direction, extreme = -1, i
				if high > 0 {
					turns = append(turns, high)
				}
			}
		case float64(direction)*(values[i]-values[extreme]) >= 0:
			extreme = i
		case float64(direction)*(values[extreme]-values[i]) > tolerance:
			turns = append(turns, extreme)
			direction, extreme = -direction, i
		}
	}
	if last := len(values) - 1; turns[len(turns)-1] != last {
		turns = append(turns, last)
	}
	var parts []string
	for i := 1; i < len(turns); i++ {
		word := "上升"
		if values[turns[i]] < values[turns[i-1]] {
			word = "下降"
		} else if values[turns[i]] == values[turns[i-1]] {
			word = "持平"
		}
		parts = append(parts, fmt.Sprintf("%d 月到 %d 月%s", (months[turns[i-1]]-1)%12+1, (months[turns[i]]-1)%12+1, word))
	}
	return strings.Join(parts, "，")
}

// namesObject 判断句子是否提到数据中的具体对象。说的是某个对象的走势时，月度合计不能证伪。
func namesObject(text string, inputs []conclusionDatasetInput) bool {
	for _, in := range inputs {
		for _, c := range in.Columns {
			if c.Type != "string" && c.Type != "text" {
				continue
			}
			for _, row := range in.Rows {
				name, ok := row[c.Field].(string)
				if name = strings.TrimSpace(name); ok && len([]rune(name)) > 1 && !genericValue.MatchString(name) && !trendMonth.MatchString(name) && !pinnedPeriod.MatchString(name) && strings.Contains(text, name) {
					return true
				}
			}
		}
	}
	return false
}

// shapeSeries 取出说法可能指的月度序列。先看分句点名的指标，没有时看前文；任何指标都没有点名时全部保留。
func shapeSeries(before, clause string, inputs []conclusionDatasetInput) []monthSeries {
	words := trendMetric.FindAllString(clause, -1)
	if len(words) == 0 {
		words = slices.DeleteFunc(trendMetric.FindAllString(before, -1), func(w string) bool { return shapeDerived.MatchString(w) })
	}
	var out []monthSeries
	for _, in := range inputs {
		if in.Partial || in.intermediate || in.total > len(in.Rows) {
			continue
		}
		for _, s := range monthlySeries(in.Columns, in.Rows) {
			if shapeDerived.MatchString(s.label) && !shapeDerived.MatchString(clause) ||
				len(words) > 0 && !slices.ContainsFunc(words, func(w string) bool { return strings.Contains(s.label, w) }) {
				continue
			}
			out = append(out, s)
		}
	}
	return out
}

// shapeProblem 核对一句话中的走势概括，返回需要改写的说明；有任一相关序列相符，或无从核对时为空。
func shapeProblem(line string, inputs []conclusionDatasetInput) string {
	if shapeOther.MatchString(line) {
		return ""
	}
	for _, m := range shapeClaim.FindAllStringSubmatchIndex(line, -1) {
		before := line[:m[0]]
		clause := line[strings.LastIndexAny(before, "，：、,:")+1 : m[1]]
		if hedged(before) || namesObject(line[:m[1]], inputs) || strings.Contains(clause, "比") && !trendRate.MatchString(clause) {
			continue
		}
		window, known := shapeWindowOf(before)
		if !known {
			continue
		}
		var down []bool
		for g := 2; g < len(m); g += 2 {
			if m[g] >= 0 {
				down = append(down, shapeDown.MatchString(line[m[g]:m[g+1]]))
			}
		}
		problem, matched := "", false
		for _, s := range shapeSeries(before, clause, inputs) {
			for _, months := range s.points(window) {
				values := make([]float64, len(months))
				for i, month := range months {
					values[i], _ = s.values[month].Float64()
				}
				tolerance := (slices.Max(values) - slices.Min(values)) * shapeTolerance
				if math.IsInf(tolerance, 0) || len(values) <= len(down) {
					continue
				}
				if followsShape(values, down, tolerance) {
					matched = true
				} else if problem == "" {
					problem = fmt.Sprintf("「%s」与逐月数据不符。%s的实际走势是：%s。请按实际走势改写，或只写最高、最低月份与最近变化。", line[m[0]:m[1]], s.name, describeShape(months, values, tolerance))
				}
			}
		}
		if problem != "" && !matched {
			return problem
		}
	}
	return ""
}

// externalFactor 是经营数据通常不记录的外部因素或行为。只收录明确的名称，避免把普通指标当成原因。
const externalFactor = `冲量|促销|大促|节假日|春节|双十一|双11|618|旺季|淡季|季节性?|天气|气候|政策|补贴|市场环境|宏观环境|经济环境|竞争|竞品|价格战|提价|降价|调价|需求|供给|供应|库存|缺货|断货|备货|铺货|新品|推广|营销|广告|投放|口碑|消费意愿|消费能力|服务质量|执行力|交付节奏|管理不善`

const noBreak = `[^，。；：、（）()]`

var (
	// causeBefore 匹配「依赖……」「得益于……」「而非……」后面的因素，causeAfter 匹配因素后面的「导致」「拉动」。
	causeBefore = regexp.MustCompile(`(?:依赖|依靠|依托|(?:主要|全|仅|只|多)靠|源于|源自|来自|得益于|受益于|归因于|归功于|归结为|缘于|由于|因为|取决于|而非|并非|原因(?:在于|是|为)|主因(?:在于|是|为))` + noBreak + `{0,12}?(` + externalFactor + `)`)
	causeUnder  = regexp.MustCompile(`受` + noBreak + `{0,12}?(` + externalFactor + `)` + noBreak + `{0,8}?(?:影响|拖累|制约|冲击|拉动|带动|推动|驱动)`)
	causeAfter  = regexp.MustCompile(`(` + externalFactor + `)` + noBreak + `{0,10}?(?:导致|造成|引发|引起|拉动|带动|推动|驱动|拖累|所致|使得|致使)`)
	// hedgeWords 表示建议、假设或待核查，不是事实判断。「供应」「相应」等词含「应」，判断前先去掉。
	hedgeWords = regexp.MustCompile(`建议|核查|排查|复盘|评估|关注|是否|能否|如果|若|避免|防止|防范|警惕|以免|应|须|需要|无法|不能|不足以|尚|待|可能|或许|推测|疑似|预计|后续|下一(?:步|阶段)|可(?:优先|重点|考虑|通过|围绕|以)`)
	hedgeNoise = strings.NewReplacer("供应", "", "相应", "", "对应", "", "效应", "", "反应", "", "响应", "", "若干", "")
)

// hedged 判断一段文字是否已表明后面的内容是建议、假设或待核查事项。
func hedged(text string) bool { return hedgeWords.MatchString(hedgeNoise.Replace(text)) }

// evidencedFactor 判断因素是否出现在数据的字段、取值，或规则与设计写明的文字中。
func evidencedFactor(factor string, inputs []conclusionDatasetInput, stated []string) bool {
	if slices.ContainsFunc(stated, func(text string) bool { return strings.Contains(text, factor) }) {
		return true
	}
	return slices.ContainsFunc(inputs, func(in conclusionDatasetInput) bool {
		return slices.ContainsFunc(in.Columns, func(c engine.Column) bool {
			return strings.Contains(c.Label, factor) || strings.Contains(c.Field, factor) || slices.ContainsFunc(in.Rows, func(row body) bool {
				value, ok := row[c.Field].(string)
				return ok && strings.Contains(value, factor)
			})
		})
	})
}

// externalCauseProblem 核对把经营变化归于外部因素的说法。月份、区域等数据只能说明变化发生在哪里，
// 没有对应数据或规则依据时不能写成事实。
func externalCauseProblem(line string, inputs []conclusionDatasetInput, stated []string) string {
	if speculativeCause.MatchString(line) {
		return ""
	}
	for _, pattern := range []*regexp.Regexp{causeBefore, causeUnder, causeAfter} {
		for _, m := range pattern.FindAllStringSubmatchIndex(line, -1) {
			factor := line[m[2]:m[3]]
			if !hedged(line[:m[1]]) && !evidencedFactor(factor, inputs, stated) {
				return fmt.Sprintf("「%s」没有数据依据：本次数据与规则都没有「%s」的信息。请只写数据直接支持的变化及发生的期间、对象，或明确写成待核查的可能因素。", line[m[0]:m[1]], factor)
			}
		}
	}
	return ""
}
