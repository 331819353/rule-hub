package platform

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestRuleReviewScope 验证同表不同引用、专属与排除规则，模拟一条规则拆成多卡后漏掉一个数据集。
func TestRuleReviewScope(t *testing.T) {
	cfg := engine.Config{Datasets: []engine.Dataset{{DatasetID: "rev", Name: "收入", TableID: "budget"}, {DatasetID: "profit", Name: "利润", TableID: "budget"}, {DatasetID: "trend", Name: "历史", TableID: "series"}},
		AgentLogicRules: []engine.AgentRule{{RuleID: "both", Enabled: true, Name: "达成率", Instruction: "按本月目标判断", RuleDatasetScope: engine.RuleDatasetScope{ExcludedDatasetIDs: []string{"trend"}}},
			{RuleID: "only", Enabled: true, Instruction: "检查历史月份", RuleDatasetScope: engine.RuleDatasetScope{DatasetID: "trend"}},
			{RuleID: "disabled", Instruction: "停用"}},
		AgentStyleRules: []engine.AgentRule{{RuleID: "style", Enabled: true, Instruction: "低于目标标红", RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"profit", "trend"}, ExcludedDatasetIDs: []string{"trend"}}}}}
	rows, source, err := reviewCoverage(cfg)
	if err != nil || source != "draft" || len(rows) != 3 || !slices.Equal(rows[0].Applied, []string{"rev", "profit"}) ||
		!slices.Equal(rows[1].Applied, []string{"trend"}) || !slices.Equal(rows[2].Applied, []string{"profit"}) ||
		!slices.Equal(rows[2].Excluded, []string{"trend"}) || !slices.Equal(rows[2].NotSelected, []string{"rev"}) {
		t.Fatalf("%+v %v", rows, err)
	}
	opt := draftRuleOptimization(ruleDrafts{cfg.AgentLogicRules, cfg.AgentStyleRules})
	opt.LogicCards[0].RuleDatasetScope = engine.RuleDatasetScope{DatasetIDs: []string{"rev"}}
	cfg.RuleOptimization = &opt
	if _, _, err := reviewCoverage(cfg); err == nil || asProblem(err).Code != "RULE_SCOPE_INCOMPLETE" || !strings.Contains(err.Error(), "利润") {
		t.Fatalf("missing pair: %v", err)
	}
	second := opt.LogicCards[0]
	second.DatasetIDs = []string{"profit"}
	opt.LogicCards = append(opt.LogicCards, second)
	if rows, source, err = reviewCoverage(cfg); err != nil || source != "optimized" || len(rows[0].Steps) != 2 {
		t.Fatalf("valid split rejected: %+v %v", rows, err)
	}
	cfg.RuleOptimization = nil
	cfg.AgentLogicRules[0].ExcludedDatasetIDs = cfg.RuleDatasetIDs()
	if _, _, err = reviewCoverage(cfg); err == nil {
		t.Fatal("all excluded became unrestricted")
	}
}

// TestRuleReviewConfirmation 确认同一版本能稳定重建，字典、参数、用户或修订变化都要求重新核对。
func TestRuleReviewConfirmation(t *testing.T) {
	// 分析单元直接携带规则，审阅对象就是单元本身。
	raw := json.RawMessage(`{"name":"月度分析","datasets":[{"datasetId":"ds","tableId":"sales","name":"销售"}],"unifiedParameterBindings":[{"parameterId":"period"}],
		"agentLogicRules":[{"ruleId":"total","enabled":true,"instruction":"金额合计"}]}`)
	o := &object{Code: "summary", DraftRevision: 1, Config: raw, Versions: map[int]*version{}}
	rq := &request{account: session{user: "reviewer"}, tenant: &tenantState{ID: "org", Resources: map[string]map[string]*object{
		"scenes": {"summary": o}}, ParameterAssets: map[string]parameterAsset{"period": {ID: "period", Type: "date"}}}}
	s := &Server{tables: map[string]engine.Table{"sales": {ID: "sales", Name: "销售", MetadataRevision: 1}}}
	build := func() *ruleReview {
		t.Helper()
		review, err := s.prepareRuleReview(rq, o, raw, o.DraftRevision)
		if err != nil {
			t.Fatal(err)
		}
		return review
	}
	before := build()
	if confirmRuleReview(before, "") == nil || confirmRuleReview(build(), before.Digest) != nil {
		t.Fatal("missing or unstable confirmation")
	}
	for _, change := range []func(){
		func() { o.DraftRevision++ },
		func() { rq.account.user = "another" },
		func() { rq.tenant.ParameterAssets["period"] = parameterAsset{ID: "period", Type: "string"} },
		func() { s.tables["sales"] = engine.Table{ID: "sales", Name: "销售", MetadataRevision: 2} },
		func() {
			raw = json.RawMessage(`{"name":"月度分析","analysisMarkdown":"口径已变","datasets":[{"datasetId":"ds","tableId":"sales","name":"销售"}],
				"unifiedParameterBindings":[{"parameterId":"period"}],"agentLogicRules":[{"ruleId":"total","enabled":true,"instruction":"金额合计"}]}`)
		},
	} {
		before = build()
		change()
		if confirmRuleReview(build(), before.Digest) == nil {
			t.Fatal("reused stale review")
		}
	}
}

// TestRuleReviewLegacyAndDiff 验证旧版单表范围及版本差异的顺序。
func TestRuleReviewLegacyAndDiff(t *testing.T) {
	cfg := engine.Config{DataScope: engine.Scope{TableID: "store"}, AgentLogicRules: []engine.AgentRule{{RuleID: "v", Enabled: true, Name: "门店", Instruction: "门店销售额合计"}}}
	rows, _, err := reviewCoverage(cfg)
	if err != nil || len(rows) != 1 || !slices.Equal(rows[0].Applied, []string{engine.LegacyDatasetID}) {
		t.Fatal(rows, err)
	}
	if len(reviewChanges(rows, rows)) != 0 || len(reviewChanges(rows, nil)) != 1 {
		t.Fatal("unexpected changes")
	}
	cfg.AgentLogicRules[0].Instruction = "按月合计"
	updated, _, _ := reviewCoverage(cfg)
	if len(reviewChanges(rows, updated)) != 1 {
		t.Fatal("instruction change missed")
	}
}

// TestRuleReviewNames 确认核对信息的名称取自规则内容：草稿残留的旧名称不展示，也不算作改动；类别随执行步骤给出。
func TestRuleReviewNames(t *testing.T) {
	cfg := engine.Config{DataScope: engine.Scope{TableID: "store"}, AgentLogicRules: []engine.AgentRule{{RuleID: "v", Enabled: true, Name: "只保留批次数量小于10", Instruction: "只保留  生成代次小于 10"}}}
	rows, _, err := reviewCoverage(cfg)
	if err != nil || rows[0].Name != "只保留 生成代次小于 10" {
		t.Fatal(rows, err)
	}
	stored := slices.Clone(rows)
	stored[0].Name = "只保留批次数量小于10"
	if changes := reviewChanges(stored, rows); len(changes) != 0 {
		t.Fatal(changes)
	}
	opt := draftRuleOptimization(ruleDrafts{Logic: cfg.AgentLogicRules})
	opt.LogicCards[0].Category = engine.CardFilter
	if rows, issues := cfg.CompileRuleCoverage(opt); len(issues) != 0 || rows[0].Steps[0].Category != engine.CardFilter {
		t.Fatal(rows, issues)
	}
}
