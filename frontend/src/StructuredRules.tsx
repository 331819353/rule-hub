import { useState } from 'react'
import { arrayValue, objectValue, textValue, type Field, type JsonObject, type SourceTable } from './api'
import { ActionEditor, ColumnEditor, ConditionEditor, DerivedFieldEditor } from './RuleEditor'
import { datasetAlias, sceneDatasetNames, sceneDatasets, withSceneDatasets, type SceneEditProps } from './SceneFields'
import { AddButton, OrderButtons, RemoveButton, Select, TextInput } from './ui'

/**
 * 单元是否仍保存着旧的结构化条件、样式、派生字段或隐藏列。这些设置会影响取数，
 * 因此旧单元须能看到并清除；没有时不再提供入口，过滤、计算与输出字段都在规则配置中完成。
 */
export function hasLegacyRules(config: JsonObject) {
  return [config, ...arrayValue<JsonObject>(config.datasets)].some(item =>
    ['logicRules', 'styleRules', 'derivedFields'].some(key => arrayValue(item[key]).length > 0) ||
    arrayValue<JsonObject>(item.columns).some(column => column.visible === false))
}

/** 旧单元中结构化条件、派生字段与展示列的编辑面板。 */
export function StructuredRules({ config, change, readOnly, tables }: SceneEditProps & { tables?: SourceTable[] }) {
  const allDatasets = sceneDatasets(config, tables)
  const configuredDatasets = allDatasets.filter(ds => {
    const t = tables?.find(item => item.tableId === ds.tableId)
    return Boolean(t?.fields?.length)
  })
  const [selectedDatasetId, setSelectedDatasetId] = useState('')
  if (!configuredDatasets.length) return null

  const activeDataset = configuredDatasets.find(ds => ds.datasetId === selectedDatasetId) ?? configuredDatasets[0]
  const activeIndex = allDatasets.findIndex(ds => ds.datasetId === activeDataset.datasetId)
  const table = tables?.find(item => item.tableId === activeDataset.tableId)
  if (!table?.fields?.length) return null

  const datasetNames = sceneDatasetNames(allDatasets, tables)
  const scope = objectValue(config.dataScope)
  const hasPerDatasetRules = Boolean(
    activeDataset.derivedFields?.length || activeDataset.columns?.length || activeDataset.logicRules?.length || activeDataset.styleRules?.length,
  )
  const inheritsLegacyTopLevel = !hasPerDatasetRules && scope.tableId === table.tableId

  const physical = table.fields
  const derived = hasPerDatasetRules
    ? arrayValue<Field & { allowedValues?: unknown[] }>(activeDataset.derivedFields)
    : inheritsLegacyTopLevel
      ? arrayValue<Field & { allowedValues?: unknown[] }>(config.derivedFields)
      : []
  const fields = [...physical, ...derived]
  const columns = activeDataset.columns?.length
    ? arrayValue<JsonObject>(activeDataset.columns)
    : inheritsLegacyTopLevel && arrayValue<JsonObject>(config.columns).length
      ? arrayValue<JsonObject>(config.columns)
      : physical.map(field => ({ fieldId: field.fieldId, label: field.alias || field.fieldId, visible: true }))
  const rawLogicRules = hasPerDatasetRules ? activeDataset.logicRules : inheritsLegacyTopLevel ? config.logicRules : []
  const rawStyleRules = hasPerDatasetRules ? activeDataset.styleRules : inheritsLegacyTopLevel ? config.styleRules : []

  function patch(updates: JsonObject) {
    if (Array.isArray(config.datasets) && activeIndex >= 0) {
      const updatedDataset = {
        ...activeDataset,
        derivedFields: derived as unknown as JsonObject[],
        columns,
        logicRules: arrayValue<JsonObject>(rawLogicRules),
        styleRules: arrayValue<JsonObject>(rawStyleRules),
        ...updates,
      }
      const nextDatasets = allDatasets.map((ds, idx) => idx === activeIndex ? updatedDataset : ds)
      const nextConfig = withSceneDatasets(config, nextDatasets)
      if (activeIndex === 0 && (!scope.tableId || scope.tableId === table!.tableId)) {
        change({
          ...nextConfig,
          dataScope: { ...scope, tableId: table!.tableId },
          derivedFields: updatedDataset.derivedFields,
          columns: updatedDataset.columns,
          logicRules: updatedDataset.logicRules,
          styleRules: updatedDataset.styleRules,
        })
      } else {
        change(nextConfig)
      }
      return
    }
    change({ ...config, dataScope: { ...scope, tableId: table!.tableId }, columns, ...updates })
  }

  return <details className="card rule-flow-disclosure"><summary>结构化条件、派生字段与展示列</summary>
    <div className="fields rule-disclosure-content">
      {configuredDatasets.length > 1 ? <div className="field-grid">
        <Select label="目标数据集" value={activeDataset.datasetId} onChange={event => setSelectedDatasetId(event.target.value)}>
          {configuredDatasets.map(ds => {
            const count = (ds.logicRules?.length ?? 0) + (ds.styleRules?.length ?? 0) + (ds.derivedFields?.length ?? 0)
            return <option key={ds.datasetId} value={ds.datasetId}>
              {datasetNames.get(ds.datasetId) || datasetAlias(ds) || ds.datasetId}{count > 0 ? `（已配 ${count} 项）` : ''}
            </option>
          })}
        </Select>
      </div> : <p className="muted">以下结构化条件、派生字段与展示列作用于数据集「{datasetAlias(activeDataset) || table.name || table.tableId}」。</p>}
      <DerivedFieldEditor value={derived} change={derivedFields => patch({ derivedFields })} readOnly={readOnly} />
      {(['logicRules', 'styleRules'] as const).map(key => {
        const style = key === 'styleRules'
        const label = style ? '结构化样式' : '结构化逻辑'
        const sourceRules = style ? rawStyleRules : rawLogicRules
        const rules = [...arrayValue<JsonObject>(sourceRules)].sort((a, b) => Number(a.order) - Number(b.order))
        const replace = (items: JsonObject[]) => patch({ [key]: items.map((rule, i) => ({ ...rule, order: i + 1 })) })
        return <section className="fields" key={key}>
          <div className="inline-heading"><h3>{label}</h3>{!readOnly && <AddButton onClick={() => replace([...rules, {
            ruleId: 'rule_' + crypto.randomUUID().slice(0, 12), name: label + ' ' + (rules.length + 1), enabled: true,
            condition: { fieldId: physical[0].fieldId, operator: 'isNull' }, action: style ? { type: 'setRowStyle', style: { highlight: 'warning' } } : { type: 'dropRow' },
          }])}>添加{label}</AddButton>}</div>
          {rules.map((rule, i) => {
            const edit = (updates: JsonObject) => replace(rules.map((item, n) => n === i ? { ...item, ...updates } : item))
            return <div className="editor-item" key={textValue(rule.ruleId)}>
              <div className="control-row editor-rule-toolbar">
                <TextInput label="规则名称" value={textValue(rule.name)} readOnly={readOnly} onChange={e => edit({ name: e.target.value })} />
                <label className="check"><input type="checkbox" checked={rule.enabled === true} disabled={readOnly}
                  onChange={e => edit({ enabled: e.target.checked })} />启用</label>
                {!readOnly && <><OrderButtons name={textValue(rule.name)} index={i} length={rules.length} move={(from, to) => {
                  const next = [...rules]
                  next.splice(to, 0, ...next.splice(from, 1))
                  replace(next)
                }} /><RemoveButton name={'删除' + textValue(rule.name)} onClick={() => replace(rules.filter((_, n) => n !== i))} /></>}
              </div>
              <ConditionEditor fields={fields} bindings={[]} allowParameter={false} readOnly={readOnly} value={rule.condition}
                connectorType={table.connectorType} change={condition => edit({ condition })} />
              <ActionEditor style={style} fields={fields} derived={derived} value={rule.action}
                change={action => edit({ action })} readOnly={readOnly} />
            </div>
          })}
        </section>
      })}
      <details className="rule-flow-disclosure"><summary>展示列（已显示 {columns.filter(c => c.visible === true).length}/{columns.length}）</summary>
        <div className="rule-disclosure-content">
          <ColumnEditor fields={fields} value={columns} change={nextCols => patch({ columns: nextCols })} readOnly={readOnly} />
        </div>
      </details>
    </div>
  </details>
}
