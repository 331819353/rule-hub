export type RuleDatasetScope = {
  datasetId?: string
  datasetIds?: string[]
  excludedDatasetIds?: string[]
}

export function boundDatasetIds(scope: RuleDatasetScope) {
  if (scope.datasetIds?.length) return scope.datasetIds
  return scope.datasetId ? [scope.datasetId] : []
}

export function appliesToDataset(scope: RuleDatasetScope, id: string) {
  const bound = boundDatasetIds(scope)
  return (!bound.length || bound.includes(id)) && !scope.excludedDatasetIds?.includes(id)
}

export function describeDatasetScope(scope: RuleDatasetScope, names: Map<string, string>) {
  const bound = boundDatasetIds(scope)
  const excluded = scope.excludedDatasetIds ?? []
  const label = (ids: string[]) => ids.map(id => names.get(id) ?? '已移除数据集 ' + id).join('、')
  const included = bound.length ? '绑定 ' + label(bound) : '全部数据集'
  return excluded.length ? included + '，排除 ' + label(excluded) : included
}
