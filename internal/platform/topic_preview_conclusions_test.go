package platform

import (
	"reflect"
	"testing"

	"rulehub/internal/engine"
)

func TestTopicEffectParamsApplyDefaultsAndAcceptOmittedRequiredValues(t *testing.T) {
	topic := topicConfig{
		SearchParameters: []topicSearchParameter{
			{Name: "day", Type: "date", Required: true, InputFormat: "YYYYMMDD"},
			{Name: "regions", ParameterID: "region", Type: "string", Shape: "list", Required: true},
		},
		AutomaticSearch: &topicAutomaticSearch{UnitParameters: []engine.Parameter{
			{Name: "count", Type: "integer", Default: 0, Required: true},
			{Name: "active", Type: "boolean", Default: false, Required: true},
			{Name: "category", Type: "string", Required: true},
		}},
	}
	defaults, err := topic.normalizeEffectParams(nil)
	if err != nil || !reflect.DeepEqual(defaults, map[string]any{"count": int64(0), "active": false}) {
		t.Fatalf("unexpected preview defaults: %v, %v", defaults, err)
	}
	override, err := topic.normalizeEffectParams(map[string]any{"day": "20261129", "regions": []any{"east"}, "active": true})
	if err != nil || override["day"] != "2026-11-29" || !reflect.DeepEqual(override["regions"], []any{"east"}) || override["active"] != true {
		t.Fatalf("unexpected preview overrides: %v, %v", override, err)
	}
	if _, err := topic.normalizeEffectParams(map[string]any{"day": "bad"}); err == nil {
		t.Fatal("an explicitly supplied invalid value should be rejected")
	}
	if _, err := topic.normalizeSearch(nil, nil, nil); err == nil || asProblem(err).Field != "params.regions" ||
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
