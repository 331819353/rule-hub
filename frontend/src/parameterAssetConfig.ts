import { arrayValue, collect, textValue, type JsonObject } from './api'

export const parameterTypes = { string: '文本', date: '日期', timestamp: '时间戳', integer: '整数', decimal: '小数', boolean: '布尔值' }
export type ParameterType = keyof typeof parameterTypes
export const parameterShapes = { scalar: '单值', list: '清单', range: '区间' }
export type ParameterShape = keyof typeof parameterShapes
export const rangeParameterTypes: readonly string[] = ['date', 'timestamp', 'integer', 'decimal']

export type ParameterReference = {
  kind: string
  code: string
  name?: string
  versions?: number[]
}

export type ParameterAsset = {
  scope?: string
  ownerId?: string
  parameterId: string
  code: string
  name: string
  description: string
  type: ParameterType
  shape?: ParameterShape
  default?: unknown
  references?: ParameterReference[]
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
  default?: unknown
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

// Build the preview control with the same shape and wire format as the binding.
export function parameterDeclaration(asset: ParameterAsset, selection?: TopicParameterSelection, bindings?: UnitParameterTarget[]): JsonObject {
  const shape = parameterBindingShape(asset, bindings)
  const inputFormat = asset.type === 'date' ? selection?.inputFormat || 'YYYYMMDD'
    : asset.type === 'timestamp' ? selection?.inputFormat || 'RFC3339' : undefined
  return {
    parameterId: asset.parameterId, name: asset.code, label: asset.name, description: asset.description, type: asset.type,
    required: selection?.required ?? false, shape, inputFormat,
    ...parameterAssetDefault(asset, shape, inputFormat),
  }
}

// Translate stored defaults for display in the preview control. The server
// applies the original typed value when the override input is empty.
export function parameterAssetDefault(asset: ParameterAsset | undefined, shape?: ParameterShape, inputFormat?: string): JsonObject {
  if (!asset || asset.default == null) return {}
  const scalar = (value: unknown) => {
    if (typeof value !== 'string') return value
    if (asset.type === 'date' && inputFormat === 'YYYYMMDD') return value.replaceAll('-', '')
    if (asset.type === 'date' && inputFormat === 'YYYY/MM/DD') return value.replaceAll('-', '/')
    if (asset.type === 'timestamp' && inputFormat === 'epochSeconds') return String(Math.floor(Date.parse(value) / 1000))
    if (asset.type === 'timestamp' && inputFormat === 'epochMilliseconds') return String(Date.parse(value))
    return value
  }
  let value: unknown = scalar(asset.default)
  if (shape === 'list') {
    if (typeof asset.default === 'string' && (/[,，]/.test(asset.default) || asset.default.trim().startsWith('['))) {
      value = asset.default
    } else {
      value = (Array.isArray(asset.default) ? asset.default : [asset.default]).map(scalar)
    }
  } else if (shape === 'range') {
    if (typeof asset.default === 'object' && asset.default !== null && !Array.isArray(asset.default)) {
      value = Object.fromEntries(Object.entries(asset.default as JsonObject).map(([key, bound]) => [key, scalar(bound)]))
    } else {
      value = asset.default
    }
  }
  return { default: value, usesAssetDefault: true }
}

function isPlainCommaListItem(value: unknown): value is string | number | boolean {
  if (typeof value !== 'string' && typeof value !== 'number' && typeof value !== 'boolean') return false
  const text = String(value)
  if (!text || text !== text.trim()) return false
  return !/[,，"\r\n]/.test(text)
}

// Format parameter values for display and text inputs. List/array values render
// as clean comma-separated text (e.g. `冰箱,洗衣机,空调`), falling back to JSON
// only when an element contains delimiters that would be ambiguous in CSV form.
export function formatParameterValue(value: unknown, shape?: string): string {
  if (value === undefined || value === null) return ''
  if (shape === 'list' || Array.isArray(value)) {
    const items = Array.isArray(value) ? value : [value]
    if (items.length > 0 && items.every(isPlainCommaListItem) && !String(items[0]).startsWith('[')) {
      return items.map(String).join(',')
    }
    return JSON.stringify(items)
  }
  return textValue(value)
}

// Format list parameter values for JSON request examples using clean `a,b,c`
// strings when unambiguous, otherwise preserving the array form.
export function formatListExampleValue(value: unknown): unknown {
  const items = Array.isArray(value) ? value : [value]
  if (items.length > 0 && items.every(isPlainCommaListItem) && !String(items[0]).startsWith('[')) {
    return items.map(String).join(',')
  }
  return items
}

// Parse list and range fields shared by the catalog editor and preview inputs.
// Numeric JSON members stay as text when precision would otherwise be lost.
export function parseShapedParameter(raw: string, shape: string, type: string): unknown {
  const text = raw.trim()
  if (shape === 'list' && !text.startsWith('[')) {
    if (text.includes('"')) return raw
    const items = text.split(/[,，]/).map(item => item.trim()).filter(Boolean)
    if (!items.length) throw new Error('请至少输入一项值。')
    return items.join(',')
  }
  if (shape === 'range' && !text.startsWith('{')) {
    const bounds = text.split(/[,，]/).map(value => value.trim())
    if (bounds.length !== 2 || !bounds.some(Boolean)) throw new Error('请用逗号分隔上下界，可留空其中一端。')
    return { min: bounds[0] || undefined, max: bounds[1] || undefined }
  }
  return JSON.parse(text, (_key, value: unknown, context?: { source?: string }) => {
    if (typeof value !== 'number' || !['integer', 'decimal', 'timestamp'].includes(type)) return value
    if (context?.source) return context.source
    if (Number.isSafeInteger(value)) return String(value)
    throw new Error('请将精确数值写成 JSON 字符串。')
  })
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
