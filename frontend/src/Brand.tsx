import type { MouseEvent } from 'react'
import brandMark from '../favicon.svg'
import { withBase } from './api'

export const PLATFORM_TITLE = '业务分析管理平台'
export const PLATFORM_DESCRIPTION = '面向业务人员，通过规则配置与多 Agent 协同核验，保障分析数据精准可信'

export function Brand({ compact = false, href, onNavigate }: {
  compact?: boolean
  href?: string
  onNavigate?: (event: MouseEvent<HTMLAnchorElement>) => void
}) {
  const content = <>
    <img className="brand-symbol" src={brandMark} alt="" width={40} height={40} />
    <span className="brand-copy">
      <strong className="brand-title">{PLATFORM_TITLE}</strong>
      {!compact && <span className="brand-description">{PLATFORM_DESCRIPTION}</span>}
    </span>
  </>
  if (href) {
    return <a className="brand" href={withBase(href)} onClick={onNavigate} title={`${PLATFORM_TITLE} · 返回首页（资产管理）`}>
      {content}
    </a>
  }
  return <div className="brand">{content}</div>
}
