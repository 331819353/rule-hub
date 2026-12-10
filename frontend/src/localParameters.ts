import { arrayValue, isAPITable, objectValue, type JsonObject, type SourceTable } from './api'
import { queryInputLabel } from './FixedQueryInputs'
import type { SceneDataset, SceneDatasetAPIInputValue } from './SceneFields'

export type SceneLocalParameter = { localParameterId: string; name: string; type: string; values: unknown[] }
type BindingTarget = { id: string; group: string; label: string; bound: boolean }
export type DatasetTargets = { dataset: SceneDataset; api: boolean; targets: BindingTarget[] }

// Include the current values wherever a dataset selects a reference, including read-only views.
export function localParameterLabel(parameter: SceneLocalParameter) {
  const values = parameter.values.map(value => String(value ?? '')).filter(Boolean)
  const sample = values.slice(0, 3).join('、') + (values.length > 3 ? '…' : '')
  return (parameter.name || '未命名局部参数') + (sample ? '（' + sample + '）' : '')
}

// Walk the whole condition tree so nested AND/OR groups count towards usage and duplicate checks.
function conditionUsesLocal(value: unknown, id: string, fieldId?: string): boolean {
  const leaf = objectValue(value)
  if (leaf.localParameterId === id && (!fieldId || leaf.fieldId === fieldId)) return true
  return [...arrayValue(leaf.all), ...arrayValue(leaf.any)].some(child => conditionUsesLocal(child, id, fieldId))
}

// Check both kinds of dataset filter before allowing a definition to be removed or retyped.
export function datasetUsesLocal(dataset: SceneDataset, id: string): boolean {
  return conditionUsesLocal(dataset.filter, id) || !!dataset.apiInputFilters?.some(
    filter => filter.values?.some(value => value.localParameterId === id))
}

// Match database columns by physical name and API positions by their full path.
// Each match retains the dataset's actual field ID so aliases and repeated tables are independent.
export function localBindingTargets(parameter: SceneLocalParameter, datasets: SceneDataset[], tables: SourceTable[]): DatasetTargets[] {
  return datasets.map(dataset => {
    const table = tables.find(item => item.tableId === dataset.tableId && item.sourceId === dataset.sourceId)
    const api = isAPITable(table)
    const localId = parameter.localParameterId
    const targets = api ? (table?.queryInputs ?? []).map(input => ({
      id: input, group: 'api:' + input, label: queryInputLabel(input),
      bound: !!dataset.apiInputFilters?.find(filter => filter.input === input)?.values.some(value => value.localParameterId === localId),
    })) : (table?.fields ?? []).filter(field => field.type === parameter.type).map(field => ({
      id: field.fieldId, group: 'field:' + (field.columnName || field.alias || field.fieldId),
      label: field.label || field.alias || field.columnName || field.fieldId, bound: conditionUsesLocal(dataset.filter, localId, field.fieldId),
    }))
    return { dataset, api, targets }
  })
}

// Replace equivalent positive literal conditions in place, preserving their AND/OR
// context. Membership keeps working when the author later adds a second subject.
function linkMatchingCondition(condition: JsonObject, fieldId: string, parameter: SceneLocalParameter): JsonObject | undefined {
  const group = Array.isArray(condition.all) ? 'all' : Array.isArray(condition.any) ? 'any' : undefined
  if (group) {
    const children = arrayValue<JsonObject>(condition[group])
    const linked = children.map(child => linkMatchingCondition(child, fieldId, parameter) ?? child)
    return linked.some((item, i) => item !== children[i]) ? { ...condition, [group]: linked } : undefined
  }
  if (condition.fieldId !== fieldId || condition.localParameterId || condition.parameter || condition.rightFieldId) return
  const literals = condition.operator === 'eq' ? [condition.value] : condition.operator === 'in' ? arrayValue(condition.value) : []
  const members = new Set(literals)
  if (members.size && members.size === new Set(parameter.values).size && parameter.values.every(value => members.has(value))) {
    return { fieldId, operator: 'in', localParameterId: parameter.localParameterId }
  }
}

// Extract exact, contiguous fixed members into a reference at their original position.
// Keep unrelated fixed/global members in order, and append when the input has no match.
function linkInputValues(values: SceneDatasetAPIInputValue[], parameter: SceneLocalParameter): SceneDatasetAPIInputValue[] {
  const reference = { localParameterId: parameter.localParameterId }
  const members = values.flatMap(value => {
    if (value.fixed === undefined) return [value]
    const parts = value.fixed.split(',').map(part => part.trim()).filter(Boolean)
    return parts.length ? parts.map(fixed => ({ fixed })) : [value]
  })
  const next: SceneDatasetAPIInputValue[] = []
  let matched = false
  for (let i = 0; i < members.length;) {
    if (parameter.values.length && parameter.values.every((value, offset) =>
      typeof value === 'string' && members[i + offset]?.fixed === value)) {
      next.push(reference)
      i += parameter.values.length
      matched = true
    } else {
      next.push(members[i++])
    }
  }
  return matched ? next : [...values, reference]
}

// Bind only the chosen target. Reuse matching fixed filters and add a new membership
// condition alongside existing groups when this subject has no previous filter.
export function bindLocalTarget(row: DatasetTargets, targetId: string | undefined, parameter: SceneLocalParameter): SceneDataset {
  const dataset = row.dataset
  if (!row.targets.some(target => target.id === targetId && !target.bound) || !targetId) return dataset
  if (row.api) {
    const filters = dataset.apiInputFilters ?? []
    const apiInputFilters = filters.some(filter => filter.input === targetId)
      ? filters.map(filter => filter.input === targetId ? { ...filter, values: linkInputValues(filter.values, parameter) } : filter)
      : [...filters, { input: targetId, values: [{ localParameterId: parameter.localParameterId }] }]
    return { ...dataset, apiInputFilters }
  }
  const clause = { fieldId: targetId, operator: 'in', localParameterId: parameter.localParameterId }
  if (!dataset.filter) return { ...dataset, filter: clause }
  const existing = objectValue(dataset.filter)
  const linked = linkMatchingCondition(existing, targetId, parameter)
  if (linked) return { ...dataset, filter: linked }
  return { ...dataset, filter: { all: [...(Array.isArray(existing.all) ? existing.all : [existing]), clause] } }
}

function stripLocalCondition(value: unknown, id: string): JsonObject | undefined {
  if (!value || typeof value !== 'object') return undefined
  const cond = objectValue(value)
  if (cond.localParameterId === id) return undefined
  const group = Array.isArray(cond.all) ? 'all' : Array.isArray(cond.any) ? 'any' : undefined
  if (!group) return cond
  const kept = arrayValue<unknown>(cond[group]).map(child => stripLocalCondition(child, id)).filter((c): c is JsonObject => c !== undefined)
  if (!kept.length) return undefined
  if (kept.length === 1 && !Array.isArray(kept[0].all) && !Array.isArray(kept[0].any)) return kept[0]
  return { ...cond, [group]: kept }
}

export function unbindLocalParameter(datasets: SceneDataset[], id: string): SceneDataset[] {
  return datasets.map(dataset => {
    if (!datasetUsesLocal(dataset, id)) return dataset
    const nextFilter = dataset.filter ? stripLocalCondition(dataset.filter, id) : undefined
    const nextAPIFilters = dataset.apiInputFilters
      ?.map(filter => ({ ...filter, values: filter.values.filter(v => v.localParameterId !== id) }))
      .filter(filter => filter.values.length > 0)
    return {
      ...dataset,
      filter: nextFilter,
      apiInputFilters: nextAPIFilters?.length ? nextAPIFilters : undefined,
    }
  })
}
