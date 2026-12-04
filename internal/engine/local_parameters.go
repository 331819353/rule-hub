package engine

import (
	"fmt"
	"slices"
	"strings"
)

// LocalParameter looks up a definition only in the selected unit's configuration.
// Caller parameters and the tenant's parameter library use independent namespaces.
func (cfg Config) LocalParameter(id string) *LocalParameter {
	for i := range cfg.LocalParameters {
		if cfg.LocalParameters[i].ID == id {
			return &cfg.LocalParameters[i]
		}
	}
	return nil
}

// localOperand resolves a filter leaf without modifying the saved reference.
// Membership always consumes a list, while scalar comparisons require exactly one value.
func (cfg Config) localOperand(c Condition) (*LocalParameter, any, string) {
	p := cfg.LocalParameter(c.LocalParameterID)
	if p == nil {
		return nil, nil, "请选择当前分析单元中的局部参数"
	}
	if c.All != nil || c.Any != nil || c.Value != nil || c.Parameter != "" || c.RightFieldID != "" || c.ValueSource != "" {
		return nil, nil, "局部参数须作为筛选条件的唯一比较值"
	}
	if (c.Operator == "in" || c.Operator == "notIn") && len(p.Values) > 0 {
		return p, p.Values, ""
	}
	if !scalarComparisonOperator(c.Operator) {
		return nil, nil, "该运算符不能使用局部参数取值"
	}
	if len(p.Values) != 1 {
		return nil, nil, "此比较需要单个取值，多值局部参数请使用列表运算符"
	}
	return p, p.Values[0], ""
}

// resolveLocalFilter projects a reference tree into ordinary typed literals for
// query planning, source pushdown and in-memory execution without changing the draft.
func (cfg Config) resolveLocalFilter(c *Condition) *Condition {
	if c == nil || len(cfg.LocalParameters) == 0 {
		return c
	}
	if c.LocalParameterID != "" {
		p, value, problem := cfg.localOperand(*c)
		if problem != "" {
			return c // Validation rejects unresolved references before a query can run.
		}
		next := *c
		next.LocalParameterID, next.Value, next.localParameterType = "", value, p.Type
		return &next
	}
	if c.All == nil && c.Any == nil {
		return c
	}
	next := *c
	next.All = cfg.resolveLocalChildren(c.All)
	next.Any = cfg.resolveLocalChildren(c.Any)
	return &next
}

// resolveLocalChildren preserves group order and distinguishes an absent group from an empty one.
func (cfg Config) resolveLocalChildren(children []Condition) []Condition {
	resolved := slices.Clone(children)
	for i := range children {
		resolved[i] = *cfg.resolveLocalFilter(&children[i])
	}
	return resolved
}

// LocalParameterIssues checks definitions and every dataset reference in the saved
// document, so a rename preserves bindings and a dangling ID cannot silently widen a query.
func (cfg Config) LocalParameterIssues() []Issue {
	var issues []Issue
	ids, names := map[string]bool{}, map[string]bool{}
	for i, p := range cfg.LocalParameters {
		path := fmt.Sprintf("/config/localParameters/%d", i)
		if !configuredID(p.ID) || ids[p.ID] {
			issues = append(issues, issue(path+"/localParameterId", "局部参数标识须有效且在本单元内唯一"))
		}
		if !configuredID(p.Name) || names[p.Name] {
			issues = append(issues, issue(path+"/name", "请填写本单元内唯一且无首尾空白的局部参数名称"))
		}
		ids[p.ID], names[p.Name] = true, true
		if !supportedType(p.Type) || p.Type == "stringList" {
			issues = append(issues, issue(path+"/type", "请选择局部参数的取值类型"))
			continue
		}
		if len(p.Values) == 0 {
			issues = append(issues, issue(path+"/values", "请至少填写一个局部参数取值"))
		}
		for j, v := range p.Values {
			text, _ := v.(string)
			if _, valid := normalized(p.Type, v); !valid || p.Type == "string" && strings.TrimSpace(text) == "" {
				issues = append(issues, issue(fmt.Sprintf("%s/values/%d", path, j), "局部参数取值须非空且符合所选类型"))
			}
		}
	}
	var checkFilter func(*Condition, string)
	checkFilter = func(c *Condition, path string) {
		if c == nil {
			return
		}
		if c.LocalParameterID != "" {
			if _, _, problem := cfg.localOperand(*c); problem != "" {
				issues = append(issues, issue(path+"/localParameterId", problem))
			}
		}
		for i := range c.All {
			checkFilter(&c.All[i], fmt.Sprintf("%s/all/%d", path, i))
		}
		for i := range c.Any {
			checkFilter(&c.Any[i], fmt.Sprintf("%s/any/%d", path, i))
		}
	}
	if cfg.Datasets == nil {
		checkFilter(cfg.DataScope.FixedFilter, "/config/dataScope/fixedFilter")
	}
	for i, dataset := range cfg.Datasets {
		path := fmt.Sprintf("/config/datasets/%d", i)
		checkFilter(dataset.Filter, path+"/filter")
		for j, filter := range dataset.APIInputFilters {
			for k, v := range filter.Values {
				if v.LocalParameterID == "" {
					continue
				}
				field := fmt.Sprintf("%s/apiInputFilters/%d/values/%d/localParameterId", path, j, k)
				if !ids[v.LocalParameterID] {
					issues = append(issues, issue(field, "请选择当前分析单元中的局部参数"))
				} else if v.Fixed != "" || v.ParameterID != "" {
					issues = append(issues, issue(field, "每个过滤取值只能选择一种来源"))
				}
			}
		}
	}
	return issues
}
