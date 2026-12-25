package platform

import (
	"fmt"
	"io"
	"math/big"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/ipc"
	"github.com/apache/arrow-go/v18/arrow/memory"

	"rulehub/internal/datafusion"
)

// 本文件负责加工步骤的输入编码与结果解码。
//
// 平台的单元格可能是文字、JSON 数字、整数或空值，「能解析为数值的文字按数值计算」。引擎不解析文字：
// 平台先算好各步骤需要的几种写法，作为独立的列送入，引擎只做比较、分组、关联与定点运算。

// 一个字段可以送入引擎的几种写法。没有用到的不编码。
const (
	codeNumber = 'n' // 解析所得的数值；不能解析时为空
	codeText   = 'x' // 不能解析为数值的取值的文字；数值与空值为空
	codeWhole  = 't' // 全部取值的文字，空值为空
	codeKey    = 'k' // canonicalKeyString 的结果，空值为空；只在字段含 1/3 这类循环小数时使用
	codeLower  = 'l' // 小写后的文字，用于包含、开头与结尾匹配
	codeTrim   = 'r' // 去掉首尾空白的文字，用于表达式中的文字比较
	codeSecond = 's' // 按平台时区解析的秒数，不是时间时为空
	codeRank   = 'o' // 按 compareMCPValues 在整列中的名次；只在数值与文字混合或含循环小数时使用
	codeMonth  = 'm' // 上一期的写法，不能识别为期间时为空
	codeYear   = 'y' // 上年同期的写法，不能识别为期间时为空
)

// processTable 是送入引擎的一份输入：当前加工的行，或被关联数据集的行。
type processTable struct {
	rows    []body
	columns map[string]*processColumn
	// order 是首次用到各字段的次序，决定列名。
	order []string
}

// processColumn 是一个字段的取值概况与解析所得的数值。
type processColumn struct {
	id           int
	numbers      []*big.Rat
	digits       datafusion.Digits
	number, text bool
	// loop 表示含循环小数，定点小数无法承载。
	loop bool
	// ranks 是按 compareMCPValues 排出的名次，见 processTable.ranks。
	ranks          []int
	ranked, orders bool
	// odd 说明取值不能准确编码的原因，非空时整次加工改用现有引擎。
	odd string
}

// column 返回字段的概况，首次用到时扫描全部取值。
func (t *processTable) column(field string) *processColumn {
	if c := t.columns[field]; c != nil {
		return c
	}
	c := scanProcessColumn(len(t.rows), func(i int) any { return t.rows[i][field] })
	c.id = len(t.order)
	if t.columns == nil {
		t.columns = map[string]*processColumn{}
	}
	t.columns[field] = c
	t.order = append(t.order, field)
	return c
}

// ranks 按 compareMCPValues 给整列取值编排名次，相等的取值名次相同，空值不编。不能排出一致的次序时返回 false。
//
// 数值之间按大小、文字之间按字节、数值与文字按各自的写法比较。三种比较合在一起未必传递（10 < "1a" < 9 < 10），
// 此时排序结果取决于输入次序与排序算法。判断方法：每个数值在全部文字中有一个位置，位置须随数值增大而不减，
// 且数值相等的不同写法（1.0 与 1）位置相同；满足时，按「位置、数值」排列就是唯一的次序。
func (t *processTable) ranks(field string) bool {
	c := t.column(field)
	if c.ranked {
		return c.orders
	}
	c.ranked = true
	var texts []string
	var numbers []int
	for i, x := range c.numbers {
		if x != nil {
			numbers = append(numbers, i)
		} else if v := t.rows[i][field]; v != nil {
			texts = append(texts, fmt.Sprint(v))
		}
	}
	slices.Sort(texts)
	texts = slices.Compact(texts)
	slices.SortFunc(numbers, func(a, b int) int { return c.numbers[a].Cmp(c.numbers[b]) })
	ranks := make([]int, len(t.rows))
	// ahead[j] 是紧挨在第 j 个文字之前的不同数值的个数。
	ahead := make([]int, len(texts)+1)
	last, kinds := 0, 0
	for k, i := range numbers {
		at, _ := slices.BinarySearch(texts, fmt.Sprint(t.rows[i][field]))
		same := k > 0 && c.numbers[i].Cmp(c.numbers[numbers[k-1]]) == 0
		if at < last || same && at != last {
			return false
		}
		if !same {
			kinds++
			ahead[at]++
		}
		last = at
		ranks[i] = at + kinds - 1
	}
	for j := 1; j < len(ahead); j++ {
		ahead[j] += ahead[j-1]
	}
	for i, x := range c.numbers {
		if v := t.rows[i][field]; x == nil && v != nil {
			at, _ := slices.BinarySearch(texts, fmt.Sprint(v))
			ranks[i] = at + ahead[at]
		}
	}
	c.ranks, c.orders = ranks, true
	return true
}

// scanProcessColumn 解析一列取值，并核对能否准确编码。
func scanProcessColumn(n int, at func(int) any) *processColumn {
	c := &processColumn{numbers: make([]*big.Rat, n)}
	var gauge datafusion.Gauge
	for i := range n {
		v := at(i)
		if v == nil {
			continue
		}
		if x, ok := parseMCPRat(v); ok {
			c.numbers[i], c.number = x, true
			c.loop = !gauge.Add(x) || c.loop
			continue
		}
		c.text = true
		text := fmt.Sprint(v)
		switch _, numeric := parseMCPRat(text); {
		case !utf8.ValidString(text) || strings.ContainsRune(text, 0):
			c.odd = "取值含无法编码的字符"
		case !isString(v) && (text == "" || numeric):
			// 空值判断与相等比较取决于 Go 类型，文字相同也不等价。
			c.odd = "取值的类型不受支持"
		}
	}
	c.digits = gauge.Digits()
	return c
}

// encode 返回第 i 个取值的一种写法，空值返回 false。数值与秒数不经过此处。
func (c *processColumn) encode(v any, i int, kind byte) (string, bool) {
	if v == nil {
		return "", false
	}
	switch kind {
	case codeText:
		return fmt.Sprint(v), c.numbers[i] == nil
	case codeWhole:
		return fmt.Sprint(v), true
	case codeKey:
		return canonicalKeyString(v), true
	case codeLower:
		return strings.ToLower(fmt.Sprint(v)), true
	case codeMonth:
		return previousPeriod(cellText(v), "mom")
	case codeYear:
		return previousPeriod(cellText(v), "yoy")
	default:
		return strings.TrimSpace(fmt.Sprint(v)), true
	}
}

// processNeed 是某份输入的某个字段需要的一种写法。
type processNeed struct {
	table int
	field string
	kind  byte
}

// codeKinds 固定各种写法的次序，使生成的查询与输入结构一致。
var codeKinds = []byte{codeNumber, codeText, codeWhole, codeKey, codeLower, codeTrim, codeSecond, codeRank, codeMonth, codeYear}

// write 以 Arrow IPC 流写出一份输入：行号 i 与用到的各种写法。
func (t *processTable) write(w io.Writer, at int, needs map[processNeed]bool) (err error) {
	type source struct {
		field string
		kind  byte
		unit  *big.Int
		col   *processColumn
	}
	fields := []arrow.Field{{Name: "i", Type: arrow.PrimitiveTypes.Int64}}
	var sources []source
	for _, field := range t.order {
		c := t.columns[field]
		for _, kind := range codeKinds {
			if !needs[processNeed{at, field, kind}] {
				continue
			}
			var typ arrow.DataType = arrow.BinaryTypes.String
			switch kind {
			case codeNumber:
				typ = c.digits.Type()
			case codeSecond, codeRank:
				typ = arrow.PrimitiveTypes.Int64
			}
			fields = append(fields, arrow.Field{Name: basePrefix(c.id) + string(kind), Type: typ, Nullable: true})
			sources = append(sources, source{field, kind, datafusion.Power(c.digits.S), c})
		}
	}
	schema := arrow.NewSchema(fields, nil)
	writer, err := ipc.NewFileWriter(w, ipc.WithSchema(schema))
	if err != nil {
		return err
	}
	builder := array.NewRecordBuilder(memory.DefaultAllocator, schema)
	defer builder.Release()
	for start := 0; start == 0 || start < len(t.rows); start += datafusion.BatchRows {
		for i := start; i < min(len(t.rows), start+datafusion.BatchRows); i++ {
			builder.Field(0).(*array.Int64Builder).Append(int64(i))
			for k, s := range sources {
				field, v := builder.Field(k+1), t.rows[i][s.field]
				switch s.kind {
				case codeNumber:
					if x := s.col.numbers[i]; x != nil {
						datafusion.AppendNumber(field, x, s.unit)
					} else {
						field.AppendNull()
					}
				case codeSecond:
					if at, ok := mcpExprTime(v); ok {
						field.(*array.Int64Builder).Append(at.Unix())
					} else {
						field.AppendNull()
					}
				case codeRank:
					if v != nil {
						field.(*array.Int64Builder).Append(int64(s.col.ranks[i]))
					} else {
						field.AppendNull()
					}
				default:
					if text, ok := s.col.encode(v, i, s.kind); ok {
						field.(*array.StringBuilder).Append(text)
					} else {
						field.AppendNull()
					}
				}
			}
		}
		record := builder.NewRecordBatch()
		err = writer.Write(record)
		record.Release()
		if err != nil {
			return err
		}
	}
	return writer.Close()
}

// basePrefix 是输入字段在引擎中的列名前缀，后接写法。列名不含业务名称。
func basePrefix(id int) string { return fmt.Sprintf("e%d_", id) }

// processFrame 是引擎返回的一份结果，按列名取值。
type processFrame struct {
	rows    int
	ints    map[string][]int // 空值为 -1
	numbers map[string][]*big.Rat
}

// readProcessFrame 读取一份结果。整数列为行号、序号与计数，都不为负；其余为定点数值。
func readProcessFrame(r io.Reader) (*processFrame, error) {
	reader, err := ipc.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer reader.Release()
	out := &processFrame{ints: map[string][]int{}, numbers: map[string][]*big.Rat{}}
	for reader.Next() {
		batch := reader.RecordBatch()
		for k, field := range batch.Schema().Fields() {
			col := batch.Column(k)
			if ints, ok := col.(*array.Int64); ok {
				list := out.ints[field.Name]
				for i := range ints.Len() {
					if ints.IsNull(i) {
						list = append(list, -1)
					} else {
						list = append(list, int(ints.Value(i)))
					}
				}
				out.ints[field.Name] = list
				continue
			}
			value, err := datafusion.Numbers(col)
			if err != nil {
				return nil, err
			}
			list := out.numbers[field.Name]
			for i := range col.Len() {
				if col.IsNull(i) {
					list = append(list, nil)
				} else {
					list = append(list, value(i))
				}
			}
			out.numbers[field.Name] = list
		}
		out.rows += int(batch.NumRows())
	}
	return out, reader.Err()
}
