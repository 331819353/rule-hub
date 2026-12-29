package platform

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"rulehub/internal/apiconnection"
	"rulehub/internal/engine"
)

// TestWordingFeedback 退回撰写者的说明只谈表述；没有通过的加工核验单独列为未完全验证的原因。
func TestWordingFeedback(t *testing.T) {
	wording := verificationIssue{Code: ruleWordingCode, Message: "没有写明"}
	processing := verificationIssue{Code: "ASSERTION_FAILED", Message: "合计不符"}
	for _, tc := range []struct {
		failures []verificationIssue
		want     string
		reasons  []string
	}{
		{[]verificationIssue{wording, {Code: renderStyleCode}}, "结论表述与规则不符", []string{"2 处表述没有按规则写明"}},
		{[]verificationIssue{processing}, "合计不符", []string{"加工核验未通过（1 项失败）"}},
		{[]verificationIssue{processing, wording}, "没有写明", []string{"加工核验未通过（1 项失败）", "1 处表述没有按规则写明"}},
	} {
		report := verificationReport{Status: verificationFailed, Failures: tc.failures}
		if got := report.gateFeedback(); !strings.HasPrefix(got, tc.want) && !strings.Contains(got, tc.want) {
			t.Errorf("feedback = %s, want %s", got, tc.want)
		}
		if got := unverifiedReasons(&topicConclusionReport{Verification: &report}); !slices.Equal(got, tc.reasons) {
			t.Errorf("reasons = %v, want %v", got, tc.reasons)
		}
	}
}

// TestChainSettled 步骤相同的链路，只有在这次编排通过、而现有版本未通过核验时才需要新版本。
func TestChainSettled(t *testing.T) {
	steps := &previewChain{Format: previewChainFormat, Inputs: map[string]string{"d1": "a"}, Calls: []previewCall{{ID: "p1", Args: json.RawMessage(`{}`)}}}
	raw, _ := json.Marshal(executionPackage{Chain: steps})
	other := &previewChain{Format: previewChainFormat, Inputs: map[string]string{"d1": "b"}}
	bad := []string{"独立重算与结论数字不一致"}
	limited := []string{"1 个加工结果集使用了 SQL 步骤，" + lineageNotice, lengthNotice}
	for name, tc := range map[string]struct {
		stored []string
		steps  *previewChain
		now    []string
		want   bool
	}{
		"same":              {nil, steps, nil, true},
		"now passes":        {bad, steps, nil, false},
		"still fails":       {bad, steps, bad, true},
		"only limited":      {limited, steps, nil, true},
		"passes, limited":   {bad, steps, limited, false},
		"worse, same steps": {nil, steps, bad, true},
		"steps changed":     {nil, other, nil, false},
	} {
		chain := &operatorChain{Version: 1, Package: raw, Checked: true, Unverified: tc.stored}
		if got, err := (&Server{}).chainSettled(&request{}, "u", chain, tc.steps, tc.now); err != nil || got != tc.want {
			t.Errorf("%s: settled=%t err=%v", name, got, err)
		}
	}
}

// TestBoundInputs 必填、默认值、固定值任一存在即视为有取值；都没有时列出对应的参数。
func TestBoundInputs(t *testing.T) {
	assets := map[string]parameterAsset{"1": {Code: "org"}, "2": {Code: "year", Default: json.RawMessage(`"2026"`)}, "3": {Code: "date", Default: json.RawMessage(`""`)}}
	ds := engine.Dataset{DatasetID: "d", APIInputParams: []engine.DatasetAPIInputParam{{Input: "/org", ParameterIDs: []string{"1"}}, {Input: "/year", ParameterIDs: []string{"2"}}, {Input: "/date", ParameterIDs: []string{"3"}}},
		APIInputFilters: []engine.DatasetAPIInputFilter{{Input: "/area", Values: []engine.DatasetAPIInputValue{{Fixed: "east"}, {ParameterID: "1"}}}}}
	unfilled := func(search []topicSearchParameter) []string {
		var out []string
		for _, b := range boundInputs(engine.Config{}, ds, "s", search, assets) {
			if !b.filled {
				out = append(out, b.path+"="+strings.Join(b.names, ","))
			}
		}
		return out
	}
	if got := unfilled(nil); !slices.Equal(got, []string{"/org=org", "/date=date"}) {
		t.Errorf("unfilled = %v", got)
	}
	if got := unfilled([]topicSearchParameter{{ParameterID: "1", Name: "org", Required: true}}); !slices.Equal(got, []string{"/date=date"}) {
		t.Errorf("required parameter: %v", got)
	}
}

// TestMissingInputProblem 上游拒绝且绑定的入参确实为空时返回本地 422；其余错误保持原样。
func TestMissingInputProblem(t *testing.T) {
	rq := &request{tenant: &tenantState{ParameterAssets: map[string]parameterAsset{"1": {Code: "org"}}}}
	cfg := engine.Config{Datasets: []engine.Dataset{{DatasetID: "d", APIInputParams: []engine.DatasetAPIInputParam{{Input: "/rowParamOrg", ParameterIDs: []string{"1"}}}}}}
	rejected := &apiconnection.ResponseError{Message: "行维度为空"}
	var p *problem
	if err := rq.missingInputProblem(rejected, cfg, "d", nil, "rowParamOrg="); !errors.As(err, &p) || p.Status != 422 || !strings.Contains(p.Message, "org") {
		t.Errorf("blank input: %v", err)
	}
	if err := rq.missingInputProblem(rejected, cfg, "d", nil, "rowParamOrg=1000"); err != error(rejected) {
		t.Errorf("fixed value present: %v", err)
	}
	if err := rq.missingInputProblem(rejected, cfg, "d", map[string]any{"/rowParamOrg": "A"}, "rowParamOrg="); err != error(rejected) {
		t.Errorf("value sent: %v", err)
	}
	other := errors.New("timeout")
	if err := rq.missingInputProblem(other, cfg, "d", nil, "rowParamOrg="); err != other {
		t.Errorf("other error: %v", err)
	}
}

// TestCanViewPreview 他人的预览没有逐表授权记录时不展示；自己的沿用原有核对。
func TestCanViewPreview(t *testing.T) {
	rq := &request{r: httptest.NewRequest("GET", "/", nil), tenant: &tenantState{}, account: session{user: "a"}}
	s := &Server{}
	if !s.canViewPreview(rq, "a", "", nil) || s.canViewPreview(rq, "b", "", nil) || s.canViewPreview(rq, "b", "", map[string]string{"t": "x"}) {
		t.Error("preview visibility is wrong")
	}
}

// TestReleaseProductReuse 核对成品的新鲜度、沿用与兜底条件。
func TestReleaseProductReuse(t *testing.T) {
	now := time.Now()
	p := &releaseProduct{digest: "x", verifiedAt: now.Add(-30 * time.Minute), payload: conclusionPayload{Title: "t"}}
	if !p.fresh(now) || p.fresh(now.Add(time.Hour)) || (*releaseProduct)(nil).fresh(now) {
		t.Error("freshness is wrong")
	}
	if !p.reusable("x", false) || p.reusable("y", false) || (&releaseProduct{digest: "x", degraded: "d"}).reusable("x", false) {
		t.Error("reuse is wrong")
	}
	down := issue(503, "SOURCE_UNAVAILABLE", "x", "")
	if got, ok := p.fallback(t.Context(), down, now); !ok || len(got.Sections) != 1 || len(p.payload.Sections) != 0 {
		t.Errorf("fallback = %+v %t", got, ok)
	}
	if _, ok := p.fallback(t.Context(), down, now.Add(48*time.Hour)); ok {
		t.Error("an old product must not be used")
	}
	if _, ok := p.fallback(t.Context(), denied(), now); ok {
		t.Error("a denied call must not fall back")
	}
}

// TestRegenerateRewrites 调用方主动重新生成时，数据没有变化也不沿用成品；后台核对仍然沿用。
func TestRegenerateRewrites(t *testing.T) {
	p := &releaseProduct{digest: "x"}
	if p.reusable("x", true) {
		t.Fatal("主动重新生成不应沿用成品")
	}
	if !p.reusable("x", false) {
		t.Fatal("后台核对在数据没有变化时应沿用成品")
	}
	if (*releaseProduct)(nil).reusable("x", false) {
		t.Fatal("没有成品时不能沿用")
	}
}
