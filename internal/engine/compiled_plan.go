package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
)

// CompiledRulePlan 固定配置期的计算定义。这里只包含结构与参数名，禁止储存用户授权或试跑数据。
type CompiledRulePlan struct {
	Format      string         `json:"format"`
	Compiler    string         `json:"compiler"`
	InputDigest string         `json:"inputDigest"`
	QueryBlocks []QueryBlock   `json:"queryBlocks"`
	Graph       *OperatorGraph `json:"graph,omitempty"`
}

// QueryBlock 对应单一粒度的唯读结果。参数按位置绑定，依赖仅用稳定的逻辑编号。
type QueryBlock struct {
	ID         string              `json:"blockId"`
	DatasetIDs []string            `json:"datasetIds"`
	RuleInputs map[string][]string `json:"ruleInputs"`
	Grain      []string            `json:"grain"`
	Parameters []string            `json:"parameters"`
	Input      *MeasureInput       `json:"input,omitempty"`
	Scoped     bool                `json:"scoped,omitempty"`
	SQL        string              `json:"sql"`
}

// CheckCoverage 校验绑定和执行范围的交集。一个查询块内不同规则可以分别依赖不同的数据集，
// 但任何实际读取的数据集都要有规则依据，每个启用规则的每个适用对象都要被覆盖。
func (p CompiledRulePlan) CheckCoverage(rows []RuleCoverage) error {
	if p.Format == OperatorFormat {
		if p.Compiler != OperatorCompiler || p.Graph == nil || p.Graph.validate() != nil {
			return errors.New("算子图缺失、无法识别或依赖不完整")
		}
	} else if p.Format != "rule-plan/v1" || p.Graph != nil || p.Compiler == OperatorCompiler {
		return errors.New("计算计划格式不受支持")
	}
	if p.Compiler == "" || p.InputDigest == "" || len(p.QueryBlocks) == 0 || len(rows) == 0 {
		return errors.New("缺少计算计划或版本依据")
	}
	required := map[string][]string{}
	covered := map[[2]string]bool{}
	for _, r := range rows {
		if r.RuleID == "" || len(r.Applied) == 0 || required[r.RuleID] != nil {
			return errors.New("规则编号或范围无效")
		}
		for i, id := range r.Applied {
			if id == "" || slices.Contains(r.Applied[:i], id) || slices.Contains(r.Excluded, id) || slices.Contains(r.NotSelected, id) {
				return fmt.Errorf("规则 %s 的适用范围重复或存在冲突", r.RuleID)
			}
		}
		required[r.RuleID] = r.Applied
	}
	blocks := map[string]bool{}
	for _, b := range p.QueryBlocks {
		if b.ID == "" || blocks[b.ID] || len(b.Grain) == 0 || len(b.DatasetIDs) == 0 || b.SQL == "" && (!b.Scoped || b.Input == nil) || b.Scoped && b.SQL != "" {
			return errors.New("查询块不完整或编号重复")
		}
		blocks[b.ID] = true
		used := map[string]bool{}
		// 按每个实际计算节点声明的输入核对，不能把同块中其他规则用到的表算作已覆盖。
		for rule, ids := range b.RuleInputs {
			if len(ids) == 0 {
				return fmt.Errorf("查询块 %s 的规则 %s 未指定输入", b.ID, rule)
			}
			for i, ds := range ids {
				if !slices.Contains(required[rule], ds) || !slices.Contains(b.DatasetIDs, ds) || slices.Contains(ids[:i], ds) {
					return fmt.Errorf("查询块 %s 的规则 %s 引用了无效数据集 %s", b.ID, rule, ds)
				}
				used[ds], covered[[2]string{rule, ds}] = true, true
			}
		}
		if len(used) != len(b.DatasetIDs) {
			return fmt.Errorf("查询块 %s 的数据集重复或没有适用规则", b.ID)
		}
	}
	for _, r := range rows {
		if r.Rendered {
			continue
		}
		for _, ds := range r.Applied {
			if !covered[[2]string{r.RuleID, ds}] {
				return fmt.Errorf("规则 %s 在 %s 缺少查询节点", r.RuleID, ds)
			}
		}
	}
	return nil
}

// VerifiedFact 区分内部判定值与展示值，保留对象、期间、口径、证据及完整性，不依赖 HTML 反向解析。
type VerifiedFact struct {
	ID            string   `json:"factId"`
	Section       string   `json:"sectionCode"`
	Block         string   `json:"blockId"`
	Object        string   `json:"objectId"`
	Period        string   `json:"period"`
	Metric        string   `json:"metricId"`
	Definition    string   `json:"definition"`
	DecisionValue string   `json:"decisionValue"`
	Precision     *int     `json:"precision,omitempty"`
	DisplayValue  string   `json:"displayValue"`
	Unit          string   `json:"unit"`
	Branch        string   `json:"branch"`
	Evidence      []string `json:"evidence"`
	Complete      bool     `json:"complete"`
	// Ratio 标记判定值是未乘 100 的比值、展示单位却是百分号：展示时换算为百分数（0.85 → 85%）。
	// 旧事实没有这一项，仍按判定值加单位核对。
	Ratio bool `json:"ratio,omitempty"`
}

// ValidDisplay 旧事实要求判定值与展示文字相同。新版依据冻结的小数位数独立回算，防止改写数值或单位。
func (f VerifiedFact) ValidDisplay() bool {
	if f.DecisionValue == "" {
		return false
	}
	if f.Precision == nil {
		return f.DisplayValue == FormatDisplay(f.DecisionValue, f.Unit, f.Ratio)
	}
	if *f.Precision < 0 || *f.Precision > 8 || len(f.DecisionValue) > 512 {
		return false
	}
	v, ok := new(big.Rat).SetString(f.DecisionValue)
	return ok && v.RatString() == f.DecisionValue && f.DisplayValue == FormatDisplay(v.FloatString(*f.Precision), f.Unit, f.Ratio)
}

// RatioAsPercent 判断计算结果是否为未乘 100 的比值却以百分号展示。ratio 公式只做除法，
// percent、同比、环比等公式已乘 100；单位写 % 的比值若直接拼接单位，0.85 会显示成 0.85%。
func RatioAsPercent(formula, unit string) bool {
	if formula != "ratio" {
		return false
	}
	switch strings.TrimSpace(unit) {
	case "%", "％", "百分比":
		return true
	}
	return false
}

// FormatDisplay 把已按精度格式化的数值与单位拼成展示文字。ratio 为真时数值是比值，
// 先乘 100 再加单位，小数位相应减少两位（0.8523 → 85.23%），舍入只发生在原精度上一次。
func FormatDisplay(value, unit string, ratio bool) string {
	if !ratio {
		return value + unit
	}
	v, ok := new(big.Rat).SetString(value)
	if !ok {
		return value + unit
	}
	decimals := 0
	if i := strings.IndexByte(value, '.'); i >= 0 {
		decimals = len(value) - i - 1
	}
	return v.Mul(v, big.NewRat(100, 1)).FloatString(max(decimals-2, 0)) + unit
}

// CompiledTopicPlan 绑定主題章节及执行模式，按整个请求限制调用次数，不按章节重复分配。
type CompiledTopicPlan struct {
	Format      string            `json:"format"`
	Mode        string            `json:"mode"`
	InputDigest string            `json:"inputDigest"`
	Sections    []string          `json:"sections"`
	Bindings    map[string]string `json:"bindings,omitempty"`
	ModelDigest string            `json:"modelDigest,omitempty"`
	// Written 列出按单元设计思路由智能体撰写结论的章节，发布时随计划确认；数字仍只取自算子链结果。
	// 旧版本没有这一项，继续按指标表交付。
	Written []string `json:"written,omitempty"`
	// Output 是发布时冻结的输出计划，列明结论板块、数据与图形要求，见 platform/output_plan.go；没有规划时为空。
	Output json.RawMessage `json:"outputPlan,omitempty"`
}

// CallLimit 对运行模式执行显式白名单校验。可选模式另须通过各自的上线验收。
func (p CompiledTopicPlan) CallLimit() (int, error) {
	switch p.Mode {
	case "direct", "template":
		return 0, nil
	case "synthesis":
		return 1, nil
	case "deep":
		return 3, nil
	}
	return 0, errors.New("不支持的主题执行模式")
}
