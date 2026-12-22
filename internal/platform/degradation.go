package platform

import (
	"cmp"
	"context"
	"strings"
	"sync"
)

// degradation 收集一次调用中改用备用结论的情况。这类调用仍返回可用内容并计为成功，
// 需要单独写入调用日志，否则无法发现智能体或模型服务的问题。各单元并行撰写，因此加锁。
type degradation struct {
	mu    sync.Mutex
	items []string
}

type degradationKey struct{}

// withDegradation 让 ctx 之下的结论撰写过程把备用情况记入 d。
func withDegradation(ctx context.Context, d *degradation) context.Context {
	return context.WithValue(ctx, degradationKey{}, d)
}

// noteDegraded 记录一处备用结论：what 说明哪部分改用了什么，原因取未通过的核对项或错误信息。没有收集者时不做任何事。
func noteDegraded(ctx context.Context, what string, reasons []string, err error) {
	d, _ := ctx.Value(degradationKey{}).(*degradation)
	if d == nil {
		return
	}
	reason := strings.Join(reasons, "；")
	if err != nil {
		reason = err.Error()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.items = append(d.items, what+"原因："+cmp.Or(reason, "没有返回结论"))
}

// text 返回写入调用日志的说明；没有使用备用结论时为 nil，对应数据库空值。
func (d *degradation) text() any {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.items) == 0 {
		return nil
	}
	return clipLogText(strings.Join(d.items, "\n"))
}

// clipLogText 去除数据库不接受的字符并限制长度。
func clipLogText(text string) string {
	text = strings.ToValidUTF8(strings.ReplaceAll(text, "\x00", ""), "")
	if runes := []rune(text); len(runes) > 1000 {
		return string(runes[:1000]) + "…"
	}
	return text
}
