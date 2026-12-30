package platform

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// 唯一键锁定：编排算子链路之前，先为每个数据集确定「哪些字段合起来只对应一行」，之后的关联与同环比都按它检查。
//
// 只看当次数据是否重复不可靠：多组织接口今天可能恰好每个产业一行，明天新增一个组织就会重复，已发布的链路随之失败。
// 因此能否关联由锁定的键与加工步骤推出，与当次数据是否碰巧唯一无关；推不出唯一的写法在编排时就退回。

// 唯一键的来源，按可靠程度排列。
const (
	keyDeclared = "declared" // 作者在数据范围中指定
	keyDatabase = "database" // 数据库主键或唯一键
	keyInferred = "inferred" // 平台取全部维度字段，偏保守
	keyNone     = "none"     // 没有能区分每一行的字段，关联前必须先汇总
)

// datasetKey 是一个数据集锁定的唯一键，随预览保存并封存到发布的链路中。
type datasetKey struct {
	Fields []string `json:"fields,omitempty"`
	Source string   `json:"source"`
}

// nameColumn 匹配名称类字段。名称与编码一一对应时，唯一键只保留编码。
var nameColumn = regexp.MustCompile(`(?i)(?:^|_)name$|[a-z]Name$|名称|名稱`)

// pairSuffix 是编码与名称字段成对命名时的后缀。
var pairSuffix = regexp.MustCompile(`(?i)_?(?:code|name|id)$|编码|編碼|编号|編號|名称|名稱`)

// lockDatasetKey 按「作者指定 → 数据库主键 → 全部维度」的顺序确定唯一键，并用本次完整数据核实。
// 作者指定的键与数据不符时报错，不会改用其他键，避免悄悄改变口径。
func lockDatasetKey(in conclusionDatasetInput, declared []string, table engine.Table) (datasetKey, error) {
	if len(declared) > 0 {
		fields, ok := keyColumns(in.Columns, declared)
		if !ok {
			return datasetKey{}, fmt.Errorf("「%s」的唯一键引用了不存在或未授权的字段，请重新选择", in.Name)
		}
		if a, b, dup := duplicateRows(in.Rows, fields); dup {
			return datasetKey{}, fmt.Errorf("「%s」按唯一键「%s」有重复：第 %d 行与第 %d 行都是 %s。%s", in.Name, columnLabels(in.Columns, fields),
				a+1, b+1, describeKey(in.Rows[a], fields), distinguishingHint(in, fields, in.Rows[a], in.Rows[b]))
		}
		return datasetKey{Fields: fields, Source: keyDeclared}, nil
	}
	if !table.NonUniqueSortKey && len(table.SortKeyFieldIDs) > 0 && !slices.Contains(table.SortKeyFieldIDs, apiRowKeyFieldID) {
		if fields, ok := keyColumns(in.Columns, table.SortKeyFieldIDs); ok {
			if _, _, dup := duplicateRows(in.Rows, fields); !dup {
				return datasetKey{Fields: fields, Source: keyDatabase}, nil
			}
		}
	}
	fields := dimensionFields(in)
	if len(fields) == 0 {
		return datasetKey{Source: keyNone}, nil
	}
	if _, _, dup := duplicateRows(in.Rows, fields); dup {
		return datasetKey{Source: keyNone}, nil
	}
	return datasetKey{Fields: withoutPairedNames(in, fields), Source: keyInferred}, nil
}

// keyColumns 把字段标识或字段名对应到数据列，任一字段找不到时返回假。
func keyColumns(columns []engine.Column, ids []string) ([]string, bool) {
	var out []string
	for _, id := range ids {
		i := slices.IndexFunc(columns, func(c engine.Column) bool { return c.FieldID == id })
		if i < 0 {
			i = slices.IndexFunc(columns, func(c engine.Column) bool { return c.Field == id })
		}
		if i < 0 {
			return nil, false
		}
		if !slices.Contains(out, columns[i].Field) {
			out = append(out, columns[i].Field)
		}
	}
	return out, true
}

// dimensionFields 列出数据集的全部维度字段。取值当前全部相同的维度（如只有一个组织）也保留：
// 它们正是以后新增数据时会让较窄的键出现重复的字段。
func dimensionFields(in conclusionDatasetInput) []string {
	var out []string
	for _, c := range in.Columns {
		if c.FieldID == apiRowKeyFieldID || c.Field == apiRowKeyFieldID || c.Field == "__rowKey" {
			continue
		}
		if identifier(c) || codeColumn.MatchString(c.Label) || codeColumn.MatchString(c.Field) || !measureColumn(in, c) && !decimalText(in, c) {
			out = append(out, c.Field)
		}
	}
	return out
}

// decimalText 判断文本列是否其实是金额等小数：接口常以文本返回数值。全为数字且至少一个带小数点才算，编码不受影响。
func decimalText(in conclusionDatasetInput, c engine.Column) bool {
	point := false
	for _, row := range in.Rows {
		text := strings.TrimSpace(detailCell(row[c.Field]))
		if text == "" {
			continue
		}
		if _, ok := parseMCPRat(text); !ok {
			return false
		}
		point = point || strings.Contains(text, ".")
	}
	return point && !timeColumn.MatchString(c.Label) && !timeColumn.MatchString(c.Field)
}

// withoutPairedNames 去掉与某个编码字段一一对应的名称字段，关联时不必同时写编码与名称。
// 至少要有两组不同取值才能认定对应关系；只有一组时，字段名须成对（entity 与 entity_name、产业编码与产业名称）。
func withoutPairedNames(in conclusionDatasetInput, fields []string) []string {
	column := func(f string) engine.Column {
		return in.Columns[slices.IndexFunc(in.Columns, func(c engine.Column) bool { return c.Field == f })]
	}
	isName := func(f string) bool {
		c := column(f)
		return nameColumn.MatchString(c.Label) || nameColumn.MatchString(c.Field)
	}
	paired := func(name, code string) bool {
		forward, backward := map[string]string{}, map[string]string{}
		for _, row := range in.Rows {
			n, c := canonicalKeyString(row[name]), canonicalKeyString(row[code])
			if v, ok := forward[n]; ok && v != c {
				return false
			}
			if v, ok := backward[c]; ok && v != n {
				return false
			}
			forward[n], backward[c] = c, n
		}
		return len(forward) > 1 || stem(column(name).Field) == stem(column(code).Field) || stem(column(name).Label) == stem(column(code).Label)
	}
	return slices.DeleteFunc(slices.Clone(fields), func(name string) bool {
		return isName(name) && slices.ContainsFunc(fields, func(code string) bool { return code != name && !isName(code) && paired(name, code) })
	})
}

// stem 去掉字段名中表示编码或名称的后缀，用于识别成对的字段。
func stem(field string) string {
	return strings.ToLower(pairSuffix.ReplaceAllString(strings.TrimSpace(field), ""))
}

// duplicateRows 找出键相同的前两行。
func duplicateRows(rows []body, fields []string) (int, int, bool) {
	seen := make(map[string]int, len(rows))
	for i, row := range rows {
		k := rowKey(row, fields)
		if j, dup := seen[k]; dup {
			return j, i, true
		}
		seen[k] = i
	}
	return 0, 0, false
}

// columnLabels 用业务名称列出字段。
func columnLabels(columns []engine.Column, fields []string) string {
	out := make([]string, len(fields))
	for i, f := range fields {
		out[i] = f
		if j := slices.IndexFunc(columns, func(c engine.Column) bool { return c.Field == f }); j >= 0 && columns[j].Label != "" {
			out[i] = columns[j].Label
		}
	}
	return strings.Join(out, "、")
}

// distinguishingHint 说明同键的两行差在哪里：先列可以加入键的维度字段，没有时列取值不同的其他字段。
func distinguishingHint(in conclusionDatasetInput, key []string, a, b body) string {
	dimensions := dimensionFields(in)
	var dims, others []string
	for _, c := range in.Columns {
		if slices.Contains(key, c.Field) || c.FieldID == apiRowKeyFieldID || c.Field == "__rowKey" || canonicalKeyString(a[c.Field]) == canonicalKeyString(b[c.Field]) {
			continue
		}
		if slices.Contains(dimensions, c.Field) {
			dims = append(dims, c.Field)
		} else {
			others = append(others, c.Field)
		}
	}
	switch {
	case len(dims) > 0:
		return "可用来区分的字段：" + columnLabels(in.Columns, dims[:min(len(dims), 6)])
	case len(others) > 0:
		return "没有可区分的维度字段，取值不同的字段：" + columnLabels(in.Columns, others[:min(len(others), 6)])
	}
	return "两行内容完全相同"
}

// keyTracker 沿加工步骤推导结果的唯一键。每个键是一组字段，满足任一个即可区分每一行；空键表示至多一行。
// 只有锁定过唯一键的编排才检查；已发布链路的重放只核对当次数据。
type keyTracker struct {
	locked bool
	keys   [][]string
	// ranks 记录并列名次列的排序与分区字段，用于识别「只取最新一期」。
	ranks map[string]rankBasis
}

// rankBasis 是 rank / dense_rank 名次列的依据。
type rankBasis struct{ partition, order []string }

// covered 判断这些字段是否包含某个唯一键。
func (t *keyTracker) covered(fields []string) bool {
	return slices.ContainsFunc(t.keys, func(key []string) bool {
		return !slices.ContainsFunc(key, func(f string) bool { return !slices.Contains(fields, f) })
	})
}

// add 加入一个唯一键，相同的不重复保留。
func (t *keyTracker) add(key []string) {
	key = slices.Compact(slices.Sorted(slices.Values(key)))
	if key == nil {
		key = []string{}
	}
	if !slices.ContainsFunc(t.keys, func(k []string) bool { return slices.Equal(k, key) }) {
		// 各结果集共用底层数组会互相覆盖（分组阶段并行加工），追加前截断容量。
		t.keys = append(slices.Clip(t.keys), key)
	}
}

// keep 只保留全部字段仍在的键与名次列。
func (t *keyTracker) keep(has func(string) bool) {
	missing := func(f string) bool { return !has(f) }
	t.keys = slices.DeleteFunc(slices.Clone(t.keys), func(key []string) bool { return slices.ContainsFunc(key, missing) })
	ranks := maps.Clone(t.ranks)
	maps.DeleteFunc(ranks, func(alias string, _ rankBasis) bool { return missing(alias) })
	t.ranks = ranks
}

// apply 依据一个已执行步骤的说明更新唯一键；关联或同环比所用的键不能保证唯一时返回原因。
func (t *keyTracker) apply(op string, detail body, resolve mcpProcessResolver, columns []engine.Column) error {
	if !t.locked {
		return nil
	}
	switch op {
	case "filter":
		t.filter(detail)
	case "limit":
		if n, _ := detail["count"].(int); n == 1 {
			t.keys = [][]string{{}}
		}
	case "sort":
	case "derive":
		// 原地取整会让不同的取值变得相同；新列不影响已有的键。
		field, _ := detail["field"].(string)
		t.keep(func(f string) bool { return f != field })
	case "select":
		fields, _ := detail["fields"].([]string)
		t.keep(func(f string) bool { return slices.Contains(fields, f) })
	case "aggregate", "pivot":
		group, _ := detail["groupBy"].([]string)
		t.keep(func(f string) bool { return slices.Contains(group, f) })
		t.add(group)
	case "window":
		t.window(detail)
	case "compare_period":
		partition, _ := detail["partitionBy"].([]string)
		period, _ := detail["period"].(string)
		used := append(slices.Clone(partition), period)
		if !t.covered(used) {
			return fmt.Errorf("compare_period 的 partitionBy 与 period（%s）不能保证每个对象每期只有一行，以后新增数据可能出现重复。%s", columnLabels(columns, used), t.advice(used, columns, "partitionBy"))
		}
	case "join":
		return t.join(detail, resolve)
	case "custom":
		inner, _ := detail["steps"].([]body)
		if len(inner) == 0 {
			// 脚本算子可以任意重组行，结果的键无从推导。
			t.keys, t.ranks = nil, nil
			return nil
		}
		for _, step := range inner {
			name, _ := step["op"].(string)
			d, _ := step["detail"].(body)
			if err := t.apply(name, d, resolve, columns); err != nil {
				return err
			}
		}
	default:
		t.keys, t.ranks = nil, nil
	}
	return nil
}

// filter 处理等值筛选：固定为一个取值的字段不再需要出现在键中；名次等于某值时，排序字段在分区内也已固定。
func (t *keyTracker) filter(detail body) {
	if detail["match"] != "all" {
		return
	}
	conditions, _ := detail["conditions"].([]body)
	for _, c := range conditions {
		field, _ := c["field"].(string)
		if field == "" || c["op"] != "eq" {
			continue
		}
		if list, ok := c["value"].([]any); ok && len(list) != 1 {
			continue
		}
		for _, key := range slices.Clone(t.keys) {
			if slices.Contains(key, field) {
				t.add(slices.DeleteFunc(slices.Clone(key), func(f string) bool { return f == field }))
			}
			if basis, ok := t.ranks[field]; ok {
				rest := slices.DeleteFunc(slices.Clone(key), func(f string) bool { return slices.Contains(basis.order, f) })
				t.add(append(rest, basis.partition...))
			}
		}
	}
}

// window 记录名次列：row_number 与分区字段合起来唯一，并列名次留待筛选时使用。
func (t *keyTracker) window(detail body) {
	partition, _ := detail["partitionBy"].([]string)
	orderBy, _ := detail["orderBy"].([]body)
	var order []string
	for _, o := range orderBy {
		if f, _ := o["field"].(string); f != "" {
			order = append(order, f)
		}
	}
	windows, _ := detail["windows"].([]body)
	ranks := maps.Clone(t.ranks)
	if ranks == nil {
		ranks = map[string]rankBasis{}
	}
	for _, w := range windows {
		alias, _ := w["alias"].(string)
		switch w["fn"] {
		case "row_number":
			t.add(append(slices.Clone(partition), alias))
		case "rank", "dense_rank":
			ranks[alias] = rankBasis{partition, order}
		}
	}
	t.ranks = ranks
}

// join 要求对方的关联字段包含对方的唯一键。关联不增加行，当前行的键保持不变。
func (t *keyTracker) join(detail body, resolve mcpProcessResolver) error {
	id, _ := detail["with"].(string)
	right, ok := resolve(id)
	if !ok || !right.keys.locked {
		return nil
	}
	on, _ := detail["on"].([]body)
	var used []string
	for _, k := range on {
		f, _ := k["right"].(string)
		used = append(used, f)
	}
	if right.keys.covered(used) || slices.ContainsFunc(right.paired, func(key []string) bool {
		return !slices.ContainsFunc(key, func(f string) bool { return !slices.Contains(used, f) })
	}) {
		return nil
	}
	return fmt.Errorf("关联字段「%s」不能保证 %s「%s」每个键只有一行，即使本次数据没有重复，以后新增数据也可能重复。%s",
		columnLabels(right.Columns, used), right.ID, right.Name, right.keys.advice(used, right.Columns, "on"))
}

// advice 说明离哪个唯一键最近、还缺哪些字段，以及可行的改法。汇总放在最后：不同组织的数值相加未必符合口径。
func (t *keyTracker) advice(used []string, columns []engine.Column, slot string) string {
	var missing []string
	for i, key := range t.keys {
		rest := slices.DeleteFunc(slices.Clone(key), func(f string) bool { return slices.Contains(used, f) })
		if i == 0 || len(rest) < len(missing) {
			missing = rest
		}
	}
	if len(missing) == 0 {
		return "该数据没有可用的唯一键，请先按这些字段 aggregate（核对数值是否可以相加）。"
	}
	return fmt.Sprintf("还缺少 %s（%s）：请把它们加入 %s，或先 filter 到规则要求的单一取值；只有规则允许合并这些维度时，才先按关联字段 aggregate。",
		strings.Join(missing, "、"), columnLabels(columns, missing), slot)
}

// keyContext 是交给智能体的唯一键说明。
func keyContext(t keyTracker) any {
	if !t.locked {
		return nil
	}
	if len(t.keys) == 0 {
		return []([]string){}
	}
	return t.keys
}

// chainKeyIssue 检查预览是否在锁定唯一键之后生成。旧预览含关联或同环比时，唯一只是当次数据碰巧成立，须重新编排。
func chainKeyIssue(report *topicConclusionReport) string {
	if len(report.ChainKeys) > 0 {
		return ""
	}
	for _, p := range report.ProcessedDatasets {
		if p.SupersededBy != "" {
			continue
		}
		for _, step := range p.Steps {
			if step.Op == "join" || step.Op == "compare_period" {
				return "这次预览生成时尚未锁定数据集的唯一键，新增数据后关联可能失败，请重新编排后再发布。"
			}
		}
	}
	return ""
}

// joinConflict 比较同键的两行要带入的字段，返回取值不同的字段。全部相同时取哪一行结果都一样，可以安全合并。
func joinConflict(a, b body, fields []string) []string {
	var out []string
	for _, f := range fields {
		if canonicalKeyString(a[f]) != canonicalKeyString(b[f]) {
			out = append(out, f)
		}
	}
	return out
}

// keyNotice 是进度日志中对锁定结果的说明。
func keyNotice(in conclusionDatasetInput) string {
	label := columnLabels(in.Columns, in.key.Fields)
	switch in.key.Source {
	case keyDeclared:
		return fmt.Sprintf("已锁定「%s」的唯一键：%s（作者指定）。", in.Name, label)
	case keyDatabase:
		return fmt.Sprintf("已锁定「%s」的唯一键：%s（数据库主键）。", in.Name, label)
	case keyInferred:
		return fmt.Sprintf("已锁定「%s」的唯一键：%s（按全部维度判定，可在数据范围中指定）。", in.Name, label)
	}
	return fmt.Sprintf("「%s」没有能区分每一行的字段，关联前会先汇总。", in.Name)
}
