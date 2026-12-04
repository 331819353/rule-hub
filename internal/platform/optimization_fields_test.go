package platform

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"rulehub/internal/apiconnection"
	"rulehub/internal/engine"
)

// The polish dictionary lists only authorized registered fields with their
// enumerations, names the interface inputs, and marks datasets it cannot
// describe as unavailable instead of failing. It never contains field ids.
func TestOptimizationDatasetFieldsUseRegisteredMetadataOnly(t *testing.T) {
	enum := make([]any, 40)
	for i := range enum {
		enum[i] = i
	}
	sales := engine.Table{ID: "tbl_sales", SourceID: "src_db", Name: "销售明细", SortKeyFieldIDs: []string{"id"}, Fields: []engine.Field{
		{ID: "id", Alias: "id", ColumnName: "ID", Type: "string"},
		{ID: "status", Alias: "订单状态", ColumnName: "ORDER_STATUS", Type: "string", Enum: enum},
		{ID: "cost", Alias: "成本", ColumnName: "COST", Type: "number"},
	}}
	orders := engine.Table{ID: "tbl_orders", SourceID: "src_api", Name: "订单接口", Kind: "apiResult", SortKeyFieldIDs: []string{"id"},
		Fields: []engine.Field{{ID: "id", Alias: "id", Type: "string"}, {ID: "amount", Alias: "金额", ColumnName: "orderAmt", Type: "number"}}}
	tenant := &tenantState{
		Sources: map[string]sourceRegistration{"src_db": {ID: "src_db"}, "src_api": {ID: "src_api", API: &apiconnection.Config{QueryInputs: []string{"/area"}}}},
		ResultRegistrations: map[string]resultRegistration{
			// Sample values follow field authorization: cost is not readable.
			sales.ID:  {Table: sales, SampleValues: map[string][]string{"cost": {"leak-me"}}},
			orders.ID: {Table: orders, API: &apiconnection.ResultEndpoint{}, SampleValues: map[string][]string{"id": {"A", "B"}}},
		},
		ParameterAssets: map[string]parameterAsset{"param_area": {ID: "param_area", Name: "区域"}},
		// The editor may not read cost, and has no grant on the interface dataset's sibling.
		MemberGrants: map[string]map[string]grant{"editor": {
			sales.ID:  {Readable: []string{"id", "status"}},
			orders.ID: {Readable: []string{}},
		}},
	}
	cfg := engine.Config{Name: "订单分析",
		LocalParameters: []engine.LocalParameter{{ID: "local_month", Name: "统计月份", Type: "string"}},
		Datasets: []engine.Dataset{
			{DatasetID: "sales", Name: "销售", SourceID: "src_db", TableID: sales.ID},
			{DatasetID: "orders", SourceID: "src_api", TableID: orders.ID, APIInputFilters: []engine.DatasetAPIInputFilter{{
				Input: "/area", Values: []engine.DatasetAPIInputValue{{Fixed: "华东"}, {ParameterID: "param_area"}, {LocalParameterID: "local_month"}},
			}}},
			{DatasetID: "gone", SourceID: "src_db", TableID: "tbl_missing"},
		}}
	rq := &request{tenant: tenant, account: session{user: "editor"}}
	got := (&Server{}).optimizationDatasetFields(rq, cfg)

	salesEntry := got["sales"]
	if salesEntry.Name != "销售" || salesEntry.Kind != "table" || salesEntry.Unavailable != "" || len(salesEntry.Fields) != 2 {
		t.Fatalf("unexpected sales dictionary: %+v", salesEntry)
	}
	status := salesEntry.Fields[1]
	if status.Field != "订单状态" || status.SourceName != "ORDER_STATUS" || len(status.Enum) != maxOptimizationEnumValues {
		t.Fatalf("status field lost its business name, source name or bounded enumeration: %+v", status)
	}
	orderEntry := got["orders"]
	if orderEntry.Kind != "api" || orderEntry.Unavailable == "" || len(orderEntry.Fields) != 0 {
		t.Fatalf("interface dataset without readable fields must be unavailable: %+v", orderEntry)
	}
	wantInputs := []optimizationAPIInput{{Input: "/area", Fixed: []string{"华东"}, Parameters: []string{"区域", "统计月份"}}}
	if !reflect.DeepEqual(orderEntry.APIInputs, wantInputs) {
		t.Fatalf("unexpected interface inputs: %+v", orderEntry.APIInputs)
	}
	if got["gone"].Unavailable == "" {
		t.Fatal("an unregistered dataset must be marked unavailable")
	}
	encoded, _ := json.Marshal(got)
	if strings.Contains(string(encoded), "fieldId") || strings.Contains(string(encoded), "COST") || strings.Contains(string(encoded), "leak-me") {
		t.Fatalf("dictionary leaked field ids or unauthorized fields: %s", encoded)
	}

	// Granting the interface fields lists them under their business names.
	tenant.MemberGrants["editor"][orders.ID] = grant{Readable: []string{"id", "amount"}}
	orderEntry = (&Server{}).optimizationDatasetFields(rq, cfg)["orders"]
	if orderEntry.Unavailable != "" || len(orderEntry.Fields) != 2 || orderEntry.Fields[1].Field != "金额" || orderEntry.Fields[1].SourceName != "orderAmt" {
		t.Fatalf("unexpected interface fields: %+v", orderEntry)
	}
	if !reflect.DeepEqual(orderEntry.Fields[0].SampleValues, []string{"A", "B"}) || orderEntry.Fields[0].Enum != nil {
		t.Fatalf("discovered sample values must be listed apart from the enumeration: %+v", orderEntry.Fields[0])
	}
}

// Field notes are advisory but must trace to enabled drafts.
func TestRuleOptimizationAcceptsTraceableFieldNotes(t *testing.T) {
	logic := []engine.AgentRule{{RuleID: "r1", Enabled: true, Instruction: "毛利率低于 20% 标记"}}
	result := engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "毛利率", Instruction: "毛利率低于 20% 标记", SourceRuleIDs: []string{"r1"}}},
		StyleCards: []engine.RuleCard{}, Changes: []string{}, Conflicts: []engine.RuleConflict{},
		FieldNotes: []engine.RuleFieldNote{{SourceRuleIDs: []string{"r1"}, Message: "数据集中没有成本字段，毛利率无法计算。"}}}
	if !engine.ValidateRuleOptimization(result, logic, nil) {
		t.Fatal("a traceable field note was rejected")
	}
	result.FieldNotes[0].SourceRuleIDs = []string{"unknown"}
	if engine.ValidateRuleOptimization(result, logic, nil) {
		t.Fatal("an untraceable field note was accepted")
	}
}
