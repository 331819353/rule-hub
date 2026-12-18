import { useEffect, useId, useRef, useState } from 'react'
import { TableScroll } from './ui'

/** 一张图表的描述，与对外接口 type=chart 返回的结构一致。 */
export type ResultChart = {
  sectionCode: string; sectionTitle: string; dataset: string; title: string; kind: 'bar' | 'line'
  categoryName: string; categories: string[]; series: { name: string; unit?: string; data: (number | null)[] }[]; truncated?: boolean
}

const plotHeight = 240
const margin = { top: 24, right: 16, bottom: 32, left: 56 }
/** 类目不多且名称短时用直立柱，否则用横条，保证类目名称完整可读。 */
const columnLimit = 16

function format(value: number) {
  return value.toLocaleString('zh-CN', { maximumFractionDigits: 6 })
}

/** 坐标轴刻度文字：一万以上改用「万」「亿」，避免占用过多宽度。 */
function formatTick(value: number) {
  const size = Math.abs(value)
  return size >= 1e8 ? format(value / 1e8) + '亿' : size >= 1e4 ? format(value / 1e4) + '万' : format(value)
}

/** 计算含零点的整齐刻度：步长取 1、2、5 的十进倍数，计数类数值不出现小数刻度。 */
function ticksFor(values: number[]) {
  const low = Math.min(0, ...values), high = Math.max(0, ...values)
  const raw = (high - low || 1) / 4
  const power = 10 ** Math.floor(Math.log10(raw))
  let step = ([1, 2, 5, 10].find(unit => unit * power >= raw) ?? 10) * power
  if (values.every(Number.isInteger)) step = Math.max(1, step)
  const first = Math.floor(low / step), last = Math.ceil(high / step)
  return Array.from({ length: last - first + 1 }, (_, index) => Number(((first + index) * step).toPrecision(12)))
}

/** 跟随容器宽度绘制，文字保持原始字号，不随图形缩放。 */
function useWidth() {
  const ref = useRef<HTMLDivElement>(null)
  const [width, setWidth] = useState(0)
  useEffect(() => {
    const element = ref.current
    if (!element) return
    const observer = new ResizeObserver(entries => setWidth(entries[0].contentRect.width))
    observer.observe(element)
    return () => observer.disconnect()
  }, [])
  return [ref, width] as const
}

/**
 * 直立柱状图与折线图。整列都是悬停与键盘聚焦的区域；提示框给出类目与数值。
 * 类目多时只隔几个显示一个名称，折线只标注最后一个值。
 */
function Plot({ kind, categories, data, name, unit = '' }: { kind: 'bar' | 'line'; categories: string[]; data: (number | null)[]; name: string; unit?: string }) {
  const [ref, width] = useWidth()
  const [active, setActive] = useState<number>()
  const values = data.filter((value): value is number => value !== null)
  const ticks = ticksFor(values)
  const inner = Math.max(0, width - margin.left - margin.right)
  const band = inner / categories.length
  const low = ticks[0], high = ticks[ticks.length - 1]
  const y = (value: number) => margin.top + (high - value) / (high - low || 1) * (plotHeight - margin.top - margin.bottom)
  const x = (index: number) => margin.left + band * (index + .5)
  const longest = Math.max(...categories.map(category => [...category].length))
  const every = Math.max(1, Math.ceil((longest * 13 + 12) / (band || 1)))
  const barWidth = Math.min(24, band * .6)
  const last = data.reduce<number>((found, value, index) => value === null ? found : index, -1)
  // 缺失值处断开折线，不用直线连接没有数据的区间。
  const line = data.map((value, index) => value === null ? '' : (index === 0 || data[index - 1] === null ? 'M' : 'L') + x(index) + ' ' + y(value)).join('')

  /** 数据端圆角、基线端直角的柱形，支持负值。 */
  function bar(index: number, value: number) {
    const left = x(index) - barWidth / 2, base = y(0), tip = y(value)
    const direction = value < 0 ? -1 : 1
    const radius = Math.min(4, Math.abs(base - tip), barWidth / 2)
    return `M${left} ${base}V${tip + direction * radius}Q${left} ${tip} ${left + radius} ${tip}H${left + barWidth - radius}Q${left + barWidth} ${tip} ${left + barWidth} ${tip + direction * radius}V${base}Z`
  }

  return <div className="result-plot" ref={ref}>
    {width > 0 && <svg width={width} height={plotHeight} role="group" aria-label={name + (kind === 'line' ? '折线图' : '柱状图')} onPointerLeave={() => setActive(undefined)}>
      {ticks.map(tick => <g key={tick} aria-hidden>
        <line className="result-grid" data-zero={tick === 0 || undefined} x1={margin.left} x2={width - margin.right} y1={y(tick)} y2={y(tick)} />
        <text className="result-tick" x={margin.left - 8} y={y(tick) + 4} textAnchor="end">{formatTick(tick)}</text>
      </g>)}
      {kind === 'line' && active !== undefined && <line className="result-crosshair" x1={x(active)} x2={x(active)} y1={margin.top} y2={plotHeight - margin.bottom} />}
      {kind === 'line' && <path className="result-line" d={line} />}
      {data.map((value, index) => value !== null && (kind === 'bar'
        ? <path key={index} className="result-bar" data-active={active === index || undefined} d={bar(index, value)} />
        : (index === active || index === last || data.length === 1) && <circle key={index} className="result-dot" cx={x(index)} cy={y(value)} r={4} />))}
      {data.map((value, index) => value !== null && (kind === 'line' ? index === last : band >= [...format(value)].length * 8) &&
        <text key={index} className="result-value" x={x(index)} y={y(value) + (value < 0 ? 16 : -8)} textAnchor={kind === 'line' && data.length > 1 ? 'end' : 'middle'} aria-hidden>{format(value)}</text>)}
      {categories.map((category, index) => index % every === 0 && <text key={index} className="result-tick" x={x(index)} y={plotHeight - 10} textAnchor="middle" aria-hidden>{category}</text>)}
      {categories.map((category, index) => <rect key={index} className="result-hit" x={margin.left + band * index} y={margin.top} width={band} height={plotHeight - margin.top - margin.bottom}
        tabIndex={0} role="img" aria-label={`${category}：${data[index] === null ? '无数据' : format(data[index]) + unit}`}
        onPointerMove={() => setActive(index)} onFocus={() => setActive(index)} onBlur={() => setActive(undefined)} />)}
    </svg>}
    {active !== undefined && <div className="result-tip" aria-hidden style={{ left: Math.min(Math.max(x(active), 72), width - 72), top: y(Math.max(0, data[active] ?? 0)) - 10 }}>
      <strong>{data[active] === null ? '无数据' : format(data[active]) + (unit && ' ' + unit)}</strong><span>{categories[active]}</span>
    </div>}
  </div>
}

/** 横条图：类目较多或名称较长时使用，数值直接标在条后，长清单在区域内滚动。 */
function Bars({ categories, data, name, unit = '' }: { categories: string[]; data: (number | null)[]; name: string; unit?: string }) {
  const values = data.filter((value): value is number => value !== null)
  const low = Math.min(0, ...values), span = Math.max(0, ...values) - low || 1
  return <ol className="result-bars" aria-label={name + '条形图'} tabIndex={0}>{categories.map((category, index) => {
    const value = data[index]
    return <li key={index} title={category}>
      <span className="result-bar-name">{category}</span>
      <span className="result-bar-track" aria-hidden>{value !== null && <i data-negative={value < 0 || undefined}
        style={{ insetInlineStart: ((Math.min(0, value) - low) / span * 100) + '%', width: (Math.abs(value) / span * 100) + '%' }} />}</span>
      <strong>{value === null ? '—' : format(value) + (unit && ' ' + unit)}</strong>
    </li>
  })}</ol>
}

/**
 * 图表列表。一张图有多个数值时各画一幅小图，不共用坐标轴，避免量级不同的数值互相压缩；
 * 每张图附数据表，数值不依赖悬停也能读到。
 */
export function ResultCharts({ charts }: { charts: ResultChart[] }) {
  const baseId = useId()
  return <div className="result-charts">{charts.map((chart, position) => {
    const columns = chart.categories.length <= columnLimit && chart.categories.every(category => [...category].length <= 8)
    return <section className="result-chart" key={position} aria-labelledby={baseId + position}>
      <div className="processed-data-head"><h3 id={baseId + position}>{chart.title}</h3><small>{[chart.sectionTitle, chart.dataset].filter(Boolean).join(' · ')}</small></div>
      {chart.series.map(series => <div key={series.name} className="result-series">
        {(chart.series.length > 1 || series.unit) && <small>{series.name}{series.unit && `（${series.unit}）`}</small>}
        {chart.kind === 'line' || columns ? <Plot kind={chart.kind} categories={chart.categories} data={series.data} name={series.name} unit={series.unit} />
          : <Bars categories={chart.categories} data={series.data} name={series.name} unit={series.unit} />}
      </div>)}
      {chart.truncated && <small>类目较多，只绘制前 {chart.categories.length} 项。</small>}
      <details className="rule-flow-disclosure">
        <summary>查看数据表</summary>
        <TableScroll label={chart.title + '的数据表'}><table>
          <thead><tr><th scope="col">{chart.categoryName}</th>{chart.series.map(series => <th scope="col" key={series.name}>{series.name}{series.unit && `（${series.unit}）`}</th>)}</tr></thead>
          <tbody>{chart.categories.map((category, index) => <tr key={index}><th scope="row">{category}</th>
            {chart.series.map(series => <td key={series.name}>{series.data[index] == null ? '—' : format(series.data[index])}</td>)}</tr>)}</tbody>
        </table></TableScroll>
      </details>
    </section>
  })}</div>
}
