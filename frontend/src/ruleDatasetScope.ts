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
