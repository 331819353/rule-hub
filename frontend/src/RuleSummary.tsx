// A step heading: a short label of two to six CJK characters before a colon.
const stepHeading = /^([㐀-鿿]{2,6})[：:]\s*(.+)$/s

/**
 * Shows a polished rule summary as a list of business steps. A paragraph that
 * opens with a short heading such as「统计方式：」gets the heading in its own
 * column; older summaries without headings keep the plain paragraph layout,
 * and a single long line is split into sentences.
 */
export function RuleSummary({ text }: { text: string }) {
  const lines = text.trim().split(/\r?\n/).map(line => line.trim()).filter(Boolean)
  const paragraphs = lines.length === 1 && !stepHeading.test(lines[0]) && typeof Intl.Segmenter === 'function'
    ? Array.from(new Intl.Segmenter('zh', { granularity: 'sentence' }).segment(lines[0]), item => item.segment.trim()).filter(Boolean)
    : lines
  return <div className="rule-flow-summary">{paragraphs.map((paragraph, index) => {
    const step = stepHeading.exec(paragraph)
    return step
      ? <p className="rule-flow-step" key={index}><strong>{step[1]}</strong><span className="rule-flow-text">{step[2]}</span></p>
      : <p className="rule-flow-text" key={index}>{paragraph}</p>
  })}</div>
}
