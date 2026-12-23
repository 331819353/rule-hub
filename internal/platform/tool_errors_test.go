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
