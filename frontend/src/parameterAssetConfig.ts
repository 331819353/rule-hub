import { arrayValue, collect, type JsonObject } from './api'

export const parameterTypes = { string: '文本', date: '日期', timestamp: '时间戳', integer: '整数', decimal: '小数', boolean: '布尔值' }
export type ParameterType = keyof typeof parameterTypes
export const parameterShapes = { scalar: '单值', list: '清单', range: '区间' }
export type ParameterShape = keyof typeof parameterShapes
export const rangeParameterTypes: readonly string[] = ['date', 'timestamp', 'integer', 'decimal']

export type ParameterAsset = {
  scope?: string
  ownerId?: string
  parameterId: string
  code: string
  name: string
  description: string
  type: ParameterType
  shape?: ParameterShape
}

export type UnitParameterTarget = {
  datasetId?: string
  apiInput?: string
  fieldId: string
  operator: string
  valueSource?: 'raw' | 'valueMap'
  transform: string
  valueMap?: ParameterValuePair[]
  fallbackToRaw?: boolean
}

export type ParameterValuePair = { from?: unknown; to?: unknown }

export type UnitParameterBinding = { parameterId: string; bindings: UnitParameterTarget[]; excludedDatasetIds?: string[] }
export type TopicParameterSelection = { parameterId: string; required: boolean; inputFormat?: string }

export function loadParameterAssets(base: string, signal?: AbortSignal) {
  return collect<ParameterAsset>(base + '/parameter-assets?linked=true', signal)
}

export function unitParameterBindings(config?: JsonObject) {
  return arrayValue<UnitParameterBinding>(config?.unifiedParameterBindings)
}

export function topicParameterSelections(config: JsonObject) {
  return arrayValue<TopicParameterSelection>(config.unifiedSearchParameters)
}

export function parameterDatasetId(config: JsonObject | undefined, datasetId: string) {
  return Array.isArray(config?.datasets) ? datasetId : ''
}

export function parameterBindingShape(asset: ParameterAsset, bindings: UnitParameterTarget[] = []) {
  if (asset.type === 'string' && (!asset.shape || asset.shape === 'scalar') &&
    bindings.some(binding => binding.operator === 'in' || binding.operator === 'notIn')) return 'list'
  return asset.shape
}

export function parameterDeclaration(asset: ParameterAsset, selection?: TopicParameterSelection, bindings?: UnitParameterTarget[]): JsonObject {
  return {
    parameterId: asset.parameterId, name: asset.code, label: asset.name, description: asset.description, type: asset.type,
    required: selection?.required ?? false,
    shape: parameterBindingShape(asset, bindings),
    inputFormat: asset.type === 'date' ? selection?.inputFormat || 'YYYYMMDD'
      : asset.type === 'timestamp' ? selection?.inputFormat || 'RFC3339' : undefined,
  }
}

export function parameterTypeLabel(asset: ParameterAsset) {
  const type = parameterTypes[asset.type]
  return asset.shape && asset.shape !== 'scalar' ? type + parameterShapes[asset.shape] : type
}

export function parseParameterInteger(raw: string) {
  if (!/^-?[0-9]+$/.test(raw)) return undefined
  const integer = Number(raw)
  return Number.isSafeInteger(integer) ? integer : undefined
}

export function isParameterDate(raw: string, format = 'YYYY-MM-DD') {
  if (format === 'YYYYMMDD' && !/^[0-9]{8}$/.test(raw)) return false
  if (format === 'YYYY/MM/DD' && !/^[0-9]{4}\/[0-9]{2}\/[0-9]{2}$/.test(raw)) return false
  const iso = format === 'YYYYMMDD' ? raw.slice(0, 4) + '-' + raw.slice(4, 6) + '-' + raw.slice(6)
    : format === 'YYYY/MM/DD' ? raw.replaceAll('/', '-') : raw
  if (!/^[0-9]{4}-[0-9]{2}-[0-9]{2}$/.test(iso) || iso.startsWith('0000-')) return false
  const date = new Date(iso)
  return Number.isFinite(date.getTime()) && date.toISOString().slice(0, 10) === iso
}

export function isParameterDecimal(value: string) {
  return /^-?[0-9]+(?:\.[0-9]+)?$/.test(value)
}
