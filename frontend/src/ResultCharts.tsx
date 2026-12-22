import { memo } from 'react'

/** 一张图形卡片的描述，与对外图形卡片接口返回的结构一致。html 是可直接嵌入的完整卡片。 */
export type ResultChart = {
  sectionCode: string; sectionTitle: string; dataset: string; title: string; cardType: 'column' | 'bar' | 'line' | 'combo' | 'pie' | 'waterfall' | 'stat'
  categoryName: string; categories: string[]; html: string
}

/**
 * 一张图形卡片。内容由平台生成并已转义，不含脚本；页面显示的与对外接口返回的是同一段 HTML。
 * 内容不变时不重新写入，保留阅读者勾选的指标。
 */
const ChartCard = memo(function ChartCard({ html }: { html: string }) {
  return <div className="result-chart" dangerouslySetInnerHTML={{ __html: html }} />
})

/** 图形卡片列表，一次结果可包含多张卡片。 */
export function ResultCharts({ charts }: { charts: ResultChart[] }) {
  return <div className="result-charts">{charts.map((chart, position) => <ChartCard key={position} html={chart.html} />)}</div>
}
