import { Gauge } from 'lucide-react'
import { Badge, Empty, TableScroll } from './ui'
import { ConclusionText, type ConclusionPart } from './TopicConclusion'

type BudgetGroup = {
  period: string
  channel: string
  rows: number
  actualCents: string
  budgetCents: string
  gapCents: string
  attainmentBps: string | null
  through: string
}

type BudgetView = 'overview' | 'periods' | 'channels' | 'largestGaps' | 'trend'

type BudgetEvidence = {
  period?: string
  channel?: string
  sourceRowCount?: number
  dataThrough?: string
}

type BudgetDataset = {
  name: string
  unit?: string
  sectionCode?: string
  conclusions?: { kind: string; summary: string; summaryParts?: ConclusionPart[]; evidence?: BudgetEvidence | BudgetEvidence[] }[]
  grain: 'day' | 'month'
  partial: boolean
  views: BudgetView[]
  gapColors: boolean
  groups: BudgetGroup[]
}

export type VerifiedBudgetResult = { datasets: BudgetDataset[] }

const formatInteger = new Intl.NumberFormat('zh-CN')

function formatHundredths(value: string) {
  const digits = value.replace(/^-/, '').padStart(3, '0')
  const sign = value.startsWith('-') ? '−' : ''
  return sign + formatInteger.format(BigInt(digits.slice(0, -2))) + '.' + digits.slice(-2)
}

function formatPeriod(value: string) {
  const [year, month, day] = value.split('-')
  return year + ' 年 ' + Number(month) + ' 月' + (day ? ' ' + Number(day) + ' 日' : '')
}

const viewTitle: Record<BudgetView, string> = {
  overview: '预算达成总览',
  periods: '分期预算达成',
  channels: '渠道表现',
  largestGaps: '各期预算缺口最大的渠道',
  trend: '渠道达成率走势',
}

function BudgetOverview({ total, color }: { total: BudgetGroup; color: boolean }) {
  const gapTone = color ? (total.gapCents.startsWith('-') ? 'budget-below' : 'budget-met') : undefined
  return <div className="budget-overview">
    <dl className="budget-main-metric">
      <dt><Gauge size={18} aria-hidden="true" />合计达成率</dt>
      <dd className={total.attainmentBps === null ? undefined : gapTone}>{total.attainmentBps === null ? '—'
        : <>{formatHundredths(total.attainmentBps)}<small>%</small></>}</dd>
    </dl>
    <dl className="budget-metrics">
      <div><dt>净收入</dt><dd>{formatHundredths(total.actualCents)}</dd></div>
      <div><dt>预算收入</dt><dd>{formatHundredths(total.budgetCents)}</dd></div>
      <div><dt>预算差额</dt><dd className={gapTone}>{formatHundredths(total.gapCents)}</dd></div>
    </dl>
  </div>
}

function BudgetTable({ groups, title, color }: { groups: BudgetGroup[]; title: string; color: boolean }) {
  const withChannel = groups.some(group => group.channel)
  return <TableScroll label={title}>
    <table aria-label={title} className="verified-budget-table">
      <thead><tr>
        <th scope="col">期间</th>
        {withChannel && <th scope="col">渠道</th>}
        <th scope="col" className="numeric">净收入</th>
        <th scope="col" className="numeric">预算收入</th>
        <th scope="col" className="numeric">预算差额</th>
        <th scope="col" className="numeric">达成率</th>
      </tr></thead>
      <tbody>{groups.map(group => {
        const negative = group.gapCents.startsWith('-')
        const tone = color ? (negative ? 'budget-below' : 'budget-met') : undefined
        return <tr key={JSON.stringify([group.period, group.channel])}>
          <th scope="row">{group.period ? formatPeriod(group.period) : '合计'}</th>
          {withChannel && <td>{group.channel}</td>}
          <td className="numeric">{formatHundredths(group.actualCents)}</td>
          <td className="numeric">{formatHundredths(group.budgetCents)}</td>
          <td className={tone ? 'numeric ' + tone : 'numeric'}>{formatHundredths(group.gapCents)}</td>
          <td className={group.attainmentBps !== null && tone ? 'numeric ' + tone : 'numeric'}>
            {group.attainmentBps === null ? '—' : formatHundredths(group.attainmentBps) + '%'}
          </td>
        </tr>
      })}</tbody>
    </table>
  </TableScroll>
}

function largestGaps(details: BudgetGroup[]) {
  const lowest = new Map<string, bigint>()
  for (const group of details) {
    const gap = BigInt(group.gapCents)
    if (gap < (lowest.get(group.period) ?? 0n)) lowest.set(group.period, gap)
  }
  return details.filter(group => BigInt(group.gapCents) === lowest.get(group.period))
}

function budgetTrendSeries(details: BudgetGroup[]) {
  const channels = new Map<string, BudgetGroup[]>()
  for (const group of details) {
    if (group.attainmentBps === null) continue
    const channel = channels.get(group.channel) ?? []
    channel.push(group)
    channels.set(group.channel, channel)
  }
  return [...channels.entries()].filter(([, groups]) => groups.length > 1)
}

function BudgetTrend({ details, color, asTable }: { details: BudgetGroup[]; color: boolean; asTable: boolean }) {
  const series = budgetTrendSeries(details)
  if (!series.length) return <p className="muted">本次数据未覆盖同一渠道的多个可比较期间。</p>
  if (asTable) return <BudgetTable groups={series.flatMap(([, groups]) => groups)} title={viewTitle.trend} color={color} />
  // Use one scale for every displayed channel. Keep exact amounts as integers
  // until converting the plotted position to a percentage of the track.
  let min = 0n
  let max = 10000n
  for (const [, groups] of series) {
    for (const group of groups) {
      const value = BigInt(group.attainmentBps!)
      if (value < min) min = value
      if (value > max) max = value
    }
  }
  const position = (value: bigint) => Number((value - min) * 10000n / (max - min)) / 100
  const zero = position(0n)
  return <div className="budget-trends">{series.map(([channel, groups]) => <section key={channel}>
    <h6>{channel}</h6>
    <ol>{groups.map((group, index) => {
      const value = BigInt(group.attainmentBps!)
      const previous = index ? BigInt(groups[index - 1].attainmentBps!) : undefined
      const direction = previous === undefined ? '' : value > previous ? '上升' : value < previous ? '下降' : '持平'
      const end = position(value)
      const tone = color ? (group.gapCents.startsWith('-') ? 'budget-below' : 'budget-met') : undefined
      return <li key={group.period}>
        <time dateTime={group.period}>{formatPeriod(group.period)}</time>
        <span className="budget-trend-track" aria-hidden="true">
          <i style={{ insetInlineStart: Math.min(zero, end) + '%', inlineSize: Math.abs(end - zero) + '%' }} />
          <b style={{ insetInlineStart: zero + '%' }} />
        </span>
        <span className={'budget-trend-rate ' + (tone ?? '')}>{formatHundredths(group.attainmentBps!)}%</span>
        <small>{direction}</small>
      </li>
    })}</ol>
  </section>)}</div>
}

function VerifiedBudgetDataset({ dataset, showName, tablesOnly }: { dataset: BudgetDataset; showName: boolean; tablesOnly: boolean }) {
  const periods = dataset.groups.filter(group => group.period && !group.channel)
  const details = dataset.groups.filter(group => group.channel)
  const views = periods.length === 1 && dataset.views.includes('overview')
    ? dataset.views.filter(view => view !== 'periods') : dataset.views
  const coveredThrough = dataset.grain === 'month' ? periods.filter(({ period, through }) => {
    const [year, month] = period.split('-').map(Number)
    const lastDay = new Date(Date.UTC(year, month, 0)).toISOString().slice(0, 10)
    return through && through < lastDay
  }) : []
  const rows: Record<Exclude<BudgetView, 'trend'>, BudgetGroup[]> = {
    overview: dataset.groups.filter(group => !group.period),
    periods,
    channels: details,
    largestGaps: largestGaps(details),
  }
  return <section className="verified-budget-dataset">
    {(showName || dataset.partial) && <div className="inline-heading">
      {showName && <h4>{dataset.unit && dataset.unit !== dataset.name && <span className="muted">{dataset.unit} · </span>}{dataset.name}</h4>}
      {dataset.partial && <small>本次预览展示已核对的样本，汇总仅覆盖这些样本。</small>}
    </div>}
    {views.length > 0 && <div className="verified-budget-views">{views.map(view => <section className="verified-budget-view" data-view={view} key={view}>
      <h5>{viewTitle[view]}</h5>
      {view === 'trend' ? <BudgetTrend details={details} color={dataset.gapColors} asTable={tablesOnly} />
        : view === 'overview' && !tablesOnly && rows.overview.length === 1 && !rows.overview[0].channel
        ? <BudgetOverview total={rows.overview[0]} color={dataset.gapColors} /> : rows[view].length > 0
        ? <BudgetTable groups={rows[view]} title={viewTitle[view]} color={dataset.gapColors} />
        : <p className="muted">{view === 'largestGaps' ? '本次数据中没有低于预算的渠道。' : '当前条件下没有可展示的记录。'}</p>}
    </section>)}</div>}
    {coveredThrough.length > 0 && <p className="muted">
      {coveredThrough.map(group => formatPeriod(group.period) + '的数据截至' + formatPeriod(group.through)).join('，')}。
    </p>}
  </section>
}

function BudgetViews({ verification, tablesOnly = false }: { verification: VerifiedBudgetResult; tablesOnly?: boolean }) {
  const { datasets } = verification
  if (!datasets.length) return <Empty>当前条件下没有可展示的预算结果。</Empty>
  const mixedGrain = new Set(datasets.map(dataset => dataset.grain)).size > 1
  return <div className="verified-budget-effect">
    <p className="verified-budget-caption">
      <Badge tone="success">Oracle 已复算</Badge><span className="muted">金额按原数据单位</span>
      {mixedGrain && <span className="muted">月度和日度数据按各自口径展示。</span>}
    </p>
    {datasets.map((dataset, index) => <VerifiedBudgetDataset dataset={dataset} key={index} tablesOnly={tablesOnly} showName={datasets.length > 1 || !!dataset.unit} />)}
  </div>
}

export function VerifiedBudgetEffect({ verification }: { verification: VerifiedBudgetResult }) {
  return <BudgetViews verification={verification} />
}

export function RuleBudgetPreview({ verification, view }: { verification: VerifiedBudgetResult; view: 'conclusions' | 'data' }) {
  if (!verification.datasets.length) return <Empty>当前条件下没有可展示的预算结果。</Empty>
  if (view === 'data') return <BudgetViews verification={verification} tablesOnly />
  return <div className="verified-budget-effect">
    <p className="verified-budget-caption"><Badge tone="success">Oracle 已复算</Badge></p>
    {verification.datasets.map((dataset, index) => <section className="verified-budget-dataset" key={index}>
      {(verification.datasets.length > 1 || dataset.unit) && <h4>{dataset.unit && dataset.unit !== dataset.name && dataset.unit + ' · '}{dataset.name}</h4>}
      {dataset.partial && <small>结论仅覆盖本次已核对的样本。</small>}
      {dataset.conclusions?.length ? <ul className="rule-flow-notes">{dataset.conclusions.map((item, i) => <li key={i}>
        <ConclusionText text={item.summary} parts={dataset.gapColors ? item.summaryParts : undefined} />
      </li>)}</ul> : <Empty>本次预览暂无已复核的预算结论。</Empty>}
    </section>)}
  </div>
}
