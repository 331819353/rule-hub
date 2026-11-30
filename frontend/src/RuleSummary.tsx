export function RuleSummary({ text }: { text: string }) {
  const lines = text.trim().split(/\r?\n/).map(line => line.trim()).filter(Boolean)
  const paragraphs = lines.length === 1 && typeof Intl.Segmenter === 'function'
    ? Array.from(new Intl.Segmenter('zh', { granularity: 'sentence' }).segment(lines[0]), item => item.segment.trim())
    : lines
  return <div className="rule-flow-summary">{paragraphs.map((paragraph, index) =>
    <p className="rule-flow-text" key={index}>{paragraph}</p>,
  )}</div>
}
