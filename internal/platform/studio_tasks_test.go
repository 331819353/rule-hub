package platform

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestStudioTaskIsolationAndCancel 验证同一用户跨会话、跨租户和不同成员都不能读取或停止任务。
func TestStudioTaskIsolationAndCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	task := &studioTask{id: "record", tenant: "scope", owner: "owner", session: "session", cancel: cancel, status: "running", start: time.Now()}
	s := &Server{}
	s.tasks.jobs = map[string]*studioTask{task.id: task}
	for _, input := range []struct{ scope, user, session string }{{"scope", "other", "session"}, {"other", "owner", "session"}, {"scope", "owner", "other"}} {
		rq := &request{tenant: &tenantState{ID: input.scope}, sessionDigest: input.session, account: session{user: input.user}}
		if _, _, err := s.studioTaskStatus(rq, chainDictionary{}, task.id, true); err == nil || ctx.Err() != nil {
			t.Fatal("unauthorized cancellation")
		}
	}
	rq := &request{tenant: &tenantState{ID: task.tenant}, sessionDigest: task.session, account: session{user: task.owner}}
	task.observe(2, 1024, 1024)
	state, status, err := s.studioTaskStatus(rq, chainDictionary{}, task.id, true)
	if status != 200 || err != nil || state.(body)["status"] != "cancelling" || !errors.Is(ctx.Err(), context.Canceled) || state.(body)["result"] != nil {
		t.Fatal(state, status, err)
	}
}
