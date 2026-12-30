package engine

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// 相对时间：规则保存「本月」「最近 30 天」这类范围本身，每次执行时按当天换算成起止日期，发布后的规则因此随日期推移。
// 范围一律换算为「不早于起点、早于终点」，终点不含在内，日期与带时刻的时间都适用。

// RelativeRange 是一种相对时间范围。Unit 是边界落在的粒度（day、month、year），决定哪些日期写法可以使用；
// Counted 表示需要填写数量 N。
type RelativeRange struct {
	Label   string
	Unit    string
	Counted bool
}

// RelativeRanges 是支持的相对时间范围。
var RelativeRanges = map[string]RelativeRange{
	"today": {Label: "今天", Unit: "day"}, "yesterday": {Label: "昨天", Unit: "day"},
	"this_week": {Label: "本周", Unit: "day"}, "last_week": {Label: "上周", Unit: "day"},
	"last_days":  {Label: "最近 %d 天", Unit: "day", Counted: true},
	"this_month": {Label: "本月", Unit: "month"}, "last_month": {Label: "上月", Unit: "month"},
	"last_months":  {Label: "最近 %d 个月", Unit: "month", Counted: true},
	"this_quarter": {Label: "本季度", Unit: "month"}, "last_quarter": {Label: "上季度", Unit: "month"},
	"this_year": {Label: "今年", Unit: "year"}, "last_year": {Label: "去年", Unit: "year"},
}

// 字段中日期的写法。空值为标准写法 2026-12-30（可带时刻）；其余用于以文字或整数保存日期的字段。
const (
	DateFormatISO          = ""
	DateFormatMonth        = "month"         // 2026-12
	DateFormatCompact      = "compact"       // 20261230
	DateFormatCompactMonth = "compact_month" // 202612
	DateFormatSlash        = "slash"         // 2026/12/30
	DateFormatYear         = "year"          // 2026
	// DateFormatTimestamp 用于时间戳字段：平台以 UTC 文字保存时刻，边界也换算成同样的写法。由平台按字段类型选定。
	DateFormatTimestamp = "timestamp"
)

// dateFormatUnits 是各写法能表示的最细粒度。
var dateFormatUnits = map[string]string{DateFormatISO: "day", DateFormatTimestamp: "day", DateFormatCompact: "day", DateFormatSlash: "day",
	DateFormatMonth: "month", DateFormatCompactMonth: "month", DateFormatYear: "year"}

// dateUnitRank 比较粒度的粗细，数字越大越粗。
var dateUnitRank = map[string]int{"day": 0, "month": 1, "year": 2}

// RelativeLabel 是相对时间范围的文字，如「最近 30 天」。
func RelativeLabel(name string, count int) string {
	r := RelativeRanges[name]
	if r.Counted {
		return fmt.Sprintf(r.Label, count)
	}
	return r.Label
}

// relativeTimeProblem 检查相对时间条件：范围有效、数量合理，且字段的日期写法足够细（只到月份的字段不能按天筛选）。
func relativeTimeProblem(t StructuredTerm) string {
	name, _ := t.Value.(string)
	r, ok := RelativeRanges[name]
	unit, known := dateFormatUnits[t.Format]
	switch {
	case !ok:
		return "请选择时间范围"
	case !known:
		return "日期写法无效，请重新选择"
	case r.Counted && (t.Count < 1 || t.Count > 3660):
		return "时间范围的数量须在 1 到 3660 之间"
	case dateUnitRank[unit] > dateUnitRank[r.Unit]:
		return "这个字段的日期只精确到" + map[string]string{"month": "月份", "year": "年份"}[unit] + "，不能使用「" + RelativeLabel(name, t.Count) + "」"
	}
	return ""
}

// relativeBounds 返回范围的起点与终点（不含终点）。now 须已换算到业务时区；一周从星期一开始。
func relativeBounds(name string, count int, now time.Time) (start, end time.Time, ok bool) {
	y, m, d := now.Date()
	day := func(offset int) time.Time { return time.Date(y, m, d+offset, 0, 0, 0, 0, time.UTC) }
	month := func(offset int) time.Time { return time.Date(y, m+time.Month(offset), 1, 0, 0, 0, 0, time.UTC) }
	year := func(offset int) time.Time { return time.Date(y+offset, 1, 1, 0, 0, 0, 0, time.UTC) }
	monday := -((int(now.Weekday()) + 6) % 7)
	quarter := -(int(m) - 1) % 3
	switch name {
	case "today":
		return day(0), day(1), true
	case "yesterday":
		return day(-1), day(0), true
	case "this_week":
		return day(monday), day(monday + 7), true
	case "last_week":
		return day(monday - 7), day(monday), true
	case "last_days":
		return day(1 - count), day(1), count > 0
	case "this_month":
		return month(0), month(1), true
	case "last_month":
		return month(-1), month(0), true
	case "last_months":
		return month(1 - count), month(1), count > 0
	case "this_quarter":
		return month(quarter), month(quarter + 3), true
	case "last_quarter":
		return month(quarter - 3), month(quarter), true
	case "this_year":
		return year(0), year(1), true
	case "last_year":
		return year(-1), year(0), true
	}
	return start, end, false
}

// relativeDatePrefix 标明参数引用是相对日期而不是单元参数；$ 不会出现在参数编码中，因此不会与作者的参数重名。
const relativeDatePrefix = "$date:"

// RelativeDateRef 返回一个相对日期的引用，写在加工步骤的条件值中，执行时由 ResolveRelativeDate 换算。
// edge 为 start 或 end。
func RelativeDateRef(t StructuredTerm, edge string) string {
	name, _ := t.Value.(string)
	return fmt.Sprintf("{param:%s%s:%d:%s:%s}", relativeDatePrefix, name, t.Count, edge, t.Format)
}

// ResolveRelativeDate 把相对日期的引用（不含花括号与 param:）换算成字段写法的日期文字。
// ok 为假表示不是相对日期的引用；是引用但写法无效时返回错误。
func ResolveRelativeDate(ref string, now time.Time) (value string, ok bool, err error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(ref), relativeDatePrefix)
	if !ok {
		return "", false, nil
	}
	parts := strings.Split(rest, ":")
	if len(parts) != 4 {
		return "", true, fmt.Errorf("相对时间 %q 的写法无效", ref)
	}
	count, _ := strconv.Atoi(parts[1])
	location, err := time.LoadLocation(DefaultTimestampTimeZone)
	if err != nil {
		return "", true, err
	}
	start, end, found := relativeBounds(parts[0], count, now.In(location))
	if !found {
		return "", true, fmt.Errorf("相对时间 %q 的写法无效", ref)
	}
	at := start
	if parts[2] == "end" {
		at = end
	}
	if parts[3] == DateFormatTimestamp {
		wall := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, location)
		return wall.UTC().Format(time.RFC3339), true, nil
	}
	layout := map[string]string{DateFormatMonth: "2006-01", DateFormatCompact: "20060102", DateFormatCompactMonth: "200601",
		DateFormatSlash: "2006/01/02", DateFormatYear: "2006"}[parts[3]]
	if layout == "" {
		layout = "2006-01-02"
		// 边界落在月初时只写到月份：按文字比较对「2026-12-05」与「2026-12」两种写法都成立。
		if RelativeRanges[parts[0]].Unit != "day" {
			layout = "2006-01"
		}
	}
	return at.Format(layout), true, nil
}
