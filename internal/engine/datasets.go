package engine

import (
	"fmt"
	"slices"
	"strings"
)

// ForDataset projects one data set to the existing single-table execution model.
func (cfg Config) ForDataset(id string) (Config, bool) {
	if cfg.Datasets == nil {
		cfg.DataScope.FixedFilter = cfg.resolveLocalFilter(cfg.DataScope.FixedFilter)
		return cfg, id == ""
	}
	if len(cfg.Datasets) == 0 {
		return Config{}, false
	}
	index := 0
	if id != "" {
		index = slices.IndexFunc(cfg.Datasets, func(dataset Dataset) bool { return dataset.DatasetID == id })
		if index < 0 {
			return Config{}, false
		}
	}
	dataset := cfg.Datasets[index]
	hasDatasetRules := len(dataset.DerivedFields)+len(dataset.Columns)+len(dataset.LogicRules)+len(dataset.StyleRules) > 0
	if hasDatasetRules {
		if index != 0 || cfg.DataScope.TableID == "" || cfg.DataScope.TableID != dataset.TableID {
			cfg.DataScope = Scope{}
			cfg.ParameterBindings = nil
			cfg.ParameterConstraints = nil
		}
		cfg.DerivedFields = dataset.DerivedFields
		cfg.Columns = dataset.Columns
		cfg.LogicRules = dataset.LogicRules
		cfg.StyleRules = dataset.StyleRules
		cfg.defaultDatasetColumns = len(dataset.Columns) == 0
	} else if cfg.DataScope.TableID == "" || cfg.DataScope.TableID != dataset.TableID {
		cfg.DataScope = Scope{}
		cfg.ParameterBindings = nil
		cfg.ParameterConstraints = nil
		cfg = cfg.ForSourceRows()
	} else if index != 0 {
		// Reordered dataset still matches legacy dataScope.tableId: keep structured rules, clear index-0 parameter bindings.
		cfg.ParameterBindings = nil
		cfg.ParameterConstraints = nil
	}
	cfg.DataScope.TableID = dataset.TableID
	cfg.DataScope.FixedFilter = cfg.resolveLocalFilter(dataset.Filter)
	return cfg, true
}

// APIParameterIDs returns the library parameters referenced by this dataset's
// joined inputs and filters, once each in document order.
func (dataset Dataset) APIParameterIDs() []string {
	var ids []string
	seen := make(map[string]bool)
	add := func(id string) {
		if id != "" && !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	for _, input := range dataset.APIInputParams {
		for _, id := range input.ParameterIDs {
			add(id)
		}
	}
	for _, filter := range dataset.APIInputFilters {
		for _, value := range filter.Values {
			add(value.ParameterID)
		}
	}
	return ids
}

// ForSourceRows preserves query conditions and uses the readable physical
// columns of the registered table before any scene output rules are applied.
func (cfg Config) ForSourceRows() Config {
	cfg.DerivedFields = nil
	cfg.Columns = nil
	cfg.LogicRules = nil
	cfg.StyleRules = nil
	cfg.defaultDatasetColumns = true
	return cfg
}

const maxAnalysisMarkdownBytes = 256 << 10

// maxDatasetNameRunes bounds the dataset alias the console lets an author edit.
const maxDatasetNameRunes = 40

func AgentConfigIssues(cfg Config) []Issue {
	issues := append(cfg.LocalParameterIssues(), cfg.StructuredRuleIssues()...)
	if len(cfg.AnalysisMarkdown) > maxAnalysisMarkdownBytes {
		issues = append(issues, issue("/config/analysisMarkdown", "分析文档最多 256 KiB"))
	}
	if cfg.Datasets != nil && len(cfg.Datasets) == 0 {
		message := "请至少添加一个数据集"
		if cfg.Structured() {
			message = "请在规则配置中添加规则并选择数据集"
		}
		issues = append(issues, issue("/config/datasets", message))
	}
	datasets := make(map[string]bool, len(cfg.Datasets))
	for i, dataset := range cfg.Datasets {
		path := fmt.Sprintf("/config/datasets/%d", i)
		if !configuredID(dataset.DatasetID) || datasets[dataset.DatasetID] {
			issues = append(issues, issue(path+"/datasetId", "数据集标识须有效且唯一"))
		}
		datasets[dataset.DatasetID] = true
		if !configuredID(dataset.SourceID) {
			issues = append(issues, issue(path+"/sourceId", "请选择数据源"))
		}
		if !configuredID(dataset.TableID) {
			issues = append(issues, issue(path+"/tableId", "请选择结果表"))
		}
		if dataset.Name != strings.TrimSpace(dataset.Name) || len([]rune(dataset.Name)) > maxDatasetNameRunes {
			issues = append(issues, issue(path+"/name", fmt.Sprintf("数据集别名须无首尾空白，最多 %d 个字符", maxDatasetNameRunes)))
		}
		seenFilters := make(map[string]bool, len(dataset.APIInputFilters))
		for j, filter := range dataset.APIInputFilters {
			filterPath := fmt.Sprintf("%s/apiInputFilters/%d", path, j)
			if filter.Input == "" || filter.Input != strings.TrimSpace(filter.Input) {
				issues = append(issues, issue(filterPath+"/input", "请选择要过滤的 API 入参"))
			}
			if seenFilters[filter.Input] {
				issues = append(issues, issue(filterPath+"/input", "同一个 API 入参只能配置一次过滤"))
			}
			seenFilters[filter.Input] = true
			if len(filter.Values) == 0 {
				issues = append(issues, issue(filterPath+"/values", "请至少填写一个固定值或选择参数"))
			}
			for k, value := range filter.Values {
				if value.LocalParameterID != "" {
					continue // LocalParameterIssues checked the reference and its exclusive source.
				}
				valuePath := fmt.Sprintf("%s/values/%d", filterPath, k)
				switch {
				case value.Fixed != "" && value.ParameterID != "":
					issues = append(issues, issue(valuePath, "固定值或参数只能二选一"))
				case value.Fixed == "" && value.ParameterID == "":
					issues = append(issues, issue(valuePath, "请填写固定值或选择参数"))
				case value.ParameterID == "" && value.Fixed != strings.TrimSpace(value.Fixed):
					issues = append(issues, issue(valuePath+"/fixed", "固定值须无首尾空白"))
				}
			}
		}
		seenParams := make(map[string]bool, len(dataset.APIInputParams))
		for j, param := range dataset.APIInputParams {
			paramPath := fmt.Sprintf("%s/apiInputParams/%d", path, j)
			if param.Input == "" || param.Input != strings.TrimSpace(param.Input) {
				issues = append(issues, issue(paramPath+"/input", "请选择要传值的可控参数"))
			}
			if seenParams[param.Input] {
				issues = append(issues, issue(paramPath+"/input", "同一个可控参数只能配置一次"))
			}
			// The input is described once: either a single parameter binds to it, or the
			// dataset joins several parameters into one value.
			for _, binding := range cfg.UnifiedParameterBindings {
				for _, target := range binding.Bindings {
					if target.APIInput == param.Input && (target.DatasetID == dataset.DatasetID || target.DatasetID == "" && i == 0) {
						issues = append(issues, issue(paramPath+"/input", "该入参已单独绑定参数，请在数据集设置的入参过滤中重新选择参数"))
					}
				}
			}
			seenParams[param.Input] = true
			if len(param.ParameterIDs) == 0 {
				issues = append(issues, issue(paramPath+"/parameterIds", "请至少选择一个参数"))
			}
			seenIDs := make(map[string]bool, len(param.ParameterIDs))
			for k, id := range param.ParameterIDs {
				switch {
				case !configuredID(id):
					issues = append(issues, issue(fmt.Sprintf("%s/parameterIds/%d", paramPath, k), "请选择参数管理中的参数"))
				case seenIDs[id]:
					issues = append(issues, issue(fmt.Sprintf("%s/parameterIds/%d", paramPath, k), "同一个参数不能重复选择"))
				}
				seenIDs[id] = true
			}
			// A default only makes sense for a parameter this input actually sends.
			for id := range param.Defaults {
				if !seenIDs[id] {
					issues = append(issues, issue(fmt.Sprintf("%s/defaults/%s", paramPath, id), "默认值只能设置给已关联的参数"))
				}
			}
		}
	}
	ruleIDs := make(map[string]bool, len(cfg.LogicRules)+len(cfg.StyleRules)+len(cfg.AgentLogicRules)+len(cfg.AgentStyleRules))
	datasetIDs := cfg.RuleDatasetIDs()
	for _, group := range [][]Rule{cfg.LogicRules, cfg.StyleRules} {
		for _, rule := range group {
			ruleIDs[rule.RuleID] = true
		}
	}
	for _, group := range []struct {
		path  string
		types []string
		rules []AgentRule
	}{
		{"/config/agentLogicRules", []string{"number_format", "trend", "actual_vs_plan", "unit", "description", "comparison", "aggregation", "anomaly", "other"}, cfg.AgentLogicRules},
		{"/config/agentStyleRules", []string{"font", "color", "layout", "typography", "chart", "highlight", "other"}, cfg.AgentStyleRules},
	} {
		for i, rule := range group.rules {
			path := fmt.Sprintf("%s/%d", group.path, i)
			if !configuredID(rule.RuleID) || ruleIDs[rule.RuleID] {
				issues = append(issues, issue(path+"/ruleId", "规则标识须有效且唯一"))
			}
			ruleIDs[rule.RuleID] = true
			if strings.TrimSpace(rule.Name) == "" {
				issues = append(issues, issue(path+"/name", "请填写规则名称"))
			}
			if !slices.Contains(group.types, rule.Type) {
				issues = append(issues, issue(path+"/type", "请选择该类规则支持的类型"))
			}
			issues = append(issues, rule.DatasetIssues(datasetIDs, path)...)
			if rule.Weight < 0 || rule.Weight > 100 {
				issues = append(issues, issue(path+"/weight", "权重须为 0 至 100 的整数"))
			}
			// 点选式规则的草稿由平台生成，没有映射成功时内容为空且停用；原因已由规则本身的问题给出，不再要求填写作者看不到的指令。
			derived := cfg.Structured() && group.path == "/config/agentLogicRules" && !rule.Enabled
			if strings.TrimSpace(rule.Instruction) == "" && !derived {
				issues = append(issues, issue(path+"/instruction", "请填写规则指令"))
			}
		}
	}
	return issues
}

func configuredID(id string) bool {
	return id != "" && strings.TrimSpace(id) == id
}
