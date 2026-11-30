package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"strings"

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
	SHA256    string   `json:"sha256"`
	Grain     string   `json:"grain"`
	RuleIDs   []string `json:"ruleIds"`
	FieldIDs  []string `json:"fieldIds"`
	Views     []string `json:"views"`
	GapColors bool     `json:"gapColors"`
}

func (p *publishedRulePackage) script(datasetID string) *publishedRuleScript {
	if p != nil && p.Contract == budgetPackageContract {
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
}

func (s *Server) collectPackageReleaseInputs(rq *request, raw json.RawMessage) ([]packageReleaseInput, error) {
	cfg, err := engine.DecodeConfig(raw)
	if err != nil {
		return nil, err
	}
	var inputs []packageReleaseInput
	rules := publishedEffectRules(cfg)
	for _, dataset := range sceneDatasets(cfg) {
		selected, _ := cfg.ForDataset(dataset.DatasetID)
		binding, _ := s.resolveTable(rq.tenant, selected.DataScope.TableID)
		projection, err := engine.ProjectColumns(selected, binding.Table, engine.Options{})
		if err != nil {
			return nil, err
		}
		profile := effectBudgetProfile(rq, binding, projection)
		scope := rulePreviewScope(cfg, dataset.DatasetID)
		rule := effectRule(rules, scope)
		if profile == nil {
			if rule != nil {
				return nil, badConfig("/config/datasets", "此数据集的业务规则尚无可独立复算的脚本契约")
			}
			continue
		}
		if rules.HasConflictForDataset(scope, cfg.AgentLogicRules, cfg.AgentStyleRules) {
			return nil, badConfig("/config/ruleOptimization", "请先处理适用规则中的冲突")
		}
		sample, err := s.collectEffectSample(rq, cfg, dataset.DatasetID, rulePreviewSampleSize)
		if err != nil {
			return nil, err
		}
		fields := packageFieldIDs(profile, projection)
		if sample.budget == nil || !slices.Equal(fields, packageFieldIDs(sample.budget, sample.Columns)) {
			return nil, denied()
		}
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
		inputs = append(inputs, packageReleaseInput{sample, publishedRuleScript{
			packageSource: packageSource{DatasetID: dataset.DatasetID},
			Grain:         input.Grain, FieldIDs: fields, RuleIDs: scopedPackageRuleIDs(cfg, selected, dataset.DatasetID),
		}, input, rule})
	}
	return inputs, nil
}

func (s *Server) generatePublishedPackage(ctx context.Context, inputs []packageReleaseInput) (*publishedRulePackage, error) {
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
		return budgetScriptDisplay{}, issue(422, "CALCULATION_MISMATCH", "脚本结果与独立校验不一致，无法使用这套规则", "")
	}
	return output, nil
}

func packageValidationRows(grain string) [][]budgetScriptRow {
	first, second := "2031-01", "2031-02"
	if grain == "day" {
		first, second = "2031-01-01", "2031-01-02"
	}
	return [][]budgetScriptRow{nil, {
		{first, "校验甲", "90071992547409930", "90071992547409931", "2031-01-02"},
		{first, "校验甲", "-19", "31", "2031-01-03"},
		{first, "校验乙", "9", "0", ""},
		{second, "校验乙", "1", "32", "2031-02-01"},
		{second, "校验丙", "-1", "32", "2031-02-01"},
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
