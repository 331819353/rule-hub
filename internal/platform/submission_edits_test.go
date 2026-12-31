package platform

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const editDraft = `{"title":"收入概况","sections":[
	{"heading":"总体","layout":"bullets","items":["共 20 个主题","<strong>收入</strong> 100.10"]},
	{"heading":"明细","layout":"table","columns":["区域","收入"],"rows":[["华东","60"],["华南","60"]]},
	{"heading":"多余","layout":"bullets","items":["x"]}],
	"references":[{"dataset":"d1","row":1}],"tones":{"/sections/0/items/0":"info","/sections/2/items/0":"warning"}}`

// TestMergeSubmission 检查局部修改：替换、重写、追加、删除，其余内容与数字原文不变。
func TestMergeSubmission(t *testing.T) {
	merged, problem := mergeSubmission(json.RawMessage(`{"title":"新标题","platformFinalSubmission":false,"edits":[
		{"section":3,"remove":true},
		{"find":"共 20 个主题","replace":"覆盖全部主题"},
		{"find":"60","replace":"61","section":2,"all":true},
		{"section":4,"heading":"补充","layout":"bullets","items":["y"]}]}`), json.RawMessage(editDraft), false)
	if problem != "" {
		t.Fatal(problem)
	}
	var got processedReportCandidate
	if err := json.Unmarshal(merged, &got); err != nil {
		t.Fatal(err)
	}
	if got.Title != "新标题" || len(got.Sections) != 3 || got.Sections[2].Heading != "补充" || len(got.References) != 1 {
		t.Fatalf("unexpected merge: %s", merged)
	}
	if got.Sections[0].Items[0] != "覆盖全部主题" || got.Sections[0].Items[1] != "<strong>收入</strong> 100.10" {
		t.Fatalf("items = %q", got.Sections[0].Items)
	}
	if got.Sections[1].Rows[0][1] != "61" || got.Sections[1].Rows[1][1] != "61" {
		t.Fatalf("rows = %q", got.Sections[1].Rows)
	}
	if len(got.Tones) != 1 || got.Tones["/sections/0/items/0"] != "info" {
		t.Fatalf("tones after a removed section = %v", got.Tones)
	}
}

// TestMergeSubmissionProblems 检查无法定位的修改不会被猜测套用；最后一次提交时跳过它们，仍交付其余内容。
func TestMergeSubmissionProblems(t *testing.T) {
	for name, c := range map[string]struct{ edits, want string }{
		"not found": {`[{"find":"没有这句","replace":"x"}]`, "逐字照抄"},
		"ambiguous": {`[{"find":"60","replace":"61"}]`, "出现 2 次"},
		"section":   {`[{"section":9,"remove":true}]`, "共 3 个"},
		"empty":     {`[{"section":1}]`, "请写 find"},
	} {
		t.Run(name, func(t *testing.T) {
			raw := json.RawMessage(`{"edits":` + c.edits + `}`)
			if _, problem := mergeSubmission(raw, json.RawMessage(editDraft), false); !strings.Contains(problem, c.want) {
				t.Fatalf("problem = %q", problem)
			}
			merged, problem := mergeSubmission(raw, json.RawMessage(editDraft), true)
			var got processedReportCandidate
			if problem != "" || json.Unmarshal(merged, &got) != nil || len(got.Sections) != 3 {
				t.Fatalf("the last submission must survive a bad edit: %q %s", problem, merged)
			}
		})
	}
	if _, problem := mergeSubmission(json.RawMessage(`{"edits":[{"find":"a","replace":"b"}]}`), nil, false); !strings.Contains(problem, "完整") {
		t.Fatalf("edits without a draft: %q", problem)
	}
	// 新标题已随提交给出时，针对旧标题的替换视为已完成；没有给出新标题时照常替换。
	for _, raw := range []string{`{"title":"收入走势","edits":[{"find":"概况","replace":"走势"}]}`, `{"edits":[{"find":"概况","replace":"走势"}]}`} {
		merged, problem := mergeSubmission(json.RawMessage(raw), json.RawMessage(editDraft), false)
		if problem != "" || !strings.Contains(string(merged), `"title":"收入走势"`) {
			t.Fatalf("title edit: %q %s", problem, merged)
		}
	}
	full := json.RawMessage(`{"title":"t","sections":[{"layout":"bullets","items":["z"]}]}`)
	if merged, problem := mergeSubmission(full, json.RawMessage(editDraft), false); problem != "" || string(merged) != string(full) {
		t.Fatalf("a full submission must replace the draft: %s", merged)
	}
}

// TestUnitConclusionEdits 走完真实提交：数字无出处被退回后只交一处修改；合并结果仍经过同样的数字核对。
func TestUnitConclusionEdits(t *testing.T) {
	h := newRuleConfigMCPHandler(&unitAnalysisJob{title: "单元", inputs: []conclusionDatasetInput{{ID: "d1", Name: "销售", Rows: []body{{"收入": 100}}}}})
	h.numberMode = numberCheckEnforce
	submit := func(args string) mcpToolResult {
		return h.call(context.Background(), "submit_unit_conclusion", json.RawMessage(args))
	}
	feedback := func(res mcpToolResult) string {
		out, _ := res.StructuredContent.(body)
		text, _ := out["feedback"].(string)
		return text
	}
	res := submit(`{"title":"收入概况","sections":[{"heading":"总体","layout":"bullets","items":["收入 100","另有 777 元"]}],"references":[{"dataset":"d1","row":1}]}`)
	if !res.IsError || !strings.Contains(feedback(res), "777") || !strings.Contains(feedback(res), "edits") {
		t.Fatalf("expected a rejection that explains edits: %+v", res)
	}
	// 局部修改引入的新数字同样要有出处，不能借此绕过核对。
	if res = submit(`{"edits":[{"find":"777","replace":"888"}]}`); !res.IsError || !strings.Contains(feedback(res), "888") {
		t.Fatalf("an edit must pass the same number check: %+v", res)
	}
	if res = submit(`{"edits":[{"find":"另有 888 元","replace":"没有其他收入"}]}`); res.IsError {
		t.Fatalf("a corrected edit must be accepted: %+v", res)
	}
	if got := h.acceptedReport(); got == nil || got.Sections[0].Items[0] != "收入 100" || got.Sections[0].Items[1] != "没有其他收入" {
		t.Fatalf("accepted = %+v", got)
	}
}

// TestBatchesKeepOwnDrafts 检查各批撰写各自保留草稿，一批的修改不会套用到另一批。
func TestBatchesKeepOwnDrafts(t *testing.T) {
	h := scopedDatasetsHandler()
	first, second := h.batchView(unitBatchPlan{Batch: 1}), h.batchView(unitBatchPlan{Batch: 2})
	first.draft.save(json.RawMessage(editDraft))
	if second.draft.load() != nil || h.draft.load() != nil {
		t.Fatal("stages must not share drafts")
	}
}

// TestPlanChatThinkingSwitch 检查固定模型关闭思考；网关不认识开关时去掉后重发并记住，其他参数错误只请求一次。
func TestPlanChatThinkingSwitch(t *testing.T) {
	var seen []string
	reject := ""
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		seen = append(seen, string(raw))
		if reject != "" && strings.Contains(string(raw), `"`+reject+`"`) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"unknown field `+reject+`"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"ok\":true}"},"finish_reason":"stop"}]}`)
	}))
	defer gateway.Close()
	ask := func(s *Server) error {
		_, _, err := s.singlePlanChat(t.Context(), "plan", "s", "u", 100)
		return err
	}
	server := func() *Server {
		s := &Server{}
		if err := s.ConfigureRulePolisher(gateway.URL, "m", ""); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if err := ask(server()); err != nil || len(seen) != 1 || !strings.Contains(seen[0], `"thinking":{"type":"disabled"}`) {
		t.Fatalf("err=%v seen=%v", err, seen)
	}
	seen, reject = nil, "chat_template_kwargs"
	s := server()
	for range 2 {
		if err := ask(s); err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 3 || strings.Contains(seen[2], "thinking") {
		t.Fatalf("the rejection must be remembered: %v", seen)
	}
	seen, reject = nil, "temperature"
	if err := ask(server()); err == nil || len(seen) != 1 {
		t.Fatalf("other errors must surface once: err=%v requests=%d", err, len(seen))
	}
	seen, reject = nil, ""
	t.Setenv("RULEHUB_PI_MODEL_THINKING", "auto")
	if err := ask(server()); err != nil || strings.Contains(seen[0], "thinking") {
		t.Fatalf("auto must leave the gateway default: err=%v %v", err, seen)
	}
}

// TestEditsKeepEmptyLists 核对局部修改时为满足必填声明而填的空数组不会清空上次的板块与引用。
func TestEditsKeepEmptyLists(t *testing.T) {
	merged, problem := mergeSubmission(json.RawMessage(`{"title":"收入概况","sections":[],"references":[],"edits":[{"section":1,"remove":true}]}`), json.RawMessage(editDraft), false)
	if problem != "" {
		t.Fatal(problem)
	}
	var out struct {
		Sections   []map[string]any `json:"sections"`
		References []map[string]any `json:"references"`
	}
	if err := json.Unmarshal(merged, &out); err != nil || len(out.Sections) == 0 || len(out.References) != 1 {
		t.Fatalf("empty lists cleared the draft: %v %s", err, merged)
	}
}

// TestSectionContentIsLifted 核对正文误写在 content 里时还原到板块字段，以及只重写部分字段时其余字段沿用原板块。
func TestSectionContentIsLifted(t *testing.T) {
	raw := normalizeSubmission(json.RawMessage(`{"title":"t","sections":[{"layout":"paragraphs","content":{"layout":"paragraphs","items":["甲"]}},
		{"layout":"table","content":{"columns":["月份"],"rows":[["1 月"]]}},{"layout":"bullets","items":["乙"],"content":""}]}`), true)
	var out struct{ Sections []topicConclusionBlock }
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Sections) != 3 || len(out.Sections[0].Items) != 1 || len(out.Sections[1].Rows) != 1 || out.Sections[2].Items[0] != "乙" {
		t.Fatalf("content not lifted: %v %s", err, raw)
	}
	merged, problem := mergeSubmission(json.RawMessage(`{"title":"t","edits":[{"section":2,"rows":[["2 月"]]}]}`), raw, false)
	if problem != "" || json.Unmarshal(merged, &out) != nil || out.Sections[1].Rows[0][0] != "2 月" || out.Sections[1].Columns[0] != "月份" {
		t.Fatalf("partial section edit: %q %s", problem, merged)
	}
}

// TestEditsCarryDesignBasis 复现「板块与设计思路不符」退回后无法改正：退回说明要求在 designBasis 补摘录，而 edits 的声明没有这个字段，
// 模型只能反复交「请写 find 与 replace」的无效修改，直到次数用完后带着问题交付。这里走真实提交，只补一处依据即通过。
func TestEditsCarryDesignBasis(t *testing.T) {
	items, _ := submissionEditsSchema()["items"].(body)
	if fields, _ := items["properties"].(body); fields["designBasis"] == nil {
		t.Fatal("edits must declare designBasis")
	}
	if !strings.Contains(editGuide, "designBasis") {
		t.Fatal("the guide must mention designBasis")
	}
	h := newRuleConfigMCPHandler(&unitAnalysisJob{title: "单元", design: "先用一段话说明总体收入，再用表格列出区域明细。",
		inputs: []conclusionDatasetInput{{ID: "d1", Name: "销售", Rows: []body{{"收入": 100}}}}})
	submit := func(args string) mcpToolResult {
		return h.call(context.Background(), "submit_unit_conclusion", json.RawMessage(args))
	}
	res := submit(`{"title":"收入概况","sections":[{"heading":"总体","designBasis":"总体情况","layout":"paragraphs","items":["收入 100"]}],"references":[{"dataset":"d1","row":1}]}`)
	out, _ := res.StructuredContent.(body)
	if text, _ := out["feedback"].(string); !res.IsError || !strings.Contains(text, "「总体情况」在设计思路中找不到") {
		t.Fatalf("expected the wrong excerpt to be named: %+v", res)
	}
	if res = submit(`{"title":"收入概况","sections":[],"references":[],"edits":[{"section":1,"designBasis":"用一段话说明总体收入"}]}`); res.IsError {
		t.Fatalf("a corrected basis must be accepted: %+v", res)
	}
	if got := h.acceptedReport(); got == nil || got.Sections[0].Items[0] != "收入 100" {
		t.Fatalf("accepted = %+v", got)
	}
}

// TestEditsFindDesignBasisLast 确认依据与标题同文时仍以展示文字为准，不因此判为多处；展示文字没有该片段时才改依据。
func TestEditsFindDesignBasisLast(t *testing.T) {
	draft := json.RawMessage(`{"title":"t","sections":[{"heading":"总体收入","designBasis":"总体收入说明","layout":"bullets","items":["x"]}]}`)
	for edit, want := range map[string]string{
		`{"find":"总体收入","replace":"收入总览"}`: "收入总览|总体收入说明",
		`{"find":"收入说明","replace":"情况说明"}`: "总体收入|总体情况说明",
	} {
		merged, problem := mergeSubmission(json.RawMessage(`{"edits":[`+edit+`]}`), draft, false)
		var out struct{ Sections []topicConclusionBlock }
		if problem != "" || json.Unmarshal(merged, &out) != nil || out.Sections[0].Heading+"|"+out.Sections[0].DesignBasis != want {
			t.Errorf("%s: %q %s", edit, problem, merged)
		}
	}
}

// TestEditsKeepOneSection 核对修改不会把板块删光：逐个删除全部板块时说明原因并保留上次内容，最后一次提交除外。
func TestEditsKeepOneSection(t *testing.T) {
	draft := json.RawMessage(`{"title":"t","sections":[{"heading":"甲","layout":"bullets","items":["一"]}]}`)
	edits := json.RawMessage(`{"title":"t","sections":[],"edits":[{"section":1,"remove":true}]}`)
	if _, problem := mergeSubmission(edits, draft, false); !strings.Contains(problem, "删去全部板块") || !strings.Contains(problem, "designBasis") {
		t.Fatalf("没有说明板块被删光：%s", problem)
	}
}

// TestAcceptedCopyOmitsEvidence 复现体积超限：引用的数据行很宽时，平台附上的证据明细使返回内容超过智能体的上限，
// 已通过核对的结论被退回，而模型写的内容只有几千字。返回给智能体的副本不带明细，平台保存的结论照常保留。
func TestAcceptedCopyOmitsEvidence(t *testing.T) {
	h := conversionHandler("10219600", "元")
	text, ok := submitItems(t, h, "华东收入 1,021.96 万元。")
	if !ok || strings.Contains(text, `"evidence"`) {
		t.Fatalf("ok=%v，返回仍带证据明细：%s", ok, text)
	}
	if len(h.acceptedReport().Evidence) == 0 {
		t.Fatal("平台保存的结论应保留证据明细")
	}
}
