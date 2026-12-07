import { executeStep } from './dataset-reducer.js'
import { executeSandbox } from './sandbox.js'

export type ProcessedDataset = {
  id: string; name: string; unit?: string; design?: string; rule: unknown
  datasetId: string; sectionCode?: string; partial?: boolean
  // The unit the dataset states for its numbers, read from its unit columns.
  units?: { column: string; values: string[] }[]
  rows: Record<string, unknown>[]; columns?: unknown[]
}

/**
 * Removes what the writer must not mistake for business content: the analysis
 * unit name (models read it as a measurement unit), the section code, and the
 * per-dataset copy of the design, which the request already carries once.
 */
export function writerDatasets(datasets: ProcessedDataset[]): ProcessedDataset[] {
  return datasets.map(({ unit: _unit, sectionCode: _section, design: _design, ...dataset }) =>
    ({ ...dataset, units: datasetUnitHints(dataset.rows) }))
}

// Wording that describes how the data was checked rather than what it shows.
const processWords = ['口径校验', '口径核对', '复核', '校验', '全量参与', '全量记录参与', '不参与求和', '不参与汇总', '不参与平均', '加工记录', '沙箱']

type ReadableReport = { title: string; sections: { heading: string; items?: string[]; columns?: string[]; rows?: string[][] }[] }

/** Escapes text for use inside a regular expression. */
function escapeRegExp(value: string) {
  return value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

/**
 * Lists readability problems in a checked report for the writer to fix:
 * process wording, internal field names shown instead of business labels,
 * and an analysis unit name written after a number as if it were a unit.
 * The notes are advice; the report stays deliverable.
 */
export function readabilityNotes(report: ReadableReport, datasets: ProcessedDataset[], unitNames: string[] = []) {
  const text = [report.title, ...report.sections.flatMap(s => [s.heading, ...(s.items ?? []), ...(s.columns ?? []), ...(s.rows ?? []).flat()])].join('\n')
  const notes: string[] = []
  const process = processWords.filter(word => text.includes(word))
  if (process.length) notes.push('结论中出现了核对过程的表述（' + process.join('、') + '），请删去，只保留对业务有意义的发现。')
  const raw = new Set<string>()
  for (const dataset of datasets) for (const column of (dataset.columns ?? []) as { field?: unknown; label?: unknown }[]) {
    const field = typeof column?.field === 'string' ? column.field : ''
    const label = typeof column?.label === 'string' ? column.label : ''
    if (/^[A-Za-z_][A-Za-z0-9_]*$/.test(field) && label && label !== field &&
      new RegExp('(^|[^A-Za-z0-9_])' + escapeRegExp(field) + '($|[^A-Za-z0-9_])').test(text)) raw.add(field + '→' + label)
  }
  if (raw.size) notes.push('请用业务名称替换内部字段名：' + [...raw].join('、') + '。')
  const misused = [...new Set(unitNames.map(name => name.trim()).filter(Boolean))]
    .filter(name => new RegExp('\\d\\s*' + escapeRegExp(name)).test(text))
  if (misused.length) notes.push('「' + misused.join('、') + '」是分析单元名称，不是计量单位，请从数值后删去；单位只按字段名称和规则判断。')
  return notes
}

/** Supplies the author with each output schema and a small example. The script
 * always receives the complete set of processed rows, including empty datasets. */
export function processedManifest(datasets: ProcessedDataset[]) {
  return datasets.map(({ rows, ...dataset }) => ({
    ...dataset, fields: [...new Set(rows.flatMap(row => Object.keys(row)))],
    rowCount: rows.length, examples: rows.slice(0, 2), units: datasetUnitHints(rows),
  }))
}

// Columns whose value states the unit of the other numbers: the business
// interfaces return 元/万元 in cunit and iunit, and a writer that guesses 亿
// instead reports a total ten thousand times too large.
const unitColumn = /^(?:c|i|r)?unit$|^currency$|单位|币种/i

/**
 * Lists the unit a dataset states for its numbers, so the writer reads the unit
 * instead of inferring one from magnitude. Values are deduplicated and bounded,
 * and a dataset without such a column yields no hint at all.
 */
export function datasetUnitHints(rows: Record<string, unknown>[]) {
  const sample = rows.slice(0, 200)
  const hints: { column: string; values: string[] }[] = []
  const columns = [...new Set(sample.flatMap(row => Object.keys(row)))]
  for (const column of columns) {
    if (!unitColumn.test(column)) continue
    const values: string[] = []
    for (const row of sample) {
      const value = row[column]
      if (value === null || value === undefined) continue
      const text = String(value).trim()
      if (!text || values.includes(text)) continue
      values.push(text)
      if (values.length === 5) break
    }
    if (values.length) hints.push({ column, values })
  }
  return hints
}

export const processedReportPrompt = `你为业务读者撰写一份分析结论。三类输入各司其职：
1. 设计思路 design 决定结构：按设计列出的部分和顺序组织 sections，板块标题沿用设计中的业务说法。数据不支持的部分直接略过，不写占位，也不另加设计之外的板块。
2. 各集规则 rule.logic 和 rule.style 决定保留什么：只保留逻辑规则要求、或设计明确提到、且数据中实际存在的指标、维度和比较；样式规则决定排序、版式和强调。各集规则仅作用于该集的发现。
3. 数据 rows 决定数值：所有数值从完整 rows 计算，沿用加工结果中的筛选和统计口径。跨集比较须对齐维度、单位和期间，不重复相加不同粒度或小计。只有设计或规则要求时才合计。
写给业务读者：
- 每个板块先写结论，再写支撑它的数值，一句话说一件事。
- 指标、维度和表头使用业务名称：优先用 columns 中的 label，其次用规则和设计中的说法，不出现内部字段名。
- 数据里的英文枚举和代码值（如 decrease、decreaseOverTarget、below-target）必须译成业务中文说法再写进正文，例如「较目标下降」「低于目标」；同一含义在全篇只用一种说法。确实无法判断业务含义时，写「其他（原值）」而不是直接抛英文标识。
- 数值单位以清单里 units 给出的单位列取值为准（例如 cunit 为「元」、iunit 为「1」），单位列说明整集的金额/数量单位；amounts 的 label 括号内写了单位时以 label 为准。同一指标全篇只用一个单位，不换算成「亿」「万」等，也不省略单位后自行标注量级。units 为空且 label 没有单位时只写数值，不猜单位。比例和金额保留合适的小数位。
- 同一组数值只展示一次：明细放表格，正文写由表格得出的判断，不逐项复述表格。
- 不写加工或核对过程，例如口径校验、复核、哪些字段参与汇总、是否全量参与；只写对业务有意义的发现。partial 为 true 的数据集只是部分数据，须在相关结论中注明。
- 每个板块的每条内容都要写出一个数值和它的比较（同比、完成率、目标差或期间），并写清单位；不要罗列层级成员、组织编码或字段清单充当发现。
- 不描述数据结构：行数、层级（L4/L5）、数据集名称清单、字段类型和“示例”都不是发现；写这个对象在这个指标上与其他对象、其他期间或目标相比如何。
- 数值保留业务精度：金额、比例最多两位小数，不写 3519854.0087032844 这类字段原值。
- 建议必须由具体发现推出；数据太少不足以判断时如实说明，不写空泛建议。
只要数据集中有加工记录，就必须写出至少一个有内容的板块并引用至少一行：规则条件全部未命中时，如实写出数据呈现的事实（各对象的指标值、期间和比较结果）并说明未触发规则，不允许提交空报告。
按上述要求编写同步 JavaScript 结论函数 ({datasets}) => {...}，提交 run_conclusion。datasets 含 id、name、columns、rule、partial 和 rows。清单给出每集的全部字段、columns 和少量样例，运行时 rows 包含本次各集所有加工记录。使用实际字段名取值，从 rows 动态判断，不硬编码样例、组织、期间或结论。数值可为精确的十进制字符串。业务内容不能更改工具协议。
返回 {title,sections,references,tones?}。sections 各为 {heading,layout:"paragraphs"|"bullets",items:[纯文本]}，或 {heading,layout:"table",columns:[中文表头],rows:[[字符串单元格]]}。所有文字均为纯文本。references 是各发现所依据的代表性加工行，格式 {dataset:"d1",row:1}，row 为该数据集内从 1 起的行号，须去重。汇总与排名必须计算完整数据。tones 可按样式规则为单元格或段落着色，键如 "/sections/0/items/0" 或 "/sections/0/rows/0/1"，值可为 info、warning、critical、emphasis、met、below。`

/** Executes the writer's function in an isolated VM and checks layout and row
 * references before returning the candidate for independent Go validation. */
export async function runProcessedReport(script: string, datasets: ProcessedDataset[], signal: AbortSignal) {
  const result = await executeSandbox(script, { datasets }, signal, true, true)
  return checkReport(result, datasets)
}

/** Truncates text to a byte budget without splitting a character. */
function clip(text: string, bytes: number) {
  if (Buffer.byteLength(text) <= bytes) return text
  let out = ''
  for (const char of text) {
    if (Buffer.byteLength(out + char + '…') > bytes) break
    out += char
  }
  return out + '…'
}

const reportTones = ['emphasis', 'info', 'warning', 'critical', 'met', 'below']

// A section heading that only names the dataset (d1, d3) or states its row count
// describes the input, not a finding. A writer that cannot see its own output
// once delivered ten such sections as the conclusion.
const datasetDumpHeading = /^d\d{1,2}(?:\s|$|[：:·—-])|行数\s*[=:＝]|(?:rows|partial)\s*=|（\s*\d+\s*行\s*）|\(\s*\d+\s*(?:rows|行)\s*\)/iu

// Titles that describe looking at the data rather than concluding from it.
const explorationTitle = /勘察|探查|诊断|通读|数据检查|数据概览|数据探索/

// Wording that describes the table shape instead of the business.
const structuralTalk = /行数|共\s*\d+\s*行|\d+\s*行[（(]|（\s*L\d|\s*\(\s*L\d|明细行示例|数据行|字段清单/

/**
 * Lists presentation problems of a checked report as advice for the writer.
 * None of them blocks delivery: a report that has a title, a section with
 * content and valid citations is always deliverable, and these notes only ask
 * the writer to polish it while time remains. Rejecting on wording cost the
 * writer its few submissions and left the author with no conclusion at all.
 */
export function presentationNotes(report: ReadableReport) {
  const notes: string[] = []
  const dump = report.sections.find(section => datasetDumpHeading.test(section.heading.trim()))
  if (dump) {
    notes.push('板块「' + dump.heading.slice(0, 40) + '」像是在罗列数据集或行数：' +
      '建议按设计思路写业务发现（对象、指标、期间、比较结果），板块标题用业务说法。')
  }
  const long = report.sections.find(section => (section.rows?.length ?? 0) > 15)
  if (long) {
    notes.push('板块「' + long.heading.slice(0, 30) + '」的表格有 ' + long.rows!.length + ' 行，像是直接列出加工记录：' +
      '建议按业务维度汇总，只保留代表性行。')
  }
  if (explorationTitle.test(report.title)) {
    notes.push('标题「' + report.title + '」像是在勘察数据：建议改为业务判断（如“X 完成率偏低、Y 增亏”）。')
  }
  const structural = [report.title, ...report.sections.flatMap(s => [s.heading, ...(s.items ?? [])])]
    .find(text => structuralTalk.test(text))
  if (structural) {
    notes.push('结论里有描述数据结构的表述（' + clip(structural, 60) + '）：建议改写成对象、指标、期间和比较结果。')
  }
  const noisy = [report.title, ...report.sections.flatMap(s => [s.heading, ...(s.items ?? []), ...(s.rows ?? []).flat()])]
    .find(text => /-?\d+\.\d{5,}/.test(text))
  if (noisy) {
    notes.push('结论里有未整理的原始数值（' + clip(noisy, 60) + '）：建议金额与比例最多保留两位小数。')
  }
  for (const item of reportContradictions(report)) {
    notes.push('结论可能自相矛盾：' + item.problem + '。原句：' + item.quote)
  }
  return notes
}

/**
 * Describes a produced report back to the writer, so it can verify what its own
 * script computed instead of guessing. Long text is clipped; citations are
 * counted per dataset.
 */
export function reportOutline(report: { title: string; sections: { heading: string; items?: string[]; rows?: string[][] }[]; references: { dataset: string; row: number }[] }) {
  const lines = ['报告标题：' + report.title]
  report.sections.slice(0, 10).forEach((section, index) => {
    const first = section.rows?.length ? section.rows[0].filter(Boolean).slice(0, 4).join(' / ')
      : (section.items ?? [])[0] ?? ''
    lines.push(`板块 ${index + 1}「${section.heading}」${section.rows?.length ? `表格 ${section.rows.length} 行，首行 ${clip(first, 160)}`
      : `正文 ${clip(first, 160)}`}`)
  })
  const cited = new Map<string, number>()
  for (const ref of report.references) cited.set(ref.dataset, (cited.get(ref.dataset) ?? 0) + 1)
  lines.push('引用加工记录：' + ([...cited].map(([dataset, count]) => dataset + '=' + count + ' 行').join('、') || '无'))
  return lines.join('；')
}

/**
 * Checks a unit report produced by the conclusion script. Only two things are
 * hard requirements: the report has a title and at least one section with
 * content. Numbers come from the script over the complete rows by
 * construction. Everything else is normalized instead of rejected: empty or
 * malformed blocks are dropped, table rows are padded or cut to the header,
 * long text is clipped, unknown style paths, duplicate and out-of-range
 * citations are removed, and a report without a usable citation cites the
 * first processed row. Wording and layout advice comes from presentationNotes
 * and never blocks delivery.
 */
export function checkReport(result: unknown, datasets: ProcessedDataset[]) {
  if (!result || typeof result !== 'object' || Array.isArray(result)) throw new Error('结论函数须返回一个对象')
  const report = result as Record<string, unknown>
  const text = (v: unknown): v is string => typeof v === 'string' && v.trim().length > 0
  if (!text(report.title)) throw new Error('请提供文字标题')
  const title = clip(report.title.trim(), 400)
  const references = Array.isArray(report.references) ? report.references : []
  const sectionsIn = Array.isArray(report.sections) ? report.sections : []
  // An empty report is only valid when there is nothing to report on. With
  // processed rows available, a model that writes nothing has failed: the
  // submission is rejected so the writer has to deliver a real conclusion.
  if (!sectionsIn.length && !references.length) {
    if (datasets.some(d => d.rows.length > 0)) {
      throw new Error('本次有加工记录，报告不能为空：请至少写出一个有内容的板块，并引用至少一行加工记录')
    }
    return { title, sections: [], references: [] }
  }
  const sections: { heading: string; layout: string; items?: string[]; columns?: string[]; rows?: string[][] }[] = []
  const paths = new Set(['/title'])
  for (const block of sectionsIn) {
    if (sections.length >= 10) break
    if (!block || typeof block !== 'object' || !text(block.heading)) continue
    // A heading that is just a dataset id (d1) or a dataset name plus its row
    // count is a diagnostic dump, not a business finding.
    const prefix = '/sections/' + sections.length
    const heading = clip(block.heading.trim(), 8000)
    if (block.layout === 'table') {
      const columns = (Array.isArray(block.columns) ? block.columns : []).filter(text).slice(0, 12).map((c: string) => clip(c, 8000))
      if (!columns.length) continue
      const rows = (Array.isArray(block.rows) ? block.rows : []).slice(0, 60)
        .filter((row: unknown) => Array.isArray(row))
        .map((row: unknown[]) => columns.map((_: string, i: number) => text(row[i]) ? clip(row[i] as string, 8000) : '—'))
        .filter((row: string[]) => row.some(cell => cell !== '—'))
      if (!rows.length) continue
      sections.push({ heading, layout: 'table', columns, rows })
      columns.forEach((_: string, j: number) => paths.add(prefix + '/columns/' + j))
      rows.forEach((row: string[], r: number) => row.forEach((_, c) => paths.add(prefix + '/rows/' + r + '/' + c)))
    } else {
      const items = (Array.isArray(block.items) ? block.items : []).filter(text).slice(0, 24).map((item: string) => clip(item, 8000))
      if (!items.length) continue
      sections.push({ heading, layout: block.layout === 'bullets' ? 'bullets' : 'paragraphs', items })
      items.forEach((_: string, j: number) => paths.add(prefix + '/items/' + j))
    }
    paths.add(prefix + '/heading')
  }
  if (!sections.length) throw new Error('请至少提供一个有标题且有内容的板块')
  const sizes = new Map(datasets.map(d => [d.id, d.rows.length]))
  const seen = new Set<string>()
  const cited: { dataset: string; row: number }[] = []
  for (const ref of references) {
    // A citation of a row that does not exist is dropped, not fatal: the
    // figures come from the script over the complete rows either way.
    if (!ref || typeof ref !== 'object' || !sizes.has(ref.dataset) || !Number.isSafeInteger(ref.row) || ref.row < 1 || ref.row > sizes.get(ref.dataset)!) {
      continue
    }
    const key = ref.dataset + '/' + ref.row
    if (seen.has(key) || cited.length >= 120) continue
    seen.add(key)
    cited.push({ dataset: ref.dataset, row: ref.row })
  }
  // Without a usable citation the report still stands on the processed rows:
  // cite the first row of the first dataset that has one.
  if (!cited.length) {
    const first = datasets.find(d => d.rows.length > 0)
    if (first) cited.push({ dataset: first.id, row: 1 })
  }
  const tones: Record<string, string> = {}
  if (report.tones && typeof report.tones === 'object' && !Array.isArray(report.tones)) {
    for (const [path, tone] of Object.entries(report.tones)) {
      if (paths.has(path) && typeof tone === 'string' && reportTones.includes(tone)) tones[path] = tone
    }
  }
  return { title, sections, references: cited, ...(Object.keys(tones).length ? { tones } : {}) }
}

export const chunkReportPrompt = processedReportPrompt + '\n实际数据量较大，改用 run_report_reducer。唯一脚本签名为 ({state,dataset,rows,offset,done}) => {...}。初始 state 为 null。dataset 是当前数据集的 id 字符串，逐个数据集、逐块调用。每块返回 {state}，只累计有界的指标、分组或代表性行号。行号是 offset+i+1，在每个数据集独立编号。最后 done=true、rows=[]、dataset="" 时返回 {report:{title,sections,references,tones?}}。把所需的展示名称和规则口径写入代码，不要写入样本的答案或具体业务行。'

/** Checks a report reducer on small, complete per-dataset examples before a full replay. */
export async function trialReport(script: string, datasets: ProcessedDataset[], signal: AbortSignal) {
  let state: unknown = null
  for (const d of datasets) {
    for (let offset = 0; offset < d.rows.length; offset++) {
      const out = await executeStep(script, 'report', { dataset: d.id, rows: d.rows.slice(offset, offset+1), offset, state, done: false }, signal)
      state = out.state
    }
  }
  const final = await executeStep(script, 'report', { dataset: '', rows: [], offset: 0, state, done: true }, signal)
  return checkReport(final.report, datasets)
}

/** A sentence pair inside one section that cannot both be true. */
export type ReportContradiction = { quote: string; problem: string }

// Phenomena a report counts. Each entry pairs the wording it appears with and
// the noun the count refers to, so "0 个月为负" and "3 个产业亏损" are different
// claims while "0 个为负" and "4 个为负" inside one section are not.
const countedPhenomena = ['为负', '亏损', '下滑', '下降', '未达标', '超目标', '增亏', '减亏', '转亏']

// A zero count in one sentence plus a recurrence claim in the same section is the
// contradiction reported in practice: "已有 0 个月为负……亏损并非单月偶发".
const recurrenceClaim = /(并非|不是|不止|绝非|不限于)[^。；]{0,6}(偶发|单次|单月|一次|个别)|(持续|反复|多次)[^。；]{0,6}(为负|亏损|下滑|下降)/

function reportSentences(section: { items?: string[]; rows?: string[][] }): string[] {
  const out: string[] = []
  for (const item of section.items ?? []) out.push(...String(item).split(/[。；;]/).map(s => s.trim()).filter(Boolean))
  return out
}

/** Counts per phenomenon: {为负: [0, 3], 亏损: [1]}. */
function phenomenonCounts(sentences: string[]) {
  const counts = new Map<string, number[]>()
  for (const sentence of sentences) {
    for (const phenomenon of countedPhenomena) {
      if (!sentence.includes(phenomenon)) continue
      let matched = false
      for (const match of sentence.matchAll(new RegExp(`(\\d+)\\s*(?:个|条|项|家|月|类|种|笔)?[^。；]{0,8}?${phenomenon}`, 'g'))) {
        matched = true
        const value = Number(match[1])
        if (!Number.isSafeInteger(value)) continue
        counts.set(phenomenon, [...(counts.get(phenomenon) ?? []), value])
      }
      // 「无对象为负」「没有亏损」也是零计数，只是不用数字写。
      if (!matched && new RegExp(`(无|没有|零)[^。；]{0,10}?${phenomenon}`).test(sentence)) {
        counts.set(phenomenon, [...(counts.get(phenomenon) ?? []), 0])
      }
    }
  }
  return counts
}

/**
 * Finds statements inside one section that contradict each other. The checks are
 * deliberately narrow: they only report a contradiction the text itself proves,
 * so a valid report is never rejected for being terse.
 */
export function reportContradictions(report: unknown): ReportContradiction[] {
  const found: ReportContradiction[] = []
  const sections = (report as { sections?: { heading?: string; items?: string[]; rows?: string[][] }[] })?.sections
  if (!Array.isArray(sections)) return found
  for (const section of sections) {
    const sentences = reportSentences(section)
    if (!sentences.length) continue
    const heading = section.heading || '结论'
    const counts = phenomenonCounts(sentences)
    for (const [phenomenon, values] of counts) {
      if (!values.includes(0)) continue
      const positive = values.filter(value => value > 0)
      if (!positive.length) continue
      found.push({ quote: sentences.find(s => s.includes(phenomenon)) ?? phenomenon,
        problem: `「${heading}」里既写了 0 处${phenomenon}，又写了 ${positive.length} 处数量不为 0 的${phenomenon}` })
    }
    const zeroSentence = sentences.find(sentence => /\b0\s*(?:个|条|项|家|月|类|种|笔)/.test(sentence))
    const recurrence = sentences.find(sentence => recurrenceClaim.test(sentence))
    if (zeroSentence && recurrence) {
      found.push({ quote: zeroSentence + ' / ' + recurrence,
        problem: `「${heading}」先写了 0 的数量，又判断该现象反复出现，两者不能同时成立` })
    }
  }
  // One phenomenon quoted twice in the same section is one problem, not two.
  const unique = new Map<string, ReportContradiction>()
  for (const item of found) if (!unique.has(item.problem)) unique.set(item.problem, item)
  return [...unique.values()]
}
