package platform

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

// calculationNotice 提醒单元和主题只用可复核的范围与指标撰写结论。技术核验仍由平台独立执行。
const calculationNotice = "逐项展示规则要求的指标。规则只取部分对象时，表格与文字都只列最终结果中的对象，不要从原始或中间表把被截去的对象写回结论。没有足够字段时明示不能计算，不得改算其他指标并标记为已落实。占比的分母须由本次数据动态计算，不能把本次总数写成常量。只有数值完全相等时才写持平。没有跨期数据时不要断言增长、稳定性或增长空间，推测与事实分开。"

var missingFieldSignal = regexp.MustCompile(`缺少|缺失|不存在|不包含|没有|未提供|不具备|未找到|无法(?:直接)?(?:计算|汇总|取得|获取|统计)|不能计算|替代分析`)
var namedMetric = regexp.MustCompile(`[「“《"]([^」”》"]{2,60})[」”》"]`)
var explicitDisplay = regexp.MustCompile(`(?:展示|显示|列出|列示|输出|呈现|保留)([^。；\n]{1,180})`)
var excludedDisplay = regexp.MustCompile(`(?:不|无需|禁止|避免|不要|不得|不能)(?:单独)?(?:展示|显示|列出|列示|输出|呈现|保留)|仅用于|不含|排除`)

// droppedDisplayMetric 在执行前检查最终选列。只处理本次或上游已加工得到、被展示规则
// 逐项列出且核对条件明确指向的指标。单纯用于计算的分母、隐藏字段及其他规则的输出不自动补入。
func droppedDisplayMetric(steps []mcpProcessStep, opt *engine.RuleOptimization, upstream []string) string {
	if opt == nil || len(steps) == 0 {
		return ""
	}
	last := steps[len(steps)-1]
	if last.Op != "select" || len(last.Fields) == 0 {
		return ""
	}
	produced := map[string]bool{}
	for _, name := range upstream {
		produced[name] = true
	}
	for _, step := range steps[:len(steps)-1] {
		switch step.Op {
		case "aggregate":
			clear(produced)
			for _, m := range step.Metrics {
				produced[m.Alias] = true
			}
		case "sort", "limit", "derive":
		default:
			clear(produced)
		}
	}
	for i, card := range opt.LogicCards {
		if card.Category != engine.CardDisplay || !slices.Contains(ruleRefs(last.RuleRef), "L"+strconv.Itoa(i+1)) || excludedDisplay.MatchString(card.Instruction) {
			continue
		}
		for _, a := range card.Assertions {
			name := a.ResultField
			if a.Disabled || name == "" || !produced[name] || slices.Contains(last.Fields, name) {
				continue
			}
			for _, list := range explicitDisplay.FindAllStringSubmatch(card.Instruction, -1) {
				if strings.Contains(list[1], name) && strings.ContainsAny(list[1], "、和及与") {
					return name
				}
			}
		}
	}
	return ""
}

// unsupportedCalculation 不能仅凭算子引用了规则编号或覆盖全部行就认定指标已算出。
// 交叉验证同一草稿的缺字段意见、目标名称、实际产出以及执行时的缺失说明。某个来源缺字段但另一来源
// 已产出该指标，或以正确的公式派生出目标字段时，仍允许交付。单独的字段意见不阻止使用。
func unsupportedCalculation(opt *engine.RuleOptimization, report *topicConclusionReport) string {
	if opt == nil || report == nil {
		return ""
	}
	if reason := missingCalculation(opt, report.Verification); reason != "" {
		return reason
	}
	if len(opt.FieldNotes) == 0 || report.Verification == nil {
		return ""
	}
	implemented := map[string]ruleVerification{}
	for _, r := range report.Verification.Rules {
		implemented[r.RuleRef] = r
	}
	for i, card := range opt.LogicCards {
		if card.Category != engine.CardCalculation {
			continue
		}
		rule := implemented["L"+strconv.Itoa(i+1)]
		var outputs []string
		admittedMissing := false
		for _, p := range report.ProcessedDatasets {
			if p.SupersededBy != "" || !slices.Contains(rule.Implementations, p.ID) {
				continue
			}
			for _, col := range p.Columns {
				outputs = append(outputs, col.Field, col.Label)
			}
			for _, step := range p.Steps {
				if slices.Contains(ruleRefs(step.RuleRef), rule.RuleRef) && missingFieldSignal.MatchString(step.Note) {
					admittedMissing = true
				}
			}
		}
		for _, note := range opt.FieldNotes {
			if !missingFieldSignal.MatchString(note.Message) || !slices.ContainsFunc(note.SourceRuleIDs, func(id string) bool { return slices.Contains(card.SourceRuleIDs, id) }) {
				continue
			}
			// 只检查意见和指标标题共同指向的具体名称，不将数据集名或可选字段当作必需指标。
			for _, m := range namedMetric.FindAllStringSubmatch(note.Message, -1) {
				name := m[1]
				if !strings.Contains(card.Title, name) && !(strings.Contains(card.Instruction, name) && admittedMissing) {
					continue
				}
				if slices.ContainsFunc(outputs, func(column string) bool { return strings.Contains(column, name) }) {
					continue
				}
				if admittedMissing || reportDeclaresGap(report, name) {
					return incompleteMessage("「" + card.Title + "」")
				}
			}
		}
	}
	return ""
}

// reportDeclaresGap 要求缺失信息和相应指标出现在同一段，避免把另一个章节的数据限制错误归入本规则。
func reportDeclaresGap(report *topicConclusionReport, name string) bool {
	for _, part := range conclusionTexts(report) {
		if strings.Contains(part[1], name) && missingFieldSignal.MatchString(part[1]) {
			return true
		}
	}
	return false
}

// incompleteMessage 是预览和发布共用的纠正指引，避免把底层核验细节交给使用者。
func incompleteMessage(names string) string {
	return "未完成计算：" + names + "。请在「数据范围」中确认所需字段，选择包含这些指标的数据集，或修改规则并重新润色后再编排。"
}

// shareField 只限定明确表达份额的派生字段；一般金额换算、平均值等沿用原有规则。
var shareField = regexp.MustCompile(`(?i)占比|占(?:同期)?全部的比例|份额|比重|(?:^|_)share(?:$|_)`)
var businessNumber = regexp.MustCompile(`[0-9]+(?:\.[0-9]+)?`)

// fixedDenominator 复用表达式树识别除法或 pct 的字面量分母，包括 round 内的嵌套调用。
// 不把乘数、精度参数、字段、参数引用或业务规则明确给定的基数误判为固化总数。
func fixedDenominator(node mcpExprNode, declared []string) bool {
	literal := func(arg mcpExprNode) bool {
		n, ok := arg.(mcpExprNumber)
		if !ok {
			return false
		}
		for _, text := range declared {
			if value, ok := parseMCPRat(text); ok && value.Cmp(n.value) == 0 {
				return false
			}
		}
		return true
	}
	switch n := node.(type) {
	case mcpExprBinary:
		return n.op == '/' && literal(n.right) || fixedDenominator(n.left, declared) || fixedDenominator(n.right, declared)
	case mcpExprCall:
		if n.name == "pct" && len(n.args) == 2 && literal(n.args[1]) {
			return true
		}
		for _, arg := range n.args {
			if fixedDenominator(arg, declared) {
				return true
			}
		}
	}
	return false
}

// frozenShare 在参数替换前检查可重放的加工调用。只要某个占比写死了非规则基数，就要求换成动态计算。
func frozenShare(steps []mcpProcessStep, texts []string) bool {
	for _, step := range steps {
		if step.Op != "derive" || !shareField.MatchString(step.Field) || step.Expr == "" {
			continue
		}
		expr, _, err := compileMCPExpr(step.Expr, func(name string) (string, bool) { return name, true })
		if err != nil {
			continue
		} // 表达式语法仍由实际执行器检查
		literals := businessNumber.FindAllString(strings.ReplaceAll(strings.Join(texts, "\n"), ",", ""), -1)
		if fixedDenominator(expr, literals) {
			return true
		}
	}
	return false
}

// previewCalculationIssue 对旧历史记录和待发布的链路实施同样的校验；不会改动历史快照或已发布版本。
func previewCalculationIssue(config json.RawMessage, report *topicConclusionReport) string {
	if reason := conclusionTableIssue(report.Sections); reason != "" {
		return "历史结论表格数据与表头不符，请重新编排后再发布。"
	}
	// 新预览已在摘要中标记被替代的表。旧预览若仍把同一榜单的全量分支作为正式输出，
	// 不能仅在冻结时静默丢弃该分支，否则原正文与重新执行所得的范围将不一致。
	if len(limitPrefixes(report.ProcessedDatasets)) != 0 {
		return "历史预览同时展示了同一规则的完整榜单和截取结果，请重新编排后再发布。"
	}
	cfg, err := engine.DecodeConfig(config)
	if err != nil {
		return "配置无法读取，请检查单元配置并重新编排。"
	}
	if reason := conditionalBadgeIssue(report, cfg.RuleOptimization, nil); reason != "" {
		return "历史结论的条件标签与行数据不符，请重新编排后再发布。"
	}
	if reason := unsupportedCalculation(cfg.RuleOptimization, report); reason != "" {
		return reason
	}
	job := unitAnalysisJob{logic: cfg.AgentLogicRules, style: cfg.AgentStyleRules, design: cfg.AnalysisMarkdown}
	// 已被替换的上游仍可能是早先分支的明确输入。按照保存的输入编号查找，不能取最新表顶替。
	columns := map[string][]string{}
	for _, p := range report.ProcessedDatasets {
		for _, c := range p.Columns {
			columns[p.ID] = append(columns[p.ID], c.Field)
		}
		var args mcpProcessDatasetArgs
		if p.SupersededBy == "" && json.Unmarshal(p.Call, &args) == nil {
			if frozenShare(args.Steps, job.unitTexts()) {
				return "占比分母使用了固定数值，无法随数据更新，请重新编排。"
			}
			if name := droppedDisplayMetric(args.Steps, cfg.RuleOptimization, columns[p.Input]); name != "" {
				return "最终展示遗漏了规则要求的「" + name + "」，请重新编排。"
			}
		}
	}
	return ""
}
