package platform

import "fmt"

// topicUnitRule 只写入服务端生成的主题发布快照。单元版本和规则版本独立递增，
// 不能用单元编码或版本号直接查找规则。草稿始终只保存所选分析单元。
type topicUnitRule struct {
	Code    string `json:"code"`
	Version int    `json:"version"`
}

// hasBoundRule 用零值表示纯单元或旧引用。绑定以值类型保存，让预览重新加载
// 权限后可逐项比较章节内容，不受两次 JSON 解码产生的对象地址影响。
func (s section) hasBoundRule() bool {
	return s.BoundRule != (topicUnitRule{})
}

// bindUnitRules 仅在预览草稿和准备发布时执行。按规则当前发布版本中确认的单元
// 建立索引，忽略未发布的改绑。已发布主题直接使用自己的快照，不随上游更新。
func (topic *topicConfig) bindUnitRules(t *tenantState) (bool, error) {
	byUnit := make(map[string][]topicUnitRule)
	for code, rule := range t.Resources[ruleConfigurations] {
		if rule.DeletedAt != nil || rule.CurrentVersion == nil {
			continue
		}
		_, scene := occupiedRuleUnits(rule)
		if scene != "" {
			byUnit[scene] = append(byUnit[scene], topicUnitRule{Code: code, Version: *rule.CurrentVersion})
		}
	}
	changed := false
	for i := range topic.Sections {
		unit := &topic.Sections[i]
		if unit.hasBoundRule() {
			return false, invalid("单元规则由服务端自动绑定", "/config/sections")
		}
		if unit.RuleConfiguration {
			continue // 旧主题的 sceneCode 和 sceneVersion 已经是明确的规则引用。
		}
		rules := byUnit[unit.Scene]
		if len(rules) == 0 {
			continue // 无已发布规则的纯单元保留按授权数据集计数的能力。
		}
		if len(rules) > 1 {
			return false, sectionError(badConfig("/config/sections", "该分析单元有多个已发布规则配置，请先处理重复绑定。"), unit.Code, false)
		}
		if err := unit.pinVersion(t); err != nil {
			return false, err
		}
		rule := rules[0]
		v := (reference{ruleConfigurations, rule.Code, rule.Version}).snapshot(t)
		if v == nil || t.Resources[ruleConfigurations][rule.Code].Disabled {
			return false, sectionError(badConfig("/config/sections", "该分析单元的规则配置不可用，请检查或重新发布规则。"), unit.Code, false)
		}
		if binding := ruleUnitBinding(v.Config); binding.Version != unit.Version {
			message := fmt.Sprintf("规则配置绑定的是分析单元 v%d，请选择该版本或重新发布规则。", binding.Version)
			return false, sectionError(badConfig("/config/sections", message), unit.Code, false)
		}
		unit.BoundRule = rule
		changed = true
	}
	return changed, nil
}

// dependencies 同时保留单元和执行规则的引用，确保历史版本依赖、授权检查和
// 外部服务发布清单均能追溯到实际的两个对象。
func (s section) dependencies() []reference {
	if s.hasBoundRule() {
		return []reference{{"scenes", s.Scene, s.Version}, s.reference()}
	}
	return []reference{s.reference()}
}

// preparePreviewUnits 统一样本与效果预览的版本选择。草稿先核对单元权限再解析
// 最新可用规则，发布版只校验快照，避免给旧主题的纯单元追加新规则。
func (topic *topicConfig) preparePreviewUnits(rq *request, draft bool) error {
	if draft {
		for _, unit := range topic.Sections {
			if !rq.canAccessReference(unit.reference()) {
				return sectionError(denied(), unit.Code, false)
			}
		}
		if _, err := topic.bindUnitRules(rq.tenant); err != nil {
			return err
		}
	}
	for _, unit := range topic.Sections {
		for _, dependency := range unit.dependencies() {
			if !rq.canAccessReference(dependency) {
				return sectionError(denied(), unit.Code, false)
			}
		}
	}
	return topic.pinUnitVersions(rq.tenant)
}
