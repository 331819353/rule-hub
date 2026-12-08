import assert from 'node:assert/strict'
import test from 'node:test'
import { parseInlineHtml, stripInlineHtml } from './conclusionHtml.ts'

test('parseInlineHtml renders allowlisted inline styles, badges, and markdown bold safely', () => {
  const input = '**总览**：达成率 <span class="badge critical" style="color:#d93025;background-color:#fbeaf0;font-weight:bold;font-size:14px;font-family:&#39;Microsoft YaHei&#39;, sans-serif">77.77%</span>（低于 &lt;90%）'
  const nodes = parseInlineHtml(input)
  assert.deepEqual(nodes, [
    { tag: 'strong', children: ['总览'] },
    '：达成率 ',
    {
      tag: 'span',
      className: 'report-badge report-critical',
      style: {
        color: '#d93025',
        backgroundColor: '#fbeaf0',
        fontWeight: 'bold',
        fontSize: '14px',
        fontFamily: "'Microsoft YaHei', sans-serif",
      },
      children: ['77.77%'],
    },
    '（低于 <90%）',
  ])
  assert.equal(stripInlineHtml(input), '总览：达成率 77.77%（低于 <90%）')
})

test('parseInlineHtml strips dangerous tags, attributes, and disallowed styles', () => {
  const xss = '<span class="warning evil" onclick="alert(1)" style="color:orange;position:fixed;background:url(x)">提醒</span><script>alert(1)</script><img src=x onerror=alert(1)><a href="javascript:alert(1)">纯文本</a>'
  const nodes = parseInlineHtml(xss)
  assert.deepEqual(nodes, [
    {
      tag: 'span',
      className: 'report-warning',
      style: { color: 'orange' },
      children: ['提醒'],
    },
    '纯文本',
  ])
  assert.equal(stripInlineHtml('达成率 <90% 且 >60 天'), '达成率 <90% 且 >60 天')
})
