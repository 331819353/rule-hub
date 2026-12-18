package platform

import (
	"fmt"
	"strings"
)

// operatorEntry 是人工配置和 Agent 共用的调用契约。示例就是解析器实际接受的写法。
// signature 只供服务端核对参数，s 表示 JSON 字符串，n 表示正整数，b 表示布尔值，i 表示另一条输入链。
type operatorEntry struct {
	Method      string `json:"method"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  string `json:"parameters"`
	Application string `json:"application"`
	Stage       string `json:"stage"`
	signature   string
	Execution   executionProfile `json:"execution"`
	// Category 是算子的业务用途类别（见 operatorCategories）。清单中留空，
	// 由 cards 按 operatorCategoryOf 填写，避免与清单逐行重复维护。
	Category string `json:"category"`
}

// operatorLibrary 同时决定可调用方法、参数个数及允许出现的阶段。执行细则继续由引擎的类型与授权检查负责。
var operatorLibrary = []operatorEntry{
	{"datasource", "选择数据集", "从当前分析单元读取已授权的数据。", "数据集的逻辑编号或唯一名称。", `datasource("销售")`, "source", "s", executionProfile{}, ""},
	{"input", "指定接口业务入参", "在本分支读取前写入已开放的查询位置，所有分页沿用同一业务值。", "紧跟 datasource，传入键名或 JSON Pointer 和固定值或 param(\"编码\")。可选日期格式、csv 或码值对照表。", `.input("year",2026)`, "input", "ss|sn|sb|sss|sso", executionProfile{}, ""},
	{"filter", "筛选明细", "只保留满足条件的明细。多次筛选须同时满足。", "字段、值。默认等于，也可在中间指定 eq、ne、gt、gte、lt、lte。", `.filter("地区","eq","华东")`, "input", "ss|sss", executionProfile{}, ""},
	{"month", "设置月份", "按自然月对齐数据，用于同比、环比和窗口。", "年月或日期字段。", `.month("月份")`, "input", "s", executionProfile{}, ""},
	{"splitMonth", "按月请求接口", "按授权列表逐月读取。须同时指定月份字段。", "数据集已绑定的接口输入路径。", `.splitMonth("/period")`, "input", "s", executionProfile{}, ""},
	{"group", "按字段分组", "按指定维度汇总。链尾只分组时统计每组行数。", "一至六个分组字段，顺序决定关联键。", `.group("城市")`, "input", "s|ss|sss|ssss|sssss|ssssss", executionProfile{}, ""},
	{"cast", "转为数值", "将随后聚合的字段转为精确十进制数。", "无参数。", `.cast()`, "input", "", executionProfile{}, ""},
	{"coalesce", "填补空值", "替换随后聚合字段的空值。", "用于替换的十进制数，使用字符串。", `.coalesce("0")`, "input", "s", executionProfile{}, ""},
	{"caseWhen", "条件替换", "符合条件时替换随后聚合字段的值，否则保留原值。", "字段、比较符、比较值、替换数值。", `.caseWhen("状态","eq","退货","0")`, "input", "ssss", executionProfile{}, ""},
	{"sum", "求和", "累计每组数值。", "数值字段。", `.sum("金额")`, "aggregate", "s", executionProfile{}, ""},
	{"count", "计数", "统计每组行数或字段的非空值数。", "可选字段，省略时计行。", `.count()`, "aggregate", "|s", executionProfile{}, ""},
	{"countDistinct", "去重计数", "统计每组不同非空值的数量。", "去重字段。", `.countDistinct("客户")`, "aggregate", "s", executionProfile{}, ""},
	{"avg", "平均值", "按每组总和和有效笔数计算平均。", "数值字段。", `.avg("金额")`, "aggregate", "s", executionProfile{}, ""},
	{"max", "最大值", "取每组最大数值。", "数值字段。", `.max("金额")`, "aggregate", "s", executionProfile{}, ""},
	{"min", "最小值", "取每组最小数值。", "数值字段。", `.min("金额")`, "aggregate", "s", executionProfile{}, ""},
	{"unique", "唯一值", "每个键必须只有一条记录，重复时停止。", "数值字段。", `.unique("目标")`, "aggregate", "s", executionProfile{}, ""},
	{"yoy", "同比", "最新月相对上年同月的变化百分比。", "无参数，需先设置月份。", `.yoy()`, "formula", "", executionProfile{}, ""},
	{"mom", "环比", "最新月相对上个月的变化百分比。", "无参数，需先设置月份。", `.mom()`, "formula", "", executionProfile{}, ""},
	{"ratio", "比值", "按键对齐后用左项除以右项。", joinParameters, `.ratio(datasource("人数").sum("人次"))`, "formula", "i|is", executionProfile{}, ""},
	{"percent", "百分比", "按键对齐后用左项除以右项再乘 100。", joinParameters, `.percent(datasource("预算").sum("目标"))`, "formula", "i|is", executionProfile{}, ""},
	{"profitPercent", "利润完成率", "目标为负时用 2 减去比值再乘 100。", joinParameters, `.profitPercent(datasource("预算").sum("利润目标"))`, "formula", "i|is", executionProfile{}, ""},
	{"add", "两项相加", "按键对齐后相加。", joinParameters, `.add(datasource("其他").sum("金额"))`, "formula", "i|is", executionProfile{}, ""},
	{"difference", "两项相减", "按键对齐后左项减右项。", joinParameters, `.difference(datasource("退款").sum("金额"))`, "formula", "i|is", executionProfile{}, ""},
	{"union", "合并去重", "合并后按对象、月份和精确值去重。", "同粒度的另一条聚合链。", `.union(datasource("其他").sum("金额"))`, "formula", "i", executionProfile{}, ""},
	{"unionAll", "合并保留重复", "合并两项并保留全部记录。", "同粒度的另一条聚合链。", `.unionAll(datasource("其他").sum("金额"))`, "formula", "i", executionProfile{}, ""},
	{"scale", "单位换算", "对聚合或公式结果乘以单位换算倍数。", "十进制倍率，在其他结果步骤前使用。", `.scale("0.01")`, "scale", "s", executionProfile{}, ""},
	{"compute", "数值公式", "用上一步的精确数值计算新值。", "表达式可用 value、十进制数、四则运算、括号、abs、min、max。", `.compute("max(0, value - 8)")`, "result", "s", executionProfile{}, ""},
	{"having", "汇总后筛选", "只保留精确值符合条件的结果。", "比较符和十进制阈值。", `.having("lt","-10")`, "result", "s|ss", executionProfile{}, ""},
	{"threshold", "分级提示", "原值命中时附加提示，后续命中可以覆盖。", "比较符、阈值、提示文字和可选的 warning、positive 或 muted。", `.threshold("lt","-20","高风险","warning")`, "result", "sss|ssss", executionProfile{}, ""},
	{"sort", "排序", "按每期数值排列，同值按对象键排列。", orderParameters, `.sort("desc")`, "result", "s", executionProfile{}, ""},
	{"rank", "并列排名", "按每期的原值排名，同分并列。", orderParameters, `.rank("asc")`, "result", "s", executionProfile{}, ""},
	{"rowNumber", "连续编号", "依指定顺序逐期编号，不并列。", orderParameters, `.rowNumber("desc")`, "result", "s", executionProfile{}, ""},
	{"limit", "取前几项", "在排序或排名后逐期截取。", "项数 1 至 500，第二个参数为 true 时保留末位并列，默认 false。", `.limit(5,false)`, "result", "n|nb", executionProfile{}, ""},
	{"distinct", "结果去重", "按对象、月份和精确值合并相同结果。", "无参数。", `.distinct()`, "result", "", executionProfile{}, ""},
	{"latest", "最新月", "保留输入中的最新月份。", "无参数，需先设置月份。", `.latest()`, "result", "", executionProfile{}, ""},
	{"lag", "前期值", "取同一对象前若干月的值。", "自然月偏移量，正整数 1 至 120。", `.lag(1)`, "result", "n", executionProfile{}, ""},
	{"lead", "后期值", "取同一对象后若干月的值。", "自然月偏移量，正整数 1 至 120。", `.lead(1)`, "result", "n", executionProfile{}, ""},
	{"denseRank", "连续并列排名", "同分同名次，下一名不跳号。", orderParameters, `.denseRank("desc")`, "result", "s", executionProfile{}, ""},
	{"offset", "跳过行", "跳过指定行数。指标结果按每期分别跳过，先排序再分页。", "非负整数。", `.offset(5)`, "result", "n", executionProfile{}, ""},
	{"select", "选择列", "投影、改名或计算多个字段，保留指定的列顺序。", "字段或表达式 AS 名称，最多 30 项。", `.select("城市","金额 * 2 AS 翻倍")`, "relation", "s+", executionProfile{}, ""},
	{"rename", "字段改名", "保留其他字段并替换指定名称。", "原字段、新名称。", `.rename("金额","收入")`, "relation", "ss", executionProfile{}, ""},
	{"drop", "移除字段", "移除一个或多个字段。", "要移除的字段名。", `.drop("备注")`, "relation", "s+", executionProfile{}, ""},
	{"derive", "派生字段", "追加基于上一节点的表达式。支持 CASE、CAST、COALESCE、NULLIF、精确算术、字符串、日期和 JSON 取值。", "新名称、标量表达式。文本用单引号。", `.derive("净额","coalesce(金额,0) - 退款")`, "relation", "ss", executionProfile{}, ""},
	{"where", "组合条件", "按三值逻辑筛选，可嵌套 AND、OR、NOT，比较字段或表达式。", "布尔表达式。字符串用单引号。", `.where("区域 IN ('华东','华南') AND 金额 > 0")`, "relation", "s", executionProfile{}, ""},
	{"isNull", "为空", "只保留空值，空字符串仍是有效文本。", "字段。", `.isNull("金额")`, "relation", "s", executionProfile{}, ""},
	{"isNotNull", "非空", "排除空值。", "字段。", `.isNotNull("金额")`, "relation", "s", executionProfile{}, ""},
	{"in", "包含任一值", "任意一项相等时保留。", "字段、一个或多个同类型值，均用字符串。", `.in("区域","华东","华南")`, "relation", "ss+", executionProfile{}, ""},
	{"notIn", "排除多个值", "保留未命中且非空的行。", "字段、一个或多个同类型值。", `.notIn("状态","无效","作废")`, "relation", "ss+", executionProfile{}, ""},
	{"between", "区间内", "含上下限。", "字段、下限、上限。", `.between("金额","10","100")`, "relation", "sss", executionProfile{}, ""},
	{"notBetween", "区间外", "不含上下限。", "字段、下限、上限。", `.notBetween("金额","10","100")`, "relation", "sss", executionProfile{}, ""},
	{"like", "模式匹配", "% 匹配任意字符，_ 匹配单一字符。", "文本字段、模式。", `.like("城市","杭%")`, "relation", "ss", executionProfile{}, ""},
	{"notLike", "模式排除", "排除匹配指定模式的文本。", "文本字段、模式。", `.notLike("城市","杭%")`, "relation", "ss", executionProfile{}, ""},
	{"distinctRows", "明细去重", "在全部页面中按整行或指定列去重，保留首次出现的行。", "可省略或指定去重字段。", `.distinctRows("城市","月份")`, "relation", "s*", executionProfile{}, ""},
	{"orderBy", "多列排序", "稳定排序，逐列指定 ASC、DESC 和 NULLS FIRST 或 LAST。", "一个或多个排序键，默认升序空值在后。", `.orderBy("城市 ASC","金额 DESC NULLS LAST")`, "relation", "s+", executionProfile{}, ""},
	{"limitRows", "明细截取", "完整读取后取前 N 行。", "0 至 1000 万，建议先显式排序。", `.limitRows(20)`, "relation", "n", executionProfile{}, ""},
	{"with", "命名中间结果", "保存本次执行中的只读结果，供后续关联和集合算子引用。", "唯一名称。", `.with("原始明细")`, "relation", "s", executionProfile{}, ""},
	{"join", "等值关联", "按一个或多个键执行 inner、left、right、full、semi、anti 关联。多对多将展开匹配行。", "右侧链或命名结果、左右键（多键用逗号分隔）、可选方式、右侧前缀。", `.join(datasource("预算"),"城市","城市","left","预算_")`, "relation", "iss|isss|issss|sss|ssss|sssss", executionProfile{}, ""},
	{"joinOn", "条件关联", "按布尔条件执行关联，默认右侧列加 r_ 前缀。", "右侧链、条件、可选方式和前缀。", `.joinOn(datasource("区间"),"金额 BETWEEN r_下限 AND r_上限","left")`, "relation", "is|iss|isss|ss|sss|ssss", executionProfile{}, ""},
	{"crossJoin", "交叉关联", "组合左右每一对明细，受行数及比较次数限制。", "右侧链、可选前缀。", `.crossJoin(datasource("月份"))`, "relation", "i|is|s|ss", executionProfile{}, ""},
	{"semiJoin", "存在匹配", "只保留右侧存在匹配的左行，不展开重复项。", "右侧链、左键、右键。", `.semiJoin(datasource("客户"),"客户号","编号")`, "relation", "iss|sss", executionProfile{}, ""},
	{"antiJoin", "不存在匹配", "只保留右侧不存在匹配的左行。", "右侧链、左键、右键。", `.antiJoin(datasource("客户"),"客户号","编号")`, "relation", "iss|sss", executionProfile{}, ""},
	{"unionRows", "明细并集", "两侧明细合并后按整行去重。", setArgs, `.unionRows(datasource("历史"))`, "relation", "i|s", executionProfile{}, ""},
	{"unionAllRows", "全部明细合并", "保留所有重复行。", setArgs, `.unionAllRows(datasource("历史"))`, "relation", "i|s", executionProfile{}, ""},
	{"intersect", "交集", "两侧均存在的明细，只保留一次。", setArgs, `.intersect(datasource("历史"))`, "relation", "i|s", executionProfile{}, ""},
	{"intersectAll", "交集保留重复", "取两侧重复次数的较小值。", setArgs, `.intersectAll(datasource("历史"))`, "relation", "i|s", executionProfile{}, ""},
	{"except", "差集", "排除右侧存在的行后去重。", setArgs, `.except(datasource("历史"))`, "relation", "i|s", executionProfile{}, ""},
	{"exceptAll", "差集保留重复", "按重复次数逐行抵消。", setArgs, `.exceptAll(datasource("历史"))`, "relation", "i|s", executionProfile{}, ""},
	{"aggregate", "多指标聚合", "在 group 后同时汇总多列。支持 DISTINCT、FILTER、中位数、分位数、方差、标准差、文本拼接等。", "每项为聚合表达式 AS 别名，未分组时汇总全表。", `.aggregate("sum(金额) AS 总额","count(*) AS 笔数")`, "relation", "s+", executionProfile{}, ""},
	{"rollup", "层级小计", "依次收起末尾维度并生成合计，grouping_id 标识汇总层。", groupArgs, `.rollup("区域,城市","sum(金额) AS 总额")`, "relation", "ss+", executionProfile{}, ""},
	{"cube", "多维小计", "最多六个维度的全部组合。", groupArgs, `.cube("区域,城市","sum(金额) AS 总额")`, "relation", "ss+", executionProfile{}, ""},
	{"groupingSets", "指定分组集", "按指定组合分别汇总，空组生成合计。", "分号分隔组、组内逗号分隔字段，后续参数是聚合列。", `.groupingSets("区域,城市;区域;","sum(金额) AS 总额")`, "relation", "ss+", executionProfile{}, ""},
	{"window", "分区窗口", "追加排名、偏移、分桶、首末值、累计或滑动统计，保留原行序。", "新名称、函数、分区键（空串表示全部）、排序、可选 ROWS、GROUPS、RANGE 边界或 ALL。默认累计至当前并列组末尾。", `.window("累计","sum(金额)","城市","月份 ASC","ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW")`, "relation", "ssss|sssss", executionProfile{}, ""},
	{"qualify", "窗口后筛选", "按已生成的窗口列筛选。", "布尔表达式。", `.qualify("名次 <= 3")`, "relation", "s", executionProfile{}, ""},
	{"pivot", "行转列", "按指定分类值生成多列聚合。", "分组键、分类字段、聚合、分类值列表。", `.pivot("城市","季度","sum(金额)","一季度","二季度")`, "relation", "ssss+", executionProfile{}, ""},
	{"unpivot", "列转行", "将多列转成名称和值，保留其他字段。", "待转换列（逗号分隔）、名称字段、数值字段。", `.unpivot("销售额,退款额","类型","金额")`, "relation", "sss", executionProfile{}, ""},
}

const setArgs = "右侧链或命名结果。按列顺序对齐，列数和类型须兼容。"
const groupArgs = "逗号分隔的分组键，后续参数为聚合表达式 AS 别名。"
const joinParameters = "右侧数据集的完整聚合链。默认一对一，第二个参数可为 manyToOne，此时右侧键是左侧前缀。"
const orderParameters = "asc 表示升序，desc 表示降序。"

// cards 用已发布的精确版本生成调用样式，描述取自已核验的步骤。自定义算子设计只开放可组合的内置结果步骤。
func (list operatorCatalog) cards(resultsOnly bool) []operatorEntry {
	cards := make([]operatorEntry, 0, len(operatorLibrary)+len(list))
	for _, e := range operatorLibrary {
		if !resultsOnly || e.Stage == "result" {
			e.Execution = executionFor(e.Method)
			e.Category = operatorCategoryOf[e.Method]
			cards = append(cards, e)
		}
	}
	if !resultsOnly {
		for _, d := range list {
			steps := make([]string, 0, len(d.Steps))
			ops := make([]string, 0, len(d.Steps))
			execution := executionFor("compute")
			for _, s := range d.Steps {
				ops = append(ops, s.Op)
				steps = append(steps, describeStep(s))
				p := executionFor(s.Op)
				if p.Global || p.Ordered && !execution.Global {
					execution = p
				}
			}
			unit := d.Unit
			if unit == "" {
				unit = "无单位"
			}
			description := strings.Join(steps, " → ")
			if d.Description != "" {
				description = d.Description + " · " + description
			}
			cards = append(cards, operatorEntry{Method: "use", Execution: execution, Name: d.Name, Stage: "custom", Category: customCategory(ops), Description: description,
				Parameters:  fmt.Sprintf("算子编号、发布版本。输入为上一步的数值，单位为%s。%s", unit, customParameterText(d)),
				Application: customApplication(d), signature: "sn|sno"})
		}
	}
	return cards
}

// chainField 是名称和逻辑 ID 的对应关系，既不包含物理列名，也不包含任何来源明细。
type chainField struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// chainDictionary 由当前用户的权限投影建立。模型、配置编辑器、解析器使用同一份字典。
type chainDictionary struct {
	Parameters map[string]chainParameter `json:"parameters,omitempty"`
	APIInputs  map[string][]string       `json:"apiInputs,omitempty"`
	formal     bool
	Datasets   map[string]string `json:"datasets"`
	// DatasetNames 为逻辑编号到展示名称的映射，datasource(...) 可用编码或名称引用数据集。
	DatasetNames map[string]string       `json:"datasetNames,omitempty"`
	Fields       map[string][]chainField `json:"fields"`
	Months       map[string][]string     `json:"apiMonthInputs,omitempty"`
	Library      []operatorEntry         `json:"operators"`
	catalog      operatorCatalog
	types        map[string]map[string]string
}

// executionProfile 描述步骤对输入顺序和状态的要求。只用于选型和解释，不能覆盖封存算子的真实执行逻辑。
type executionProfile struct {
	Strategy string `json:"strategy"`
	Global   bool   `json:"global,omitempty"`
	Ordered  bool   `json:"ordered,omitempty"`
	Key      string `json:"key,omitempty"`
	Spill    bool   `json:"spill,omitempty"`
}

// executionFor 用固定白名单标注跨批状态。具体分区列按用户调用参数和已授权字段绑定。
func executionFor(method string) executionProfile {
	switch method {
	case "datasource", "splitMonth", "input":
		return executionProfile{"分批读取", false, true, "来源稳定键", true}
	case "group", "sum", "count", "avg", "max", "min", "unique", "aggregate", "rollup", "cube", "groupingSets", "pivot", "countDistinct":
		return executionProfile{"全量分组", true, false, "分组列与期间", true}
	case "distinct", "distinctRows", "union", "unionRows", "intersect", "intersectAll", "except", "exceptAll":
		return executionProfile{"全量去重与计数", true, true, "指定列或完整行", true}
	case "unionAll", "unionAllRows":
		return executionProfile{"顺序合并", false, true, "", true}
	case "sort", "rank", "denseRank", "rowNumber", "orderBy":
		return executionProfile{"全局排序", true, true, "排序列", true}
	case "lag", "lead", "mom", "yoy", "latest", "window":
		return executionProfile{"分区窗口", true, true, "期间或分区列", true}
	case "joinOn", "crossJoin":
		return executionProfile{"分块比对", true, true, "", true}
	case "join", "semiJoin", "antiJoin", "ratio", "percent", "profitPercent", "add", "difference":
		return executionProfile{"有序归并", true, true, "关联列", true}
	case "with":
		return executionProfile{"只读复用", true, true, "", true}
	case "limit", "offset", "limitRows":
		return executionProfile{"按序截取", false, true, "", true}
	default:
		return executionProfile{Strategy: "逐批计算"}
	}
}
