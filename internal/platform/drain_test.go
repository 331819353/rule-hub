package platform

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"
)

// TestTaskDrain 排空时等待进行中的任务，拒绝新任务；没有任务时立即返回，超过期限不再等待。
func TestTaskDrain(t *testing.T) {
	s := &Server{}
	if !s.tasksInFlight.begin() || !s.tasksInFlight.begin() {
		t.Fatal("tasks must be accepted before draining")
	}
	done := make(chan struct{})
	go func() { s.Drain(t.Context()); close(done) }()
	for s.tasksInFlight.begin() {
		s.tasksInFlight.end()
		time.Sleep(time.Millisecond)
	}
	s.tasksInFlight.end()
	select {
	case <-done:
		t.Fatal("one task is still running")
	case <-time.After(20 * time.Millisecond):
	}
	s.tasksInFlight.end()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("drain must finish with the last task")
	}

	(&Server{}).Drain(t.Context())
	stuck := &Server{}
	stuck.tasksInFlight.begin()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	stuck.Drain(ctx)

	for path, want := range map[string]bool{"/api/v1/admin/records/a/studio/script-design": true, "/api/v1/topics/x/conclusions": true, "/api/v1/admin/records/a/studio/script-save": false, "/internal/v1/mcp/rule-config": false} {
		if isAgentTask(httptest.NewRequest("POST", path, nil)) != want || isAgentTask(httptest.NewRequest("GET", path, nil)) {
			t.Fatal(path)
		}
	}
}
