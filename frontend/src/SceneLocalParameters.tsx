import { useEffect, useId, useRef, useState } from 'react'
import { type SourceTable } from './api'
import { dataTypes, TypedValue } from './RuleEditor'
import type { SceneDataset } from './SceneFields'
import { bindLocalTarget, datasetUsesLocal, localBindingTargets, type SceneLocalParameter } from './localParameters'
import { AddButton, Button, Card, RemoveButton, Select, TextInput } from './ui'

type DatasetScope = { datasets: SceneDataset[]; tables: SourceTable[]; names: Map<string, string> }

// Select a common target once, then allow exceptions or different target names per dataset.
// Nothing is written to the draft until the author applies the displayed choices.
function LocalBindingDialog({ parameter, datasets, tables, names, apply, close }: DatasetScope & {
  parameter: SceneLocalParameter; apply: (datasets: SceneDataset[]) => void; close: () => void
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const heading = useId()
  const [selected, setSelected] = useState<Record<string, string>>({})
  const rows = localBindingTargets(parameter, datasets, tables)
  const groups = new Map<string, { label: string; count: number }>()
  for (const row of rows) {
    for (const target of row.targets.filter(target => !target.bound)) {
      const label = (row.api ? 'API 入参 · ' : '字段 · ') + target.label
      groups.set(target.group, { label, count: (groups.get(target.group)?.count ?? 0) + 1 })
    }
  }
  const count = rows.filter(({ dataset, targets }) => targets.some(t => !t.bound && t.id === selected[dataset.datasetId])).length
  useEffect(() => { dialog.current?.showModal() }, [])

  // Fill matching datasets together, retaining any other explicit selections in the dialog.
  function chooseGroup(group: string) {
    const next = { ...selected }
    for (const { dataset, targets } of rows) {
      const match = targets.find(target => target.group === group && !target.bound)
      if (match) next[dataset.datasetId] = match.id
    }
    setSelected(next)
  }

  return <dialog className="dialog" ref={dialog} aria-labelledby={heading} onClose={close}>
    <h2 id={heading}>批量绑定「{parameter.name || '局部参数'}」</h2>
    <Select label="批量选择同名字段或 API 入参" value="" onChange={event => chooseGroup(event.target.value)}>
      <option value="">选择要填入的目标</option>
      {[...groups].map(([id, group]) => <option key={id} value={id}>{group.label}（{group.count} 个数据集）</option>)}
    </Select>
    <p>可逐项调整或跳过。相同的固定取值会转为局部参数引用。其余数据库字段追加“在列表中”条件，API 入参追加取值。</p>
    <div className="fields">{rows.map(({ dataset, targets }) => <Select key={dataset.datasetId}
      label={names.get(dataset.datasetId) || dataset.datasetId} value={selected[dataset.datasetId] ?? ''}
      disabled={!targets.some(target => !target.bound)}
      onChange={event => setSelected({ ...selected, [dataset.datasetId]: event.target.value })}>
      <option value="">{targets.length ? '跳过此数据集' : '没有匹配类型的字段或可用入参'}</option>
      {targets.map(target => <option key={target.id} value={target.id} disabled={target.bound}>
        {target.label}{target.bound && '（已绑定）'}
      </option>)}
    </Select>)}</div>
    <div className="dialog-actions">
      <Button onClick={() => dialog.current?.close()}>取消</Button>
      <Button primary disabled={!count} onClick={() => {
        apply(rows.map(row => bindLocalTarget(row, selected[row.dataset.datasetId], parameter)))
        dialog.current?.close()
      }}>绑定到 {count} 个数据集</Button>
    </div>
  </dialog>
}

// Maintain definitions in the unit document and protect IDs already referenced by filters.
// Changing a value updates all referencing cards without rewriting their bindings.
export function SceneLocalParameters({ parameters, change, bind, readOnly, ...scope }: DatasetScope & {
  parameters: SceneLocalParameter[]; change: (values: SceneLocalParameter[]) => void
  bind: (datasets: SceneDataset[]) => void; readOnly: boolean
}) {
  const [editing, setEditing] = useState<string>()
  const active = parameters.find(parameter => parameter.localParameterId === editing)

  // Replace just the edited properties, preserving the parameter ID and every other definition.
  function patch(id: string, fields: Partial<SceneLocalParameter>) {
    change(parameters.map(parameter => parameter.localParameterId === id ? { ...parameter, ...fields } : parameter))
  }

  return <Card title="局部参数" subtitle="在此设置本分析单元共用的科目等取值，可一次绑定到多个数据集。"
    actions={!readOnly && <AddButton onClick={() => change([...parameters, {
      localParameterId: 'local_' + crypto.randomUUID(), name: '', type: 'string', values: [''],
    }])}>添加局部参数</AddButton>}>
    {!!parameters.length && <div className="adaptive-grid local-parameter-grid">{parameters.map((parameter, index) => {
      const id = parameter.localParameterId
      const used = scope.datasets.filter(dataset => datasetUsesLocal(dataset, id))
      const title = parameter.name || '局部参数 ' + (index + 1)
      return <section className="editor-item fields" key={id} aria-label={title}>
        <div className="inline-heading"><h3>{title}</h3>
          {!readOnly && !used.length && <RemoveButton name={'删除局部参数 ' + title}
            onClick={() => change(parameters.filter(item => item.localParameterId !== id))} />}
        </div>
        <div className="field-grid">
          <TextInput label="参数名称" value={parameter.name} readOnly={readOnly} placeholder="例如：科目"
            required onChange={event => patch(id, { name: event.target.value })} />
          <Select label="取值类型" value={parameter.type} disabled={readOnly || used.length > 0}
            onChange={event => patch(id, { type: event.target.value, values: [undefined] })}>
            {dataTypes.filter(([type]) => type !== 'stringList').map(([type, label]) => <option key={type} value={type}>{label}</option>)}
          </Select>
        </div>
        {parameter.values.map((value, i) => <div className="inline-field-actions" key={i}>
          <TypedValue label={'取值 ' + (i + 1)} type={parameter.type} value={value} readOnly={readOnly}
            change={next => patch(id, { values: parameter.values.map((item, n) => n === i ? next : item) })} />
          {!readOnly && parameter.values.length > 1 && <RemoveButton name={'移除取值 ' + (i + 1)}
            onClick={() => patch(id, { values: parameter.values.filter((_, n) => n !== i) })} />}
        </div>)}
        {!readOnly && <div className="control-row">
          <AddButton onClick={() => patch(id, { values: [...parameter.values, undefined] })}>添加取值</AddButton>
          <Button disabled={!scope.datasets.length} onClick={() => setEditing(id)}>批量绑定</Button>
        </div>}
        <small className="muted">{used.length
          ? '已绑定 ' + used.length + ' 个数据集 · ' + used.map(dataset => scope.names.get(dataset.datasetId)).join('、')
          : '尚未绑定数据集'}</small>
      </section>
    })}</div>}
    {active && !readOnly && <LocalBindingDialog {...scope} parameter={active} apply={bind} close={() => setEditing(undefined)} />}
  </Card>
}
