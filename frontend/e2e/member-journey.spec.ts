import { mkdirSync, writeFileSync } from 'node:fs'
import { expect, test, type Locator, type Page } from '@playwright/test'

/**
 * 普通成员全流程旅程：从登录到发布主题，只操作页面，不调用管理接口、不写数据库。
 * 运行时由环境变量指定轮次，结果（操作次数、各阶段耗时、最长无更新时间、截图与正文）写入 RULEHUB_JOURNEY_OUT。
 * RULEHUB_JOURNEY_ROUND 用作名称后缀，保证每轮都是全新的单元与主题。
 */
const round = process.env.RULEHUB_JOURNEY_ROUND ?? ''
const out = process.env.RULEHUB_JOURNEY_OUT ?? ''
test.skip(!round || !out, '设置 RULEHUB_JOURNEY_ROUND 与 RULEHUB_JOURNEY_OUT 后运行')
test.setTimeout(900_000)

const rule = process.env.RULEHUB_JOURNEY_RULE ?? '请按区域汇总各门店销售额，按销售额从高到低排列，金额以元为单位，保留两位小数。'
const purpose = '核对 2026 年 10 至 11 月各区域每家门店的已完成订单笔数、销售额和销售件数，保留门店编码与名称，方便重新查阅。'
const dataset = process.env.RULEHUB_JOURNEY_DATASET ?? 'ds_dd524c1432'
const source = process.env.RULEHUB_JOURNEY_SOURCE ?? 'rulehub_http_store_sales'

test('普通成员从登录到发布主题', async ({ page }) => {
  mkdirSync(out, { recursive: true })
  const started = Date.now()
  const stages: Record<string, unknown>[] = []
  let operations = 0, confirmations = 0
  const consoleErrors: string[] = []
  page.on('console', message => { if (message.type() === 'error') consoleErrors.push(message.text()) })
  page.on('pageerror', error => consoleErrors.push(String(error)))

  /** 记一次用户操作（点击或填写）；confirm 表示需要用户表态的确认。 */
  async function act(run: () => Promise<unknown>, confirm = false) {
    operations++
    if (confirm) confirmations++
    await run()
  }
  const click = (target: Locator, confirm = false) => act(() => target.click(), confirm)
  const fill = (target: Locator, value: string) => act(() => target.fill(value))
  const shot = (name: string) => page.screenshot({ path: `${out}/${round}-${name}.png` })

  /** 触发一个智能体任务并等到结束，记录总耗时、页面最长没有任何文字变化的时间和出现过的内部术语。 */
  async function agentTask(name: string, trigger: Locator, busy: RegExp, refresh = false) {
    const begin = Date.now()
    await click(trigger)
    const button = page.getByRole('button', { name: busy })
    await expect(button).toBeVisible({ timeout: 15_000 })
    let last = '', changed = Date.now(), silent = 0, samples = 0
    const jargon = new Set<string>()
    while (await button.isVisible()) {
      // 排除每秒跳动的计时，只有步骤、字数等真实进展才算有反馈。
      const text = (await page.locator('main').innerText().catch(() => last)).replace(/(?:模型思考中[^\n]*)?已用时 [^\n]*/g, '')
      if (text !== last) {
        silent = Math.max(silent, Date.now() - changed)
        changed = Date.now()
        last = text
        for (const hit of text.match(/MCP|DeerFlow|\{"|datasetId|process_dataset|query_dataset|compute |变异测试|断言|向模型发出请求|参数（/g) ?? []) jargon.add(hit)
      }
      if (samples++ === 25) await shot(name + '-running')
      // 中途刷新：任务应继续，页面应接回进度，而不是丢失或重新开始。
      if (refresh && samples === 30) {
        await page.reload()
        await expect(button, '刷新后应接回进行中的任务').toBeVisible({ timeout: 15_000 })
        await shot(name + '-resumed')
      }
      await page.waitForTimeout(300)
    }
    silent = Math.max(silent, Date.now() - changed)
    stages.push({ name, ms: Date.now() - begin, longestSilentMs: silent, jargon: [...jargon] })
  }

  /** 成果核对：三区金额、排序与单位都要正确，且不出现要求之外的「万元」。 */
  function checkResult(text: string) {
    if (process.env.RULEHUB_JOURNEY_RULE) return
    const plain = text.replaceAll(',', '')
    for (const amount of ['133569.20', '128361.60', '99468.20']) expect(plain).toContain(amount)
    // 规则约束的是结果列表的顺序。主题的版式由智能体决定，金额可能写在句子里，因此按行核对：须能依次读到华东、华南、华北及
    // 各自的金额；列出区域与金额的表格另外核对行序。叙述文字提到区域的先后不受约束。
    expect(plain, '应按销售额从高到低列出三区').toMatch(/华东[^\n]*133569\.20[\s\S]*?华南[^\n]*128361\.60[\s\S]*?华北[^\n]*99468\.20/)
    const rows = [...plain.matchAll(/^(华东|华南|华北)\t.*?(133569\.20|128361\.60|99468\.20)/gm)].map(row => row[1])
    expect(rows.join(''), '表格行序应按销售额从高到低').toMatch(/^(华东华南华北)*$/)
    expect.soft(text, '规则要求以元为单位').not.toContain('万元')
    expect.soft(text, '金额应使用千分位').toContain('133,569.20')
  }
  const interrupt = process.env.RULEHUB_JOURNEY_REFRESH === '1'
  const unitName = '秋季门店销售核对 · ' + round, topicName = '10–11 月区域门店销售汇总 · ' + round
  // 登录并确认身份是普通用户。
  await page.goto('/')
  await click(page.getByRole('link', { name: '本地用户登录' }))
  await expect(page.locator('body')).toContainText('角色：普通用户')

  // 新建单元：名称、业务说明、数据集、规则。
  let begin = Date.now()
  await act(() => page.goto('/scenes'))
  await click(page.getByRole('button', { name: '新建分析单元' }))
  await fill(page.getByRole('textbox', { name: '名称', exact: true }).or(page.getByRole('textbox', { name: '名称 *' })), unitName)
  await fill(page.getByRole('textbox', { name: '业务说明' }), purpose)
  await click(page.getByRole('link', { name: '数据范围' }))
  await click(page.getByRole('button', { name: '批量选择数据集' }))
  const picker = page.locator('dialog[open]')
  const search = picker.getByRole('searchbox')
  if (await search.count()) await fill(search, dataset)
  else await act(() => picker.getByRole('combobox').selectOption(source))
  await click(picker.locator('label', { hasText: new RegExp(dataset + ' ') }).getByRole('checkbox'))
  await click(picker.getByRole('button', { name: '添加所选数据集' }))
  await expect(page.getByText(/^\d+ 行$/).first()).toBeVisible({ timeout: 30_000 })
  await shot('data')
  await click(page.getByRole('link', { name: '规则配置' }))
  await click(page.getByRole('button', { name: '添加逻辑规则草稿' }))
  await fill(page.locator('dialog[open] textarea').first(), rule)
  await click(page.locator('dialog[open]').getByRole('button', { name: '添加', exact: true }))
  stages.push({ name: '配置单元', ms: Date.now() - begin })

  await agentTask('规则润色', page.getByRole('button', { name: '生成润色' }), /正在润色/, interrupt)
  await shot('polished')
  await agentTask('单元编排', page.getByRole('button', { name: /开始编排|重新编排/ }), /正在编排/, interrupt)
  const preview = page.getByRole('complementary', { name: '效果预览' })
  writeFileSync(`${out}/${round}-unit.txt`, await preview.innerText())
  await shot('unit')
  const concluded = await page.locator('.unit-processed-conclusion h2, .unit-processed-conclusion h3').count()
  if (process.env.RULEHUB_JOURNEY_STOP === 'unit') return finish(concluded > 0)
  expect(concluded).toBeGreaterThan(0)
  await page.getByRole('group', { name: '预览内容' }).getByRole('button', { name: '数据' }).click()
  stages.push({ name: '加工后数据', table: await page.getByRole('region', { name: '加工后数据' }).innerText() })
  await shot('processed')
  if (!process.env.RULEHUB_JOURNEY_RULE) expect.soft(String(stages.at(-1)?.table), '按区域汇总应得到每个区域一行').toContain('共 3 行')
  await page.getByRole('group', { name: '预览内容' }).getByRole('button', { name: '结论' }).click()
  checkResult(await preview.innerText())

  begin = Date.now()
  await click(page.getByRole('button', { name: '发布版本' }))
  await click(page.locator('dialog[open]').getByRole('button', { name: '确认发布' }), true)
  await expect(page.getByText(/已发布 v1/).first()).toBeVisible({ timeout: 30_000 })
  stages.push({ name: '发布单元', ms: Date.now() - begin })

  // 新建主题：名称、加入单元、预览、发布。
  begin = Date.now()
  await act(() => page.goto('/topics'))
  await click(page.getByRole('button', { name: '新建分析主题' }))
  await fill(page.getByRole('textbox', { name: '名称', exact: true }).or(page.getByRole('textbox', { name: '名称 *' })), topicName)
  const tabs = page.getByRole('navigation', { name: /页签/ })
  const before = (await tabs.boundingBox())?.y
  await expect(page.getByText('已保存')).toBeVisible({ timeout: 15_000 })
  stages.push({ name: '自动保存后页签位移', px: ((await tabs.boundingBox())?.y ?? 0) - (before ?? 0) })
  await click(page.getByRole('link', { name: '单元配置' }))
  await click(page.getByRole('button', { name: '添加单元', exact: true }))
  await click(page.locator('dialog[open]').getByRole('button', { name: '添加' + unitName, exact: true }))
  stages.push({ name: '配置主题', ms: Date.now() - begin })
  await agentTask('主题综合', page.getByRole('button', { name: '生成预览', exact: true }), /正在生成/, interrupt)
  writeFileSync(`${out}/${round}-topic.txt`, await preview.innerText())
  await shot('topic')
  await expect(preview.getByRole('article', { name: '主题结论' }), '主题预览必须得到结论').toBeVisible()
  checkResult(await preview.innerText())
  begin = Date.now()
  await click(page.getByRole('button', { name: '发布版本' }))
  await click(page.locator('dialog[open]').getByRole('button', { name: '确认发布' }), true)
  await expect(page.getByText(/已发布 v1/).first()).toBeVisible({ timeout: 30_000 })
  // 刷新后成果仍在。
  await act(() => page.reload())
  await expect(page.getByText(/历史预览 · 生成于/).first()).toBeVisible({ timeout: 30_000 })
  checkResult(await preview.innerText())
  writeFileSync(`${out}/${round}-reopen.txt`, await preview.innerText())
  await shot('reopen')
  stages.push({ name: '发布主题并重查', ms: Date.now() - begin })
  finish(true)

  /** 写出本轮指标，供报告汇总。 */
  function finish(completed: boolean) {
    writeFileSync(`${out}/${round}.json`, JSON.stringify({ round, started: new Date(started).toISOString(), totalMs: Date.now() - started,
      operations, confirmations, completed, unit: unitName, topic: topicName, url: page.url(), consoleErrors, stages }, null, 2))
  }
})
