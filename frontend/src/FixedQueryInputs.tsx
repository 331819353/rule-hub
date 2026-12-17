import type { QueryInputFormat, QueryInputFormats } from './api'
import { HelpTip } from './ui'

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

function queryPointer(key: string) {
  return '/' + key.replace(/~/g, '~0').replace(/\//g, '~1')
}

// Every saved fixed parameter is offered as a controllable input, together with the
// nested positions inside its JSON object or array. Nothing is filtered out here: the
// console lists everything the connection holds and the author picks what to bind.
export function controllableQueryInputs(fields: QueryFields): string[] {
  return Object.entries(fields).flatMap(([key, value]) => [queryPointer(key), ...nestedInputs(queryPointer(key), value)])
}

// Walk every valid object member and array index in the saved query structure.
function nestedInputs(base: string, value: unknown): string[] {
  const paths: string[] = []
  const walk = (node: unknown, path: string) => {
    if (Array.isArray(node)) {
      node.forEach((child, index) => {
        const next = path + '/' + index
        paths.push(next)
        walk(child, next)
      })
      return
    }
    if (node && typeof node === 'object') {
      for (const [key, child] of Object.entries(node)) {
        if (controlCharacter.test(key)) continue
        const next = path + queryPointer(key)
        paths.push(next)
        walk(child, next)
      }
    }
  }
  walk(value, base)
  return paths
}

/** 与连接器保持相同的格式名称，试算、默认值和分析单元共享示例。 */
export const inputFormatLabels: Record<QueryInputFormat, string> = {
  text: '文本（逗号分隔）', array: '数组', json: 'JSON', repeat: '重复参数',
}

/** 仅展示格式示例，避免将保存的真实查询值带入分析页。 */
export function inputFormatHint(format: QueryInputFormat = 'text') {
  return {
    text: '文本 · A,B', array: '数组 · ["A","B"]', json: 'JSON · {"codes":["A","B"]}', repeat: '重复参数 · key=A&key=B',
  }[format]
}

/** 固定查询中分页和认证位置由连接器独占，不向用户提供格式选择。 */
export function businessQueryInputs(fields: QueryFields, cursor?: string, size?: string) {
  return controllableQueryInputs(fields).filter(path => {
    const keys = queryInputKeys(path)
    return keys[0] !== cursor?.trim() && keys[0] !== size?.trim() &&
      !keys.some(key => /^(authorization|cookie|password|passwd|secret|clientsecret|apikey|accesskey|accesskeyid|accesstoken|refreshtoken|token|sign|signature|sessionid|bearer|auth|privatekey|secretkey)$/.test(key.toLowerCase().replace(/[-_.]/g, '')))
  })
}

/** 保留原始固定查询文本，格式另存为路径映射。一个文档与子项不能同时设置转换规则。 */
export function FixedQueryInputs({ draft, disabled, paths, formats, change }: {
  draft: ReturnType<typeof parseFixedQuery>; disabled: boolean; paths: string[]
  formats: QueryInputFormats; change: (value: QueryInputFormats) => void
}) {
  if (draft.error) return <p className="field-error" role="alert">{draft.error}</p>
  if (!paths.length) return null

  /** 选择默认文本时移除覆盖，让其下的嵌套位置可以单独配置。 */
  function select(path: string, format: QueryInputFormat) {
    const next = {...formats}
    if (format === 'text') delete next[path]
    else next[path] = format
    change(next)
  }

  return <fieldset className="query-choices" disabled={disabled}>
    <legend>可控参数<HelpTip label="可控参数说明" text="按入参选择发送格式。文本用英文逗号分隔，数组可填 A,B 或 JSON 数组。JSON 请填完整对象或数组。" /></legend>
    {/* 表格展示：名称、发送格式、示例三列，不设表头；参数较多时在表格内滚动。 */}
    <div className="table-scroll query-choices-table" tabIndex={0} role="region" aria-label="可控参数列表">
      <table>
        <tbody>{paths.map(path => {
          const format = formats[path] ?? 'text'
          const overlap = Object.keys(formats).some(other => path.startsWith(other+'/') || other.startsWith(path+'/'))
          const name = queryInputLabel(path)
          return <tr key={path}>
            <th scope="row" className="query-input-name">{name}</th>
            <td>
              <span className="select-control select-plain">
                <select aria-label={name+' 的入参格式'} value={format} disabled={overlap}
                  onChange={e=>select(path,e.target.value as QueryInputFormat)}>
                  {Object.entries(inputFormatLabels).filter(([key])=>key!=='repeat'||!path.slice(1).includes('/')).map(([key,label])=>
                    <option value={key} key={key}>{label}</option>)}
                </select>
              </span>
            </td>
            <td className="query-input-example">{overlap ? '已设置父项或子项格式' : <code>{inputFormatHint(format).replace(/^[^·]+·\s*/, '')}</code>}</td>
          </tr>
        })}</tbody>
      </table>
    </div>
  </fieldset>
}
