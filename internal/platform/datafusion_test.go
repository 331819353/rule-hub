package platform

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"

	"rulehub/internal/datafusion"
	"rulehub/internal/engine"
)

// TestDataFusionSettings 重建时无须传入开关，越界配额回到默认值。
func TestDataFusionSettings(t *testing.T) {
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", "/run/x.sock")
	t.Setenv("RULEHUB_DATAFUSION_MEMORY_MIB", "-1")
	t.Setenv("RULEHUB_DATAFUSION_TEMP_MIB", "64")
	if o := dataFusionSettings(t.Context()); o.Socket != "/run/x.sock" || o.Memory != 256<<20 || o.Temp != 64<<20 {
		t.Fatal(o)
	}
}

// TestDataFusionLibraryCoverage 核对所有登记方法均已提供编排契约。
func TestDataFusionLibraryCoverage(t *testing.T) {
	for _, o := range operatorLibrary {
		if o.Engine != datafusion.Engine() {
			t.Error(o.Method, o.Engine)
		}
		if o.Stage == "relation" && !datafusion.HasRelation(o.Method) {
			t.Error(o.Method)
		}
	}
}

// TestDataFusionChain 从用户可编辑的算子链文本出发，经原有编译与部署设置执行，核对实际执行后端与日志。
// 需要执行服务，未提供地址时跳过。
func TestDataFusionChain(t *testing.T) {
	socket := os.Getenv("RULEHUB_TEST_DATAFUSION_SOCKET")
	if socket == "" {
		t.Skip("requires RULEHUB_TEST_DATAFUSION_SOCKET")
	}
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", socket)
	d := chainTestDictionary()
	d.types = map[string]map[string]string{}
	for id, cols := range d.Fields {
		d.types[id] = map[string]string{}
		for _, f := range cols {
			d.types[id][f.ID] = f.Type
		}
	}
	m, err := d.compileChain(`datasource("sales").where("金额 >= 0").group("city").aggregate("sum(金额) AS 收入","count(*) AS 笔数").join(datasource("budget").group("city").aggregate("sum(目标) AS 目标额"),"城市","城市","left","预算_").derive("达成率","收入 / nullif(预算_目标额, 0)").orderBy("达成率 DESC NULLS LAST")`,
		engine.Measure{Rules: []string{"r"}, Label: "验证"})
	if err != nil {
		t.Fatal(err)
	}
	// 每个来源按自身字段生成数据，数值含不同小数位、空值与重复城市。
	inputs := map[string]engine.Result{}
	for _, src := range m.SourceInputs() {
		var result engine.Result
		for _, f := range d.Fields[src.Dataset] {
			result.Columns = append(result.Columns, engine.Column{FieldID: f.ID, Field: f.ID, Type: f.Type})
		}
		for i := range 30 {
			data := map[string]any{}
			for _, f := range d.Fields[src.Dataset] {
				switch f.Type {
				case "decimal", "integer", "number":
					data[f.ID] = []any{"1.25", "7", nil, "0.333", "0"}[i%5]
				case "string":
					data[f.ID] = []any{"杭州", "上海", nil, "北京"}[i%4]
				}
			}
			result.Rows = append(result.Rows, engine.Row{Data: data})
		}
		inputs[src.ScanKey()] = result
	}

	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	stream, err := engine.NewRelationStream(streamContext(t.Context()), nil, m.Left.Relation)
	if err != nil {
		t.Fatal(err)
	}
	for key, result := range inputs {
		if err = stream.Push(key, result); err != nil {
			t.Fatal(err)
		}
	}
	text := ""
	err = stream.Walk(m.Left.Relation, func(b engine.RelTable) error {
		text += fmt.Sprintln(b.Columns, b.Rows)
		return nil
	})
	stream.Close()
	slog.SetDefault(previous)
	if err != nil {
		t.Fatal(err)
	}
	if text == "" || !strings.Contains(logs.String(), "engine=datafusion") || strings.Contains(logs.String(), "level=ERROR") {
		t.Fatal(logs.String())
	}
}
