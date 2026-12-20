import { admin, adminPreviewStream, APIError } from './api'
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

/** 连接中断后重新接上任务的间隔；任务本身在服务端继续执行。 */
const reconnectDelays = [500, 1500, 3000, 5000, 8000, 10_000]

/**
 * 执行一个智能体任务并持续接收进度。任务在服务端独立运行，连接中断时自动重新接上，不会重复执行；
 * 重新接上会从头重放进度，onReset 用于清空已显示的日志。
 * body 为空时只接回进行中或尚未取回的任务，没有时返回 undefined。
 */
export async function runAgentTask<Result, Update>(path: string, { csrf, signal, body, editorId }: {
  csrf: string; signal: AbortSignal; body?: unknown; editorId?: string
}, onData: (data: Update) => void, onReset: () => void): Promise<Result | undefined> {
  let received = false
  const receive = (data: Update) => { received = true; onData(data) }
  const attach = async () => {
    const result = await adminPreviewStream<Result | { active: false }, Update>(path + '/run', { signal }, receive)
    return result && typeof result === 'object' && 'active' in result ? undefined : result as Result
  }
  try {
    // 刷新后的连接也可能中断。只按地址查询现有任务，避免响应丢失后重复发起计算。
    if (body === undefined) return await attach()
    return await adminPreviewStream<Result, Update>(path, { method: 'POST', csrf, signal, body, editorId }, receive)
  } catch (error) {
    if (signal.aborted || !previewConnectionInterrupted(error)) throw error
    for (const delay of reconnectDelays) {
      await new Promise(resolve => window.setTimeout(resolve, delay))
      signal.throwIfAborted()
      try {
        onReset()
        const result = await attach()
        // 任务已不在服务端（例如服务重启），按原来的中断处理。
        if (result === undefined && (body !== undefined || received)) throw error
        return result
      } catch (problem) {
        if (signal.aborted || !previewConnectionInterrupted(problem) || problem === error) throw problem
      }
    }
    throw error
  }
}

/** 停止进行中的任务，原有结果保留。 */
export function stopAgentTask(path: string, csrf: string) {
  return admin(path + '/run', { method: 'DELETE', csrf })
}

const userFixableCodes = new Set([
  'INVALID_REQUEST', 'INVALID_CONFIGURATION', 'INVALID_PARAMETERS', 'CONFIGURATION_UNAVAILABLE',
  'PREVIEW_PARAMETER_DEFAULT_REQUIRED', 'RULE_OPTIMIZATION_CONFLICTS', 'CALCULATION_INCOMPLETE',
])

const processingCodes = new Set([
  'PI_UNAVAILABLE', 'PI_TIMEOUT', 'PI_RUN_FAILED', 'PI_NOT_CONFIGURED', 'PI_INPUT_TOO_LARGE',
  'INVALID_PI_OUTPUT', 'PI_EMPTY_RESULT',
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
    : code === 'RUN_STOPPED' || code === 'RUN_SUPERSEDED' || code === 'TOO_MANY_RUNS' || code === 'SERVICE_UPDATING' ? api?.body.message
    : code === 'DRAFT_CONFLICT' ? '草稿已在其他窗口更新，请刷新页面后重试。'
    : code === 'VERSION_CONFLICT' ? api?.body.message || '配置已更新，请重新生成预览。'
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

/** Messages for the run outcome the agent reports in details.reason. */
const piReasonCauses: Record<string, string> = {
  timeout: '分析模型未在时限内完成，本次结果作废。可重新预览；反复出现时请把规则写得更具体，或减少一次预览的数据集。',
  turn_limit: '分析模型在允许的对话轮次内没有完成分析，通常是规则口径不够明确，模型反复修改。请把规则写得更具体后重试。',
  model_stopped: '模型请求中途中断且重试未恢复，请稍后重新预览。',
  incomplete: '分析模型结束时没有提交结果，请重新预览。',
  validation_limit: '模型提交的结论连续未通过平台数字溯源与证据校验，请检查规则中的字段与统计口径。',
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
    case 'PI_RUN_FAILED': return reason ?? '分析模型未能完成本次分析，请重新预览。'
    case 'INVALID_PI_OUTPUT': return reason
    case 'PI_RATE_LIMIT': return '模型服务当前限流（请求过多），请稍后重新预览。'
    case 'PI_EMPTY_RESULT': return '模型跑完了但没有写出任何正文、要点或引用行，请重试或确认数据集能取到行。'
    case 'PI_UNAVAILABLE': return '分析服务暂时无法连接，请稍后重试。'
  }
  return undefined
}
