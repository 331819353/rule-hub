import { Guidance } from './ui'

export type RuleDiagnostic = { kind: string; message: string; ruleId?: string; datasetId?: string; field?: string }

// Show each compiler decision with its dataset, preserving the distinction between
// skipped rules and rules that ran with an inferred field in the supplied message.
export function RuleDiagnostics({ items, datasets = [] }: {
  items?: RuleDiagnostic[]
  datasets?: { datasetId?: unknown; name?: unknown }[]
}) {
  if (!items?.length) return null
  return <Guidance tone="warning"><strong>规则执行提示</strong>
    <ul>{items.map((item, index) => {
      const dataset = datasets.find(dataset => dataset.datasetId === item.datasetId)
      const name = dataset?.name || item.datasetId
      return <li key={index}>{name ? String(name) + ' · ' : ''}{item.message}</li>
    })}</ul>
  </Guidance>
}
