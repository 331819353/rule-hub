package platform

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// 规则用业务语言写取值（「2026年1月」「工程渠道」），数据里是固定写法（「2026-01」）。写法不同的条件命中不了任何一行：
// 两次独立理解会被当成分歧反复复核，核对时又会把正确的加工判错。本文件把取值统一成字段的实际写法。

var (
	periodMonth   = regexp.MustCompile(`^(\d{4})([-/.]?)(\d{1,2})$`)
	periodMonthCN = regexp.MustCompile(`^(\d{4})年(\d{1,2})月$`)
	dashedMonth   = regexp.MustCompile(`^\d{4}-\d{2}$`)
	compactMonth  = regexp.MustCompile(`^\d{6}$`)
)

// monthOf 读出明确写明年月的文字，支持 2026-01、2026/1、202601 与 2026年1月。
func monthOf(text string) (year, month int, ok bool) {
	for _, p := range []*regexp.Regexp{periodMonth, periodMonthCN} {
		m := p.FindStringSubmatch(text)
		if m == nil {
			continue
		}
		year, _ = strconv.Atoi(m[1])
		month, _ = strconv.Atoi(m[len(m)-1])
		if month >= 1 && month <= 12 {
			return year, month, true
		}
	}
	return 0, 0, false
}

// vocabularyValue 把一个文本取值换成字段的写法。known 是字段出现过的取值，complete 表示已列全。
// 月份按字段统一的格式改写，即使该月暂时没有数据；其他取值只在列全、且恰好一个实际取值与它互相包含时替换。
// 纯字母数字的编码不按包含关系猜测。不需要或无法确定时返回原文。
func vocabularyValue(text string, known []string, complete bool) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || len(known) == 0 || slices.Contains(known, trimmed) || strings.Contains(trimmed, "{") {
		return text
	}
	if year, month, ok := monthOf(trimmed); ok {
		every := func(p *regexp.Regexp) bool {
			return !slices.ContainsFunc(known, func(v string) bool { _, _, isMonth := monthOf(v); return !isMonth || !p.MatchString(v) })
		}
		switch {
		case every(dashedMonth):
			return fmt.Sprintf("%04d-%02d", year, month)
		case every(compactMonth):
			return fmt.Sprintf("%04d%02d", year, month)
		case every(periodMonthCN):
			// 中文写法可能补零，也可能不补，以字段实际出现的为准。
			for _, v := range known {
				if y, m, _ := monthOf(v); y == year && m == month {
					return v
				}
			}
		}
		return text
	}
	runes := len([]rune(trimmed))
	if !complete || runes < 2 || runes == len(trimmed) {
		return text
	}
	match, n := "", 0
	for _, actual := range known {
		if strings.Contains(actual, trimmed) || len([]rune(actual)) >= 2 && strings.Contains(trimmed, actual) {
			match, n = actual, n+1
		}
	}
	if n != 1 {
		return text
	}
	return match
}

// vocabularyCondition 对等值与列表条件的取值逐个套用 vocabularyValue，其他运算符（如 contains）按原样保留。
func vocabularyCondition(op string, value any, known []string, complete bool) any {
	if op, ok := normalizeFilterOp(op); !ok || !slices.Contains([]string{"eq", "ne", "in", "not_in"}, op) {
		return value
	}
	switch v := value.(type) {
	case string:
		return vocabularyValue(v, known, complete)
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
			if text, ok := item.(string); ok {
				out[i] = vocabularyValue(text, known, complete)
			}
		}
		return out
	}
	return value
}

// fieldVocabulary 取出字段字典登记的取值，以及是否已列全。
func fieldVocabulary(ds optimizationDataset, field string) (known []string, complete bool) {
	for _, f := range ds.Fields {
		if f.Field != field {
			continue
		}
		for _, e := range f.Enum {
			known = append(known, cellText(e))
		}
		if len(known) > 0 {
			return known, true
		}
		return f.SampleValues, !f.SamplesPartial
	}
	return nil, false
}
