package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

func TestSceneSearchKeywordAndExactTags(t *testing.T) {
	candidates := []sceneSearchCandidate{
		{Code: "a", Name: "服务建议", Description: "分析工单积压原因与区域", Tags: []string{"工单", "日报"}},
		{Code: "b", Name: "工单积压", Description: "按渠道分组", Tags: []string{"工单", "日报"}},
		{Code: "c", Name: "周会", Description: "分析工单积压趋势", Tags: []string{"工单", "日报归档"}},
		{Code: "工单积压", Name: "负责人排班", Description: "部门排班", Tags: []string{"工单", "日报"}},
		{Code: "d", Name: "Privacy", Description: "Incident timeline review", Tags: []string{"Audit"}},
	}
	var search *sceneSearch
	for _, tc := range []struct {
		query string
		tags  []string
		want  []string
	}{
		{" 工单积压 ", []string{"工单", "日报"}, []string{"b", "a"}},
		{"工单 原因", nil, []string{"a", "b", "c"}},
		{"INCIDENT", []string{"Audit"}, []string{"d"}},
		{"INCIDENT", []string{"audit"}, []string{}},
		{"", []string{"日报"}, []string{"a", "b", "工单积压"}},
		{"", nil, []string{"a", "b", "c", "工单积压", "d"}},
	} {
		got := search.rank(context.Background(), nil, "tenant", tc.query, tc.tags, candidates)
		if !slices.Equal(got, tc.want) {
			t.Errorf("rank for %q / %v = %v, want %v", tc.query, tc.tags, got, tc.want)
		}
	}
}

func TestSceneEmbeddingWireAndIndexOrder(t *testing.T) {
	const apiKey = "example-local-fixture-key"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/embeddings" ||
			r.Header.Get("Authorization") != "Bearer "+apiKey || r.Header.Get("Content-Type") != "application/json" {
			t.Error("embedding request does not match the configured JSON protocol")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var input struct {
			Model string
			Input []string
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Model != "mock-model" ||
			!slices.Equal(input.Input, []string{"查询", "业务描述"}) {
			t.Error("embedding request did not contain the expected input text")
		}
		fmt.Fprint(w, `{"data":[{"index":1,"embedding":[0,1]},{"index":0,"embedding":[1,0]}]}`)
	}))
	defer server.Close()
	search, err := newSceneSearch(server.URL+"/v1/embeddings", "mock-model", apiKey)
	if err != nil {
		t.Fatal(err)
	}
	if got := search.embed(context.Background(), []string{"查询", "业务描述"}); !reflect.DeepEqual(got, [][]float32{{1, 0}, {0, 1}}) {
		t.Errorf("embedding response not aligned with request indexes: %v", got)
	}
	if got := sceneEmbeddingText(strings.Repeat("检", 1100) + "索"); len(got) > 3072 || !utf8.ValidString(got) {
		t.Errorf("invalid text truncation at Unicode boundary: %d bytes", len(got))
	}
}

func TestSceneEmbeddingProviderFailures(t *testing.T) {
	var followedRedirect atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			w.Header().Set("Location", "/unexpected")
			w.WriteHeader(http.StatusTemporaryRedirect)
		case "/unexpected":
			followedRedirect.Store(true)
		case "/oversized":
			fmt.Fprint(w, strings.Repeat(" ", sceneEmbeddingBody+1))
		case "/duplicate":
			fmt.Fprint(w, `{"data":[{"index":0,"embedding":[1,0]},{"index":0,"embedding":[0,1]}]}`)
		case "/zero":
			fmt.Fprint(w, `{"data":[{"index":0,"embedding":[0,0]},{"index":1,"embedding":[0,1]}]}`)
		}
	}))
	defer server.Close()
	for _, path := range []string{"/redirect", "/oversized", "/duplicate", "/zero"} {
		search, err := newSceneSearch(server.URL+path, "mock-model", "")
		if err != nil {
			t.Fatal(err)
		}
		if search.embed(context.Background(), []string{"a", "b"}) != nil {
			t.Errorf("%s returned an invalid embedding", path)
		}
	}
	if followedRedirect.Load() {
		t.Error("embedding client followed a moved endpoint")
	}
}
