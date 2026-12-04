package platform

import (
	"context"
	"errors"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

type budgetProfile struct {
	columns                                  dbconnection.OracleBudgetColumns
	period, channel, actual, budget, through string
}

func effectBudgetProfile(rq *request, binding registeredTable, displayed []engine.Column) *budgetProfile {
	connection := rq.tenant.Sources[binding.Table.SourceID].Connection
	if binding.Registration == nil || connection == nil || connection.ConnectorType != "oracle" {
		return nil
	}
	aliases := make(map[string]string, len(displayed))
	for _, column := range displayed {
		aliases[column.FieldID] = column.Field
	}
	field := func(name string, types ...string) (string, string) {
		for _, field := range binding.Table.Fields {
			if field.ColumnName == name && slices.Contains(types, field.Type) && aliases[field.ID] != "" {
				return name, aliases[field.ID]
			}
		}
		return "", ""
	}
	var profile budgetProfile
	profile.columns.Period, profile.period = field("STAT_MONTH", "date", "timestamp")
	profile.columns.Monthly = profile.period != ""
	if !profile.columns.Monthly {
		profile.columns.Period, profile.period = field("STAT_DATE", "date", "timestamp")
	}
	profile.columns.Channel, profile.channel = field("CHANNEL_NAME", "string")
	profile.columns.Actual, profile.actual = field("NET_REVENUE", "decimal", "integer")
	profile.columns.Budget, profile.budget = field("BUDGET_REVENUE", "decimal", "integer")
	profile.columns.Through, profile.through = field("DATA_THROUGH_DATE", "date", "timestamp")
	if profile.period == "" || profile.channel == "" || profile.actual == "" || profile.budget == "" {
		return nil
	}
	for _, id := range binding.Table.SortKeyFieldIDs {
		if !slices.ContainsFunc(binding.Table.Fields, func(field engine.Field) bool {
			return field.ID == id && slices.Contains([]string{"date", "timestamp", "string", "integer"}, field.Type)
		}) {
			return nil
		}
	}
	return &profile
}

func budgetEffectScope(rq *request, binding registeredTable, access grant, profile *budgetProfile) string {
	scope := effectCardScope(binding.Table, access)
	if profile == nil {
		return scope
	}
	return fingerprint([]string{"oracle-budget-v1", scope, fingerprint(rq.tenant.Sources[binding.Table.SourceID])})
}

func publishedEffectScope(rq *request, selected engine.Config, binding registeredTable, access grant) (string, bool) {
	columns, _ := engine.ProjectColumns(selected, binding.Table, engine.Options{ReadableFieldIDs: access.Readable})
	profile := effectBudgetProfile(rq, binding, columns)
	return budgetEffectScope(rq, binding, access, profile), profile != nil
}

type budgetScriptRow = dbconnection.OracleBudgetRow

type budgetScriptDataset struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	Unit            string            `json:"unit,omitempty"`
	Grain           string            `json:"grain"`
	Rule            body              `json:"rule,omitempty"`
	Design          string            `json:"design,omitempty"`
	Rows            []budgetScriptRow `json:"rows"`
	expected        []dbconnection.BudgetAggregate
	partial         bool
	topicSection    string
	cacheScope      string
	frozenGapColors *bool
}

type budgetScriptResult struct {
	ScriptSHA256 string                `json:"scriptSha256"`
	Datasets     []budgetScriptDisplay `json:"datasets"`
	Script       string                `json:"script,omitempty"`
}

type budgetScriptDisplay struct {
	ID        string                         `json:"id"`
	Views     []string                       `json:"views"`
	GapColors bool                           `json:"gapColors"`
	Groups    []dbconnection.BudgetAggregate `json:"groups"`
}

type verifiedBudgetEffect struct {
	ScriptSHA256 string                  `json:"scriptSha256,omitempty"`
	Datasets     []verifiedBudgetDataset `json:"datasets"`
}

type verifiedBudgetDataset struct {
	Name        string                         `json:"name"`
	Unit        string                         `json:"unit,omitempty"`
	SectionCode string                         `json:"sectionCode,omitempty"`
	Grain       string                         `json:"grain"`
	Partial     bool                           `json:"partial"`
	Views       []string                       `json:"views"`
	GapColors   bool                           `json:"gapColors"`
	Groups      []dbconnection.BudgetAggregate `json:"groups,omitempty"`
	Conclusions []body                         `json:"conclusions,omitempty"`
}

var budgetDecimal = regexp.MustCompile(`^-?[0-9]{1,36}(\.[0-9]{1,2}0*)?$`)
var calculationHash = regexp.MustCompile(`^[a-f0-9]{64}$`)
var budgetViews = []string{"overview", "periods", "channels", "largestGaps", "trend"}

func budgetCents(value any) (string, bool) {
	var decimal string
	switch value := value.(type) {
	case string:
		decimal = value
	case int64:
		decimal = strconv.FormatInt(value, 10)
	default:
		return "", false
	}
	if len(decimal) > 42 || !budgetDecimal.MatchString(decimal) {
		return "", false
	}
	whole, fraction, _ := strings.Cut(decimal, ".")
	digits := strings.TrimPrefix(whole, "-") + (fraction + "00")[:2]
	cents, _ := new(big.Int).SetString(digits, 10)
	if strings.HasPrefix(whole, "-") {
		cents.Neg(cents)
	}
	return cents.String(), true
}

func budgetSampleInvalid() *problem {
	p := issue(422, "CALCULATION_SAMPLE_INVALID", "样本含缺失或不受支持的金额、日期或渠道，无法核对预实差", "")
	p.Details = body{"responsibility": "business"}
	return p
}

func (s *Server) prepareBudgetScript(rq *request, sample effectSample, id, unit string, rule body) (*budgetScriptDataset, error) {
	if sample.budget == nil || len(sample.Rows) == 0 {
		return nil, nil
	}
	result, keys, err := budgetScriptInput(sample, id)
	if err != nil {
		return nil, err
	}
	result.Unit, result.Rule = unit, rule
	if sample.scope != "" && sample.budgetShape != "" {
		result.cacheScope = fingerprint([]string{rq.tenant.ID, rq.account.user, rq.account.issuer,
			strconv.FormatBool(rq.admin()), sample.scope, sample.budgetShape})
	}
	totals := budgetTotals{}
	err = s.recalculateBudgetBatches(rq, sample, keys, result.Rows, func(groups []dbconnection.BudgetAggregate) error {
		totals.merge(groups)
		return nil
	})
	result.expected = totals.groups()
	return result, err
}

func budgetScriptInput(sample effectSample, id string) (*budgetScriptDataset, [][]any, error) {
	profile := sample.budget
	result := &budgetScriptDataset{
		ID: id, Name: sample.name, Grain: "day", frozenGapColors: sample.budgetColors, partial: sample.Truncated || sample.ScanLimited,
		Rows: make([]budgetScriptRow, 0, len(sample.Rows)),
	}
	periodFormat := time.DateOnly
	if profile.columns.Monthly {
		result.Grain, periodFormat = "month", "2006-01"
	}
	keys := make([][]any, 0, len(sample.Rows))
	for _, source := range sample.Rows {
		period := budgetCalendarLabel(source.Data[profile.period], periodFormat)
		channel, _ := source.Data[profile.channel].(string)
		actual, actualOK := budgetCents(source.Data[profile.actual])
		budget, budgetOK := budgetCents(source.Data[profile.budget])
		throughValue := source.Data[profile.through]
		through := budgetCalendarLabel(throughValue, time.DateOnly)
		if period == "" || strings.TrimSpace(channel) == "" || !actualOK || !budgetOK || (throughValue != nil && through == "") {
			return nil, nil, budgetSampleInvalid()
		}
		result.Rows = append(result.Rows, budgetScriptRow{Period: period, Channel: channel, Actual: actual, Budget: budget, Through: through})
		keys = append(keys, source.SourceKey)
	}
	return result, keys, nil
}

func budgetCalendarLabel(value any, format string) string {
	text, _ := value.(string)
	if day, err := time.Parse(time.DateOnly, text); err == nil {
		return day.Format(format)
	}
	if at, err := time.Parse(time.RFC3339Nano, text); err == nil {
		return at.In(engine.TimestampLocation("")).Format(format)
	}
	return ""
}

func (s *Server) recalculateBudgetBatches(rq *request, sample effectSample, keys [][]any, observed []budgetScriptRow, visit func([]dbconnection.BudgetAggregate) error) error {
	if len(keys) == 0 {
		return nil
	}
	binding, _ := s.resolveTable(rq.tenant, sample.table.ID)
	target, password, err := s.localResultCredentials(rq, sample.table.SourceID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(rq.r.Context(), 5*time.Second)
	defer cancel()
	started := time.Now()
	err = target.RecalculateOracleBudgetBatches(ctx, password, binding.Registration.Relation,
		sample.table, sample.access.Organizations, sample.budget.columns, keys, observed, visit)
	if timing, ok := ctx.Value(topicPreviewTimingKey{}).(*topicPreviewTiming); ok {
		timing.oracle += time.Since(started)
	}
	if errors.Is(err, dbconnection.ErrOracleBudgetSample) {
		return issue(409, "CALCULATION_SOURCE_CHANGED", "两次读取的 Oracle 明细无法对应，本次核对未完成", "")
	}
	if err != nil {
		return resultSourceError(ctx, err)
	}
	return nil
}

func verifyBudgetScript(input []*budgetScriptDataset, result budgetScriptResult) (*verifiedBudgetEffect, error) {
	if !calculationHash.MatchString(result.ScriptSHA256) || len(result.Datasets) != len(input) {
		return nil, invalidPiOutput()
	}
	byID := make(map[string]budgetScriptDisplay, len(result.Datasets))
	for _, dataset := range result.Datasets {
		byID[dataset.ID] = dataset
	}
	if len(byID) != len(input) {
		return nil, invalidPiOutput()
	}
	verified := &verifiedBudgetEffect{ScriptSHA256: result.ScriptSHA256}
	for _, dataset := range input {
		calculated, ok := byID[dataset.ID]
		if !ok || !validBudgetViews(calculated.Views) {
			return nil, invalidPiOutput()
		}
		if !sameBudgetGroups(calculated.Groups, dataset.expected) {
			return nil, issue(422, "CALCULATION_MISMATCH", "脚本结果与 Oracle 复算不一致，无法展示本次计算结果", "")
		}
		verified.Datasets = append(verified.Datasets, presentBudgetDataset(dataset, calculated.Views, calculated.GapColors))
	}
	return verified, nil
}

func presentBudgetDataset(dataset *budgetScriptDataset, views []string, gapColors bool) verifiedBudgetDataset {
	if dataset.frozenGapColors != nil {
		gapColors = *dataset.frozenGapColors
	}
	groups := slices.Clone(dataset.expected)
	slices.SortFunc(groups, func(a, b dbconnection.BudgetAggregate) int {
		if a.Period != b.Period {
			return strings.Compare(a.Period, b.Period)
		}
		return strings.Compare(a.Channel, b.Channel)
	})
	return verifiedBudgetDataset{
		Name: dataset.Name, Unit: dataset.Unit, SectionCode: dataset.topicSection, Grain: dataset.Grain,
		Partial: dataset.partial, Views: views, GapColors: gapColors, Groups: groups,
	}
}

// Both tabs use the same authorized groups. When the rule specifies its
// views, use them even if the calculation service supplied default views.
func (dataset *verifiedBudgetDataset) setRulePreviewConclusions(views []string) {
	if len(views) > 0 {
		dataset.Views = views
	}
	observations := budgetConclusions(dataset.Groups, dataset.Views)
	dataset.Conclusions = make([]body, 0, len(observations))
	for _, observation := range observations {
		dataset.Conclusions = append(dataset.Conclusions, budgetObservation(observation, dataset.GapColors))
	}
}

func oracleOnlyBudgetPreview(title string, datasets []*budgetScriptDataset) *ruleAgentPreview {
	verified := &verifiedBudgetEffect{Datasets: make([]verifiedBudgetDataset, 0, len(datasets))}
	for _, dataset := range datasets {
		result := presentBudgetDataset(dataset, []string{"overview", "periods", "channels"}, false)
		observations := budgetConclusions(result.Groups, result.Views)
		if len(observations) > 0 {
			observation := observations[0]
			result.Conclusions = []body{budgetObservation(observation, result.GapColors)}
		}
		verified.Datasets = append(verified.Datasets, result)
	}
	return &ruleAgentPreview{Title: title, SampleRows: []int{}, Notes: []string{}, Verification: verified}
}

func validBudgetViews(views []string) bool {
	if len(views) == 0 || len(views) > len(budgetViews) {
		return false
	}
	for i, view := range views {
		if !slices.Contains(budgetViews, view) || slices.Contains(views[:i], view) {
			return false
		}
	}
	return true
}

func sameBudgetGroups(calculated, expected []dbconnection.BudgetAggregate) bool {
	if len(expected) == 0 || len(calculated) != len(expected) {
		return false
	}
	type groupKey struct{ period, channel string }
	groups := make(map[groupKey]dbconnection.BudgetAggregate, len(expected))
	for _, item := range expected {
		groups[groupKey{item.Period, item.Channel}] = item
	}
	for _, item := range calculated {
		key := groupKey{item.Period, item.Channel}
		want, ok := groups[key]
		if !ok || item.Rows != want.Rows || item.Actual != want.Actual || item.Budget != want.Budget ||
			item.Gap != want.Gap || item.Through != want.Through || (item.Attainment == nil) != (want.Attainment == nil) ||
			(item.Attainment != nil && *item.Attainment != *want.Attainment) {
			return false
		}
		delete(groups, key)
	}
	return len(groups) == 0
}

const (
	budgetScriptCacheCapacity = 64
	budgetScriptCacheLifetime = 30 * time.Minute
	budgetScriptMaxBytes      = 12 << 10
)

type cachedBudgetScript struct {
	source    string
	expiresAt time.Time
}

type budgetScriptCache struct {
	mu      sync.Mutex
	entries map[string]*cachedBudgetScript
}

func (c *budgetScriptCache) get(key string) *cachedBudgetScript {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[key]
	if entry != nil && !time.Now().Before(entry.expiresAt) {
		delete(c.entries, key)
		return nil
	}
	return entry
}

func (c *budgetScriptCache) save(key, source string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]*cachedBudgetScript)
	}
	if len(c.entries) >= budgetScriptCacheCapacity && c.entries[key] == nil {
		oldest := ""
		for storedKey, entry := range c.entries {
			if oldest == "" || entry.expiresAt.Before(c.entries[oldest].expiresAt) {
				oldest = storedKey
			}
		}
		delete(c.entries, oldest)
	}
	c.entries[key] = &cachedBudgetScript{source: source, expiresAt: time.Now().Add(budgetScriptCacheLifetime)}
}

func (c *budgetScriptCache) discard(key string, entry *cachedBudgetScript) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries[key] == entry {
		delete(c.entries, key)
	}
}

func verifiedBudgetScriptKey(scope, title, design string, datasets []*budgetScriptDataset) string {
	if scope == "" || len(datasets) == 0 {
		return ""
	}
	parts := []string{scope, title, design}
	for _, dataset := range datasets {
		if dataset.cacheScope == "" {
			return ""
		}
		shape := *dataset
		shape.Rows = nil
		parts = append(parts, dataset.cacheScope, dataset.topicSection, fingerprint(shape))
	}
	return fingerprint(parts)
}

func (s *Server) runVerifiedEffect(ctx context.Context, title, design string, datasets []*budgetScriptDataset, scope string) (*ruleAgentPreview, error) {
	if s.piAgent == nil {
		return nil, issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用效果预览服务", "")
	}
	// Materialize each verified budget independently. A combined preview only
	// collects completed datasets; no calculation script can see a peer's rows.
	if len(datasets) > 1 {
		combined := &ruleAgentPreview{Title: title, SampleRows: []int{}, Notes: []string{}, Verification: &verifiedBudgetEffect{}}
		for i := range datasets {
			part, err := s.runVerifiedEffect(ctx, title, design, datasets[i:i+1], scope)
			if err != nil {
				return nil, err
			}
			combined.Verification.Datasets = append(combined.Verification.Datasets, part.Verification.Datasets...)
		}
		return combined, nil
	}
	if session, ok := ctx.Value(piSessionKey{}).(piSession); ok && scope != "" {
		scope = fingerprint([]string{session.agent, session.id, scope})
	}
	key := verifiedBudgetScriptKey(scope, title, design, datasets)
	payload := body{"title": title, "design": design, "datasets": datasets}
	status := "miss"
	if key == "" {
		status = "disabled"
	}
	if timing, ok := ctx.Value(topicPreviewTimingKey{}).(*topicPreviewTiming); ok {
		defer func() { timing.recordBudgetScriptCache(status) }()
	}
	cache := &s.piAgent.budgetScripts
	if cached := cache.get(key); cached != nil {
		status = "hit"
		payload["reuseScript"] = cached.source
		preview, _, err := s.calculateVerifiedEffect(ctx, title, datasets, payload, cached.source)
		if err == nil {
			return preview, nil
		}
		var failure *problem
		if ctx.Err() != nil || !errors.As(err, &failure) {
			return nil, err
		}
		switch failure.Code {
		case "PI_RUN_FAILED", "INVALID_PI_OUTPUT", "CALCULATION_MISMATCH", "PI_INPUT_TOO_LARGE":
		default:
			return nil, err
		}
		cache.discard(key, cached)
		status = "invalidated"
		delete(payload, "reuseScript")
	}
	if key != "" {
		payload["includeScript"] = true
	}
	preview, source, err := s.calculateVerifiedEffect(ctx, title, datasets, payload, "")
	var failure *problem
	if key != "" && errors.As(err, &failure) && failure.Code == "PI_INPUT_TOO_LARGE" {
		delete(payload, "includeScript")
		preview, _, err = s.calculateVerifiedEffect(ctx, title, datasets, payload, "")
	}
	if err == nil && key != "" && source != "" && ctx.Err() == nil {
		cache.save(key, source)
	}
	return preview, err
}

func (s *Server) calculateVerifiedEffect(ctx context.Context, title string, datasets []*budgetScriptDataset, payload body, reused string) (*ruleAgentPreview, string, error) {
	var calculated budgetScriptResult
	var verification *verifiedBudgetEffect
	check := func() error {
		if reused != "" && calculated.ScriptSHA256 != digest(reused) ||
			calculated.Script != "" && (len(calculated.Script) > budgetScriptMaxBytes ||
				strings.TrimSpace(calculated.Script) == "" || calculated.ScriptSHA256 != digest(calculated.Script)) {
			return invalidPiOutput()
		}
		var err error
		verification, err = verifyBudgetScript(datasets, calculated)
		return err
	}
	var checks []func() error
	if reused == "" {
		checks = append(checks, check)
	}
	if err := s.piAgent.run(ctx, "calculate", payload, &calculated, checks...); err != nil {
		return nil, "", err
	}
	if reused != "" {
		if err := check(); err != nil {
			return nil, "", err
		}
	}
	return &ruleAgentPreview{Title: title, SampleRows: []int{}, Notes: []string{}, Verification: verification}, calculated.Script, nil
}
