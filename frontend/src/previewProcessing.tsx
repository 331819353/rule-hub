import { APIError } from './api'
import { Guidance, IssueList } from './ui'

export type PreviewFallback = { mode: 'sample-only' }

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
  'INVALID_PI_OUTPUT', 'CALCULATION_MISMATCH', 'PI_EMPTY_RESULT',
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
    : code === 'PI_EMPTY_RESULT' ? '分析模型未产出可展示的内容，本次结果未保存。'
    : userFixable ? api.body.message : fallback
  const cause = processingCause(error)
  return <Guidance tone="warning">
    <p role="status">{message}</p>
    {cause && <p>原因：{cause}</p>}
    {userFixable && <IssueList issues={api.body.issues} />}
    {cause && api?.requestId && <p className="muted">请求编号 {api.requestId}，可用于在服务日志中查找本次失败。</p>}
  </Guidance>
}

/** Messages for the run outcome Pi reports in details.reason. */
const piReasonCauses: Record<string, string> = {
  timeout: '分析模型未在时限内完成，本次结果作废。可重新预览；反复出现时请把规则写得更具体，或减少一次预览的数据集。',
  turn_limit: '分析模型在允许的对话轮次内没有完成加工，通常是规则口径不够明确，模型反复修改。请把规则写得更具体后重试。',
  model_stopped: '模型请求中途中断且重试未恢复，请稍后重新预览。',
  incomplete: '分析模型结束时没有提交结果，请重新预览。',
  validation_limit: '模型生成的加工脚本连续三次未通过平台校验（字段、口径或试跑结果不符）。请检查规则中的字段与统计口径。',
}

/**
 * processingCause explains why a dataset could not be processed, so the
 * author can tell a timeout or rate limit from a rule the model could not
 * implement. It returns undefined for errors that already have their own message.
 */
export function processingCause(error: unknown): string | undefined {
  if (previewConnectionInterrupted(error)) return '与服务的连接中断，本次结果未返回，请重新预览。'
  if (!(error instanceof APIError)) return undefined
  const { code, details, message } = error.body
  const reason = typeof details?.reason === 'string' ? piReasonCauses[details.reason] : undefined
  switch (code) {
    case 'PI_TIMEOUT': return reason ?? piReasonCauses.timeout
    case 'PI_RUN_FAILED': return reason ?? '分析模型未能完成本次加工，请重新预览。'
    case 'INVALID_PI_OUTPUT': return reason
    case 'PI_RATE_LIMIT': return '模型服务当前限流（请求过多），请稍后重新预览。'
    case 'PI_EMPTY_RESULT': return '模型跑完了但没有写出任何正文、要点或引用行，通常是规则要求的定位步骤过多或数据集样例行太少。请重试，或把规则拆细、确认数据集能取到行。'
    case 'PI_UNAVAILABLE': return '分析服务暂时无法连接，请稍后重试。'
    case 'CALCULATION_MISMATCH': return '加工结果与平台复核的计算不一致，本次结果未采用。'
    case 'PI_BATCH_CAPACITY':
    case 'PI_BATCH_INVALID': return message
  }
  return undefined
}
