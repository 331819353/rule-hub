package platform

import "strings"

// defaultUnitDesign is the analysis design used for an analysis unit whose
// author left the design blank. It describes a general business-operations
// analysis that adapts to whatever fields the datasets actually carry. An
// author's own design always replaces it.
const defaultUnitDesign = `## 默认分析思路：经营情况分析
本分析单元未填写设计思路，按以下思路依据加工结果撰写结论：
1. 经营概况：识别数据中的核心经营指标（如收入、销量、金额、成本、利润、数量），给出总量、平均水平和主要构成。
2. 结构与分布：按数据中已有的维度（如地区、产品、渠道、组织、类别、状态）比较各部分的规模和占比，指出集中度高或占比异常的部分。
3. 趋势与变化：数据包含日期或期间时，比较不同期间的变化方向和幅度；没有时间维度时跳过，不推测趋势。
4. 异常与风险：找出明显偏离整体水平的记录或分组，以及规则标记的命中项，说明其影响程度。
5. 结论与建议：用业务语言总结 3 至 5 条关键发现，每条都有数据依据，并给出可执行的关注点。
规则限定了对象时（如只看某些区域、只保留前三名），以上各部分只围绕限定后的对象展开，表格、排名与要点都不列出其余对象；整体合计可作为占比的基数给出。
只使用数据和规则中实际存在的字段与数值；缺少相应字段的部分直接略过，不编造指标、口径或原因。`

// defaultTopicDesign is the design used to combine unit conclusions when the
// topic author left the topic design blank. An author's own design always
// replaces it.
const defaultTopicDesign = `## 默认主题思路：经营情况综合分析
本主题未填写设计思路，按以下思路综合各分析单元的结论：
1. 总体判断：先用一两句话概括整体经营状况。
2. 关键发现：汇总各单元最重要的发现，按对经营的影响程度排序，相同主题的发现合并表述。
3. 关联与对比：单元之间有共同维度或指标时，指出相互印证或相互矛盾之处；口径不同的指标不直接相加或比较。
4. 风险与关注点：列出需要关注的异常、风险和数据缺口，并注明来自哪个单元。
5. 建议：给出与发现对应的后续行动建议。
只引用单元结论中已有的数据和事实；单元数据不完整或缺失时如实说明。`

// unitDesignOrDefault returns the author's unit design, or the default
// business-operations design when it is blank. It is applied only where the
// design is handed to Pi, so cache keys and published packages keep the
// author's text.
func unitDesignOrDefault(design string) string {
	if strings.TrimSpace(design) == "" {
		return defaultUnitDesign
	}
	return design
}

// topicDesignOrDefault returns the author's topic design, or the default
// business-operations synthesis design when it is blank.
func topicDesignOrDefault(design string) string {
	if strings.TrimSpace(design) == "" {
		return defaultTopicDesign
	}
	return design
}
