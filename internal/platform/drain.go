package platform

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

// 智能体任务动辄一两分钟，服务更新时直接退出会让用户的这一轮白做。收到停止信号后先进入排空状态：
// 不再接受新的智能体任务，其余请求（包括智能体回调平台的 MCP 请求）照常处理，等进行中的任务结束再退出。

// agentTaskPaths 是会运行智能体或模型的管理接口末段。
var agentTaskPaths = []string{"/script-design", "/rule-optimization", "/rule-conclusion-preview", "/rule-compile", "/rule-adjust", "/effect-preview", "/conclusions", "/data", "/charts"}

// taskDrain 统计进行中的智能体任务。
type taskDrain struct {
	mu       sync.Mutex
	active   int
	draining bool
	idle     chan struct{}
}

// begin 登记一个任务；排空期间返回 false。
func (d *taskDrain) begin() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.draining {
		return false
	}
	d.active++
	return true
}

// end 结束一个任务，最后一个结束时通知等待方。
func (d *taskDrain) end() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.active--
	if d.draining && d.active == 0 {
		close(d.idle)
	}
}

// start 进入排空状态，返回进行中的任务数与全部结束时关闭的通道。
func (d *taskDrain) start() (int, <-chan struct{}) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.draining {
		d.draining, d.idle = true, make(chan struct{})
		if d.active == 0 {
			close(d.idle)
		}
	}
	return d.active, d.idle
}

// Drain 等待进行中的智能体任务结束，最多等到 ctx 到期。
func (s *Server) Drain(ctx context.Context) {
	active, idle := s.tasksInFlight.start()
	if active == 0 {
		return
	}
	slog.Info("waiting for agent tasks before shutdown", "active", active)
	started := time.Now()
	select {
	case <-idle:
		slog.Info("agent tasks finished", "waited_ms", time.Since(started).Milliseconds())
	case <-ctx.Done():
		slog.Warn("agent tasks still running at shutdown")
	}
}

// isAgentTask 判断请求是否会运行智能体任务。
func isAgentTask(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	for _, suffix := range agentTaskPaths {
		if strings.HasSuffix(r.URL.Path, suffix) {
			return true
		}
	}
	return false
}

// errServiceUpdating 在排空期间返回给新的智能体任务。
func errServiceUpdating() *problem {
	return issue(503, "SERVICE_UPDATING", "服务正在更新，通常一两分钟内完成，请稍后重试。", "")
}
