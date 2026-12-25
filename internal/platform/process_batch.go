package platform

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// 套用步骤：加工设计把同一套步骤套用到多个数据集。这里把它展开为单个数据集的加工，填入各自的取值，
// 每个数据集各自生成结果、各自核验，保存的 call 也是展开后的调用，因此血缘与发布重放不必知道步骤是共用的。

// processBatchItem 是要套用步骤的一个数据集：可单独命名，并用 vars 填写步骤中的占位 [[名称]]。
type processBatchItem struct {
	Dataset string
	Name    string
	Vars    map[string]any
}

// missingPlaceholders 是占位没有内容时的错误开头，加工设计据此补充已收到的 vars。
const missingPlaceholders = "vars 没有给出占位内容："

// batchPlaceholder 匹配步骤中的占位 [[名称]]。
var batchPlaceholder = regexp.MustCompile(`\[\[\s*([^\[\]]+?)\s*\]\]`)

// fillPlaceholders 返回替换占位后的步骤副本，并收集没有给出内容的占位。整段就是一个占位时保留原类型（如数字阈值）。
func fillPlaceholders(value any, vars map[string]any, missing *[]string) any {
	switch v := value.(type) {
	case string:
		lookup := func(match string) (any, bool) {
			name := batchPlaceholder.FindStringSubmatch(match)[1]
			content, ok := vars[name]
			if !ok && !slices.Contains(*missing, name) {
				*missing = append(*missing, name)
			}
			return content, ok
		}
		if batchPlaceholder.FindString(v) == v && v != "" {
			if content, ok := lookup(v); ok {
				return content
			}
			return v
		}
		return batchPlaceholder.ReplaceAllStringFunc(v, func(match string) string {
			if content, ok := lookup(match); ok {
				return fmt.Sprint(content)
			}
			return match
		})
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = fillPlaceholders(v[i], vars, missing)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key := range v {
			out[key] = fillPlaceholders(v[key], vars, missing)
		}
		return out
	}
	return value
}

// processBatchEntry 展开并执行一个数据集，返回单个加工的结构化结果或错误说明。
func (h *ruleConfigMCPHandler) processBatchEntry(item processBatchItem, name string, steps any, limit *int, scopes map[string][]string) (body, string) {
	input, ok := h.resolveDataset(item.Dataset)
	if !ok {
		return nil, fmt.Sprintf("unknown dataset %q; available: %s", item.Dataset, strings.Join(h.datasetChoices(), ", "))
	}
	var missing []string
	filled := fillPlaceholders(steps, item.Vars, &missing)
	if len(missing) > 0 {
		// 字段按映射遍历，次序不固定；排序后同样的问题文字相同，才能合并成一条提示。
		slices.Sort(missing)
		return nil, missingPlaceholders + strings.Join(missing, "、")
	}
	raw, err := json.Marshal(filled)
	if err != nil {
		return nil, err.Error()
	}
	// 规则只适用于部分数据集时，在这里指出，避免整批做完后才在核验时退回。
	var parsed []struct {
		RuleRef string `json:"ruleRef"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, "steps 格式不正确：" + err.Error()
	}
	source := cmp.Or(input.lineageSource, input.ID)
	for i, step := range parsed {
		// 一步写了整批数据集各自的规则（L3、L6）时，本数据集只保留适用的编号；一条都不适用才退回。
		var kept, other []string
		for _, ref := range ruleRefs(step.RuleRef) {
			if datasets, known := scopes[ref]; known && !slices.Contains(datasets, source) {
				other = append(other, ref)
			} else {
				kept = append(kept, ref)
			}
		}
		if len(other) > 0 && len(kept) == 0 {
			return nil, fmt.Sprintf("第 %d 步标注的规则 %s 不适用于 %s；同类数据集各有自己的规则编号时，ruleRef 写占位并在 vars 中分别填写，否则缩小本步骤的 datasets", i+1, strings.Join(other, "、"), source)
		}
		if len(other) > 0 {
			filled.([]any)[i].(map[string]any)["ruleRef"] = strings.Join(kept, "、")
		}
	}
	if raw, err = json.Marshal(filled); err != nil {
		return nil, err.Error()
	}
	call := body{"dataset": item.Dataset, "steps": json.RawMessage(raw)}
	if title := strings.TrimSpace(item.Name); title != "" {
		call["name"] = title
	} else {
		call["name"] = strings.TrimSpace(strings.TrimSpace(name) + " · " + input.Name)
		if strings.TrimSpace(name) == "" {
			call["name"] = input.Name
		}
	}
	if limit != nil {
		call["limit"] = *limit
	}
	single, err := json.Marshal(call)
	if err != nil {
		return nil, err.Error()
	}
	result := h.processDataset(single)
	structured, _ := result.StructuredContent.(body)
	if result.IsError {
		return nil, fmt.Sprint(structured["error"])
	}
	return structured, ""
}

// fitResultRows 在返回内容超过 budget 字节时逐次减半各结果的预览行数，完整结果仍可查询。
func fitResultRows(out body, results []body, budget int) {
	most := 0
	for _, result := range results {
		rows, _ := result["rows"].([]body)
		most = max(most, len(rows))
	}
	for encodedSize(out) > budget && most > 1 {
		most /= 2
		for _, result := range results {
			if rows, _ := result["rows"].([]body); len(rows) > most {
				result["rows"], result["returnedRows"] = rows[:most], most
			}
		}
		out["rowsNotice"] = "返回内容较多，每个结果只预览开头几行（见 returnedRows 与 rowCount）；需要其余行时用 query_dataset 读取。"
	}
}

// existingFieldSource 在新增列重名、且输入是加工结果时，指明该结果由哪个数据集加工而来，便于从上游重做。
func (h *ruleConfigMCPHandler) existingFieldSource(input string, err error) string {
	if !strings.Contains(err.Error(), existingFieldHint) {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range h.processed {
		if p.ID == input {
			return fmt.Sprintf("。输入 %s 由 %s 加工而来，已有字段：%s", p.ID, p.Input, strings.Join(columnFields(p), "、"))
		}
	}
	return ""
}

// columnFields 返回结果集的字段名称。
func columnFields(p *processedDataset) []string {
	fields := make([]string, 0, len(p.Columns))
	for _, c := range p.Columns {
		fields = append(fields, c.Field)
	}
	return fields
}
