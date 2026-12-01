// The registry belongs to one rendered page/session. It intentionally holds no response
// bodies, connection settings, request payloads, raw messages, or business records.
export type Diagnostic = {
  code: string; status: number; requestId: string; fields: string[]; operation: string
  visible(): boolean
  retry?: () => void
  fieldTarget?: () => HTMLElement | undefined
}
export type DiagnosticRegistry = Map<symbol, Diagnostic>

export function describeDiagnostic(item: Diagnostic) {
  const evidence = `${item.operation}返回 HTTP ${item.status}（${item.code}）。` +
    (item.fields.length ? '\n涉及字段：' + item.fields.join('、') : '') +
    (item.requestId ? '\n请求 ID：' + item.requestId : '')
  const advice = item.status === 401 ? '请重新登录并确认会话有效。' :
    item.status === 403 ? '当前请求未获授权，请核对工作区和账号权限，不要反复提交。' :
    item.status === 404 ? '对象不存在或对当前账号不可见。请核对工作区与对象，不能据此判断对象已经删除。' :
    item.status === 409 ? '请保留未保存的输入，核对最新版本和依赖后再操作。' :
    item.status === 429 ? '请求受到限流或配额限制，请稍后再试，并核对调用配额。' :
    [400,422].includes(item.status) ? '请核对页面标出的字段、格式和必填项后再校验。' :
    item.status >= 500 ? '服务未能完成请求。仅凭状态码不能确定根因，可用请求 ID 进一步排查。' : '请对照页面提示核对本次操作。'
  return `${evidence}\n${advice}`
}
