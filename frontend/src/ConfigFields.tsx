import { X } from 'lucide-react'
import { useState } from 'react'
import { admin, arrayValue, collect, textValue, type JsonObject, type Resource, type ResourceType, type ServiceType, type Version } from './api'
import { ticketConstraints, versionName } from './templates'
import { SceneAnalysis } from './SceneFields'
import { topicUnitVersion } from './topicUnits'
import { Badge, ErrorNotice, JsonField, Loading, Select, TextArea, TextInput, useLoad } from './ui'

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

function SceneTagsField({ tags, readOnly, onChange }: { tags: string[]; readOnly: boolean; onChange: (tags: string[]) => void }) {
  const [draft, setDraft] = useState('')
  const cleaned = tags.map(tag => tag.trim()).filter(Boolean)

  function commitTokens(raw: string) {
    const incoming = raw.split(/[,，]/).map(tag => tag.trim()).filter(Boolean)
    if (!incoming.length) return
    const next = [...cleaned]
    for (const token of incoming) {
      if (!next.includes(token)) next.push(token)
    }
    onChange(next)
    setDraft('')
  }

  return <div className="fields" style={{ gap: 'var(--space-2)' }}>
    <TextInput label="标签" hint="输入后按回车或逗号添加标签胶囊" value={draft} readOnly={readOnly}
      placeholder={cleaned.length ? '继续添加标签…' : '例如：售后, 经营月报'}
      onChange={event => {
        const value = event.target.value
        if (/[,，]/.test(value)) commitTokens(value)
        else setDraft(value)
      }}
      onKeyDown={event => {
        if (event.key === 'Enter' && draft.trim()) {
          event.preventDefault()
          commitTokens(draft)
        } else if (event.key === 'Backspace' && !draft && cleaned.length > 0 && !readOnly) {
          onChange(cleaned.slice(0, -1))
        }
      }}
      onBlur={() => { if (draft.trim()) commitTokens(draft) }} />
    {cleaned.length > 0 && <div className="field-legend" aria-label="已添加标签">
      {cleaned.map(tag => <Badge key={tag}>
        <span>{tag}</span>
        {!readOnly && <button type="button" className="tag-remove" title="移除标签" aria-label={`移除标签 ${tag}`}
          onClick={() => onChange(cleaned.filter(item => item !== tag))}><X size={16} aria-hidden /></button>}
      </Badge>)}
    </div>}
  </div>
}

export function OverviewFields({ config, change, readOnly, type, code, setCode, isNew }: EditProps & {
  type: ResourceType; code: string; setCode: (code: string) => void; isNew: boolean
}) {
  return <div className="fields">
    <div className="adaptive-grid resource-identity">
      <TextInput label={type === 'scenes' && isNew ? '编码（选填）' : '编码'} value={code} readOnly={readOnly || !isNew}
        required={type !== 'scenes'} pattern="[a-zA-Z0-9_\-]+" autoComplete="off"
        placeholder={type === 'scenes' && isNew ? '留空自动生成，如 ticket_daily_ops' : undefined}
        hint={type === 'scenes' && isNew ? '支持字母、数字、下划线与连字符；创建后不可更改。' : undefined}
        onChange={event => setCode(event.target.value)} />
      <TextInput label="名称" value={textValue(config.name)} readOnly={readOnly} required maxLength={120} onChange={event => change({ ...config, name: event.target.value })} />
      {type === 'scenes' && <SceneTagsField tags={arrayValue<string>(config.tags)} readOnly={readOnly}
        onChange={tags => change({ ...config, tags })} />}
    </div>
    <TextArea label="业务说明" value={textValue(config.description)} readOnly={readOnly} rows={3} onChange={event => change({ ...config, description: event.target.value })} />
    {type === 'scenes' && <SceneAnalysis config={config} change={change} readOnly={readOnly} />}
  </div>
}

export type PublishedResource = Version & { kind: ResourceType; code: string; disabled?: boolean }

export async function published(base: string, kind: ResourceType, signal: AbortSignal): Promise<PublishedResource[]> {
  const list = await collect<Resource>(base + '/' + kind, signal)
  return (await Promise.all(list.filter(item => item.currentVersion).map(async item => {
    const path = base + '/' + kind + '/' + encodeURIComponent(item.code) + '/versions'
    const versions = await collect<Version>(path, signal)
    return Promise.all(versions.filter(version => version.status !== 'retired').map(async version => {
      const detail = version.config ? version : await admin<Version>(path + '/' + version.version, { signal })
      // 停用资源仍保留当前版本供旧引用回显。新增引用时还需检查资源本身的状态。
      return { ...detail, kind, code: item.code, disabled: item.status === 'disabled' }
    }))
  }))).flat()
}

function versionKey(code: string, version: unknown) {
  return code && version ? code + ':' + version : ''
}

export function ServiceFields({ config, change, readOnly, base, type }: EditProps & { base: string; type: ServiceType }) {
  const versions = useLoad(signal => published(base, 'topics', signal), base + '/' + type + '/targets')
  const scenes = useLoad(signal => Promise.all([
    published(base, 'rule-configurations', signal), published(base, 'scenes', signal),
  ]).then(groups => groups.flat()), base + '/' + type + '/scenes')
  const targets = versions.data ?? []
  const dataSections = arrayValue<JsonObject>(config.sections)
  const topicKey = versionKey(textValue(config.topicCode), config.topicFollowCurrent ? 'current' : config.topicVersion)
  const selectedTopic = targets.find(item => versionKey(item.code, item.version) === topicKey ||
    item.status === 'current' && versionKey(item.code, 'current') === topicKey)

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

  function fill(topic: PublishedResource, followCurrent: boolean) {
    const sections = arrayValue<JsonObject>(topic.config?.sections)
    const sectionScenes = sections.map(section => topicUnitVersion(scenes.data ?? [], section))
    const parametersFromScenes = parameters(sectionScenes.map(scene => scene?.config))
    const ticketDates = ['startDate', 'endDateExclusive'].every(name => parametersFromScenes.some(parameter => parameter.name === name))
    change({
      ...config,
      topicCode: topic.code,
      topicVersion: topic.version,
      topicFollowCurrent: followCurrent,
      parameters: parametersFromScenes,
      ...(ticketDates ? { parameterConstraints: ticketConstraints } : {}),
      sections: sections.map(section => {
        const prior = topic.code === config.topicCode ? dataSections.find(item => item.sectionCode === section.sectionCode) : undefined
        return prior ?? { sectionCode: section.sectionCode, publicFieldIds: [] }
      }),
    })
  }

  return <div className="fields">
    {(versions.loading || scenes.loading) && <Loading label="正在读取可用发布版本" />}
    <ErrorNotice error={versions.error} retry={versions.reload} />
    <ErrorNotice error={scenes.error} retry={scenes.reload} />
    <Select label="分析主题发布版本" value={topicKey} disabled={readOnly || scenes.loading} onChange={event => {
      const follow = event.target.value.endsWith(':current')
      const topic = targets.find(item => versionKey(item.code, follow ? 'current' : item.version) === event.target.value &&
        (!follow || item.status === 'current'))
      if (topic) fill(topic, follow)
      else change({ ...config, topicCode: '', topicVersion: 0, topicFollowCurrent: false, sections: [] })
    }}>
      <option value="">选择分析主题发布版本</option>
      {topicKey && !selectedTopic && <option value={topicKey}>{topicKey}（当前不可选）</option>}
      {targets.flatMap(target => [
        ...(target.status === 'current' ? [<option value={versionKey(target.code, 'current')} key={versionKey(target.code, 'current')}>{versionName(target.code, target.config)} · 跟随当前发布版本（v{target.version}）</option>] : []),
        <option value={versionKey(target.code, target.version)} key={versionKey(target.code, target.version)}>{versionName(target.code, target.config)} · 指定 v{target.version}</option>,
      ])}
    </Select>
    {dataSections.length > 0 && <div className="adaptive-grid service-binding-grid">{dataSections.map((section, index) => {
      const binding = arrayValue<JsonObject>(selectedTopic?.config?.sections).find(item => item.sectionCode === section.sectionCode)
      return <div className="editor-item" key={textValue(section.sectionCode) || index}>
        <h4>{textValue(binding?.title) || textValue(section.sectionCode)}</h4>
        <p className="muted">对外输出由全局 Pi Agent 综合该单元结论生成。</p>
      </div>
    })}</div>}
    <ParameterEditor value={config.parameters} readOnly={readOnly} scopeKey="sectionCodes"
      change={parameters => change({ ...config, parameters })} />
    <ConstraintEditor value={config.parameterConstraints} parameters={arrayValue<JsonObject>(config.parameters)} readOnly={readOnly}
      change={parameterConstraints => change({ ...config, parameterConstraints })} />
  </div>
}
