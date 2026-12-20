package platform

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

// 本文件核对两类说得过满的判断：「缺口完全由某对象造成」与「某几个月为全年高位区间」。句中数字都有出处，
// 但同一份数据里还有其他对象也有缺口，或区间之外还有更高的月份。只在数据能证明不成立时要求改写。

var (
	// soleSource 匹配把全部变化归于某个对象的说法。「几乎全部」「基本」留有余地，由 softened 排除。
	soleSource   = regexp.MustCompile(`(?:完全|全部|全都|全然|单独|仅仅|仅|只)(?:是|都是)?(?:由|来自于?|源于|源自)([^，。；：、]{1,24})`)
	softened     = regexp.MustCompile(`(?:几乎|基本|大致|大体|近乎|接近|并非|不是|并不|未必)(?:上)?$`)
	lossContext  = regexp.MustCompile(`缺口|未达|未完成|短缺|下滑|下降|减少|回落|亏损|拖累|失分`)
	gainContext  = regexp.MustCompile(`增长|增加|增量|超额|超预算|超出|盈余|提升|回升`)
	budgetText   = regexp.MustCompile(`缺口|预算|目标|未达|未完成|达成|超额|失分`)
	budgetColumn = regexp.MustCompile(`差额|缺口|差异|较预算|较目标`)
	changeColumn = regexp.MustCompile(`同比|环比|增减|增量|变动|变化|增长|较去年|较上月|较上年`)

	// peakRange 匹配「5—6月为全年高位区间」。「走弱至低位」「高位回落」说的是过程，「相对高位」留有余地，都不匹配。
	peakRange = regexp.MustCompile(`(?:^|[^\d\-—–])(\d{1,2})\s*月?\s*[—–\-~～至到]{1,2}\s*(\d{1,2})\s*月(?:份)?(?:的)?(?:收入|销售额|利润|成本|费用|毛利率)?(?:均|都)?(?:为|是|处于|属于|处在|系)(?:全年|年内|本年|全期)?(?:的)?(?:收入|销售额|利润|成本|费用|毛利率)?(?:的)?(最?高位?|最?低位?|高峰|低谷)(?:区间|阶段|时段|期)`)
)

// signedColumns 返回能说明缺口或增减方向的数值列。谈预算缺口时看差额，谈升降时看同比、环比与增减额。
func signedColumns(line string, in conclusionDatasetInput) []engine.Column {
	pattern := changeColumn
	if budgetText.MatchString(line) {
		pattern = budgetColumn
	}
	return slices.DeleteFunc(slices.Clone(in.Columns), func(c engine.Column) bool {
		return !pattern.MatchString(c.Label+c.Field) || !measureColumn(in, c)
	})
}

// soleSourceProblem 核对「完全由某对象造成」：在句子限定的范围内，还有其他对象同方向变化时不成立。
// 同一说法可能对应多份数据，有任一份能够证实时不作判断。
func soleSourceProblem(line string, inputs []conclusionDatasetInput) string {
	for _, m := range soleSource.FindAllStringSubmatchIndex(line, -1) {
		before, source := line[:m[0]], line[m[2]:m[3]]
		loss := lossContext.MatchString(before)
		if softened.MatchString(before) || hedged(before) || loss == gainContext.MatchString(before) {
			continue
		}
		problem, supported := "", false
		for _, in := range inputs {
			if in.Partial || in.intermediate || in.total > len(in.Rows) {
				continue
			}
			for _, dim := range in.Columns {
				others, named, known := sameDirection(before, source, loss, in, dim)
				switch {
				case !known || !named:
				case len(others) == 0:
					supported = true
				case problem == "":
					problem = fmt.Sprintf("「%s」说得过满：同一范围内%s也是%s。请改为「主要由……」并写明占比，或同时列出这些对象。", line[m[0]:m[1]], strings.Join(others[:min(len(others), 4)], "、"), map[bool]string{true: "缺口或下降", false: "增加"}[loss])
				}
			}
		}
		if problem != "" && !supported {
			return problem
		}
	}
	return ""
}

// sameDirection 在一个维度上找出来源之外同方向变化的对象。named 表示来源本身在该维度中且方向相符；
// 限定范围后对象仍有多行，或只有来源自己时无从比较，known 为假。
func sameDirection(before, source string, loss bool, in conclusionDatasetInput, dim engine.Column) (others []string, named, known bool) {
	if dim.Type != "string" && dim.Type != "text" {
		return nil, false, false
	}
	// 句子提到的其他维度取值限定范围，例如「华南的缺口」只看华南的行。
	rows := in.Rows
	for _, c := range in.Columns {
		if c.Field == dim.Field || c.Type != "string" && c.Type != "text" {
			continue
		}
		scoped := slices.DeleteFunc(slices.Clone(rows), func(row body) bool {
			value, ok := row[c.Field].(string)
			return !ok || len([]rune(value)) < 2 || !strings.Contains(before+source, value)
		})
		if len(scoped) > 0 {
			rows = scoped
		}
	}
	seen := map[string]bool{}
	for _, row := range rows {
		name, _ := row[dim.Field].(string)
		if seen[name] {
			return nil, false, false
		}
		seen[name] = true
	}
	for _, c := range signedColumns(before, in) {
		others, named = nil, false
		for _, row := range rows {
			name, _ := row[dim.Field].(string)
			value, ok := parseMCPRat(row[c.Field])
			if !ok || name == "" || genericValue.MatchString(name) || value.Sign() == 0 || (value.Sign() < 0) != loss {
				continue
			}
			if strings.Contains(source, name) {
				named = true
			} else {
				others = append(others, name)
			}
		}
		if named {
			return others, true, len(rows) > 1
		}
	}
	return nil, false, false
}

// peakRangeProblem 核对「某几个月为全年高位（低位）区间」：区间外不能有比区间内更高（低）的月份。
func peakRangeProblem(line string, inputs []conclusionDatasetInput) string {
	for _, m := range peakRange.FindAllStringSubmatchIndex(line, -1) {
		from, _ := strconv.Atoi(line[m[2]:m[3]])
		to, _ := strconv.Atoi(line[m[4]:m[5]])
		high := !strings.Contains(line[m[6]:m[7]], "低")
		if from < 1 || to > 12 || from >= to || hedged(line[:m[0]]) || namesObject(line[:m[1]], inputs) {
			continue
		}
		problem, supported := "", false
		for _, s := range shapeSeries(line[:m[2]], line[m[2]:m[1]], inputs) {
			years := map[int]bool{}
			for month := range s.values {
				years[(month-1)/12] = true
			}
			for _, year := range slices.Sorted(maps.Keys(years)) {
				outside, inside, known := s.beyondRange(year, from, to, high)
				switch {
				case !known:
				case outside == 0:
					supported = true
				case problem == "":
					problem = fmt.Sprintf("「%s」不成立：区间外 %d 月的%s%s区间内 %d 月。请调整月份范围，或只写最高、最低月份。", strings.TrimLeft(line[m[2]:m[1]], " "), outside, s.name, map[bool]string{true: "高于", false: "低于"}[high], inside)
				}
			}
		}
		if problem != "" && !supported {
			return problem
		}
	}
	return ""
}

// beyondRange 找出一年中超出区间水平的月份：区间外最高（低）的月份与区间内最低（高）的月份比较。
// 区间内缺月，或区间外没有数据时 known 为假；没有超出时 outside 为 0。
func (s monthSeries) beyondRange(year, from, to int, high bool) (outside, inside int, known bool) {
	extreme := func(a, b int, largest bool) int {
		if b == 0 || (s.values[year*12+a].Cmp(s.values[year*12+b]) > 0) == largest {
			return a
		}
		return b
	}
	for month := 1; month <= 12; month++ {
		within := month >= from && month <= to
		if s.values[year*12+month] == nil {
			if within {
				return 0, 0, false
			}
			continue
		}
		if within {
			inside = extreme(month, inside, !high)
		} else {
			outside = extreme(month, outside, high)
		}
	}
	if outside == 0 {
		return 0, 0, false
	}
	if order := s.values[year*12+outside].Cmp(s.values[year*12+inside]); order == 0 || (order > 0) != high {
		return 0, inside, true
	}
	return outside, inside, true
}
