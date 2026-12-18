package platform

// 算子卡片的说明：逐个参数给出名称与含义，并用一句话说明示例得到什么。只供页面展示，不进入交给模型的算子清单，
// 避免增加每次编制的输入长度。新增算子时须同时补充，TestEveryOperatorDocumented 会检查遗漏与参数个数。

// operatorArgument 是算子的一个参数，顺序与调用时一致。
type operatorArgument struct {
	Name     string `json:"name"`
	Note     string `json:"note,omitempty"`
	Optional bool   `json:"optional,omitempty"`
	// Repeat 表示可以连续填写多个。
	Repeat bool `json:"repeat,omitempty"`
}

// operatorDoc 是一个算子的参数说明与示例效果。
type operatorDoc struct {
	Arguments []operatorArgument `json:"arguments"`
	Effect    string             `json:"effect"`
}

// documentedOperator 是页面使用的算子卡片。
type documentedOperator struct {
	operatorEntry
	operatorDoc
}

const (
	compareNote = "eq 等于、ne 不等于、gt 大于、gte 大于等于、lt 小于、lte 小于等于"
	rightNote   = "另一个数据集的明细链，或已命名的中间结果"
	setNote     = "另一组明细或已命名的中间结果，列的顺序与类型须一致"
	directNote  = "desc 从大到小，asc 从小到大"
)

// arg、optional 与 repeated 分别声明必填、可省略与可重复填写的参数。
func arg(name, note string) operatorArgument { return operatorArgument{Name: name, Note: note} }
func optional(name, note string) operatorArgument {
	return operatorArgument{Name: name, Note: note, Optional: true}
}
func repeated(name, note string) operatorArgument {
	return operatorArgument{Name: name, Note: note, Repeat: true}
}

// doc 组合示例效果与参数。
func doc(effect string, arguments ...operatorArgument) operatorDoc {
	if arguments == nil {
		arguments = []operatorArgument{}
	}
	return operatorDoc{Arguments: arguments, Effect: effect}
}

// pairDoc 是跨数据集计算共用的参数：右侧聚合链与匹配方式。
func pairDoc(effect string) operatorDoc {
	return doc(effect, arg("右侧指标", "另一个数据集的完整聚合链，按分组键与左侧对齐"), optional("匹配方式", "默认一对一；manyToOne 表示左侧多组对应右侧一组"))
}

var operatorDocs = map[string]operatorDoc{
	"datasource": doc("读取「销售」数据集的明细，后面的算子都在它上面继续。", arg("数据集", "名称或编码")),
	"input": doc("请求接口时带上 year=2026，各分页沿用同一取值。", arg("入参位置", "接口已开放的查询参数名或路径"), arg("取值", "固定值，或用 param(\"编码\") 引用参数"),
		optional("格式或对照表", "日期格式、csv，或码值对照")),
	"filter":        doc("只保留地区为「华东」的明细。", arg("字段", "用来判断的字段"), optional("比较符", "省略时为等于。"+compareNote), arg("比较值", "")),
	"month":         doc("按「月份」把数据归到自然月，之后才能做同比、环比。", arg("字段", "年月或日期字段")),
	"splitMonth":    doc("按已授权的月份逐月请求接口，再合并结果。", arg("入参位置", "接口中表示月份的入参路径")),
	"group":         doc("每个城市汇总为一组。", repeated("分组字段", "1 至 6 个，顺序决定与其他数据对齐的键")),
	"cast":          doc("把随后要汇总的文本数字转为精确数值。"),
	"coalesce":      doc("随后汇总时，空值按 0 计算。", arg("替换值", "十进制数")),
	"caseWhen":      doc("状态为「退货」的行，随后汇总时数值按 0 计；其余行不变。", arg("字段", "用来判断的字段"), arg("比较符", compareNote), arg("比较值", ""), arg("替换为", "符合条件时使用的数值")),
	"sum":           doc("得到每组「金额」的合计。", arg("字段", "数值字段")),
	"count":         doc("得到每组的行数。", optional("字段", "填写后只统计该字段不为空的行")),
	"countDistinct": doc("得到每组不同客户的数量。", arg("字段", "按它去重，空值不计")),
	"avg":           doc("得到每组「金额」的平均值，空值不计。", arg("字段", "数值字段")),
	"max":           doc("得到每组「金额」的最大值。", arg("字段", "数值字段")),
	"min":           doc("得到每组「金额」的最小值。", arg("字段", "数值字段")),
	"unique":        doc("取每组唯一的「目标」值；同组出现多条时停止并报错。", arg("字段", "数值字段")),
	"yoy":           doc("得到最新月相对去年同月的变化百分比。须先设置月份。"),
	"mom":           doc("得到最新月相对上个月的变化百分比。须先设置月份。"),
	"ratio":         pairDoc("左侧指标除以「人数」的人次合计。"),
	"percent":       pairDoc("左侧指标占「预算」目标合计的百分比。"),
	"profitPercent": pairDoc("相对「预算」利润目标的完成率，目标为负时也能正确反映好坏。"),
	"add":           pairDoc("左侧指标加上「其他」的金额合计。"),
	"difference":    pairDoc("左侧指标减去「退款」的金额合计。"),
	"union":         doc("合并两侧指标，完全相同的结果只留一条。", arg("右侧指标", "分组方式相同的另一条聚合链")),
	"unionAll":      doc("合并两侧指标，相同的结果也全部保留。", arg("右侧指标", "分组方式相同的另一条聚合链")),
	"scale":         doc("结果乘以 0.01，例如把分换算为元。", arg("倍率", "十进制数，须放在其他结果处理之前")),
	"compute":       doc("上一步的数值减 8，小于 0 时按 0 计。", arg("公式", "value 代表上一步的数值，可用四则运算、括号与 abs、min、max")),
	"having":        doc("只保留数值小于 -10 的分组。", optional("比较符", "省略时为等于。"+compareNote), arg("阈值", "十进制数")),
	"threshold": doc("数值低于 -20 时提示「高风险」，并标为警告色。", arg("比较符", compareNote), arg("阈值", "十进制数"), arg("提示文字", ""),
		optional("提示样式", "warning 警告、positive 正向、muted 弱化")),
	"sort":         doc("按数值从大到小排列。", arg("方向", directNote)),
	"rank":         doc("从小到大排名，数值相同则名次相同，下一名跳号（1、1、3）。", arg("方向", directNote)),
	"denseRank":    doc("从大到小排名，数值相同则名次相同，下一名不跳号（1、1、2）。", arg("方向", directNote)),
	"rowNumber":    doc("从大到小依次编号，数值相同也不并列（1、2、3）。", arg("方向", directNote)),
	"limit":        doc("每期保留前 5 项。须先排序或排名。", arg("项数", "1 至 500"), optional("保留并列", "true 时，与最后一项并列的也保留")),
	"distinct":     doc("对象、月份与数值都相同的结果只留一条。"),
	"latest":       doc("只保留最新一个月的结果。须先设置月份。"),
	"lag":          doc("取同一对象上个月的数值。", arg("月数", "往前推几个自然月，1 至 120")),
	"lead":         doc("取同一对象下个月的数值。", arg("月数", "往后推几个自然月，1 至 120")),
	"offset":       doc("跳过每期最前面的 5 项。须先排序。", arg("项数", "0 或正整数")),
	"select":       doc("只保留「城市」，并新增一列「翻倍」。", repeated("列", "字段名，或「表达式 AS 新名称」，最多 30 项")),
	"rename":       doc("把「金额」列改名为「收入」。", arg("原字段", ""), arg("新名称", "")),
	"drop":         doc("去掉「备注」列，其余保留。", repeated("字段", "要移除的列")),
	"derive":       doc("新增「净额」列，等于金额减退款，金额为空时按 0 计。", arg("新字段", "新增列的名称"), arg("表达式", "可用四则运算、CASE、COALESCE 与日期、文本函数；文本用单引号")),
	"where":        doc("保留华东或华南、且金额大于 0 的明细。", arg("条件", "可用 AND、OR、NOT 组合；文本用单引号")),
	"isNull":       doc("只保留「金额」为空的明细。", arg("字段", "")),
	"isNotNull":    doc("去掉「金额」为空的明细。", arg("字段", "")),
	"in":           doc("保留区域为华东或华南的明细。", arg("字段", "用来判断的字段"), repeated("候选值", "符合任意一个即保留")),
	"notIn":        doc("去掉状态为无效或作废的明细，状态为空的也不保留。", arg("字段", "用来判断的字段"), repeated("排除值", "符合任意一个即去掉")),
	"between":      doc("保留金额在 10 到 100 之间的明细，含 10 和 100。", arg("字段", ""), arg("下限", "包含"), arg("上限", "包含")),
	"notBetween":   doc("保留金额小于 10 或大于 100 的明细。", arg("字段", ""), arg("下限", ""), arg("上限", "")),
	"like":         doc("保留城市以「杭」开头的明细。", arg("字段", "文本字段"), arg("匹配模式", "% 代表任意多个字，_ 代表一个字")),
	"notLike":      doc("去掉城市以「杭」开头的明细。", arg("字段", "文本字段"), arg("匹配模式", "% 代表任意多个字，_ 代表一个字")),
	"distinctRows": doc("城市与月份都相同的明细只留第一条。", operatorArgument{Name: "去重字段", Note: "省略时整行相同才算重复", Optional: true, Repeat: true}),
	"orderBy":      doc("先按城市升序，同城市内金额从大到小，空金额排最后。", repeated("排序键", "字段加 ASC 升序或 DESC 降序，可再加 NULLS FIRST 或 NULLS LAST")),
	"limitRows":    doc("只保留前 20 行明细。建议先排序。", arg("行数", "0 至 1000 万")),
	"with":         doc("把当前明细命名为「原始明细」，后面关联或合并时可直接引用。", arg("名称", "在同一条链中不能重复")),
	"join": doc("按城市关联「预算」，没有预算的城市也保留，带入的列名加「预算_」。", arg("右侧数据", rightNote), arg("左侧键", "当前明细的关联字段，多个用逗号分隔"), arg("右侧键", "右侧对应的字段"),
		optional("关联方式", "默认 inner 只留匹配；left 保留全部左侧，另有 right、full、semi、anti"), optional("右侧列前缀", "避免与左侧列重名")),
	"joinOn": doc("按金额落在哪个区间匹配「区间」表，没有匹配的也保留。", arg("右侧数据", rightNote), arg("匹配条件", "右侧字段默认以 r_ 开头"), optional("关联方式", "默认 inner；left 保留全部左侧"),
		optional("右侧列前缀", "默认 r_")),
	"crossJoin":    doc("每条明细都与每个月份组合一次。", arg("右侧数据", rightNote), optional("右侧列前缀", "避免与左侧列重名")),
	"semiJoin":     doc("只保留能在「客户」中找到的明细，不带入客户的列。", arg("右侧数据", rightNote), arg("左侧键", "当前明细的字段"), arg("右侧键", "右侧对应的字段")),
	"antiJoin":     doc("只保留在「客户」中找不到的明细。", arg("右侧数据", rightNote), arg("左侧键", "当前明细的字段"), arg("右侧键", "右侧对应的字段")),
	"unionRows":    doc("合并当前明细与「历史」，完全相同的行只留一条。", arg("另一组明细", setNote)),
	"unionAllRows": doc("合并当前明细与「历史」，重复的行也保留。", arg("另一组明细", setNote)),
	"intersect":    doc("只保留在当前明细与「历史」中都出现的行，各留一条。", arg("另一组明细", setNote)),
	"intersectAll": doc("保留两侧共有的行，重复次数取较少的一侧。", arg("另一组明细", setNote)),
	"except":       doc("去掉在「历史」中出现过的行，其余去重。", arg("另一组明细", setNote)),
	"exceptAll":    doc("按出现次数逐行抵消「历史」中的行，余下的保留。", arg("另一组明细", setNote)),
	"aggregate":    doc("每组同时得到金额合计「总额」与行数「笔数」。", repeated("汇总列", "「汇总表达式 AS 名称」，可用 sum、count、avg、中位数、分位数等；未分组时汇总全表")),
	"rollup":       doc("得到每个区域城市的总额、每个区域的小计，以及全部合计。", arg("分组字段", "用逗号分隔，从粗到细"), repeated("汇总列", "「汇总表达式 AS 名称」")),
	"cube":         doc("得到区域与城市所有组合的总额，包括各自的小计与合计。", arg("分组字段", "用逗号分隔，最多 6 个"), repeated("汇总列", "「汇总表达式 AS 名称」")),
	"groupingSets": doc("得到区域城市明细、区域小计与全部合计三种结果。", arg("分组组合", "组合间用分号分隔，组合内用逗号；留空表示合计"), repeated("汇总列", "「汇总表达式 AS 名称」")),
	"window": doc("每个城市内按月份累计金额，写入新列「累计」。", arg("新字段", "新增列的名称"), arg("计算", "如 sum(金额)、row_number()、lag(金额)"), arg("分组字段", "在组内分别计算，空串表示全部"), arg("排序", "组内的计算顺序"),
		optional("计算范围", "ROWS、RANGE 或 GROUPS 边界，默认累计到当前行")),
	"qualify": doc("保留名次在前 3 的行。须先用分区窗口算出「名次」。", arg("条件", "引用已生成的窗口列")),
	"pivot": doc("每个城市一行，把「一季度」「二季度」变成两列金额合计。", arg("分组字段", "每组输出一行"), arg("分类字段", "它的取值变成列"), arg("汇总", "如 sum(金额)"),
		repeated("展开的取值", "依次成为各列")),
	"unpivot": doc("把销售额、退款额两列转成两行，用「类型」区分，数值放在「金额」。", arg("待转换列", "用逗号分隔"), arg("名称字段", "存放原列名的新列"), arg("数值字段", "存放原数值的新列")),
}

// documentOperators 为算子清单补上说明。自订与组合算子没有登记说明，沿用原有的参数文字。
func documentOperators(list []operatorEntry) []documentedOperator {
	out := make([]documentedOperator, len(list))
	for i, e := range list {
		out[i] = documentedOperator{operatorEntry: e, operatorDoc: operatorDocs[e.Method]}
	}
	return out
}
