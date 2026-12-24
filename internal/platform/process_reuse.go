package platform

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// processReuse 只属于一次任务的授权快照。独立重算、下一次预览和每次发布重放都有自己的实例。
// 请求锁只串行化相同工作，分组之间保留并发。结果标识与归属由 ruleConfigShared.mu 保护。
type processReuse struct {
	mu         sync.Mutex
	calls      map[string]*sync.Mutex
	aggregates map[string]*aggregateSlot
	inputRows  int
	hits       int
	callHits   atomic.Int64
}

// lockCall 将同一组的重复提交排在首次提交之后，失败不记为已执行，结束后由任务释放。
// 上限之外按普通路径执行，防止错误请求占满内存。
func (m *processReuse) lockCall(key string) func() {
	m.mu.Lock()
	if m.calls == nil {
		m.calls = map[string]*sync.Mutex{}
	}
	lock := m.calls[key]
	if lock == nil && len(m.calls) < 256 {
		lock = new(sync.Mutex)
		m.calls[key] = lock
	}
	m.mu.Unlock()
	if lock == nil {
		return func() {}
	}
	lock.Lock()
	return lock.Unlock
}

// requestKey 保留参数占位符、规则编号及列顺序。仅说明文字与查看行数不改变计划。
// 未封存的自订算子不合并，避免把不同版本或副作用视为相同计算。关联对象按解析后的编号比较：
// 授权数据集与已建立的结果集在一次任务内都不会改变，编号相同即内容相同。
func (h *ruleConfigMCPHandler) requestKey(input conclusionDatasetInput, args mcpProcessDatasetArgs) string {
	if !h.job.orchestrating && !h.independent {
		return ""
	}
	steps := slices.Clone(args.Steps)
	for i := range steps {
		steps[i].Op = strings.ToLower(strings.TrimSpace(steps[i].Op))
		switch steps[i].Op {
		case "custom", "sql":
			return ""
		case "join":
			with, ok := h.resolveDataset(steps[i].With)
			if !ok {
				return ""
			}
			steps[i].With = with.ID
		}
		steps[i].Note = ""
	}
	return jsonFingerprint([]any{h.group, input.ID, steps})
}

// previous 找到可直接交回的活动结果。replaces 指向另一份有效结果时，由已有的相同结果取代它：
// 撤下多余的输出不需要把同样的步骤再算一遍，也不会因此多出一份重复结果。
// 取代仍须通过归属检查；已有结果依赖对方、对方仍被其他有效结果使用，或取代后会丢失规则时，按普通路径执行并给出提醒。
func (h *ruleConfigMCPHandler) previous(key, replaces string) *processedDataset {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range h.processed {
		if p.requestKey != key || h.owners[p.ID] != h.group || p.SupersededBy != "" {
			continue
		}
		if replaces != "" && !strings.EqualFold(replaces, p.ID) && !strings.EqualFold(replaces, p.Replaces) {
			old, problem := h.processQuota(replaces)
			if problem != "" || old == nil || old.SupersededBy != "" || h.inUse(old.ID) || len(h.lostRules(old, p)) > 0 {
				return nil
			}
			old.SupersededBy = p.ID
			h.offered = ""
		}
		h.reuse.callHits.Add(1)
		return p
	}
	return nil
}

// inUse 判断是否有未被替换的结果集以 id 为输入或关联来源。调用方须持有 h.mu。
func (h *ruleConfigMCPHandler) inUse(id string) bool {
	return slices.ContainsFunc(h.processed, func(p *processedDataset) bool {
		return p.SupersededBy == "" && p.ID != id && slices.Contains(p.summary(0).upstream(), id)
	})
}

// verifyStalled 记录连续出现相同未通过项的次数。两次核验之间没有改善，说明继续重做同样的加工不会通过，
// 可能是规则之间口径不一致；此时提示智能体提交并由平台标注，把问题交给作者，而不是耗尽轮次后整段重跑。
func (h *ruleConfigMCPHandler) verifyStalled(failures []verificationIssue) bool {
	var keys []string
	for _, f := range failures {
		keys = append(keys, strings.Join([]string{f.Code, f.RuleRef, f.Assertion}, "|"))
	}
	slices.Sort(keys)
	key := strings.Join(slices.Compact(keys), "\n")
	h.mu.Lock()
	defer h.mu.Unlock()
	if key == "" || key != h.verifyFailures {
		h.verifyFailures, h.verifyRepeats = key, 0
		return false
	}
	h.verifyRepeats++
	return h.verifyRepeats >= maxVerifyRepeats
}

// maxVerifyRepeats 是相同未通过项再次出现几次后停止要求重做。
const maxVerifyRepeats = 2

// aggregateSlot 保存第一次成功的聚合结果。按指标位置重命名，不改变旧行或血缘。
type aggregateSlot struct {
	mu      sync.Mutex
	rows    []processedRow
	aliases []string
}

// aggregate 只合并同一输入、相同过滤条件和相同计算口径的前缀。在参数代入、字段校验和别名查重之后使用。
// 独立校验的换序、缩放样本不会传入复用对象。复杂上游直接按原步骤计算。
func (m *processReuse) aggregate(input string, before []mcpProcessStep, step mcpProcessStep, size int) *aggregateSlot {
	if m == nil || size == 0 || size > 50000 {
		return nil
	}
	prefix := slices.Clone(before)
	for i := range prefix {
		if !strings.EqualFold(strings.TrimSpace(prefix[i].Op), "filter") {
			return nil
		}
		prefix[i].Note, prefix[i].RuleRef = "", ""
	}
	metrics := slices.Clone(step.Metrics)
	for i := range metrics {
		metrics[i].Alias = ""
	}
	key := jsonFingerprint([]any{input, prefix, step.GroupBy, metrics})
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.aggregates == nil {
		m.aggregates = map[string]*aggregateSlot{}
	}
	if slot := m.aggregates[key]; slot != nil {
		return slot
	}
	if len(m.aggregates) >= 32 || m.inputRows+size > 100000 {
		return nil
	}
	slot := new(aggregateSlot)
	m.aggregates[key] = slot
	m.inputRows += size
	return slot
}

// project 从不可变行按列位置复制结果，交换两个别名时也不会相互覆盖。
func (slot *aggregateSlot) project(groups, aliases []string) []processedRow {
	out := slices.Clone(slot.rows)
	for i, r := range slot.rows {
		data := body{}
		for _, field := range groups {
			data[field] = r.data[field]
		}
		for j, alias := range aliases {
			data[alias] = r.data[slot.aliases[j]]
		}
		out[i].data = data
	}
	return out
}

// aggregatesReused 和 callsReused 只统计已命中次数，日志不写入任何业务行。
func (m *processReuse) aggregatesReused() int { m.mu.Lock(); defer m.mu.Unlock(); return m.hits }

// callsReused 包含同一任务内被合并的并发重送。
func (m *processReuse) callsReused() int64 { return m.callHits.Load() }

// equivalentProcessing 检查字段、数据和各来源血缘，确认替代计划可以直接作为本次结果使用。
func equivalentProcessing(a, b *processedDataset) bool {
	digest := func(p *processedDataset) string {
		return jsonFingerprint([]any{p.Columns, p.Rows, p.Lineage, p.JoinedLineage, p.JoinedNames})
	}
	return a != nil && b != nil && digest(a) == digest(b)
}
