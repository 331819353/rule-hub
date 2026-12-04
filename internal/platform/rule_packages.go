package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"math/big"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"
	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

const budgetPackageContract = "oracle-budget-v1"

type publishedRulePackage struct {
	Contract string                `json:"contract"`
	Scripts  []publishedRuleScript `json:"scripts"`
}

type packageSource struct {
	DatasetID string `json:"datasetId"`
	Source    string `json:"source"`
}

type publishedRuleScript struct {
	packageSource
	SHA256     string                `json:"sha256"`
	Grain      string                `json:"grain"`
	RuleIDs    []string              `json:"ruleIds"`
	FieldIDs   []string              `json:"fieldIds"`
	Views      []string              `json:"views"`
	GapColors  bool                  `json:"gapColors"`
	Plan       *datasetExecutionPlan `json:"plan,omitempty"`
	PlanSHA256 string                `json:"planSha256,omitempty"`
}

func (p *publishedRulePackage) script(datasetID string) *publishedRuleScript {
	if p != nil && (p.Contract == budgetPackageContract || p.Contract == plannedPackageContract) {
		for i := range p.Scripts {
			if p.Scripts[i].DatasetID == datasetID {
				return &p.Scripts[i]
			}
		}
	}
	return nil
}

func scriptDigest(source string) string {
	hash := sha256.Sum256([]byte(source))
	return hex.EncodeToString(hash[:])
}

func packageFieldIDs(profile *budgetProfile, columns []engine.Column) []string {
	aliases := []string{profile.period, profile.channel, profile.actual, profile.budget, profile.through}
	var ids []string
	for _, column := range columns {
		if column.Field != "" && slices.Contains(aliases, column.Field) {
			ids = append(ids, column.FieldID)
		}
	}
	slices.Sort(ids)
	return ids
}

func checkPackageFields(rq *request, binding registeredTable, columns []engine.Column, script *publishedRuleScript) error {
	if script.Plan != nil {
		if script.PlanSHA256 != jsonFingerprint(script.Plan) || !slices.Equal(script.Plan.fieldIDs(), script.FieldIDs) || !script.Plan.checkFields(columns) {
			return issue(409, "RULE_PACKAGE_SCHEMA_CHANGED", "数据集字段与已发布执行计划不兼容", "")
		}
		if script.Plan.isAnalysis() {
			if script.Source == "" || script.SHA256 != scriptDigest(script.Source) {
				return issue(409, "RULE_PACKAGE_SCHEMA_CHANGED", "发布的分析脚本校验失败", "")
			}
			return nil
		}
		if script.Plan.isTablePlan() {
			return nil
		}
	}
	profile := effectBudgetProfile(rq, binding, columns)
	if profile == nil || !slices.Equal(packageFieldIDs(profile, columns), script.FieldIDs) ||
		profile.columns.Monthly != (script.Grain == "month") {
		return issue(409, "RULE_PACKAGE_SCHEMA_CHANGED", "当前数据集与已发布脚本的输入契约不兼容", "")
	}
	return nil
}

func scopedPackageRuleIDs(cfg, selected engine.Config, datasetID string) []string {
	ids := []string{}
	for _, group := range [][]engine.AgentRule{cfg.AgentLogicRules, cfg.AgentStyleRules} {
		for _, rule := range group {
			if rule.Enabled && rule.AppliesToDataset(rulePreviewScope(cfg, datasetID)) {
				ids = append(ids, rule.RuleID)
			}
		}
	}
	for _, group := range [][]engine.Rule{selected.LogicRules, selected.StyleRules} {
		for _, rule := range group {
			if rule.Enabled {
				ids = append(ids, rule.RuleID)
			}
		}
	}
	slices.Sort(ids)
	return ids
}

type packageReleaseInput struct {
	sample effectSample
	spec   publishedRuleScript
	input  *budgetScriptDataset
	rule   body
	scope  string
	card   *ruleEffectCard
}

type plannedRuleDataset struct {
	spec   publishedRuleScript
	table  engine.Table
	access grant
}

type rulePreflight struct {
	config   engine.Config
	design   string
	datasets []plannedRuleDataset
	// gaps collects capabilities the executor could not evaluate. They are
	// persisted on release so maintainers can fill them later.
	gaps []capabilityGap
}

func (p rulePreflight) view() body {
	plans := make([]*datasetExecutionPlan, 0, len(p.datasets))
	for _, dataset := range p.datasets {
		plans = append(plans, dataset.spec.Plan)
	}
	out := body{"datasets": plans}
	if gaps := capabilityGapView2(p.gaps); len(gaps) > 0 {
		out["capabilityGaps"] = gaps
	}
	return out
}

// capabilityGapView2 renders compile-time gaps for API responses.
func capabilityGapView2(gaps []capabilityGap) []body {
	items := make([]body, 0, len(gaps))
	for _, gap := range gaps {
		item := body{"kind": gap.Kind, "message": gap.Message}
		if gap.RuleID != "" {
			item["ruleId"] = gap.RuleID
		}
		if gap.Field != "" {
			item["field"] = gap.Field
		}
		if gap.Instruction != "" {
			item["instruction"] = gap.Instruction
		}
		if gap.DatasetID != "" {
			item["datasetId"] = gap.DatasetID
		}
		items = append(items, item)
	}
	return items
}

// The rule author must be able to both read and compute with each input.
// A nil grant is unrestricted, while an explicit empty list grants no fields.
func ruleInputFields(access grant) []string {
	if access.Usable == nil {
		return access.Readable
	}
	if access.Readable == nil {
		return access.Usable
	}
	fields := make([]string, 0, len(access.Readable))
	for _, id := range access.Readable {
		if slices.Contains(access.Usable, id) {
			fields = append(fields, id)
		}
	}
	return fields
}

// Compile the authoritative projection used by publication without querying a
// data source. Return a plan only after checking every input against both grants.
func (s *Server) preflightRuleDatasets(rq *request, raw json.RawMessage) (rulePreflight, error) {
	cfg, err := engine.DecodeConfig(raw)
	if err != nil {
		return rulePreflight{}, err
	}
	checked := rulePreflight{config: cfg, design: rulePreviewAnalysis(cfg, raw)}
	grants := rq.userDataGrants()
	rules := publishedEffectRules(cfg)
	for index, dataset := range sceneDatasets(cfg) {
		selected, _ := cfg.ForDataset(dataset.DatasetID)
		binding, found := s.resolveTable(rq.tenant, selected.DataScope.TableID)
		access, granted := grants[binding.Table.ID]
		if !found || !granted || binding.Disabled {
			return rulePreflight{}, denied()
		}
		projection, err := engine.ProjectColumns(selected, binding.Table, engine.Options{})
		if err != nil {
			return rulePreflight{}, err
		}
		visible, err := engine.ProjectColumns(selected, binding.Table, engine.Options{ReadableFieldIDs: ruleInputFields(access)})
		if err != nil {
			return rulePreflight{}, err
		}
		profile := effectBudgetProfile(rq, binding, projection)
		plan, err := compileDatasetPlan(cfg, dataset.DatasetID, projection, binding.Table, profile)
		if err != nil && len(visible) != len(projection) {
			// Only expose a diagnostic the editor could reproduce with visible
			// fields. A hidden field can otherwise change a lookup into an ambiguity.
			_, visibleErr := compileDatasetPlan(cfg, dataset.DatasetID, visible, binding.Table, effectBudgetProfile(rq, binding, visible))
			if visibleErr == nil || visibleErr.Error() != err.Error() || asProblem(visibleErr).Field != asProblem(err).Field {
				return rulePreflight{}, denied()
			}
		}
		if err != nil {
			return rulePreflight{}, planDatasetError(err, dataset, binding.Table, index)
		}
		if plan == nil {
			continue
		}
		if plan.needsAnalysis() {
			plan = analysisPlan(dataset.DatasetID, plan.Native, visible, binding.Table)
			if len(plan.Fields) == 0 {
				return rulePreflight{}, denied()
			}
		}
		spec := publishedRuleScript{packageSource: packageSource{DatasetID: dataset.DatasetID},
			FieldIDs: plan.fieldIDs(), RuleIDs: scopedPackageRuleIDs(cfg, selected, dataset.DatasetID),
			Plan: plan, PlanSHA256: jsonFingerprint(plan)}
		if !packageFieldsUsable(access.Usable, spec.physicalInputs()) || !packageFieldsUsable(access.Readable, spec.physicalInputs()) || !plan.checkFields(visible) {
			return rulePreflight{}, denied()
		}
		if rules.HasConflictForDataset(rulePreviewScope(cfg, dataset.DatasetID), cfg.AgentLogicRules, cfg.AgentStyleRules) {
			err := badConfig("/config/ruleOptimization", "请先处理适用规则中的冲突")
			return rulePreflight{}, planDatasetError(err, dataset, binding.Table, index)
		}
		for _, gap := range plan.Gaps {
			if gap.DatasetID == "" {
				gap.DatasetID = dataset.DatasetID
			}
			checked.gaps = append(checked.gaps, gap)
		}
		checked.datasets = append(checked.datasets, plannedRuleDataset{spec: spec, table: binding.Table, access: access})
	}
	return checked, checked.validateCombinedGroups()
}

func planDatasetError(err error, dataset engine.Dataset, table engine.Table, index int) error {
	p := asProblem(err)
	if p.Status != 422 {
		return err
	}
	diagnostic := *p
	diagnostic.Details = maps.Clone(p.Details)
	if diagnostic.Details == nil {
		diagnostic.Details = body{}
	}
	if diagnostic.Code == "INVALID_CONFIGURATION" && diagnostic.Details["responsibility"] == nil {
		diagnostic.Details["responsibility"] = "business"
	}
	diagnostic.Details["datasetId"] = dataset.DatasetID
	diagnostic.Details["datasetName"] = effectDatasetName(dataset, table.Name, index)
	return &diagnostic
}

func (s *Server) collectPackageReleaseInputs(rq *request, checked rulePreflight) ([]packageReleaseInput, error) {
	var inputs []packageReleaseInput
	for _, dataset := range checked.datasets {
		spec := dataset.spec
		plan := spec.Plan
		if plan.isTablePlan() {
			spec.Grain, spec.SHA256 = "row", spec.PlanSHA256
			if plan.Group != nil {
				spec.Grain = "group"
			}
			inputs = append(inputs, packageReleaseInput{spec: spec, sample: effectSample{table: dataset.table, access: dataset.access}})
			continue
		}
		sample, err := s.collectEffectSample(rq, checked.config, spec.DatasetID, rulePreviewSampleSize)
		if err != nil {
			return nil, err
		}
		if plan.isAnalysis() {
			spec.Grain = "dataset"
			rule := analysisSpecification(checked.config, checked.design, sample, plan)
			inputs = append(inputs, packageReleaseInput{sample: sample, spec: spec, rule: rule, scope: rq.tenant.ID + "/" + sample.scope})
			continue
		}
		if sample.budget == nil || !slices.Equal(spec.FieldIDs, packageFieldIDs(sample.budget, sample.Columns)) {
			return nil, denied()
		}
		sample.Rows, err = plan.filterBudgetRows(sample.Rows)
		if err != nil {
			return nil, err
		}
		scope := rulePreviewScope(checked.config, spec.DatasetID)
		input, err := s.prepareBudgetScript(rq, sample, scope, "", nil)
		if err != nil {
			return nil, err
		}
		if input == nil {
			input, _, err = budgetScriptInput(sample, scope)
			if err != nil {
				return nil, err
			}
		}
		spec.Grain = input.Grain
		// Row filtering is already part of the checked plan. The budget script
		// receives only eligible rows and the fixed aggregation contract.
		inputs = append(inputs, packageReleaseInput{sample: sample, spec: spec, input: input, rule: body{"presentation": plan.Budget}})
	}
	return inputs, nil
}

func (s *Server) generatePublishedPackage(ctx context.Context, inputs []packageReleaseInput) (*publishedRulePackage, error) {
	pkg := &publishedRulePackage{Contract: plannedPackageContract}
	var budgets []packageReleaseInput
	// Author independent datasets concurrently while keeping their published
	// order and the verified preview associated with the exact final source.
	group, authorCtx := errgroup.WithContext(ctx)
	group.SetLimit(3)
	for i := range inputs {
		item := &inputs[i]
		if item.spec.Plan.isAnalysis() {
			group.Go(func() error {
				spec, result, err := s.prepareAnalysis(authorCtx, item.spec, item.rule, item.scope, analysisRows(item.spec.Plan.Fields, item.sample.Rows))
				if err != nil {
					return err
				}
				preview := item.sample
				preview.presentAnalysis(result)
				item.spec = spec
				item.card = &ruleEffectCard{Preview: preview.plannedPreview, SourceRowCount: preview.analysisCount, SampleCount: len(preview.Rows),
					Truncated: preview.Truncated, ScanLimited: preview.ScanLimited, ScriptSHA256: spec.SHA256}
				return nil
			})
		}
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	for _, item := range inputs {
		if item.input == nil {
			pkg.Scripts = append(pkg.Scripts, item.spec)
		} else {
			budgets = append(budgets, item)
		}
	}
	if len(budgets) > 0 {
		checked, err := s.generateBudgetPackage(ctx, budgets)
		if err != nil {
			return nil, err
		}
		pkg.Scripts = append(pkg.Scripts, checked.Scripts...)
	}
	if !slices.ContainsFunc(pkg.Scripts, func(script publishedRuleScript) bool {
		return script.Plan != nil && (script.Plan.Contract != budgetPackageContract || len(script.Plan.Steps) > 0)
	}) {
		pkg.Contract = budgetPackageContract
	}
	return pkg, nil
}

func (s *Server) generateBudgetPackage(ctx context.Context, inputs []packageReleaseInput) (*publishedRulePackage, error) {
	if s.piAgent == nil {
		return nil, issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用规则脚本生成服务", "")
	}
	specs := make([]body, 0, len(inputs))
	for _, item := range inputs {
		// The model receives the rule contract. Validation rows are supplied
		// only to the sandbox after the script has been generated.
		specs = append(specs, body{"id": item.input.ID, "grain": item.input.Grain, "rule": item.rule})
	}
	var err error
	correction := ""
	for range 3 {
		var generated struct {
			Scripts []packageSource `json:"scripts"`
		}
		if err := s.piAgent.run(ctx, "generate-package", body{"datasets": specs, "correction": correction}, &generated); err != nil {
			return nil, err
		}
		var pkg *publishedRulePackage
		pkg, correction, err = s.validateGeneratedPackage(ctx, inputs, generated.Scripts)
		if err == nil {
			return pkg, nil
		}
		var p *problem
		if !errors.As(err, &p) || (p.Code != "CALCULATION_MISMATCH" && p.Code != "INVALID_PI_OUTPUT" && p.Code != "PI_RUN_FAILED") {
			return nil, err
		}
	}
	return nil, err
}

func (s *Server) validateGeneratedPackage(ctx context.Context, inputs []packageReleaseInput, generated []packageSource) (*publishedRulePackage, string, error) {
	if len(generated) != len(inputs) {
		return nil, "脚本数量与数据集数量不一致，请为每个数据集提供一份脚本。", invalidPiOutput()
	}
	pkg := &publishedRulePackage{Contract: budgetPackageContract}
	for _, item := range inputs {
		index := slices.IndexFunc(generated, func(src packageSource) bool { return src.DatasetID == item.input.ID })
		if index < 0 {
			return nil, "存在缺少脚本的数据集，请检查每个数据集标识。", invalidPiOutput()
		}
		script := item.spec
		script.Source = generated[index].Source
		if len(script.Source) > 12*1024 || strings.TrimSpace(script.Source) == "" {
			return nil, "脚本为空或过长，请提交长度不超过 12 KB 的函数表达式。", invalidPiOutput()
		}
		script.SHA256 = scriptDigest(script.Source)
		output, err := s.executePackageScript(ctx, script, item.input.ID, item.input.Rows, item.input.expected)
		if err != nil {
			return nil, "数据集 " + item.input.ID + " 的脚本未通过复算。检查字段类型、三个分组层级、条数、截止日期和 BigInt 舍入。缺省期间、渠道和截止日期须为显式空字符串。", err
		}
		if script.Plan != nil && script.Plan.Budget != nil {
			presentation := script.Plan.Budget
			if output.GapColors != presentation.GapColors || (len(presentation.Views) > 0 && !slices.Equal(output.Views, presentation.Views)) {
				return nil, "数据集 " + item.input.ID + " 的展示与规则不符，请按 rule.presentation 精确返回 gapColors 和指定的 views 顺序。", invalidPiOutput()
			}
		}
		script.Views, script.GapColors = output.Views, output.GapColors
		for _, rows := range packageValidationRows(script.Grain) {
			if _, err := s.executePackageScript(ctx, script, "validation", rows, referenceBudgetFixture(rows)); err != nil {
				return nil, "数据集 " + item.input.ID + " 的脚本未通过独立样例。检查空输入、重复分组、负数、零预算、超大整数及半分舍入，同时检查截止日期缺值是否为显式空字符串。", err
			}
		}
		pkg.Scripts = append(pkg.Scripts, script)
	}
	return pkg, "", nil
}

func (s *Server) executePackageScript(ctx context.Context, script publishedRuleScript, id string, rows []budgetScriptRow,
	expected []dbconnection.BudgetAggregate) (budgetScriptDisplay, error) {
	if s.piAgent == nil {
		return budgetScriptDisplay{}, issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用规则脚本运行服务", "")
	}
	if rows == nil {
		rows = []budgetScriptRow{}
	}
	var result budgetScriptResult
	input := body{"source": script.Source, "dataset": body{"id": id, "grain": script.Grain, "rows": rows}}
	if err := s.piAgent.run(ctx, "execute-package", input, &result); err != nil {
		return budgetScriptDisplay{}, err
	}
	if result.ScriptSHA256 != script.SHA256 || len(result.Datasets) != 1 {
		return budgetScriptDisplay{}, invalidPiOutput()
	}
	output := result.Datasets[0]
	if output.ID != id || !validBudgetViews(output.Views) ||
		(script.Views != nil && (!slices.Equal(script.Views, output.Views) || script.GapColors != output.GapColors)) {
		return budgetScriptDisplay{}, invalidPiOutput()
	}
	if (len(rows) > 0 || len(output.Groups) > 0) && !sameBudgetGroups(output.Groups, expected) {
		return budgetScriptDisplay{}, issue(422, "CALCULATION_MISMATCH", "平台生成的脚本结果与独立复算不一致", "")
	}
	return output, nil
}

// Validate all of a source page before adding any facts to the dataset.
func (s *Server) verifyPublishedBudgetBatch(rq *request, sample effectSample, script publishedRuleScript, id string, totals budgetTotals) (int, error) {
	input, keys, err := budgetScriptInput(sample, id)
	if err != nil {
		return 0, err
	}
	oracle := budgetTotals{}
	err = s.recalculateBudgetBatches(rq, sample, keys, input.Rows, func(groups []dbconnection.BudgetAggregate) error {
		oracle.merge(groups)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return s.verifyBudgetPage(rq.r.Context(), script, id, input.Rows, oracle.groups(), totals)
}

func (s *Server) verifyBudgetPage(ctx context.Context, script publishedRuleScript, id string, rows []budgetScriptRow, oracle []dbconnection.BudgetAggregate, totals budgetTotals) (int, error) {
	if len(rows) == 0 {
		if len(oracle) != 0 {
			return 0, issue(409, "CALCULATION_SOURCE_CHANGED", "Oracle 数据与本次计算范围无法对应", "")
		}
		_, err := s.executePackageScript(ctx, script, id, nil, nil)
		return 0, err
	}
	checked := budgetTotals{}
	// The VM has a 120 KiB output ceiling. Check the encoded size of the
	// expected result and the row input before running the published code.
	var run func([]budgetScriptRow) error
	run = func(window []budgetScriptRow) error {
		expected := referenceBudgetFixture(window)
		groupJSON, _ := json.Marshal(expected)
		rowJSON, _ := json.Marshal(window)
		if len(groupJSON) > 96<<10 || len(rowJSON) > 256<<10 {
			mid := len(window) / 2
			if mid == 0 {
				return issue(422, "PI_INPUT_TOO_LARGE", "单行预算数据超过规则脚本处理上限", "")
			}
			if err := run(window[:mid]); err != nil {
				return err
			}
			return run(window[mid:])
		}
		output, err := s.executePackageScript(ctx, script, id, window, expected)
		if err == nil {
			checked.merge(output.Groups)
		}
		return err
	}
	for window := range slices.Chunk(rows, 256) {
		if err := run(window); err != nil {
			return 0, err
		}
	}
	if !sameBudgetGroups(checked.groups(), oracle) {
		return 0, issue(422, "CALCULATION_MISMATCH", "发布脚本与 Oracle 的分组、条数或金额不一致", "")
	}
	totals.merge(oracle)
	return len(rows), nil
}

func packageValidationRows(grain string) [][]budgetScriptRow {
	first, second := "2031-01", "2031-02"
	if grain == "day" {
		first, second = "2031-01-01", "2031-01-02"
	}
	return [][]budgetScriptRow{nil, {
		{Period: first, Channel: "校验甲", Actual: "90071992547409930", Budget: "90071992547409931", Through: "2031-01-02"},
		{Period: first, Channel: "校验甲", Actual: "-19", Budget: "31", Through: "2031-01-03"},
		{Period: first, Channel: "校验乙", Actual: "9", Budget: "0", Through: ""},
		{Period: second, Channel: "校验乙", Actual: "1", Budget: "32", Through: "2031-02-01"},
		{Period: second, Channel: "校验丙", Actual: "-1", Budget: "32", Through: "2031-02-01"},
	}}
}

type budgetGroupKey struct{ period, channel string }
type budgetTotal struct {
	actual, budget big.Int
	rows           int
	through        string
}

type budgetTotals map[budgetGroupKey]*budgetTotal

func (totals budgetTotals) add(key budgetGroupKey, actual, budget, through string, rows int) {
	total := totals[key]
	if total == nil {
		total = &budgetTotal{}
		totals[key] = total
	}
	a, _ := new(big.Int).SetString(actual, 10)
	b, _ := new(big.Int).SetString(budget, 10)
	total.actual.Add(&total.actual, a)
	total.budget.Add(&total.budget, b)
	total.rows += rows
	total.through = max(total.through, through)
}

func (totals budgetTotals) merge(groups []dbconnection.BudgetAggregate) {
	for _, group := range groups {
		totals.add(budgetGroupKey{group.Period, group.Channel}, group.Actual, group.Budget, group.Through, group.Rows)
	}
}

func (totals budgetTotals) groups() []dbconnection.BudgetAggregate {
	groups := make([]dbconnection.BudgetAggregate, 0, len(totals))
	for key, total := range totals {
		gap := new(big.Int).Sub(&total.actual, &total.budget).String()
		var attainment *string
		if total.budget.Sign() != 0 {
			numerator := new(big.Int).Mul(new(big.Int).Abs(&total.actual), big.NewInt(10000))
			budget := new(big.Int).Abs(&total.budget)
			rate, rest := new(big.Int), new(big.Int)
			rate.QuoRem(numerator, budget, rest)
			if rest.Lsh(rest, 1).Cmp(budget) >= 0 {
				rate.Add(rate, big.NewInt(1))
			}
			if total.actual.Sign()*total.budget.Sign() < 0 {
				rate.Neg(rate)
			}
			value := rate.String()
			attainment = &value
		}
		groups = append(groups, dbconnection.BudgetAggregate{Period: key.period, Channel: key.channel, Rows: total.rows,
			Actual: total.actual.String(), Budget: total.budget.String(), Gap: gap, Attainment: attainment, Through: total.through})
	}
	slices.SortFunc(groups, func(a, b dbconnection.BudgetAggregate) int {
		if a.Period != b.Period {
			return strings.Compare(a.Period, b.Period)
		}
		return strings.Compare(a.Channel, b.Channel)
	})
	return groups
}

func referenceBudgetFixture(rows []budgetScriptRow) []dbconnection.BudgetAggregate {
	totals := budgetTotals{}
	for _, row := range rows {
		for _, key := range []budgetGroupKey{{}, {period: row.Period}, {row.Period, row.Channel}} {
			totals.add(key, row.Actual, row.Budget, row.Through, 1)
		}
	}
	return totals.groups()
}
