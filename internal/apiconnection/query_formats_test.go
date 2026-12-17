package apiconnection

import (
	"encoding/json"
	"net/url"
	"slices"
	"testing"
)

// TestQueryInputsFormats 比对 URL 解码后的真实发送值。表单保存原始模板，每次调用按路径独立转换。
func TestQueryInputsFormats(t *testing.T) {
	cfg, err := Normalize(Config{BaseURL: "https://example.invalid", QueryInputFormats: map[string]string{
		"/tags": "array", "/filter": "json", "/params/area": "array", "/region": "repeat",
	}})
	if err != nil {
		t.Fatal(err)
	}
	fixed := url.Values{"name": {""}, "tags": {"A,B"}, "filter": {`{"id":1}`}, "params": {`{"area":"a,b","id":9007199254740993}`}, "region": {"x,y"}}.Encode()
	saved, err := NormalizeSourceCredentials(cfg, Credentials{QueryParams: fixed}, nil)
	if err != nil || saved.QueryParams != fixed {
		t.Fatal("source template was modified", err)
	}
	// 所有分支都用正式连接器的运行时参数构造函数，离线检查不监听端口。
	resolve := func(inputs map[string]any) url.Values {
		c, err := normalizeCredentials(cfg, saved, inputs)
		if err != nil {
			t.Fatal(err)
		}
		query, err := url.ParseQuery(c.QueryParams)
		if err != nil {
			t.Fatal(err)
		}
		return query
	}
	first := resolve(nil)
	if first.Get("tags") != `["A","B"]` || first.Get("params") != `{"area":["a","b"],"id":9007199254740993}` ||
		!slices.Equal(first["region"], []string{"x", "y"}) {
		t.Fatal("wrong defaults", first)
	}
	second := resolve(map[string]any{"/name": []any{"A&B", "C+D"}, "/region": []any{"red", "blue"}, "/tags": `["a,b",false,3]`,
		"/filter": `{"list":[1,2],"q":"a,b"}`, "/params/area": []any{"a,b", json.Number("0.10")}})
	if second.Get("name") != "A&B,C+D" || len(second["name"]) != 1 || !slices.Equal(second["region"], []string{"red", "blue"}) ||
		len(second["tags"]) != 1 || second.Get("tags") != `["a,b",false,3]` || second.Get("filter") != `{"list":[1,2],"q":"a,b"}` ||
		second.Get("params") != `{"area":["a,b",0.10],"id":9007199254740993}` {
		t.Fatal("wrong overrides", second)
	}
	if resolve(map[string]any{"/tags": "only"}).Get("tags") != `["only"]` || resolve(nil).Encode() != first.Encode() {
		t.Fatal("state leaked between calls")
	}
}

// TestQueryInputsFormatValidation 无效 JSON、未知格式、越权位置和父子覆盖必须在请求之前被拒绝。
func TestQueryInputsFormatValidation(t *testing.T) {
	for _, formats := range []map[string]string{{"/a": "invalid"}, {"/a": "json", "/a/b": "array"}, {"/a/b": "repeat"}, {"/secret": "json"}, {"/page": "array"}} {
		_, err := Normalize(Config{BaseURL: "https://example.invalid", QueryInputFormats: formats, Options: Options{CursorParameter: "page", NextCursorPath: "next"}})
		assertField(t, err, "/queryInputFormats")
	}
	cfg := Config{QueryInputFormats: map[string]string{"/doc": "json"}}
	for _, fixed := range []string{"other=a", "doc=invalid", "doc=%7B%7Dtext"} {
		_, err := NormalizeSourceCredentials(cfg, Credentials{QueryParams: fixed}, nil)
		assertField(t, err, "/queryInputFormats")
	}
	_, err := normalizeCredentials(cfg, Credentials{QueryParams: "doc="}, map[string]any{"/doc": "not json"})
	assertField(t, err, "/params")
}
