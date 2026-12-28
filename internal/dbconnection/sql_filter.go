package dbconnection

import (
	"regexp"
	"slices"
	"strings"
)

// maxSQLFilterColumns 限制一个过滤参数同时匹配的字段数量。
const maxSQLFilterColumns = 20

// sqlFilterOperators 是过滤参数可用的比较方式，contains 可以同时匹配多个字段。
var sqlFilterOperators = map[string]string{"eq": "=", "ne": "<>", "ge": ">=", "le": "<=", "in": "", "any": "", "contains": ""}

var sqlParameterName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

// SQLFilter 是独立于语句保存的过滤参数：用参数 Name 的取值按 Operator 比较输出列 Columns。
type SQLFilter struct {
	Name     string   `json:"name"`
	Operator string   `json:"operator"`
	Columns  []string `json:"columns"`
}

// FilteredSQL 将过滤参数套在原语句外层，返回实际执行的语句，原语句保持不变。
// 每个条件都可选，参数没有取值也没有默认值时去掉该条件。
func FilteredSQL(kind, text string, filters []SQLFilter) (string, error) {
	inner, err := ParseSQL(kind, text)
	if err != nil || len(filters) == 0 {
		return text, err
	}
	mark := "`"
	if kind == "oracle" {
		mark = `"`
	}
	var b strings.Builder
	b.WriteString("SELECT * FROM (\n" + strings.TrimRight(text, "; \t\r\n") + "\n) rulehub_filter\nWHERE 1 = 1")
	used := inner.Parameters()
	for _, f := range filters {
		sign, known := sqlFilterOperators[f.Operator]
		switch {
		case !sqlParameterName.MatchString(f.Name):
			return "", sqlErrorf("过滤参数名“%s”须以英文字母开头，只能包含字母、数字和下划线", f.Name)
		case slices.ContainsFunc(used, func(v string) bool { return strings.EqualFold(v, f.Name) }):
			return "", sqlErrorf("过滤参数 %s 与语句或其他过滤参数重名", f.Name)
		case !known:
			return "", sqlErrorf("过滤参数 %s 的条件无效", f.Name)
		case len(f.Columns) == 0 || len(f.Columns) > maxSQLFilterColumns || f.Operator != "contains" && len(f.Columns) > 1:
			return "", sqlErrorf("请为过滤参数 %s 选择匹配字段，只有模糊匹配可以选择多个，最多 %d 个", f.Name, maxSQLFilterColumns)
		}
		used = append(used, f.Name)
		parts := make([]string, len(f.Columns))
		for i, name := range f.Columns {
			if !ValidIdentifier(name) {
				return "", sqlErrorf("过滤参数 %s 的匹配字段无效", f.Name)
			}
			column := "rulehub_filter." + mark + strings.ReplaceAll(name, mark, mark+mark) + mark
			switch f.Operator {
			case "in":
				parts[i] = column + " IN (:" + f.Name + ")"
			case "any":
				parts[i] = hasAnyCall + "(" + column + ", :" + f.Name + ")"
			case "contains":
				// 与 LIKE '%取值%' 等价，取值中的 % 和 _ 按普通文字处理。
				parts[i] = "INSTR(" + column + ", :" + f.Name + ") > 0"
			default:
				parts[i] = column + " " + sign + " :" + f.Name
			}
		}
		b.WriteString("\n  [[AND (" + strings.Join(parts, " OR ") + ")]]")
	}
	return b.String(), nil
}
