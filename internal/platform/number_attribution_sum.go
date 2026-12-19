package platform

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// 合计类占比的核对：「两个范围各占 26.67%，合计占 66.67%」可以直接由文字本身推翻；
// 「前两大范围合计承载 66.67%」须对照该维度的排名。两者都不经过「数量 + 占比」的写法，单独核对。

// attributionGroup 是一个维度在一个数据集中的全部对象，values[m][i] 为第 i 个对象在指标 m 上的值。
type attributionGroup struct {
	dim    string
	values [][]float64
	totals []float64
}

var (
	// eachShare 匹配「两个范围各承载 4 个任务、各占 」，取出个数。
	eachShare = regexp.MustCompile(`([两二三四五六七八九十]|\d+)\s*[个家大名类种项][^。；;%％]{0,24}各(?:占|占比)?\s*(?:约|为)?\s*$`)
	// sumLink 匹配两个占比之间的「，合计占 」。
	sumLink = regexp.MustCompile(`^\s*[%％]?\s*[）)]?\s*[，、,]?\s*(?:两者|二者|三者)?(?:合计|共计|共)(?:占比|占)\s*(?:约|为|达)?\s*$`)
	// namedBase 匹配数量之后、占比之前写明基数的文字：「 元、占华南全年收入 」。
	namedBase = regexp.MustCompile(`^\s*[\p{Han}]{0,6}\s*[，、,（(]?\s*(?:仅|只|约)?占\s*([^，。；、,;%％\d]{2,20}?)\s*(?:的|约|仅)?\s*$`)
	// topShare 匹配「前两大范围合计承载 」，取出个数与维度。
	topShare = regexp.MustCompile(`前\s*([两二三四五六七八九十]|\d+)\s*(?:大|名|个|家|位)?\s*(?:个|家)?(\p{Han}{1,8}?)(?:合计|共计|共)\p{Han}{0,6}\s*$`)
)

// smallCount 解析中文或阿拉伯数字写的个数。
func smallCount(text string) int {
	if n, err := strconv.Atoi(text); err == nil {
		return n
	}
	if text == "两" {
		return 2
	}
	if i := slices.Index([]rune("一二三四五六七八九十"), []rune(text)[0]); i >= 0 {
		return i + 1
	}
	return 0
}

// checkShareSums 核对一段文字中的合计占比。
func (x *attributionIndex) checkShareSums(runes []rune, numbers []displayedNumber, report func(n displayedNumber, start, end int, hard bool, message string)) {
	for i, n := range numbers {
		if !n.percent {
			continue
		}
		start, _ := clauseAround(runes, n.start)
		if i+1 < len(numbers) && numbers[i+1].percent {
			sum := numbers[i+1]
			if m := eachShare.FindStringSubmatch(string(runes[start:n.start])); m != nil && sumLink.MatchString(string(runes[n.end:sum.start])) {
				count := float64(smallCount(m[1]))
				// 每一项都按显示精度四舍五入过，误差按项数累计。
				slack := count*0.5*math.Pow10(-n.decimals) + 0.5*math.Pow10(-sum.decimals) + 1e-9
				if count > 1 && math.Abs(count*n.value-sum.value) > slack {
					report(sum, n.start, sum.end, true, fmt.Sprintf("%d 个各占 %s，合计应约为 %.2f%%", int(count), n.text, count*n.value))
				}
			}
		}
		if m := topShare.FindStringSubmatch(string(runes[start:n.start])); m != nil {
			if want := x.topShareProblem(smallCount(m[1]), m[2], n); want != "" {
				report(n, max(start, n.start-12), n.end, false, want)
			}
		}
	}
}

// topShareProblem 对照维度 noun 的前 count 名在各指标上的合计占比；对得上或没有该维度时返回空串。
// 排名依据与占比指标可能不同（按订单数取前三，说金额占比），因此逐一组合尝试，只提示核对而不判为错误。
func (x *attributionIndex) topShareProblem(count int, noun string, n displayedNumber) string {
	hint := ""
	for _, g := range x.groups {
		if !strings.Contains(g.dim, noun) && !strings.Contains(noun, g.dim) || count < 1 || count >= len(g.values[0]) {
			continue
		}
		for rank, by := range g.values {
			order := make([]int, len(by))
			for i := range order {
				order[i] = i
			}
			slices.SortStableFunc(order, func(a, b int) int {
				if by[a] > by[b] {
					return -1
				} else if by[a] < by[b] {
					return 1
				}
				return 0
			})
			for m, values := range g.values {
				if g.totals[m] <= 0 {
					continue
				}
				sum := 0.0
				for _, i := range order[:count] {
					sum += values[i]
				}
				share := sum / g.totals[m] * 100
				if displays(n, share) {
					return ""
				}
				if rank == 0 && m == 0 {
					hint = fmt.Sprintf("按记录数，前 %d 个「%s」合计为 %.2f%%；如果说的是其他指标或基数，请写明", count, g.dim, share)
				}
			}
		}
	}
	return hint
}

// checkNamedBase 核对写明了基数对象的占比。数量除以该对象的任何指标都不得出 P，而除以全体总计恰好得出 P 时，
// 说明基数写错了对象；两者都对不上时基数可能另有口径，不作判断。
func (x *attributionIndex) checkNamedBase(runes []rune, numbers []displayedNumber, mentions []entityMention, report func(n displayedNumber, start, end int, hard bool, message string)) {
	for i := 0; i+1 < len(numbers); i++ {
		count, share := numbers[i], numbers[i+1]
		if count.percent || !share.percent || share.value <= 0 || count.value <= 0 || !distinctive(count) ||
			!namedBase.MatchString(string(runes[count.end:share.start])) {
			continue
		}
		var base []*attributionEntity
		for _, m := range mentions {
			if m.start >= count.end && m.end <= share.start && !slices.Contains(base, m.entity) {
				base = append(base, m.entity)
			}
		}
		if len(base) != 1 {
			continue
		}
		value := count.value * count.scale
		gives := func(total float64) bool { return total > 0 && displays(share, value/total*100) }
		right, wrong := 0.0, 0.0
		matched := false
		for _, m := range base[0].measures {
			if gives(m.value) {
				matched = true
				break
			}
			// 以同一指标给出正确值：该对象的合计须不小于这个数量。
			if gives(m.total) && m.value >= value {
				right, wrong = value/m.value*100, m.total
			}
		}
		if !matched && wrong > 0 {
			report(share, count.start, share.end, true, fmt.Sprintf("这是占全部合计的比例，占「%s」的比例应为 %.2f%%", base[0].name, right))
		}
	}
}
