package platform

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// 重新润色以上次的润色结果为基线。草稿没有变化时，核对条件会原样沿用，即使预览已用实际数据证实其中的条件写错了列：
// 接口数据集没有登记取值，润色时无从得知，作者反复重新润色也得不到改正。这里从最近一次预览取回证据：
//   - 源数据中一行也不符合的断言条件视为失效，从基线与新结果中去掉；
//   - 失效条件与字段的实际取值写进数据集说明，润色与独立复核据此改用正确的定位方式。

// disprovedSet 是上次预览证实失效的核对条件。conditions 按数据集记录条件标识，notes 是给润色看的说明。
type disprovedSet struct {
	conditions map[string]map[string]bool
	notes      map[string][]string
}

// disprovedChecks 读取当前操作人有权查看的最近一次预览，找出失效的核对条件。没有预览或读取失败时返回空集，不影响润色。
func (s *Server) disprovedChecks(rq *request, kind string, scene *object, saved *engine.RuleOptimization, fields map[string]optimizationDataset) disprovedSet {
	if saved == nil || s.store.db == nil || kind != "scenes" {
		return disprovedSet{}
	}
	ctx := rq.r.Context()
	record, ok, err := s.loadEffectPreviewHistory(ctx, rq, kind, scene.Code, scene.Config)
	if err != nil {
		slog.WarnContext(ctx, "polish evidence unavailable", "scene", scene.Code, "error", err)
		return disprovedSet{}
	}
	if !ok {
		return disprovedSet{}
	}
	raw, err := json.Marshal(record.Result["unitConclusion"])
	if err != nil {
		return disprovedSet{}
	}
	var report struct {
		Verification *verificationReport `json:"verification"`
	}
	if err := json.Unmarshal(raw, &report); err != nil || report.Verification == nil {
		return disprovedSet{}
	}
	set := collectDisproved(*saved, *report.Verification, fields)
	if len(set.conditions) > 0 {
		slog.InfoContext(ctx, "polish drops disproved checks", "scene", scene.Code, "datasets", len(set.conditions))
	}
	return set
}

// collectDisproved 对照核验提示与当时的润色结果。规则编号与断言编号都相同、说明文字也一致时才采信，
// 避免把旧预览的问题记到之后改写过的断言上。
func collectDisproved(saved engine.RuleOptimization, report verificationReport, fields map[string]optimizationDataset) disprovedSet {
	set := disprovedSet{conditions: map[string]map[string]bool{}, notes: map[string][]string{}}
	note := func(ds, text string) {
		if !slices.Contains(set.notes[ds], text) {
			set.notes[ds] = append(set.notes[ds], text)
		}
	}
	for _, w := range report.Warnings {
		var index int
		if _, err := fmt.Sscanf(w.RuleRef, "L%d", &index); err != nil || index < 1 || index > len(saved.LogicCards) {
			continue
		}
		card := saved.LogicCards[index-1]
		switch w.Code {
		case "ASSERTION_UNSATISFIABLE":
			for _, a := range card.Assertions {
				if a.ID != w.Assertion || !strings.Contains(w.Message, "「"+a.Description+"」") {
					continue
				}
				for _, c := range a.Conditions {
					// 多个条件须同时满足时，不能断定是哪一个写错，只处理能单独判断的。
					if len(a.Conditions) > 1 && a.Match != "any" || !literalLocator(c) || valueKnown(fields[a.DatasetID], c) {
						continue
					}
					if set.conditions[a.DatasetID] == nil {
						set.conditions[a.DatasetID] = map[string]bool{}
					}
					set.conditions[a.DatasetID][conditionKey(c)] = true
				}
				note(a.DatasetID, "上次预览：条件「"+conditionSummary(a.Conditions)+"」在本数据集中一行也不符合。"+actualValues(w.Message))
			}
		case "STATEMENT_UNCHECKED":
			if !strings.Contains(w.Message, locatorMissed) {
				continue
			}
			for _, st := range card.Statements {
				if st.ID == w.Assertion && strings.Contains(w.Message, st.Description) {
					note(st.DatasetID, "上次预览：表述断言的对象条件「"+describeLocators(st)+"」没有找到任何对象。")
				}
			}
		}
	}
	return set
}

// literalLocator 判断条件是否用固定文字定位对象。引用入参的条件随请求变化，本期不符合不代表写错。
func literalLocator(c engine.AssertionCondition) bool {
	op, _ := normalizeFilterOp(c.Op)
	return slices.Contains([]string{"eq", "in", "contains", "starts_with", "ends_with"}, op) && !strings.Contains(fmt.Sprint(c.Value), "{")
}

// valueKnown 判断字段登记的取值中是否有条件所写的值。有登记说明写法正确，只是本期没有数据。
func valueKnown(ds optimizationDataset, c engine.AssertionCondition) bool {
	known, _ := fieldVocabulary(ds, c.Field)
	return slices.ContainsFunc(known, func(v string) bool { return matchMCPFilter(v, c.Op, c.Value) })
}

// actualValues 从核验提示中取出「字段…的实际取值是…」一段。
func actualValues(message string) string {
	at := strings.Index(message, "字段「")
	if at < 0 {
		return ""
	}
	text, _, _ := strings.Cut(message[at:], "。")
	return text + "。"
}

// annotate 把证据写进数据集说明。原有字典用于核对版本是否变化，因此返回副本。
func (d disprovedSet) annotate(fields map[string]optimizationDataset) map[string]optimizationDataset {
	if len(d.notes) == 0 {
		return fields
	}
	out := maps.Clone(fields)
	for id, notes := range d.notes {
		if ds, ok := out[id]; ok {
			ds.DataNotes = notes
			out[id] = ds
		}
	}
	return out
}

// strip 去掉含失效条件的断言，以及只能靠失效条件定位的表述断言对象；对象全部去掉的表述断言一并删除。返回副本。
func (d disprovedSet) strip(in engine.RuleOptimization) engine.RuleOptimization {
	if len(d.conditions) == 0 {
		return in
	}
	in.LogicCards = slices.Clone(in.LogicCards)
	for i := range in.LogicCards {
		card := &in.LogicCards[i]
		stale := func(dataset string, conds []engine.AssertionCondition) bool {
			return slices.ContainsFunc(conds, func(c engine.AssertionCondition) bool { return d.conditions[dataset][conditionKey(c)] })
		}
		card.Assertions = slices.DeleteFunc(slices.Clone(card.Assertions), func(a engine.RuleAssertion) bool { return stale(a.DatasetID, a.Conditions) })
		if len(card.Assertions) == 0 {
			card.Assertions = nil
		}
		var statements []engine.StatementAssertion
		for _, st := range card.Statements {
			had := len(st.Objects)
			st.Objects = slices.DeleteFunc(slices.Clone(st.Objects), func(o engine.StatementObject) bool { return stale(st.DatasetID, o.Conditions) })
			if had > 0 && len(st.Objects) == 0 {
				continue
			}
			statements = append(statements, st)
		}
		card.Statements = statements
	}
	return in
}
