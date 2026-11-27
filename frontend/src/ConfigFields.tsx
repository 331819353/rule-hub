import { GripVertical } from 'lucide-react'
import { useRef, useState } from 'react'
import { admin, arrayValue, collect, textValue, type JsonObject, type Resource, type ResourceType, type Version } from './api'
import { ticketConstraints, versionName } from './templates'
import { SceneAnalysis } from './SceneFields'
import { AddButton, Badge, Button, Empty, ErrorNotice, JsonField, Loading, OrderButtons, RemoveButton, Select, TextArea, TextInput, useLoad } from './ui'

import { ConstraintEditor, ParameterEditor } from './RuleEditor'

type EditProps = { config: JsonObject; change: (value: JsonObject) => void; readOnly: boolean }

function setProperty(object: JsonObject, name: string, value: unknown): JsonObject {
  if (value !== undefined) return { ...object, [name]: value }
  const next = { ...object }
  delete next[name]
  return next
}

export function Property({ config, change, name, label, readOnly, kind, optional }: EditProps & { name: string; label: string; kind?: 'object' | 'array'; optional?: boolean }) {
  return <JsonField key={name} label={label} value={config[name]} readOnly={readOnly} kind={kind} optional={optional}
    onChange={value => change(setProperty(config, name, value))} />
}

function moveItem<T>(items: T[], from: number, to: number): T[] {
  const copy = items.slice()
  if (from === to || from < 0 || to < 0 || from >= copy.length || to >= copy.length) return copy
  const [item] = copy.splice(from, 1)
  copy.splice(to, 0, item)
  return copy
}

export function OverviewFields({ config, change, readOnly, type, code, setCode, isNew }: EditProps & {
  type: ResourceType; code: string; setCode: (code: string) => void; isNew: boolean
}) {
  return <div className="fields">
    <div className="field-grid">
      {type !== 'scenes' && <TextInput label="编码" value={code} readOnly={readOnly || !isNew} required pattern="[a-zA-Z0-9_-]+" autoComplete="off" onChange={event => setCode(event.target.value)} />}
      <TextInput label="名称" value={textValue(config.name)} readOnly={readOnly} required maxLength={120} onChange={event => change({ ...config, name: event.target.value })} />
    </div>
    <TextArea label="业务说明" value={textValue(config.description)} readOnly={readOnly} rows={3} onChange={event => change({ ...config, description: event.target.value })} />
    {type === 'scenes' && <>
      <TextInput label="标签" hint="使用逗号分隔标签" value={arrayValue<string>(config.tags).join(', ')} readOnly={readOnly}
        onChange={event => change({ ...config, tags: event.target.value.split(/[,，]/).map(tag => tag.trimStart()) })}
        onBlur={event => {
          const tags = event.target.value.split(/[,，]/).map(tag => tag.trim()).filter(Boolean)
          if (tags.join(', ') !== arrayValue<string>(config.tags).join(', ')) change({ ...config, tags })
        }} />
      <SceneAnalysis config={config} change={change} readOnly={readOnly} />
    </>}
  </div>
}

export type PublishedResource = { code: string; version: number; config?: JsonObject; status: string }

export async function published(base: string, kind: ResourceType, signal: AbortSignal): Promise<PublishedResource[]> {
  const list = await collect<Resource>(base + '/' + kind, signal)
  return (await Promise.all(list.filter(item => item.currentVersion).map(async item => {
    const path = base + '/' + kind + '/' + encodeURIComponent(item.code) + '/versions'
    const versions = await collect<Version>(path, signal)
    return Promise.all(versions.filter(version => version.status !== 'retired').map(async version => {
      const detail = version.config ? version : await admin<Version>(path + '/' + version.version, { signal })
      return { ...detail, code: item.code }
    }))
  }))).flat()
}

function versionKey(code: string, version: unknown) {
  return code && version ? code + ':' + version : ''
}

export function TopicFields({ config, change, readOnly, base }: EditProps & { base: string }) {
  const result = useLoad(signal => published(base, 'scenes', signal), base + '/scenes/published')
  const versions = result.data ?? []
  const sections = arrayValue<JsonObject>(config.sections)
  const [position, setPosition] = useState('')
  const dragging = useRef<number | null>(null)
  const keys = useRef<string[]>([])
  while (keys.current.length < sections.length) keys.current.push(crypto.randomUUID())

  function move(from: number, to: number) {
    keys.current = moveItem(keys.current, from, to)
    change({ ...config, sections: moveItem(sections, from, to) })
    setPosition((textValue(sections[from]?.title) || '章节') + '已移至第 ' + (to + 1) + ' 位')
  }

  function add() {
    const next = sections.length + 1
    change({ ...config, sections: [...sections, { sectionCode: 'section_' + crypto.randomUUID().slice(0, 8), title: '章节 ' + next, sceneCode: '', sceneVersion: 0 }] })
  }

  function useTicketExamples() {
    const found = ['ticket_list', 'ticket_daily'].map(code => versions.find(version => version.code === code && version.status === 'current')
      ?? versions.find(version => version.code === code))
    if (!found[0] || !found[1]) return
    change({ ...config, sections: found.map((version, index) => ({
      sectionCode: index === 0 ? 'details' : 'daily',
      title: index === 0 ? '工单明细' : '每日工单量',
      sceneCode: version?.code,
      sceneVersion: version?.version,
    })) })
  }

  return <div className="fields">
    <div className="inline-heading"><h3>章节与场景版本</h3>{!readOnly && <AddButton onClick={add}>添加章节</AddButton>}</div>
    <span className="sr-only" role="status">{position}</span>
    {result.loading && <Loading label="正在读取发布场景" />}
    <ErrorNotice error={result.error} retry={result.reload} />
    {sections.length === 0 && (
      <Empty action={!readOnly && ['ticket_list', 'ticket_daily'].every(code => versions.some(version => version.code === code))
        && <Button onClick={useTicketExamples}>添加工单明细和统计</Button>}>
        {versions.length ? '选取已发布的场景版本，按所需顺序编排章节。' : '发布场景后，可在此引用该场景。'}
      </Empty>
    )}
    {sections.map((section, index) => {
      const name = textValue(section.title) || '章节 ' + (index + 1)
      const binding = versionKey(textValue(section.sceneCode), section.sceneVersion)
      const selected = versions.find(version => binding === versionKey(version.code, version.version))
      const update = (value: JsonObject) => change({ ...config, sections: sections.map((item, position) => position === index ? value : item) })
      return <div className="editor-item" key={keys.current[index]}
        onDragOver={event => { if (dragging.current !== null) event.preventDefault() }}
        onDrop={event => {
          event.preventDefault()
          if (dragging.current !== null) move(dragging.current, index)
          dragging.current = null
        }}>
        <div className="inline-heading"><h4>
          {!readOnly && <span className="drag-handle" draggable onDragStart={event => {
            dragging.current = index
            event.dataTransfer.effectAllowed = 'move'
            event.dataTransfer.setData('text/plain', String(index))
          }} onDragEnd={() => { dragging.current = null }} title="拖动调整章节顺序"><GripVertical size={16} aria-hidden="true" /></span>}
          {name}</h4>{!readOnly && <div className="actions">
          <OrderButtons name={name} index={index} length={sections.length} move={move} />
          <RemoveButton name={'移除' + name} onClick={() => {
            keys.current.splice(index, 1)
            change({ ...config, sections: sections.filter((_, position) => position !== index) })
          }} />
        </div>}</div>
        <div className="field-grid">
          <TextInput label="章节编码" required value={textValue(section.sectionCode)} readOnly={readOnly} onChange={event => update({ ...section, sectionCode: event.target.value })} />
          <TextInput label="章节标题" required value={textValue(section.title)} readOnly={readOnly} onChange={event => update({ ...section, title: event.target.value })} />
        </div>
        <Select label="场景发布版本" required value={binding} disabled={readOnly} onChange={event => {
          const version = versions.find(item => versionKey(item.code, item.version) === event.target.value)
          update({ ...section, sceneCode: version?.code ?? '', sceneVersion: version?.version ?? 0 })
        }}>
          <option value="">选择场景发布版本</option>
          {binding && !selected && <option value={binding}>{binding}（当前不可选）</option>}
          {versions.map(version => <option value={versionKey(version.code, version.version)} key={versionKey(version.code, version.version)}>{versionName(version.code, version.config)} · v{version.version}</option>)}
        </Select>
        {selected && <p className="muted">参数映射 {arrayValue<JsonObject>(selected.config?.parameterBindings).map(parameter => textValue(parameter.name) + ' → ' + textValue(parameter.fieldId)).join(' / ') || '无'}</p>}
      </div>
    })}
  </div>
}

function scenePublicRules(config?: JsonObject) {
  return ['logicRules', 'styleRules', 'agentLogicRules', 'agentStyleRules'].flatMap(key => arrayValue<JsonObject>(config?.[key]))
}

export function ServiceFields({ config, change, readOnly, base, type }: EditProps & { base: string; type: 'rule-services' | 'data-services' }) {
  const rule = type === 'rule-services'
  const versions = useLoad(signal => published(base, rule ? 'scenes' : 'topics', signal), base + '/' + type + '/targets')
  const scenes = useLoad(signal => rule ? Promise.resolve([]) : published(base, 'scenes', signal), base + '/' + type + '/scenes')
  const targets = versions.data ?? []
  const ruleScenes = arrayValue<JsonObject>(config.scenes)
  const dataSections = arrayValue<JsonObject>(config.sections)
  const topicKey = versionKey(textValue(config.topicCode), config.topicVersion)
  const selectedTopic = targets.find(item => versionKey(item.code, item.version) === topicKey)

  function parameters(configs: (JsonObject | undefined)[]) {
    const map = new Map<string, JsonObject>()
    for (const config of configs) {
      for (const binding of arrayValue<JsonObject>(config?.parameterBindings)) {
        const { fieldId, operator, transform, ...param } = binding
        void fieldId
        void operator
        void transform
        map.set(textValue(param.name), param)
      }
    }
    return [...map.values()]
  }

  function fill(topic: PublishedResource) {
    const sections = arrayValue<JsonObject>(topic.config?.sections)
    const sectionScenes = sections.map(section => scenes.data?.find(scene => scene.code === section.sceneCode && scene.version === section.sceneVersion)?.config)
    const parametersFromScenes = parameters(sectionScenes)
    const ticketDates = ['startDate', 'endDateExclusive'].every(name => parametersFromScenes.some(parameter => parameter.name === name))
    change({
      ...config,
      topicCode: topic.code,
      topicVersion: topic.version,
      parameters: parametersFromScenes,
      ...(ticketDates ? { parameterConstraints: ticketConstraints } : {}),
      sections: sections.map((section, index) => ({
        sectionCode: section.sectionCode,
        publicFieldIds: arrayValue<JsonObject>(sectionScenes[index]?.columns).filter(column => column.visible === true).map(column => column.fieldId),
      })),
    })
  }

  function updateRuleScene(index: number, version?: PublishedResource) {
    const next = ruleScenes.map((item, position) => {
      if (index !== position) return item
      const matchingRules = scenePublicRules(version?.config)
      return { sceneCode: version?.code || '', sceneVersion: version?.version || 0, publicRuleIds: matchingRules.filter(item => item.enabled === true).map(item => item.ruleId) }
    })
    const boundConfigs = next.map(item => targets.find(target => target.code === item.sceneCode && target.version === item.sceneVersion)?.config)
    const clauses = arrayValue<JsonObject>(version?.config?.parameterConstraints)
    change({ ...config, scenes: next, parameters: parameters(boundConfigs), ...(clauses.length ? { parameterConstraints: clauses } : {}) })
  }

  return <div className="fields">
    {(versions.loading || scenes.loading) && <Loading label="正在读取可用发布版本" />}
    <ErrorNotice error={versions.error} retry={versions.reload} />
    <ErrorNotice error={scenes.error} retry={scenes.reload} />
    {rule ? <>
      <div className="inline-heading"><h3>公开场景和规则</h3>{!readOnly && <AddButton onClick={() => change({
        ...config, scenes: [...ruleScenes, { sceneCode: '', sceneVersion: 0, publicRuleIds: [] }],
      })}>添加场景</AddButton>}</div>
      {ruleScenes.length === 0 && <p className="muted">添加已发布场景，选取允许对外读取的规则。</p>}
      {ruleScenes.map((scene, index) => {
        const key = versionKey(textValue(scene.sceneCode), scene.sceneVersion)
        const selected = targets.find(item => key === versionKey(item.code, item.version))
        const selectableRules = scenePublicRules(selected?.config)
        const allowed = arrayValue<string>(scene.publicRuleIds)
        return <div className="editor-item" key={index}>
          <div className="inline-heading"><h4>{textValue(scene.sceneCode) || '待选择场景'}</h4>{!readOnly && <RemoveButton name="移除场景" onClick={() => change({ ...config, scenes: ruleScenes.filter((_, position) => position !== index) })} />}</div>
          <Select label="场景版本" value={key} disabled={readOnly} onChange={event => updateRuleScene(index, targets.find(item => versionKey(item.code, item.version) === event.target.value))}>
            <option value="">选择场景版本</option>
            {key && !selected && <option value={key}>{key}（当前不可选）</option>}
            {targets.map(target => <option value={versionKey(target.code, target.version)} key={versionKey(target.code, target.version)}>{versionName(target.code, target.config)} · v{target.version}</option>)}
          </Select>
          {selectableRules.filter(item => item.enabled === true).map(item => {
            const id = textValue(item.ruleId)
            return <label className="check" key={id}><input type="checkbox" disabled={readOnly} checked={allowed.includes(id)} onChange={event => change({
              ...config,
              scenes: ruleScenes.map((binding, position) => position === index ? {
                ...binding, publicRuleIds: event.target.checked ? [...allowed, id] : allowed.filter(value => value !== id),
              } : binding),
            })} />{textValue(item.name) || id}</label>
          })}
        </div>
      })}
    </> : <>
      <Select label="主题发布版本" value={topicKey} disabled={readOnly || scenes.loading} onChange={event => {
        const topic = targets.find(item => versionKey(item.code, item.version) === event.target.value)
        if (topic) fill(topic)
        else change({ ...config, topicCode: '', topicVersion: 0, sections: [] })
      }}>
        <option value="">选择主题发布版本</option>
        {topicKey && !selectedTopic && <option value={topicKey}>{topicKey}（当前不可选）</option>}
        {targets.map(target => <option value={versionKey(target.code, target.version)} key={versionKey(target.code, target.version)}>{versionName(target.code, target.config)} · v{target.version}</option>)}
      </Select>
      {dataSections.map((section, index) => {
        const binding = arrayValue<JsonObject>(selectedTopic?.config?.sections).find(item => item.sectionCode === section.sectionCode)
        const scene = scenes.data?.find(item => item.code === binding?.sceneCode && item.version === binding?.sceneVersion)
        const columns = arrayValue<JsonObject>(scene?.config?.columns).filter(column => column.visible === true)
        const ids = arrayValue<string>(section.publicFieldIds)
        return <div className="editor-item" key={textValue(section.sectionCode) || index}>
          <h4>{textValue(binding?.title) || textValue(section.sectionCode)}</h4>
          {columns.length ? columns.map(column => {
            const id = textValue(column.fieldId)
            return <label className="check" key={id}><input type="checkbox" disabled={readOnly} checked={ids.includes(id)} onChange={event => change({
              ...config,
              sections: dataSections.map((item, position) => position === index ? {
                ...item, publicFieldIds: event.target.checked ? [...ids, id] : ids.filter(value => value !== id),
              } : item),
            })} />{textValue(column.label) || id}</label>
          }) : <p className="muted">{ids.join('、') || '暂无可公开的列。'}</p>}
        </div>
      })}
    </>}
    <ParameterEditor value={config.parameters} readOnly={readOnly} scopeKey={type === 'rule-services' ? 'sceneCodes' : 'sectionCodes'}
      change={parameters => change({ ...config, parameters })} />
    <ConstraintEditor value={config.parameterConstraints} parameters={arrayValue<JsonObject>(config.parameters)} readOnly={readOnly}
      change={parameterConstraints => change({ ...config, parameterConstraints })} />
  </div>
}
