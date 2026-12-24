import { boundDatasetIds, type RuleDatasetScope } from './ruleDatasetScope'

/**
 * 规则适用的数据集：每个数据集一个胶囊，名称完整显示，一行放不下时换行，不截断也不合并。
 * 没有绑定具体数据集时显示一个「全部数据集」胶囊；排除的数据集与已被移除的数据集用不同颜色区分。
 */
export function DatasetChips({ scope, names }: { scope: RuleDatasetScope; names: Map<string, string> }) {
  const bound = boundDatasetIds(scope)
  /** 一个数据集胶囊；数据集已从分析单元移除时只提示需要修正，编号放在悬停提示中。 */
  const chip = (id: string, excluded: boolean) => {
    const name = names.get(id)
    return <span key={(excluded ? 'x:' : '') + id} className="dataset-chip" title={name ?? id}
      data-kind={!name ? 'invalid' : excluded ? 'excluded' : undefined}>{excluded && '排除 '}{name ?? '已移除的数据集'}</span>
  }
  return <span className="dataset-chips">
    {bound.length ? bound.map(id => chip(id, false)) : <span className="dataset-chip" data-kind="all">全部数据集</span>}
    {(scope.excludedDatasetIds ?? []).map(id => chip(id, true))}
  </span>
}
