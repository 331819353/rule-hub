package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"rulehub/internal/engine"
)

const mcpContextSampleRowLimit = 5

// ruleConfigMCPHandler serves the rule-configuration MCP domain tools for a
// single scoped unit analysis execution.
// ruleConfigMCPHandler serves the rule-configuration MCP tools for one unit
// analysis. A small unit is served by one handler; a unit whose logic rules are
// too large for one model session is split into group stages plus a merge
// stage (see unit_context_paging.go). Every stage gets its own handler, and
// therefore its own execution token, while all of them share one
// ruleConfigShared, so processed datasets, waivers, the number ledger and the
// verification state carry over from the group runs to the merge run.
type ruleConfigMCPHandler struct {
	// writeWhole 表示加工方案的结果表过多，由一个会话直接撰写结论，不提示分批（见 writeWholeAfterPlan）。
	writeWhole bool
	// planned 表示加工方案已采用，之后的会话只使用其结果、不再加工（见 planLocks）。
	planned bool
	job     *unitAnalysisJob
	*ruleConfigShared

	// numberMode is the number check mode (off, audit, enforce); empty is off.
	numberMode string
	// recomputeMode is the independent recompute mode (off, audit, enforce);
	// empty is off. recomputeRun starts a recompute agent session (nil: no
	// recompute service). See recompute.go.
	recomputeMode string
	recomputeRun  recomputeRunner
	// arbitrationRun starts an arbitration agent session for disputed
	// figures (nil: disputes stay disputed). See mcp_arbitration.go.
	arbitrationRun arbitrationRunner
	// stageDeadline is when this stage's agent run is expected to end; the
	// recompute gate keeps its run inside it. Zero means unknown.
	stageDeadline time.Time
	// unitDeadline 是整个单元分析的截止时间，用于判断剩余时间是否够分批撰写；零值表示没有限制。
	unitDeadline time.Time
	// stage is unitStageSingle (""), unitStageGroup, unitStageBatch or
	// unitStageMerge.
	stage string
	// batched 表示本次汇总是分批撰写的成稿阶段（见 unit_batch_writing.go）。
	batched bool
	// group is the 1-based group number of a group stage.
	group int
	// focus holds the logic card ids (L1…) a group stage is responsible for;
	// nil outside group stages.
	focus map[string]bool
	// datasets 是按数据集分组时本组负责的数据集编号，其他阶段为 nil（见 unit_dataset_groups.go）。
	datasets map[string]bool
	// draft 是本阶段最近一次被退回的提交，供局部修改沿用（见 submission_edits.go）。
	draft *submissionStore
}

// ruleConfigShared is the execution state every stage of one unit analysis
// shares. Its mutex guards all of it.
type ruleConfigShared struct {
	reuse   processReuse
	offered string // 最近一次已通过核验的终表编号。更新加工结果时立即失效。
	// verifyFailures 与 verifyRepeats 记录最近一次核验的未通过项及其连续重复次数，用于识别没有进展的返工。
	verifyFailures string
	verifyRepeats  int
	independent    bool // 独立复核也可在自己的一次会话内复用，绝不与主编排共享。
	mu             sync.Mutex
	accepted       *topicConclusionReport
	// developing 保证同一时刻只开发一个算子；operatorRequests 与 developed 记录已开发的次数与结果。
	developing       sync.Mutex
	operatorRequests int
	developed        []developedOperator
	// processed holds the datasets built by process_dataset in this execution,
	// addressable as p1, p2, ... by later queries, processing and citations.
	processed []*processedDataset
	// waivers are the agent's reasons for leaving a logic rule unprocessed.
	waivers map[string]processingWaiver
	// declared holds assertions the agent wrote for cards without polisher
	// assertions, before processing them (the fallback path).
	declared map[string][]engine.RuleAssertion
	// gateRejections counts submissions held back by failed verification;
	// gateLastFailures is the failure count of the last one held back.
	gateRejections   int
	gateLastFailures int
	// calculationRejections 是因缺少计算而退回的次数；repairing 是补做会话须补齐的计算，平时为空。
	calculationRejections int
	repairing             []calculationGap
	// recorded holds ledger entries from query_dataset and compute results.
	recorded []ledgerEntry
	// computed holds compute results by id (c1, c2…) for later references.
	computed map[string]*big.Rat
	// numberRejections counts submissions held back by the number check.
	numberRejections int
	// designRejections 是因章节与设计思路不符而退回的次数。
	designRejections int
	// context holds the statement context values the agent supplied.
	context map[string]string
	// groupFindings are the drafts the group stages submitted, by group number.
	groupFindings map[int]*unitGroupFinding
	// groupRejections counts group-stage submissions held back by the gate,
	// per group, so each group has its own repair allowance.
	groupRejections map[int]int
	// groupPlans are the planned group stages, so the merge stage can name
	// the groups that produced no findings.
	groupPlans []unitGroupPlan
	// handedOff 表示加工会话已完成加工，结论改由 groupPlans 列出的各批撰写。
	handedOff bool
	// served 是本次加工会话累计返回的字数；relayOffered、relaying 与 relays 依次表示已建议换会话、会话已交接、已接续的次数
	// （见 unit_processing_load.go）。
	served       int
	relayOffered bool
	relaying     bool
	relays       int
	// plannedResults 是加工方案并入的结果数，名额据此放宽（见 processing_plan.go）。
	plannedResults int
	// owners records which stage built each processed dataset (p…) and
	// computed each result (c…): the group number, or 0 for the merge stage
	// and single-session runs. Quotas and replacement rights are per stage
	// (see processQuota and computeQuota).
	owners map[string]int
	// computedLabels holds the label of each compute result, so the merge
	// stage can reuse a group's results by id.
	computedLabels map[string]string
	// recompute is the independent recompute gate's cache and counters.
	recompute *recomputeState
	// columnTotals caches the ledger entries for the whole-column totals of
	// each source (d…) and processed (p…) dataset; both are immutable once
	// built, so each is summed once per execution.
	columnTotals map[string][]ledgerEntry
	// seeded 是增量编排中沿用上次步骤的数据集编号，编排开始前确定，之后只读（见 unit_incremental.go）。
	seeded map[string]bool
}

func newRuleConfigMCPHandler(job *unitAnalysisJob) *ruleConfigMCPHandler {
	return &ruleConfigMCPHandler{job: job, ruleConfigShared: &ruleConfigShared{}, draft: &submissionStore{}}
}

func (h *ruleConfigMCPHandler) acceptedReport() *topicConclusionReport {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.accepted
}

// conclusionEvidenceGuide 在撰写前给单元与主题相同的证据要求，降低下游重复修订的机会。
const conclusionEvidenceGuide = "事实只用正式结果，截取前的数据不得重新列为入选对象。保留各单元规则要求的标签和对象对应关系，不要在综合时删掉标注列。条件标签逐行核对，未命中的行不得贴标，严格大于不含边界，正文也须一致。整体均价须用总金额除以相应总数量，不可用各组均价的算术平均替代。只在规则要求时给出附加比率，比较必须写明双方、完整指标名和参照基数，降幅以被比较对象为分母。换指标后重新写明比较基准，不以模糊成数代替实际数值。只有单期数据时不推断趋势或稳定性，标题和建议同样适用。分别列出各指标的实际名次，不要概括为排名相同。不要用已观测指标代替其他指标推断或排除原因；订单只能证明成交笔数，不能证明来客数量或排除客流因素。缺少相关字段时仅写明可核实的差额和待调查事项。"

func (h *ruleConfigMCPHandler) tools() []mcpToolDefinition {
	tools := h.baseTools()
	// Paged reads sit right after get_unit_context, so the tool list reads in
	// workflow order.
	extra := []mcpToolDefinition{unitContextPartTool()}
	if h.stage == unitStageMerge {
		extra = append(extra, groupFindingsTool())
	}
	tools = slices.Insert(tools, 1, extra...)
	if h.job.scripts != nil {
		tools = append(tools, searchOperatorTool())
	}
	if h.job.develop != nil && h.stage != unitStageMerge {
		tools = append(tools, requestOperatorTool())
	}
	if h.writing() {
		tools = slices.DeleteFunc(tools, func(t mcpToolDefinition) bool {
			return !compiledTool(t.Name) && !(h.batched && t.Name == "get_group_findings")
		})
	}
	return slices.DeleteFunc(tools, func(t mcpToolDefinition) bool { return h.planLocks(t.Name) })
}

// processStepSchema 是一个加工步骤的参数结构，process_dataset 与组合算子共用。
func processStepSchema() body {
	return body{
		"type": "object",
		"properties": body{
			"op":      body{"type": "string", "enum": []string{"filter", "derive", "aggregate", "sort", "select", "limit", "join", "window", "compare_period", "pivot", "custom"}},
			"ruleRef": body{"type": "string", "description": "本步骤实现的润色后规则编号，一步实现多条时写作 L1、L2：计算、过滤规则与逻辑卡片中的展示规则填 L1…，样式卡片中的展示规则（category=display）填 S1…，设计思路要求的指标填 M1…；不对应具体规则的辅助步骤可留空"},
			"note":    body{"type": "string", "description": "可选：本步骤的业务说明"},
			"match":   body{"type": "string", "enum": []string{"all", "any"}, "description": "filter：条件同时满足（all，默认）或满足任一（any）"},
			"conditions": body{
				"type":        "array",
				"description": "filter：筛选条件",
				"items":       mcpConditionSchema(),
			},
			"field": body{"type": "string", "description": "derive：新字段名称（不可与已有字段重名）；pivot：其取值变为列的字段"},
			"expr":  body{"type": "string", "description": fmt.Sprintf("derive：算术表达式，只能得到数值，例如 round({实际金额} / {目标金额} * 100, 2)。至多 %d 字，更长时拆成多个 derive 步骤并引用中间字段；要得到文字时改用 cases", mcpExprMaxLength)},
			"cases": body{
				"type":        "array",
				"description": "derive：分类规则，按顺序取第一个命中的分支",
				"items": body{
					"type": "object",
					"properties": body{
						"when":  body{"type": "array", "items": mcpConditionSchema()},
						"match": body{"type": "string", "enum": []string{"all", "any"}},
						"value": body{"description": "命中时的取值；写成 \"{字段}\" 时取该字段的值"},
					},
					"required": []string{"when", "value"},
				},
			},
			"default": body{"description": "derive：所有分支都未命中时的取值"},
			"groupBy": body{"type": "array", "items": body{"type": "string"}, "description": "aggregate / pivot：分组字段"},
			"metrics": body{
				"type":        "array",
				"description": "aggregate：聚合指标；pivot：恰好一个，作为每个新列的取值",
				"items": body{
					"type": "object",
					"properties": body{
						"alias":       body{"type": "string"},
						"op":          body{"type": "string", "enum": []string{"count", "sum", "avg", "min", "max", "median", "count_distinct", "ratio_of_sums"}, "description": "median 为中位数（偶数个取中间两个的平均）"},
						"field":       body{"type": "string", "description": "统计字段；ratio_of_sums 为分子字段"},
						"denominator": body{"type": "string", "description": "ratio_of_sums：分母字段。结果 = sum(分子) / sum(分母) * scale，是分组的整体比率（不同于各行比率的平均）"},
						"scale":       body{"type": "number", "description": "ratio_of_sums：倍数，默认 1；百分比写 100"},
					},
					"required": []string{"op"},
				},
			},
			"partitionBy": body{"type": "array", "items": body{"type": "string"}, "description": "window：分区字段（省略为全部行一个分区）；compare_period：对象键字段（如渠道、门店），本期与基期按这些字段对应"},
			"windows": body{
				"type":        "array",
				"description": "window：窗口函数，每个生成一列，保留全部行",
				"items": body{
					"type": "object",
					"properties": body{
						"alias":  body{"type": "string", "description": "新列名称"},
						"fn":     body{"type": "string", "enum": []string{"row_number", "rank", "dense_rank", "cumsum", "lag", "lead", "share", "partition_sum", "partition_avg", "partition_min", "partition_max", "partition_count", "run_id", "run_length"}, "description": "row_number/rank/dense_rank：按 orderBy 在分区内的名次（rank 并列同名次、下一名次跳过，即 1、1、3；规则要求并列同名次时 orderBy 只写排名依据，不要加姓名、编码等区分并列的字段）；run_id/run_length：field 为 0/1 标记（先用 derive 写出，如 {负荷} / {容量} * 100 >= 80），按 orderBy 相邻且标记为 1 的行组成一段，run_id 为段号、run_length 为该段行数，标记为 0 的行两者为空，用于「连续 N 小时/期」：过滤 run_length 非空后按分区与 run_id 汇总即得每段的长度与起止；cumsum：累计和；lag/lead：前/后第 offset 行的 field；share：field 占分区合计的比例 * scale（默认 100）；partition_*：分区合计/平均/最小/最大/行数"},
						"field":  body{"type": "string"},
						"offset": body{"type": "integer", "minimum": 1, "description": "lag/lead：偏移行数，默认 1"},
						"scale":  body{"type": "number", "description": "share：倍数，默认 100（百分比）"},
					},
					"required": []string{"alias", "fn"},
				},
			},
			"period": body{"type": "string", "description": "compare_period：期间字段，取值如 2026-11、202611、2026年11月、2026-W48、2026Q3、2026、2026-11-30"},
			"mode":   body{"type": "string", "enum": []string{"mom", "yoy"}, "description": "compare_period：mom 与上一期比较（生成 <字段>_上期、<字段>_环比），yoy 与上年同期比较（生成 <字段>_同期、<字段>_同比）；变化率 = (本期-基期)/|基期|*100"},
			"orderBy": body{
				"type": "array",
				"items": body{
					"type": "object",
					"properties": body{
						"field":     body{"type": "string"},
						"direction": body{"type": "string", "enum": []string{"asc", "desc"}},
					},
					"required": []string{"field"},
				},
			},
			"fields": body{"type": "array", "items": body{"type": "string"}, "description": "select：保留的字段及顺序；join：要带入的对方字段（默认对方全部非键字段）；compare_period：要比较的数值字段"},
			"with":   body{"type": "string", "description": "join：要关联的数据集（d2… 或加工结果集 p2…，也可以是当前输入本身）"},
			"on": body{
				"type":        "array",
				"description": "join：关联键；left 为当前行字段，right 为对方字段（同名可省略）。right 须包含对方的唯一键（见 uniqueKey / uniqueKeys），缺少时补上字段、filter 到单一取值，或先 aggregate",
				"items": body{
					"type": "object",
					"properties": body{
						"left":  body{"type": "string"},
						"right": body{"type": "string"},
					},
					"required": []string{"left"},
				},
			},
			"operator": body{"type": "string", "description": "custom：自订算子编码，取自 get_unit_context 的 customOperators"},
			"version":  body{"type": "integer", "minimum": 1, "description": "custom：自订算子版本"},
			"args":     body{"type": "object", "description": "custom：按自订算子声明的参数名传值，可写 \"{param:编码}\""},
			"prefix":   body{"type": "string", "description": "join：带入字段的名称前缀，与已有字段重名时必填，例如 \"利润_\"；pivot：新列名前缀"},
			"how":      body{"type": "string", "enum": []string{"left", "inner"}, "description": "join：left（默认）保留未匹配的行并把带入字段置空；inner 丢弃未匹配的行"},
			"count":    body{"type": "integer", "minimum": 1, "description": "limit：保留前 N 行"},
		},
		"required": []string{"op"},
	}
}

// baseTools are the tools every stage of a unit analysis offers.
func (h *ruleConfigMCPHandler) baseTools() []mcpToolDefinition {
	return []mcpToolDefinition{
		{
			Name:        "get_unit_context",
			Description: "读取当前分析单元的设计思路、润色后的逻辑/样式规则、字段提示，以及授权数据集的元信息（行数、列定义和少量预览样例行）。",
			InputSchema: body{
				"type":                 "object",
				"properties":           body{},
				"additionalProperties": false,
			},
		},
		{
			Name:        "process_dataset",
			Description: "按润色后的计算、过滤与展示规则，对指定数据集（d1… 或已有加工结果集 p1…）按顺序执行声明式加工步骤，由服务端确定性计算并保存为新的加工结果集（p1、p2…）。每一行都保留与原始数据集行号的映射（_src），每一步记录输入/输出行数，便于核对加工是否正确。步骤类型：filter（conditions + match all/any）、derive（field + expr 算术表达式，或 field + cases/default 分类）、aggregate（groupBy + metrics）、sort（orderBy）、select（fields）、limit（count）、join（with + on，按键把另一个数据集的字段带入每一行，两侧来源行都记入血缘；可用于收入与利润两表合并、按父产业编码关联父节点等）、window（partitionBy + orderBy + windows：分区内名次、累计和、前后行取值、占比、分区合计，保留全部行）、compare_period（period + mode + partitionBy + fields：按期间格式自动找上一期或上年同期，生成基期值与变化率；先保留两期数据，比较后再筛选本期）、pivot（groupBy + field + 一个 metric：把字段取值变为列）。aggregate 与 pivot 的指标还支持 ratio_of_sums（denominator + scale）：分组整体比率 = sum(分子)/sum(分母)*scale，比率类指标汇总时用它，不要对各行比率求和或取平均。每一步用 ruleRef 标注所实现的逻辑规则编号（如 L1）。表达式中用 {字段} 引用字段、{param:参数编码} 引用本次参数值，支持 + - * / ( )、比较 > >= < <= == !=（成立为 1，否则为 0；字段与带引号的文本只能用 == / != 比较，如 {首亏判定} == \"年内首次亏损\"）、and/or/not、if(条件,a,b)、round(x,n)、abs(x)、pct(a,b)、growth(a,b)、min(…)、max(…)、range_min(i,j,v1,…,vn)/range_max(…)（取第 i 至 j 个值中的最小/最大，范围为空时结果为空）、days_between({开始},{结束})、hours_between({开始},{结束})、is_null(x)/is_not_null(x)（为空/非空时为 1，否则为 0）；null 表示空值（如 if({目标} == 0, null, {实际} / {目标})）；任一操作数为空或除以 0 时结果为空。filter 条件与 cases 的 when 除 field+op+value 外，也可写 {\"expr\": \"abs({当月利润}) > abs({同期利润})\"}。",
			InputSchema: body{
				"type": "object",
				"properties": body{
					"dataset":  body{"type": "string", "description": "输入数据集标识：授权数据集 d1…，或已有加工结果集 p1…。只加工一个数据集时填写"},
					"datasets": processBatchSchema(),
					"name":     body{"type": "string", "description": "加工结果集的业务名称，例如「本月已结案工单」"},
					"replaces": body{"type": "string", "description": "修正已有加工结果集时填写被替换的编号（如 p1）；被替换的结果集不再参与核验"},
					"steps": body{
						"type":        "array",
						"minItems":    1,
						"maxItems":    mcpProcessMaxSteps,
						"description": "按顺序执行的加工步骤",
						"items":       processStepSchema(),
					},
					"limit": body{"type": "integer", "minimum": 1, "maximum": mcpQueryMaxLimit, "description": "返回预览的行数（默认 50；数据集较多时默认 5，够核对即可，不必调大）；完整结果已保存，可用 query_dataset 分页读取"},
				},
				"required": []string{"steps"},
			},
		},
		{
			Name:        "compute",
			Description: "精确计算派生数字（占比、差额、增速、均值、单位换算等），由服务端用有理数计算，避免心算误差。请把需要的数字一次列全，一次可提交 100 项，后面的项可以引用前面的结果，不要逐个调用。表达式支持 + - * / ( )、round(x,n)、abs(x)、pct(a,b)=a/b*100、growth(a,b)=(a-b)/b*100；数字须原样取自本次加工结果集、查询结果、加工结果集或源数据的整列合计（比率、均值、编码等列除外），或之前的计算结果（以 {c1} 引用），只有 0–12 的整数与 10 的整数次幂可直接书写；有数字找不到出处时，一次报错会列出全部，整批修正后重新提交。结果编号为 c1、c2…，会登记为结论数字的合法出处。",
			InputSchema: body{
				"type": "object",
				"properties": body{
					"items": body{
						"type":     "array",
						"minItems": 1,
						"maxItems": computeMaxItems,
						"items": body{
							"type": "object",
							"properties": body{
								"label": body{"type": "string", "description": "这个数字的业务含义，例如「华东营收占比」"},
								"expr":  body{"type": "string", "description": "表达式，例如 pct(4231.5, 16008.54) 或 round({c1} / 10000, 2)"},
							},
							"required": []string{"label", "expr"},
						},
					},
				},
				"required": []string{"items"},
			},
		},
		{
			Name:        "verify_processing",
			Description: "核验当前加工是否正确（由平台确定性检查，不依赖模型判断）：每条计算、过滤、展示规则是否已由加工步骤（ruleRef）实现或已说明无需加工、ruleRef 是否有效、规则断言是否通过（断言在加工结果背后的原始数据行上检查，含条件符合、排除、完整纳入与独立重算合计），并提示结果为空或派生字段大量为空等异常。提交结论时平台会自动执行同样的核验，未通过将被退回。对确实无需加工的规则，在 waivers 中说明理由；category 为 calculation 的规则与 basis=field 的指标必须算出结果，豁免无效。",
			InputSchema: body{
				"type": "object",
				"properties": body{
					"waivers": body{
						"type":        "array",
						"description": "无需加工的规则（L1…、展示规则 S1…）及理由（例如该规则只约束结论表述，不涉及数据加工）。计算规则（category=calculation）与指标需求 M1… 至少要在一个数据集上实现，只能对其余数据集填写 datasetId 说明",
						"items": body{
							"type": "object",
							"properties": body{
								"ruleRef":   body{"type": "string"},
								"datasetId": body{"type": "string", "description": "规则在哪个数据集上无需加工（d1…）；留空表示该规则在所有适用数据集上都无需加工。已实现的数据集上断言仍会核对"},
								"reason":    body{"type": "string"},
							},
							"required": []string{"ruleRef", "reason"},
						},
					},
					"context": body{
						"type":                 "object",
						"description":          "表述核对所需的上下文取值（见 get_unit_context 中 polishedRules.statementContext），由你分析数据层级后填写，例如 {\"产业名称\": \"制冷\"}",
						"additionalProperties": body{"type": "string"},
					},
				},
			},
		},
		{
			Name:        "declare_assertions",
			Description: "仅用于 assertionSource 为 none（润色未生成断言）的逻辑规则：在加工该规则之前，先把规则要求写成可检查的断言，加工后平台按断言核对。已加工过的规则不能再声明。断言类型：rows_match（参与结果的每一行源数据都满足 conditions）、rows_exclude（参与结果的源数据都不满足 conditions）、covers（输入中满足 conditions 的源数据行都被纳入结果，不适用于取前 N）、total（结果字段 resultField 的合计 = 输入中满足 conditions 的源数据按 sourceField 求和，或 metric=count 时为行数；结果与源数据单位不同时用 divideBy 换算，如元→万元填 10000）。conditions 使用源数据集字段，取值可用 {param:编码}（核对时替换为本次参数值）与 {ctx:名称}（替换为 verify_processing/提交时 context 中提供的值）。",
			InputSchema: body{
				"type": "object",
				"properties": body{
					"ruleRef": body{"type": "string", "description": "逻辑规则编号（如 L1）"},
					"assertions": body{
						"type":     "array",
						"minItems": 1,
						"maxItems": engine.MaxCardAssertions,
						"items": body{
							"type": "object",
							"properties": body{
								"kind":        body{"type": "string", "enum": []string{engine.AssertionRowsMatch, engine.AssertionRowsExclude, engine.AssertionCovers, engine.AssertionTotal}},
								"datasetId":   body{"type": "string", "description": "适用的数据集（d1…）；留空表示规则适用的全部数据集"},
								"description": body{"type": "string", "description": "用业务语言说明这条断言检查什么"},
								"conditions":  body{"type": "array", "items": mcpFieldConditionSchema()},
								"match":       body{"type": "string", "enum": []string{"all", "any"}},
								"resultField": body{"type": "string", "description": "total：加工结果中的字段"},
								"sourceField": body{"type": "string", "description": "total：源数据集中用于独立重算求和的字段"},
								"metric":      body{"type": "string", "enum": []string{"sum", "count"}},
								"divideBy":    body{"type": "number", "exclusiveMinimum": 0, "description": "total 求和：源合计先除以该数再与结果合计比较，用于单位换算（源为元、结果为万元时填 10000）；单位相同时不填"},
							},
							"required": []string{"kind", "description"},
						},
					},
				},
				"required": []string{"ruleRef", "assertions"},
			},
		},
		{
			Name:        "query_dataset",
			Description: "对指定数据集在服务端执行确定性筛选、分组聚合（count/sum/avg/min/max/count_distinct）、排序、分页或抽样查询，返回精确数值与 1-based _row 行号用于证据引用。",
			InputSchema: body{
				"type": "object",
				"properties": body{
					"dataset": body{"type": "string", "description": "数据集标识，例如 d1、datasetId、数据集名称，或加工结果集 p1"},
					"filters": body{
						"type":  "array",
						"items": mcpConditionSchema(),
					},
					"groupBy": body{"type": "array", "items": body{"type": "string"}},
					"metrics": body{
						"type": "array",
						"items": body{
							"type": "object",
							"properties": body{
								"alias": body{"type": "string"},
								"op":    body{"type": "string", "enum": []string{"count", "sum", "avg", "min", "max", "median", "count_distinct"}},
								"field": body{"type": "string"},
							},
							"required": []string{"op"},
						},
					},
					"orderBy": body{
						"type": "array",
						"items": body{
							"type": "object",
							"properties": body{
								"field":     body{"type": "string"},
								"direction": body{"type": "string", "enum": []string{"asc", "desc"}},
							},
							"required": []string{"field"},
						},
					},
					"select": body{"type": "array", "items": body{"type": "string"}},
					"limit":  body{"type": "integer", "minimum": 1, "maximum": mcpQueryMaxLimit},
					"offset": body{"type": "integer", "minimum": 0},
					"sample": body{"type": "integer", "minimum": 1, "maximum": mcpQueryMaxLimit},
				},
				"required": []string{"dataset"},
			},
		},
		{
			Name:        "submit_unit_conclusion",
			Description: "verify_processing 返回 verifiedBrief 且与任务一致时，按其 submit 参数引用经核对的终表简报，不必重复查询、计算和手写表格。其他情况自行撰写。" + conclusionEvidenceGuide + "提交结构化分析单元结论：首次提交须给出 title、sections、references；被退回后只用 edits 提交要改的部分。designMarkdown 是对结论排版、思路与内容的设计，不改变规则定义的数据加工；结论须用查数结果自行撰写，不能原样复述设计思路；板块须严格遵守 structureRequirement：设计思路写明要哪些内容时只输出这些，多出或缺少板块会被退回；只给出方向时由你组织；样式规则负责视觉样式与重点强调。正文、标题与表格单元格均支持安全白名单行内 HTML（如 <span class=\"badge critical\">高危</span>、<span style=\"color:#d93025;font-weight:bold\">77.77%</span>、<strong>重点</strong>、<em>斜体</em>），统一使用简体中文输出。",
			InputSchema: body{
				"type": "object",
				"properties": body{
					"verifiedResult": body{"type": "string", "description": "仅在 verify_processing 已给出 verifiedBrief 时可用，引用本次有效的结果集 id。"},
					"title":          body{"type": "string", "description": "简体中文结论标题（可含安全行内 HTML 样式）"},
					"sections": body{
						"type":        "array",
						"description": "按 structureRequirement 组织的板块列表；items、columns 与 rows 单元格支持安全白名单行内 HTML",
						"items": body{
							"type": "object",
							"properties": body{
								"heading":     body{"type": "string", "description": sectionHeadingGuide},
								"designBasis": body{"type": "string", "description": "要求这个板块的设计思路原文片段（逐字摘录，或所对应的展示标题）；structureRequirement 要求时必填，仅供核对，不展示"},
								"layout":      body{"type": "string", "enum": []string{"paragraphs", "bullets", "table"}},
								"items":       body{"type": "array", "items": body{"type": "string"}},
								"columns":     body{"type": "array", "items": body{"type": "string"}},
								"rows":        body{"type": "array", "items": body{"type": "array", "items": body{"type": "string"}}},
							},
							"required": []string{"layout"},
						},
					},
					"edits": submissionEditsSchema(),
					"references": body{
						"type": "array",
						"items": body{
							"type": "object",
							"properties": body{
								"dataset": body{"type": "string", "description": "数据集标识（如 d1）"},
								"row":     body{"type": "integer", "minimum": 1, "description": "1-based 行号"},
							},
							"required": []string{"dataset", "row"},
						},
					},
					"tones": body{
						"type":                 "object",
						"additionalProperties": body{"type": "string", "enum": []string{"emphasis", "info", "warning", "critical", "met", "below"}},
					},
					"context": body{
						"type":                 "object",
						"description":          "表述核对所需的上下文取值（见 get_unit_context 中 polishedRules.statementContext），由你分析数据层级后填写，例如 {\"产业名称\": \"制冷\"}",
						"additionalProperties": body{"type": "string"},
					},
					"recomputeDisputes": body{
						"type":        "array",
						"description": "仅在提交被独立重算退回后使用：对核对后仍确认正确的数字，按重算编号（如 R3）写明依据的规则与理由；有争议的数字照常交付并标记为有争议",
						"items": body{
							"type": "object",
							"properties": body{
								"claim":  body{"type": "string", "description": "独立重算反馈中的编号，如 R3"},
								"reason": body{"type": "string", "description": "依据的规则编号与口径说明"},
							},
							"required": []string{"claim", "reason"},
						},
					},
				},
				// 三项始终必填，保证首次提交完整。局部修改时后两项填空数组，表示沿用上次的内容。
				"required": []string{"title", "sections", "references"},
			},
		},
	}
}

func (h *ruleConfigMCPHandler) call(ctx context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	return h.countServed(name, h.dispatch(ctx, name, rawArgs))
}

// dispatch 按工具名称执行一次调用。
func (h *ruleConfigMCPHandler) dispatch(ctx context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	if h.planLocks(name) {
		return mcpToolError(body{"error": "加工方案已通过核验并采用，本次会话不再加工：请直接使用已有结果，另需汇总或换算时用 query_dataset 与 compute。"})
	}
	if h.writing() && !compiledTool(name) && !(h.batched && name == "get_group_findings") {
		return mcpToolError(body{"error": "数据已加工完成，本次不提供 " + name})
	}
	switch name {
	case "get_unit_context":
		return h.getUnitContext()
	case "process_dataset":
		return h.processDatasets(rawArgs)
	case "search_operators":
		return h.searchOperators(rawArgs)
	case "request_operator":
		return h.requestOperator(ctx, rawArgs)
	case "declare_assertions":
		return h.declareAssertions(rawArgs)
	case "verify_processing":
		return h.verifyProcessing(rawArgs)
	case "compute":
		return h.compute(rawArgs)
	case "query_dataset":
		return h.queryDataset(rawArgs)
	case "get_unit_context_part":
		return h.getUnitContextPart(rawArgs)
	case "get_group_findings":
		if h.stage != unitStageMerge {
			return mcpToolError(body{"error": "unknown tool: " + name})
		}
		return h.getGroupFindings(rawArgs)
	case "submit_unit_conclusion":
		return h.submitUnitConclusion(ctx, rawArgs)
	default:
		return mcpToolError(body{"error": "unknown tool: " + name})
	}
}

// getUnitContext 返回单元上下文，过大时分层返回。
func (h *ruleConfigMCPHandler) getUnitContext() mcpToolResult {
	return mcpToolOK(h.withPlanResults(h.unitContext()))
}

// unitContext 组装单元上下文的完整内容。
func (h *ruleConfigMCPHandler) unitContext() body {
	job := h.job
	effectiveDesign := unitDesignOrDefault(job.design)
	isDefault := strings.TrimSpace(job.design) == ""
	structureReq, expectedSections, sectionSpecs := designStructureRequirement(job.design)

	polished := h.effectivePolishedRules()
	datasets := make([]body, 0, len(job.inputs))
	keyed := false
	for _, ds := range h.stageInputs() {
		cols := make([]body, 0, len(ds.Columns))
		for _, c := range ds.Columns {
			cols = append(cols, columnContext(c))
		}
		sampleCount := min(len(ds.Rows), mcpContextSampleRowLimit)
		if job.compiled || h.stage == unitStageBatch {
			sampleCount = min(len(ds.Rows), compiledContextRowLimit)
		}
		samples := make([]body, 0, sampleCount)
		for i := 0; i < sampleCount; i++ {
			row := body{"_row": i + 1}
			for k, v := range ds.Rows[i] {
				row[k] = transportScalar(v)
			}
			samples = append(samples, row)
		}
		entry := body{
			"id":         ds.ID,
			"datasetId":  ds.Dataset,
			"name":       ds.Name,
			"rowCount":   len(ds.Rows),
			"partial":    ds.Partial,
			"columns":    cols,
			"sampleRows": samples,
		}
		if ds.keys.locked {
			entry["uniqueKey"] = ds.key
			keyed = true
		}
		if aliases := job.aliasesOf(ds.ID); len(aliases) > 0 {
			entry["aliases"] = aliases
		}
		datasets = append(datasets, entry)
	}

	payload := body{
		"title":             job.title,
		"designMarkdown":    effectiveDesign,
		"calculationNotice": calculationNotice,
		"measurementNotice": measurementNotice,
		"defaultDesign":     isDefault,
		"missingDatasets":   job.missing,
		"polishedRules":     polished,
		"datasets":          datasets,
		"parameters":        job.params,
	}
	if rules := h.datasetRules(); len(rules) > 1 && !job.compiled {
		payload["datasetRules"] = rules
		payload["datasetRulesNotice"] = "datasetRules 是平台按规则适用范围给出的数据集对照表：id 为数据集编号，name 为实际名称，rules 为适用的规则与指标编号。设计思路或规则文字中的数据集名称、数量与此表不一致时以此表为准，不要逐个查询数据集来猜测对应关系；加工与声明断言时，数据集和 ruleRef 按此表填写。"
	}
	if len(job.folded) > 0 {
		payload["aliasesNotice"] = foldedNotice
	}
	if len(job.scopeNotes) > 0 {
		payload["ruleScopeNotice"] = "平台按规则文字要求的口径调整了部分规则的适用数据集（" + strings.Join(job.scopeNotes, "") + "）。判定与取数请按调整后的数据集进行，不要再用原数据集上的字段名推测口径。"
	}
	if mentions := h.datasetMentionEntries(); len(mentions) > 0 && !job.compiled {
		payload["datasetMentions"] = mentions
		payload["datasetMentionsNotice"] = "datasetMentions 是润色时核对过的数据集写法：设计思路或规则文字中的 text 指 datasets 列出的全部数据集，直接按此取数，不要另行猜测。规则适用哪些数据集仍以 datasetRules 为准。"
	}
	if keyed {
		payload["uniqueKeyNotice"] = "uniqueKey 是平台在编排前锁定的唯一键：fields 合起来只对应一行，source=none 表示没有。join 的 on 必须包含对方的唯一键，compare_period 的 partitionBy 加 period 必须包含当前数据的唯一键；本次数据没有重复不代表以后不会重复。缺少的字段优先加入关联键，或按规则 filter 到单一取值；规则允许合并这些维度时才先 aggregate。process_dataset 返回的 uniqueKeys 是结果集可用的唯一键。"
	}
	if len(job.params) > 0 {
		payload["parameterNotice"] = "parameters 是本次请求生效的参数值（source=input 为调用方传入，default 为参数默认值）。规则提到的“当前产业”“分析月份”等以此为准：在 process_dataset / query_dataset 的条件值中写 \"{param:编码}\"，在表达式与 compute 中写 {param:编码}；日期类参数可用 {param:编码.year}、{param:编码.month}、{param:编码.day} 取年、月、日，{param:编码.prev_month}、{param:编码.prev_year} 取上一个月、去年同期（格式与参数值相同），环比、同比与「上月有本月无」类规则用它筛选基期。"
	}
	if len(job.missing) > 0 {
		payload["missingDatasetNotice"] = "本次未纳入的数据集：" + strings.Join(job.missing, "、") + "。结论只依据已纳入的数据集，不要推测缺失数据；涉及这些数据时在相关正文中简短说明缺口即可。"
	}
	if cards, total := h.suggestedOperators(); total > 0 && !job.compiled {
		if total > len(cards) {
			payload["customOperatorPaging"] = fmt.Sprintf("共有 %d 个可用算子，这里只列出与规则最相关的 %d 个；没有合适的请用 search_operators 按处理方式检索。", total, len(cards))
		}
		payload["customOperators"] = cards
		payload["customOperatorNotice"] = "customOperators 是已发布的自订算子。看 category 与 description 判断用途，看 parameters 判断当前数据是否有需要的字段（type 为 field 的参数填字段名称），看 output 判断结果是否就是规则要的；都符合时把 step 写入 process_dataset 的 steps，并将 args 换成当前数据集与规则的取值。算子接收当前全部行并返回新的全部行。composite 为 true 的是把多个步骤封装好的组合算子：一条或相邻几条规则的整体要求与它的 description、output 一致时优先调用它，一步完成，ruleRef 写它实现的全部规则编号，不要再用内置步骤重写；其余自订算子只在内置步骤无法表达时使用。"
	}
	if job.compiled {
		payload["dataStage"] = "compiled"
		payload["dataNotice"] = compiledNotice
	}
	if requiresYuan(job.unitTexts()...) {
		payload["amountUnit"] = yuanNotice
	}
	if structureReq != "" {
		payload["structureRequirement"] = structureReq
	}
	if len(expectedSections) > 0 {
		payload["expectedSections"] = expectedSections
		payload["sectionRequirements"] = sectionSpecs
	}
	if h.job.orchestrating && h.job.design == "" && h.stage == unitStageSingle {
		payload["deliveryNotice"] = "完成加工后先 verify_processing。如果返回 verifiedBrief 且已覆盖要求，直接按其 submit 调用 submit_unit_conclusion。比较、并列、合计和终表由平台按相同证据编排，不要重复编写。"
	}
	return h.resumeContext(h.repairContext(h.incrementalContext(h.stageContext(payload))))
}

// ruleOptimization returns the rules this run applies: the polish result
// when present, otherwise the enabled drafts as one card each.
func (h *ruleConfigMCPHandler) ruleOptimization() engine.RuleOptimization {
	job := h.job
	if job.optimization != nil && len(job.optimization.LogicCards)+len(job.optimization.StyleCards)+len(job.optimization.Metrics) > 0 {
		return *job.optimization
	}
	return draftRuleOptimization(ruleDrafts{Logic: job.logic, Style: job.style})
}

// datasetRules 列出每个数据集的编号、实际名称与适用规则，使智能体不必通过查询来猜测规则对应哪些数据集。
// 规则与指标取自本阶段实际处理的卡片，分组阶段只列本组规则。
func (h *ruleConfigMCPHandler) datasetRules() []body {
	refs := h.chainCardRefs()
	rules := map[string][]string{}
	listed := map[string]bool{}
	for _, ref := range refs {
		listed[ref.ID] = true
		for _, id := range ref.Datasets {
			rules[id] = append(rules[id], ref.ID)
		}
	}
	// 只影响结论样式的规则不进入加工链路，同样注明适用的数据集。
	if h.stage != unitStageGroup {
		for i, card := range h.ruleOptimization().StyleCards {
			ref := "S" + strconv.Itoa(i+1)
			if listed[ref] {
				continue
			}
			for _, id := range h.cardDatasets(card) {
				rules[id] = append(rules[id], ref)
			}
		}
	}
	inputs := h.stageInputs()
	out := make([]body, 0, len(inputs))
	for _, in := range inputs {
		out = append(out, body{"id": in.ID, "name": in.Name, "rules": append([]string{}, rules[in.ID]...)})
	}
	return out
}

// datasetLabels 把数据集编号写成「编号（名称）」，供报错时直接指出可用的数据集。
func (h *ruleConfigMCPHandler) datasetLabels(ids []string) string {
	labels := make([]string, 0, len(ids))
	for _, id := range ids {
		if in, ok := h.resolveDataset(id); ok && in.Name != "" {
			id += "（" + in.Name + "）"
		}
		labels = append(labels, id)
	}
	return strings.Join(labels, "、")
}

// cardDatasets maps a card's dataset scope to the agent's dataset ids (d1…).
func (h *ruleConfigMCPHandler) cardDatasets(card engine.RuleCard) []string {
	var ids []string
	for scope, id := range h.job.ids {
		if card.AppliesToDataset(scope) {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b string) int { return datasetOrdinal(a) - datasetOrdinal(b) })
	return slices.Compact(ids) // 合并的数据集共用一个编号
}

// mapForeignRefs rewrites {数据集ID:字段} references of a statement
// expression from the rule's dataset scopes to the agent's ids (d1…); an
// unknown scope is left as is and the check reports it as unchecked. A
// reference to the expression's own dataset (own, a d-id) is an ordinary
// field and becomes {字段}: the polisher sometimes qualifies fields of the
// dataset a value already names.
func (h *ruleConfigMCPHandler) mapForeignRefs(expr, own string) string {
	return foreignFieldRef.ReplaceAllStringFunc(expr, func(m string) string {
		sub := foreignFieldRef.FindStringSubmatch(m)
		if id, ok := h.job.ids[strings.TrimSpace(sub[1])]; ok {
			if id == own {
				return "{" + sub[2] + "}"
			}
			return "{" + id + ":" + sub[2] + "}"
		}
		return m
	})
}

// logicCardRefs numbers the logic cards L1, L2… and attaches their
// assertions with dataset scopes mapped to d-ids: the polisher's when the card
// has any, otherwise those the agent declared before processing.
func (h *ruleConfigMCPHandler) logicCardRefs() []logicCardRef {
	opt := h.ruleOptimization()
	out := make([]logicCardRef, 0, len(opt.LogicCards))
	for i, card := range opt.LogicCards {
		ref := logicCardRef{ID: "L" + strconv.Itoa(i+1), Card: card, Datasets: h.cardDatasets(card)}
		for _, a := range card.Assertions {
			if a.DatasetID != "" {
				id, ok := h.job.ids[a.DatasetID]
				if !ok {
					continue
				}
				a.DatasetID = id
			}
			ref.Assertions = append(ref.Assertions, a)
		}
		for _, st := range card.Statements {
			id, ok := h.job.ids[st.DatasetID]
			if !ok {
				continue
			}
			st.DatasetID = id
			// Values that take their figure from another dataset: map it too
			// (an unmapped one is left as is and reported as unchecked), and
			// so are {数据集ID:字段} references in the expressions.
			st.When = h.mapForeignRefs(st.When, id)
			st.Values = slices.Clone(st.Values)
			for k, v := range st.Values {
				own := id
				if v.DatasetID != "" {
					if vid, ok := h.job.ids[v.DatasetID]; ok {
						st.Values[k].DatasetID = vid
						own = vid
					}
				}
				st.Values[k].Expr = h.mapForeignRefs(v.Expr, own)
			}
			ref.Statements = append(ref.Statements, st)
		}
		ref.Assertions = distinctChecks(h.job, ref.Assertions, func(a engine.RuleAssertion) any { a.ID = ""; return a })
		ref.Statements = distinctChecks(h.job, ref.Statements, func(st engine.StatementAssertion) any { st.ID = ""; return st })
		if len(ref.Statements) > 0 {
			ref.StatementSource = "polish"
		}
		if len(ref.Assertions) > 0 {
			ref.AssertionSource = "polish"
		} else {
			h.mu.Lock()
			declared := slices.Clone(h.declared[ref.ID])
			h.mu.Unlock()
			if len(declared) > 0 {
				ref.Assertions, ref.AssertionSource = declared, "agent"
			}
		}
		out = append(out, ref)
	}
	return out
}

// effectivePolishedRules is the polishedRules payload of get_unit_context.
// Each card gets a stable id (L1, L2… for logic, S1, S2… for style) that
// process_dataset steps cite as ruleRef; logic cards also list the assertions
// verify_processing will check. A group stage sees only the logic cards it
// is responsible for and no style cards (style is applied by the merge stage).
func (h *ruleConfigMCPHandler) effectivePolishedRules() body {
	opt := h.ruleOptimization()
	logic := h.logicCardEntries()
	style := h.styleCardEntries()
	notes := make([]body, 0, len(opt.FieldNotes))
	for _, n := range opt.FieldNotes {
		notes = append(notes, body{"datasetIds": n.DatasetIDs, "message": n.Message})
	}
	out := body{
		"summary":    opt.Summary,
		"logicCards": logic,
		"styleCards": style,
		"fieldNotes": notes,
	}
	if metrics := h.metricEntries(); len(metrics) > 0 {
		out["metrics"] = metrics
	}
	if len(opt.StatementContext) > 0 {
		out["statementContext"] = opt.StatementContext
	}
	return out
}

// logicCardEntries returns the full get_unit_context entry of every logic
// card this stage works on (all of them outside group stages).
func (h *ruleConfigMCPHandler) logicCardEntries() []body {
	refs := h.scopedCardRefs()
	out := make([]body, 0, len(refs))
	for _, ref := range refs {
		out = append(out, h.logicCardEntry(ref))
	}
	return out
}

// logicCardEntry is one logic card as get_unit_context shows it: id, title,
// instruction, dataset scope, and the assertions and statements checked
// against the processing and the conclusion.
func (h *ruleConfigMCPHandler) logicCardEntry(ref logicCardRef) body {
	entry := h.scopedEntry(body{"id": ref.ID, "title": ref.Card.Title, "instruction": ref.Card.Instruction}, ref.Datasets)
	if len(ref.Assertions) > 0 {
		checks := make([]body, 0, len(ref.Assertions))
		for _, a := range ref.Assertions {
			check := body{"id": a.ID, "kind": a.Kind, "description": a.Description}
			if a.DatasetID != "" {
				check["dataset"] = a.DatasetID
			}
			checks = append(checks, check)
		}
		entry["assertions"] = checks
		entry["assertionSource"] = ref.AssertionSource
	} else if h.reviewedWithoutChecks(ref) || h.datasets != nil && ref.AssertionSource == "polish" {
		entry["assertionSource"] = "reviewed"
	} else {
		entry["assertionSource"] = "none"
	}
	if len(ref.Statements) > 0 {
		checks := make([]body, 0, len(ref.Statements))
		for _, st := range ref.Statements {
			names := make([]string, 0, len(st.Objects))
			for _, o := range st.Objects {
				names = append(names, o.Name)
			}
			checks = append(checks, body{"id": st.ID, "kind": st.Kind, "description": st.Description, "dataset": st.DatasetID, "objects": names})
		}
		entry["statements"] = checks
	}
	h.cardKind(entry, ref.Card)
	return entry
}

// cardKind 在单元上下文的卡片中注明规则类别；样式渲染规则另附结构化条件样式（数据集换成 d1… 编号），
// 结论中的表格须按它标注，提交时由平台核对。
func (h *ruleConfigMCPHandler) cardKind(entry body, card engine.RuleCard) {
	if card.Category != "" {
		entry["category"] = card.Category
	}
	if !card.Rendered() {
		return
	}
	renders := make([]body, 0, len(card.Renders))
	for _, r := range card.Renders {
		item := body{"target": r.Target, "conditions": r.Conditions, "description": r.Description}
		if r.Match != "" {
			item["match"] = r.Match
		}
		if r.Field != "" {
			item["field"] = r.Field
		}
		if r.Color != "" {
			item["color"] = r.Color
			item["css"] = "color:" + engine.RenderColors[r.Color]
		}
		if r.Bold {
			item["bold"] = true
		}
		if r.Badge != "" {
			item["badge"] = r.Badge
		}
		if id, ok := h.job.ids[r.DatasetID]; ok {
			item["dataset"] = id
		}
		renders = append(renders, item)
	}
	entry["renders"] = renders
}

// renderAliases 把每个字段名映射到结论表头可能使用的名称（字段名与业务标签）。
func (h *ruleConfigMCPHandler) renderAliases() map[string][]string {
	out := map[string][]string{}
	for _, in := range h.job.inputs {
		for _, c := range in.Columns {
			if c.Field != "" {
				out[c.Field] = append(out[c.Field], c.Label)
			}
		}
	}
	return out
}

// styleCardEntries returns the style cards (S1, S2…). A group split by rules
// sees none; one split by datasets sees the display rules of its datasets,
// which belong in the processing it does.
func (h *ruleConfigMCPHandler) styleCardEntries() []body {
	if h.stage == unitStageGroup && h.datasets == nil {
		return []body{}
	}
	opt := h.ruleOptimization()
	out := make([]body, 0, len(opt.StyleCards))
	for i, card := range opt.StyleCards {
		ids := h.ownDatasets(h.cardDatasets(card))
		if h.datasets != nil && (card.Category != engine.CardDisplay || len(ids) == 0) {
			continue
		}
		entry := h.scopedEntry(body{"id": "S" + strconv.Itoa(i+1), "title": card.Title, "instruction": card.Instruction}, ids)
		h.cardKind(entry, card)
		out = append(out, entry)
	}
	return out
}

// scopedEntry adds the dataset ids a card applies to, when it does not apply
// to every dataset of the unit.
func (h *ruleConfigMCPHandler) scopedEntry(entry body, ids []string) body {
	if len(ids) > 0 && len(ids) < len(h.job.inputs) {
		entry["datasets"] = ids
	}
	return entry
}

func (h *ruleConfigMCPHandler) resolveDataset(selector string) (conclusionDatasetInput, bool) {
	selector = strings.TrimSpace(selector)
	h.mu.Lock()
	for _, p := range h.processed {
		if strings.EqualFold(p.ID, selector) {
			h.mu.Unlock()
			return p.asInput(), true
		}
	}
	h.mu.Unlock()
	for _, ds := range h.job.inputs {
		if ds.ID == selector || ds.Dataset == selector || ds.Name == selector {
			return ds, true
		}
	}
	for _, ds := range h.job.inputs {
		if strings.EqualFold(ds.ID, selector) || strings.EqualFold(ds.Dataset, selector) || strings.EqualFold(ds.Name, selector) {
			return ds, true
		}
	}
	// 设计思路或规则写的是被合并的数据集时，使用代表它的数据集。
	if into := h.job.foldedInto(selector); into != "" {
		return h.resolveDataset(into)
	}
	return conclusionDatasetInput{}, false
}

// processDataset runs process_dataset: it executes the declared steps on an
// authorized or processed dataset and stores the result as the next p-id.
func (h *ruleConfigMCPHandler) processDataset(rawArgs json.RawMessage) mcpToolResult {
	var args mcpProcessDatasetArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return mcpToolError(body{"error": "invalid process_dataset arguments: " + err.Error()})
	}
	// 在保留原参数表达式的阶段阻止将样本分母冻结进可发布链路。只退回当前加工步骤。
	if h.job.orchestrating && frozenShare(args.Steps, h.job.unitTexts()) {
		return mcpToolError(body{"error": "占比分母不可写死为本次总数。请先用 window 计算动态合计，再 derive 引用合计字段；仅用于结论的比例可通过查询计算。"})
	}
	// 只拦截新的加工，不影响已发布链路的重放。
	if problem := constantRatio(args.Steps); problem != "" {
		return mcpToolError(body{"error": problem})
	}
	limit := h.previewLimit()
	if args.Limit != nil {
		if *args.Limit < 1 || *args.Limit > mcpQueryMaxLimit {
			return mcpToolError(body{"error": fmt.Sprintf("limit must be between 1 and %d", mcpQueryMaxLimit)})
		}
		limit = *args.Limit
	}
	input, ok := h.resolveDataset(args.Dataset)
	if !ok {
		return mcpToolError(body{"error": fmt.Sprintf("unknown dataset %q; available: %s", args.Dataset, strings.Join(h.datasetChoices(), ", "))})
	}
	// 已经算出的必需指标不能在排序后的最终投影中消失，另做一份未排序的明细也不能补足本表。
	if h.job.orchestrating {
		var upstream []string
		if input.lineageSource != "" {
			for _, c := range input.Columns {
				upstream = append(upstream, c.Field)
			}
		}
		if name := droppedDisplayMetric(args.Steps, h.job.optimization, upstream); name != "" {
			return mcpToolError(body{"error": "最后一步 select 漏掉了本表展示规则明确要求的「" + name + "」。保留已计算的该列及原排序，修正本次选列后重交，无需另做汇总。"})
		}
	}
	key := h.requestKey(input, args)
	if key != "" {
		unlock := h.reuse.lockCall(key)
		defer unlock()
		if prior := h.previous(key, strings.TrimSpace(args.Replaces)); prior != nil {
			return h.processResponse(prior, limit, nil, true)
		}
	}
	if err := substituteParamSteps(args.Steps, h.job.params); err != nil {
		return mcpToolError(body{"error": err.Error()})
	}
	// Quota and replacement rules are checked before the (possibly costly)
	// processing and again, atomically, when the result is stored: group
	// stages run concurrently and share the processed datasets.
	h.mu.Lock()
	replaced, quotaErr := h.processQuota(args.Replaces)
	count := len(h.processed)
	h.mu.Unlock()
	if quotaErr != "" {
		return mcpToolError(body{"error": quotaErr})
	}
	if replaced != nil {
		args.Replaces = replaced.ID
	}
	if err := h.job.scripts.bind(args.Steps); err != nil {
		return mcpToolError(body{"error": err.Error()})
	}
	var reuse *processReuse
	if h.job.orchestrating || h.independent {
		reuse = &h.reuse
	}
	args.ctx = h.job.ctx
	result, err := executeProcessPlan(nextProcessedID(count), input, args, h.resolveDataset, reuse)
	if err != nil {
		return mcpToolError(body{"error": err.Error() + h.existingFieldSource(input.ID, err)})
	}
	// 只执行原计划和候选计划各一次。采用已比对的实例，保证保存的正是核验过的行。
	var composed []string
	if raw, names := h.job.scripts.useComposites(rawArgs); len(names) > 0 && !usesScript(args.Steps) {
		alternative := mcpProcessDatasetArgs{ctx: h.job.ctx}
		if json.Unmarshal(raw, &alternative) == nil && substituteParamSteps(alternative.Steps, h.job.params) == nil && h.job.scripts.bind(alternative.Steps) == nil {
			candidate, e := executeMCPProcessWith(result.ID, input, alternative, h.resolveDataset)
			if e == nil && equivalentProcessing(result, candidate) {
				// 两份结果逐行相同，沿用由内置步骤推出的唯一键。
				candidate.keys = result.keys
				result, args, rawArgs, composed = candidate, alternative, raw, names
			}
		}
	}
	result.requestKey = key
	result.overall = overallValues(input, args, result)
	result.Call = slices.Clone(rawArgs)
	result.Metamorphic = metamorphicCheck(input, args, h.resolveDataset, result)
	h.mu.Lock()
	replaced, quotaErr = h.processQuota(args.Replaces)
	if quotaErr != "" {
		h.mu.Unlock()
		return mcpToolError(body{"error": quotaErr})
	}
	result.ID = nextProcessedID(len(h.processed))
	h.processed = append(h.processed, result)
	h.offered = ""
	if h.owners == nil {
		h.owners = map[string]int{}
	}
	h.owners[result.ID] = h.group
	var lost []string
	if replaced != nil {
		lost = h.supersede(replaced, result)
	}
	h.mu.Unlock()
	return h.processResponse(result, limit, composed, false, lost...)
}

// processResponse 复用结果时仍按本次查询行数返回，并重新检查当前规则的不变量与警告。lost 是取代旧结果后失去实现的规则。
func (h *ruleConfigMCPHandler) processResponse(result *processedDataset, limit int, composed []string, reused bool, lost ...string) mcpToolResult {
	resp := processedDatasetResponse(result, limit)
	h.compactResult(resp)
	if notice := emptyJoinNotice(result); notice != "" {
		resp["emptyJoin"] = notice
	}
	if reused {
		resp["reused"] = true
		resp["notice"] = "这些步骤与 " + result.ID + " 完全相同，平台直接沿用该结果，没有新建结果集。若核验未通过，请按失败说明改变步骤，不要重复提交相同的加工。"
	}

	if len(lost) > 0 {
		resp["lostRules"] = lostRulesNotice(result.Replaces, result.ID, lost)
	}
	if keys := keyContext(result.keys); keys != nil {
		resp["uniqueKeys"] = keys
	}
	if overall := overallContext(result.asInput()); overall != nil {
		resp["overall"] = overall
	}
	if result.selection != "" {
		resp["selection"] = selectionNotice(result.selection)
	}
	if len(composed) > 0 {
		resp["composed"] = "与组合算子「" + strings.Join(composed, "」「") + "」相同的内置步骤已由平台换成该算子，结果逐行一致，无需重新加工。"
	}
	// Invariants are checked on every processed dataset as it is made, so
	// the agent sees a double count or a summed rate at once instead of at
	// verify_processing or submission (where they are checked again).
	if issues := h.immediateInvariants(result); issues != nil {
		resp["invariants"] = issues
	}
	if len(result.Metamorphic) > 0 {
		resp["metamorphic"] = body{"notice": "蜕变测试：把输入换序、加入无关行或整体缩放后重新加工，结果不符合应有的关系。请确认并修正（用 replaces 替换该结果集）。", "findings": result.Metamorphic}
	}
	return mcpToolOK(resp)
}

// immediateInvariants runs the processing invariants on one new processed
// dataset and returns its failures and warnings (nil when there are none).
func (h *ruleConfigMCPHandler) immediateInvariants(p *processedDataset) body {
	src, ok := h.resolveDataset(p.Source)
	if !ok {
		return nil
	}
	var report verificationReport
	checkProcessingInvariants(p, src, &report)
	report.Failures = append(report.Failures, h.pinnedIssues(p.ID)...)
	if len(report.Failures) == 0 && len(report.Warnings) == 0 {
		return nil
	}
	out := body{"notice": "通用不变量检查发现问题：failures 必须修正（用 process_dataset 重新加工并以 replaces 指明被替换的结果集），否则核验与提交会被退回；warnings 请确认是否符合规则。"}
	if len(report.Failures) > 0 {
		out["failures"] = report.Failures
	}
	if len(report.Warnings) > 0 {
		out["warnings"] = report.Warnings
	}
	return out
}

// datasetChoices lists the dataset ids the agent may address, for errors.
func (h *ruleConfigMCPHandler) datasetChoices() []string {
	out := make([]string, 0, len(h.job.inputs))
	for _, item := range h.job.inputs {
		out = append(out, fmt.Sprintf("%s (%s)", item.ID, item.Name))
	}
	h.mu.Lock()
	for _, p := range h.processed {
		out = append(out, fmt.Sprintf("%s (%s)", p.ID, p.Name))
	}
	h.mu.Unlock()
	return out
}

// processedSummaries returns the bounded views of every processed dataset. A
// preview job (fullRows) keeps all rows of the datasets in use, within the
// per-dataset and total preview limits; every other view stays a short sample.
func (h *ruleConfigMCPHandler) processedSummaries() []processedDatasetSummary {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.processed) == 0 {
		return nil
	}
	out := make([]processedDatasetSummary, 0, len(h.processed))
	remaining := previewProcessedTotalRowLimit
	for _, p := range h.processed {
		limit := processedSummaryRowLimit
		if h.job.fullRows && p.SupersededBy == "" {
			limit = max(limit, min(previewProcessedRowLimit, remaining))
			remaining -= min(limit, len(p.Rows))
		}
		summary := p.summary(limit)
		if h.job.fullRows {
			summary.Call = p.Call
		}
		out = append(out, summary)
	}
	// 留下完整的原始执行记录。前缀只在预览摘要标记为已替换，避免单独发布和再次重放它。
	replaced := limitPrefixes(out)
	for i := range out {
		if finalID, ok := replaced[out[i].ID]; ok {
			out[i].SupersededBy = finalID
		}
	}
	for id, keeper := range unrequestedOutputs(out, strings.Join(h.job.unitTexts(), "\n")) {
		for i := range out {
			if out[i].ID == id {
				out[i].SupersededBy = keeper
			}
		}
	}
	return out
}

// chainInputs maps the dataset ids the steps use (d1…) to the unit's dataset
// scopes, for replaying a previewed chain in a release (preview only).
func (h *ruleConfigMCPHandler) chainInputs() map[string]string {
	if !h.job.fullRows {
		return nil
	}
	out := map[string]string{}
	for scope, id := range h.job.ids {
		if h.job.foldedInto(scope) != "" {
			continue // 发布重放时读取代表者
		}
		out[id] = scope
	}
	return out
}

// chainKeys 返回编排前锁定的唯一键，与 chainInputs 使用相同的数据集编号；没有锁定时为空。
func (h *ruleConfigMCPHandler) chainKeys() map[string]datasetKey {
	if !h.job.fullRows {
		return nil
	}
	out := map[string]datasetKey{}
	for _, in := range h.job.inputs {
		if in.keys.locked {
			out[in.ID] = in.key
		}
	}
	return out
}

// groundingInputs returns the authorized datasets followed by the processed
// ones, so citations may point at either.
func (h *ruleConfigMCPHandler) groundingInputs() []conclusionDatasetInput {
	out := slices.Clone(h.job.inputs)
	h.mu.Lock()
	for _, p := range h.processed {
		out = append(out, p.asInput())
	}
	h.mu.Unlock()
	return out
}

// deliverableInputs 是可作为结论依据的结果：不含中间结果，也不含已被替换的加工。
func (h *ruleConfigMCPHandler) deliverableInputs() []conclusionDatasetInput {
	out := slices.DeleteFunc(slices.Clone(h.job.inputs), func(in conclusionDatasetInput) bool { return in.intermediate })
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range h.processed {
		if p.SupersededBy == "" {
			out = append(out, p.asInput())
		}
	}
	return out
}

// metricCardRefs 把可由字段直接统计的指标需求作为须进入算子链路的条目，编号 M1…（按全部需求的顺序）。
// 规则已规定口径的需求由规则自身的步骤实现，口径不明确的不计算。
func (h *ruleConfigMCPHandler) metricCardRefs() []logicCardRef {
	var refs []logicCardRef
	for i, m := range h.ruleOptimization().Metrics {
		if m.Chained() {
			card := engine.RuleCard{Title: m.Name, Instruction: m.Instruction, RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: m.DatasetIDs}}
			refs = append(refs, logicCardRef{ID: metricRef(i), Card: card, Datasets: h.cardDatasets(card)})
		}
	}
	return refs
}

// metricRef 是第 i 项指标需求在上下文与加工步骤中的编号。
func metricRef(i int) string { return "M" + strconv.Itoa(i+1) }

// metricEntries 是上下文中的指标需求：名称、说明、口径来源与适用数据集（d1…）。按规则分组时不处理，按数据集分组时只列本组的。
func (h *ruleConfigMCPHandler) metricEntries() []body {
	if h.stage == unitStageGroup && h.datasets == nil {
		return nil
	}
	var out []body
	for i, m := range h.ruleOptimization().Metrics {
		ids := h.ownDatasets(h.cardDatasets(engine.RuleCard{RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: m.DatasetIDs}}))
		if h.datasets != nil && len(ids) == 0 {
			continue
		}
		entry := body{"id": metricRef(i), "name": m.Name, "instruction": m.Instruction, "basis": m.Basis}
		if m.Note != "" {
			entry["note"] = m.Note
		}
		if len(m.DatasetIDs) > 0 {
			entry["datasets"] = ids
		}
		out = append(out, entry)
	}
	return out
}

// chainCardRefs 返回须进入算子链路的规则：本阶段的逻辑卡片，加上样式卡片中的展示规则
// （排序、取前几项、字段与精度，编号 S1…）与设计思路要求的指标（编号 M1…）。分组阶段不处理样式卡片，由汇总阶段补齐。
// 未标类别的旧润色与原始草稿无法区分展示与渲染，样式卡片仍只在结论中落实。
func (h *ruleConfigMCPHandler) chainCardRefs() []logicCardRef {
	refs := h.scopedCardRefs()
	if h.stage == unitStageGroup && h.datasets == nil {
		return refs
	}
	for i, card := range h.ruleOptimization().StyleCards {
		if card.Category == engine.CardDisplay {
			refs = append(refs, logicCardRef{ID: "S" + strconv.Itoa(i+1), Card: card, Datasets: h.cardDatasets(card)})
		}
	}
	return h.limitDatasets(append(refs, h.metricCardRefs()...))
}

// runVerification checks the current processing against the rules that belong
// in the operator chain: calculation, filter and display.
func (h *ruleConfigMCPHandler) runVerification() verificationReport {
	cards := h.chainCardRefs()
	// Assertion conditions may refer to request parameters ({param:code}),
	// like processing steps do, and to context values the agent supplied
	// ({ctx:名称}); resolve them before checking. A reference that cannot be
	// resolved is left as written (and then fails visibly).
	sc := h.statementScope()
	for i := range cards {
		for j := range cards[i].Assertions {
			a := &cards[i].Assertions[j]
			conds := slices.Clone(a.Conditions)
			for k := range conds {
				if v, err := sc.substValue(conds[k].Value); err == nil {
					conds[k].Value = v
				}
				if in, ok := sc.inputs[a.DatasetID]; ok {
					conds[k].Field = repairConditionField(in, conds[k])
					conds[k].Value = repairConditionValue(in, conds[k])
				}
			}
			a.Conditions = conds
		}
	}
	processed := h.stageProcessed()
	h.mu.Lock()
	waivers := maps.Clone(h.waivers)
	h.mu.Unlock()
	report := verifyProcessing(cards, h.stageInputs(), processed, waivers)
	for _, issue := range h.pinnedIssues("") {
		if !slices.ContainsFunc(processed, func(p *processedDataset) bool { return p.ID == issue.Dataset }) {
			continue // 其他分组的结果由该分组修正
		}
		report.fail(issue.Code, issue.RuleRef, issue.Dataset, "", issue.Message)
		report.Status = verificationFailed
	}
	h.reportCalculationGaps(&report)
	return h.scopeVerification(report)
}

type mcpVerifyProcessingArgs struct {
	Waivers []processingWaiver `json:"waivers,omitempty"`
	Context map[string]any     `json:"context,omitempty"`
}

// recordContext stores statement context values the agent supplied.
func (h *ruleConfigMCPHandler) recordContext(values map[string]any) {
	if len(values) == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.context == nil {
		h.context = map[string]string{}
	}
	for k, v := range values {
		k = strings.TrimSpace(k)
		if k != "" && v != nil && len(h.context) < 32 {
			h.context[k] = clipBytes(strings.TrimSpace(fmt.Sprint(v)), 200)
		}
	}
}

// statementScope gathers what statement checks resolve references with.
func (h *ruleConfigMCPHandler) statementScope() *statementScope {
	sc := &statementScope{params: h.job.params, ctxDefs: h.ruleOptimization().StatementContext, inputs: map[string]conclusionDatasetInput{}}
	for _, in := range h.job.inputs {
		sc.inputs[in.ID] = in
	}
	h.mu.Lock()
	sc.ctx = maps.Clone(h.context)
	h.mu.Unlock()
	return sc
}

// verifyProcessing records waivers and returns the verification report, so
// the agent can fix its processing before submitting.
func (h *ruleConfigMCPHandler) verifyProcessing(rawArgs json.RawMessage) mcpToolResult {
	var args mcpVerifyProcessingArgs
	if len(rawArgs) > 0 {
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return mcpToolError(body{"error": "invalid verify_processing arguments: " + err.Error()})
		}
	}
	h.recordContext(args.Context)
	notes, problem := h.recordWaivers(args.Waivers)
	if problem != "" {
		return mcpToolError(body{"error": problem})
	}
	report := h.runVerification()
	if report.Status != verificationFailed {
		h.verifyStalled(nil) // 已通过，重新计数
	}
	out := body{"status": report.Status, "failures": report.Failures, "warnings": report.Warnings, "rules": report.Rules}
	if len(notes) > 0 {
		out["waiverNotes"] = notes
	}
	switch report.Status {
	case verificationFailed:
		out["hint"] = "存在未通过项：请按失败说明修正加工（process_dataset 的 replaces 指明被替换的结果集），再次调用 verify_processing 直到通过后再提交结论。"
		// 缺少计算的结论不能交付，继续重复时也不能建议直接提交。
		if h.verifyStalled(report.Failures) && len(h.stageGaps(&report)) == 0 {
			out["stalled"] = true
			out["hint"] = "相同的未通过项已连续出现，继续重做不会有新的结果。请保留最符合规则原文的加工，撤下为通过核验而另建的结果，直接提交结论；平台会标注未通过的核对项，由规则作者确认口径。"
		}
	case verificationWarnings:
		out["hint"] = "请核对提示，修正实际问题后再提交。不能为了消除提示而删掉展示列、拆开同一张表或反复执行相同加工。若按规则截取后无法核对全量合计，保留范围说明；只供查证的全量数字用 query_dataset 查询。"
	default:
		out["hint"] = "核验通过，可以基于加工结果撰写并提交结论。"
	}
	if report.Status != verificationFailed {
		if plans := h.batchOffer(); plans != nil && !h.writeWhole {
			out["batchWriting"] = h.batchOfferNotice(plans)
			if report.Status == verificationPassed {
				out["hint"] = "核验通过。结果表较多，请按 batchWriting 的说明结束本次会话，不要撰写结论。"
			}
		}
	}
	if report.Status == verificationPassed && h.stage == unitStageSingle && h.job.orchestrating && h.job.design == "" {
		if proposal := h.briefOffer(); proposal != nil {
			out["verifiedBrief"] = proposal
			out["hint"] = "对照业务要求检查下方 verifiedBrief。已完整覆盖时仅用其 submit 提交，平台会复验原始数据和简报，无需重新计算或手写。"
		}
	}
	return mcpToolOK(out)
}

type mcpDeclareAssertionsArgs struct {
	RuleRef    string                 `json:"ruleRef"`
	Assertions []engine.RuleAssertion `json:"assertions"`
}

// reviewedWithoutChecks 判断规则是否已经润色与独立复核、双方都没有给出逐行断言：排序、小数位、按汇总结果筛选等要求
// 本来就无法逐行核对。再让加工者自拟断言得不到独立依据，写错时还会为了满足自己的条件反复重做正确的加工。
// 复核存在分歧或无效时仍由加工者声明。
func (h *ruleConfigMCPHandler) reviewedWithoutChecks(ref logicCardRef) bool {
	if ref.Card.Category == "" || len(ref.Assertions) > 0 {
		return false
	}
	return !slices.ContainsFunc(h.ruleOptimization().AssertionQualification, func(q engine.AssertionQualification) bool {
		return q.Card == ref.ID && (q.Status == engine.QualificationDisputed || q.Status == engine.QualificationInvalid)
	})
}

// declareAssertions is the fallback for logic rules without polisher
// assertions: the agent writes the checks first, and they are accepted only
// while no processing step has implemented the rule yet.
func (h *ruleConfigMCPHandler) declareAssertions(rawArgs json.RawMessage) mcpToolResult {
	var args mcpDeclareAssertionsArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return mcpToolError(body{"error": "invalid declare_assertions arguments: " + err.Error()})
	}
	ruleRef := strings.TrimSpace(args.RuleRef)
	var card *logicCardRef
	for _, c := range h.scopedCardRefs() {
		if c.ID == ruleRef {
			card = &c
			break
		}
	}
	switch {
	case card == nil:
		return mcpToolError(body{"error": fmt.Sprintf("unknown logic rule %q", args.RuleRef)})
	case h.reviewedWithoutChecks(*card):
		// 不作为错误返回：智能体只需继续加工，没有需要修正的内容。
		return mcpToolOK(body{"ruleRef": ruleRef, "accepted": 0, "hint": ruleRef + " 已由独立复核确认没有可逐行核对的条件，无需声明断言，请直接加工。"})
	case card.AssertionSource == "polish":
		return mcpToolError(body{"error": fmt.Sprintf("%s 已有润色生成的断言，无需自行声明", ruleRef)})
	case len(args.Assertions) == 0 || len(args.Assertions) > engine.MaxCardAssertions:
		return mcpToolError(body{"error": fmt.Sprintf("assertions must contain 1 to %d entries", engine.MaxCardAssertions)})
	}
	// 按数据集分组时，其他分组可能已对同一条规则加工，只核对本组的结果。
	built := h.stageProcessed()
	h.mu.Lock()
	for _, p := range built {
		if slices.ContainsFunc(p.Steps, func(s processedStepLog) bool { return slices.Contains(ruleRefs(s.RuleRef), ruleRef) }) {
			h.mu.Unlock()
			return mcpToolError(body{"error": fmt.Sprintf("%s 已在 %s 中加工；断言须在加工该规则之前声明", ruleRef, p.ID)})
		}
	}
	h.mu.Unlock()
	accepted := make([]engine.RuleAssertion, 0, len(args.Assertions))
	var scoped []string
	for i, a := range args.Assertions {
		a.Kind = strings.ToLower(strings.TrimSpace(a.Kind))
		a.Metric = strings.ToLower(strings.TrimSpace(a.Metric))
		a.DatasetID = strings.TrimSpace(a.DatasetID)
		if !a.Valid() {
			return mcpToolError(body{"error": fmt.Sprintf("assertion %d is invalid: check kind, description, conditions, resultField/sourceField and divideBy (a positive number, total sums only)", i+1)})
		}
		targets := card.Datasets
		if a.DatasetID != "" {
			if !slices.Contains(card.Datasets, a.DatasetID) {
				return mcpToolError(body{"error": fmt.Sprintf("assertion %d: %s does not apply to dataset %q，适用数据集为 %s，请改用其中之一", i+1, ruleRef, a.DatasetID, h.datasetLabels(card.Datasets))})
			}
			targets = []string{a.DatasetID}
		}
		// Each target must hold the assertion's fields. An assertion left
		// without datasetId on a rule over several datasets is scoped to the
		// one dataset holding its fields: it could not be checked on the
		// others anyway, and the agent need not resend the call.
		var fits []string
		var firstErr string
		for _, ds := range targets {
			in, _ := h.resolveDataset(ds)
			if msg := assertionFieldProblem(in, a); msg != "" {
				if firstErr == "" {
					firstErr = fmt.Sprintf("assertion %d on %s: %s", i+1, ds, msg)
				}
				continue
			}
			fits = append(fits, ds)
		}
		switch {
		case len(fits) == len(targets):
		case len(fits) == 0:
			return mcpToolError(body{"error": firstErr})
		case len(fits) == 1:
			a.DatasetID = fits[0]
			scoped = append(scoped, fmt.Sprintf("x%d 只适用于 %s（其余数据集没有它引用的字段）", i+1, fits[0]))
		default:
			return mcpToolError(body{"error": fmt.Sprintf("%s；该断言的字段只在 %s 中，请按数据集拆成多条断言并分别设置 datasetId", firstErr, strings.Join(fits, "、"))})
		}
		a.ID = "x" + strconv.Itoa(i+1)
		accepted = append(accepted, a)
	}
	for _, ds := range card.Datasets {
		var onDs []engine.RuleAssertion
		for _, a := range accepted {
			if a.DatasetID == "" || a.DatasetID == ds {
				onDs = append(onDs, a)
			}
		}
		if len(onDs) < 2 {
			continue
		}
		in, ok := h.resolveDataset(ds)
		if !ok || len(in.Rows) == 0 {
			continue
		}
		clauses, _ := readingClauses(onDs)
		sel, err := clauseSelector(in, clauses)
		if err != nil || len(clauses) == 0 {
			continue
		}
		ref := selectedRows(in, sel)
		if len(ref) == 0 {
			continue
		}
		impl := implementReading(in, ref, onDs)
		for _, a := range onDs {
			if res := evaluateAssertion(a, in, impl); res.Status == assertionFailed {
				return mcpToolError(body{"error": fmt.Sprintf("声明的断言在数据集 %s 上自相矛盾：断言 %s「%s」与其余 rows_match/rows_exclude 筛选口径不一致（%s）。total 与 covers 的 conditions 必须完整包含该规则全部的筛选、排除与期间条件。", ds, a.ID, a.Description, res.Detail)})
			}
		}
	}
	h.mu.Lock()
	if h.declared == nil {
		h.declared = map[string][]engine.RuleAssertion{}
	}
	if h.datasets == nil {
		h.declared[ruleRef] = accepted
	} else {
		// 各数据集分组分别声明：保留其他分组的断言，本组的逐个指明数据集，互不影响。
		kept := slices.DeleteFunc(slices.Clone(h.declared[ruleRef]), func(a engine.RuleAssertion) bool { return h.datasets[a.DatasetID] })
		for _, a := range accepted {
			a.ID = fmt.Sprintf("g%d%s", h.group, a.ID)
			targets := []string{a.DatasetID}
			if a.DatasetID == "" {
				targets = card.Datasets
			}
			for _, a.DatasetID = range targets {
				kept = append(kept, a)
			}
		}
		h.declared[ruleRef] = kept
	}
	h.mu.Unlock()
	out := body{"ruleRef": ruleRef, "accepted": len(accepted), "hint": "断言已登记，加工完成后 verify_processing 与结论提交都会按这些断言核对。"}
	if len(scoped) > 0 {
		out["scoped"] = scoped
	}
	return mcpToolOK(out)
}

// assertionFieldProblem says why an assertion cannot be checked on a
// dataset (a condition or the summed field it names is missing there), or
// returns "" when it can.
func assertionFieldProblem(in conclusionDatasetInput, a engine.RuleAssertion) string {
	if _, err := compileAssertionConditions(in, a.Conditions); err != nil {
		return err.Error()
	}
	if a.Kind == engine.AssertionTotal && a.Metric != "count" {
		if _, ok := resolveDatasetColumn(in.Columns, firstRow(in.Rows), a.SourceField); !ok {
			return fmt.Sprintf("unknown sourceField %q", a.SourceField)
		}
	}
	return ""
}

// recordQuery adds a query_dataset result to the number ledger: its counts
// and every numeric cell of the returned rows or groups.
func (h *ruleConfigMCPHandler) recordQuery(ds conclusionDatasetInput, res body) {
	l := &numberLedger{}
	prefix := fmt.Sprintf("查询 %s「%s」", ds.ID, ds.Name)
	for _, key := range []string{"totalRows", "matchedRows", "totalGroups"} {
		if v, ok := res[key]; ok {
			l.addValue(v, ledgerQuery, prefix+" "+key)
		}
	}
	if rows, ok := res["rows"].([]body); ok {
		// 比值列的形态按数据集全部行判断，查询只返回部分行时也不会误判。
		l.addColumnRows(rows, ds.Rows, ds.Columns, ledgerQuery, prefix)
	}
	h.mu.Lock()
	if len(h.recorded)+len(l.entries) <= numberLedgerMaxEntries {
		h.recorded = append(h.recorded, l.entries...)
	}
	h.mu.Unlock()
}

// cachedColumnTotals returns the whole-column total entries of one dataset,
// summing it on first use. The sum runs outside the lock; two stages racing
// on the same dataset compute the same entries, so either may be kept.
func (h *ruleConfigMCPHandler) cachedColumnTotals(id string, columns []engine.Column, rows []body, kind, prefix string) []ledgerEntry {
	h.mu.Lock()
	cached, ok := h.columnTotals[id]
	h.mu.Unlock()
	if ok {
		return cached
	}
	l := &numberLedger{}
	l.addColumnTotals(rows, columns, kind, prefix)
	h.mu.Lock()
	if h.columnTotals == nil {
		h.columnTotals = map[string][]ledgerEntry{}
	}
	h.columnTotals[id] = l.entries
	h.mu.Unlock()
	return l.entries
}

// numberLedger assembles every number this execution may cite: thresholds in
// the design and rules, dataset row counts and the sample rows the context
// showed, the cells and row counts of active processed datasets, query
// results, compute results, and the whole-column totals of the source and
// processed datasets. Raw rows the agent never saw are left out, so a figure
// cannot be "traced" to an unrelated cell by coincidence.
func (h *ruleConfigMCPHandler) numberLedger() *numberLedger {
	l := &numberLedger{datasets: len(h.job.inputs) + len(h.job.folded)}
	l.addText(h.job.design, ledgerRule, "设计思路")
	addParamsToLedger(l, h.job.params)
	opt := h.ruleOptimization()
	for i, c := range opt.LogicCards {
		l.addText(c.Instruction, ledgerRule, "逻辑规则 L"+strconv.Itoa(i+1))
	}
	for i, c := range opt.StyleCards {
		l.addText(c.Instruction, ledgerRule, "样式规则 S"+strconv.Itoa(i+1))
	}
	for i, m := range opt.Metrics {
		l.addText(m.Instruction, ledgerRule, "指标需求 "+metricRef(i))
	}
	for _, in := range h.job.inputs {
		l.add(big.NewRat(int64(len(in.Rows)), 1), ledgerContext, fmt.Sprintf("%s「%s」总行数", in.ID, in.Name))
		l.addColumnRows(in.Rows[:min(len(in.Rows), mcpContextSampleRowLimit)], in.Rows, in.Columns, ledgerContext, fmt.Sprintf("%s「%s」样例", in.ID, in.Name))
		l.addOverall(in, ledgerContext, fmt.Sprintf("%s「%s」", in.ID, in.Name))
		// A partial input is truncated: its column sums are not totals.
		if !in.Partial {
			l.entries = append(l.entries, h.cachedColumnTotals(in.ID, in.Columns, in.Rows, ledgerContext, fmt.Sprintf("%s「%s」", in.ID, in.Name))...)
		}
	}
	if h.job.compiled {
		compiledLedgerText(l, h.job.inputs)
	}
	h.mu.Lock()
	processed := slices.Clone(h.processed)
	recorded := slices.Clone(h.recorded)
	h.mu.Unlock()
	for _, p := range processed {
		if p.SupersededBy != "" {
			continue
		}
		prefix := fmt.Sprintf("%s「%s」", p.ID, p.Name)
		l.add(big.NewRat(int64(len(p.Rows)), 1), ledgerProcessed, prefix+"行数")
		for _, step := range p.Steps {
			l.add(big.NewRat(int64(step.InputRows), 1), ledgerProcessed, fmt.Sprintf("%s第 %d 步输入行数", prefix, step.Index))
			l.add(big.NewRat(int64(step.OutputRows), 1), ledgerProcessed, fmt.Sprintf("%s第 %d 步输出行数", prefix, step.Index))
		}
		l.addColumnRows(p.Rows, p.Rows, p.Columns, ledgerProcessed, prefix)
		l.addOverall(p.asInput(), ledgerProcessed, prefix)
		l.entries = append(l.entries, h.cachedColumnTotals(p.ID, p.Columns, p.Rows, ledgerProcessed, prefix)...)
	}
	l.entries = append(l.entries, recorded...)
	return l
}

type mcpComputeItem struct {
	Label string `json:"label"`
	Expr  string `json:"expr"`
}

type mcpComputeArgs struct {
	Items []mcpComputeItem `json:"items"`
}

// compute evaluates derived figures (shares, differences, growth rates,
// averages, unit conversions) exactly with big.Rat. Every literal must be a
// number from the ledger (or a small integer / power of ten), and earlier
// results are referenced as {c1}; results join the ledger, so the figures a
// conclusion derives are traceable too. The call is all-or-nothing.
func (h *ruleConfigMCPHandler) compute(rawArgs json.RawMessage) mcpToolResult {
	var args mcpComputeArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return mcpToolError(body{"error": "invalid compute arguments: " + err.Error()})
	}
	if len(args.Items) == 0 || len(args.Items) > computeMaxItems {
		return mcpToolError(body{"error": fmt.Sprintf("items must contain 1 to %d expressions", computeMaxItems)})
	}
	ledger := h.numberLedger()
	// The whole call runs under the lock: group stages compute concurrently,
	// and the ids an item refers to ({c3} of an earlier item in this call)
	// must be the ids it is stored under. Evaluation is exact arithmetic on
	// small expressions, so holding the lock is cheap.
	h.mu.Lock()
	defer h.mu.Unlock()
	values := body{}
	for id, v := range h.computed {
		values[id] = v
	}
	next := len(h.computed)
	if msg := h.computeQuota(len(args.Items)); msg != "" {
		return mcpToolError(body{"error": msg})
	}
	if problems := computeLiteralProblems(args.Items, values, next, h.job.params, ledger); len(problems) > 0 {
		return mcpToolError(body{"error": strings.Join(problems, "\n") +
			"\n以上数字不在本次加工结果集、查询结果、列合计或计算结果中；请从这些结果原样取数（合计可直接引用加工结果集或源数据的列合计，分组合计用 query_dataset 的 metrics 求出），或以 {c1} 引用之前的计算结果。本次调用未保存任何结果，修正后整批重新提交"})
	}
	results := make([]body, 0, len(args.Items))
	added := map[string]*big.Rat{}
	var entries []ledgerEntry
	for i, item := range args.Items {
		label := clipBytes(strings.TrimSpace(item.Label), 200)
		if label == "" {
			return mcpToolError(body{"error": fmt.Sprintf("item %d: label is required (describe the figure, e.g. 华东营收占比)", i+1)})
		}
		expr, err := substituteParamExpr(item.Expr, h.job.params)
		if err != nil {
			return mcpToolError(body{"error": fmt.Sprintf("item %d: %s", i+1, err.Error())})
		}
		node, _, err := compileMCPExpr(expr, func(name string) (string, bool) {
			_, ok := values[name]
			return name, ok
		})
		if err != nil {
			return mcpToolError(body{"error": fmt.Sprintf("item %d: %s (reference earlier results as {c1})", i+1, err.Error())})
		}
		v, ok := node.eval(values)
		if !ok {
			return mcpToolError(body{"error": fmt.Sprintf("item %d: result is empty (division by zero or empty operand)", i+1)})
		}
		id := "c" + strconv.Itoa(next+i+1)
		values[id], added[id] = v, v
		l := &numberLedger{}
		l.add(v, ledgerCompute, fmt.Sprintf("计算 %s「%s」", id, label))
		entries = append(entries, l.entries...)
		results = append(results, body{"id": id, "label": label, "value": formatRatValue(v)})
	}
	if h.computed == nil {
		h.computed = map[string]*big.Rat{}
	}
	if h.owners == nil {
		h.owners = map[string]int{}
	}
	if h.computedLabels == nil {
		h.computedLabels = map[string]string{}
	}
	maps.Copy(h.computed, added)
	for _, r := range results {
		id := r["id"].(string)
		h.owners[id] = h.group
		h.computedLabels[id] = r["label"].(string)
	}
	h.recorded = append(h.recorded, entries...)
	return mcpToolOK(body{"results": results, "hint": "结论中可按展示精度四舍五入使用这些结果；后续计算以 {c1} 形式引用。"})
}

// computeLiteralProblems checks the literals of every item before anything is
// evaluated, so one error names all of them and a single retry can fix the
// call. Items may reference the results of earlier items in the same call
// ({c(next+1)} …), which are not computed yet: the resolver accepts those ids.
// An item that does not compile is left to the evaluation pass, which
// reports it with its own message.
func computeLiteralProblems(items []mcpComputeItem, values body, next int, params []unitParameter, ledger *numberLedger) []string {
	var problems []string
	for i, item := range items {
		expr, err := substituteParamExpr(item.Expr, params)
		if err != nil {
			continue
		}
		node, _, err := compileMCPExpr(expr, func(name string) (string, bool) {
			if _, ok := values[name]; ok {
				return name, true
			}
			n, err := strconv.Atoi(strings.TrimPrefix(name, "c"))
			return name, strings.HasPrefix(name, "c") && err == nil && n > next && n <= next+i
		})
		if err != nil {
			continue
		}
		var literals []mcpExprNumber
		exprLiterals(node, &literals)
		for _, lit := range literals {
			if computeLiteralAllowed(lit.value) {
				continue
			}
			if _, ok := ledger.match(literalNumber(lit)); ok {
				continue
			}
			msg := fmt.Sprintf("item %d「%s」: %s", i+1, clipBytes(strings.TrimSpace(item.Label), 80), lit.text)
			if hint := ledger.unitHint(lit.value); hint != "" {
				msg += "；" + hint
			}
			problems = append(problems, msg)
		}
	}
	return problems
}

func (h *ruleConfigMCPHandler) queryDataset(rawArgs json.RawMessage) mcpToolResult {
	var args mcpQueryDatasetArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return mcpToolError(body{"error": "invalid query_dataset arguments: " + err.Error()})
	}
	ds, ok := h.resolveDataset(args.Dataset)
	if !ok {
		return mcpToolError(body{"error": fmt.Sprintf("unknown dataset %q; available: %s", args.Dataset, strings.Join(h.datasetChoices(), ", "))})
	}
	if err := substituteParamConditions(args.Filters, h.job.params); err != nil {
		return mcpToolError(body{"error": "filters: " + err.Error()})
	}
	args.ctx = h.job.ctx
	res, err := executeMCPDatasetQuery(ds, args)
	if err != nil {
		return mcpToolError(body{"error": err.Error()})
	}
	h.recordQuery(ds, res)
	return mcpToolOK(res)
}

// submitUnitConclusion 先校验单元结论的表格，再解析可识别的证据引用并执行内容核对。
// 缺失的列或错位的行不能在补空值后被当成一份有效结论，即使是最后一次提交。
func (h *ruleConfigMCPHandler) submitUnitConclusion(ctx context.Context, rawArgs json.RawMessage) mcpToolResult {
	// 引用已核验终表只用于省去重复撰写。正文已经写好时按正文核对，不因多带了这个字段而整份退回。
	var binding struct {
		VerifiedResult string            `json:"verifiedResult"`
		Sections       []json.RawMessage `json:"sections"`
	}
	if json.Unmarshal(rawArgs, &binding) == nil && binding.VerifiedResult != "" && len(binding.Sections) == 0 {
		return h.submitBrief(ctx, binding.VerifiedResult)
	}
	// 结果表较多时，加工会话的提交只表示加工完成，结论由后续会话分批撰写。
	if !h.writeWhole {
		if result, handled := h.handOff(ctx, rawArgs); handled {
			return result
		}
	}
	// 加工内容过多时，本次会话到此结束，由新会话接着加工。
	if result, handled := h.takeOver(rawArgs); handled {
		return result
	}
	return submitWithEdits(rawArgs, true, h.draft, func(args json.RawMessage) mcpToolResult { return h.submitFullConclusion(ctx, args) })
}

// submitFullConclusion 核对一份完整的单元结论：形状、计算、章节、规则表述、数字出处与独立重算，全部通过才接受。
func (h *ruleConfigMCPHandler) submitFullConclusion(ctx context.Context, rawArgs json.RawMessage) mcpToolResult {
	var candidate processedReportCandidate
	if err := json.Unmarshal(rawArgs, &candidate); err != nil {
		return mcpToolError(body{
			"accepted": false,
			"errors":   []string{"JSON 参数格式错误：" + err.Error()},
			"feedback": "请按 { title, sections, references?, tones? } 格式提交有效 JSON。",
		})
	}
	if reason := conclusionTableIssue(candidate.Sections); reason != "" {
		return mcpToolError(body{"accepted": false, "errors": []string{reason}, "feedback": reason})
	}
	// Resolve dataset selectors to canonical d1/d2 IDs; unresolvable references
	// are dropped silently instead of rejecting the submission.
	validRefs := make([]processedCitation, 0, len(candidate.References))
	for _, ref := range candidate.References {
		if ds, ok := h.resolveDataset(ref.Dataset); ok && ref.Row >= 1 && ref.Row <= len(ds.Rows) {
			validRefs = append(validRefs, processedCitation{Dataset: ds.ID, Row: ref.Row})
		}
	}
	candidate.References = validRefs
	var extra struct {
		Context           map[string]any     `json:"context"`
		RecomputeDisputes []recomputeDispute `json:"recomputeDisputes"`
		// PlatformFinalSubmission is set by the assistant runner (never the
		// model) on the run's last possible submission: the gates then
		// deliver it marked unverified instead of sending it back, so a
		// conclusion is never lost to the sum of the gates' retries.
		PlatformFinalSubmission bool `json:"platformFinalSubmission"`
	}
	_ = json.Unmarshal(rawArgs, &extra)
	final := extra.PlatformFinalSubmission
	// 超出篇幅的内容会被截去，先退回由作者合并；最后一次提交照常交付，并注明有内容没有列出。
	oversize := conclusionSizeIssue(candidate.Sections)
	if oversize != "" && !final {
		return mcpToolError(body{"accepted": false, "errors": []string{oversize}, "feedback": oversize})
	}
	h.recordContext(extra.Context)
	report, err := candidate.finish(h.groundingInputs())
	if err != nil || report == nil {
		msg := "结论没有可输出的内容：请提供非空 title，并至少包含 1 个有效板块（table 须有非空 columns 和 rows；paragraphs/bullets 须有非空 items）"
		return mcpToolError(body{
			"accepted": false,
			"errors":   []string{msg},
			"feedback": msg,
		})
	}
	if oversize != "" {
		report.Unverified = append(report.Unverified, lengthNotice)
	}
	// 分批撰写的一批只核对数字与单位，章节、样式与规则表述由成稿阶段核对。
	if h.stage == unitStageBatch {
		return h.acceptBatch(report, final)
	}
	if h.stage != unitStageGroup {
		opt := h.ruleOptimization()
		if reason := conditionalBadgeIssue(report, &opt, h.renderAliases()); reason != "" {
			return mcpToolError(body{"accepted": false, "errors": []string{reason}, "feedback": reason})
		}
	}
	if feedback := h.calculationGate(ctx, final); feedback != "" {
		return mcpToolError(body{"accepted": false, "errors": []string{feedback}, "feedback": feedback})
	}
	// 章节须与设计思路一致；分组阶段只提交发现，由汇总阶段撰写结论时核对。
	if h.stage != unitStageGroup {
		h.mu.Lock()
		feedback := applyDesignRule(report, h.job.design, h.designRejections, final)
		if feedback != "" {
			h.designRejections++
		}
		h.mu.Unlock()
		if feedback != "" {
			return mcpToolError(body{"accepted": false, "errors": []string{feedback}, "feedback": feedback})
		}
	}
	// Gate: the processing behind the conclusion must pass verification, and
	// the conclusion must say what the rules require of each object
	// (statement assertions). A failing run is sent back to fix it; after the
	// gate's retries the conclusion is delivered but marked unverified.
	verification := h.runVerification()
	results, stFailures, stWarnings := checkConclusionStatements(h.scopedCardRefs(), h.statementScope(), report)
	// 样式渲染规则：结论表格中按条件应标注的单元格须带对应样式（分组阶段不落实样式，不核对）。
	if h.stage != unitStageGroup {
		for _, issue := range checkConclusionRenders(report, renderSetsFor(h.ruleOptimization(), ""), h.renderAliases()) {
			stFailures = append(stFailures, verificationIssue{Code: renderStyleCode, RuleRef: issue.Ref, Message: issue.Message})
		}
	}
	// 叙述不能把规则明确截去的对象重新写回榜单，优先退回撰写环节修正。
	if h.stage != unitStageGroup && h.job.orchestrating {
		if reason := h.limitedOutputProblem(report); reason != "" {
			stFailures = append(stFailures, verificationIssue{Code: "OUTSIDE_LIMIT", Message: reason})
		}
	}
	verification.addStatementResults(results, stFailures, stWarnings)
	// A group stage drafts the findings of its own rules; the merge stage
	// writes (and the full gate checks) the unit conclusion.
	if h.stage == unitStageGroup {
		return h.acceptGroupFinding(report, verification)
	}
	h.mu.Lock()
	if verification.Status == verificationFailed && !final && allowGateRejection(h.gateRejections, h.gateLastFailures, len(verification.Failures)) {
		h.gateRejections++
		h.gateLastFailures = len(verification.Failures)
		h.mu.Unlock()
		h.logGate(ctx, "rejected", verification.Failures)
		feedback := verification.gateFeedback()
		return mcpToolError(body{"accepted": false, "errors": []string{feedback}, "feedback": feedback})
	}
	verification.GateRejections = h.gateRejections
	h.mu.Unlock()
	if verification.Status == verificationFailed {
		h.logGate(ctx, "accepted_unverified", verification.Failures)
		verification.Status = verificationUnverified
	}
	report.Method = "unit-analysis"
	// Number reconciliation: every figure in the conclusion must come from the
	// ledger. enforce sends untraceable figures back (at most twice), audit
	// only records them.
	var numbers *numberCheckReport
	// 金额单位与数字出处一起核对，两类问题一次退回，避免多轮往返。
	wording := moneyUnitFeedback(report, h.job.unitTexts())
	if h.numberMode == numberCheckAudit || h.numberMode == numberCheckEnforce {
		numbers = h.checkNumbersAndOwners(report, h.numberMode)
		if (numbers.Status == numberCheckUnmatched || len(numbers.Unclear) > 0) && h.numberMode == numberCheckEnforce {
			h.mu.Lock()
			if h.numberRejections < numberGateMaxRejects && !final {
				h.numberRejections++
				h.mu.Unlock()
				feedback := strings.TrimSpace(numbers.gateFeedback() + "\n" + wording)
				return mcpToolError(body{"accepted": false, "errors": []string{feedback}, "feedback": feedback})
			}
			numbers.Rejections = h.numberRejections
			if numbers.Status == numberCheckUnmatched {
				numbers.Status = numberCheckUnverified
			}
			h.mu.Unlock()
		}
	}
	if wording != "" && !final {
		h.mu.Lock()
		reject := h.numberRejections < numberGateMaxRejects
		if reject {
			h.numberRejections++
		}
		h.mu.Unlock()
		if reject {
			return mcpToolError(body{"accepted": false, "errors": []string{wording}, "feedback": wording})
		}
	}
	// Independent recompute: a separate agent derives the conclusion's figures
	// from the rules and raw data with SQL; enforce sends disagreements back
	// (at most recomputeGateMaxRejects times), audit only records them. It
	// runs last, so it only spends a run on conclusions the cheaper gates
	// already accept.
	h.mu.Lock()
	lastChance := final || h.recompute != nil && h.recompute.rejections >= recomputeGateMaxRejects
	h.mu.Unlock()
	recomputed := h.checkRecompute(ctx, report, extra.RecomputeDisputes, lastChance)
	if recomputed != nil && recomputed.Status == recomputeMismatched && h.recomputeMode == recomputeEnforce {
		h.mu.Lock()
		if h.recompute.rejections < recomputeGateMaxRejects && !final {
			h.recompute.rejections++
			h.mu.Unlock()
			feedback := recomputed.gateFeedback()
			return mcpToolError(body{"accepted": false, "errors": []string{feedback}, "feedback": feedback})
		}
		recomputed.Rejections = h.recompute.rejections
		recomputed.Status = recomputeUnverified
		h.mu.Unlock()
	}
	// The accepted report keeps the processed datasets for preview; the copy
	// returned to the agent omits them so the tool result stays small.
	returned := *report
	report.NumberCheck = numbers
	report.Recompute = recomputed
	report.ProcessedDatasets = h.processedSummaries()
	report.ChainInputs = h.chainInputs()
	report.ChainKeys = h.chainKeys()
	report.ChainOperators = h.usedScripts()
	report.Verification = &verification
	h.mu.Lock()
	h.accepted = report
	h.mu.Unlock()
	return mcpToolOK(body{
		"accepted":   true,
		"conclusion": &returned,
	})
}

// mcpFieldConditionSchema is a field + op + value condition, as rule
// assertions use.
func mcpFieldConditionSchema() body {
	return body{
		"type": "object",
		"properties": body{
			"field": body{"type": "string"},
			"op":    body{"type": "string", "enum": []string{"eq", "ne", "gt", "gte", "lt", "lte", "in", "not_in", "contains", "not_contains", "starts_with", "ends_with", "is_null", "is_not_null"}},
			"value": body{},
		},
		"required": []string{"field", "op"},
	}
}

// mcpConditionSchema is the JSON schema of one filter condition, shared by
// process_dataset filter steps, derive cases and query_dataset filters.
func mcpConditionSchema() body {
	return body{
		"type": "object",
		"properties": body{
			"field": body{"type": "string"},
			"op":    body{"type": "string", "enum": []string{"eq", "ne", "gt", "gte", "lt", "lte", "in", "not_in", "contains", "not_contains", "starts_with", "ends_with", "is_null", "is_not_null"}},
			"value": body{"description": "比较值；字符串中可写 {param:参数编码} 引用本次参数值"},
			"expr":  body{"type": "string", "description": "与 field+op 二选一：成立与否的表达式，可比较字段之间的值，例如 abs({当月利润}) > abs({同期利润}) and {目标} < 0"},
		},
	}
}

// analysisTopicMCPHandler serves the analysis-topic MCP domain tools for a
// single scoped topic synthesis execution.
type analysisTopicMCPHandler struct {
	server      *Server
	title       string
	topicDesign string
	units       []topicUnitConclusion
	unitRunner  func(ctx context.Context, units []topicUnitConclusion) error

	resolveOnce sync.Once
	resolveErr  error
	resolved    bool
	wireUnits   []topicSynthesisUnit
	evidenceMap map[string]topicConclusionEvidence
	unitEv      map[string][]topicConclusionEvidence

	mu       sync.Mutex
	accepted *topicConclusionReport

	// data 是各单元经规则加工后的数据集合及其查询、换算与数字台账；旧版主题没有，只依据单元结论。
	data *ruleConfigMCPHandler
	// owners 记录 data 中每个数据集所属的单元（d1 → u1）。
	owners           map[string]string
	numberRejections int
	// money 是可识别为金额的数值，首次核对时建立，见 money_format.go。
	moneyOnce sync.Once
	money     *moneyFigures
	// designRejections 是因章节与设计思路不符而退回的次数。
	designRejections int
	// coverageRejections 是因漏写单元或内容超出上限而退回的次数，见 topic_coverage.go。
	coverageRejections int
	// reviewing 为真时，提交后另有复核环节；pending 是留给修正智能体的数字、单位与趋势问题。
	reviewing bool
	pending   []conclusionIssue
	// draft 是最近一次被退回的提交，供局部修改沿用。
	draft *submissionStore
	// plan 是编排时核对过的输出计划，没有时由智能体自行安排板块。
	plan *outputPlan
}

func newAnalysisTopicMCPHandler(s *Server, title, topicDesign string, units []topicUnitConclusion, runner func(context.Context, []topicUnitConclusion) error) *analysisTopicMCPHandler {
	return &analysisTopicMCPHandler{
		draft:       &submissionStore{},
		server:      s,
		title:       title,
		topicDesign: topicDesign,
		units:       units,
		unitRunner:  runner,
	}
}

func (h *analysisTopicMCPHandler) acceptedReport() *topicConclusionReport {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.accepted
}

func (h *analysisTopicMCPHandler) resolvedUnits() []topicUnitConclusion {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.units
}

func (h *analysisTopicMCPHandler) tools() []mcpToolDefinition {
	tools := h.conclusionTools()
	if h.data != nil {
		// 数据工具排在提交之前，与工作顺序一致。
		tools = slices.Insert(tools, len(tools)-1, h.materialTools()...)
	}
	return tools
}

// conclusionTools 是读取单元结论与提交主题结论的工具，提交工具在最后。
func (h *analysisTopicMCPHandler) conclusionTools() []mcpToolDefinition {
	return []mcpToolDefinition{
		{
			Name:        "get_topic_context",
			Description: "读取当前分析主题的标题、主题设计思路，以及按章节排序的各分析单元设计思路。",
			InputSchema: body{
				"type":                 "object",
				"properties":           body{},
				"additionalProperties": false,
			},
		},
		{
			Name:        "get_unit_conclusions",
			Description: "并发获取各分析单元的最终结构化结论、数据完整度状态（complete/partial/missing/failed）、限制说明与核心证据（不包含底层原始明细行）。单元结论总量较大时只返回各单元摘要（contextPaging 说明），完整结论用 get_unit_conclusion_detail 按单元读取。",
			InputSchema: body{
				"type":                 "object",
				"properties":           body{},
				"additionalProperties": false,
			},
		},
		topicUnitDetailTool(),
		{
			Name:        "submit_topic_conclusion",
			Description: conclusionEvidenceGuide + "提交主题级最终综合结论：首次提交须给出 title、sections、references；被退回后只用 edits 提交要改的部分。topicDesign 是综合分析的指引，结论须依据单元结论与证据自行撰写，不能原样复述设计思路；板块须严格遵守 structureRequirement：设计思路写明要哪些内容时只输出这些，多出或缺少板块会被退回；只给出方向时由你组织。正文与单元格支持安全白名单行内 HTML（如 <span class=\"badge critical\">高危</span>、<span style=\"color:#d93025;font-weight:bold\">77.77%</span>、<strong>重点</strong>），请延续上游样式规则并严格使用简体中文输出。提交后返回规范结论；仅当没有任何可输出板块时返回错误。",
			InputSchema: body{
				"type": "object",
				"properties": body{
					"title": body{"type": "string", "description": "简体中文主题结论标题（可含安全行内 HTML 样式）"},
					"sections": body{
						"type":        "array",
						"description": "按 structureRequirement 组织的板块列表；items 与表格单元格支持安全白名单行内 HTML 样式",
						"items": body{
							"type": "object",
							"properties": body{
								"heading":     body{"type": "string", "description": sectionHeadingGuide},
								"designBasis": body{"type": "string", "description": "要求这个板块的设计思路原文片段（逐字摘录，或所对应的展示标题）；structureRequirement 要求时必填，仅供核对，不展示"},
								"layout":      body{"type": "string", "enum": []string{"paragraphs", "bullets", "table"}},
								"items":       body{"type": "array", "items": body{"type": "string"}},
								"columns":     body{"type": "array", "items": body{"type": "string"}},
								"rows":        body{"type": "array", "items": body{"type": "array", "items": body{"type": "string"}}},
							},
							"required": []string{"layout"},
						},
					},
					"edits": submissionEditsSchema(),
					"references": body{
						"type":        "array",
						"items":       body{"type": "string"},
						"description": "引用的单元标识（如 u1）或单元证据标识（如 u1.e1）",
					},
					"tones": body{
						"type":                 "object",
						"additionalProperties": body{"type": "string", "enum": []string{"emphasis", "info", "warning", "critical", "met", "below"}},
					},
				},
				// 三项始终必填，保证首次提交完整。局部修改时后两项填空数组，表示沿用上次的内容。
				"required": []string{"title", "sections", "references"},
			},
		},
	}
}

func (h *analysisTopicMCPHandler) call(ctx context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	if h.data != nil {
		switch name {
		case "query_dataset":
			return h.data.queryDataset(rawArgs)
		case "compute":
			return h.data.compute(rawArgs)
		case "save_topic_section":
			return h.saveTopicSection(rawArgs)
		}
	}
	switch name {
	case "get_topic_context":
		return h.getTopicContext()
	case "get_unit_conclusions":
		return h.getUnitConclusions(ctx)
	case "get_unit_conclusion_detail":
		return h.getUnitConclusionDetail(rawArgs)
	case "submit_topic_conclusion":
		return h.submitTopicConclusion(rawArgs)
	default:
		return mcpToolError(body{"error": "unknown tool: " + name})
	}
}

func (h *analysisTopicMCPHandler) getTopicContext() mcpToolResult {
	units := make([]body, 0, len(h.units))
	for i, u := range h.units {
		entry := body{
			"id":          fmt.Sprintf("u%d", i+1),
			"sectionCode": u.SectionCode,
			"title":       u.Unit,
		}
		if design := truncateRunes(u.design, 2000); design != "" {
			entry["design"] = design
		}
		if styleRules := unitStyleRules(u); len(styleRules) > 0 {
			entry["styleRules"] = styleRules
		}
		units = append(units, entry)
	}
	isDefault := strings.TrimSpace(h.topicDesign) == ""
	structureReq, expectedSections, sectionSpecs := designStructureRequirement(h.topicDesign)
	payload := body{
		"title":             h.title,
		"topicDesign":       topicDesignOrDefault(h.topicDesign),
		"calculationNotice": calculationNotice,
		"measurementNotice": measurementNotice,
		"defaultDesign":     isDefault,
		"units":             units,
	}
	if outline := h.plan.topicOutline(h.topicDesign, h.units); outline != nil {
		payload["outputPlan"] = outline
	}
	if h.data != nil {
		datasets := h.materialEntries()
		if requiresYuan(h.amountTexts()...) {
			payload["amountUnit"] = yuanNotice
		}
		payload["datasets"] = datasets
		payload["missingDatasets"] = h.data.job.missing
		payload["dataNotice"] = topicDataNotice
		fitMaterials(payload, datasets)
		h.addSavedSections(payload)
	}
	fitTopicUnits(payload, units)
	if structureReq != "" {
		payload["structureRequirement"] = structureReq
	}
	if len(expectedSections) > 0 {
		payload["expectedSections"] = expectedSections
		payload["sectionRequirements"] = sectionSpecs
	}
	return mcpToolOK(payload)
}

func (h *analysisTopicMCPHandler) getUnitConclusions(ctx context.Context) mcpToolResult {
	h.resolveOnce.Do(func() {
		if h.unitRunner != nil {
			h.resolveErr = h.unitRunner(ctx, h.units)
		}
		wire, evMap := topicSynthesisRequest(h.units)
		// Attach sectionCode onto each wire unit and index per-unit evidence.
		unitEv := map[string][]topicConclusionEvidence{}
		for i, u := range h.units {
			id := fmt.Sprintf("u%d", i+1)
			if u.Report != nil {
				unitEv[id] = u.Report.Evidence
			}
		}
		h.mu.Lock()
		h.wireUnits = wire
		h.evidenceMap = evMap
		h.unitEv = unitEv
		h.resolved = true
		h.mu.Unlock()
	})
	if h.resolveErr != nil && ctx.Err() != nil {
		return mcpToolError(body{"error": "unit conclusion execution cancelled"})
	}
	items := h.unitConclusionItems()
	isDefault := strings.TrimSpace(h.topicDesign) == ""
	structureReq, expectedSections, sectionSpecs := designStructureRequirement(h.topicDesign)
	payload := body{
		"units":             items,
		"topicDesign":       topicDesignOrDefault(h.topicDesign),
		"calculationNotice": calculationNotice,
		"measurementNotice": measurementNotice,
		"defaultDesign":     isDefault,
	}
	fitUnitConclusions(payload, items)
	if structureReq != "" {
		payload["structureRequirement"] = structureReq
	}
	if len(expectedSections) > 0 {
		payload["expectedSections"] = expectedSections
		payload["sectionRequirements"] = sectionSpecs
	}
	return mcpToolOK(payload)
}

// submitTopicConclusion 先校验主题结论的表格，再解析可识别的证据引用并执行内容核对。
// 缺失的列或错位的行不能在补空值后被当成一份有效结论，即使是最后一次提交。
// submitTopicConclusion 接收主题结论；被退回后可以只提交要改的部分（见 submission_edits.go）。
func (h *analysisTopicMCPHandler) submitTopicConclusion(rawArgs json.RawMessage) mcpToolResult {
	return submitWithEdits(rawArgs, false, h.draft, h.submitFullTopic)
}

// submitFullTopic 核对一份完整的主题结论：形状、章节、标注、单元覆盖与数字出处。
func (h *analysisTopicMCPHandler) submitFullTopic(rawArgs json.RawMessage) mcpToolResult {
	h.mu.Lock()
	evMap := h.evidenceMap
	unitEv := h.unitEv
	unitCount := len(h.units)
	h.mu.Unlock()

	var candidate topicSynthesisCandidate
	if err := json.Unmarshal(rawArgs, &candidate); err != nil {
		return mcpToolError(body{
			"accepted": false,
			"errors":   []string{"JSON 参数格式错误：" + err.Error()},
			"feedback": "请按 { title, sections, references?, tones? } 格式提交有效 JSON。",
		})
	}
	if reason := conclusionTableIssue(candidate.Sections); reason != "" {
		return mcpToolError(body{"accepted": false, "errors": []string{reason}, "feedback": reason})
	}
	expandedRefs := make([]string, 0, len(candidate.References))
	for _, ref := range candidate.References {
		ref = strings.TrimSpace(ref)
		if _, ok := evMap[ref]; ok {
			expandedRefs = append(expandedRefs, ref)
			continue
		}
		// A unit-level citation ("u1") maps to that unit's evidence entries (up to 3).
		count := 0
		for j := range unitEv[ref] {
			if count >= 3 {
				break
			}
			evID := fmt.Sprintf("%s.e%d", ref, j+1)
			if _, ok := evMap[evID]; ok {
				expandedRefs = append(expandedRefs, evID)
				count++
			}
		}
	}
	candidate.References = expandedRefs
	report, err := candidate.finish(evMap, unitCount)
	if err != nil || report == nil {
		msg := "主题结论没有可输出的内容：请提供非空 title，并至少包含 1 个有效板块（table 须有非空 columns 和 rows；paragraphs/bullets 须有非空 items）"
		return mcpToolError(body{
			"accepted": false,
			"errors":   []string{msg},
			"feedback": msg,
		})
	}
	var extra struct {
		Final bool `json:"platformFinalSubmission"`
	}
	_ = json.Unmarshal(rawArgs, &extra)
	h.mu.Lock()
	h.plan.fillBasis(report.Sections)
	feedback := applyDesignRule(report, h.topicDesign, h.designRejections, extra.Final)
	if feedback != "" {
		h.designRejections++
	}
	h.mu.Unlock()
	if feedback != "" {
		return mcpToolError(body{"accepted": false, "errors": []string{feedback}, "feedback": feedback})
	}
	if reason := h.topicBadgeIssue(report); reason != "" {
		return mcpToolError(body{"accepted": false, "errors": []string{reason}, "feedback": reason})
	}
	if feedback := h.coverageFeedback(candidate.Sections, report, extra.Final); feedback != "" {
		return mcpToolError(body{"accepted": false, "errors": []string{feedback}, "feedback": feedback})
	}
	returned := *report
	if h.data != nil {
		if feedback := h.checkNumbers(report, extra.Final); feedback != "" {
			return mcpToolError(body{"accepted": false, "errors": []string{feedback}, "feedback": feedback})
		}
	}
	h.mu.Lock()
	h.accepted = report
	h.mu.Unlock()
	return mcpToolOK(body{
		"accepted":   true,
		"conclusion": &returned,
	})
}
