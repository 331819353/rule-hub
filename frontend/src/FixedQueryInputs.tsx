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

// Fixed parameters are bindable by default. These keys steer upstream paging or
// identify the upstream resource, so the platform keeps them read-only.
const reservedKeys = new Set(['page', 'pagesize', 'pageindex', 'pageno', 'pagenum', 'offset', 'limit', 'size',
  'rows', 'start', 'count', 'cursor', 'nextcursor', 'next', 'after', 'before', 'token', 'skiptoken',
  'scroll', 'scrollid', 'continuationtoken', 'jspcode'])

export function isReservedQueryKey(key: string) {
  return reservedKeys.has(key.toLowerCase())
}

// Preview which fixed parameters can be bound. Saving no longer needs an opt-in list.
// An edit that keeps the saved query has no local text to parse, so the saved parameter
// names come from the server; only names are returned, and defaults stay encrypted.
export function FixedQueryInputs({ draft, savedPath, disabled }: {
  draft: ReturnType<typeof parseFixedQuery>; savedPath?: string; disabled: boolean
}) {
  const saved = useLoad(signal => savedPath
    ? admin<{ parameters: QueryFields }>(savedPath + '/query-parameters', { signal })
    : Promise.resolve({ parameters: {} }), savedPath ?? '')
  if (draft.error) return <p className="field-error" role="alert">{draft.error}</p>
  if (savedPath && !saved.data) {
    return saved.error ? <ErrorNotice error={saved.error} retry={saved.reload} /> : <Loading label="正在读取已保存的参数名" />
  }
  // A locally edited query replaces the saved one, so its names take precedence.
  const local = Object.entries(draft.parameters)
  const fields = local.length || !savedPath ? draft.parameters : saved.data!.parameters
  const entries = Object.entries(fields)
  if (!entries.length) return null
  const writable = entries.filter(([key]) => !isReservedQueryKey(key))
  const reserved = entries.filter(([key]) => isReservedQueryKey(key))
  return <fieldset className="query-choices" disabled={disabled}>
    <legend>可绑定入参</legend>
    <p className="muted">固定查询参数默认都可关联统一参数。未映射时使用这里的固定值，映射后使用统一参数的值。</p>
    <ul>{writable.map(([key]) => <li key={key}><span className="query-input-name">{key}</span></li>)}</ul>
    {!!reserved.length && <p className="muted">分页游标与接口标识参数由平台管理，不能绑定：
      {reserved.map(([key]) => key).join('、')}。</p>}
  </fieldset>
}
