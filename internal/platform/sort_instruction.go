package platform

import (
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

// Sort instructions reorder rows without changing their values. The whole
// phrase must match so an unrecognized qualifier never disappears silently.
var sortInstruction = regexp.MustCompile(`^按\s*(.+?)\s*(?:字段)?\s*(从(?:小|大)到(?:小|大)|(?:升序|降序)|(?:正序|倒序))\s*(?:排序|排列|排)?$`)

var sortDirections = map[string]string{
	"从小到大": "asc", "从大到小": "desc",
	"升序": "asc", "降序": "desc",
	"正序": "asc", "倒序": "desc",
}

// sortTarget returns the field label and direction described by an instruction.
// The boolean reports whether the instruction is a sort request at all, so the
// caller can keep other unsupported phrasing distinct from a malformed sort.
func sortTarget(instruction string) (field, direction string, ok bool, sortLike bool) {
	text := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(instruction), "。"))
	parts := sortInstruction.FindStringSubmatch(text)
	if parts == nil {
		return "", "", false, looksLikeSort(text)
	}
	field = strings.Trim(strings.TrimSpace(parts[1]), `"'“”`)
	direction = sortDirections[strings.TrimSpace(parts[2])]
	if field == "" || direction == "" {
		return "", "", false, true
	}
	return field, direction, true, true
}

// looksLikeSort reports an apparent ordering request the pattern did not accept,
// for example a multi-field list or a qualifier this version cannot compile.
func looksLikeSort(text string) bool {
	for _, keyword := range []string{"排序", "排列", "升序", "降序", "正序", "倒序"} {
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
	column, ambiguous, ok := resolveRuleField(field, columns)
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
	slices.SortStableFunc(rows, func(a, b engine.Row) int {
		for _, step := range steps {
			left, right := a.Data[step.Alias], b.Data[step.Alias]
			leftMissing, rightMissing := left == nil, right == nil
			if leftMissing || rightMissing {
				switch {
				case leftMissing && rightMissing:
					continue
				case leftMissing:
					return 1
				default:
					return -1
				}
			}
			order := compareSortValues(step.Type, left, right)
			if order == 0 {
				continue
			}
			if step.Direction == "desc" {
				return -order
			}
			return order
		}
		return 0
	})
}

func compareSortValues(kind string, left, right any) int {
	switch kind {
	case "integer", "decimal":
		a, aok := sortDecimal(left)
		b, bok := sortDecimal(right)
		if !aok || !bok {
			return strings.Compare(fmt.Sprint(left), fmt.Sprint(right))
		}
		return a.Cmp(b)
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
