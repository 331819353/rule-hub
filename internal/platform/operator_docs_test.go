package platform

import "testing"

// TestEveryOperatorDocumented 每个内置算子都有示例效果，且参数说明能对应示例中的每个取值。
func TestEveryOperatorDocumented(t *testing.T) {
	for _, e := range operatorLibrary {
		d, ok := operatorDocs[e.Method]
		if !ok || d.Effect == "" {
			t.Errorf("%s 缺少说明", e.Method)
			continue
		}
		text := e.Application
		if e.Method != "datasource" {
			text = text[1:]
		}
		calls, _, err := readFlowCalls(text)
		if err != nil || len(calls) != 1 {
			t.Fatal(e.Method, err)
		}
		required, repeat := 0, false
		for _, a := range d.Arguments {
			if a.Name == "" {
				t.Errorf("%s 的参数没有名称", e.Method)
			}
			if !a.Optional {
				required++
			}
			repeat = repeat || a.Repeat
		}
		given := len(calls[0].args)
		if given < required || given > len(d.Arguments) && !repeat {
			t.Errorf("%s 示例有 %d 个取值，说明中必填 %d 个、共 %d 个", e.Method, given, required, len(d.Arguments))
		}
	}
	if len(operatorDocs) != len(operatorLibrary) {
		t.Errorf("说明 %d 项，算子 %d 个", len(operatorDocs), len(operatorLibrary))
	}
}
