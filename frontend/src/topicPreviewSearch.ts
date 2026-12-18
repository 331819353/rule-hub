import { arrayValue, textValue, type JsonObject } from './api'
import type { PublishedResource } from './ConfigFields'
import { datasetAPIParameterIds, sceneDatasets } from './SceneFields'
import { parameterAssetDefault, parameterDeclaration, topicParameterSelections, unitParameterBindings, type ParameterAsset, type UnitParameterTarget } from './parameterAssetConfig'
import { scenePreviewDataset } from './Preview'
import { topicUnitVersion } from './topicUnits'

export function topicDraftSearchConfig(config: JsonObject) {
  const draft = { ...config }
  const manual = arrayValue<JsonObject>(draft.searchParameters).filter(parameter => !parameter.parameterId)
  delete draft.compiledTopicPlan
  // 结论统一为深度分析，旧草稿的生成方式与预算在保存时一并更新。
  draft.executionMode = 'deep'
  delete draft.executionBudget
  delete draft.executionUSD
  // 从发布快照恢复为草稿时仅保留单元引用，发布时由服务端重新核对规则版本。
  if (Array.isArray(draft.sections)) {
    draft.sections = arrayValue<JsonObject>(draft.sections).map(({ boundRule: _boundRule, ...unit }) => unit)
  }
  delete draft.automaticSearch
  delete draft.datasetInputsResolved
  if (manual.length) draft.searchParameters = manual
  else delete draft.searchParameters
  return draft
}

export function topicPreviewSearchConfig(config: JsonObject) {
  const draft = topicDraftSearchConfig(config)
  delete draft.outputs
  return draft
}

export function topicPreviewDefinitions(config: JsonObject, assets: ParameterAsset[], versions: PublishedResource[]) {
  // 单元版本中的规则和加工数据集都可能声明仅用于算子的参数。
  const required = new Map<string, boolean>()
  const units = arrayValue<JsonObject>(config.sections).map(section => {
    const unit = topicUnitVersion(versions, section)
    for(const [id,needed] of Object.entries(unit?.chainParameters ?? {})) required.set(id,needed||!!required.get(id))
    return unit?.config
  })
  const bindings = new Map<string, UnitParameterTarget[]>()
  for(const id of required.keys()) bindings.set(id,[])
  for (const unit of units) {
    for (const declaration of unitParameterBindings(unit)) {
      if (declaration.bindings?.length) {
        bindings.set(declaration.parameterId, [...(bindings.get(declaration.parameterId) ?? []), ...declaration.bindings])
      }
    }
    // Dataset inputs use the asset's declared shape. Keep any field bindings
    // already collected for the same asset when building the preview controls.
    for (const dataset of sceneDatasets(unit)) {
      for (const id of datasetAPIParameterIds(dataset)) {
        if (!bindings.has(id)) bindings.set(id, [])
      }
    }
  }

  const manual = arrayValue<JsonObject>(config.searchParameters).filter(parameter => !parameter.parameterId)
  const selected = topicParameterSelections(config)
  const automatic = manual.length === 0 && selected.length === 0
  const selections = automatic ? [...bindings.keys()].map(parameterId => ({ parameterId, required: false })) : selected
  const assetsById = new Map(assets.map(asset => [asset.parameterId, asset]))
  const unified = selections.flatMap(selection => {
    const asset = assetsById.get(selection.parameterId)
    if(!asset)return []
    const declaration = parameterDeclaration(asset, { ...selection, required: required.get(asset.parameterId) ?? false }, bindings.get(asset.parameterId))
    // 算子默认值以已发布契约为准，不把参数库的当前值当作用户显式输入。
    if(required.has(asset.parameterId))delete declaration.default
    return [declaration]
  })
  const assetsUnavailable = unified.length !== selections.length

  if (!automatic) return { assetsUnavailable, definitions: [...manual.map<JsonObject>(parameter => ({
    ...parameter,
    required: false,
    label: textValue(parameter.description) || parameter.name,
    inputFormat: parameter.type === 'date' ? textValue(parameter.inputFormat) || 'YYYYMMDD' : undefined,
  })), ...unified] }

  const inherited = new Map<string, JsonObject>()
  for (const unit of units) {
    for (const parameter of scenePreviewDataset(unit).declarations) {
      const name = textValue(parameter.name)
      if (!inherited.has(name)) inherited.set(name, parameter)
    }
  }
  const unmatched = unified.filter(parameter => {
    const legacy = inherited.get(textValue(parameter.name))
    return !legacy || legacy.type !== parameter.type || parameter.shape === 'list' || parameter.shape === 'range'
  })
  const shared = new Map(unified.map(parameter => [textValue(parameter.name), parameter]))
  const definitions = [...inherited.entries()].map<JsonObject>(([name, parameter]) => ({
    ...parameter,
    required: false,
    label: shared.get(name)?.label || name,
    inputFormat: parameter.type === 'date' ? 'YYYY-MM-DD' : undefined,
    ...parameterAssetDefault(assetsById.get(textValue(shared.get(name)?.parameterId))),
  }))
  return { assetsUnavailable, definitions: [...definitions, ...unmatched] }
}
