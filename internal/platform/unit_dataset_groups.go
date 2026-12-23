package platform

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

// 按数据集分组并行：数据集很多、结构与规则又各不相同时，一次批量加工合不到一起，单个会话只能逐类处理。
// 这时把数据集分成几组，各由一个会话加工、核验并起草发现，再由汇总阶段撰写结论。与按规则分组（planUnitGroups）
// 使用同一套分组与汇总流程，区别是每组负责一部分数据集，以及这些数据集适用的全部规则（含展示规则与指标）。
//
// 分组只影响速度，不影响口径：
//   - 需要关联或互相比较的数据集始终在同一组，见 crossDatasetText；
//   - 规则与字段结构相同的数据集也在同一组，用一次批量加工完成；
//   - 汇总阶段仍按全部规则和全部数据集核验，分组判断有误时在那里补做。

const (
	// datasetSplitKinds 是启用分组所需的类别数量。规则与字段结构都相同的数据集为一类，类别少时批量加工已足够快。
	datasetSplitKinds = 6
	// datasetGroupMax 是分组上限，与同时运行的分组数一致，分组不必排队。
	datasetGroupMax = unitGroupConcurrency
)

// datasetSplitMinimum 是启用分组所需的数据集数量，0 表示停用。目前停用：合成数据实测 12、20、36 个数据集时总用时都没有缩短，
// 汇总阶段须重新读取全部结果并撰写整份结论，抵消了并行节省的时间，还多用数倍的模型输入。规则过多时的分组（planUnitGroups）不受影响。
var datasetSplitMinimum = 0

// crossDatasetText 识别需要多个数据集一起计算的规则。宁可多认：误认只会减少并行，漏认则须由汇总阶段补做。
var crossDatasetText = regexp.MustCompile(`(?i)关联|匹配|合并|拼接|连接|结合|对照|join|跨(表|数据集|主题)|数据集(之间|间)|(各|多个|所有|全部|不同)(表|数据集)(的)?(合计|汇总|总计|排名|排序|对比|比较|相加|加总)`)

// datasetUnion 是并查集，记录哪些数据集必须在同一组。
type datasetUnion map[string]string

// find 返回数据集所在集合的代表。
func (u datasetUnion) find(id string) string {
	for u[id] != "" && u[id] != id {
		id = u[id]
	}
	return id
}

// join 把一组数据集并入同一集合。
func (u datasetUnion) join(ids []string) {
	for _, id := range ids[min(1, len(ids)):] {
		if a, b := u.find(ids[0]), u.find(id); a != b {
			u[b] = a
		}
	}
}

// planDatasetGroups 判断是否按数据集分组并给出分组方案，不需要分组时返回 nil。上次结果可直接沿用的数据集不参与分组。
// 没有设计思路的单元由平台按终表直接成稿（见 briefOffer），不分组。
func (h *ruleConfigMCPHandler) planDatasetGroups() []unitGroupPlan {
	if !h.job.orchestrating || h.job.compiled || strings.TrimSpace(h.job.design) == "" {
		return nil
	}
	refs := h.chainCardRefs()
	rules := map[string][]string{}
	for _, ref := range refs {
		for _, id := range ref.Datasets {
			rules[id] = append(rules[id], ref.ID)
		}
	}
	names := map[string]string{}
	kinds := map[string][]string{}
	var pending []string
	for _, in := range h.job.inputs {
		names[in.ID] = in.Name
		if len(rules[in.ID]) == 0 || h.seeded[in.ID] {
			continue
		}
		pending = append(pending, in.ID)
		kind := datasetKind(in, rules[in.ID])
		kinds[kind] = append(kinds[kind], in.ID)
	}
	if datasetSplitMinimum <= 0 || len(pending) < datasetSplitMinimum || len(kinds) < datasetSplitKinds {
		return nil
	}

	union := datasetUnion{}
	for _, ids := range kinds {
		union.join(ids)
	}
	for _, ref := range refs {
		if bound := h.boundDatasets(ref, names); len(bound) > 1 {
			union.join(bound)
		}
	}
	// 每个集合的工作量按类别数计算：同类数据集一次批量完成，数量多少差别不大。
	members, weight := map[string][]string{}, map[string]int{}
	for _, id := range pending {
		root := union.find(id)
		members[root] = append(members[root], id)
	}
	for _, ids := range kinds {
		weight[union.find(ids[0])]++
	}
	roots := slices.SortedFunc(maps.Keys(members), func(a, b string) int {
		return cmp.Or(weight[b]-weight[a], datasetOrdinal(members[a][0])-datasetOrdinal(members[b][0]))
	})
	groups := make([][]string, min(datasetGroupMax, len(kinds)/2, len(roots)))
	loads := make([]int, len(groups))
	if len(groups) < 2 {
		return nil
	}
	for _, root := range roots {
		lightest := slices.Index(loads, slices.Min(loads))
		groups[lightest] = append(groups[lightest], members[root]...)
		loads[lightest] += weight[root]
	}
	// 大部分工作仍集中在一组时，分组省不下时间。
	if slices.Max(loads)*4 > len(kinds)*3 {
		return nil
	}
	plans := make([]unitGroupPlan, len(groups))
	for i, ids := range groups {
		slices.SortFunc(ids, func(a, b string) int { return datasetOrdinal(a) - datasetOrdinal(b) })
		plan := unitGroupPlan{Group: i + 1, Datasets: ids}
		for _, ref := range refs {
			if slices.ContainsFunc(ref.Datasets, func(id string) bool { return slices.Contains(ids, id) }) {
				plan.Cards = append(plan.Cards, ref.ID)
			}
		}
		plans[i] = plan
	}
	return plans
}

// datasetKind 是数据集的类别：适用的规则与各列类型的排列。字段名可以不同，批量加工用占位填写。
func datasetKind(in conclusionDatasetInput, rules []string) string {
	types := make([]string, len(in.Columns))
	for i, c := range in.Columns {
		types[i] = c.Type
	}
	return strings.Join(rules, ",") + "|" + strings.Join(types, ",")
}

// boundDatasets 返回一条规则要求放在一起的数据集：断言或表述引用了其他数据集，或文字说明需要关联、比较。
// 文字中点名的数据集即使不在适用范围内（如只用于关联的组织表）也一并计入。
func (h *ruleConfigMCPHandler) boundDatasets(ref logicCardRef, names map[string]string) []string {
	text := ref.Card.Title + "\n" + ref.Card.Instruction
	if crossDatasetText.MatchString(text) {
		bound := slices.Clone(ref.Datasets)
		for id, name := range names {
			if name != "" && strings.Contains(text, name) && !slices.Contains(bound, id) {
				bound = append(bound, id)
			}
		}
		return bound
	}
	var bound []string
	add := func(id string) {
		if _, ok := names[id]; ok && !slices.Contains(bound, id) {
			bound = append(bound, id)
		}
	}
	for _, st := range ref.Statements {
		add(st.DatasetID)
		exprs := []string{st.When}
		for _, v := range st.Values {
			add(v.DatasetID)
			exprs = append(exprs, v.Expr)
		}
		for _, m := range foreignFieldRef.FindAllStringSubmatch(strings.Join(exprs, "\n"), -1) {
			add(m[1])
		}
		if len(bound) > 1 {
			return bound
		}
		bound = nil
	}
	return nil
}

// limitDatasets 把规则限定到本组的数据集：适用范围取交集，并去掉针对其他数据集的断言与表述核对。
// 本阶段不按数据集分组时原样返回。
func (h *ruleConfigMCPHandler) limitDatasets(refs []logicCardRef) []logicCardRef {
	if h.datasets == nil {
		return refs
	}
	out := make([]logicCardRef, 0, len(refs))
	for _, ref := range refs {
		ref.Datasets = h.ownDatasets(ref.Datasets)
		if len(ref.Datasets) == 0 {
			continue
		}
		ref.Assertions = slices.DeleteFunc(slices.Clone(ref.Assertions), func(a engine.RuleAssertion) bool {
			return a.DatasetID != "" && !h.datasets[a.DatasetID]
		})
		ref.Statements = slices.DeleteFunc(slices.Clone(ref.Statements), func(st engine.StatementAssertion) bool { return !h.datasets[st.DatasetID] })
		out = append(out, ref)
	}
	return out
}

// ownDatasets 只保留本组的数据集编号；不按数据集分组时原样返回。
func (h *ruleConfigMCPHandler) ownDatasets(ids []string) []string {
	if h.datasets == nil {
		return ids
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !h.datasets[id] })
}

// stageInputs 返回本阶段负责的数据集，按数据集分组时只含本组的。
func (h *ruleConfigMCPHandler) stageInputs() []conclusionDatasetInput {
	if h.datasets == nil {
		return h.job.inputs
	}
	return slices.DeleteFunc(slices.Clone(h.job.inputs), func(in conclusionDatasetInput) bool { return !h.datasets[in.ID] })
}

// stageProcessed 返回本阶段须核验的加工结果。按数据集分组时各组规则编号相同，只核验本组建立的结果。
func (h *ruleConfigMCPHandler) stageProcessed() []*processedDataset {
	h.mu.Lock()
	defer h.mu.Unlock()
	processed := slices.Clone(h.processed)
	if h.datasets == nil {
		return processed
	}
	return slices.DeleteFunc(processed, func(p *processedDataset) bool { return h.owners[p.ID] != h.group })
}

// wholeRule 判断规则适用的数据集是否全部在本组。跨组的规则只要在一处算出即可，本组不能据此判定缺少计算。
func (h *ruleConfigMCPHandler) wholeRule(ref string) bool {
	if h.datasets == nil {
		return true
	}
	datasets := []string{}
	opt := h.ruleOptimization()
	n := cardOrdinal(ref) - 1
	switch {
	case strings.HasPrefix(ref, "L") && n >= 0 && n < len(opt.LogicCards):
		datasets = h.cardDatasets(opt.LogicCards[n])
	case strings.HasPrefix(ref, "M"):
		if n, _ = strconv.Atoi(ref[1:]); n >= 1 && n <= len(opt.Metrics) {
			datasets = h.cardDatasets(engine.RuleCard{RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: opt.Metrics[n-1].DatasetIDs}})
		}
	}
	return len(datasets) > 0 && len(h.ownDatasets(datasets)) == len(datasets)
}

// scope 说明一个分组负责什么，用于进度文字、日志与汇总索引。
func (plan unitGroupPlan) scope() string {
	if len(plan.Datasets) == 0 {
		return cardRange(plan.Cards)
	}
	return fmt.Sprintf("%d 个数据集", len(plan.Datasets))
}

// task 是随任务交给分组会话的说明。
func (plan unitGroupPlan) task() string {
	if len(plan.Datasets) == 0 {
		return fmt.Sprintf("分组子任务：只负责逻辑规则 %s，提交本组分析发现即可。", cardRange(plan.Cards))
	}
	return fmt.Sprintf("分组子任务：只负责数据集 %s，按适用规则加工后提交本组分析发现即可。", strings.Join(plan.Datasets, "、"))
}

// datasetStageContext 是按数据集分组时 get_unit_context 的 stage 说明。
func (h *ruleConfigMCPHandler) datasetStageContext() body {
	var others []body
	for _, in := range h.job.inputs {
		if !h.datasets[in.ID] {
			others = append(others, body{"id": in.ID, "name": in.Name})
		}
	}
	return body{
		"kind":          unitStageGroup,
		"group":         h.group,
		"otherDatasets": others,
		"notice": fmt.Sprintf("本单元数据集较多且结构不同，已按数据集拆分为多个分组子任务。本次为第 %d 组，只负责 datasets 列出的数据集，polishedRules 只列出适用于它们的规则与指标，展示规则（S 编号）也须在本组加工中落实。"+
			"请只为这些数据集加工、核验，再用 submit_unit_conclusion 提交本组的分析发现（板块写各数据集的结论与数据，设计思路中涉及其他数据集的内容不要写）。"+
			"本组提交是中间稿，最终结构与文字样式由汇总阶段处理。otherDatasets 由其他分组负责，只在规则要求关联时读取，不要为它们加工。"+
			"其他分组同时在运行，加工结果集编号会交错，replaces 只能替换本组建立的结果集。", h.group),
	}
}
