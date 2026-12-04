package platform

import (
	"encoding/json"
	"reflect"
	"testing"

	"rulehub/internal/engine"
)

func TestTopicEffectParamsApplyDefaultsAndAcceptOmittedRequiredValues(t *testing.T) {
	topic := topicConfig{
		SearchParameters: []topicSearchParameter{
			{Name: "day", ParameterID: "day", Type: "date", Required: true, InputFormat: "YYYYMMDD"},
			{Name: "regions", ParameterID: "region", Type: "string", Shape: "list", Required: true},
			{Name: "at", ParameterID: "at", Type: "timestamp", Required: true, InputFormat: "epochSeconds"},
		},
		AutomaticSearch: &topicAutomaticSearch{UnitParameters: []engine.Parameter{
			{Name: "count", Type: "integer", Default: 0, Required: true},
			{Name: "active", Type: "boolean", Default: false, Required: true},
			{Name: "category", Type: "string", Required: true},
		}},
	}
	assets := map[string]parameterAsset{
		"day":    {Type: "date", Default: json.RawMessage(`"2026-11-28"`)},
		"region": {Type: "string", Shape: "list", Default: json.RawMessage(`["west"]`)},
		"at":     {Type: "timestamp", Default: json.RawMessage(`"2026-11-28T00:00:00.123Z"`)},
	}
	defaults, err := topic.normalizeEffectParams(nil, assets)
	if err != nil || !reflect.DeepEqual(defaults, map[string]any{"count": int64(0), "active": false,
		"day": "2026-11-28", "regions": []any{"west"}, "at": "2026-11-28T00:00:00.123Z"}) {
		t.Fatalf("unexpected preview defaults: %v, %v", defaults, err)
	}
	override, err := topic.normalizeEffectParams(map[string]any{"day": "20261129", "regions": []any{"east"}, "active": true}, assets)
	if err != nil || override["day"] != "2026-11-29" || !reflect.DeepEqual(override["regions"], []any{"east"}) || override["active"] != true {
		t.Fatalf("unexpected preview overrides: %v, %v", override, err)
	}
	if _, err := topic.normalizeEffectParams(map[string]any{"day": "bad"}, assets); err == nil {
		t.Fatal("an explicitly supplied invalid value should be rejected")
	}
	if _, err := topic.normalizeSearch(nil, nil, nil); err == nil || asProblem(err).Field != "params.day" ||
		!topic.SearchParameters[0].Required || !topic.AutomaticSearch.UnitParameters[2].Required {
		t.Fatalf("preview changed the required external contract: %v", err)
	}
}

func TestTopicEmptySampleDistinguishesLimitedReadAndRuleFiltering(t *testing.T) {
	for _, tc := range []struct {
		result     engine.Result
		sourceRows int
		want       string
	}{
		{engine.Result{ScanLimited: true}, 0, "在本次已扫描的范围内没有匹配记录。"},
		{engine.Result{Truncated: true}, 0, "在本次已扫描的范围内没有匹配记录。"},
		{engine.Result{Truncated: true}, 4, "的本次样本经规则处理后没有保留记录。"},
	} {
		sample := effectSample{name: "渠道库存", Result: tc.result}
		if got := sample.emptyPreviewNotice("库存复核", tc.sourceRows); got != "库存复核 · 渠道库存"+tc.want {
			t.Errorf("unexpected notice for %+v: %s", tc, got)
		}
	}
}
