package platform

import (
	"slices"
	"strings"
)

// operatorCategory 是算子按业务用途划分的类别。stage 描述算子在调用链中的
// 位置（读取、聚合、结果处理等），category 描述它解决哪类问题，供人工浏览和
// Agent 按用途检索算子时使用。两者正交：同一阶段可有多种用途，同一用途的算子
// 也可能分布在明细阶段和结果阶段（如 filter 与 having 都属于“筛选过滤”）。
type operatorCategory struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// operatorCategories 按常用检索顺序排列全部类别。新增类别时须同时在
// operatorCategoryOf 中为算子归类，TestEveryOperatorHasCategory 会检查遗漏。
var operatorCategories = []operatorCategory{
	{"read", "数据读取", "选择数据集、写入接口业务入参、按月分批请求接口。"},
	{"filter", "筛选过滤", "按条件、空值、取值集合、区间或模式保留或排除明细，以及汇总后、窗口后筛选。"},
	{"aggregate", "分组聚合", "按维度分组后求和、计数、平均、极值，多指标聚合与层级、多维小计。"},
	{"time", "时间序列", "设置月份、同比、环比、最新月、前期与后期值。"},
	{"calculate", "数值计算", "类型转换、空值填补、条件替换、派生字段、数值公式、单位换算与跨数据集比值、百分比、加减。"},
	{"order", "排序排名", "排序、并列与连续排名、编号、取前几项、跳过与截取。"},
	{"combine", "关联合并", "等值、条件、交叉、存在与不存在关联，并集、交集、差集。"},
	{"reshape", "结构整理", "选择、改名、移除字段，去重，命名中间结果，行列互转。"},
	{"window", "窗口分析", "分区内的累计、滑动、排名、偏移与首末值统计。"},
	{"annotate", "结果标注", "按阈值为结果附加分级提示。"},
}

// operatorCategoryOf 把每个内置算子方法归入一个类别。一个算子只归一类，
// 取它最主要的用途；有歧义的按 Agent 最可能用来检索的说法归类
// （例如 ratio/percent 归“数值计算”，qualify 归“窗口分析”）。
var operatorCategoryOf = map[string]string{
	"datasource": "read", "input": "read", "splitMonth": "read",
	"filter": "filter", "where": "filter", "isNull": "filter", "isNotNull": "filter", "in": "filter", "notIn": "filter",
	"between": "filter", "notBetween": "filter", "like": "filter", "notLike": "filter", "having": "filter",
	"group": "aggregate", "sum": "aggregate", "count": "aggregate", "countDistinct": "aggregate", "avg": "aggregate",
	"max": "aggregate", "min": "aggregate", "unique": "aggregate", "aggregate": "aggregate", "rollup": "aggregate",
	"cube": "aggregate", "groupingSets": "aggregate",
	"month": "time", "yoy": "time", "mom": "time", "latest": "time", "lag": "time", "lead": "time",
	"cast": "calculate", "coalesce": "calculate", "caseWhen": "calculate", "compute": "calculate", "scale": "calculate",
	"ratio": "calculate", "percent": "calculate", "profitPercent": "calculate", "add": "calculate", "difference": "calculate",
	"derive": "calculate",
	"sort":   "order", "rank": "order", "rowNumber": "order", "denseRank": "order", "orderBy": "order", "limit": "order",
	"offset": "order", "limitRows": "order",
	"join": "combine", "joinOn": "combine", "crossJoin": "combine", "semiJoin": "combine", "antiJoin": "combine",
	"union": "combine", "unionAll": "combine", "unionRows": "combine", "unionAllRows": "combine", "intersect": "combine",
	"intersectAll": "combine", "except": "combine", "exceptAll": "combine",
	"select": "reshape", "rename": "reshape", "drop": "reshape", "distinct": "reshape", "distinctRows": "reshape",
	"with": "reshape", "pivot": "reshape", "unpivot": "reshape",
	"window": "window", "qualify": "window",
	"threshold": "annotate",
}

// categoryName 返回类别的中文名称，未知类别返回空串。
func categoryName(key string) string {
	for _, c := range operatorCategories {
		if c.Key == key {
			return c.Name
		}
	}
	return ""
}

// customCategory 为已发布的自订算子或组合算子归类：取第一个步骤的类别，
// 因为组合的首步决定它对输入做什么（如 compute→threshold 是数值计算，
// sort→limit 是排序排名）。类别在读取时推导而不写入定义，已发布版本的指纹
// （jsonFingerprint）因此保持不变，引用关系不受影响。
func customCategory(steps []string) string {
	for _, op := range steps {
		if c := operatorCategoryOf[op]; c != "" {
			return c
		}
	}
	return "calculate"
}

// searchOperators 按类别与关键词筛选算子卡片，供管理台和 Agent 检索。
// category 为空表示不限类别，可填类别键（filter）或中文名（筛选过滤）；
// query 按空白拆成多个词，每个词都须出现在方法名、名称、说明、参数、
// 调用示例或类别名之一中（不区分大小写）。返回顺序沿用卡片原顺序。
func searchOperators(cards []operatorEntry, category, query string) []operatorEntry {
	category = strings.TrimSpace(category)
	for _, c := range operatorCategories {
		if category == c.Name {
			category = c.Key
		}
	}
	terms := strings.Fields(strings.ToLower(query))
	out := []operatorEntry{}
	for _, e := range cards {
		if category != "" && e.Category != category {
			continue
		}
		text := strings.ToLower(strings.Join([]string{e.Method, e.Name, e.Description, e.Parameters, e.Application, categoryName(e.Category)}, " "))
		if !slices.ContainsFunc(terms, func(t string) bool { return !strings.Contains(text, t) }) {
			out = append(out, e)
		}
	}
	return out
}
