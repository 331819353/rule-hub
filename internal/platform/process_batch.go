package platform

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// 批量加工：多个数据集结构相同、规则相同时，同一套步骤一次套用到全部数据集，模型不必为每个数据集重写一遍。
// 平台把它展开为逐个数据集的普通加工，每个数据集各自生成结果集、各自核验，保存的 call 也是展开后的单个调用，
// 因此血缘、替换、发布重放与逐个加工完全相同。

const (
	// processBatchMax 是一次批量加工的数据集上限。
	processBatchMax = 40
	// processBatchBytes 限制批量返回的体积，须小于智能体端单次工具结果的上限（48000 字）。
	processBatchBytes = 40 << 10
)

// processBatchItem 是批量加工中的一个数据集：可单独命名、指明替换对象，并用 vars 填写步骤中的占位 [[名称]]。
type processBatchItem struct {
	Dataset  string         `json:"dataset"`
	Name     string         `json:"name"`
	Replaces string         `json:"replaces"`
	Vars     map[string]any `json:"vars"`
}

// UnmarshalJSON 同时接受只写编号的简写，例如 "d1"。
func (item *processBatchItem) UnmarshalJSON(raw []byte) error {
	if raw = bytes.TrimSpace(raw); len(raw) > 0 && raw[0] == '"' {
		return json.Unmarshal(raw, &item.Dataset)
	}
	type plain processBatchItem
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	return decoder.Decode((*plain)(item))
}

// processBatchSchema 是 process_dataset 的 datasets 参数声明。
func processBatchSchema() body {
	return body{
		"type": "array", "minItems": 1, "maxItems": processBatchMax,
		"description": "批量加工：把同一套 steps 一次套用到多个数据集，各自生成结果集。填写后不要再填 dataset。字段名或取值因数据集而异时，步骤中写占位 [[名称]]，并在各项 vars 中给出对应内容",
		"items": body{"type": "object", "properties": body{
			"dataset":  body{"type": "string", "description": "数据集标识 d1… 或 p1…"},
			"name":     body{"type": "string", "description": "该结果集的业务名称；省略时用 name 加数据集名称"},
			"replaces": body{"type": "string", "description": "修正已有加工结果集时填写被替换的编号"},
			"vars":     body{"type": "object", "additionalProperties": true, "description": "占位内容，例如 {\"指标\": \"收入同比\"} 替换步骤中的 [[指标]]"},
		}, "required": []string{"dataset"}},
	}
}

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

// processDatasets 分派 process_dataset：没有 datasets 时按单个数据集加工，否则逐个展开执行。
// 某个数据集出错不影响其余数据集，出错的列在 failed 中单独修正；全部出错才算调用失败。
func (h *ruleConfigMCPHandler) processDatasets(rawArgs json.RawMessage) mcpToolResult {
	var args struct {
		Dataset  string             `json:"dataset"`
		Datasets []processBatchItem `json:"datasets"`
		Name     string             `json:"name"`
		Replaces string             `json:"replaces"`
		Steps    json.RawMessage    `json:"steps"`
		Limit    *int               `json:"limit"`
	}
	// 解析失败时交给单个加工给出原有的错误说明。
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		if bytes.Contains(rawArgs, []byte(`"datasets"`)) {
			return mcpToolError(body{"error": "参数格式不正确：datasets 与 steps 须直接写成 JSON 数组，不要整体加引号写成字符串，例如 \"datasets\":[{\"dataset\":\"d1\",\"vars\":{\"指标\":\"收入\"}}]。请按此修正后重新批量提交，不必改为逐个加工。（" + err.Error() + "）"})
		}
		return h.processDataset(rawArgs)
	}
	if len(args.Datasets) == 0 {
		return h.singleResult(h.processDataset(rawArgs))
	}
	switch {
	case strings.TrimSpace(args.Dataset) != "":
		return mcpToolError(body{"error": "dataset 与 datasets 只能填写一个；批量加工时只填 datasets"})
	case strings.TrimSpace(args.Replaces) != "":
		return mcpToolError(body{"error": "批量加工时，请在 datasets 的各项中分别填写 replaces"})
	case len(args.Datasets) > processBatchMax:
		return mcpToolError(body{"error": fmt.Sprintf("一次至多加工 %d 个数据集，请分批提交", processBatchMax)})
	}
	var steps any
	if decodeNumbers(args.Steps, &steps) != nil {
		return mcpToolError(body{"error": "steps 格式不正确"})
	}

	peers := h.batchSources(args.Datasets)
	paired, shared := false, false
	scopes := map[string][]string{}
	for _, card := range h.chainCardRefs() {
		scopes[card.ID] = card.Datasets
	}
	var results, failed []body
	var ids []string
	reused := 0
	for _, item := range args.Datasets {
		own, changed, crossed, problem := h.pairJoins(steps, item, peers)
		var structured body
		if problem == "" {
			structured, problem = h.processBatchEntry(item, args.Name, own, args.Limit, scopes)
		}
		if problem != "" {
			failed = append(failed, body{"input": item.Dataset, "error": problem})
			continue
		}
		paired, shared = paired || changed, shared || crossed
		if structured["reused"] == true {
			reused++
		}
		ids = append(ids, fmt.Sprint(structured["dataset"]))
		// 各结果的提示相同，只在外层说明一次。
		delete(structured, "hint")
		results = append(results, structured)
	}
	if len(results) == 0 {
		return mcpToolError(body{"error": "批量加工没有成功的数据集", "failed": failed})
	}
	out := body{"results": results, "dataset": strings.Join(ids, "、"),
		"hint": "每个数据集各自保存为一个加工结果集，可用 query_dataset 继续查询；引用证据时使用 {dataset:\"p…\", row:_row}。"}
	if len(failed) > 0 {
		out["failed"] = failed
		out["failedNotice"] = "failed 中的数据集没有生成结果，其余已保存。只对这些数据集修正后重新提交。"
	}
	if paired {
		out["joinNotice"] = "with 写的是其中一个数据集的加工结果，平台已为每个数据集换成它自己的同类结果。"
	}
	if shared {
		out["sharedJoinNotice"] = "部分数据集没有自己的同类结果，仍关联 with 所写的那一份。若本意是各自关联各自的结果，请先为它们补做该结果，再用 replaces 重新提交。"
	}
	// 全部沿用已有结果时与单个加工一样标记，智能体据此停止重复提交。
	if reused == len(results) && len(failed) == 0 {
		out["reused"] = true
	}
	h.compactBatch(out, results, args.Limit != nil)
	fitResultRows(out, results, processBatchBytes)
	return mcpToolOK(out)
}

// batchSources 返回本批涉及的原始数据集编号。
func (h *ruleConfigMCPHandler) batchSources(items []processBatchItem) []string {
	var out []string
	for _, item := range items {
		if in, ok := h.resolveDataset(item.Dataset); ok {
			out = append(out, cmp.Or(in.lineageSource, in.ID))
		}
	}
	return out
}

// pairJoins 让批量加工中的 join 各自关联各自的结果。步骤只写一份，with 填了 d1 的结果 p55 时，
// 其余数据集若照样关联 p55，得到的就是 d1 的数字且不会报错。这里按来源换成本数据集的同类结果。
//
// 只处理直接写明编号、来源又在本批之中的结果；with 写占位并由 vars 给出时，以智能体填写的为准。
// 返回步骤（有改动时为副本）、是否换过、是否仍关联其他数据集的结果；有多份同类结果无法判断时返回错误说明。
func (h *ruleConfigMCPHandler) pairJoins(steps any, item processBatchItem, peers []string) (any, bool, bool, string) {
	list, _ := steps.([]any)
	input, ok := h.resolveDataset(item.Dataset)
	if !ok || len(list) == 0 {
		return steps, false, false, ""
	}
	source := cmp.Or(input.lineageSource, input.ID)
	out, changed, crossed := slices.Clone(list), false, false
	for i, value := range list {
		step, _ := value.(map[string]any)
		with, _ := step["with"].(string)
		if with == "" {
			continue
		}
		processed := h.stageProcessed()
		at := slices.IndexFunc(processed, func(p *processedDataset) bool { return strings.EqualFold(p.ID, strings.TrimSpace(with)) })
		if at < 0 || processed[at].Source == source || !slices.Contains(peers, processed[at].Source) {
			continue
		}
		matches := counterparts(processed, processed[at], source)
		switch len(matches) {
		case 0:
			crossed = true
		case 1:
			step = maps.Clone(step)
			step["with"] = matches[0]
			out[i], changed = step, true
		default:
			return nil, false, false, fmt.Sprintf("第 %d 步 join 的 %s 来自 %s，%s 有多份同类结果（%s），无法判断用哪一份；请把 with 写成占位并在 vars 中分别填写", i+1, with, processed[at].Source, source, strings.Join(matches, "、"))
		}
	}
	return out, changed, crossed, ""
}

// counterparts 返回 source 上与 like 同类的有效结果编号：步骤种类、规则编号与字段都相同。
// 有多份时，只留步骤内容也完全相同的；仍有多份或一份都不完全相同，则全部返回，由调用方要求写明。
func counterparts(processed []*processedDataset, like *processedDataset, source string) []string {
	shape := func(p *processedDataset) string {
		var ops []string
		for _, s := range p.Steps {
			ops = append(ops, s.Op)
		}
		return jsonFingerprint([]any{ops, p.citedRules(), columnFields(p)})
	}
	content := func(p *processedDataset) string {
		var call struct {
			Steps any `json:"steps"`
		}
		_ = json.Unmarshal(p.Call, &call)
		return jsonFingerprint(call.Steps)
	}
	var same, exact []string
	for _, p := range processed {
		if p.SupersededBy != "" || p.Source != source || shape(p) != shape(like) {
			continue
		}
		same = append(same, p.ID)
		if content(p) == content(like) {
			exact = append(exact, p.ID)
		}
	}
	if len(same) > 1 && len(exact) == 1 {
		return exact
	}
	return same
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
		return nil, "vars 没有给出占位内容：" + strings.Join(missing, "、")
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
			return nil, fmt.Sprintf("第 %d 步标注的规则 %s 不适用于 %s；同类数据集各有自己的规则编号时，ruleRef 写占位并在 vars 中分别填写，否则把它移出本批单独加工", i+1, strings.Join(other, "、"), source)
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
	if item.Replaces != "" {
		call["replaces"] = item.Replaces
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
