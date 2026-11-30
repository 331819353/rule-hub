import { Badge, TableScroll } from './ui'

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

type BudgetDataset = {
  name: string
  unit?: string
  sectionCode?: string
  conclusions?: { kind: string; summary: string }[]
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

function BudgetTrend({ details }: { details: BudgetGroup[] }) {
  const channels = new Map<string, BudgetGroup[]>()
  for (const group of details) {
    if (group.attainmentBps === null) continue
    const channel = channels.get(group.channel) ?? []
    channel.push(group)
    channels.set(group.channel, channel)
  }
  const series = [...channels.entries()].filter(([, groups]) => groups.length > 1)
  if (!series.length) return <p className="muted">本次数据未覆盖同一渠道的多个可比较期间。</p>
  return <ul className="rule-flow-notes">{series.map(([channel, groups]) => {
    const first = groups[0]
    let previous = BigInt(first.attainmentBps!)
    const directions = groups.slice(1).map(group => {
      const next = BigInt(group.attainmentBps!)
      const direction = next > previous ? '上升' : next < previous ? '下降' : '持平'
      previous = next
      return direction
    })
    return <li key={channel}><strong>{channel}</strong>在{formatPeriod(first.period)}的达成率为 {formatHundredths(first.attainmentBps!)}%
      {groups.slice(1).map((group, index) => <span key={group.period}>，{formatPeriod(group.period)}{directions[index]}至 {formatHundredths(group.attainmentBps!)}%</span>)}。
    </li>
  })}</ul>
}

function VerifiedBudgetDataset({ dataset, showName }: { dataset: BudgetDataset; showName: boolean }) {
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
    {views.length > 0 && <div className="verified-budget-views">{views.map(view => <section className="verified-budget-view" key={view}>
      <h5>{viewTitle[view]}</h5>
      {view === 'trend' ? <BudgetTrend details={details} /> : rows[view].length > 0
        ? <BudgetTable groups={rows[view]} title={viewTitle[view]} color={dataset.gapColors} />
        : <p className="muted">本次数据中没有低于预算的渠道。</p>}
    </section>)}</div>}
    {coveredThrough.length > 0 && <p className="muted">
      {coveredThrough.map(group => formatPeriod(group.period) + '的数据截至' + formatPeriod(group.through)).join('，')}。
    </p>}
  </section>
}

export function VerifiedBudgetEffect({ verification }: { verification: VerifiedBudgetResult }) {
  const { datasets } = verification
  const mixedGrain = new Set(datasets.map(dataset => dataset.grain)).size > 1
  return <div className="verified-budget-effect">
    <p className="verified-budget-caption">
      <Badge tone="success">Oracle 已复算</Badge><span className="muted">金额按原数据单位</span>
      {mixedGrain && <span className="muted">月度和日度数据按各自口径展示。</span>}
    </p>
    {datasets.map((dataset, index) => <VerifiedBudgetDataset dataset={dataset} key={index} showName={datasets.length > 1 || !!dataset.unit} />)}
  </div>
}
