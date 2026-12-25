package engine

import (
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
)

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

// errDivideByZero 是明细编译器的除零错误标记。
var errDivideByZero = errors.New("除数为零，请显式使用 NULLIF 或 CASE")

// relParseDate 对时间戳取其给定时区内的日期；纯年月以该月首日表示。
func relParseDate(raw string) (time.Time, error) {
	for _, layout := range []string{time.DateOnly, "2006-01", time.RFC3339Nano} {
		if t, e := time.Parse(layout, raw); e == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("日期须为年月、日期或带时区的时间戳")
}
