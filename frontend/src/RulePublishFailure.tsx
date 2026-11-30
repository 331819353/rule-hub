import { CircleAlert } from 'lucide-react'
import { APIError } from './api'
import { Button, ErrorNotice } from './ui'

type PublishFailure = { message?: string; retry?: boolean; editDraft?: boolean }

function describeFailure(error: unknown): PublishFailure {
  if (!(error instanceof APIError) || error.body.code === 'RESPONSE_UNAVAILABLE') {
    return { message: '未收到完整的发布结果。恢复连接后可重试同一次发布。', retry: true }
  }
  const { code, details } = error.body
  if (code === 'CALCULATION_MISMATCH') {
    return { message: '规则脚本的结果与独立复算不一致，平台已中止发布。', retry: true }
  }
  if (code === 'CALCULATION_SOURCE_CHANGED') {
    return { message: '复算期间源数据发生变化。重试时会重新读取数据。', retry: true }
  }
  if (code === 'INVALID_CONFIGURATION' && details?.responsibility === 'platform') {
    return { message: '规则执行器暂不支持这项要求，需由平台维护人员处理。' }
  }
  if (code === 'PI_NOT_CONFIGURED' || code === 'PI_PROTOCOL_ERROR' || code === 'PI_INPUT_TOO_LARGE') {
    return { message: '规则生成服务无法完成本次发布，需由平台维护人员处理。' }
  }
  if (code.startsWith('PI_') || code === 'INVALID_PI_OUTPUT') {
    return { message: '规则生成服务未能生成通过校验的脚本。可重试本次发布。', retry: true }
  }
  if (details?.responsibility === 'platform' || error.status >= 500 || error.status === 429) {
    return { message: '发布服务暂时无法完成校验，可重试本次发布。', retry: true }
  }
  return { editDraft: details?.responsibility === 'business' || code === 'INVALID_CONFIGURATION' || code === 'DRAFT_CONFLICT' || code === 'VERSION_CONFLICT' }
}

export function RulePublishFailure({ error, close, retry }: { error: unknown; close: () => void; retry?: () => void }) {
  const failure = describeFailure(error)
  return <>
    {failure.message ? <>
      <p className="notice notice-error" role="alert"><CircleAlert size={17} aria-hidden="true" />{failure.message}</p>
      <details className="rule-flow-disclosure"><summary>查看异常详情</summary><ErrorNotice error={error} /></details>
    </> : <ErrorNotice error={error} />}
    <div className="dialog-actions">
      <Button onClick={close}>{failure.editDraft ? '返回编辑' : '关闭'}</Button>
      {failure.retry && retry && <Button primary onClick={retry}>重试发布</Button>}
    </div>
  </>
}
