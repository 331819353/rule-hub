package platform

import (
	"encoding/json"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestQueryErrorsNameTheChoices: 数据集、字段与空值函数写错时，错误须给出可用的写法，模型才能一次改对。
func TestQueryErrorsNameTheChoices(t *testing.T) {
	ds := conclusionDatasetInput{ID: "d1", Name: "销售", Columns: []engine.Column{{Field: "region", Label: "大区", Type: "string"}, {Field: "amount", Label: "金额", Type: "decimal"}},
		Rows: []body{{"region": "华东", "amount": json.Number("1")}}}
	h := newRuleConfigMCPHandler(&unitAnalysisJob{inputs: []conclusionDatasetInput{ds}})
	const fields = "region(大区), amount(金额)"
	for _, tc := range []struct{ name, args, want string }{
		{"dataset", `{"dataset":"texts"}`, "available: d1 (销售)"},
		{"select", `{"dataset":"d1","select":["yl_lrv"]}`, fields},
		{"filter", `{"dataset":"d1","filters":[{"field":"x","op":"eq","value":1}]}`, fields},
		{"filter expr", `{"dataset":"d1","filters":[{"expr":"{x} > 1"}]}`, fields},
		{"order", `{"dataset":"d1","orderBy":[{"field":"x"}]}`, fields},
		{"group", `{"dataset":"d1","groupBy":["x"]}`, fields},
		{"metric", `{"dataset":"d1","metrics":[{"op":"sum","field":"x"}]}`, fields},
		{"aggregate order", `{"dataset":"d1","groupBy":["region"],"metrics":[{"op":"sum","field":"amount","alias":"total"}],"orderBy":[{"field":"x"}]}`, "available: region, total"},
		{"postfix null", `{"dataset":"d1","filters":[{"expr":"{amount} is_not_null"}]}`, "is_not_null({字段})"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(h.peekDataset(json.RawMessage(tc.args)))
			if text := strings.ReplaceAll(string(raw), `\\u003e`, ">"); !strings.Contains(text, tc.want) {
				t.Fatalf("error %s does not contain %q", text, tc.want)
			}
		})
	}
	// 结果自带的 _row 写进 select 时照常返回。
	out, err := executeMCPDatasetQuery(ds, mcpQueryDatasetArgs{Select: []string{"_row", "amount"}})
	if err != nil {
		t.Fatal(err)
	}
	if row := out["rows"].([]body)[0]; row["_row"] != 1 || row["amount"] == nil || row["region"] != nil {
		t.Fatalf("row = %v", row)
	}
}

// TestQueryErrorNamesTheOwner 复现拿规则结果表的「行层级」去查原始明细：错误须指出字段在哪个数据集，撰写与复核的查询相同；
// 任何数据集都没有该字段时不作提示。
func TestQueryErrorNamesTheOwner(t *testing.T) {
	h := newRuleConfigMCPHandler(&unitAnalysisJob{inputs: []conclusionDatasetInput{
		{ID: "d1", Name: "层级与分支判定", Columns: []engine.Column{{Field: "行层级", Label: "行层级", Type: "string"}}, Rows: []body{{"行层级": "大区"}}},
		{ID: "d2", Name: "原始明细", Columns: []engine.Column{{Field: "level_no", Label: "level_no", Type: "integer"}}, Rows: []body{{"level_no": 1}}},
	}})
	for name, query := range map[string]func(json.RawMessage) mcpToolResult{"撰写": h.queryDataset, "复核": h.peekDataset} {
		for args, want := range map[string]bool{
			`{"dataset":"d2","select":["行层级"]}`:                                         true,
			`{"dataset":"d2","filters":[{"field":"行层级","op":"eq","value":"大区"}]}`:       true,
			`{"dataset":"d2","groupBy":["行层级"],"metrics":[{"op":"count","alias":"n"}]}`: true,
			`{"dataset":"d2","select":["不存在"]}`:                                         false,
		} {
			res := query(json.RawMessage(args))
			text, _ := res.StructuredContent.(body)["error"].(string)
			if !res.IsError || !strings.Contains(text, "level_no") || strings.Contains(text, "而在 d1 (层级与分支判定)") != want {
				t.Errorf("%s %s：%s", name, args, text)
			}
		}
	}
}
