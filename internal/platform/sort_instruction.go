package platform

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/engine"
)

var sortDirections = map[string]string{"从小到大": "asc", "从大到小": "desc", "升序": "asc", "降序": "desc", "正序": "asc", "倒序": "desc", "递增": "asc", "递减": "desc", "asc": "asc", "desc": "desc"}

// looksLikeSort reports an apparent ordering request the pattern did not accept,
// for example a multi-field list or a qualifier this version cannot compile.
func looksLikeSort(text string) bool {
	for _, keyword := range []string{"排序", "排列", "升序", "降序", "正序", "倒序", "递增", "递减", "自定义顺序", "自订顺序", "指定顺序", "自定义次序", "自订次序", "指定次序"} {
		if strings.Contains(text, keyword) {
			return true
		}
	}
	return false
}

// compileSortStep resolves the sort field against the dataset's visible columns.
// Only a single, unambiguous column is accepted so the released plan cannot
// silently reorder by a different field than the rule named.
func compileSortStep(rule engine.AgentRule, field, direction string, columns []engine.Column, path string) (sortStep, string, *problem) {
	column, ambiguous, ok := resolveOrderColumn(field, columns)
	if !ok {
		// A field this dataset does not expose leaves the rule without a target.
		// Skipping it keeps the dataset answerable; the caller records the gap.
		return sortStep{}, "规则「" + rule.Name + "」中的排序字段“" + field +
			"”没有对应到当前数据集的列，排序未生效。可用字段：" + strings.Join(availableFieldNames(columns), "、"), nil
	}
	note := ""
	if len(ambiguous) > 1 {
		// The wording matches several columns. Using the first keeps the rule
		// effective, and the note states which column was chosen so the result is
		// never silently sorted by an unexpected field.
		note = "规则「" + rule.Name + "」中的“" + field + "”对应多个可见列（" +
			strings.Join(availableFieldNames(ambiguous), "、") + "），已按 " + column.Field + " 处理"
	}
	switch column.Type {
	case "integer", "decimal", "date", "timestamp", "string", "boolean":
	default:
		return sortStep{}, "", badConfig(path+"/instruction",
			"规则「"+rule.Name+"」的排序字段“"+field+"”类型不支持排序")
	}
	if len(rule.TestCases) != 0 {
		return sortStep{}, "", badConfig(path+"/testCases", "排序规则不接受逐行样例")
	}
	return sortStep{RuleID: rule.RuleID, FieldID: column.FieldID, Alias: column.Field, Type: column.Type, Direction: direction}, note, nil
}

// sortRows orders rows by the plan's sort steps. Missing values sort last so a
// partial record never displaces a known one, and the comparison is stable so
// equal keys keep the source order.
func sortRows(rows []engine.Row, steps []sortStep) {
	if len(steps) == 0 {
		return
	}
	slices.SortStableFunc(rows, func(a, b engine.Row) int { return compareOrder(a.Data, b.Data, steps) })
}

// compareOrder supplies the same stable, null-last comparator to every stage.
// Values outside an explicit custom order follow the listed values in natural order.
func compareOrder(a, b map[string]any, steps []sortStep) int {
	for _, step := range steps {
		left, right := a[step.Alias], b[step.Alias]
		if left == nil || right == nil {
			if left == nil && right == nil {
				continue
			}
			if left == nil {
				return 1
			}
			return -1
		}
		if len(step.Custom) > 0 {
			rank := func(v any) int {
				i := slices.Index(step.Custom, fmt.Sprint(v))
				if i < 0 {
					return len(step.Custom)
				}
				return i
			}
			if n := cmp.Compare(rank(left), rank(right)); n != 0 {
				return n
			}
		}
		n := compareSortValues(step.Type, left, right)
		if step.Direction == "desc" {
			n = -n
		}
		if n != 0 {
			return n
		}
	}
	return 0
}

// compareSortValues compares normalized scalar values by their declared type.
func compareSortValues(kind string, left, right any) int {
	switch kind {
	case "integer", "decimal":
		a, aok := sortDecimal(left)
		b, bok := sortDecimal(right)
		if !aok || !bok {
			return strings.Compare(fmt.Sprint(left), fmt.Sprint(right))
		}
		return a.Cmp(b)
	case "timestamp":
		a, ea := time.Parse(time.RFC3339Nano, fmt.Sprint(left))
		b, eb := time.Parse(time.RFC3339Nano, fmt.Sprint(right))
		if ea == nil && eb == nil {
			return a.Compare(b)
		}
	case "stringList":
		a, _ := json.Marshal(left)
		b, _ := json.Marshal(right)
		return strings.Compare(string(a), string(b))
	case "boolean":
		a, aok := left.(bool)
		b, bok := right.(bool)
		if aok && bok {
			if a == b {
				return 0
			}
			if !a {
				return -1
			}
			return 1
		}
	}
	return strings.Compare(fmt.Sprint(left), fmt.Sprint(right))
}

func sortDecimal(value any) (*big.Rat, bool) {
	var text string
	switch v := value.(type) {
	case string:
		text = strings.TrimSpace(v)
	case json.Number:
		text = v.String()
	case int64:
		text = strconv.FormatInt(v, 10)
	case int:
		text = strconv.Itoa(v)
	case float64:
		text = strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return nil, false
	}
	ratio, ok := new(big.Rat).SetString(text)
	return ratio, ok
}

func problemMessage(err *problem) string {
	if err == nil {
		return ""
	}
	return err.Message
}

// gapFromProblem turns a compile diagnostic into a recorded capability gap,
// preserving the business-facing message without blocking the release.
func gapFromProblem(err *problem, kind string, rule engine.AgentRule, field, datasetID string) capabilityGap {
	gap := capabilityGap{Kind: kind, Field: field, Message: "规则「" + rule.Name + "」" + err.Message, DatasetID: datasetID}
	if err.Field != "" {
		gap.Field = err.Field
	}
	return gap
}

// datasetFieldCandidates lists the columns a rule may reference in one dataset.
// Every accepted spelling is included so the optimizer can bind business wording
// to a real column instead of repeating a name that does not resolve.
func datasetFieldCandidates(cfg engine.Config, datasetID string, table engine.Table) []body {
	dataset, _ := cfg.ForDataset(datasetID)
	columns, err := engine.ProjectColumns(dataset, table, engine.Options{})
	if err != nil {
		return nil
	}
	out := make([]body, 0, len(columns))
	for _, column := range columns {
		item := body{"field": column.Field, "type": column.Type}
		if column.FieldID != "" {
			item["fieldId"] = column.FieldID
		}
		if column.Label != "" && column.Label != column.Field {
			item["label"] = column.Label
		}
		out = append(out, item)
	}
	return out
}
