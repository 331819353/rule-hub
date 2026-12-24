package platform

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"rulehub/internal/engine"
)

// 减轻加工会话的负担：数据集较多时，每次加工的返回都留在对话里并随每一轮重发，对话过长后较早的结果会被省略，
// 模型看不到自己做过什么，就会重复加工。这里从五处减少对话内容，核验口径与保存的数据都不变：
//
//	合并相同数据集  指向同一张表、取数条件与数据都相同的数据集只加工一次（foldIdentical）
//	精简加工返回    数据集较多时只预览开头几行，不回显步骤与来源行号（compactResult）
//	说明还缺什么    每次加工后列出尚未实现的规则与数据集（remainingRules）
//	提示批量加工    逐个加工同类数据集时，指出可以一次提交的其余数据集（batchPeers）
//	换会话接续      返回内容累计过多、即将被省略时，结束本次会话，由新会话从已有结果接着做（relayOffer）

const (
	// compactInputs 是一次加工会话的数据集数量界限，超过时启用精简返回。数量少时结论在同一会话撰写，需要直接看到数据行。
	compactInputs = 5
	// compactRowLimit 是精简返回时默认预览的行数，智能体仍可用 limit 指定更多。
	compactRowLimit = 5
	// relayRunes 是一次会话累计返回多少字后换新会话。智能体端约在对话达到 17 万字时开始省略较早的结果，
	// 其中还包括任务上下文与模型写出的步骤，因此提前结束。
	relayRunes = 90_000
	// relayMost 是一个单元最多换几次会话，relayMinimum 是换会话所需的剩余时间，不足时在原会话中做完。
	relayMost    = 4
	relayMinimum = 5 * time.Minute
)

// foldedDataset 是与另一个数据集完全相同、不再单独加工的数据集。
type foldedDataset struct {
	ID, Scope, Name string
	// Into 是代表它的数据集编号。
	Into string
}

// foldIdentical 合并完全相同的数据集：配置除标识与名称外一致，且本次读到的字段、唯一键与数据行也一致。
// 被合并的数据集改用代表者的编号，适用于它的规则随之由代表者实现；configured 按范围标识给出各数据集的配置。
// 样式规则的适用范围不同时不合并：发布后按代表者的范围套用样式，合并会使只适用于其中一个的样式失效或扩大。
func (job *unitAnalysisJob) foldIdentical(configured map[string]engine.Dataset) {
	settings := func(in conclusionDatasetInput) string {
		ds, ok := configured[in.Dataset]
		if !ok || ds.TableID == "" {
			return ""
		}
		ds.DatasetID, ds.Name = "", ""
		return jsonFingerprint(ds)
	}
	content := func(in conclusionDatasetInput) string {
		return jsonFingerprint([]any{in.Columns, in.key, in.Partial, in.Rows})
	}
	sameStyles := func(a, b string) bool {
		if job.optimization == nil {
			return len(job.style) == 0
		}
		return !slices.ContainsFunc(job.optimization.StyleCards, func(card engine.RuleCard) bool {
			return card.AppliesToDataset(a) != card.AppliesToDataset(b)
		})
	}
	bySettings := map[string][]conclusionDatasetInput{}
	contents := map[string]string{}
	digest := func(in conclusionDatasetInput) string {
		if contents[in.ID] == "" {
			contents[in.ID] = content(in)
		}
		return contents[in.ID]
	}
	kept := make([]conclusionDatasetInput, 0, len(job.inputs))
	for _, in := range job.inputs {
		key := settings(in)
		// 配置相同才比较数据，避免为每个数据集计算整表摘要。
		at := slices.IndexFunc(bySettings[key], func(rep conclusionDatasetInput) bool {
			return key != "" && sameStyles(rep.Dataset, in.Dataset) && digest(rep) == digest(in)
		})
		if at < 0 {
			bySettings[key] = append(bySettings[key], in)
			kept = append(kept, in)
			continue
		}
		rep := bySettings[key][at]
		job.ids[in.Dataset] = rep.ID
		job.folded = append(job.folded, foldedDataset{ID: in.ID, Scope: in.Dataset, Name: in.Name, Into: rep.ID})
	}
	job.inputs = kept
}

// nameOf 返回数据集编号对应的名称。
func (job *unitAnalysisJob) nameOf(id string) string {
	for _, in := range job.inputs {
		if in.ID == id {
			return in.Name
		}
	}
	return id
}

// datasetNames 返回单元内各数据集作用域对应的名称：已并入其他数据集的作用域也按自身名称给出，
// 才能按口径找到同一份数据的其他口径数据集（见 rule_measure_scope.go）。
func (job *unitAnalysisJob) datasetNames() map[string]string {
	names := make(map[string]string, len(job.inputs)+len(job.folded))
	for _, f := range job.folded {
		names[f.Scope] = f.Name
	}
	for _, in := range job.inputs {
		names[in.Dataset] = in.Name
	}
	return names
}

// aliasesOf 返回合并到 id 的数据集名称。
func (job *unitAnalysisJob) aliasesOf(id string) []string {
	var names []string
	for _, f := range job.folded {
		if f.Into == id {
			names = append(names, f.Name)
		}
	}
	return names
}

// foldedInto 把被合并数据集的编号、范围标识或名称对应到代表它的数据集编号，没有对应时返回空。
func (job *unitAnalysisJob) foldedInto(selector string) string {
	for _, f := range job.folded {
		if strings.EqualFold(f.ID, selector) || strings.EqualFold(f.Scope, selector) || strings.EqualFold(f.Name, selector) {
			return f.Into
		}
	}
	return ""
}

// foldedNotice 说明合并后的数据集该如何加工与书写。
const foldedNotice = "datasets 中带 aliases 的数据集，与 aliases 列出的数据集是同一张表、同一份数据，平台已合并：只加工一次，结果同时代表全部名称，不要为 aliases 另行加工。适用于其中任何一个的规则都已列在该数据集下。结论中相同的发现只写一次，并说明适用于哪些名称。"

// distinctChecks 去掉合并数据集后内容重复的核对项。原先各数据集各有一份，合并后指向同一编号，重复核对没有意义。
// 核对项的标识不参与比较；没有合并时原样返回。
func distinctChecks[T any](job *unitAnalysisJob, checks []T, content func(T) any) []T {
	if len(job.folded) == 0 {
		return checks
	}
	seen := map[string]bool{}
	return slices.DeleteFunc(checks, func(c T) bool {
		key := jsonFingerprint(content(c))
		repeated := seen[key]
		seen[key] = true
		return repeated
	})
}

// compactResults 判断本阶段是否精简加工返回：编排预览的加工会话，且数据集较多。
func (h *ruleConfigMCPHandler) compactResults() bool {
	return h.job.orchestrating && !h.writing() && len(h.stageInputs()) > compactInputs
}

// previewLimit 是加工返回默认预览的行数。
func (h *ruleConfigMCPHandler) previewLimit() int {
	if h.compactResults() {
		return compactRowLimit
	}
	return mcpProcessDefaultLimit
}

// compactResult 去掉加工返回中模型刚写过或用不到的内容：步骤回显、每行的来源行号与通用提示。
// 这些内容仍随结果集保存，核验、溯源与发布重放不受影响。
func (h *ruleConfigMCPHandler) compactResult(resp body) {
	if !h.compactResults() {
		return
	}
	delete(resp, "steps")
	delete(resp, "hint")
	rows, _ := resp["rows"].([]body)
	for _, row := range rows {
		delete(row, "_src")
		delete(row, "_srcCount")
		delete(row, "_joinedSrc")
	}
	// 各行占比随行数增长，撰写时会随结果行重新提供，这里只留整体值。
	if overall, ok := resp["overall"].(body); ok {
		resp["overall"] = body{"values": overall["values"]}
	}
	if total, _ := resp["rowCount"].(int); total > len(rows) {
		resp["rowsNotice"] = "只预览开头几行，全部结果已保存；核验由平台按全部行执行，确有需要时才用 query_dataset 读取其余行。"
	}
}

// batchPreviewRows 是批量加工较多数据集时每个结果预览的行数：步骤相同，看少量行即可确认写法是否正确。
const batchPreviewRows = 2

// compactBatch 精简批量加工的返回：各结果相同的内容（字段、唯一键等）只在 common 中写一次，并减少每个结果的预览行。
// limited 表示智能体指定了 limit，此时按它的要求返回行数。
func (h *ruleConfigMCPHandler) compactBatch(out body, results []body, limited bool) {
	if !h.compactResults() || len(results) < 2 {
		return
	}
	common := body{}
	for key, value := range results[0] {
		if key == "rows" || key == "dataset" {
			continue
		}
		digest := jsonFingerprint(value)
		if !slices.ContainsFunc(results[1:], func(r body) bool { other, ok := r[key]; return !ok || jsonFingerprint(other) != digest }) {
			common[key] = value
		}
	}
	for _, r := range results {
		for key := range common {
			delete(r, key)
		}
		if rows, _ := r["rows"].([]body); !limited && len(rows) > batchPreviewRows {
			r["rows"] = rows[:batchPreviewRows]
			delete(r, "returnedRows")
		}
	}
	if !limited {
		delete(common, "returnedRows")
	}
	out["common"] = common
	out["commonNotice"] = "common 是各结果相同的内容，不再逐个重复；rows 只预览开头几行。"
}

// emptyJoinNotice 在关联之后没有剩下任何行时说明原因与改法。只返回空结果时，智能体看不出是关联键不对，会原样重试。
func emptyJoinNotice(p *processedDataset) string {
	for _, step := range p.Steps {
		if step.Op != "join" || step.InputRows == 0 || step.OutputRows > 0 {
			continue
		}
		return fmt.Sprintf("第 %d 步 join 没有匹配到任何行：两边关联键的取值没有交集，原样重试仍为空。请核对 on 两侧是否为同一种对象。"+
			"要把两个互不相关的结果并到一行（如最高品类与最高门店求差额），先让对方结果只保留所需的行，并在两边各 derive 一个相同的常量列（如 field=\"关联键\"、expr=\"1\"），再以该列关联。", step.Index)
	}
	return ""
}

// ruleGap 是一条还没有在部分适用数据集上实现的规则。
type ruleGap struct {
	rule, title string
	datasets    []string
}

// pendingRules 列出每条规则还缺哪些数据集，口径与核验的 RULE_NOT_IMPLEMENTED 相同：
// 样式渲染规则、已豁免的规则与没有数据行的数据集不计。核验结果有条数上限，这里给出全部。
func (h *ruleConfigMCPHandler) pendingRules() []ruleGap {
	done := map[string]bool{}
	for _, p := range h.stageProcessed() {
		if p.SupersededBy == "" {
			for _, rule := range p.citedRules() {
				done[p.Source+"|"+rule] = true
			}
		}
	}
	h.mu.Lock()
	for key := range h.waivers {
		rule, dataset, _ := strings.Cut(key, "|")
		done[dataset+"|"+rule] = true
	}
	h.mu.Unlock()
	filled := map[string]bool{}
	for _, in := range h.stageInputs() {
		filled[in.ID] = len(in.Rows) > 0
	}
	var out []ruleGap
	for _, ref := range h.chainCardRefs() {
		if ref.Card.Rendered() || done["|"+ref.ID] {
			continue
		}
		gap := ruleGap{rule: ref.ID, title: ref.Card.Title}
		for _, id := range ref.Datasets {
			if filled[id] && !done[id+"|"+ref.ID] {
				gap.datasets = append(gap.datasets, id)
			}
		}
		if len(gap.datasets) > 0 {
			out = append(out, gap)
		}
	}
	return out
}

// remainingRules 是交给智能体的待办：每条规则一项，附还没有结果的数据集。
func (h *ruleConfigMCPHandler) remainingRules() []body {
	var out []body
	for _, gap := range h.pendingRules() {
		out = append(out, body{"rule": gap.rule, "title": gap.title, "datasets": strings.Join(gap.datasets, "、")})
	}
	return out
}

// batchPeers 返回可以与 done 一起批量加工、却还没有结果的数据集：字段相同，且本次实现的规则也适用于它们。
func (h *ruleConfigMCPHandler) batchPeers(done *processedDataset) []string {
	if !h.compactResults() || done.Input != done.Source {
		return nil
	}
	rules := done.citedRules()
	columns := func(id string) string {
		for _, in := range h.job.inputs {
			if in.ID == id {
				out := make([]string, len(in.Columns))
				for i, c := range in.Columns {
					out[i] = c.Field + ":" + c.Type
				}
				return strings.Join(out, ",")
			}
		}
		return ""
	}
	shape := columns(done.Source)
	var peers []string
	for _, gap := range h.pendingRules() {
		if !slices.Contains(rules, gap.rule) {
			continue
		}
		for _, id := range gap.datasets {
			if id != done.Source && !slices.Contains(peers, id) && columns(id) == shape {
				peers = append(peers, id)
			}
		}
	}
	slices.SortFunc(peers, func(a, b string) int { return datasetOrdinal(a) - datasetOrdinal(b) })
	return peers
}

// singleResult 在单个加工成功后附上批量提示。提示给出可直接使用的 datasets，步骤沿用刚才的即可。
func (h *ruleConfigMCPHandler) singleResult(result mcpToolResult) mcpToolResult {
	resp, _ := result.StructuredContent.(body)
	if result.IsError || resp == nil || resp["reused"] == true {
		return result
	}
	h.mu.Lock()
	at := slices.IndexFunc(h.processed, func(p *processedDataset) bool { return p.ID == resp["dataset"] })
	var done *processedDataset
	if at >= 0 {
		done = h.processed[at]
	}
	h.mu.Unlock()
	if done == nil {
		return result
	}
	peers := h.batchPeers(done)
	if len(peers) == 0 {
		return result
	}
	resp["batchable"] = body{"datasets": peers,
		"notice": fmt.Sprintf("还有 %d 个数据集字段相同、适用同样的规则且尚未加工。不要逐个提交：用刚才的 steps 调用一次 process_dataset，把 dataset 换成 datasets 并填入这里列出的编号；取值不同处写 [[名称]] 并在各项 vars 中给出。", len(peers))}
	return mcpToolOK(resp)
}

// ---------------------------------------------------------------------------
// 换会话接续
// ---------------------------------------------------------------------------

// countServed 累计本次会话返回的字数，并在加工内容过多时附上换会话的说明。
// 只用于单会话编排：分组与分批的会话本就较短，撰写会话不加工。
func (h *ruleConfigMCPHandler) countServed(name string, result mcpToolResult) mcpToolResult {
	if h.stage != unitStageSingle || !h.job.orchestrating || h.writing() {
		return result
	}
	raw, _ := json.Marshal(result.StructuredContent)
	h.mu.Lock()
	if name == "get_unit_context" {
		h.served, h.relayOffered = 0, false // 每次会话都从读取上下文开始
	}
	h.served += utf8.RuneCount(raw)
	h.mu.Unlock()
	if name != "process_dataset" || result.IsError {
		return result
	}
	resp, _ := result.StructuredContent.(body)
	if resp == nil {
		return result
	}
	// 每次加工后说明还缺什么：对话较长时模型记不清做过哪些，会重复提交或提前结束。
	remaining := h.remainingRules()
	if len(remaining) == 0 {
		resp["remainingNotice"] = "全部规则都已在适用的数据集上有加工结果，不要再加工，请调用 verify_processing。"
		return mcpToolOK(resp)
	}
	resp["remaining"] = remaining
	resp["remainingNotice"] = "remaining 是还没有结果的规则与数据集。同一规则的多个数据集用 datasets 一次提交，互不依赖的规则在同一轮一起提交；全部完成前不要提交结论。"
	if !h.relayNeeded() {
		return mcpToolOK(resp)
	}
	h.mu.Lock()
	h.relayOffered = true
	h.mu.Unlock()
	resp["relay"] = body{
		"submit": body{"title": h.job.title, "sections": []any{}, "references": []any{}},
		"notice": "本次会话返回的内容已经很多，继续加工会使较早的结果被省略。已有结果都已保存，请现在按 submit 调用 submit_unit_conclusion 结束本次会话，不要撰写板块；平台随即启动新会话，从已有结果接着加工其余规则。",
	}
	return mcpToolOK(resp)
}

// relayNeeded 判断仍有规则没有实现时是否应换新会话：返回内容过多、次数与剩余时间都允许，且不在补做计算。
func (h *ruleConfigMCPHandler) relayNeeded() bool {
	h.mu.Lock()
	ready := h.served > relayRunes && h.relays < relayMost && len(h.repairing) == 0 && h.accepted == nil
	h.mu.Unlock()
	if !ready || !h.unitDeadline.IsZero() && time.Until(h.unitDeadline) < relayMinimum {
		return false
	}
	return true
}

// takeOver 处理加工会话按 relay 说明结束的提交。handled 为 false 表示不适用，按普通提交处理。
func (h *ruleConfigMCPHandler) takeOver(rawArgs json.RawMessage) (result mcpToolResult, handled bool) {
	var args struct {
		Sections []json.RawMessage `json:"sections"`
		Edits    []json.RawMessage `json:"edits"`
		Final    bool              `json:"platformFinalSubmission"`
	}
	if json.Unmarshal(rawArgs, &args) != nil || len(args.Sections)+len(args.Edits) > 0 || args.Final {
		return mcpToolResult{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.relayOffered {
		return mcpToolResult{}, false
	}
	h.relayOffered, h.relaying = false, true
	return mcpToolOK(body{"accepted": true, "conclusion": body{"title": h.job.title, "sections": []any{}},
		"notice": "已有加工结果已保存，由新会话接着加工。"}), true
}

// relayPending 表示本次会话已交接，等待新会话接续。
func (h *ruleConfigMCPHandler) relayPending() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.relaying
}

// startRelay 取走交接标记并计数，返回这是第几次接续；没有交接时返回 0。
func (h *ruleConfigMCPHandler) startRelay() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.relaying {
		return 0
	}
	h.relaying = false
	h.relays++
	return h.relays
}
