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

const processingCodes = new Set([
  'PI_UNAVAILABLE', 'PI_TIMEOUT', 'PI_RUN_FAILED', 'PI_NOT_CONFIGURED', 'PI_INPUT_TOO_LARGE',
  'INVALID_PI_OUTPUT', 'PI_EMPTY_RESULT',
])

export function previewProcessingFailed(error: unknown) {
  if (error instanceof APIError && [401, 403, 404, 409].includes(error.status)) return false
  return previewConnectionInterrupted(error) || (error instanceof APIError && processingCodes.has(error.body.code))
}

/** 用户主动停止或服务更新等正常中断，只说明情况，不当作故障展示错误码。 */
const interruptedCodes = new Set(['RUN_STOPPED', 'RUN_SUPERSEDED', 'TOO_MANY_RUNS', 'SERVICE_UPDATING'])

/** 后端说明过于笼统的错误码，在页面补充具体含义与处理方式。 */
const codeReasons: Record<string, string> = {
  DRAFT_CONFLICT: '草稿已在其他窗口更新，请刷新页面后重试。',
  PI_NOT_CONFIGURED: '分析模型尚未配置，请先完成模型配置。',
  PI_PROTOCOL_ERROR: '模型服务未接受本次请求，请检查模型名称、地址与访问凭证等配置。',
  INVALID_PI_OUTPUT: '模型提交的结果多次修改后仍未通过平台核对，请检查规则口径或重试。',
  OPERATION_TIMEOUT: '平台没有在时限内完成处理，请稍后重试或缩小数据范围。',
  INTERNAL_ERROR: '平台处理时发生内部错误，请凭下方请求 ID在服务日志中查找具体原因。',
}

/** 失败的具体原因。优先用智能体回报的结束原因，其次是错误码说明，否则原样显示后端写明的原因。 */
export function failureReason(error: unknown): string {
  if (error instanceof APIError && error.status === 401) return '登录已失效，请重新登录后继续。'
  const code = error instanceof APIError ? error.body.code : ''
  return processingCause(error) ?? codeReasons[code] ?? (error instanceof Error ? error.message : '')
}

/** 排查用的错误码、配置位置与请求 ID；请求 ID可在服务日志中查到同一次失败。 */
export function FailureReference({ code, field, requestId }: { code?: string; field?: string; requestId?: string }) {
  const parts = [code && '错误码 ' + code, field && '位置 ' + field, requestId && '请求 ID ' + requestId].filter(Boolean)
  return parts.length ? <p className="muted failure-reference">{parts.join(' · ')}</p> : null
}

/**
 * 展示一次失败：哪个分析单元、造成什么影响、具体原因，以及排查用的错误码与请求 ID。
 * fallback 说明影响（例如已保留原有结果），始终与原因一起显示，不会取代原因。
 */
export function PreviewProcessingNotice({ error, fallback }: { error: unknown; fallback: string }) {
  if (!error) return null
  const api = error instanceof APIError ? error : undefined
  const reason = failureReason(error)
  if (api && interruptedCodes.has(api.body.code)) return <Guidance tone="warning"><p role="status">{reason || fallback}</p></Guidance>
  // 主题由多个单元组成，写明是哪个单元失败，便于直接打开修正。
  const failedUnit = typeof api?.body.details?.sectionTitle === 'string' ? api.body.details.sectionTitle : ''
  return <Guidance tone="warning">
    {failedUnit && <p><strong>分析单元「{failedUnit}」未能完成</strong></p>}
    <p role="status">{fallback}</p>
    {reason && reason !== fallback && <p>原因：{reason}</p>}
    <IssueList issues={api?.body.issues} />
    <FailureReference code={api?.body.code} field={api?.body.field} requestId={api?.requestId} />
  </Guidance>
}

/** Messages for the run outcome the agent reports in details.reason. */
const piReasonCauses: Record<string, string> = {
  timeout: '分析模型未在时限内完成，本次结果作废。可重新预览；反复出现时请把规则写得更具体，或减少一次预览的数据集。',
  turn_limit: '分析模型在允许的对话轮次内没有完成分析，通常是规则口径不够明确，模型反复修改。请把规则写得更具体后重试。',
  stalled: '分析模型连续多轮没有得到新的结果，已自动停止。请检查规则与数据集的对应关系是否明确，再重新预览。',
  model_stopped: '模型请求中途中断且重试未恢复，请稍后重新预览。',
  incomplete: '分析模型结束时没有提交结果，请重新预览。',
  context_overflow: '本次提交给模型的内容超过上限，请减少数据集或缩小数据范围。',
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
  const { code, details } = error.body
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
