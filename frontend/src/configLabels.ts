/** 配置各部分在页面上的名称，供版本对比与问题提示共用。 */
export const configFieldLabels: Record<string, string> = {
  name: '名称',
  description: '业务说明',
  tags: '标签',
  analysisMarkdown: '设计思路',
  designMarkdown: '主题设计思路',
  designAttachments: '设计附件',
  datasets: '数据集与筛选范围',
  dataScope: '数据范围',
  unifiedParameterBindings: '统一参数绑定',
  parameterBindings: '局部参数定义',
  parameterConstraints: '参数约束',
  derivedFields: '派生字段',
  logicRules: '结构化条件',
  displayColumns: '展示列设置',
  agentLogicRules: '逻辑规则草稿',
  agentStyleRules: '样式规则草稿',
  ruleOptimization: '规则润色结果',
  sections: '编排单元章节',
  outputs: '对外输出配置',
  automaticSearch: '自动生成的查询条件',
  compiledTopicPlan: '发布时生成的主题执行方案',
  datasetInputsResolved: '已解析的数据集输入',
  searchParameters: '查询参数',
}

/**
 * 把接口返回的字段位置（如 /config/sections/1/title）换成页面上的名称，例如「编排单元章节 · 第 2 项」。
 * 没有对应名称时返回空，由提示文字本身说明问题，不向使用者显示内部路径。
 */
export function issueLocation(field?: string) {
  const [key, index] = (field ?? '').replace(/^\/(?:config\/)?/, '').split('/')
  const label = Object.hasOwn(configFieldLabels, key) ? configFieldLabels[key] : ''
  return label && /^\d+$/.test(index ?? '') ? `${label} · 第 ${Number(index) + 1} 项` : label
}
