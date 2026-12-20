package platform

import (
	"encoding/json"
	"testing"

	"rulehub/internal/engine"
)

// periodTopic 构造一个按报表月份筛选累计走势的主题。参数库默认值为 2026-11，字段绑定为等于。
func periodTopic(automatic []engine.Parameter, change func(*topicSearchParameter)) (topicConfig, map[string]parameterAsset) {
	p := topicSearchParameter{Name: "period", ParameterID: "param_period", Type: "string",
		Bindings: []topicSearchBinding{{SectionCode: "trend", DatasetID: "ytd", FieldID: "report_period", Operator: "eq", ValueSource: "raw", Transform: "identity"}}}
	if change != nil {
		change(&p)
	}
	return topicConfig{SearchParameters: []topicSearchParameter{p}, AutomaticSearch: &topicAutomaticSearch{UnitParameters: automatic}},
		map[string]parameterAsset{"param_period": {ID: "param_period", Code: "period", Type: "string", Default: json.RawMessage(`"2026-11"`)}}
}

// releasedFilter 按对外执行的步骤求出数据读取条件中的取值；没有筛选时第二个返回值为假。
func releasedFilter(t *testing.T, topic topicConfig, assets map[string]parameterAsset, input map[string]any) (any, bool, engine.Config, map[string]any) {
	t.Helper()
	params, err := topic.normalizeSearchWithPreviewDefaults(nil, nil, input, topic.releasedDefaults(assets))
	if err != nil {
		t.Fatal(err)
	}
	explicit := map[string]bool{}
	for name := range input {
		explicit[name] = true
	}
	cfg, _, err := topic.datasetSearchWithExplicit(engine.Config{}, "trend", "ytd", params, explicit, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.SearchConditions) == 0 {
		return nil, false, cfg, params
	}
	return cfg.SearchConditions[0].Value, true, cfg, params
}

// TestOmittedParameterFiltersLikeItsDefault 省略参数与显式传入默认值须得到相同的数据筛选，显式传入的其他值优先。
// 缺少筛选时，累计快照表会把每个报表月份的历史数据重复加总。
func TestOmittedParameterFiltersLikeItsDefault(t *testing.T) {
	chained := func(p *topicSearchParameter) {
		p.Bindings = append(p.Bindings, topicSearchBinding{SectionCode: "trend", DatasetID: "ytd", Chain: true})
		// 链路发布后参数库改过默认值：数据读取仍跟随链路封存的值。
		p.setChainDefault("trend", json.RawMessage(`"2026-10"`))
	}
	for _, tc := range []struct {
		name   string
		change func(*topicSearchParameter)
		input  map[string]any
		want   string
	}{
		{"asset default", nil, nil, "2026-11"},
		{"caller value", nil, map[string]any{"period": "2026-08"}, "2026-08"},
		{"dataset default first", func(p *topicSearchParameter) { p.Bindings[0].Default = "2026-09" }, nil, "2026-09"},
		{"same default as the chain", chained, nil, "2026-10"},
		{"caller value with a chain", chained, map[string]any{"period": "2026-08"}, "2026-08"},
	} {
		topic, assets := periodTopic(nil, tc.change)
		value, filtered, _, params := releasedFilter(t, topic, assets, tc.input)
		if !filtered || value != tc.want {
			t.Errorf("%s: filter %v %v, want %s", tc.name, value, filtered, tc.want)
		}
		// 算子引用的参数省略时不写入取值，算子仍可使用引用处的默认值。
		if _, given := params["period"]; tc.change != nil && len(topic.SearchParameters[0].chainDefaults) > 0 && tc.input == nil && given {
			t.Errorf("%s: the chain's own default was overridden: %v", tc.name, params)
		}
	}
	// 参数库没有默认值时，选填参数省略仍表示不筛选。
	topic, assets := periodTopic(nil, nil)
	assets["param_period"] = parameterAsset{ID: "param_period", Code: "period", Type: "string"}
	if value, filtered, _, _ := releasedFilter(t, topic, assets, nil); filtered {
		t.Errorf("unexpected filter %v", value)
	}
}

// TestRequiredParameterIsStillRequiredWithADefault 必填参数和必填的单元原有参数不因参数库有默认值而变成选填。
func TestRequiredParameterIsStillRequiredWithADefault(t *testing.T) {
	for _, tc := range []struct {
		automatic []engine.Parameter
		required  bool
	}{{nil, true}, {[]engine.Parameter{{Name: "period", Type: "string", Required: true}}, false}} {
		topic, assets := periodTopic(tc.automatic, func(p *topicSearchParameter) { p.Required = tc.required })
		if _, err := topic.normalizeSearchWithPreviewDefaults(nil, nil, nil, topic.releasedDefaults(assets)); err == nil || asProblem(err).Field != "params.period" {
			t.Errorf("required=%v: %v", tc.required, err)
		}
	}
}

// TestDatasetInputDefaultStaysAheadOfTheAsset 数据集为接口入参声明了默认值时，省略的参数不以参数库的值覆盖它。
func TestDatasetInputDefaultStaysAheadOfTheAsset(t *testing.T) {
	topic, assets := periodTopic(nil, nil)
	params, err := topic.normalizeSearchWithPreviewDefaults(nil, nil, nil, topic.releasedDefaults(assets))
	if err != nil {
		t.Fatal(err)
	}
	dataset := engine.Dataset{DatasetID: "ytd", TableID: "t", APIInputParams: []engine.DatasetAPIInputParam{
		{Input: "/period", ParameterIDs: []string{"param_period"}, Defaults: map[string]any{"param_period": "2026-09"}}}}
	for _, explicit := range []bool{false, true} {
		cfg, _, err := topic.datasetSearchWithExplicit(engine.Config{Datasets: []engine.Dataset{dataset}}, "trend", "ytd", params, map[string]bool{"period": explicit}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, passed := cfg.APIParameterValues["period"]; passed != explicit {
			t.Errorf("explicit=%v: %v", explicit, cfg.APIParameterValues)
		}
	}
}
