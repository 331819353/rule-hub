package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// relInt 检查窗口偏移、字符串范围及日期参数，禁止截断小数参数。
func relInt(v any, lo, hi int) (int, error) {
	n, ok := v.(*big.Rat)
	if !ok || !n.IsInt() || !n.Num().IsInt64() || n.Num().Int64() < int64(lo) || n.Num().Int64() > int64(hi) {
		return 0, fmt.Errorf("需要 %d 至 %d 之间的整数", lo, hi)
	}
	return int(n.Num().Int64()), nil
}

// relRat 统一表示参与表达式的整型值。
func relRat(n int) *big.Rat { return big.NewRat(int64(n), 1) }

// relBound 拦截过长字符串及大整数，避免递归求值使单个单元格耗尽资源。
func relBound(v any) (any, error) {
	switch x := v.(type) {
	case *big.Rat:
		if x.Num().BitLen()+x.Denom().BitLen() > 2048 {
			return nil, errors.New("数值超出精度预算")
		}
	case string:
		if len(x) > 65536 {
			return nil, errors.New("单个派生值超过 64 KiB")
		}
	}
	return v, nil
}

// eval 实现三值逻辑与短路，未选择的 CASE 分支不会触发除零或强制转换错误。
func (x *relExpr) eval(row []any) (any, error) {
	switch x.op {
	case "field":
		return row[x.index], nil
	case "literal":
		return x.literal, nil
	}
	args := make([]any, len(x.args))
	unknown := false
	for i, a := range x.args {
		if x.op == "case" && i%2 == 1 {
			continue
		}
		v, err := a.eval(row)
		if err != nil {
			return nil, err
		}
		args[i] = v
		switch x.op {
		case "case":
			if i == len(args)-1 {
				return v, nil
			}
			if v == true {
				return x.args[i+1].eval(row)
			}
		case "coalesce":
			if v != nil {
				return v, nil
			}
		case "and":
			if v == false {
				return false, nil
			}
		case "or":
			if v == true {
				return true, nil
			}
		case "in":
			if i > 0 && v != nil && args[0] != nil && relCompare(args[0], v) == 0 {
				return true, nil
			}
		case "between":
			if i > 0 && v != nil && args[0] != nil {
				cmp := relCompare(args[0], v)
				if i == 1 && cmp < 0 || i == 2 && cmp > 0 {
					return false, nil
				}
			}
		}
		unknown = unknown || v == nil
	}
	v := args[0]
	switch x.op {
	case "isnull":
		return v == nil, nil
	case "different":
		return relCompare(v, args[1]) != 0, nil
	case "nullif":
		if relCompare(v, args[1]) == 0 {
			return nil, nil
		}
		return v, nil
	case "greatest", "least":
		// 沿用 PostgreSQL 的空值规则，只有全部为空时返回 NULL。
		for _, w := range args[1:] {
			if w == nil {
				continue
			}
			if c := relCompare(v, w); v == nil || x.op == "least" && c > 0 || x.op == "greatest" && c < 0 {
				v = w
			}
		}
		return v, nil
	case "concat", "concat_ws":
		sep := ""
		if x.op == "concat_ws" {
			if v == nil {
				return nil, nil
			}
			sep = relText(v)
			args = args[1:]
		}
		parts := []string{}
		for _, a := range args {
			if a != nil {
				parts = append(parts, relText(a))
			}
		}
		return relBound(strings.Join(parts, sep))
	}
	if unknown {
		return nil, nil
	}
	switch x.op {
	case "and", "between":
		return true, nil
	case "or", "in":
		return false, nil
	case "not":
		return v == false, nil
	case "=", "!=", "<>", ">", ">=", "<", "<=":
		return compareOp(relCompare(v, args[1]), map[string]string{"=": "eq", "!=": "ne", "<>": "ne", ">": "gt", ">=": "gte", "<": "lt", "<=": "lte"}[x.op]), nil
	case "||":
		return relBound(relText(v) + relText(args[1]))
	}
	if strings.HasPrefix(x.op, "cast_") {
		return relCast(v, x.kind)
	}
	switch x.op {
	case "year", "month", "day", "quarter", "weekday", "datediff", "date_trunc", "date_add":
		return relDate(x.op, args)
	}
	if x.kind == "decimal" {
		return relMath(x.op, args)
	}
	return relString(x.op, args)
}

// relCast 只支持平台类型，类型转换失败终止整条查询。
func relCast(v any, kind string) (any, error) {
	s := relText(v)
	switch kind {
	case "string":
		return relBound(s)
	case "integer", "decimal":
		n, ok := v.(*big.Rat)
		if !ok {
			n = decimalOperand(strings.TrimSpace(s))
		}
		if n != nil {
			if kind == "integer" {
				n = new(big.Rat).SetInt(new(big.Int).Quo(n.Num(), n.Denom()))
			}
			return n, nil
		}
	case "boolean":
		switch strings.ToLower(s) {
		case "true", "1":
			return true, nil
		case "false", "0":
			return false, nil
		}
	case "date", "timestamp":
		if t, e := relParseDate(s); e == nil {
			if kind == "date" {
				return t.Format(time.DateOnly), nil
			}
			return relTimestamp{t}, nil
		}
	}
	return nil, fmt.Errorf("无法转换为 %s", kind)
}

// errDivideByZero 由两套执行引擎共用，保证报错文字相同。
var errDivideByZero = errors.New("除数为零，请显式使用 NULLIF 或 CASE")

// relMath 算术、余数和截断使用有理数，平方根用限定精度计算。
func relMath(op string, a []any) (any, error) {
	n, ok := a[0].(*big.Rat)
	if !ok {
		return nil, errors.New("数值表达式输入无效")
	}
	var b *big.Rat
	if len(a) > 1 {
		b, ok = a[1].(*big.Rat)
		if !ok {
			return nil, errors.New("数值参数无效")
		}
	}
	v := new(big.Rat).Set(n)
	switch op {
	case "pos":
	case "neg":
		v.Neg(n)
	case "+":
		v.Add(n, b)
	case "-":
		v.Sub(n, b)
	case "*":
		v.Mul(n, b)
	case "/", "%", "mod":
		if b.Sign() == 0 {
			return nil, errDivideByZero
		}
		v.Quo(n, b)
		if op != "/" {
			v.SetInt(new(big.Int).Quo(v.Num(), v.Denom()))
			v.Mul(v, b)
			v.Sub(n, v)
		}
	case "power":
		e, err := relInt(b, -32, 32)
		if err != nil {
			return nil, err
		}
		if e < 0 {
			if v.Sign() == 0 {
				return nil, errors.New("零不能取负整数次幂")
			}
			v.Inv(v)
			e = -e
		}
		base := new(big.Rat).Set(v)
		v.SetInt64(1)
		for range e {
			v.Mul(v, base)
			if _, err = relBound(v); err != nil {
				return nil, err
			}
		}
	case "sqrt":
		if n.Sign() < 0 {
			return nil, errors.New("不能对负数开平方")
		}
		f := new(big.Float).SetPrec(256).SetRat(n)
		v.SetString(f.Sqrt(f).Text('f', 24))
	case "abs":
		v.Abs(n)
	case "sign":
		return relRat(v.Sign()), nil
	case "ceil", "ceiling", "floor":
		if !n.IsInt() {
			v.SetInt(new(big.Int).Quo(n.Num(), n.Denom()))
			if op == "floor" && n.Sign() < 0 || op != "floor" && n.Sign() > 0 {
				v.Add(v, relRat(n.Sign()))
			}
		}
	case "round", "trunc":
		places := 0
		var err error
		if b != nil {
			places, err = relInt(b, -24, 24)
			if err != nil {
				return nil, err
			}
		}
		scale := new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(max(places, -places))), nil))
		if places < 0 {
			scale.Inv(scale)
		}
		v.Mul(v, scale)
		if op == "round" {
			v.SetString(v.FloatString(0))
		} else {
			v.SetInt(new(big.Int).Quo(v.Num(), v.Denom()))
		}
		v.Quo(v, scale)
	default:
		return nil, errors.New("未知算术运算")
	}
	return relBound(v)
}

// relString 字符串位置从 1 起，按 Unicode 字符计量。LIKE 的通配符只允许 % 与 _。
func relString(op string, a []any) (any, error) {
	s := relText(a[0])
	var b string
	if len(a) > 1 {
		b = relText(a[1])
	}
	switch op {
	case "lower":
		return relBound(strings.ToLower(s))
	case "upper":
		return relBound(strings.ToUpper(s))
	case "trim":
		return strings.TrimSpace(s), nil
	case "ltrim":
		return strings.TrimLeftFunc(s, unicode.IsSpace), nil
	case "rtrim":
		return strings.TrimRightFunc(s, unicode.IsSpace), nil
	case "length", "char_length":
		return relRat(utf8.RuneCountInString(s)), nil
	case "octet_length":
		return relRat(len(s)), nil
	case "contains":
		return strings.Contains(s, b), nil
	case "starts_with":
		return strings.HasPrefix(s, b), nil
	case "ends_with":
		return strings.HasSuffix(s, b), nil
	case "replace":
		if b == "" {
			return s, nil
		}
		repl := relText(a[2])
		if len(s)+strings.Count(s, b)*max(0, len(repl)-len(b)) > 65536 {
			return nil, errors.New("文本替换超出预算")
		}
		return strings.ReplaceAll(s, b, repl), nil
	case "split_part":
		n, err := relInt(a[2], 1, 65536)
		if err != nil {
			return nil, err
		}
		if b == "" {
			return nil, errors.New("分隔符不能为空")
		}
		parts := strings.Split(s, b)
		if len(parts) < n {
			return "", nil
		}
		return parts[n-1], nil
	case "left", "right", "substr", "substring":
		text := []rune(s)
		n, err := relInt(a[1], 0, 65536)
		if err != nil {
			return nil, err
		}
		if op == "left" {
			return string(text[:min(n, len(text))]), nil
		}
		if op == "right" {
			return string(text[max(0, len(text)-n):]), nil
		}
		if n < 1 {
			return nil, errors.New("子串起点从 1 开始")
		}
		start := min(n-1, len(text))
		end := len(text)
		if len(a) > 2 {
			length, e := relInt(a[2], 0, 65536)
			if e != nil {
				return nil, e
			}
			end = min(start+length, end)
		}
		return string(text[start:end]), nil
	case "like", "ilike":
		if len(b) > 512 {
			return nil, errors.New("LIKE 模式过长")
		}
		var pattern strings.Builder
		if op == "ilike" {
			pattern.WriteString("(?i)")
		}
		pattern.WriteString("(?s)^")
		escape := false
		for _, c := range b {
			switch {
			case escape:
				pattern.WriteString(regexp.QuoteMeta(string(c)))
				escape = false
			case c == '\\':
				escape = true
			case c == '%':
				pattern.WriteString(".*")
			case c == '_':
				pattern.WriteString(".")
			default:
				pattern.WriteString(regexp.QuoteMeta(string(c)))
			}
		}
		if escape {
			return nil, errors.New("不完整的 LIKE 转义")
		}
		pattern.WriteByte('$')
		return regexp.MatchString(pattern.String(), s)
	case "json_value":
		var v any
		d := json.NewDecoder(strings.NewReader(s))
		d.UseNumber()
		if !json.Valid([]byte(s)) || d.Decode(&v) != nil {
			return nil, errors.New("JSON 字段格式无效")
		}
		for _, key := range strings.Split(strings.TrimPrefix(b, "$."), ".") {
			switch cur := v.(type) {
			case map[string]any:
				v = cur[key]
			case []any:
				i, e := strconv.Atoi(key)
				if e != nil || i < 0 || i >= len(cur) {
					return nil, nil
				}
				v = cur[i]
			default:
				return nil, nil
			}
		}
		switch v.(type) {
		case map[string]any, []any, nil:
			return nil, nil
		}
		return relBound(fmt.Sprint(v))
	}
	return nil, errors.New("未知文本运算")
}

// relParseDate 对时间戳取其给定时区内的日期；纯年月以该月首日表示。
func relParseDate(raw string) (time.Time, error) {
	for _, layout := range []string{time.DateOnly, "2006-01", time.RFC3339Nano} {
		if t, e := time.Parse(layout, raw); e == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("日期须为年月、日期或带时区的时间戳")
}

// relDate 使用日历日期避免夏令时造成的日数偏差。跨月日期在目标月末截齐。
func relDate(op string, a []any) (any, error) {
	t, err := relParseDate(relText(a[len(a)-1]))
	if err != nil {
		return nil, err
	}
	t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	switch op {
	case "year":
		return relRat(t.Year()), nil
	case "month":
		return relRat(int(t.Month())), nil
	case "quarter":
		return relRat((int(t.Month()) + 2) / 3), nil
	case "day":
		return relRat(t.Day()), nil
	case "weekday":
		return relRat((int(t.Weekday())+6)%7 + 1), nil
	case "datediff":
		end, e := relParseDate(relText(a[0]))
		if e != nil {
			return nil, e
		}
		return relRat(int((time.Date(end.Year(), end.Month(), end.Day(), 0, 0, 0, 0, time.UTC).Unix() - t.Unix()) / 86400)), nil
	}
	unit := strings.ToLower(relText(a[0]))
	by := 0
	if op == "date_add" {
		by, err = relInt(a[1], -100000, 100000)
		if err != nil {
			return nil, err
		}
	}
	switch unit {
	case "week":
		if op == "date_trunc" {
			t = t.AddDate(0, 0, -(int(t.Weekday())+6)%7)
		} else {
			t = t.AddDate(0, 0, 7*by)
		}
	case "day":
		t = t.AddDate(0, 0, by)
	case "year", "month", "quarter":
		day := t.Day()
		t = t.AddDate(0, 0, 1-day)
		if op == "date_trunc" {
			if unit == "year" {
				t = t.AddDate(0, 1-int(t.Month()), 0)
			} else if unit == "quarter" {
				t = t.AddDate(0, -((int(t.Month()) - 1) % 3), 0)
			}
		} else {
			t = t.AddDate(0, by*map[string]int{"month": 1, "year": 12, "quarter": 3}[unit], 0)
			t = t.AddDate(0, 0, min(day, t.AddDate(0, 1, -1).Day())-1)
		}
	default:
		return nil, errors.New("日期单位须为 day、week、month、quarter 或 year")
	}
	if t.Year() < 1 || t.Year() > 9999 {
		return nil, errors.New("日期越界")
	}
	return t.Format(time.DateOnly), nil
}
