package platform

import (
	"encoding/json"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestUnitParametersFromAPIInputs: 只绑定在接口可控入参或入参过滤上的参数同样交给撰写步骤，取值与读取数据时一致。
// 缺少它们时，智能体会把设计思路里「入参=「华东」时不执行」的条件误写成本次入参。
func TestUnitParametersFromAPIInputs(t *testing.T) {
	assets := map[string]parameterAsset{
		"p_region": {ID: "p_region", Code: "region", Name: "区域", Type: "string", Default: json.RawMessage(`"华南"`)},
		"p_store":  {ID: "p_store", Code: "store", Name: "门店", Type: "string"},
		"p_year":   {ID: "p_year", Code: "year", Name: "年份", Type: "string", Default: json.RawMessage(`"2026"`)},
	}
	// config 生成一个或多个接口数据集；defaults 依次是各数据集为区域单独设置的默认值，空文字表示没有设置。
	config := func(defaults ...string) engine.Config {
		var cfg engine.Config
		for i, value := range defaults {
			param := engine.DatasetAPIInputParam{Input: "/region", ParameterIDs: []string{"p_region", "p_store"}}
			if value != "" {
				param.Defaults = map[string]any{"p_region": value}
			}
			cfg.Datasets = append(cfg.Datasets, engine.Dataset{DatasetID: string(rune('a' + i)), Name: "数据集" + string(rune('A'+i)), APIInputParams: []engine.DatasetAPIInputParam{param},
				APIInputFilters: []engine.DatasetAPIInputFilter{{Input: "/year", Values: []engine.DatasetAPIInputValue{{ParameterID: "p_year"}}}}})
		}
		return cfg
	}
	for _, c := range []struct {
		name          string
		cfg           engine.Config
		values        map[string]any
		given         map[string]bool
		value, source string
	}{
		{"参数库默认值", config(""), nil, nil, "华南", "default"},
		{"手动填写", config(""), map[string]any{"region": "华北"}, nil, "华北", "input"},
		{"已补上的默认值不算传入", config(""), map[string]any{"region": "华南"}, map[string]bool{}, "华南", "default"},
		{"发行版固定的默认值", config(""), map[string]any{"region": "西南"}, map[string]bool{}, "西南", "default"},
		{"数据集默认值优先", config("华北"), map[string]any{"region": "华南"}, map[string]bool{}, "华北", "default"},
		{"传入值优先于数据集默认值", config("华北"), map[string]any{"region": "华东"}, map[string]bool{"region": true}, "华东", "input"},
		{"各数据集默认值相同", config("华北", "华北"), nil, nil, "华北", "default"},
	} {
		params := resolveUnitParameters(c.cfg, assets, c.values, c.given)
		if len(params) != 3 || params[0].Value != c.value || params[0].Source != c.source || params[0].DatasetValues != nil {
			t.Errorf("%s: %+v", c.name, params)
			continue
		}
		if params[1].Code != "store" || params[1].Value != nil || params[1].Source != "" || params[2].Value != "2026" {
			t.Errorf("%s: %+v", c.name, params[1:])
		}
	}

	// 数据集之间取值不同时逐个列出，不能只写其中一个。
	mixed := resolveUnitParameters(config("华北", ""), assets, nil, nil)[0]
	if mixed.Value != "华南" || mixed.DatasetValues["数据集A"] != "华北" || mixed.DatasetValues["数据集B"] != "华南" {
		t.Errorf("mixed = %+v", mixed)
	}

	// 统一参数关联字段时设置的默认值同样优先于参数库。
	bound := engine.Config{UnifiedParameterBindings: []engine.UnifiedParameterBinding{{ParameterID: "p_region",
		Bindings: []engine.UnifiedParameterFieldBinding{{DatasetID: "a", FieldID: "region", Operator: "eq", Default: "华北"}}}}}
	if got := resolveUnitParameters(bound, assets, nil, nil); len(got) != 1 || got[0].Value != "华北" {
		t.Errorf("bound = %+v", got)
	}

	// 撰写步骤收到的上下文带有实际取值，并说明条件中的取值不是本次入参。
	job := &unitAnalysisJob{title: "非华东门店", design: "入参=「华东」时不执行，其他区域才执行。", params: resolveUnitParameters(config(""), assets, nil, nil)}
	ctx := newRuleConfigMCPHandler(job).unitContext()
	if got, _ := ctx["parameters"].([]unitParameter); len(got) != 3 || got[0].Value != "华南" {
		t.Errorf("context parameters = %+v", ctx["parameters"])
	}
	if notice, _ := ctx["parameterNotice"].(string); !strings.Contains(notice, "不是本次入参") {
		t.Errorf("notice = %q", notice)
	}
}
