package platform

import (
	"encoding/json"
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
