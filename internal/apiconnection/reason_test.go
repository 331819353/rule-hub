package apiconnection

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestFailureReasonNamesTheMismatch 核对接口读取失败时写明是记录路径、游标还是哪条记录的问题，且不带请求地址。
func TestFailureReasonNamesTheMismatch(t *testing.T) {
	for _, c := range []struct {
		response string
		kind     error
		want     string
	}{
		{`<html>`, ErrResponseInvalid, "第 1 页返回的内容不是有效的 JSON"},
		{`{"rows":[]}`, ErrResponseInvalid, "记录路径「$.data」不存在"},
		{`{"data":"x"}`, ErrResponseInvalid, "记录路径「$.data」是文本"},
		{`{"data":[{"id":1},3]}`, ErrResponseInvalid, "第 1 页的第 2 条记录不是对象"},
		{`{"data":[{"id":1}]}`, ErrInvalidPagination, "没有下页游标「$.next」"},
		{`{"data":[{"id":1}],"next":"a"}`, ErrInvalidPagination, "下页游标与之前重复"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, c.response) }))
		err := NewTester(true).ReadResult(context.Background(), Config{BaseURL: server.URL}, Credentials{},
			ResultEndpoint{RecordsPath: "$.data", NextCursorPath: "$.next", CursorParameter: "after"}, func(map[string]json.RawMessage) error { return nil })
		server.Close()
		if reason := FailureReason(err); !errors.Is(err, c.kind) || !strings.Contains(reason, c.want) || strings.Contains(reason, server.URL) {
			t.Errorf("%s: got %v, want %q", c.response, err, c.want)
		}
	}
	if FailureReason(ErrConnectionFailed) != "" {
		t.Fatal("unexpected reason")
	}
}
