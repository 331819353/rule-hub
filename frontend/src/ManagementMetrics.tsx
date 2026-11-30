import type { LucideIcon } from 'lucide-react'

type Metric = {
  label: string
  value: number | undefined
  icon: LucideIcon
  tint: 'blue' | 'mint' | 'violet'
}

export function ManagementMetrics({ label, metrics }: { label: string; metrics: Metric[] }) {
  return <dl className="management-metrics" aria-label={label}>
    {metrics.map(({ label, value, icon: Icon, tint }) => <div className="management-metric" data-tint={tint} key={label}>
      <dt><span className="metric-symbol" aria-hidden="true"><Icon size={21} strokeWidth={1.7} /></span>{label}</dt>
      <dd>{value ?? '—'}</dd>
    </div>)}
  </dl>
}
