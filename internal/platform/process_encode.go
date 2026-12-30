package platform

import (
	"fmt"
	"io"
	"math/big"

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
	codeOrder  = 'o' // 比较先后所用的文字：同 codeText，期间与日期另补零（见 orderText）
	codeSecond = 's' // 按平台时区解析的秒数，不是时间时为空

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
	// unit 仅在含循环小数的列中取最小公分母。Arrow 列存整数分子，避免在比较和合计前取整。
	unit *big.Int
	// odd 非空时阻止生成无法精确执行的计划。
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
	if c.loop {
		unit := big.NewInt(1)
		for _, x := range c.numbers {
			if x == nil || x.IsInt() {
				continue
			}
			g := new(big.Int).GCD(nil, nil, unit, x.Denom())
			unit.Mul(unit.Quo(unit, g), x.Denom())
			if unit.BitLen() > 256 || len(unit.String()) > datafusion.MaxDigits {
				c.odd = "公分母超过定点精度"
				return c
			}
		}
		c.unit = unit
		c.digits = datafusion.Digits{I: 1}
		var num big.Int
		for _, x := range c.numbers {
			if x == nil {
				continue
			}
			num.Mul(num.Quo(unit, x.Denom()), x.Num())
			c.digits.I = max(c.digits.I, len(num.Abs(&num).String()))
		}
	}
	return c
}

// arrowUnit 为定点编码提供十进制倍数或全列的公分母。
func (c *processColumn) arrowUnit() *big.Int {
	if c.unit != nil {
		return c.unit
	}
	return datafusion.Power(c.digits.S)
}

// encode 返回第 i 个取值的一种写法，空值返回 false。数值与秒数不经过此处。
func (c *processColumn) encode(v any, i int, kind byte) (string, bool) {
	if v == nil {
		return "", false
	}
	switch kind {
	case codeText:
		return fmt.Sprint(v), c.numbers[i] == nil
	case codeOrder:
		return orderText(fmt.Sprint(v)), c.numbers[i] == nil
	case codeWhole:
		return fmt.Sprint(v), true
	case codeKey:
		return canonicalKeyString(v), true
	case codeLower:
		return strings.ToLower(fmt.Sprint(v)), true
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
var codeKinds = []byte{codeNumber, codeText, codeWhole, codeKey, codeLower, codeTrim, codeOrder, codeSecond}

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
			case codeSecond:
				typ = arrow.PrimitiveTypes.Int64
			}
			fields = append(fields, arrow.Field{Name: basePrefix(c.id) + string(kind), Type: typ, Nullable: true})
			sources = append(sources, source{field, kind, c.arrowUnit(), c})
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
