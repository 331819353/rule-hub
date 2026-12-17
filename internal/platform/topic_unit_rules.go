package platform

// dependencies 返回章节实际执行的对象。分析单元版本自带规则与计算包，
// 历史版本依赖、授权检查和外部服务发布清单只需追溯这一个引用。
func (s section) dependencies() []reference {
	return []reference{s.reference()}
}

// preparePreviewUnits 统一样本与效果预览的版本选择：先核对每个章节所引用单元的权限，
// 再固定跟随当前版本的章节，保证同一次预览读取的是同一组单元版本。
func (topic *topicConfig) preparePreviewUnits(rq *request, draft bool) error {
	for _, unit := range topic.Sections {
		for _, dependency := range unit.dependencies() {
			if !rq.canAccessReference(dependency) {
				return sectionError(denied(), unit.Code, false)
			}
		}
	}
	return topic.pinUnitVersions(rq.tenant)
}
