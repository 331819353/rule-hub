package platform

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// TestNormalizeSubmission 可无损还原的形状差异不再导致解析失败，数字原文保持不变。
func TestNormalizeSubmission(t *testing.T) {
	for name, raw := range map[string]string{
		"数字单元格":  `{"title":"核对","sections":[{"heading":"明细","layout":"table","columns":["产品线","收入"],"rows":[["冰箱",6278976.00],["空调",null]]}],"references":["p1.1",{"dataset":"p1","row":"2"},{"dataset":"p1"},7],"tones":{"a":1}}`,
		"对象行":    `{"title":"核对","sections":[{"heading":"明细","layout":"table","columns":["产品线","收入"],"rows":[{"收入":6278976.00,"产品线":"冰箱"},{"产品线":"空调"}]}],"references":[{"dataset":"p1","row":1},{"dataset":"p1","row":2}]}`,
		"字符串化章节": `{"title":"核对","sections":"[{\"heading\":\"明细\",\"layout\":\"table\",\"columns\":[\"产品线\",\"收入\"],\"rows\":[[\"冰箱\",6278976.00],[\"空调\",\"\"]]}]","references":["p1 第 1 行","p1#2"]}`,
	} {
		var candidate processedReportCandidate
		if err := json.Unmarshal(normalizeSubmission(json.RawMessage(raw), true), &candidate); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		section := candidate.Sections[0]
		if len(section.Rows) != 2 || strings.Join(section.Rows[0], "|") != "冰箱|6278976.00" || strings.Join(section.Rows[1], "|") != "空调|" {
			t.Errorf("%s: %v", name, section.Rows)
		}
		if len(candidate.References) != 2 || candidate.References[1].Row != 2 {
			t.Errorf("%s: %+v", name, candidate.References)
		}
	}
	// 单个要点按一项处理；规范的提交与非 JSON 原样返回。
	var topic topicSynthesisCandidate
	if err := json.Unmarshal(normalizeSubmission(json.RawMessage(`{"title":"核对","sections":[{"heading":"一","layout":"bullets","items":"只有一条"}],"references":["u1",3]}`), false), &topic); err != nil ||
		len(topic.Sections[0].Items) != 1 || len(topic.References) != 1 {
		t.Fatalf("%v %+v", err, topic)
	}
	for _, raw := range []string{`{"title":"核对","sections":[{"heading":"一","layout":"bullets","items":["a"]}],"references":["u1"]}`, `not json`} {
		if got := normalizeSubmission(json.RawMessage(raw), false); string(got) != raw {
			t.Errorf("changed: %s", got)
		}
	}
}

// TestTableShape 从两种真实工具入口验证单列错位与已经补齐的历史错表均会退回。
// 最后一次提交不放宽结构要求，合法的部分缺值、对象行、单列和零值不受影响。
func TestTableShape(t *testing.T) {
	for _, rows := range []string{`["甲",42,7]`, `[["甲"],[42],[7]]`, `[["甲",42,7],["乙",19]]`, `[["甲","—","—"],[42,"—","—"],[7,"—","—"]]`} {
		raw := json.RawMessage(`{"platformFinalSubmission":true,"title":"核对","sections":[{"layout":"table","heading":"明细","columns":["组别","数量","笔数"],"rows":` + rows + `}]}`)
		for _, res := range []mcpToolResult{new(ruleConfigMCPHandler).submitUnitConclusion(t.Context(), raw), new(analysisTopicMCPHandler).submitTopicConclusion(raw)} {
			if !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "二维数组") {
				t.Fatalf("错表未给出明确退回原因 %s %+v", rows, res)
			}
		}
	}
	for _, block := range []topicConclusionBlock{
		{Layout: "table", Columns: []string{"组别", "数量", "笔数"}, Rows: [][]string{{"甲", "42", "7"}, {"乙", "0", "—"}}},
		{Layout: "table", Columns: []string{"组别"}, Rows: [][]string{{"甲"}, {"乙"}}},
		{Layout: "table", Columns: []string{"组别", "数量"}, Rows: [][]string{{"甲", "0"}}},
	} {
		if reason := conclusionTableIssue([]topicConclusionBlock{block}); reason != "" {
			t.Fatal(reason)
		}
	}
	old := &topicConclusionReport{Sections: []topicConclusionBlock{{Layout: "table", Columns: []string{"组别", "金额"}, Rows: [][]string{{"甲", "—"}, {"49", "—"}}}}}
	if !strings.Contains(previewCalculationIssue(json.RawMessage(`{}`), old), "表格") {
		t.Fatal("已补齐破折号的历史错表仍可发布")
	}
}

// TestNormalizePolish 去掉末尾没有样式的条目；排在前面的空样式条目有豁免作用，予以保留。
func TestNormalizePolish(t *testing.T) {
	var got struct {
		LogicCards []struct {
			Renders []map[string]any `json:"renders"`
		} `json:"logicCards"`
	}
	raw := `{"logicCards":[{"renders":[{"target":"row"},{"badge":"重点"},{"target":"row","badge":""}]}],"styleCards":[]}`
	if err := json.Unmarshal(normalizePolish([]byte(raw)), &got); err != nil || len(got.LogicCards) != 1 || len(got.LogicCards[0].Renders) != 2 {
		t.Fatalf("%v %+v", err, got)
	}
	for _, same := range []string{`{"logicCards":[{"renders":[{"target":"row"}]}]}`, `not json`} {
		if string(normalizePolish([]byte(same))) != same {
			t.Errorf("不应改动 %s", same)
		}
	}
}

// TestDecodeEncodedArguments 只按工具声明还原列表与对象，文字参数与无效内容保持原样，数字精度不变。
func TestDecodeEncodedArguments(t *testing.T) {
	schema := body{"type": "object", "properties": body{"cards": body{"type": "array"}, "note": body{"type": "string"}}}
	for raw, want := range map[string]string{
		`{"cards":"[{\"v\":12345678901234567.89}]"}`: `{"cards":[{"v":12345678901234567.89}]}`,
		`{"note":"[1]"}`:            `{"note":"[1]"}`,
		`{"cards":"[未完"}`:           `{"cards":"[未完"}`,
		`{"cards":[1]}`:             `{"cards":[1]}`,
		`{"cards":"[1]]}"}`:         `{"cards":[1]}`,
		`{"cards":"[1],\"b\":[2]"}`: `{"cards":"[1],\"b\":[2]"}`,
		`bad`:                       `bad`,
	} {
		if got := string(decodeEncodedArguments([]byte(raw), schema)); got != want {
			t.Errorf("%s → %s，应为 %s", raw, got, want)
		}
	}
}

// TestLongConclusionIsNotCut 每个数据集一条的长结论须完整保留；超出上限时说明原因，不静默截掉。
func TestLongConclusionIsNotCut(t *testing.T) {
	inputs := []conclusionDatasetInput{{ID: "d1", Rows: []body{{"金额": "1"}}}}
	block := topicConclusionBlock{Heading: "要点", Layout: "bullets"}
	for i := range 36 {
		block.Items = append(block.Items, fmt.Sprintf("数据集 %d 已计算", i+1))
	}
	report, err := processedReportCandidate{Title: "多数据集", Sections: []topicConclusionBlock{block}}.finish(inputs)
	if err != nil || len(report.Sections[0].Items) != 36 || conclusionSizeIssue([]topicConclusionBlock{block}) != "" {
		t.Fatalf("items = %d, %v", len(report.Sections[0].Items), err)
	}
	for len(block.Items) <= unitMaxItems {
		block.Items = append(block.Items, "多出的内容")
	}
	if got := conclusionSizeIssue([]topicConclusionBlock{block}); !strings.Contains(got, "101 条") {
		t.Fatalf("size issue = %q", got)
	}
}

// TestSubmissionSectionTexts 复现主题结论五次因同一解析错误中止：sections 的每一项被编码成字符串。
// 能完整解析的还原，不能还原的指明是第几项，不丢内容。
func TestSubmissionSectionTexts(t *testing.T) {
	for _, raw := range []string{
		`{"title":"t","sections":["{\"heading\":\"甲\",\"layout\":\"bullets\",\"items\":[\"一\"]}","{\"heading\":\"乙\",\"layout\":\"bullets\",\"items\":[\"二\"]}"]}`,
		`{"title":"t","sections":["{\"heading\":\"甲\",\"layout\":\"bullets\",\"items\":[\"一\"]},{\"heading\":\"乙\",\"layout\":\"bullets\",\"items\":[\"二\"]}"]}`,
	} {
		var got struct {
			Sections []topicConclusionBlock `json:"sections"`
		}
		if err := json.Unmarshal(normalizeSubmission(json.RawMessage(raw), false), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Sections) != 2 || got.Sections[0].Heading != "甲" || got.Sections[1].Items[0] != "二" {
			t.Fatalf("没有还原：%+v", got.Sections)
		}
	}
	broken := json.RawMessage(`{"title":"t","sections":[{"heading":"甲","layout":"bullets","items":["一"]},"{\"heading\":\"乙\",\"items\":[\"二\""]}`)
	if text := submissionShapeFeedback(normalizeSubmission(broken, false)); !strings.Contains(text, "第 2 项") {
		t.Fatalf("没有指明是哪一项：%s", text)
	}
}
