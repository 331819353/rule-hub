package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestReadGate 只有明确的句式才算执行门槛；举例、单元内的分支与顺带提到的编码都不算。
func TestReadGate(t *testing.T) {
	for _, tc := range []struct {
		text  string
		gate  string
		fixed string
	}{
		{"仅当入参 rowParamOrg = BU09263 时执行，否则不执行。", "为 BU09263", "BU09263"},
		{"入参 rowParamOrg 等于 BU09263 时，本单元不执行。", "", "BU09263"},
		{"rowParamOrg 为 BU09263 时不执行本单元", "不为 BU09263", ""},
		{"rowParamOrg != 'BU09263' 时执行", "不为 BU09263", ""},
		{"rowParamOrg ≠ BU09263 時跳過", "为 BU09263", "BU09263"},
		{"入参：rowParamOrg=BU0102、BU0103 时才输出本章节", "为 BU0102、BU0103", "BU0102、BU0103"},
		{"## 执行条件\n- 产业组织（rowParamOrg）属于 [BU09263]", "为 BU09263", "BU09263"},
		{"| 执行门槛 | `rowParamOrg` = `BU09263` |", "为 BU09263", "BU09263"},
		{"本单元仅适用于 rowParamOrg 为「华东」", "为 华东", "华东"},
		{"入参为 BU09263 时执行", "为 BU09263", "BU09263"},
		// 单元内的分支：写明了执行、输出的具体内容。
		{"rowParamOrg = BU0102 时执行第二条，rowParamOrg = BU0103 时输出同比", "", "BU0102、BU0103"},
		{"rowParamOrg = BU0102 时展示", "", "BU0102"},
		{"period = 2026-11 或 rowParamOrg = BU0102 时执行", "", "BU0102"},
		{"period 为空且 rowParamOrg = BU0102 时不执行", "", "BU0102"},
		// 前后矛盾，读不准。
		{"rowParamOrg = BU0102 时执行。rowParamOrg = BU0102 时不执行", "", "BU0102"},
		// 顺带提到、举例与其他参数。
		{"BU09263 是智家整体的编码，制冷为 BU0102", "", ""},
		{"入参可以是单个产业，例如 rowParamOrg = BU0102", "", ""},
		{"otherRowParamOrg = BU0102 时执行", "", ""},
		{"rowParamOrg 为 null 时执行", "", ""},
	} {
		got := readGate(tc.text, []string{"rowParamOrg", "产业组织"}, true)
		gate := ""
		if got.Gate != nil {
			gate = got.Gate.text()
		}
		if gate != tc.gate || strings.Join(got.Fixed, "、") != tc.fixed {
			t.Errorf("%s：门槛 %q 编码 %q", tc.text, gate, got.Fixed)
		}
	}
	if got := readGate("入参为 BU09263 时执行", []string{"rowParamOrg"}, false); got.Gate != nil {
		t.Error("单元绑定多个文本参数时，「入参」所指不明")
	}
}

// gateTenant 构造工单中的主题：两个单元绑定同一参数 rowParamOrg（默认 BU0102），设计分别为 designs。
func gateTenant(designs [2]string, whens [2]*sectionCondition) (*tenantState, *object) {
	current := 1
	scenes := map[string]*object{}
	sections := []section{}
	for i, code := range []string{"objects", "whole"} {
		raw, _ := json.Marshal(body{"name": code, "analysisMarkdown": designs[i], "datasets": []body{{"datasetId": "d", "tableId": "t"}},
			"unifiedParameterBindings": []body{{"parameterId": "p_org", "bindings": []body{{"datasetId": "d", "fieldId": "org", "operator": "eq", "transform": "identity"}}}}})
		scenes[code] = &object{Code: code, CurrentVersion: &current, Versions: map[int]*version{1: {Version: 1, Config: raw}}}
		sections = append(sections, section{Code: code, Title: []string{"达成", "智家整体"}[i], Scene: code, FollowCurrent: true, When: whens[i]})
	}
	raw, _ := json.Marshal(topicConfig{Name: "收入利润", Sections: sections})
	topic := &object{Code: "income", DraftRevision: 1, Config: raw, Versions: map[int]*version{}, Publications: map[string]publication{}}
	return &tenantState{Members: map[string]string{"admin": "tenant_admin"}, Sources: map[string]sourceRegistration{"s": {}},
		MemberGrants:        map[string]map[string]grant{"admin": {"t": {Readable: []string{"org"}, Usable: []string{"org"}}}},
		ResultRegistrations: map[string]resultRegistration{"t": {Table: engine.Table{ID: "t", SourceID: "s", Fields: []engine.Field{{ID: "org", Alias: "org", ColumnName: "org", Type: "string"}}}}},
		ParameterAssets:     map[string]parameterAsset{"p_org": {ID: "p_org", Code: "rowParamOrg", Name: "产业组织", Description: "按产业筛选", Type: "string", Default: json.RawMessage(`"BU0102"`)}},
		Resources:           map[string]map[string]*object{"scenes": scenes, "topics": {topic.Code: topic}}}, topic
}

// TestUnitGatesBeforeRelease 互斥单元缺少执行条件时拦下，两者都设置后放行；编码与默认值不一致只提示。
func TestUnitGatesBeforeRelease(t *testing.T) {
	when := func(op string) *sectionCondition {
		return &sectionCondition{Parameter: "rowParamOrg", Op: op, Values: []string{"BU09263"}}
	}
	exclusive := [2]string{"rowParamOrg = BU09263 时不执行。", "仅当 rowParamOrg = BU09263 时执行。"}
	for _, tc := range []struct {
		name     string
		designs  [2]string
		whens    [2]*sectionCondition
		open     []string
		field    string
		warnings int
	}{
		{"都没有设置", exclusive, [2]*sectionCondition{}, []string{"达成", "智家整体"}, "/config/sections/0/when", 1},
		{"只设置一个", exclusive, [2]*sectionCondition{when(conditionNotIn), nil}, []string{"智家整体"}, "/config/sections/1/when", 1},
		{"都已设置", exclusive, [2]*sectionCondition{when(conditionNotIn), when(conditionIn)}, nil, "", 1},
		{"共用参数但不互斥", [2]string{"仅当 rowParamOrg = BU0102、BU09263 时执行。", "仅当 rowParamOrg = BU09263 时执行。"}, [2]*sectionCondition{}, nil, "", 1},
		{"顺带提到编码", [2]string{"BU0102 是制冷产业。", "整体编码是 BU09263，按产业汇总。"}, [2]*sectionCondition{}, nil, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tenant, o := gateTenant(tc.designs, tc.whens)
			topic, err := configDecode[topicConfig](o.Config)
			if err != nil {
				t.Fatal(err)
			}
			check, err := topic.checkUnitGates(tenant)
			if err != nil {
				t.Fatal(err)
			}
			if (check.conflict != "") != (tc.open != nil) || check.field != tc.field || len(check.warnings) != tc.warnings {
				t.Fatalf("%+v", check)
			}
			if tc.open != nil && (!strings.Contains(check.conflict, "但「"+strings.Join(tc.open, "」「")+"」没有设置执行条件") || !strings.Contains(check.conflict, "产业组织（rowParamOrg）")) {
				t.Error(check.conflict)
			}
			if tc.warnings > 0 && (!strings.Contains(check.warnings[0], "「智家整体」的设计写的是 BU09263") || !strings.Contains(check.warnings[0], "默认值是 BU0102")) {
				t.Error(check.warnings)
			}
			if topic.Sections[0].Version != 0 {
				t.Error("核对不应改动主题配置")
			}
		})
	}
}

// TestGenericSubjectWithSeveralParameters 单元绑定多个文本参数时，「入参」有唯一线索才认定并拦下，否则提示，不静默略过。
func TestGenericSubjectWithSeveralParameters(t *testing.T) {
	designs := [2]string{"入参=BU09263 时不执行，产业/链群 BU 才执行", "仅当入参=BU09263 才执行，其他编码整体静默"}
	named := [2]string{"rowParamOrg=BU09263 时不执行", designs[1]}
	when := func(op string) *sectionCondition {
		return &sectionCondition{Parameter: "rowParamOrg", Op: op, Values: []string{"BU09263"}}
	}
	for _, tc := range []struct {
		name     string
		designs  [2]string
		whens    [2]*sectionCondition
		org, bu  string
		open     string
		warnings []string
	}{
		{"没有线索", designs, [2]*sectionCondition{}, "BU0102", "", "", []string{"「达成」写明入参不为 BU09263 时执行", "「智家整体」写明入参为 BU09263 时执行"}},
		{"默认值是线索", designs, [2]*sectionCondition{}, "BU09263", "BU0102", "但「达成」「智家整体」没有设置", nil},
		{"两个参数默认值相同", designs, [2]*sectionCondition{}, "BU09263", "BU09263", "", []string{"「达成」", "「智家整体」"}},
		{"其他单元点名了参数", named, [2]*sectionCondition{}, "BU0102", "", "但「达成」「智家整体」没有设置", []string{"「智家整体」的设计写的是 BU09263"}},
		{"只设置一个", designs, [2]*sectionCondition{when(conditionNotIn), nil}, "BU0102", "", "但「智家整体」没有设置", []string{"「智家整体」的设计写的是 BU09263"}},
		{"都已设置", designs, [2]*sectionCondition{when(conditionNotIn), when(conditionIn)}, "BU0102", "", "", []string{"「智家整体」的设计写的是 BU09263"}},
		{"只是提到编码", [2]string{"入参：bu = B1 时展示同比", "整体编码是 BU09263"}, [2]*sectionCondition{}, "BU0102", "", "", nil},
	} {
		tenant, o := gateTenant(tc.designs, tc.whens)
		for _, scene := range tenant.Resources["scenes"] {
			scene.Versions[1].Config = json.RawMessage(strings.Replace(string(scene.Versions[1].Config), `"unifiedParameterBindings":[`,
				`"unifiedParameterBindings":[{"parameterId":"p_bu","bindings":[{"datasetId":"d","fieldId":"bu","operator":"eq","transform":"identity"}]},`, 1))
		}
		asset := func(id, code, value string) {
			a := parameterAsset{ID: id, Code: code, Name: code, Type: "string"}
			if value != "" {
				a.Default = json.RawMessage(`"` + value + `"`)
			}
			tenant.ParameterAssets[id] = a
		}
		asset("p_org", "rowParamOrg", tc.org)
		asset("p_bu", "bu", tc.bu)
		topic, err := configDecode[topicConfig](o.Config)
		if err != nil {
			t.Fatal(err)
		}
		check, err := topic.checkUnitGates(tenant)
		if err != nil {
			t.Fatal(err)
		}
		if (check.conflict != "") != (tc.open != "") || !strings.Contains(check.conflict, tc.open) || len(check.warnings) != len(tc.warnings) {
			t.Errorf("%s：%+v", tc.name, check)
			continue
		}
		for i, want := range tc.warnings {
			if !strings.Contains(check.warnings[i], want) {
				t.Errorf("%s：%q", tc.name, check.warnings)
			}
		}
	}
}

// TestPublishStopsOnExclusiveUnits 发布入口使用同一核对：缺少执行条件时不产生版本，两者都设置后可以发布并带回提示。
func TestPublishStopsOnExclusiveUnits(t *testing.T) {
	designs := [2]string{"rowParamOrg = BU09263 时不执行。", "仅当 rowParamOrg = BU09263 时执行。"}
	publish := func(whens [2]*sectionCondition) (any, *object, error) {
		tenant, topic := gateTenant(designs, whens)
		req := httptest.NewRequest(http.MethodPost, "/topics/income/publish", strings.NewReader(`{"draftRevision":1,"expectedCurrentVersion":null}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "publish-income")
		rq := &request{r: req, w: httptest.NewRecorder(), tenant: tenant, account: session{user: "admin"}}
		result, _, err := (&Server{}).publish(rq, "topics", topic)
		return result, topic, err
	}
	if _, topic, err := publish([2]*sectionCondition{}); err == nil || !strings.Contains(asProblem(err).Message, "没有设置执行条件") || len(topic.Versions) != 0 {
		t.Fatal(err, topic.Versions)
	}
	result, topic, err := publish([2]*sectionCondition{{Parameter: "rowParamOrg", Op: conditionNotIn, Values: []string{"BU09263"}}, {Parameter: "rowParamOrg", Values: []string{"BU09263"}}})
	if err != nil || len(topic.Versions) != 1 {
		t.Fatal(err)
	}
	if warnings, _ := result.(body)["warnings"].([]string); len(warnings) != 1 {
		t.Errorf("%v", result)
	}
}

// TestBranchUsesEffectiveDefault 省略入参时，执行条件按取数实际使用的默认值判断，与显式传入该值的结果相同。
func TestBranchUsesEffectiveDefault(t *testing.T) {
	when := func(op string) *sectionCondition {
		return &sectionCondition{Parameter: "rowParamOrg", Op: op, Values: []string{"BU09263"}}
	}
	build := func(chain bool, bound any) topicConfig {
		p := topicSearchParameter{Name: "rowParamOrg", ParameterID: "p_org", Type: "string"}
		for _, code := range []string{"objects", "whole"} {
			p.Bindings = append(p.Bindings, topicSearchBinding{SectionCode: code, DatasetID: "d", FieldID: "org", Operator: "eq", Transform: "identity", Default: bound})
			if chain {
				p.Bindings = append(p.Bindings, topicSearchBinding{SectionCode: code, DatasetID: "d", Chain: true})
			}
		}
		return topicConfig{SearchParameters: []topicSearchParameter{p}, AutomaticSearch: &topicAutomaticSearch{},
			Sections: []section{{Code: "objects", Title: "达成", When: when(conditionNotIn)}, {Code: "whole", Title: "智家整体", When: when(conditionIn)}, {Code: "candy", Title: "CANDY"}}}
	}
	for _, tc := range []struct {
		name   string
		chain  bool
		sealed string
		bound  any
		asset  string
		input  map[string]any
		want   string
	}{
		{"算子引用，默认制冷", true, "", nil, "BU0102", nil, "objects"},
		{"算子引用，默认整体", true, "", nil, "BU09263", nil, "whole"},
		{"章节封存的默认值优先", true, "BU09263", nil, "BU0102", nil, "whole"},
		{"没有算子引用", false, "", nil, "BU09263", nil, "whole"},
		{"数据集默认值优先", false, "", "BU09263", "BU0102", nil, "whole"},
		{"传入值优先", true, "BU09263", "BU09263", "BU09263", map[string]any{"rowParamOrg": "BU0102"}, "objects"},
		{"没有默认值", true, "", nil, "", nil, "objects"},
	} {
		topic := build(tc.chain, tc.bound)
		assets := map[string]parameterAsset{"p_org": {ID: "p_org", Code: "rowParamOrg", Type: "string"}}
		if tc.asset != "" {
			assets["p_org"] = parameterAsset{ID: "p_org", Code: "rowParamOrg", Type: "string", Default: json.RawMessage(`"` + tc.asset + `"`)}
		}
		if tc.sealed != "" {
			for _, code := range []string{"objects", "whole"} {
				topic.SearchParameters[0].setChainDefault(code, json.RawMessage(`"`+tc.sealed+`"`))
			}
		}
		params, err := topic.normalizeSearchWithPreviewDefaults(nil, nil, tc.input, topic.releasedDefaults(assets))
		if err != nil {
			t.Fatal(tc.name, err)
		}
		explicit := map[string]bool{}
		for name := range tc.input {
			explicit[name] = true
		}
		before := len(params)
		got, err := topic.forParams(branchInput{params, explicit, assets}, "")
		if err != nil || len(got.Sections) != 2 || got.Sections[0].Code != tc.want || got.Sections[1].Code != "candy" {
			t.Errorf("%s：%+v %v", tc.name, got.Sections, err)
			continue
		}
		if len(params) != before {
			t.Errorf("%s：默认值不应写回入参 %v", tc.name, params)
		}
		if value := parameterTexts(got.branch.params["rowParamOrg"]); len(value) > 0 && !strings.Contains(got.branch.note, "rowParamOrg = "+value[0]) {
			t.Errorf("%s：说明应写出实际使用的值 %s", tc.name, got.branch.note)
		}
	}
}

// TestUnboundDatasetNotice 本次有取值时，提示没有绑定该参数的数据集；执行的单元全都没有绑定时同样提示。
func TestUnboundDatasetNotice(t *testing.T) {
	topic := topicConfig{SearchParameters: []topicSearchParameter{{Name: "rowParamOrg", Label: "产业组织", ParameterID: "p_org", Type: "string",
		Bindings: []topicSearchBinding{{SectionCode: "objects", DatasetID: "a", FieldID: "org"}}}}}
	units := []unboundUnit{{section{Code: "objects", Title: "达成"}, engine.Config{Datasets: []engine.Dataset{{DatasetID: "a", TableID: "t"}}}},
		{section{Code: "candy", Title: "CANDY"}, engine.Config{Datasets: []engine.Dataset{{DatasetID: "b", TableID: "t"}}}}}
	name := func(ds engine.Dataset, _ int) string { return "明细" + ds.DatasetID }
	topic.branch = &topicBranch{params: map[string]any{"rowParamOrg": "BU0102"}}
	got := topic.unboundNotices(units, name)
	if len(got) != 1 || !strings.Contains(got[0], "「CANDY · 明细b」没有绑定参数「产业组织（rowParamOrg）」，未按 BU0102 筛选") {
		t.Fatal(got)
	}
	excluded := slices.Clone(units)
	excluded[1].cfg.UnifiedParameterBindings = []engine.UnifiedParameterBinding{{ParameterID: "p_org", ExcludedDatasetIDs: []string{"b"}}}
	if got := topic.unboundNotices(excluded, name); len(got) != 0 {
		t.Error("作者明确排除的数据集不提示", got)
	}
	if got := topic.unboundNotices(units[1:], name); len(got) != 1 {
		t.Error("入参完全没有生效时也应提示", got)
	}
	topic.branch.params = nil
	if got := topic.unboundNotices(units, name); len(got) != 0 {
		t.Error("没有取值时没有筛选，不提示", got)
	}
}
