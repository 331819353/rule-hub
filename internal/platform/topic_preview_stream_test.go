package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTopicPreviewStreamFlushesDataBeforeTerminalEvent(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{name: "complete", want: "complete"},
		{name: "access changed", err: denied(), want: "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			stream := topicPreviewStream{w: w, requestID: "req-test"}
			if err := stream.sendData(body{"notices": []string{}}); err != nil || !w.Flushed {
				t.Fatalf("partial data was not flushed: %v", err)
			}
			if w.Code != http.StatusOK || w.Header().Get("Content-Type") != topicPreviewStreamType+"; charset=utf-8" {
				t.Fatalf("unexpected stream headers: %d %v", w.Code, w.Header())
			}
			stream.finish(body{"topicConclusion": body{"title": "经营分析"}}, tc.err)
			decoder := json.NewDecoder(w.Body)
			var first, last body
			if decoder.Decode(&first) != nil || decoder.Decode(&last) != nil || first["type"] != "data" || last["type"] != tc.want {
				t.Fatalf("unexpected stream events: %v %v", first, last)
			}
			if tc.err != nil && (last["status"] != float64(http.StatusForbidden) || last["requestId"] != "req-test") {
				t.Fatalf("terminal error lost its status or request id: %v", last)
			}
		})
	}
}
