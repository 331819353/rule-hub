import type { PublishedResource } from './ConfigFields'
import { arrayValue, objectValue, type JsonObject, type Resource, type SourceTable } from './api'
import { bindingOperators, supportsField } from './SceneParameters'
import { sceneDatasets } from './SceneFields'
import { parameterBindingShape, parameterDatasetId, unitParameterBindings, type ParameterAsset } from './parameterAssetConfig'

export type Catalog = { tables?: SourceTable[]; assets?: ParameterAsset[] }
export type PreviewTool = { run(signal:AbortSignal):Promise<{message:string;rows:number;limited:boolean}>; repair(): { summary:string; apply():boolean } | undefined }
export type EditorForm = { preview?:()=>PreviewTool | undefined; conflict?:(remote?:Resource)=>string; ruleSets?:()=>JsonObject; snapshot(): JsonObject; replace(expected: JsonObject, next: JsonObject): boolean; catalog?: () => Catalog; topicUnits?: () => PublishedResource[] | undefined }
type Choice = { table: string; parameter: string; field: string; operator: string; bind: boolean }
export const labels: Record<string,string> = { eq:'等于', neq:'不等于', in:'属于清单', notIn:'不属于清单', between:'区间内', gt:'大于', gte:'大于等于', lt:'小于', lte:'小于等于' }

export function propose(before: JsonObject, table: SourceTable, asset: ParameterAsset | undefined, choice: Choice) {
  const datasets = sceneDatasets(before)
  const matching = datasets.filter(d => d.tableId === table.tableId)
  if (matching.length > 1) throw Error('此表对应多个数据集，请在统一参数页指定目标数据集。')
  const existing = matching[0]
  if (!existing && datasets.length && !Array.isArray(before.datasets)) throw Error('此单元使用历史数据范围。请先在数据范围页添加新数据集，以保留原有绑定。')
  if (existing && !choice.bind) throw Error('此结果表已经是当前单元的数据集。')
  const dataset = existing ?? { datasetId:'ds_'+crypto.randomUUID().slice(0,12), sourceId:table.sourceId, tableId:table.tableId, name:table.name }
  const next: JsonObject = existing ? {...before} : {...before,datasets:[...datasets,dataset]}
  const summary = [(existing ? '使用已有数据集：' : '新增数据集：')+(dataset.name || table.name || table.tableId)]
  if (choice.bind) {
    const field = table.fields?.find(f => f.fieldId === choice.field)
    if (!asset || !field || !supportsField(asset,field.type)) throw Error('请选择参数和兼容字段。')
    const operators = bindingOperators(asset,field.type)
    const operator = choice.operator || operators[0]
    if (!operators.includes(operator)) throw Error('比较方式与字段不兼容。')
    const id = parameterDatasetId(next,dataset.datasetId)
    const all = unitParameterBindings(before), old = all.find(p => p.parameterId === asset.parameterId)
    if (old?.bindings?.some(b => (b.datasetId ?? '') === id) || old?.excludedDatasetIds?.includes(id)) throw Error('此参数在目标数据集已有绑定或排除设置，请在统一参数页核对，不自动覆盖。')
    const target = { datasetId:id || undefined, fieldId:field.fieldId, operator, transform:'auto', valueSource:'raw' as const }
    const bindings = [...(old?.bindings ?? []),target]
    const shape = parameterBindingShape(asset,bindings)
    if (old?.bindings?.length && shape !== parameterBindingShape(asset,old.bindings)) throw Error('此关联会改变已有参数形态，请在统一参数页核对。')
    if (table.tableId === objectValue(before.dataScope).tableId && arrayValue<JsonObject>(before.parameterBindings).some(p => p.name===asset.code && (p.type!==asset.type || shape && shape!=='scalar'))) throw Error('此绑定与原有参数类型或形态冲突。')
    const binding = {...old,parameterId:asset.parameterId,bindings}
    next.unifiedParameterBindings = old ? all.map(p => p===old ? binding : p) : [...all,binding]
    summary.push(`新增绑定：${asset.name} → ${field.label || field.columnName || field.fieldId}（${labels[operator]}，原值自动转换）`)
  }
  return {next,summary}
}

