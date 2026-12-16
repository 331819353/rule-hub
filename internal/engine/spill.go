package engine

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"os"
	"sort"
	"time"
)

// StreamLimits 将全量读取、可排序内存和临时空间分开。字节数按实际编码或保守工作集估算计费。
type StreamLimits struct{ Rows, Bytes, Pages, SortBytes, TempBytes, Work int }
type resourceKey struct{}
type streamResources struct {
	limits           StreamLimits
	progress         func(int)
	used, peak, work int
}

// WithStreamLimits 同一执行的多源、双路试算和各个临时文件共用一份预算。执行器串行传递批次。
func WithStreamLimits(ctx context.Context, l StreamLimits) context.Context {
	if l.Rows <= 0 || l.Rows > MaxOperatorRows {
		l.Rows = MaxOperatorRows
	}
	if l.Bytes <= 0 {
		l.Bytes = 10 << 30
	}
	if l.Pages <= 0 {
		l.Pages = 100000
	}
	if l.SortBytes <= 0 {
		l.SortBytes = 8 << 20
	}
	if l.TempBytes <= 0 {
		l.TempBytes = 5 << 30
	}
	if l.Work <= 0 {
		l.Work = 2_000_000_000
	}
	return context.WithValue(ctx, resourceKey{}, &streamResources{limits: l})
}

// WithSpillProgress 仅传递匿名暂存峰值，回调中不暴露文件或行内容。
func WithSpillProgress(ctx context.Context, report func(int)) context.Context {
	res := streamBudget(ctx)
	res.progress = report
	return context.WithValue(ctx, resourceKey{}, res)
}

// streamBudget 允许直接调用引擎时使用独立的默认预算。
func streamBudget(ctx context.Context) *streamResources {
	if r, ok := ctx.Value(resourceKey{}).(*streamResources); ok {
		return r
	}
	return WithStreamLimits(ctx, StreamLimits{}).Value(resourceKey{}).(*streamResources)
}

// ExecutionLimits 提供只读限额，供连接器与计算图采用同一配置。
func ExecutionLimits(ctx context.Context) StreamLimits { return streamBudget(ctx).limits }

// charge 限制关联放大、复杂窗口与多轮排序的总工作量。
func (r *streamResources) charge(ctx context.Context, n int) error {
	r.work += n
	if r.work > r.limits.Work {
		return errors.New("计算量超过任务预算，请收窄范围或优化关联条件")
	}
	return ctx.Err()
}

// spillScope 负责同一条计算路径创建的文件，退出时统一回收，匿名文件在进程退出后也自动消失。
type spillScope struct {
	ctx        context.Context
	res        *streamResources
	files      map[*rowStore]bool
	peakBuffer int
}

// newSpillScope 延迟创建文件，小数据保持内存路径。
func newSpillScope(ctx context.Context) *spillScope {
	return &spillScope{ctx: ctx, res: streamBudget(ctx), files: map[*rowStore]bool{}}
}

// close 释放所有已完成、失败或被取消的中间结果。
func (s *spillScope) close() {
	for f := range s.files {
		f.close()
	}
}

// rowStore 是可重复扫描的带类型记录流。文件由独立密钥分块认证，块号、位置及行数由进程内目录约束。
type rowStore struct {
	s                     *spillScope
	cols                  []RelColumn
	n, bytes, bufferBytes int
	pages                 []spillPage
	tail                  [][]any
	file                  *os.File
	aead                  cipher.AEAD
	cache                 [4]rowCache
	next                  int
}
type spillPage struct{ first, offset, size int }
type rowCache struct {
	first int
	rows  [][]any
}

// table 创建独立的中间流，列为空的内部记录仍使用同一套加密及预算机制。
func (s *spillScope) table(cols []RelColumn) *rowStore {
	return &rowStore{s: s, cols: cols}
}

// close 提前释放不再被引用的文件，并返还任务磁盘配额。
func (f *rowStore) close() {
	if f.file != nil {
		_ = f.file.Close()
		f.s.res.used -= f.bytes
		delete(f.s.files, f)
		f.file = nil
	}
	f.cache = [4]rowCache{}
	f.pages = nil
	f.tail = nil
	f.aead = nil
}

// rowCost 估算可变长字符串、精确数和切片的工作集，用于控制批次及排序段。
func rowCost(row []any) int {
	n := 48 + len(row)*24
	for _, v := range row {
		switch x := v.(type) {
		case []string:
			for _, v := range x {
				n += len(v) + 16
			}
		case []any:
			for _, v := range x {
				n += len(fmt.Sprint(v)) + 24
			}
		case json.Number:
			n += len(x)
		case string:
			n += len(x)
		case *big.Rat:
			n += 112 + (x.Num().BitLen()+x.Denom().BitLen())/8
		default:
			n += 32
		}
	}
	return n
}

// add 对有序输入只追加，禁止静默截断。后续算子视行及其值为不可变。
func (f *rowStore) add(row []any) error {
	if f.n >= f.s.res.limits.Rows {
		return errors.New("中间结果超过任务行数预算")
	}
	if err := f.s.res.charge(f.s.ctx, 1); err != nil {
		return err
	}
	n := rowCost(row)
	if n > 16<<20 {
		return errors.New("单行超过工作区预算")
	}
	if len(f.tail) > 0 && (len(f.tail) >= 1024 || f.bufferBytes+n > 256<<10) {
		if e := f.spill(); e != nil {
			return e
		}
	}
	f.tail = append(f.tail, row)
	f.n++
	f.bufferBytes += n
	f.s.peakBuffer = max(f.s.peakBuffer, f.bufferBytes)
	return nil
}

// appendCell 不经浮点或 JSON 编解码，分数的分子分母、时间偏移和内部稳定序号原样保留。
func appendCell(buf []byte, v any) ([]byte, error) {
	var text string
	switch x := v.(type) {
	case nil:
		return append(buf, 0), nil
	case bool:
		if x {
			return append(buf, 1), nil
		}
		return append(buf, 2), nil
	case int:
		return binary.AppendVarint(append(buf, 3), int64(x)), nil
	case string:
		buf = append(buf, 4)
		text = x
	case relTimestamp:
		buf = append(buf, 5)
		text = x.String()
	case *big.Rat:
		b, e := x.GobEncode()
		if e != nil {
			return nil, e
		}
		return append(binary.AppendUvarint(append(buf, 6), uint64(len(b))), b...), nil
	case int64:
		return binary.AppendVarint(append(buf, 7), x), nil
	case int32:
		return binary.AppendVarint(append(buf, 8), int64(x)), nil
	case float64:
		return binary.LittleEndian.AppendUint64(append(buf, 9), math.Float64bits(x)), nil
	case json.Number:
		buf = append(buf, 10)
		text = x.String()
	case []string, []any:
		k := byte(11)
		if _, ok := x.([]any); ok {
			k = 12
		}
		encoded, e := json.Marshal(x)
		if e != nil {
			return nil, e
		}
		buf = append(buf, k)
		text = string(encoded)
	default:
		return nil, fmt.Errorf("无法暂存的字段类型 %T", v)
	}
	return append(binary.AppendUvarint(buf, uint64(len(text))), text...), nil
}

// readCell 仅在验证整块认证标签后解码，并对所有长度做边界检查。
func readCell(b []byte) (any, []byte, error) {
	if len(b) > 0 {
		kind := b[0]
		b = b[1:]
		switch kind {
		case 0:
			return nil, b, nil
		case 1, 2:
			return kind == 1, b, nil
		case 9:
			if len(b) >= 8 {
				return math.Float64frombits(binary.LittleEndian.Uint64(b)), b[8:], nil
			}
		case 3, 7, 8:
			n, l := binary.Varint(b)
			if l > 0 {
				if kind == 8 {
					return int32(n), b[l:], nil
				}
				if kind == 7 {
					return n, b[l:], nil
				}
				return int(n), b[l:], nil
			}
		case 4, 5, 6, 10, 11, 12:
			n, l := binary.Uvarint(b)
			if l > 0 && n <= uint64(len(b)-l) {
				x := b[l : l+int(n)]
				b = b[l+int(n):]
				if kind == 10 {
					return json.Number(x), b, nil
				}
				if kind == 11 {
					var list []string
					err := json.Unmarshal(x, &list)
					return list, b, err
				}
				if kind == 12 {
					var list []any
					err := json.Unmarshal(x, &list)
					return list, b, err
				}
				if kind == 4 {
					return string(x), b, nil
				}
				if kind == 5 {
					t, e := time.Parse(time.RFC3339Nano, string(x))
					return relTimestamp{t}, b, e
				}
				r := new(big.Rat)
				return r, b, r.GobDecode(x)
			}
		}
	}
	return nil, nil, errors.New("临时记录解码失败")
}

// spill 创建仅当前进程可见的匿名文件，以 AES-GCM 封存完整批次。每个文件独立密钥与递增块号。
func (f *rowStore) spill() error {
	if len(f.tail) == 0 {
		return nil
	}
	if f.file == nil {
		key := make([]byte, 32)
		if _, e := rand.Read(key); e != nil {
			return e
		}
		block, err := aes.NewCipher(key)
		clear(key)
		if err != nil {
			return err
		}
		if f.aead, err = cipher.NewGCM(block); err != nil {
			return err
		}
		file, err := os.CreateTemp("", "rulehub-run-*")
		if err != nil {
			return err
		}
		if err = os.Remove(file.Name()); err != nil {
			file.Close()
			return err
		}
		f.file = file
		f.s.files[f] = true
	}
	b := make([]byte, 0, f.bufferBytes/2)
	for _, row := range f.tail {
		b = binary.AppendUvarint(b, uint64(len(row)))
		for _, v := range row {
			var err error
			b, err = appendCell(b, v)
			if err != nil {
				return err
			}
		}
	}
	var nonce [12]byte
	binary.BigEndian.PutUint64(nonce[4:], uint64(len(f.pages)))
	b = f.aead.Seal(b[:0], nonce[:], b, nil)
	if f.s.res.used+len(b) > f.s.res.limits.TempBytes {
		return errors.New("任务磁盘暂存超限，结果未交付")
	}
	if _, err := f.file.Write(b); err != nil {
		return err
	}
	f.pages = append(f.pages, spillPage{f.n - len(f.tail), f.bytes, len(b)})
	f.bytes += len(b)
	f.s.res.used += len(b)
	if f.s.res.used > f.s.res.peak {
		f.s.res.peak = f.s.res.used
		if f.s.res.progress != nil {
			f.s.res.progress(f.s.res.peak)
		}
	}
	f.tail = nil
	f.bufferBytes = 0
	return nil
}

// page 加载一个认证块，查询分区边界和跨页偏移时可复用前几块。
func (f *rowStore) page(i int) (rowCache, error) {
	if i < 0 || i >= f.n {
		return rowCache{}, errors.New("临时行号越界")
	}
	if i >= f.n-len(f.tail) {
		return rowCache{f.n - len(f.tail), f.tail}, nil
	}
	for _, c := range f.cache {
		if i >= c.first && i < c.first+len(c.rows) {
			return c, nil
		}
	}
	j := sort.Search(len(f.pages), func(j int) bool { return f.pages[j].first > i }) - 1
	p := f.pages[j]
	b := make([]byte, p.size)
	if _, err := f.file.ReadAt(b, int64(p.offset)); err != nil {
		return rowCache{}, err
	}
	var nonce [12]byte
	binary.BigEndian.PutUint64(nonce[4:], uint64(j))
	b, err := f.aead.Open(b[:0], nonce[:], b, nil)
	if err != nil {
		return rowCache{}, errors.New("临时数据认证失败")
	}
	c := rowCache{first: p.first}
	for len(b) > 0 {
		n, l := binary.Uvarint(b)
		if l <= 0 || n > 1024 {
			return rowCache{}, errors.New("临时列结构错误")
		}
		b = b[l:]
		row := make([]any, int(n))
		for k := range row {
			row[k], b, err = readCell(b)
			if err != nil {
				return rowCache{}, err
			}
		}
		c.rows = append(c.rows, row)
	}
	f.cache[f.next] = c
	f.next = (f.next + 1) % len(f.cache)
	return c, nil
}

// at 仅保留有限个缓存块，支持窗口与归并关联的随机读取。
func (f *rowStore) at(i int) ([]any, error) {
	p, e := f.page(i)
	if e != nil {
		return nil, e
	}
	return p.rows[i-p.first], nil
}

// scan 按写入顺序流转指定半开区间，任何下游错误都会停止本次读取。
func (f *rowStore) scan(lo, hi int, visit func(int, []any) error) error {
	for i := lo; i < hi; {
		if e := f.s.ctx.Err(); e != nil {
			return e
		}
		p, e := f.page(i)
		if e != nil {
			return e
		}
		for _, row := range p.rows[i-p.first:] {
			if i >= hi {
				break
			}
			if e := visit(i, row); e != nil {
				return e
			}
			i++
		}
	}
	return nil
}
