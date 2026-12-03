package platform

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// capabilityGap is one platform capability a business rule asked for but the
// current executor cannot evaluate. Gaps are collected instead of blocking a
// release: the rule stays in the configuration, the remaining rules still ship,
// and the recorded rows let maintainers fill the capability later.
type capabilityGap struct {
	RuleID      string `json:"ruleId,omitempty"`
	Kind        string `json:"kind"`
	Field       string `json:"field,omitempty"`
	Instruction string `json:"instruction,omitempty"`
	Message     string `json:"message"`
	DatasetID   string `json:"datasetId,omitempty"`
}

// Known gap kinds. Keep them stable: recorded gaps are grouped by kind so one
// capability addition can be matched to every rule waiting for it.
const (
	gapKindInstruction = "instruction_unparsed"
	gapKindSort        = "sort_unsupported"
	gapKindStyle       = "style_unverified"
	gapKindBudget      = "budget_template"
	gapKindAttribution = "attribution"
	gapKindDerived     = "derived_field"
	gapKindLabel       = "row_label"
	gapKindField       = "field_unresolved"
)

// capabilityGapKey identifies a gap across releases of the same object.
func (g capabilityGap) key() string {
	return strings.Join([]string{g.Kind, g.Field, g.RuleID, g.DatasetID}, "\u001f")
}

// recordedCapabilityGap is a gap stored on the tenant, with the first and last
// object that reported it.
type recordedCapabilityGap struct {
	RuleID      string    `json:"ruleId,omitempty"`
	Kind        string    `json:"kind"`
	Field       string    `json:"field,omitempty"`
	Instruction string    `json:"instruction,omitempty"`
	Message     string    `json:"message"`
	DatasetID   string    `json:"datasetId,omitempty"`
	ObjectKind  string    `json:"objectKind"`
	ObjectCode  string    `json:"objectCode"`
	FirstSeen   time.Time `json:"firstSeen"`
	LastSeen    time.Time `json:"lastSeen"`
	Occurrences int       `json:"occurrences"`
}

// capabilityGapCollector accumulates gaps during one compile so the caller can
// persist them together with the object that requested the capability.
type capabilityGapCollector struct {
	gaps []capabilityGap
}

func (c *capabilityGapCollector) add(gap capabilityGap) {
	if c == nil {
		return
	}
	if slices.ContainsFunc(c.gaps, func(existing capabilityGap) bool { return existing.key() == gap.key() }) {
		return
	}
	c.gaps = append(c.gaps, gap)
}

func (c *capabilityGapCollector) snapshot() []capabilityGap {
	if c == nil {
		return nil
	}
	return slices.Clone(c.gaps)
}

// unsupportedCapability records the gap and reports it without blocking the
// release. The returned message is surfaced in the published diagnostics.
func unsupportedCapability(collector *capabilityGapCollector, kind, field, message string) capabilityGap {
	gap := capabilityGap{Kind: kind, Field: field, Message: message}
	collector.add(gap)
	return gap
}

// recordCapabilityGaps merges compiled gaps into the tenant state. Existing rows
// accumulate occurrences so a repeated release request is still visible.
func recordCapabilityGaps(tenant *tenantState, objectKind, objectCode string, gaps []capabilityGap) bool {
	if tenant == nil || len(gaps) == 0 {
		return false
	}
	now := time.Now().UTC()
	changed := false
	if tenant.CapabilityGaps == nil {
		tenant.CapabilityGaps = map[string]recordedCapabilityGap{}
	}
	for _, gap := range gaps {
		id := gap.key() + "\u001f" + objectKind + "\u001f" + objectCode
		existing, found := tenant.CapabilityGaps[id]
		if found {
			existing.LastSeen, existing.Occurrences = now, existing.Occurrences+1
			existing.Message, existing.Instruction = gap.Message, gap.Instruction
			tenant.CapabilityGaps[id] = existing
			changed = true
			continue
		}
		tenant.CapabilityGaps[id] = recordedCapabilityGap{
			RuleID: gap.RuleID, Kind: gap.Kind, Field: gap.Field, Instruction: gap.Instruction,
			Message: gap.Message, DatasetID: gap.DatasetID, ObjectKind: objectKind, ObjectCode: objectCode,
			FirstSeen: now, LastSeen: now, Occurrences: 1,
		}
		changed = true
	}
	return changed
}

// capabilityGapView is the listing shape consumed by the management page.
func capabilityGapView(gaps map[string]recordedCapabilityGap) body {
	items := make([]body, 0, len(gaps))
	for _, gap := range gaps {
		items = append(items, body{
			"ruleId": gap.RuleID, "kind": gap.Kind, "field": gap.Field, "instruction": gap.Instruction,
			"message": gap.Message, "datasetId": gap.DatasetID, "objectKind": gap.ObjectKind, "objectCode": gap.ObjectCode,
			"firstSeen": gap.FirstSeen, "lastSeen": gap.LastSeen, "occurrences": gap.Occurrences,
		})
	}
	slices.SortFunc(items, func(a, b body) int {
		if c := strings.Compare(fmt.Sprint(a["kind"]), fmt.Sprint(b["kind"])); c != 0 {
			return c
		}
		return strings.Compare(fmt.Sprint(a["objectCode"]), fmt.Sprint(b["objectCode"]))
	})
	kinds := map[string]int{}
	for _, gap := range gaps {
		kinds[gap.Kind]++
	}
	return body{"items": items, "kinds": kinds, "total": len(items)}
}

// staticCapabilityGaps documents capabilities this executor does not implement
// yet, independent of whether any rule has requested them. Maintainers extend
// this list together with the matching compiler support.
var staticCapabilityGaps = []body{
	{"kind": gapKindSort, "title": "排序", "status": "supported",
		"detail": "支持全量多字段升降序、自定义顺序及前 N 条。逐行及分组结果共用排序规则，空值排在最后。"},
	{"kind": "group_aggregates", "title": "分组与聚合", "status": "supported", "detail": "支持多维、多层小计、全表与跨数据集汇总，含记录数、非空及去重计数、合计、均值、最值、中位数、加权平均和分组筛选。"},
	{"kind": "calculations", "title": "计算列与窗口函数", "status": "supported", "detail": "支持四则运算、组内占比、按指定顺序计算的移动平均，以及分组后的指标公式。"},
	{"kind": gapKindInstruction, "title": "未识别的逻辑指令", "status": "unsupported",
		"detail": "未能完整编译的自由文本会在草稿预览、发布提示及此处列出。"},
	{"kind": gapKindStyle, "title": "样式规则验证", "status": "unsupported",
		"detail": "非预算数据集的样式规则暂不参与执行计划复算，仅在展示时应用。"},
	{"kind": gapKindField, "title": "规则字段未对应到数据集列", "status": "supported",
		"detail": "平台会按业务词（如「实际值」「目标」）匹配数据集真实列；仍无法唯一确定时规则不生效，并在此列出可选字段"},
	{"kind": gapKindAttribution, "title": "归因分析", "status": "unsupported",
		"detail": "包含原因或归因要求的指令无法转换为可验证的计算。"},
	{"kind": gapKindDerived, "title": "预算汇总中的派生字段", "status": "unsupported",
		"detail": "渠道预算汇总契约暂不输出逐行派生字段。"},
	{"kind": gapKindLabel, "title": "预算汇总中的逐行标签", "status": "unsupported",
		"detail": "渠道预算汇总契约只支持剔除行。"},
}

// gapMessage reports what the release did with an unsupported instruction, so a
// published object states the rule was retained but not evaluated.
func gapMessage(gap capabilityGap) string {
	return gap.Message
}

// planGapNotes renders one user-facing line per gap, so a preview explains what
// the platform decided. A gap can describe a rule that was skipped or one that
// ran on an inferred column; the message already says which.
func planGapNotes(gaps []capabilityGap) []string {
	notes := make([]string, 0, len(gaps))
	for _, gap := range gaps {
		line := gap.Message
		if line == "" {
			continue
		}
		notes = append(notes, line)
	}
	return notes
}
