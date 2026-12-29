package platform

import (
	"cmp"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"rulehub/internal/engine"
)

// limitedOutputProblem 对规则指定的截取检查输出范围。原始数据和中间表可用于计算，但被截去的
// 对象不能在正文或表格中重新列出。其他正式输出仍需要的同名对象、未标规则的辅助查询均不限制。
func (h *ruleConfigMCPHandler) limitedOutputProblem(report *topicConclusionReport) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	summaries := make([]processedDatasetSummary, len(h.processed))
	for i, p := range h.processed {
		summaries[i] = p.summary(0)
	}
	skip := intermediateIDs(summaries)
	var selected, upstream []conclusionDatasetInput
	var limited []conclusionDatasetInput
	upstream = append(upstream, h.job.inputs...)
	for i, p := range h.processed {
		if p.SupersededBy != "" {
			continue
		}
		if skip[p.ID] {
			upstream = append(upstream, p.asInput())
			continue
		}
		selected = append(selected, p.asInput())
		if summaries[i].implementsRule(func(op string) bool { return op == "limit" }) && !p.Partial {
			limited = append(limited, p.asInput())
		}
	}
	if len(limited) == 0 {
		return ""
	}
	// 拼接一次正文并按维度值去重，避免按原始行数反复遍历同一篇结论。
	var text strings.Builder
	exact := map[string]bool{}
	for _, part := range conclusionTexts(report) {
		if !strings.Contains(part[0], "/columns/") {
			text.WriteString(part[1])
			text.WriteByte('\n')
			exact[part[1]] = true
		}
	}
	// 只对最终结果保留的文字维度做集合差。同一维度的正式结果取并集，避免一份榜单误伤另一份。
	for _, in := range limited {
		for _, col := range in.Columns {
			if col.Type != "string" || identifier(col) || codeColumn.MatchString(col.Field) || timeColumn.MatchString(col.Field) {
				continue
			}
			kept := map[string]bool{}
			for _, out := range selected {
				for _, r := range out.Rows {
					if v, ok := r[col.Field].(string); ok {
						kept[v] = true
					}
				}
			}
			if len(kept) == 0 {
				continue
			}
			seen := map[string]bool{}
			for _, source := range upstream {
				if source.Dataset != in.Dataset {
					continue
				}
				for _, row := range source.Rows {
					name, ok := row[col.Field].(string)
					if !ok || kept[name] || seen[name] || strings.TrimSpace(name) == "" {
						continue
					}
					seen[name] = true
					if exact[name] || utf8.RuneCountInString(name) >= 2 && strings.Contains(text.String(), name) && !insideSelectedName(name, kept) {
						return fmt.Sprintf("「%s」不在规则截取后的「%s」范围内。请保留算子链路，表格、标题和正文只列最终结果中的对象，不要抄回截取前的明细。", name, col.Field)
					}
				}
			}
		}
	}
	return ""
}

// insideSelectedName 防止较短的地区或商品名命中已选对象名中的一部分。
func insideSelectedName(name string, kept map[string]bool) bool {
	for allowed := range kept {
		if strings.Contains(allowed, name) {
			return true
		}
	}
	return false
}

// 只检查绝对判断、笼统相等和排序相同的句子。建议、假设与证据不足的说明不作绝对结论处理。
var exhaustedPotential = regexp.MustCompile(`(?:已无|没有|并无|不再有|毫无|不存在|再无|不具备|缺乏)(?:任何|明显|进一步|更多|较大)?(?:提升|增长|扩张|上升|拓展|扩大|改善|发展|增加|上行|扩容|提高|成长)(?:的)?(?:空间|潜力|余地|可能性)|(?:提升|增长|扩张|发展|上升)(?:空间|潜力|余地)(?:已经|已|基本)?(?:耗尽|见顶|用尽|为零|枯竭)`)
var qualifiedStatement = regexp.MustCompile(`无法(?:判断|确定|推断|认定|证明)|不能(?:判断|确定|推断|认定|证明)|不足以|尚无证据|是否|假设|若是|不代表|并不意味着`)
var sameRanking = regexp.MustCompile(`(?:排序|排名|次序|位次|顺序)[^。！？；]{0,48}(?:完全|基本|大致)?(?:一致|相同|吻合)`)

// reversedRanking 匹配两个指标「顺序完全相反」的说法，与 sameRanking 一样须逐对核对。
var reversedRanking = regexp.MustCompile(`(?:排序|排名|次序|位次|顺序)[^。！？；]{0,48}(?:完全|正好|恰好|刚好|恰恰|截然)相反|由[高大多]到[低小少][^。！？；]{0,100}(?:完全|正好|恰好|刚好|恰恰|截然)相反`)

// causalAssertion 匹配把某个因素认定为原因的表述。单期或横向数据只能说明差异，不能证明原因；
// 「收入的主要来源是华东」这类构成描述不在此列。假设、预警与否定由 conditionalCause 排除。
var causalAssertion = regexp.MustCompile(`(?:主要|根本|直接|核心|首要|关键)(?:的)?(?:原因|成因|诱因)|主因|根源(?:在于|是|为)|(?:直接|从而|进而|最终)?(?:导致|造成)了?|(?:侵蚀|拖累|挤压|压缩)[^，。；]{0,10}(?:的)?(?:主要|核心|首要)?来源`)

// growthAssertion 匹配对指标跨期变化来源或快慢的判断。「扩大」「提升」等建议用语不在此列。
var growthAssertion = regexp.MustCompile(`(?:收入|销量|销售额|利润|毛利|费用|成本|规模|订单量?|单价)(?:的)?(?:增长|增速|增量|上涨|回落|攀升|下滑|下跌)(?:更多|主要|大多|多)?[^，。；]{0,8}(?:由|来自|依靠|依赖|源于|拉动|驱动|带动|放缓|加快|加速|明显|显著|较快|较慢)`)
var conditionalCause = regexp.MustCompile(`一旦|若|如果|假如|倘若|将(?:会|直接)?(?:导致|造成|拖累)|会(?:导致|造成)|容易|避免|防止|以免|需|应|建议|核查|排查|无法|不能|不足以|尚未|缺少|原因(?:待|尚|不明|未知)|的原因[，。；]?$`)

var rankName = regexp.MustCompile(`排序|排名|次序|位次|顺序`)
var contraryRanking = regexp.MustCompile(`(?:不|未|非|无法|并不|不完全|并非完全)(?:一致|相同|吻合)`)

// 集合比较没有明确列出每个对象，不能用其中一个数值相同的对象替整个集合背书。
var collectiveEquality = regexp.MustCompile(`(?:与|和|跟|同|较)(?:其他|其它|其余|另外?[两二三四五六七八九十0-9]+|所有|各个)[^，。；、]{0,12}(?:持平|相同|相等)`)
var clauseBreak = regexp.MustCompile(`[。！？；\n]`)

// 支持「比甲低 12%」以及「较甲少 3 件（少 12%）」两种明确比较。百分点和占比是不同口径。
var relativeChange = regexp.MustCompile(`(?:比|较)\s*([^，。；、（）()]{1,32}?)\s*([高低多少])(?:出|了)?\s*(?:([\d,]+(?:\.\d+)?\s*[万亿千]?)\s*[^\d%％，。；、（）()]{0,4}[（(，,]\s*(?:[高低多少]|降幅|增幅|差幅)?\s*)?(\d+(?:\.\d+)?)\s*[%％]`)

// 写出「比某对象的 1,200 元低」时，金额是另一项待核对的证据，不是对象名称。
// 只剥离有明确分界和单位的数值，避免误截门店编号或日期。匹配后仍须回到原表核算。
var statedReference = regexp.MustCompile(`^(.+?)(?:的|\s+)\s*([0-9][0-9,]*(?:\.[0-9]+)?\s*[万亿千]?)\s*(?:元|件|笔|个|人次|人|户|单|家|台|次|吨)$`)

// 前一指标相等不能确定后一指标的分母。省略参考对象时仅要求写明，不猜测基准或自动换算。
var implicitComparison = regexp.MustCompile(`(?:与|和|跟)[^，。；、]{1,24}(?:相同|相等|持平)[，,\s]*(?:但(?:是)?|却|然而|而)[^，。；、比较]{1,20}?[高低多少](?:出|了)?\s*(?:约)?\s*\d+(?:\.\d+)?\s*[%％]`)
var vagueTenths = regexp.MustCompile(`(?:[高低多少](?:出|了)?(?:约|近|将近|接近|大约)?|(?:仅为|相当于|只有)[^，。；、]{1,20}的(?:约|近|大约))[一二两三四五六七八九十]成(?:[一二三四五六七八九])?(?:[，。；、）\s]|$)`)

// 只处理把未观测的经营因素直接认定或排除为原因的表述，调查建议和明确假设不算事实判断。
// 到店类词只用于判断有没有直接采集客流，不能把成交笔数、客流转化率或来客消费额当作进店计数。
// 明示人数和人次的地方保留去重口径的差异。此处不修改用于核算指标的分组键或单位。
const footfallTerm = `(?:(?:客流|来客)(?:人数|人次|数|量)?|(?:到店|进店|入店)(?:人数|人次|客流量?|客数))`

var footfallCount = regexp.MustCompile(`^(?:门店|实际|总)?` + footfallTerm + `(?:合计|总计)?(?:[（(](?:人次|人)[）)])?$`)

var causalFactor = regexp.MustCompile(`(?:归因于|源于|并非|而非|不是|不在于?|取决于|来自|主要是|由于|说明|表明|反映出?)\s*(?:其|当前|当地|门店|区域|该地区|该区域)?((?:客流|来客|进店|到店|入店)?转化率|` + footfallTerm + `|访客|访问量|客户数量|复购率|折扣力度|促销力度|库存不足|商品结构|品类结构|渠道结构|客户结构)`)
var speculativeCause = regexp.MustCompile(`可能|推测|有待|尚待|建议核查|需(?:要)?验证|假如|未必|不能排除|无法排除|不能归因|无法归因|并非一定|尚不能`)

// 同一期不同对象之间的差额不能证明跨期突变发生或未发生。
// 只拦截明确断言。数据已有跨期指标或不同期间取值时保留已有趋势核对逻辑。
var suddenChange = regexp.MustCompile(`(?:已|曾|出现|发生|经历|并未|没有|未见|不存在|未发生|未出现|尚无)[^，。；]{0,16}(?:暴跌|骤降|骤减|暴涨|骤增|急剧下降|急剧上升|大幅下滑|大幅增长)`)

// 稳定性也要有跨期依据。限定经营指标和判断用语，避免将技术术语或“稳定性”标题当作事实。
var stableChange = regexp.MustCompile(`(?:格局|走势|趋势|排名|结构|份额|占比|规模|金额|单价|价格|订单量|销量|销售额|产量|成本|收入|利润|客流量?)(?:一直|持续|仍然|保持|维持)?(?:基本|总体|较为|相对)?(?:平稳|稳定)(?:[，,。:：、）\s]|$)`)
var stabilityQualifier = regexp.MustCompile(`(?:若|如果|假使|建议|预期|目标|力求|应当|确保|有望|争取|需要|跟踪|核实|验证|判断|保持|维持|能否|能保持)[^，。；：]{0,20}$`)

var periodValue = regexp.MustCompile(`(?i)年份|月份|年月|季度|日期|时段|期间|周期|时间|(?:^|_)(?:date|year|month|quarter|week|period|day)(?:_|$)`)
var periodComparison = regexp.MustCompile(`(?i)同比|环比|上期|去年同期|上月|上年|增幅|降幅|增长率|(?:^|_)(?:yoy|mom|qoq)(?:_|$)`)

// assertsStability 仅检查断言之前的限定语，避免后半句的建议掩盖前面已经给出的无依据判断。
func assertsStability(line string) bool {
	for _, span := range stableChange.FindAllStringIndex(line, -1) {
		before := line[:span[0]]
		if !stabilityQualifier.MatchString(before) && !speculativeCause.MatchString(before) {
			return true
		}
	}
	return false
}

// unqualified 判断句中是否有未加限定的断言。限定语只在断言之前或同一分句内有效，后半句的「需核查」不能豁免前面已下的结论。
func unqualified(line string, assertion *regexp.Regexp) bool {
	for _, span := range assertion.FindAllStringIndex(line, -1) {
		end := len(line)
		if i := strings.IndexAny(line[span[1]:], "，,；"); i >= 0 {
			end = span[1] + i
		}
		if !conditionalCause.MatchString(line[:end]) && !speculativeCause.MatchString(line[:end]) {
			return true
		}
	}
	return false
}

// hasPeriodEvidence 只从可交付的完整数据寻找不同期间或明确的跨期数值，排除相同快照的重复行。
func hasPeriodEvidence(inputs []conclusionDatasetInput) bool {
	for _, in := range inputs {
		if in.intermediate || in.Partial {
			continue
		}
		for _, col := range in.Columns {
			comparison := periodComparison.MatchString(col.Field) || periodComparison.MatchString(col.Label)
			if !comparison && col.Type != "date" && col.Type != "datetime" && !periodValue.MatchString(col.Field) && !periodValue.MatchString(col.Label) {
				continue
			}
			first := ""
			for _, row := range in.Rows {
				if row[col.Field] == nil {
					continue
				}
				v := strings.TrimSpace(fmt.Sprint(row[col.Field]))
				if v == "" || v == "—" || v == "-" {
					continue
				}
				if comparison || (first != "" && v != first) {
					return true
				}
				first = v
			}
		}
	}
	return false
}

// footfallEvidence 仅接受完整结果中的实际数字列，按业务标签优先识别指标，排除只有列名的空数据。
func footfallEvidence(in conclusionDatasetInput, c engine.Column, factor string) bool {
	name := strings.TrimSpace(cmp.Or(c.Label, c.Field))
	if !footfallCount.MatchString(name) || !measureColumn(in, c) {
		return false
	}
	if strings.Contains(factor, "人次") {
		return strings.Contains(name, "人次")
	}
	if strings.Contains(factor, "人数") {
		return !strings.Contains(name, "人次")
	}
	return true
}

// unsupportedCause 核对解释所需因素是否有对应指标。数量接近不能据此推断未观测人群、转化或结构。
func unsupportedCause(line string, inputs []conclusionDatasetInput) string {
	if speculativeCause.MatchString(line) {
		return ""
	}
	for _, m := range causalFactor.FindAllStringSubmatch(line, -1) {
		factor := strings.TrimSuffix(m[1], "不足")
		measured := slices.ContainsFunc(inputs, func(in conclusionDatasetInput) bool {
			return !in.Partial && !in.intermediate && len(in.Rows) > 0 && slices.ContainsFunc(in.Columns, func(c engine.Column) bool {
				if footfallCount.MatchString(factor) {
					return in.total <= len(in.Rows) && footfallEvidence(in, c, factor)
				}
				return strings.Contains(c.Field, factor) || strings.Contains(c.Label, factor)
			})
		})
		if !measured {
			return fmt.Sprintf("本次结果未直接观测「%s」，不能用其他指标替代它或据此排除原因。只描述实际指标的差额，或将解释列为待验证的假设并说明所需数据。", factor)
		}
	}
	return ""
}

// relativeProblem 在同一完整结果内按参照对象和指标复算相对差。必须能定位主语，或能用句中
// 明示的绝对差额唯一还原主语。多表多行指向不同对象时不猜测。用显示精度核对百分数。
func relativeProblem(inputs []conclusionDatasetInput, line string, change []string) string {
	before, _, _ := strings.Cut(line, change[0])
	baseName := strings.TrimSpace(change[1])
	var stated []displayedNumber
	if parts := statedReference.FindStringSubmatch(baseName); parts != nil {
		baseName = strings.TrimSpace(parts[1])
		stated = extractNumbers(parts[2], false)
		if len(stated) != 1 {
			return ""
		}
	}
	amount := extractNumbers(change[3], false)
	pct := extractNumbers(change[4]+"%", false)
	if len(pct) != 1 || change[3] != "" && len(amount) != 1 {
		return ""
	}
	candidates, problem := 0, ""
	for _, in := range inputs {
		if in.Partial || in.intermediate || len(in.Rows) < 2 || in.total > len(in.Rows) {
			continue
		}
		for _, dim := range in.Columns {
			if dim.Type != "string" && dim.Type != "text" {
				continue
			}
			ref := -1
			for i, r := range in.Rows {
				if name, ok := r[dim.Field].(string); ok && name == baseName {
					if ref != -1 {
						return "" // 同名对象存在多行，不将其中某一行用作基准。
					}
					ref = i
				}
			}
			if ref == -1 {
				continue
			}
			for _, col := range in.Columns {
				name := measureName(col)
				if name == "" || !strings.Contains(before, name) || identifier(col) || !measureColumn(in, col) {
					continue
				}
				base, ok := parseMCPRat(in.Rows[ref][col.Field])
				if !ok {
					continue
				}
				for i, row := range in.Rows {
					object, _ := row[dim.Field].(string)
					v, ok := parseMCPRat(row[col.Field])
					if i == ref || object == "" || !ok || len(amount) == 0 && !strings.Contains(before, object) {
						continue
					}
					delta := new(big.Rat).Sub(v, base)
					gap, _ := delta.Float64()
					if len(amount) == 1 && !displays(amount[0], gap) {
						continue
					}
					candidates++
					if candidates > 1 {
						return ""
					}
					// 每处比较独立检查。同一段另一句方向正确，不代表本句的基数和百分比也正确。
					if len(stated) == 1 {
						baseValue, _ := base.Float64()
						if !displays(stated[0], baseValue) {
							problem = fmt.Sprintf("「%s」写出的%s参照值与「%s」的实际数据不同，请核实基数后再比较。", change[0], name, baseName)
							continue
						}
					}
					if base.Sign() <= 0 {
						problem = fmt.Sprintf("「%s」的%s基数非正，请列出两方原值与绝对差，不要直接使用相对升降幅。", baseName, name)
						continue
					}
					rate, _ := new(big.Rat).Quo(delta, base).Float64()
					window := pct[0].candidates()[0] // 明确写了百分号，不能再把百分数当比例尝试第二个量级。
					if (delta.Sign() > 0) != strings.Contains("高多", change[2]) || math.Abs(math.Abs(rate)*100-window.center) > window.half {
						problem = fmt.Sprintf("「%s」的比较方向或分母不符。「%s」的%s相对「%s」应取两者差额除以「%s」的%s。请用工具按此基准重算，或只保留原值和绝对差额。", change[0], object, name, baseName, baseName, name)
					}
				}
			}
		}
	}
	return problem
}

// interpretationIssues 在数字溯源之外检查推断是否有依据。stated 是规则、设计思路与参数的原文，其中写明的因素与期间可以沿用。只处理命中的段落，交由既有局部修订流程复查。
func interpretationIssues(report *topicConclusionReport, inputs []conclusionDatasetInput, stated ...string) []conclusionIssue {
	var out []conclusionIssue
	parts := conclusionTexts(report)
	prices := overallPriceIssues(report, inputs, parts)
	scopes := nameScopes(stated)
	for _, part := range parts {
		if strings.Contains(part[0], "/columns/") {
			continue
		}
		var problems []string
		if issue := prices[part[0]]; issue != "" {
			problems = append(problems, issue)
		}
		if problem := nameScopeProblem(part[1], scopes); problem != "" {
			problems = append(problems, problem)
		}
		if problem := periodProblem(part[1], inputs, stated); problem != "" {
			problems = append(problems, problem)
		}
		for _, line := range clauseBreak.Split(part[1], -1) {
			if qualifiedStatement.MatchString(line) {
				continue
			}
			if exhaustedPotential.MatchString(line) {
				problems = append(problems, "不能仅凭当前规模或对象间差异断言未来潜力耗尽。改为可验证的现状，或明确预测所需的额外依据。")
			}
			if (suddenChange.MatchString(line) && !speculativeCause.MatchString(line) || assertsStability(line)) && !hasPeriodEvidence(inputs) {
				problems = append(problems, "本次结果没有可对比的期间，不能认定持续稳定或断言发生或未发生跨期突变。请只描述当前差额或说明需补充多期数据。")
			}
			if problem := unsupportedCause(line, inputs); problem != "" {
				problems = append(problems, problem)
			} else if problem := externalCauseProblem(line, inputs, stated); problem != "" {
				problems = append(problems, problem)
			}
			for _, check := range []func(string, []conclusionDatasetInput) string{shapeProblem, peakRangeProblem, soleSourceProblem} {
				if problem := check(line, inputs); problem != "" {
					problems = append(problems, problem)
				}
			}
			if collectiveEquality.MatchString(approximateEquality.ReplaceAllString(line, "")) {
				problems = append(problems, "笼统的持平描述缺少逐一核对的对象。请列出确实相等的对象名称、指标和数值，有差异时说明差值，或去掉该比较。")
			}
			if implicitComparison.MatchString(line) {
				problems = append(problems, "前一指标相同不说明后一指标的百分比基准。请在转折后明确写出后一指标相对哪个对象或整体的数值，并按该基数核算。无法核实时只列双方原值。")
			}
			if vagueTenths.MatchString(line) {
				problems = append(problems, "请把笼统的成数比较改为有明确对象、指标和基准的相对差，或只保留两方实际数值。")
			}
			for _, change := range relativeChange.FindAllStringSubmatch(line, -1) {
				if issue := relativeProblem(inputs, line, change); issue != "" {
					problems = append(problems, issue)
				}
			}
			if reversed := reversedRanking.MatchString(line); reversed || sameRanking.MatchString(line) && !contraryRanking.MatchString(line) {
				if mismatch := orderingMismatch(inputs, line, reversed); mismatch != "" {
					problems = append(problems, mismatch)
				}
			}
			if mismatch := relationMismatch(inputs, line); mismatch != "" {
				problems = append(problems, mismatch)
			}
			if problem := partialShareProblem(inputs, line); problem != "" {
				problems = append(problems, problem)
			}
			if unqualified(line, growthAssertion) && !hasPeriodEvidence(inputs) {
				problems = append(problems, "本次结果只有一个期间，没有增长或下降的依据。请改写为当前各对象的规模、占比或差额。")
			}
			if unqualified(line, causalAssertion) && !hasPeriodEvidence(inputs) {
				problems = append(problems, "现有数据只能说明差异，不能证明原因。请改写为数据直接支持的差额、占比或名次，或明确写成待核查的可能因素并说明需要哪些数据。")
			}
		}
		if len(problems) > 0 {
			out = append(out, conclusionIssue{Path: part[0], Problems: problems})
		}
	}
	return out
}

// reversed 为真时核对「顺序完全相反」。
// orderingMismatch 仅核对同一正式结果中明确提到的两列，按第一列排序后检查第二列的相邻次序和并列。
// 不使用截断样本推断全表。两个排名都提到了但列名无法唯一定位时，要求写清楚，不猜测缩写。
func orderingMismatch(inputs []conclusionDatasetInput, line string, reversed bool) string {
	verified := false
	for _, in := range inputs {
		if in.Partial || in.intermediate || len(in.Rows) < 2 || in.total > len(in.Rows) {
			continue
		}
		var cols []engine.Column
		for _, c := range in.Columns {
			if name := measureName(c); name != "" && strings.Contains(line, name) && !identifier(c) && measureColumn(in, c) {
				cols = append(cols, c)
			}
		}
		if len(cols) != 2 || measureName(cols[0]) == measureName(cols[1]) {
			continue
		}
		var pairs [][2]*big.Rat
		for _, r := range in.Rows {
			a, aOK := parseMCPRat(r[cols[0].Field])
			b, bOK := parseMCPRat(r[cols[1].Field])
			if aOK && bOK {
				pairs = append(pairs, [2]*big.Rat{a, b})
			}
		}
		if len(pairs) != len(in.Rows) {
			continue
		}
		verified = true
		slices.SortFunc(pairs, func(a, b [2]*big.Rat) int { return a[0].Cmp(b[0]) })
		for i := 1; i < len(pairs); i++ {
			order := pairs[i-1][1].Cmp(pairs[i][1])
			if reversed {
				order = -order
			}
			if pairs[i-1][0].Cmp(pairs[i][0]) != order {
				if reversed {
					return fmt.Sprintf("「%s」和「%s」的排序并非完全相反，请逐个对象核对名次后分别说明，或只写出数据支持的最高与最低。", cmp.Or(cols[0].Label, cols[0].Field), cmp.Or(cols[1].Label, cols[1].Field))
				}
				return fmt.Sprintf("「%s」和「%s」的排序或并列情况不同，请分别说明，避免笼统写成相同排名。", cmp.Or(cols[0].Label, cols[0].Field), cmp.Or(cols[1].Label, cols[1].Field))
			}
		}
	}
	if !verified && len(rankName.FindAllString(line, 2)) == 2 {
		return "两个排名没有对应到完整结果中的两个明确指标，无法确认顺序一致。请分别列出指标全名与实际名次，删去笼统的一致性判断。"
	}
	return ""
}

// 总体均价和分组均价的算术平均都可能有数值出处，但业务含义不同。只识别直接报出的
// 整体数值，保留各组的算术平均、对象之间的比较、目标值和明确的假设。
var overallPrice = regexp.MustCompile(`(?:整体|总体|综合|总计|合计|全体)(?:的|平均|加权平均)?(客单价|单均销售额|件均销售额|件均金额)(?:均值|平均值)?[为是约达：:\s]*([0-9][0-9,]*(?:\.[0-9]+)?)\s*元`)
var priceCell = regexp.MustCompile(`^\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*元?\s*$`)

// overallPriceValue 仅从同一张完整结果重算。要求明确的可加金额和数量、逐行比值
// 能复现到分，且没有同名多义字段。不强行解释其他币种、折扣前后金额或空分母。
func overallPriceValue(in conclusionDatasetInput, metric string) *big.Rat {
	if in.Partial || in.total > len(in.Rows) || len(in.Rows) < 2 {
		return nil
	}
	counts := []string{"订单笔数", "订单数", "订单量", "笔数"}
	if strings.HasPrefix(metric, "件均") {
		counts = []string{"销售件数", "件数", "销量"}
	}
	var amounts, weights, prices []string
	for _, col := range in.Columns {
		name, unit := measureParts(col)
		if unit != "" && unit != "元" && unit != "笔" && unit != "件" && unit != "单" {
			continue
		}
		name = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(name, "(笔)"), "(件)"), "合计")
		switch {
		case name == "销售额" || name == "销售金额" || name == "成交金额":
			amounts = append(amounts, col.Field)
		case slices.Contains(counts, name):
			weights = append(weights, col.Field)
		case name == metric:
			prices = append(prices, col.Field)
		}
	}
	if len(amounts) != 1 || len(weights) != 1 || len(prices) != 1 {
		return nil
	}
	total, weight := new(big.Rat), new(big.Rat)
	for _, row := range in.Rows {
		amount, a := parseMCPRat(row[amounts[0]])
		count, b := parseMCPRat(row[weights[0]])
		price, c := parseMCPRat(row[prices[0]])
		if !a || !b || !c || count.Sign() <= 0 || !count.IsInt() || new(big.Rat).Quo(amount, count).FloatString(2) != price.FloatString(2) {
			return nil
		}
		total.Add(total, amount)
		weight.Add(weight, count)
	}
	return new(big.Rat).Quo(total, weight)
}

// overallPriceIssues 把表格合计行与正文整体均价纳入相同的核对。只有一个最终结果时才能确定范围。
// 每个指标最多扫描一次，不根据列名猜一个上游范围，也不把评价、建议中的金额强制改为均价。
func overallPriceIssues(report *topicConclusionReport, inputs []conclusionDatasetInput, parts [][2]string) map[string]string {
	var source *conclusionDatasetInput
	for i := range inputs {
		if inputs[i].intermediate {
			continue
		}
		if source != nil {
			return nil
		}
		source = &inputs[i]
	}
	if source == nil {
		return nil
	}
	out := map[string]string{}
	checked := map[string]*big.Rat{}
	// 以原文小数位比较，输入与复算值均用有理数，不把接近的另一种均值当成正确结果。
	check := func(path, metric, text string) {
		if _, found := checked[metric]; !found {
			checked[metric] = overallPriceValue(*source, metric)
		}
		rate := checked[metric]
		_, decimals, _ := strings.Cut(text, ".")
		if rate == nil || len(decimals) > 12 {
			return
		}
		if v, ok := parseMCPRat(text); ok && v.FloatString(len(decimals)) != rate.FloatString(len(decimals)) {
			out[path] = fmt.Sprintf("整体%s与本次完整结果不符。请用工具按销售总金额除以对应的总数量重算，不能用各组均价的算术平均代替。若只报告各组等权均值，请明确标为分组算术平均，或删去该补充数字。", metric)
		}
	}
	for _, p := range parts {
		for _, m := range overallPrice.FindAllStringSubmatch(p[1], -1) {
			check(p[0], m[1], m[2])
		}
	}
	for i, section := range report.Sections {
		if section.Layout != "table" {
			continue
		}
		for j, row := range section.Rows {
			if len(row) == 0 || len(row) != len(section.Columns) || !slices.Contains([]string{"合计", "总计", "整体", "总体"}, strings.TrimSpace(stripConclusionInlineHTML(row[0]))) {
				continue
			}
			for k, label := range section.Columns {
				metric, unit := measureParts(engine.Column{Label: stripConclusionInlineHTML(label)})
				if (unit != "" && unit != "元") || !slices.Contains([]string{"客单价", "单均销售额", "件均销售额", "件均金额"}, metric) {
					continue
				}
				if m := priceCell.FindStringSubmatch(stripConclusionInlineHTML(row[k])); m != nil {
					check(fmt.Sprintf("/sections/%d/rows/%d/%d", i, j, k), metric, m[1])
				}
			}
		}
	}
	return out
}
