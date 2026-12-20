import { mkdirSync, writeFileSync, appendFileSync, readFileSync } from 'node:fs'
import { expect, test, type Page } from '@playwright/test'

/**
 * 经营分析矩阵：普通成员在页面上从零建立多个单元与一个主题，逐格比对加工结果、单元结论与主题结论。
 * 期望值由 scripts/business_matrix_reference.py 用独立 SQL 求得，只用于比对，不提供给智能体。
 * 场景以数据描述，新增数据集或规则只需增加一项。仅在本机指定证据目录后执行。
 */
const round = process.env.RULEHUB_MATRIX_ROUND
const out = process.env.RULEHUB_MATRIX_OUT
test.skip(!round || !out || process.env.RULEHUB_E2E_BASE_URL !== 'http://127.0.0.1:18080', '仅在本机指定证据目录和轮次后执行')
test.use({ viewport: { width: 1440, height: 940 } })
test.describe.configure({ mode: 'parallel' })
test.setTimeout(900_000)

type Reference = { keys: string[]; measures: string[]; rows: { keys: string[]; values: number[] }[] }
type Unit = { ref: string; dataset: string; title: string; purpose: string; rule: string }

const UNITS: Record<string, Unit> = {
  margin: { ref: 'margin', dataset: '经营分析 · 销售经营明细', title: '产品线盈利', purpose: '了解一季度各产品线的销量、收入与盈利水平。',
    rule: '统计2026年1月至3月各产品线的销量、营业收入和毛利率，毛利率为营业收入减去营业成本后除以营业收入，按毛利率从高到低排列，金额用元，毛利率用百分比，保留两位小数。' },
  expense: { ref: 'expense', dataset: '经营分析 · 期间费用', title: '费用构成', purpose: '了解一季度费用的构成。',
    rule: '按费用类型汇总2026年1月至3月的费用金额，并列出各类费用占全部费用的占比，按费用金额从高到低排列，金额用元，占比用百分比，保留两位小数。' },
  budget: { ref: 'budget', dataset: '经营分析 · 预算目标', title: '区域收入预算', purpose: '了解一季度各区域的收入预算。',
    rule: '按区域汇总2026年1月至3月的收入预算，按收入预算从高到低排列，金额用万元，保留两位小数。' },
  combo: { ref: 'combo', dataset: '经营分析 · 销售经营明细', title: '重点组合', purpose: '找出三月收入较高的区域与产品线组合。',
    rule: '只看2026年3月，剔除工程渠道，按区域和产品线汇总营业收入，只保留营业收入超过1000000元的组合，按营业收入从高到低排列，金额用元，保留两位小数。' },
  ticket: { ref: 'ticket', dataset: '经营分析 · 华南销售明细', title: '华南渠道单均', purpose: '比较华南各渠道的单均收入。',
    rule: '按渠道汇总2026年2月的订单数和营业收入，单均收入等于营业收入除以订单数，按单均收入从高到低排列，金额用元，保留两位小数。' },
  growth: { ref: 'growth', dataset: '经营分析 · 同比汇总', title: '区域同比', purpose: '了解一季度各区域收入的同比变化。',
    rule: '按区域汇总2026年1月至3月的本期营业收入和去年同期营业收入，计算同比增幅，按本期营业收入从高到低排列，金额用元，增幅用百分比，保留两位小数。' },
}
const TOPICS: Record<string, string[]> = {
  利润与费用: ['margin', 'expense', 'budget'],
  组合与渠道: ['combo', 'ticket'],
  同比与预算: ['growth', 'budget'],
}

const plain = (s: string) => s.replaceAll(',', '').replaceAll('，', '，')
/** 指标在页面上可能带单位或「合计」等后缀，用核心名称定位列。 */
const MEASURE: Record<string, RegExp> = { 销量: /销量/, 营业收入: /^(?!.*(?:同期|本期|单均)).*营业收入/, 毛利率: /毛利率/, 费用金额: /费用金额|^费用(?!类型)/, 占比: /占比|比例/, 收入预算: /收入预算/,
  订单数: /订单数/, 单均收入: /单均/, 本期营业收入: /本期/, 去年同期营业收入: /同期/, 同比: /同比|增幅|增长率/ }

/** 从页面文字中找出以键列开头的表格，逐行比对对象、顺序与各指标；比率允许以小数或百分数存储。 */
function verifyRows(text: string, ref: Reference, label: string) {
  const rows = text.split('\n').map(line => line.split('\t'))
  const heads = rows.map((row, i) => row.length > 1 && ref.keys.every(k => row.some(c => c.includes(k))) && ref.measures.every(m => row.some(c => MEASURE[m].test(c))) ? i : -1).filter(i => i >= 0)
  expect(heads.length, label + '：没有包含全部要求指标的表格\n' + text.slice(0, 1500)).toBeGreaterThan(0)
  for (const head of heads) {
    const labels = rows[head]
    const body: string[][] = []
    for (const row of rows.slice(head + 1)) {
      if (row.length !== labels.length) break
      if (!/合计|总计|整体|总体/.test(row[0])) body.push(row)
    }
    expect(body.map(row => ref.keys.map(k => row[labels.findIndex(c => c.includes(k))].trim())), label + '：对象或顺序不符').toEqual(ref.rows.map(r => r.keys))
    for (const [i, want] of ref.rows.entries()) for (const [j, measure] of ref.measures.entries()) {
      const raw = plain(body[i][labels.findIndex(c => MEASURE[measure].test(c))]).replace(/[%元台单万+\s]/g, '')
      const got = Number(raw), ratio = /率|占比|同比/.test(measure)
      const close = (n: number) => Math.abs(n - want.values[j]) <= 0.00501
      expect(raw !== '' && (close(got) || ratio && close(got * 100)), `${label}：${want.keys.join('·')} 的${measure}应为 ${want.values[j].toFixed(2)}，页面为 ${raw}`).toBe(true)
    }
  }
}

/** 正文中「某对象最高/最低」须与期望值一致。只检查同一分句里同时写明指标、对象与名次的说法。 */
function verifySuperlatives(prose: string, refs: Reference[]) {
  for (const clause of plain(prose).split(/[。；\n]/)) for (const ref of refs) {
    if (ref.keys.length !== 1) continue
    for (const [j, measure] of ref.measures.entries()) for (const m of clause.matchAll(/([\u4e00-\u9fa5]{2,6})(?:的)?([\u4e00-\u9fa5]{2,10})最([高低])/g)) {
      if (m[2] !== measure) continue
      const row = ref.rows.find(r => m[1].endsWith(r.keys[0]))
      if (!row) continue
      const all = ref.rows.map(r => r.values[j])
      expect(row.values[j], clause).toBe(m[3] === '高' ? Math.max(...all) : Math.min(...all))
    }
  }
}

/** 一轮的操作与证据。每次操作、进度变化和阶段耗时立即写盘。 */
class Journey {
  readonly start = Date.now()
  private pictures = 0
  private stage = ''
  constructor(readonly page: Page, readonly dir: string) {
    mkdirSync(dir, { recursive: true })
    writeFileSync(dir + '/events.jsonl', '', { flag: 'wx' })
    page.setDefaultTimeout(20_000)
    page.on('pageerror', e => this.log('error', e.message))
    page.on('response', r => { if (r.status() >= 500) this.log('error', `${r.status()} ${new URL(r.url()).pathname}`) })
  }
  log(kind: string, value: string) { appendFileSync(this.dir + '/events.jsonl', JSON.stringify({ time: new Date().toISOString(), ms: Date.now() - this.start, stage: this.stage, kind, value }) + '\n') }
  begin(stage: string) { this.stage = stage; this.log('begin', stage) }
  async capture(label: string, el = this.page.locator('main')) {
    const file = `${String(++this.pictures).padStart(2, '0')}-${label}`
    const text = await el.innerText()
    writeFileSync(`${this.dir}/${file}.txt`, text)
    await this.page.screenshot({ animations: 'disabled', path: `${this.dir}/${file}.png` })
    return text
  }
  /** 点击后等待任务结束，按可见进度的变化计算最长静默时间。 */
  async task(label: string, trigger: string, busy: RegExp) {
    this.begin(label)
    const indicator = this.page.getByRole('button', { name: busy }), started = Date.now()
    await this.page.getByRole('button', { name: trigger, exact: true }).click()
    await expect(indicator).toBeVisible()
    let last = '', changed = Date.now(), silent = 0
    while (await indicator.isVisible()) {
      const message = (await this.page.locator('.agent-progress [role="status"]').allTextContents()).join(' ')
      if (message && message !== last) { silent = Math.max(silent, Date.now() - changed); changed = Date.now(); last = message; this.log('progress', message) }
      if (Date.now() - started > 400_000) throw Error(label + '长时间未结束')
      await this.page.waitForTimeout(300)
    }
    silent = Math.max(silent, Date.now() - changed)
    this.log('task', JSON.stringify({ label, ms: Date.now() - started, silent }))
  }
  async publish() {
    await this.page.getByRole('button', { name: '发布版本', exact: true }).click()
    await this.page.locator('dialog[open]').getByRole('button', { name: '确认发布' }).click()
    await expect(this.page.getByText(/已发布 v1/).first()).toBeVisible({ timeout: 30_000 })
  }
}

for (const [topic, codes] of Object.entries(TOPICS)) test(topic, async ({ page }) => {
  const refs: Record<string, Reference> = JSON.parse(readFileSync(out + '/reference.json', 'utf8'))
  const j = new Journey(page, `${out}/${round}-${topic}`)
  const link = (name: string) => page.getByRole('link', { name, exact: true }), button = (name: string) => page.getByRole('button', { name, exact: true })
  const dialog = page.locator('dialog[open]'), preview = page.getByRole('complementary', { name: '效果预览' })
  const nameField = page.getByRole('textbox', { name: /^名称( ?\*)?$/ })
  try {
    await page.goto('/')
    await link('本地用户登录').click()
    await expect(page.locator('body')).toContainText('角色：普通用户')
    for (const code of codes) {
      const unit = UNITS[code], ref = refs[unit.ref], title = `${unit.title} ${topic} ${round}`
      j.begin('配置 ' + code)
      await page.getByRole('region', { name: '分析中心' }).getByRole('link', { name: '分析单元', exact: true }).click()
      await button('新建分析单元').click()
      await nameField.fill(title)
      await page.getByRole('textbox', { name: '业务说明' }).fill(unit.purpose)
      await link('数据范围').click()
      await button('批量选择数据集').click()
      await dialog.getByRole('searchbox').fill(unit.dataset.split(' · ')[1])
      await dialog.getByRole('checkbox', { name: new RegExp('^' + unit.dataset + '\\s') }).click()
      await button('添加所选数据集').click()
      await expect(page.getByText(/^[\d,]+ 行$/).first()).toBeVisible({ timeout: 30_000 })
      await link('规则配置').click()
      await button('添加逻辑规则草稿').click()
      await dialog.locator('textarea').first().fill(unit.rule)
      await dialog.getByRole('button', { name: '添加', exact: true }).click()
      await j.task('润色 ' + code, '生成润色', /正在润色/)
      await expect(page.getByText('已润色', { exact: true }).first()).toBeVisible()
      await j.task('编排 ' + code, '开始编排', /正在编排/)
      const article = preview.getByRole('article', { name: '综合结论' })
      await expect(article).toBeVisible()
      const status = await j.capture('单元结论-' + code, preview)
      // 先留证再断言，失败时仍能看到链路与数据。
      await button('算子链路').click()
      const chain = await j.capture('链路-' + code, dialog)
      await page.keyboard.press('Escape')
      await page.getByRole('group', { name: '预览内容' }).getByRole('button', { name: '数据', exact: true }).click()
      verifyRows(await j.capture('数据-' + code, page.getByRole('region', { name: '加工后数据' })), ref, code + ' 加工结果')
      await page.getByRole('group', { name: '预览内容' }).getByRole('button', { name: '结论', exact: true }).click()
      // 每条规则只要求一份结果：多交付一份未筛选或重复的表，下游会拿到互相矛盾的数据。
      expect(chain.match(/输出数据集/g) ?? [], code + ' 的正式输出应只有一份').toHaveLength(1)
      const prose = await article.innerText()
      verifyRows(prose, ref, code + ' 单元结论')
      verifySuperlatives(prose, [ref])
      expect.soft(status, code + ' 存在未通过的核验').not.toMatch(/未完全验证|独立重算有 \d+ 处/)
      await j.publish()
      j.log('verified', code)
    }
    j.begin('配置主题')
    await link('分析主题').click()
    await button('新建分析主题').click()
    await page.getByRole('textbox', { name: '主题名称' }).or(nameField).first().fill(`${topic} ${round}`)
    await expect(page.getByText('已保存')).toBeVisible({ timeout: 15_000 })
    await link('单元配置').click()
    await button('添加单元').click()
    for (const code of codes) await dialog.getByRole('checkbox', { name: `选择${UNITS[code].title} ${topic} ${round}`, exact: true }).click()
    await dialog.getByRole('button', { name: /添加所选单元/ }).click()
    await j.task('主题综合', '生成预览', /正在生成/)
    const article = preview.getByRole('article', { name: '主题结论' })
    await expect(article).toBeVisible()
    await j.capture('主题结论', preview)
    const prose = await article.innerText(), digits = plain(prose)
    // 主题是综合而不是罗列：未写设计思路时可以取舍或换一种汇总方式，因此遗漏只记录；每个单元至少有一个首要对象的数值或合计出现且正确。
    const skipped = codes.flatMap(code => refs[UNITS[code].ref].rows.flatMap(row => row.keys.filter(key => !prose.includes(key)).map(key => code + ' ' + key)))
    if (skipped.length) j.log('coverage', '主题未提到：' + skipped.join('、'))
    for (const code of codes) {
      const ref = refs[UNITS[code].ref], at = ref.measures.findIndex(m => /收入|金额|预算/.test(m))
      const accepted = [ref.rows[0].values[at], ref.rows.reduce((sum, row) => sum + row.values[at], 0)]
      const written = accepted.flatMap(v => [v.toFixed(2).replace(/\.?0+$/, ''), (v / 10000).toFixed(2)]).map(n => n.replace('.', '\\.'))
      expect(digits, `${code} 的${ref.measures[at]}没有出现在主题中`).toMatch(new RegExp(written.join('|')))
    }
    verifySuperlatives(prose, codes.map(code => refs[UNITS[code].ref]))
    await j.publish()
    await page.reload()
    await expect(page.getByText(/历史预览 · 生成于/).first()).toBeVisible({ timeout: 30_000 })
    expect(await article.innerText()).toEqual(prose)
    j.log('verified', '主题发布并重开一致')
  } catch (e) {
    j.log('error', String(e).slice(0, 900))
    await j.capture('中断', page.locator('body')).catch(() => {})
    throw e
  }
})
