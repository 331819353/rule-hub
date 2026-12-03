import { arrayValue, objectValue, textValue, type Field, type JsonObject, type SourceTable } from './api'
import { ActionEditor, ColumnEditor, ConditionEditor, DerivedFieldEditor } from './RuleEditor'
import { datasetAlias, sceneDatasets, type SceneEditProps } from './SceneFields'
import { AddButton, Guidance, OrderButtons, RemoveButton, TextInput } from './ui'

export function StructuredRules({ config, change, readOnly, tables }: SceneEditProps & { tables?: SourceTable[] }) {
  const first = sceneDatasets(config, tables)[0]
  const table = tables?.find(item => item.tableId === first?.tableId)
  if (!table?.fields?.length) return null
  const scope = objectValue(config.dataScope)
  if (scope.tableId && scope.tableId !== table.tableId) {
    return <Guidance>原有结构化规则绑定了另一张表。将对应结果表设为首个数据集后可编辑。</Guidance>
  }
  const physical = table.fields
  const derived = arrayValue<Field & { allowedValues?: unknown[] }>(config.derivedFields)
  const fields = [...physical, ...derived]
  const columns = scope.tableId ? arrayValue<JsonObject>(config.columns)
    : physical.map(field => ({ fieldId: field.fieldId, label: field.alias || field.fieldId, visible: true }))
  const patch = (updates: JsonObject) => change({ ...config, dataScope: { ...scope, tableId: table.tableId }, columns, ...updates })
  return <details className="card rule-flow-disclosure"><summary>结构化条件与派生字段</summary>
    <div className="fields rule-disclosure-content">
      <p className="muted">以下设置作用于首个数据集「{datasetAlias(first) || table.name || table.tableId}」。逻辑规则按顺序执行，随后应用样式规则。</p>
      <DerivedFieldEditor value={derived} change={derivedFields => patch({ derivedFields })} readOnly={readOnly} />
      {(['logicRules', 'styleRules'] as const).map(key => {
        const style = key === 'styleRules'
        const label = style ? '结构化样式' : '结构化逻辑'
        const rules = [...arrayValue<JsonObject>(config[key])].sort((a, b) => Number(a.order) - Number(b.order))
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
      <details className="rule-flow-disclosure"><summary>展示列（{columns.length}）</summary><div className="rule-disclosure-content"><ColumnEditor fields={fields} value={columns} change={columns => patch({ columns })} readOnly={readOnly} /></div></details>
    </div>
  </details>
}
