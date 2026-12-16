package platform

import (
	"encoding/json"
	"strings"

	"rulehub/internal/engine"
)

// chainInputText 只用于服务端生成的右侧链，业务参数始终按 JSON 字面量转义。
type chainInputText string

// chainCallText 为配置编辑器和目录生成同一种可复制的调用，避免把引号、点号误当成新算子。
func chainCallText(method string, args ...any) string {
	var b strings.Builder
	if method != "datasource" {
		b.WriteByte('.')
	}
	b.WriteString(method)
	b.WriteByte('(')
	for i, arg := range args {
		if i > 0 {
			b.WriteByte(',')
		}
		if nested, ok := arg.(chainInputText); ok {
			b.WriteString(string(nested))
		} else {
			v, _ := json.Marshal(arg)
			b.Write(v)
		}
	}
	b.WriteByte(')')
	return b.String()
}

// chainName 仅在名称会解析回同一个编号时使用名称，同名或与其他编号冲突时保留稳定编号。
func chainName(names map[string]string, id string) string {
	if resolved, err := logicalID(names, names[id], "名称"); err == nil && resolved == id {
		return names[id]
	}
	return id
}

// inputText 根据授权字典还原单个来源的操作，显式展示聚合，避免把计行与计非空混淆。
func (d chainDictionary) inputText(in engine.MeasureInput) string {
	fields := d.fieldNames(in.Dataset)
	field := func(id string) string { return chainName(fields, id) }
	var b strings.Builder
	if in.Relation != nil {
		b.WriteString(d.relationText(in.Relation))
		if in.Op == "rows" {
			return b.String()
		}
		fields = map[string]string{}
		if cols, e := in.Relation.Schema(nil); e == nil {
			for _, c := range cols {
				fields[c.ID] = c.Name
			}
		}
	} else {
		b.WriteString(chainCallText("datasource", chainName(d.Datasets, in.Dataset)))
		b.WriteString(inputCalls(in.APIInputs))
	}
	for _, w := range in.Where {
		if w.Op == "eq" {
			b.WriteString(chainCallText("filter", field(w.Field), paramText(w.Param, w.Value)))
		} else {
			b.WriteString(chainCallText("filter", field(w.Field), w.Op, paramText(w.Param, w.Value)))
		}
	}
	if in.Month != "" {
		b.WriteString(chainCallText("month", field(in.Month)))
	}
	if in.SplitMonthInput != "" {
		b.WriteString(chainCallText("splitMonth", in.SplitMonthInput))
	}
	if v := in.Derive; v != nil {
		switch v.Op {
		case "case":
			b.WriteString(chainCallText("caseWhen", field(v.When.Field), v.When.Op, paramText(v.When.Param, v.When.Value), paramText(v.Param, v.Value)))
		case "coalesce":
			b.WriteString(chainCallText("coalesce", paramText(v.Param, v.Value)))
		case "cast":
			b.WriteString(chainCallText("cast"))
		}
	}
	if len(in.By) > 0 {
		keys := make([]any, len(in.By))
		for i, k := range in.By {
			keys[i] = field(k)
		}
		b.WriteString(chainCallText("group", keys...))
	}
	op := in.Op
	if op == "distinct" {
		op = "countDistinct"
	}
	if in.Field != "" {
		b.WriteString(chainCallText(op, field(in.Field)))
	} else {
		b.WriteString(chainCallText(op))
	}
	return b.String()
}

// stepText 已发布步骤按固定版本引用。草稿尚无可引用编号，核对时直接展开它的内置步骤。
func stepText(s engine.OperatorStep) string {
	switch s.Op {
	case "custom":
		if s.Custom.Version > 0 {
			return customCall(*s.Custom, s.Arguments)
		}
		var b strings.Builder
		for _, item := range s.Custom.Steps {
			b.WriteString(stepText(item))
		}
		return b.String()
	case "threshold":
		if s.Tone == "" {
			return chainCallText(s.Op, s.Compare, paramText(s.Param, s.Value), s.Notice)
		}
		return chainCallText(s.Op, s.Compare, paramText(s.Param, s.Value), s.Notice, s.Tone)
	case "having":
		return chainCallText(s.Op, s.Compare, paramText(s.Param, s.Value))
	case "compute":
		return chainCallText(s.Op, s.Expression)
	case "sort", "rank", "rowNumber", "denseRank":
		return chainCallText(s.Op, s.Order)
	case "limit":
		return chainCallText(s.Op, paramText(s.Param, s.N), s.Ties)
	case "lag", "lead", "offset":
		return chainCallText(s.Op, paramText(s.Param, s.N))
	default:
		return chainCallText(s.Op)
	}
}

// expression 从经核验的指标还原全链。前端和 Agent 均以这份实际配置为下一次修改的起点。
func (d chainDictionary) expression(m engine.Measure) string {
	var b strings.Builder
	b.WriteString(d.inputText(m.Left))
	if m.Right != nil {
		method := m.Formula
		if method == "sum" {
			method = "add"
		}
		args := []any{chainInputText(d.inputText(*m.Right))}
		if m.Join != "" {
			args = append(args, m.Join)
		}
		b.WriteString(chainCallText(method, args...))
	} else if m.Formula == "mom" || m.Formula == "yoy" {
		b.WriteString(chainCallText(m.Formula))
	}
	if m.Scale != "" {
		b.WriteString(chainCallText("scale", paramText(m.ScaleParam, m.Scale)))
	}
	for _, s := range m.ResultSteps() {
		b.WriteString(stepText(s))
	}
	return b.String()
}
