import { arr, obj, opt, str, type Static } from '@earendil-works/pi-schema'
import { CandidateValidationError } from './agent-workflow.js'

const fieldLabels: Record<string, string> = {
  unit: '分析单元', dataset: '数据集', grain: '粒度', period: '期间', channel: '渠道',
  netRevenue: '净收入', budgetRevenue: '预算收入', budgetGap: '预算差额', attainmentRate: '达成率',
  budgetStatus: '预算状态', dataThrough: '数据截至', sourceRowCount: '源记录数',
}
const metricFields = new Set(['netRevenue', 'budgetRevenue', 'budgetGap', 'attainmentRate', 'budgetStatus', 'sourceRowCount'])
const reference = /\{\{(r[1-9][0-9]*)\.([A-Za-z]+)\}\}/g

export const topicReportParameters = obj({
  title: str({ description: '中文业务题名。纯文字即可；标题需要日期时使用 {{rN.period}}，不直接抄数字。' }),
  sections: arr(obj({
    heading: str({ description: '板块标题，可引用期间或截止日。例如「{{r8.period}}渠道表现」，替换为实际已读 ID。' }),
    layout: str({ description: 'paragraphs、bullets 或 table' }),
    items: opt(arr(str(), { description: '段落或要点，每项一段，数值和日期使用 {{rN.field}}。' })),
    fields: opt(arr(str(), { description: '证据表的字段顺序。可选 ' + Object.keys(fieldLabels).join('、') })),
    rowIds: opt(arr(str(), { description: '证据表使用的已读取记录 ID，按展示顺序排列。每一行来自一条记录。' })),
    columns: opt(arr(str(), { description: '中文表头。使用 fields 时可省略，自动采用对应的中文名称。' })),
    rows: opt(arr(arr(str()), { description: '自定义表格的逐格文字。使用 fields 和 rowIds 时省略。' })),
  })),
})

export const topicTableGuidance = `逐行引用的表格优先使用 submit_topic_conclusion 的 fields 和 rowIds。fields 是同一行中需要展示的字段名数组，rowIds 是按业务顺序选取的已读取记录 ID 数组。这种方式会逐格生成精确引用和相应中文表头，不必抄写单元格或原始数字。不同粒度、不同口径分别成表。跨渠道比较前核对同一期间的全部可比渠道，“期间合计”和“全部合计”均不是渠道。若同一问题需要多个证据行，先读取相应证据，缺少指定粒度或期间时明确说明缺口。标题、说明和结论仍按 topicDesign 写，标题中的年份、月日等数字也必须通过证据引用。只有已读证据才能支持业务判断。`

function invalid(code: string, path: string, hint: string): never {
  throw new CandidateValidationError(code, path + '：' + hint)
}

type TopicEvidence = ReadonlySet<string> | ReadonlyMap<string, readonly string[]>

// Offsets follow the verified row contract passed to the writer. Keep the
// exact integer hundredths for sign checks, including very large amounts.
const comparableFields = new Map(Object.entries({ netRevenue: 3, budgetRevenue: 4, budgetGap: 5, attainmentRate: 6, sourceRowCount: 9 }))
const directionWords = /上涨|上升|上行|上扬|回升|走高|增长(?!率|额|量|目标|空间)|增加|提高|提升(?!空间)|升至|增至|扩大|扩张|下跌|下滑|下降|下行|回落|走低|减少|降低|降至|跌至|缩小|收窄|持平|保持不变|维持不变/gu
const upWords = /^(?:上涨|上升|上行|上扬|回升|走高|增长|增加|提高|提升|升至|增至|扩大|扩张)$/u
const flatWords = /持平|不变/u
const timeComparison = /同比|环比|(?:较|比|高于|低于|超过)上(?:一)?(?:个)?(?:期|月|日|年)|较(?:昨日|去年同期)|与(?:上期|上月|去年同期)(?:的.*)?(?:相比|持平)/u

function correctBasePeriod(sentence: string, previous: string, current: string) {
  const monthly = current.length === 7
  if (previous.length !== current.length || !/^\d{4}-\d\d(?:-\d\d)?$/.test(previous) ||
    !/^\d{4}-\d\d(?:-\d\d)?$/.test(current) || previous >= current) return false
  const before = new Date(previous + (monthly ? '-01' : '') + 'T00:00:00Z')
  const now = new Date(current + (monthly ? '-01' : '') + 'T00:00:00Z')
  if (!Number.isFinite(before.getTime()) || !Number.isFinite(now.getTime())) return false
  if (/同比|去年同期|上年同期|上年|上一年/u.test(sentence)) {
    return now.getUTCFullYear() === before.getUTCFullYear() + 1 && current.slice(4) === previous.slice(4)
  }
  const monthDelta = (now.getUTCFullYear() - before.getUTCFullYear()) * 12 + now.getUTCMonth() - before.getUTCMonth()
  if (/上月|上个月|上一月/u.test(sentence) || monthly && timeComparison.test(sentence)) {
    return monthDelta === 1 && (monthly || now.getUTCDate() === before.getUTCDate())
  }
  if (/昨日|上日|上一日/u.test(sentence) || !monthly && timeComparison.test(sentence)) {
    return !monthly && now.getTime() - before.getTime() === 86400000
  }
  return true
}

function checkTemporalClaims(text: string, path: string, visible: TopicEvidence, sourceById: ReadonlyMap<string, string>) {
  for (const sentence of text.split(/[。！？；;\n]/u)) {
    // A statement that explicitly says the comparison is unavailable is not
    // a claim of a change. Keep separate assertions in the same item active.
    const asserted = sentence.split(/[，,]/u).filter(part =>
      !/(?:无法|不能|难以|不足以|尚未)(?:判断|确定|确认|比较|计算|证实|核实)/u.test(part) &&
      !/^\s*(?:建议|可考虑|若要|如果|有待)/u.test(part)).join('，')
    const words = [...asserted.matchAll(directionWords)].map(match => match[0])
    const explicitBaseline = timeComparison.test(asserted)
    if (!words.length && explicitBaseline) {
      if (/高于|超过|高出/u.test(asserted)) words.push('上升')
      else if (/低于|低过/u.test(asserted)) words.push('下降')
    }
    if (!words.length) continue
    const refs = [...asserted.matchAll(reference)].filter(match => comparableFields.has(match[2]))
    const ids = [...new Set(refs.map(match => match[1]))]
    const periods = new Set('get' in visible ? ids.map(id => visible.get(id)?.[1]).filter(Boolean) : [])
    // A heading, recommendation or within-period comparison can contain the
    // same words without making a temporal claim.
    if (!explicitBaseline && periods.size < 2) continue
    const fail = (detail: string): never => invalid('topic_comparison_evidence', path,
      detail + '。若设计没有要求变化判断，请移除；需要时把每项变化单独成句，引用同一数据集、渠道和指标的基期及本期数值。')
    const fields = new Set(refs.map(match => match[2]))
    if (!('get' in visible) || fields.size !== 1 || ids.length !== 2) {
      fail('变化描述缺少明确的同一指标两期引用，或同时混入多个指标或期间')
      continue
    }
    const [field] = fields
    const [first, second] = ids.map(id => visible.get(id))
    if (!first || !second || !sourceById.has(first[0]) || sourceById.get(first[0]) !== sourceById.get(second[0]) || first[2] !== second[2]) {
      fail('两条依据不属于同一来源和渠道')
      continue
    }
    const [previous, current] = first[1] < second[1] ? [first, second] : [second, first]
    if (!correctBasePeriod(asserted, previous[1], current[1])) fail('两条依据的期间与所写的比较基准不符')
    const index = comparableFields.get(field)!
    const numbers = [previous[index], current[index]].map(value => {
      if (!/^-?\d+(?:\.\d{2})?%?$/.test(value)) fail('所引用指标没有可比较的数值')
      return BigInt(value.replace(/[.%]/g, ''))
    })
    if (field === 'budgetGap' && /缺口|缺额|短缺/u.test(asserted)) {
      // A deficit is the magnitude below zero. A surplus has no shortfall.
      for (let i = 0; i < numbers.length; i++) numbers[i] = numbers[i] < 0n ? -numbers[i] : 0n
    } else if (field === 'budgetGap' && /收窄|缩小|扩大/u.test(asserted)) {
      for (let i = 0; i < numbers.length; i++) numbers[i] = numbers[i] < 0n ? -numbers[i] : numbers[i]
    }
    const sign = numbers[1] > numbers[0] ? 1 : numbers[1] < numbers[0] ? -1 : 0
    if (words.some(word => sign !== (upWords.test(word) ? 1 : flatWords.test(word) ? 0 : -1))) {
      fail('所写方向与时间顺序上的已核对数据相反：' + previous[1] + ' ' + previous[index] + '，' + current[1] + ' ' + current[index])
    }
  }
}

// Only a full calendar date explicitly anchored to one already cited record
// can be spelled as a reference on the writer's behalf. Never infer a year,
// period, metric, evidence row or field from a numeric fragment.
function groundCitedDate(text: string, ids: Iterable<string>, evidence: TopicEvidence) {
  if (!('get' in evidence)) return text
  const anchors = new Set([...ids, ...Array.from(text.matchAll(reference), match => match[1])])
  if (anchors.size !== 1) return text
  const [id] = anchors
  const row = evidence.get(id)
  if (!row) return text
  const fullDate = /(?<![\w./%+−-])(?:(\d{4})-(\d{2})-(\d{2})|(\d{4})年(\d{1,2})月(\d{1,2})日)(?![\w./%+−-])/gu
  return text.replace(fullDate, (raw, y, m, d, cy, cm, cd, offset) => {
    const value = y ? raw : [cy, cm.padStart(2, '0'), cd.padStart(2, '0')].join('-')
    const cutoff = /(?:截至|截止)(?:于|至)?\s*$/u.test(text.slice(0, offset))
    const field = cutoff ? 'dataThrough' : 'period'
    return row[cutoff ? 8 : 1] === value ? '{{' + id + '.' + field + '}}' : raw
  })
}

export function validateTopicReport(candidate: Static<typeof topicReportParameters>, visibleIds: TopicEvidence, sourceById: ReadonlyMap<string, string> = new Map()) {
  let hasMetric = false
  const bareNumbers: { path: string; digit: string }[] = []
  function checkId(id: string, path: string) {
    if (!visibleIds.has(id)) invalid('topic_evidence_id', path, '记录 ' + id.slice(0, 32) + ' 不在已读取的证据中，需要其他依据时先查询。')
  }
  function checkField(field: string, path: string) {
    if (!Object.hasOwn(fieldLabels, field)) invalid('topic_evidence_field', path,
      '字段 ' + field.slice(0, 32) + ' 无效。可用字段为 ' + Object.keys(fieldLabels).join('、') + '。')
  }
  function checkText(text: string, maxBytes: number, path: string, ids: Iterable<string> = []) {
    const grounded = groundCitedDate(text, ids, visibleIds)
    const trimmed = grounded.trim()
    if (!trimmed || Buffer.byteLength(trimmed) > maxBytes) invalid('topic_text_size', path, '请填入非空文本，最多 ' + maxBytes + ' 字节。')
    for (const [, id, field] of trimmed.matchAll(reference)) {
      checkId(id, path)
      checkField(field, path)
      if (metricFields.has(field)) hasMetric = true
    }
    const literal = trimmed.replace(reference, '')
    const digit = literal.match(/\p{Nd}+/u)
    if (digit && bareNumbers.length < 8) bareNumbers.push({ path, digit: digit[0].slice(0, 16) })
    if (/[{}<>]/u.test(literal)) invalid('topic_reference_syntax', path, '证据引用须写成 {{rN.field}}，正文不支持 HTML 或额外的大括号。')
    checkTemporalClaims(grounded, path, visibleIds, sourceById)
    return grounded
  }
  const title = checkText(candidate.title, 240, 'title')
  hasMetric = false
  if (!candidate.sections.length || candidate.sections.length > 10) invalid('topic_section_count', 'sections', '须有一到十个板块。')
  const sections = candidate.sections.map((block, index) => {
    const path = 'sections[' + index + ']'
    let items = block.items ?? []
    let columns = block.columns ?? []
    let rows = block.rows ?? []
    const fields = block.fields ?? []
    const ids = block.rowIds ?? []
    const heading = checkText(block.heading, 180, path + '.heading', ids)
    if (fields.length || ids.length) {
      if (block.layout !== 'table' || rows.length || fields.length < 2 || fields.length > 8 || ids.length < 1 || ids.length > 16 ||
        (columns.length && columns.length !== fields.length)) {
        invalid('topic_evidence_table_shape', path, '证据表需二到八个 fields 和一到十六个 rowIds；rows 留空，若填写 columns 须与 fields 等长。')
      }
      fields.forEach((field, i) => checkField(field, path + '.fields[' + i + ']'))
      ids.forEach((id, i) => checkId(id, path + '.rowIds[' + i + ']'))
      columns = columns.length ? columns : fields.map(field => fieldLabels[field])
      rows = ids.map(id => fields.map(field => '{{' + id + '.' + field + '}}'))
    }
    if (block.layout === 'table') {
      if (items.length || columns.length < 2 || columns.length > 8 || !rows.length || rows.length > 16) {
        invalid('topic_table_shape', path, '表格须有二到八列、一到十六行，items 留空。亦可改用 fields 和 rowIds。')
      }
      columns = columns.map((column, i) => checkText(column, 180, path + '.columns[' + i + ']'))
      rows = rows.map((row, r) => {
        if (row.length !== columns.length) invalid('topic_table_shape', path + '.rows[' + r + ']', '该行的单元格数须与表头一致。')
        const anchors = row.flatMap(cell => Array.from(cell.matchAll(reference), match => match[1]))
        return row.map((cell, c) => checkText(cell, 500, path + '.rows[' + r + '][' + c + ']', anchors))
      })
    } else {
      if (!['paragraphs', 'bullets'].includes(block.layout) || !items.length || items.length > 12 || columns.length || rows.length) {
        invalid('topic_narrative_shape', path, '段落和要点须使用 paragraphs 或 bullets，提供一到十二个 items，并将表格字段留空。')
      }
      items = items.map((item, i) => checkText(item, 900, path + '.items[' + i + ']'))
    }
    return { heading, layout: block.layout, items, columns, rows }
  })
  if (bareNumbers.length) {
    const places = bareNumbers.map(({ path, digit }) => path + ' 中的 ' + digit).join('、')
    invalid('topic_unreferenced_number', places, '请一次修正这些位置。将整个日期或数值替换成已读行的 {{rN.period}}、{{rN.dataThrough}} 或指标引用；标题可用不含数字的业务名称。')
  }
  if (!hasMetric) invalid('topic_missing_metric', 'sections', '至少引用一个已核验指标。')
  return { title, sections }
}
