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

test('parseInlineHtml keeps <br> and newlines as line breaks', () => {
  assert.deepEqual(parseInlineHtml('第一行<br>第二行<br/>第三行'), ['第一行\n第二行\n第三行'])
  assert.deepEqual(parseInlineHtml('要点一\n要点二'), ['要点一\n要点二'])
  assert.equal(stripInlineHtml('甲<br>乙'), '甲\n乙')
})

test('parseInlineHtml maps block tags to line-level spans without stray blank lines', () => {
  const nodes = parseInlineHtml('<h3>风险</h3>\n<p>达成率 <span class="critical">77%</span></p>\n<ul><li>补货</li><li>促销</li></ul>')
  assert.deepEqual(nodes, [
    { tag: 'span', className: 'report-line report-heading', children: ['风险'] },
    { tag: 'span', className: 'report-line', children: ['达成率 ', { tag: 'span', className: 'report-critical', children: ['77%'] }] },
    { tag: 'span', className: 'report-line report-item', children: ['补货'] },
    { tag: 'span', className: 'report-line report-item', children: ['促销'] },
  ])
})

test('parseInlineHtml pairs block closing tags by source name', () => {
  const nodes = parseInlineHtml('<p>前<span class="warning">未闭合</p>后')
  assert.deepEqual(nodes, [
    { tag: 'span', className: 'report-line', children: ['前', { tag: 'span', className: 'report-warning', children: ['未闭合'] }] },
    '后',
  ])
  assert.deepEqual(parseInlineHtml('<span class="line">一</span><span class="heading line">二</span>'), [
    { tag: 'span', className: 'report-line', children: ['一'] },
    { tag: 'span', className: 'report-heading report-line', children: ['二'] },
  ])
})
