import { ChevronDown, ChevronRight } from 'lucide-react'
import { useState } from 'react'
import { admin } from './api'
import { ErrorNotice, Loading, useLoad } from './ui'

type QueryFields = Record<string, unknown>
const controlCharacter = /[\u0000-\u001f\u007f-\u009f]/

// Discover the structure locally while typing. The original query text is sent on save.
export function parseFixedQuery(raw = ''): { parameters: QueryFields; error?: string } {
  const text = raw.trim().replace(/^\?/, '')
  const parameters: QueryFields = Object.create(null)
  if (new TextEncoder().encode(text).length > 16 * 1024) return { parameters, error: '固定查询参数最多可填写 16 KiB。' }
  if (/[;#]|%(?![\da-f]{2})/i.test(text) || controlCharacter.test(text)) {
    return { parameters, error: '请检查查询串的 URL 编码，参数之间用 & 分隔。' }
  }
  for (const part of text.split('&')) {
    if (!part) continue
    const separator = part.indexOf('=')
    const keyText = separator < 0 ? part : part.slice(0, separator)
    if (!keyText) return { parameters: {}, error: '固定查询参数需要参数名。' }
    let key: string
    try { key = decodeURIComponent(keyText.replace(/\+/g, ' ')) } catch { continue }
    if (controlCharacter.test(key)) continue
    const repeated = Object.hasOwn(parameters, key)
    parameters[key] = null
    if (repeated || separator < 0) continue
    const value = new URLSearchParams('v=' + part.slice(separator + 1)).get('v')!.trimStart()
    if (value.startsWith('{') || value.startsWith('[')) {
      try { parameters[key] = JSON.parse(value) } catch { /* A plain-text parameter can still be selected as a whole. */ }
    }
  }
  return { parameters }
}

function queryInputKeys(path: string) {
  return path.slice(1).split('/').map(key => key.replace(/~1/g, '/').replace(/~0/g, '~'))
}

export function queryInputLabel(path: string) {
  return queryInputKeys(path).map(key => key || '""').join(' › ')
}

export function hasQueryInput(fields: QueryFields, path: string) {
  let node: unknown = fields
  for (const key of queryInputKeys(path)) {
    if (!node || typeof node !== 'object' || !Object.prototype.propertyIsEnumerable.call(node, key)) return false
    node = (node as QueryFields)[key]
  }
  return true
}

type ChoiceProps = { selected: string[]; toggle: (path: string) => void }

function QueryChoice({ path, name, value, selected, toggle }: ChoiceProps & { path: string; name: string; value: unknown }) {
  const [expanded, setExpanded] = useState(() => selected.some(input => input.startsWith(path + '/')))
  const children = value && typeof value === 'object' ? Object.entries(value).filter(([key]) => !controlCharacter.test(key)) : []
  const label = queryInputLabel(path)
  return <li>
    <div className="query-choice-row">
      {!!children.length && <button type="button" className="query-choice-expand" aria-label={(expanded ? '收起 ' : '展开 ') + label}
        aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
        {expanded ? <ChevronDown size={15} /> : <ChevronRight size={15} />}
      </button>}
      <label className="check"><input type="checkbox" aria-label={label} checked={selected.includes(path)} onChange={() => toggle(path)} />
        <span>{name}</span></label>
    </div>
    {expanded && !!children.length && <ul>{children.map(([key, child]) =>
      <QueryChoice key={key} path={path + '/' + escapeKey(key)} name={Array.isArray(value) ? '第 ' + (Number(key) + 1) + ' 项' : key || '""'}
        value={child} selected={selected} toggle={toggle} />)}</ul>}
  </li>
}

function escapeKey(key: string) {
  return key.replace(/~/g, '~0').replace(/\//g, '~1')
}

export function FixedQueryInputs({ draft, savedPath, retained, selected, disabled, change }: {
  draft: ReturnType<typeof parseFixedQuery>; savedPath?: string; retained: string[]; selected: string[]; disabled: boolean
  change: (paths: string[]) => void
}) {
  const saved = useLoad(signal => savedPath ? admin<{ parameters: QueryFields }>(savedPath + '/query-parameters', { signal })
    : Promise.resolve({ parameters: {} }), savedPath ?? '')
  if (savedPath && !saved.data) return saved.error ? <ErrorNotice error={saved.error} retry={saved.reload} /> : <Loading label="正在读取已保存的参数名" />
  if (draft.error) return <p className="field-error" role="alert">{draft.error}</p>
  const fields = savedPath ? saved.data!.parameters : draft.parameters
  const legacy = retained.filter(path => !hasQueryInput(fields, path))
  const removed = selected.filter(path => !retained.includes(path) && !hasQueryInput(fields, path))
  const entries = Object.entries(fields)
  if (!entries.length && !legacy.length && !removed.length) return null

  function toggle(path: string) {
    if (selected.includes(path)) {
      change(selected.filter(input => input !== path))
    } else {
      change([...selected.filter(input => !input.startsWith(path + '/') && !path.startsWith(input + '/')), path])
    }
  }
  return <fieldset className="query-choices" disabled={disabled}>
    <legend>查询时传值</legend>
    <p className="muted">勾选要关联统一参数的字段。展开对象或数组可选择其中一项。</p>
    <ul>{entries.map(([key, value]) => <QueryChoice key={key} path={'/' + escapeKey(key)} name={key} value={value} selected={selected} toggle={toggle} />)}
      {legacy.map(path => <li key={path}><label className="check"><input type="checkbox" checked={selected.includes(path)} onChange={() => toggle(path)} />
        {queryInputLabel(path)}（已有入参，未设固定值）</label></li>)}</ul>
    {!!removed.length && <p className="muted">固定参数中已移除 {removed.map(queryInputLabel).join('、')}，保存后将取消对应选择。</p>}
  </fieldset>
}
