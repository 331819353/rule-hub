import { useState } from 'react'
import type { LucideIcon } from 'lucide-react'
import { AnimatedNumber, useReveal } from './Motion'

type Metric = {
  label: string
  value: number | undefined
  icon: LucideIcon
  tint: 'blue' | 'mint' | 'violet' | 'orange'
}

type Distribution = {
  label: string
  total: number
  count: number
  included: string
  other: string
}

/** 将同一集合的两种互斥状态画成比例环。分母为零时不渲染，图例保留原始计数。 */
function StatusRing({ label, total, count, included, other }: Distribution) {
  const [complement, setComplement] = useState(false)
  const percent = 100 * (complement ? total - count : count) / total
  return <div className="management-metric ring-metric" data-inverted={complement}>
    <dt>{label}</dt>
    <dd>
      <span className="metric-ring" aria-hidden>
        <svg viewBox="0 0 80 80" fill="none" strokeWidth="8">
          <circle cx="40" cy="40" r="34" stroke="var(--stroke)" />
          <circle className="ring-value" cx="40" cy="40" r="34" pathLength="100" transform="rotate(-90 40 40)"
            stroke="var(--chart-1)" strokeDasharray={percent + ' 100'} />
        </svg>
        <span><AnimatedNumber value={Math.round(percent)} />%</span>
      </span>
      <span className="ring-legend">
        {[included, other].map((text, index) => <button type="button" key={text}
          aria-pressed={complement === Boolean(index)} onClick={() => setComplement(Boolean(index))}>
          <i aria-hidden />{text}<b>{index ? total - count : count}</b>
        </button>)}
      </span>
    </dd>
  </div>
}

/** 列表和试算概况共用数字与图标布局。卡片按行等高，数据未返回时不填零。 */
export function ManagementMetrics({ label, metrics, distribution }: {
  label: string; metrics: Metric[]; distribution?: Distribution
}) {
  const ref = useReveal<HTMLDListElement>()
  return <dl ref={ref} className="management-metrics" aria-label={label}>
    {metrics.map(({ label, value, icon: Icon, tint }) => <div className="management-metric" data-tint={tint} key={label}>
      <dt><span className="metric-symbol" aria-hidden><Icon size={24} /></span>{label}</dt>
      <dd>{value === undefined ? '—' : <AnimatedNumber value={value} />}</dd>
    </div>)}
    {distribution && distribution.total > 0 && <StatusRing {...distribution} />}
  </dl>
}
