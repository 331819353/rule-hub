import { useId, useState } from 'react'
import { ChartBar, Check } from 'lucide-react'
import { useReveal } from './Motion'
import { Button } from './ui'

export type ComparisonRow = { id: string; label: string; value: number; text?: string; note?: string }

/**
 * 同单位非负计数共用零基线。条长按当前最大值计算，值标签直接取接口计数。
 * 长清单可滚动，键盘聚焦与鼠标悬停共享提示，宽度由容器决定。
 */
export function ComparisonChart({ title, series, unit }: {
  title: string
  series: { label: string; rows: ComparisonRow[]; color: 'blue' | 'violet' | 'orange' }[]
  unit: string
}) {
  const ref = useReveal<HTMLElement>()
  const [choice, setChoice] = useState(0)
  const current = series[choice] ?? series[0]
  const max = current.rows.reduce((m, row) => Math.max(m, row.value), unit === '%' ? 100 : 0)
  const id = useId()
  // 百分比保留报告给出的精度。文本只用于展示，不从条长反推业务数值。
  const label = (row: ComparisonRow) => row.text ?? row.value.toLocaleString('zh-CN') + ' ' + unit
  return <figure className="chart-panel" ref={ref} aria-labelledby={id}>
    <figcaption className="inline-heading">
      <h3 id={id}><ChartBar size={19} aria-hidden />{title}</h3>
      {series.length > 1 && <div className="actions" role="group" aria-label="图表指标">
        {series.map((s, index) => <Button className="compact-button" key={s.label}
          aria-pressed={s === current} onClick={() => setChoice(index)}>
          <Check size={16} aria-hidden />{s.label}
        </Button>)}
      </div>}
    </figcaption>
    <div className="chart-body" data-series={current.color} aria-live="polite">
      {current.rows.map(row => <div className="series-row" key={row.id} tabIndex={0} aria-label={row.label + ' · ' + current.label + ' ' + label(row)}>
        <span className="series-name">{row.label}{row.note && <small>{row.note}</small>}</span>
        <span className="series-track" aria-hidden>
          <span className="series-fill" style={{width: (max ? row.value / max * 100 : 0) + '%'}} />
        </span>
        <strong className="series-value">{label(row)}</strong>
        <span className="series-tip" aria-hidden><i />{row.label} · {current.label} {label(row)}</span>
      </div>)}
    </div>
  </figure>
}
