// Package datafusion 是平台与 DataFusion 执行服务之间的共用层，供明细链（internal/engine）和加工步骤（internal/platform）使用。
//
// 这里只有与业务口径无关的部分：执行设置、连接与分帧、数值的位数与分子分母运算、公共表达式与分段、Arrow 数值编解码。
// 空值、除零、关联键与舍入等规则两条路径不同，由各自的编译代码决定。
package datafusion

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"time"
)

// Mode 决定由谁计算。空值等同于 Legacy。
type Mode string

const (
	// Legacy 只用现有引擎。
	Legacy Mode = "off"
	// Dual 两边都算，逐值比对，始终交付现有引擎的结果。
	Dual Mode = "dual"
	// On 由 DataFusion 计算，不支持或引擎故障时改用现有引擎。
	On Mode = "on"
)

// Options 是一次执行可用的 DataFusion 服务。Observe 收到的内容不含任何字段值。
type Options struct {
	Mode    Mode
	Socket  string
	Memory  int           // 单次执行的内存池字节数
	Temp    int           // 单次执行的临时空间字节数，含输入
	Timeout time.Duration // 单次执行的时限
	Observe func(Report)
}

// Ready 补上默认配额，并判断是否启用。没有服务地址时视为关闭。
func (o Options) Ready() (Options, bool) {
	if o.Memory <= 0 {
		o.Memory = 256 << 20
	}
	if o.Temp <= 0 {
		o.Temp = 512 << 20
	}
	if o.Timeout <= 0 {
		o.Timeout = 5 * time.Minute
	}
	return o, o.Socket != "" && (o.Mode == Dual || o.Mode == On)
}

// Report 记录一次执行实际由谁计算、为什么回退、比对是否一致。
type Report struct {
	Mode     Mode   `json:"mode"`
	Engine   string `json:"engine"`             // 交付结果的引擎：datafusion 或 legacy
	Compared bool   `json:"compared,omitempty"` // dual 模式下两边都得到了结论
	Reason   string `json:"reason,omitempty"`   // 没有使用 DataFusion 的原因
	Mismatch string `json:"mismatch,omitempty"` // 首个差异的位置，不含取值
	Rows     int    `json:"rows"`
	Steps    int    `json:"steps"`
	Stages   int    `json:"stages"` // 正式查询之前的检查、计数与临时表
	// LegacyMillis 与 DataFusionMillis 为各自的墙钟时间，后者含编码、传输与解码。
	LegacyMillis     int64 `json:"legacyMillis,omitempty"`
	DataFusionMillis int64 `json:"dataFusionMillis,omitempty"`
	PeakRSS          int   `json:"peakRssBytes,omitempty"`
	InputBytes       int   `json:"inputBytes,omitempty"`
}

// Plan 是发往服务的执行计划。Extra 在正式查询之前执行，各自返回一份结果，须使用版本 3。
type Plan struct {
	Version int      `json:"version"`
	Tables  []string `json:"tables"`
	Stages  []Stage  `json:"stages"`
	Extra   []string `json:"extra,omitempty"`
	SQL     string   `json:"sql"`
}

// Reply 是各段的结论。Step 不为零表示某段提前停止；Rows 与已完成的段一一对应。
type Reply struct {
	Step int
	Rows []json.RawMessage
}

// ErrStop 由结果读取函数返回，表示已得到业务结论，不必读完其余内容。
var ErrStop = errors.New("stop")

// Execute 发送计划与输入，再依次取回结果。
//
// open 在各段结论到达后调用，返回读取函数；返回 nil 函数表示不再读取结果，返回的错误原样交给调用方。
// 读取函数按次序收到每份附加结果与正式结果，下标从 0 开始。全部结果与完成标记到齐才算成功。
func Execute(ctx context.Context, o Options, plan Plan, inputs []func(io.Writer) error, report *Report, open func(Reply) (func(int, io.Reader) error, error)) error {
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	conn, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", o.Socket)
	if errors.Is(err, syscall.EAGAIN) {
		// 等待处理的连接已满，与服务返回繁忙时相同。
		return errors.New("DataFusion 繁忙")
	}
	if err != nil {
		return errors.New("DataFusion 服务不可用")
	}
	defer conn.Close()
	// 取消或超时即关闭连接，服务据此结束执行进程。
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	send := &frames{w: bufio.NewWriterSize(conn, 256<<10)}
	recv := &frames{r: bufio.NewReaderSize(conn, 256<<10)}
	sent := func() error {
		head, err := json.Marshal(struct {
			Plan
			Memory  int     `json:"memory"`
			Temp    int     `json:"temp"`
			Seconds float64 `json:"seconds"`
		}{plan, o.Memory, o.Temp, o.Timeout.Seconds()})
		if err != nil {
			return err
		}
		if err = send.frame('P', head); err != nil {
			return err
		}
		for _, write := range inputs {
			send.kind = 'D'
			if err = write(send); err != nil {
				return err
			}
			if err = send.frame('E', nil); err != nil {
				return err
			}
		}
		report.InputBytes = send.bytes
		return send.w.Flush()
	}()
	var no Unsupported
	if errors.As(sent, &no) {
		return sent
	}
	// 发送中断时，服务可能已写回原因（如临时空间不足），仍先读取回应。
	kind, body, err := recv.next()
	opened := false
	if err == nil && kind == 'C' {
		var reply Reply
		if err = json.Unmarshal(body, &reply); err != nil {
			return err
		}
		read, failed := open(reply)
		if failed != nil || read == nil {
			return failed
		}
		opened = true
		for k := 0; k <= len(plan.Extra) && err == nil; k++ {
			recv.kind, recv.done = 'R', false
			if err = read(k, recv); errors.Is(err, ErrStop) {
				return nil
			}
			if err == nil {
				// 读完结果流后还须收到下一份结果或完成的标记，否则视为中断。
				if _, err = io.Copy(io.Discard, recv); err == nil {
					kind, body = recv.kind, recv.body
				}
			}
			if err == nil && k < len(plan.Extra) && kind != 'N' {
				break
			}
		}
	}
	if err != nil && recv.kind == 'X' {
		kind, body, err = 'X', recv.body, nil
	}
	switch {
	case ctx.Err() != nil:
		return errors.New("DataFusion 执行超时或已取消")
	case kind == 'X':
		var x struct{ Kind, Message string }
		_ = json.Unmarshal(body, &x)
		return fmt.Errorf("DataFusion %s", failureText(x.Kind))
	case err != nil || sent != nil || kind != 'S' || !opened:
		return errors.New("DataFusion 连接中断")
	}
	var stats struct{ RSS int }
	_ = json.Unmarshal(body, &stats)
	report.PeakRSS = stats.RSS
	return nil
}

// failureText 说明服务报告的故障类别。引擎原始报错可能含数据取值，不写入诊断。
func failureText(kind string) string {
	if text := map[string]string{"resource": "资源不足", "busy": "繁忙", "temp": "临时空间不足"}[kind]; text != "" {
		return text
	}
	return "执行失败"
}

// frames 在一条连接上区分计划、输入、结果与状态。每帧为 1 字节类型、4 字节长度与正文。
// 作为 io.Writer 时把写入内容分帧发送，作为 io.Reader 时连续读取同类型的帧，遇到其他类型即结束并保留该帧。
type frames struct {
	w     *bufio.Writer
	r     *bufio.Reader
	kind  byte
	left  int
	body  []byte
	done  bool
	bytes int
}

// frameLimit 限制单帧大小，异常长度直接视为协议错误。
const frameLimit = 64 << 20

// frame 发送一帧。
func (f *frames) frame(kind byte, body []byte) error {
	var head [5]byte
	head[0] = kind
	binary.BigEndian.PutUint32(head[1:], uint32(len(body)))
	if _, err := f.w.Write(head[:]); err != nil {
		return err
	}
	_, err := f.w.Write(body)
	f.bytes += len(body)
	return err
}

// Write 将数据切成不超过 1 MiB 的帧。
func (f *frames) Write(b []byte) (int, error) {
	for sent := 0; sent < len(b); {
		n := min(len(b)-sent, 1<<20)
		if err := f.frame(f.kind, b[sent:sent+n]); err != nil {
			return sent, err
		}
		sent += n
	}
	return len(b), nil
}

// header 读取帧头。
func (f *frames) header() (byte, int, error) {
	var head [5]byte
	if _, err := io.ReadFull(f.r, head[:]); err != nil {
		return 0, 0, err
	}
	n := int(binary.BigEndian.Uint32(head[1:]))
	if n > frameLimit {
		return 0, 0, ErrResult
	}
	return head[0], n, nil
}

// next 读取一个完整的帧。
func (f *frames) next() (byte, []byte, error) {
	kind, n, err := f.header()
	if err != nil {
		return 0, nil, err
	}
	body := make([]byte, n)
	_, err = io.ReadFull(f.r, body)
	return kind, body, err
}

// Read 连续读取 f.kind 类型的帧。遇到其他类型时把该帧存入 kind 与 body，并返回 EOF。
func (f *frames) Read(b []byte) (int, error) {
	for f.left == 0 {
		if f.done {
			return 0, io.EOF
		}
		kind, n, err := f.header()
		if err != nil {
			return 0, err
		}
		if kind != f.kind {
			f.done, f.kind, f.body = true, kind, make([]byte, n)
			if _, err = io.ReadFull(f.r, f.body); err != nil {
				return 0, err
			}
			return 0, io.EOF
		}
		f.left = n
	}
	n, err := f.r.Read(b[:min(len(b), f.left)])
	f.left -= n
	return n, err
}
