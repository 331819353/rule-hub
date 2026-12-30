package platform

import (
	"encoding/json"
	"fmt"
	"math/big"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"rulehub/internal/engine"
)

// periodStyle 是期间字段的一种写法：kind 为字段类型，step 为期间长度，write 把期间的第一天写成取值。
type periodStyle struct {
	name, kind, step string
	write            func(time.Time) any
}

// periodStyles 是数据中常见的期间写法。
func periodStyles() []periodStyle {
	text := func(layout string) func(time.Time) any { return func(d time.Time) any { return d.Format(layout) } }
	quarter := func(format string) func(time.Time) any {
		return func(d time.Time) any { return fmt.Sprintf(format, d.Year(), (int(d.Month())+2)/3) }
	}
	return []periodStyle{
		{"2026-01", "string", "month", text("2006-01")}, {"202601", "string", "month", text("200601")}, {"2026/01", "string", "month", text("2006/01")},
		{"2026年01月", "string", "month", text("2006年01月")}, {"2026年1月", "string", "month", text("2006年1月")}, {"2026-1", "string", "month", text("2006-1")},
		{"整数 202601", "integer", "month", func(d time.Time) any { return json.Number(d.Format("200601")) }},
		{"2026-01-05", "string", "day", text("2006-01-02")}, {"日期", "date", "day", text("2006-01-02")}, {"20260105", "string", "day", text("20060102")},
		{"2026/1/5", "string", "day", text("2006/1/2")}, {"2026/01/05", "string", "day", text("2006/01/02")},
		{"整数 20260105", "integer", "day", func(d time.Time) any { return json.Number(d.Format("20060102")) }},
		{"月初日期", "date", "month", text("2006-01-02")}, {"月初文字", "string", "month", text("2006-01-02")},
		{"时间", "timestamp", "day", text("2006-01-02T15:04:05Z")},
		{"2026Q1", "string", "quarter", quarter("%dQ%d")}, {"2026-Q1", "string", "quarter", quarter("%d-Q%d")}, {"2026年第1季度", "string", "quarter", quarter("%d年第%d季度")},
		{"2026-W05", "string", "week", func(d time.Time) any { y, w := d.ISOWeek(); return fmt.Sprintf("%d-W%02d", y, w) }},
		{"2026", "string", "year", text("2006")}, {"整数 2026", "integer", "year", func(d time.Time) any { return json.Number(d.Format("2006")) }},
	}
}

// shift 把期间的第一天移动 n 期。
func (s periodStyle) shift(d time.Time, n int) time.Time {
	switch s.step {
	case "year":
		return d.AddDate(n, 0, 0)
	case "quarter":
		return d.AddDate(0, 3*n, 0)
	case "month":
		return d.AddDate(0, n, 0)
	case "week":
		return d.AddDate(0, 0, 7*n)
	}
	return d.AddDate(0, 0, n)
}

// periodColumns 是期间测试的字段。
func periodColumns(kind string) []engine.Column {
	return []engine.Column{{FieldID: "region", Field: "区域", Label: "区域", Type: "string"}, {FieldID: "period", Field: "期间", Label: "期间", Type: kind},
		{FieldID: "sales", Field: "销售额", Label: "销售额", Type: "decimal"}}
}

// TestStructuredPeriodStyles: 期间写成各种常见格式时，环比、同比、累计、按期间排序与连续增长都按时间先后计算。
func TestStructuredPeriodStyles(t *testing.T) {
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", processSocket(t))
	for _, style := range periodStyles() {
		t.Run(style.name, func(t *testing.T) {
			start := map[string]time.Time{"year": time.Date(2014, 1, 1, 0, 0, 0, 0, time.UTC), "quarter": time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC),
				"month": time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), "week": time.Date(2025, 9, 1, 0, 0, 0, 0, time.UTC), "day": time.Date(2025, 12, 25, 0, 0, 0, 0, time.UTC)}[style.step]
			const n = 14
			data := oracleData{columns: periodColumns(style.kind)}
			var days []time.Time
			values := map[string]*big.Rat{}
			for i := range n {
				d := style.shift(start, i)
				days = append(days, d)
				// 逐期递增，但每期的增幅不同，任何一处次序错误都会改变结果。
				v := int64(100 + i*i*7 + i)
				values[fmt.Sprint(style.write(d))] = big.NewRat(v, 1)
				data.orders = append(data.orders, body{"区域": "华东", "期间": style.write(d), "销售额": json.Number(fmt.Sprint(v))})
			}
			if style.step == "day" {
				// 去年同日另给一行，供同比使用。
				d := time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)
				days = append([]time.Time{d}, days...)
				values[fmt.Sprint(style.write(d))] = big.NewRat(90, 1)
				data.orders = append(data.orders, body{"区域": "华东", "期间": style.write(d), "销售额": json.Number("90")})
			}
			rand.New(rand.NewSource(7)).Shuffle(len(data.orders), func(i, j int) { data.orders[i], data.orders[j] = data.orders[j], data.orders[i] })
			sum := func(id, transform string) engine.StructuredMetric {
				return engine.StructuredMetric{ID: id, Transform: transform, StructuredSubject: engine.StructuredSubject{Aggregation: "sum", FieldID: "sales"}}
			}
			rows, _, issues, err := runChain(t, analysisRule("r", func(r *engine.StructuredRule) {
				r.Dimensions, r.PeriodFieldID = []string{"region", "period"}, "period"
				r.Metrics = []engine.StructuredMetric{sum("a", "cumulative"), sum("b", "mom"), sum("c", "yoy")}
				r.Sort = []engine.StructuredSort{{Ref: "period", Direction: "asc"}}
			}), data, true)
			if err != nil || len(issues) > 0 {
				t.Fatal(err, issues)
			}
			if len(rows) != len(days) {
				t.Fatalf("rows = %d, want %d", len(rows), len(days))
			}
			total := new(big.Rat)
			for i, d := range days {
				key := fmt.Sprint(style.write(d))
				v := values[key]
				total.Add(total, v)
				change := func(base time.Time) string {
					b := values[fmt.Sprint(style.write(base))]
					if b == nil {
						return "<nil>"
					}
					x := new(big.Rat).Mul(new(big.Rat).Quo(new(big.Rat).Sub(v, b), b), big.NewRat(100, 1))
					return oracleShow(sixDigits(x))
				}
				year := d.AddDate(-1, 0, 0)
				if style.step == "week" {
					year = d.AddDate(0, 0, -7*52)
				}
				want := []string{oracleShow(total), change(style.shift(d, -1)), change(year)}
				var got []string
				for _, f := range []string{"销售额合计累计", "销售额合计_环比", "销售额合计_同比"} {
					x, ok := parseMCPRat(rows[i][f])
					if !ok || rows[i][f] == nil {
						got = append(got, "<nil>")
						continue
					}
					got = append(got, oracleShow(x))
				}
				if !slices.Equal(got, want) {
					t.Errorf("row %d %v (%s): got %v, want %v", i, rows[i]["期间"], key, got, want)
				}
			}
			rows, _, issues, err = runChain(t, engine.StructuredRule{RuleID: "r", Enabled: true, DatasetID: "orders", Kind: engine.StructuredKindTrend, Dimensions: []string{"region"},
				Subject: engine.StructuredSubject{Aggregation: "sum", FieldID: "sales"}, Condition: engine.StructuredCondition{Operator: "rising", PeriodFieldID: "period"}, Action: engine.StructuredAction{Type: "keep"}}, data, true)
			if err != nil || len(issues) > 0 || len(rows) != 1 {
				t.Errorf("rising: %v %v %v", rows, issues, err)
			}
		})
	}
}

// TestStructuredRelativeStyles: 各相对时间范围用于各种日期写法时，选出的正是范围内的日期。
func TestStructuredRelativeStyles(t *testing.T) {
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", processSocket(t))
	defer func(now func() time.Time) { relativeNow = now }(relativeNow)
	// 北京时间 2026-03-18（周三）凌晨，此时世界时仍是前一天。
	relativeNow = func() time.Time { return time.Date(2026, 3, 17, 18, 0, 0, 0, time.UTC) }
	day := func(m, d int) time.Time { return time.Date(2026, time.Month(m), d, 0, 0, 0, 0, time.UTC) }
	ranges := map[string][3]any{"today": {day(3, 18), day(3, 19), "day"}, "yesterday": {day(3, 17), day(3, 18), "day"}, "this_week": {day(3, 16), day(3, 23), "day"}, "last_week": {day(3, 9), day(3, 16), "day"},
		"last_days": {day(3, 16), day(3, 19), "day"}, "this_month": {day(3, 1), day(4, 1), "month"}, "last_month": {day(2, 1), day(3, 1), "month"}, "last_months": {day(1, 1), day(4, 1), "month"},
		"this_quarter": {day(1, 1), day(4, 1), "month"}, "last_quarter": {day(-2, 1), day(1, 1), "month"}, "this_year": {day(1, 1), day(13, 1), "year"}, "last_year": {day(-11, 1), day(1, 1), "year"}}
	rank := map[string]int{"day": 0, "month": 1, "year": 2}
	styles := []struct{ format, kind, layout, unit string }{{"", "date", "2006-01-02", "day"}, {"", "string", "2006-01-02", "day"}, {"month", "string", "2006-01", "month"}, {"compact", "string", "20060102", "day"},
		{"compact", "integer", "20060102", "day"}, {"compact_month", "string", "200601", "month"}, {"compact_month", "integer", "200601", "month"}, {"slash", "string", "2006/01/02", "day"},
		{"year", "string", "2006", "year"}, {"year", "integer", "2006", "year"}, {"", "timestamp", "2006-01-02T15:04:05Z", "day"}}
	for _, style := range styles {
		data := oracleData{columns: periodColumns(style.kind)}
		dates := map[string]time.Time{}
		for d := day(-13, 1); d.Before(day(14, 1)); d = d.AddDate(0, 0, 1) {
			wall := d
			if style.kind == "timestamp" {
				// 时间戳按北京时间落在当天正午。
				d = d.Add(4 * time.Hour)
			}
			key := d.Format(style.layout)
			d = wall
			if _, ok := dates[key]; ok {
				continue
			}
			dates[key] = wall
			var v any = key
			if style.kind == "integer" {
				v = json.Number(key)
			}
			data.orders = append(data.orders, body{"区域": "华东", "期间": v, "销售额": json.Number("1")})
		}
		for name, one := range ranges {
			if rank[style.unit] > rank[one[2].(string)] {
				continue // 写法不够细，页面不提供这个范围
			}
			cond := engine.StructuredTerm{Ref: "period", Operator: "within", Value: name, Format: style.format}
			if strings.HasPrefix(name, "last_days") || name == "last_months" {
				cond.Count = 3
			}
			rows, _, issues, err := runChain(t, analysisRule("r", func(r *engine.StructuredRule) {
				scope := when("", cond)
				r.Scope, r.Sort = &scope, []engine.StructuredSort{{Ref: "period", Direction: "asc"}}
			}), data, false)
			if err != nil || len(issues) > 0 {
				t.Errorf("%s %s %s: %v %v", style.kind, style.layout, name, err, issues)
				continue
			}
			want := 0
			for _, d := range dates {
				if !d.Before(one[0].(time.Time)) && d.Before(one[1].(time.Time)) {
					want++
				}
			}
			if len(rows) != want {
				t.Errorf("%s %s %s: %d rows, want %d", style.kind, style.layout, name, len(rows), want)
			}
		}
	}
}

// TestStructuredSpecialText: 字段名带单位与符号、比较值带花括号、引号、百分号或首尾空格时，按原文比较与计算；无法按原文使用的在配置时指出。
func TestStructuredSpecialText(t *testing.T) {
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", processSocket(t))
	names := []string{"收入预算(万元)", "占比%", "a.b", "销售 额", "同比+1", "金额/元", "名称'x", `引"号`, "A-B", "sum", "if", "1月收入"}
	texts := []string{"{区域}", "a{b", "100%", "it's", `"x"`, `a\b`, "甲_乙", "2026", "1.0", "true", "null", "*", "甲,乙"}
	for _, name := range names {
		data := oracleData{columns: []engine.Column{{FieldID: "region", Field: "分类 " + name, Label: "分类 " + name, Type: "string"}, {FieldID: "sales", Field: name, Label: name, Type: "decimal"}}}
		for i, text := range texts {
			data.orders = append(data.orders, body{"分类 " + name: text, name: json.Number(fmt.Sprint(i + 1))})
		}
		rows, _, issues, err := runChain(t, analysisRule("r", func(r *engine.StructuredRule) {
			r.Dimensions = []string{"region"}
			r.Metrics = []engine.StructuredMetric{{ID: "a", StructuredSubject: engine.StructuredSubject{Aggregation: "sum", FieldID: "sales"}},
				{ID: "b", Name: "加一", StructuredSubject: engine.StructuredSubject{Aggregation: "sum", FieldID: "metric:a", Operator: "+", RightValue: 1}}}
			r.Filters = []engine.StructuredFilter{{Action: "keep", StructuredGroup: when("", term("metric:b", "gt", 5))}}
		}), data, true)
		if err != nil || len(issues) > 0 || len(rows) != len(texts)-4 {
			t.Errorf("field %s: %d rows, %v %v", name, len(rows), issues, err)
		}
	}
	for i, text := range texts {
		data := oracleData{}
		for j, other := range texts {
			data.orders = append(data.orders, oracleOrder(other, fmt.Sprint(j), "1"))
		}
		for op, want := range map[string]int{"eq": 1, "ne": len(texts) - 1, "in": 1, "not_in": len(texts) - 1} {
			var value any = text
			if strings.HasSuffix(op, "in") {
				value = []any{text}
			}
			rows, _, issues, err := runChain(t, analysisRule("r", func(r *engine.StructuredRule) {
				r.Filters = []engine.StructuredFilter{{Action: "keep", StructuredGroup: when("", term("region", op, value))}}
			}), data, false)
			if strings.HasPrefix(text, "{") {
				// 整段写在花括号中的文字在加工步骤中表示引用，配置时即指出。
				if len(issues) == 0 {
					t.Errorf("text %s %s accepted", op, text)
				}
				continue
			}
			if err != nil || len(issues) > 0 || len(rows) != want {
				t.Errorf("text %d %s %s: %d rows, want %d, %v %v", i, op, text, len(rows), want, issues, err)
			}
		}
		// 标记值按原文写入结果。
		rows, _, issues, err := runChain(t, analysisRule("r", func(r *engine.StructuredRule) {
			r.Tags = []engine.StructuredTag{{Label: "标记", Default: "其余", Cases: []engine.StructuredCase{{Value: text, StructuredGroup: when("", term("sales", "gte", 0))}}}}
		}), data, false)
		if strings.Contains(text, "{") || text == "null" {
			if len(issues) == 0 {
				t.Errorf("tag %s accepted", text)
			}
			continue
		}
		if err != nil || len(issues) > 0 || len(rows) == 0 || fmt.Sprint(rows[0]["标记"]) != text {
			t.Errorf("tag %s: %v %v %v", text, rows[:min(1, len(rows))], issues, err)
		}
	}
}
