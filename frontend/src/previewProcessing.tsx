import { APIError } from './api'
import { Guidance, IssueList } from './ui'

export type PreviewFallback = { mode: 'sample-only' | 'oracle-only' }

export function previewConnectionInterrupted(error: unknown) {
  if (error instanceof TypeError) return true
  if (!(error instanceof APIError)) return false
  return error.body.code === 'PREVIEW_STREAM_INTERRUPTED' ||
    (error.status >= 500 && error.body.code === 'RESPONSE_UNAVAILABLE')
}

export async function withPreviewConnectionRecovery<T>(run: () => Promise<T>, signal?: AbortSignal, canRetry?: () => boolean): Promise<T> {
  const started = performance.now()
  try {
    return await run()
  } catch (error) {
    if (!previewConnectionInterrupted(error) || signal?.aborted || canRetry?.() === false || performance.now() - started > 3000) throw error
    await new Promise(resolve => window.setTimeout(resolve, 450))
    signal?.throwIfAborted()
    return run()
  }
}

const userFixableCodes = new Set([
  'INVALID_REQUEST', 'INVALID_CONFIGURATION', 'INVALID_PARAMETERS', 'CONFIGURATION_UNAVAILABLE',
  'PREVIEW_PARAMETER_DEFAULT_REQUIRED', 'CALCULATION_SAMPLE_INVALID',
])

const processingCodes = new Set([
  'PI_UNAVAILABLE', 'PI_TIMEOUT', 'PI_RUN_FAILED', 'PI_NOT_CONFIGURED', 'PI_INPUT_TOO_LARGE',
  'INVALID_PI_OUTPUT', 'CALCULATION_MISMATCH',
])

export function previewProcessingFailed(error: unknown) {
  if (error instanceof APIError && [401, 403, 404, 409].includes(error.status)) return false
  return previewConnectionInterrupted(error) || (error instanceof APIError && processingCodes.has(error.body.code))
}

export function PreviewProcessingNotice({ error, fallback }: { error: unknown; fallback: string }) {
  if (!error) return null
  const api = error instanceof APIError ? error : undefined
  const code = api?.body.code
  const userFixable = api && userFixableCodes.has(api.body.code)
  const message = api?.status === 401 ? '请重新登录后继续。'
    : api?.status === 403 ? '当前账号没有此操作权限。'
    : api?.status === 404 ? '当前内容不可访问或已移除。'
    : code === 'DRAFT_CONFLICT' ? '草稿已更新，请重新打开当前页面。'
    : code === 'VERSION_CONFLICT' ? '分析单元版本已更新，请重新打开当前页面。'
    : code === 'CALCULATION_SOURCE_CHANGED' ? '数据源中的记录与本次预览范围不一致，请核对数据范围。'
    : code === 'PI_NOT_CONFIGURED' ? '分析模型尚未配置，无法生成本次结论。'
    : code === 'PI_INPUT_TOO_LARGE' ? api?.body.message
    : code === 'PI_PROTOCOL_ERROR' ? '模型服务未接受本次请求，请检查模型配置。'
    : code === 'INVALID_PI_OUTPUT' ? '分析结果未通过校验，请检查规则口径或重试。'
    : userFixable ? api.body.message : fallback
  return <Guidance tone="warning"><p role="status">{message}</p>{userFixable && <IssueList issues={api.body.issues} />}</Guidance>
}
