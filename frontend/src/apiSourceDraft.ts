import type { Pagination, SourceMethod } from './api'

/** 表单中的路径与分页设置。测试地址独立可选，默认直接验证业务取数地址。 */
type RequestFields = {
  method?: SourceMethod
  requestBody?: string
  bodyFormat?: string
  resultPath: string
  testPath: string
  recordsPath: string
  nextCursorPath: string
  cursorParameter: string
  pagination?: Pagination
}

/** 检查解码后的路径，避免浏览器在预览时自动折叠越级、重复斜线或转义后的片段。 */
function validPath(value: string) {
  try {
    const path = decodeURIComponent(value)
    return !/[\\%?#\u0000-\u001f\u007f-\u009f]/.test(path) && !path.includes('//')
      && !path.split('/').some(part => part === '.' || part === '..')
  } catch {
    return false
  }
}

/** 与连接器一致，只接受根数组或以点分隔的对象路径。 */
function validRecordsPath(path: string) {
  return !path || path === '$' || (new TextEncoder().encode(path).length <= 256 && path.split('.').length <= 17
    && path.replace(/^\$\./, '').split('.').every(key => key && !/[$\[\]\u0000-\u001f\u007f-\u009f]/.test(key)))
}

/** 按请求体格式检查语法和字节数。发送时保留输入文本，避免在浏览器中重新编码大整数。 */
function requestBodyError(value: string, format = '') {
  if (new TextEncoder().encode(value).length > 64 * 1024) return '请求体不能超过 64 KiB。'
  if (format === 'form') return /[\u0000-\u001f]/.test(value) ? '表单请求体须为 key=value&key2=value2 格式。' : undefined
  if (format === 'xml') {
    const doc = new DOMParser().parseFromString(value, 'application/xml')
    return value.startsWith('<') && !doc.getElementsByTagName('parsererror').length ? undefined : '请填写格式正确的 XML 文档。'
  }
  try {
    const parsed = JSON.parse(value)
    if (parsed !== null && typeof parsed === 'object') return
  } catch {
    // 输入内容可能包含业务数据，不在错误提示中显示片段。
  }
  return '请填写有效的 JSON 对象或数组。'
}

/** 在浏览器检查输入并组合不含查询串的地址。授权、鉴权和真实请求均由服务端处理。 */
export function inspectAPIRequest(baseUrl: string, fields: RequestFields) {
  const issues: Partial<Record<keyof RequestFields | 'baseUrl', string>> = {}
  try {
    const url = new URL(baseUrl)
    const match = /^https?:\/\/([^/?#]+)(\/[^?#]*)?$/i.exec(baseUrl)
    if (!match || match[1].includes('@') || match[1].endsWith(':') || url.username || url.password || /[\s\\]/.test(baseUrl)
        || new TextEncoder().encode(baseUrl).length > 2048
        || !validPath(match[2] ?? '') || url.port === '0') throw new Error()
    // 环回地址与容器宿主机网关（本机容器访问宿主机服务）允许 HTTP，与服务端校验一致。
    if (url.protocol === 'http:' && !/^(localhost|127\.\d+\.\d+\.\d+|\[::1\]|host\.containers\.internal|host\.docker\.internal)$/.test(url.hostname)) {
      issues.baseUrl = '远程接口须使用 HTTPS。'
    }
  } catch {
    if (baseUrl) issues.baseUrl = '请输入有效的 HTTP 或 HTTPS 地址，凭据请填在鉴权配置中。'
  }
  if (fields.method === 'POST' && fields.requestBody?.trim()) {
    const issue = requestBodyError(fields.requestBody.trim(), fields.bodyFormat)
    if (issue) issues.requestBody = issue
  }
  const records = fields.recordsPath.trim()
  const cursor = fields.nextCursorPath.trim()
  const parameter = fields.cursorParameter.trim()
  for (const name of ['resultPath', 'testPath'] as const) {
    const path = fields[name].trim()
    if (!validPath(path) || /^[^/]*:/.test(path) || new TextEncoder().encode(path).length > 1024) {
      issues[name] = '请填写基址下的相对路径，查询串填入固定查询参数。'
    }
  }
  if (!validRecordsPath(records)) issues.recordsPath = '请填写点分隔路径，例如 data.records，根数组填写 $。'
  const p = fields.pagination ?? {}
  const byPosition = p.mode && p.mode !== 'cursor'
  if (byPosition || p.mode === 'cursor' || cursor || parameter) {
    if (records === '$') issues.recordsPath = '游标分页需要对象内的记录数组，请填写路径或留空自动识别。'
    if (!byPosition && (!cursor || cursor === '$' || !validRecordsPath(cursor))) issues.nextCursorPath = '请填写返回下一页游标的字段，例如 page.next。'
    if (!/^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$/.test(parameter)) issues.cursorParameter = '请填写 1 至 64 位的游标查询参数名，例如 after。'
  }
  if ((byPosition || p.strict && (cursor || p.mode)) && !p.total?.trim()) issues.pagination = '请填写响应中的总笔数字段。'
  else if ((byPosition || p.size || p.sizeKey) && (!p.size || !Number.isInteger(p.size) || p.size < 1 || p.size > 50000 || !/^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$/.test(p.sizeKey ?? '') || parameter === p.sizeKey)) issues.pagination = '每页为 1 至 50,000 笔，请填写独立的每页笔数参数。'
  else if ((p.immutable || p.mode === 'keyset') && !p.key?.trim()) issues.pagination = '请填写严格升序的唯一键。'
  else if (p.strict && !p.immutable && !p.snapshot?.trim()) issues.pagination = '严格读取需要固定快照或不可变范围及唯一键。'
  else if ([p.snapshot,p.total].some(v=>v && (records === '$' || v === '$' || !validRecordsPath(v)))) issues.pagination = '快照和总笔数需要对象内的字段路径。'
  const ready = !!baseUrl && !Object.keys(issues).length
  const endpoint = (path: string) => path ? baseUrl.replace(/\/$/, '') + '/' + path.replace(/^\//, '') : baseUrl
  // 路径中的 {name} 取自同名查询参数，发送前替换并从查询串移除。
  const pathParameters = [...new Set([...(fields.resultPath + '/' + fields.testPath).matchAll(/\{([A-Za-z0-9_][A-Za-z0-9_.-]{0,63})\}/g)].map(m => m[1]))]
  return {
    issues, ready, pathParameters,
    result: ready ? endpoint(fields.resultPath.trim()) : '',
    test: ready ? endpoint(fields.testPath.trim() || fields.resultPath.trim()) : '',
  }
}
