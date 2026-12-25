package engine

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// 数据集用途：润色后的规则按数据集整理成加工步骤。同一数据集可以有多种用途（例如保留明细、按区域汇总），
// 每种用途按实际应用的先后列出步骤。页面按它展示，加工设计按它执行。

// 步骤类别，按默认的应用顺序排列。规则写明其他先后时以规则为准。
const (
	FlowFilter        = "filter"         // 数据筛选
	FlowMerge         = "merge"          // 跨数据集合并
	FlowCalculate     = "calculate"      // 字段计算
	FlowGroup         = "group"          // 分组
	FlowAggregate     = "aggregate"      // 汇总
	FlowWindowStep    = "window"         // 窗口计算
	FlowCompare       = "compare"        // 同比环比
	FlowPostCalculate = "post_calculate" // 汇总后计算
	FlowResultFilter  = "result_filter"  // 结果筛选
	FlowPivot         = "pivot"          // 行转列
	FlowSort          = "sort"           // 排序
	FlowLimit         = "limit"          // 取前几名
	FlowSelect        = "select"         // 选取字段
	FlowFormat        = "format"         // 展示格式
	FlowRender        = "render"         // 条件标色
	FlowOperator      = "operator"       // 自定义算子
)

// 用途的粒度类型：保留明细行，或汇总后每个对象一行。
const (
	FlowDetail  = "detail"
	FlowSummary = "summary"
)

// 一个数据集的用途数与一种用途的步骤数上限。
const (
	MaxDatasetFlows = 20
	MaxFlowSteps    = 40
)

// FlowCategories 列出全部步骤类别及其业务名称，次序即默认的应用顺序。
var FlowCategories = []struct{ Key, Label string }{
	{FlowFilter, "数据筛选"}, {FlowMerge, "跨数据集合并"}, {FlowCalculate, "字段计算"}, {FlowGroup, "分组"}, {FlowAggregate, "汇总"},
	{FlowWindowStep, "窗口计算"}, {FlowCompare, "同比环比"}, {FlowPostCalculate, "汇总后计算"}, {FlowResultFilter, "结果筛选"}, {FlowPivot, "行转列"},
	{FlowSort, "排序"}, {FlowLimit, "取前几名"}, {FlowSelect, "选取字段"}, {FlowFormat, "展示格式"}, {FlowRender, "条件标色"}, {FlowOperator, "自定义算子"},
}

// FlowWindowKind 是一种窗口计算。
type FlowWindowKind struct {
	Key, Label string
	Ordered    bool
}

// FlowWindowKinds 列出窗口计算的种类。Ordered 表示结果取决于排列顺序，必须写明按什么顺序。
var FlowWindowKinds = []FlowWindowKind{
	{"rank", "排名", true}, {"running", "累计", true}, {"offset", "前后期取值", true},
	{"share", "占比", false}, {"group", "组内合计或极值", false}, {"streak", "连续段", true},
}

// DatasetFlow 是数据集的一种用途。没有合并步骤时，Datasets 中的每个数据集各自按 Steps 加工；
// 有合并步骤时，这些数据集共同得到一份结果，各自的作用写在 Role 中。
type DatasetFlow struct {
	Name string `json:"name"`
	// Kind 由平台按步骤判断：有汇总或行转列为 summary，否则为 detail。
	Kind string `json:"kind"`
	// Grain 说明结果每一行代表什么，例如「每行一个区域」。
	Grain    string        `json:"grain"`
	Datasets []FlowDataset `json:"datasets"`
	Steps    []FlowStep    `json:"steps"`
}

// FlowDataset 是参与一种用途的数据集，Role 说明它在合并中的作用。
type FlowDataset struct {
	DatasetID string `json:"datasetId"`
	Role      string `json:"role,omitempty"`
}

// FlowStep 是一个加工步骤。Rules 是它依据的规则编号（L1、S1、M1，与卡片次序一致）。
type FlowStep struct {
	Category string      `json:"category"`
	Text     string      `json:"text"`
	Window   *FlowWindow `json:"window,omitempty"`
	// Operator 是自定义算子的名称，仅 operator 步骤填写。
	Operator string   `json:"operator,omitempty"`
	Rules    []string `json:"rules"`
}

// FlowWindow 写明一项窗口计算在什么范围内算、按什么顺序、得到什么。
type FlowWindow struct {
	Kind   string `json:"kind"`
	Within string `json:"within"`
	Order  string `json:"order,omitempty"`
	Result string `json:"result"`
}

// FlowSkip 说明一条规则在某些数据集上用不到的原因，例如数据集没有规则所需的字段。
type FlowSkip struct {
	Rule       string   `json:"rule"`
	DatasetIDs []string `json:"datasetIds"`
	Reason     string   `json:"reason"`
}

// FlowLabel 返回步骤类别的业务名称，类别不存在时为空。
func FlowLabel(category string) string {
	for _, c := range FlowCategories {
		if c.Key == category {
			return c.Label
		}
	}
	return ""
}

// Has 判断用途是否含有某一类步骤。
func (f DatasetFlow) Has(category string) bool {
	return slices.ContainsFunc(f.Steps, func(s FlowStep) bool { return s.Category == category })
}

// Merged 判断用途是否把多个数据集合并为一份结果。
func (f DatasetFlow) Merged() bool { return f.Has(FlowMerge) }

// Uses 判断用途是否包含某个数据集。
func (f DatasetFlow) Uses(dataset string) bool {
	return slices.ContainsFunc(f.Datasets, func(d FlowDataset) bool { return d.DatasetID == dataset })
}

// Normalize 整理可以确定的写法：去除首尾空格；按所在位置区分汇总前后的筛选与计算；
// 展示格式与条件标色只作用于最终结果，移到最后；粒度类型由步骤得出。
func (f *DatasetFlow) Normalize() {
	f.Name, f.Grain = strings.TrimSpace(f.Name), strings.TrimSpace(f.Grain)
	summarized, derived := false, false
	for i := range f.Steps {
		s := &f.Steps[i]
		s.Category, s.Text, s.Operator = strings.TrimSpace(s.Category), strings.TrimSpace(s.Text), strings.TrimSpace(s.Operator)
		if s.Category != FlowWindowStep {
			s.Window = nil
		}
		switch s.Category {
		case FlowAggregate, FlowPivot:
			summarized, derived = true, true
		case FlowWindowStep, FlowCompare:
			derived = true
		case FlowFilter, FlowResultFilter:
			s.Category = FlowFilter
			if derived {
				s.Category = FlowResultFilter
			}
		case FlowCalculate, FlowPostCalculate:
			s.Category = FlowCalculate
			if summarized {
				s.Category = FlowPostCalculate
			}
		}
	}
	tail := map[string]int{FlowFormat: 1, FlowRender: 2}
	slices.SortStableFunc(f.Steps, func(a, b FlowStep) int { return tail[a.Category] - tail[b.Category] })
	f.Kind = FlowDetail
	if summarized {
		f.Kind = FlowSummary
	}
}

// Problems 列出一种用途自身的问题：名称、粒度、数据集作用、步骤内容与先后。规则是否适用由平台另行核对。
func (f DatasetFlow) Problems() []string {
	var out []string
	add := func(bad bool, message string) {
		if bad {
			out = append(out, message)
		}
	}
	short := func(text string, most int) bool { return text != "" && utf8.RuneCountInString(text) <= most }
	add(!short(f.Name, 60), "name 须写明用途，至多 60 字")
	add(!short(f.Grain, 60), "grain 须写明结果每一行代表什么，至多 60 字")
	add(len(f.Datasets) == 0, "没有写明数据集")
	add(len(f.Steps) == 0 || len(f.Steps) > MaxFlowSteps, "步骤须为 1 到 40 个")
	add(f.Merged() && len(f.Datasets) < 2, "有跨数据集合并步骤时，datasets 须列出参与合并的全部数据集")
	for _, d := range f.Datasets {
		add(f.Merged() && !short(strings.TrimSpace(d.Role), 100), "合并用途须为每个数据集写明 role（它在合并中的作用），至多 100 字")
	}
	grouped := false
	for i, s := range f.Steps {
		at := "第 " + strconv.Itoa(i+1) + " 步："
		add(FlowLabel(s.Category) == "", at+"类别 "+s.Category+" 不存在")
		add(!short(s.Text, 600), at+"text 须写明具体内容，至多 600 字")
		add(s.Category == FlowOperator && !short(s.Operator, 100), at+"自定义算子须写明 operator 名称")
		if s.Category == FlowWindowStep {
			at += "窗口计算"
			if s.Window == nil {
				out = append(out, at+"须填写 window")
				continue
			}
			kind := slices.IndexFunc(FlowWindowKinds, func(k FlowWindowKind) bool { return k.Key == s.Window.Kind })
			add(kind < 0, at+"的 kind 不存在")
			add(!short(strings.TrimSpace(s.Window.Within), 200), at+"须用 within 写明在什么范围内算")
			add(!short(strings.TrimSpace(s.Window.Result), 200), at+"须用 result 写明得到什么")
			add(kind >= 0 && FlowWindowKinds[kind].Ordered && !short(strings.TrimSpace(s.Window.Order), 200), at+"须用 order 写明按什么顺序")
		}
		switch s.Category {
		case FlowGroup:
			grouped = true
		case FlowAggregate, FlowPivot:
			grouped = false
		}
	}
	add(grouped, "分组之后没有汇总步骤：须写明汇总哪些数值")
	return out
}
