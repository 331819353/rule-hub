import { X } from 'lucide-react'
import { useState } from 'react'
import { arrayValue, collect, textValue, type JsonObject, type ResourceType, type Version } from './api'
import { SceneAnalysis } from './SceneFields'
import { Badge, TextArea, TextInput } from './ui'

type EditProps = { config: JsonObject; change: (value: JsonObject) => void; readOnly: boolean }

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
      <TextInput label="编码" value={code} readOnly={readOnly || !isNew}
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

/** 一次读取同类资源已发布的全部未下线版本，请求数不随资源数量增加。停用资源带 disabled，供旧引用回显，新增引用时须排除。 */
export function published(base: string, kind: ResourceType, signal: AbortSignal) {
  return collect<PublishedResource>(base + '/' + kind + '?view=versions', signal)
}
