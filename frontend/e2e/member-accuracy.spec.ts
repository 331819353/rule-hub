import { mkdirSync, writeFileSync, appendFileSync } from 'node:fs'
import { expect, test, type Locator } from '@playwright/test'

/**
 * 从普通成员视角留存逐步验收证据。只操作页面，不读网络、不指定算子或向模型提供答案。
 * 本机专用，每轮都要提供唯一标识；发布仅限本次新建的内部单元和主题。
 */
const round = process.env.RULEHUB_JOURNEY_ROUND
const out = process.env.RULEHUB_JOURNEY_OUT
const extended = process.env.RULEHUB_ACCURACY_CASE
test.skip(!round || !out || process.env.RULEHUB_E2E_BASE_URL !== 'http://127.0.0.1:18080', '仅在本机指定证据目录和轮次后执行')
test.use({ viewport: { width: 1440, height: 940 } })
test.setTimeout(780_000)

/** 仅用当前页面中实际展示的门店行计算核对值。按分累加后再求区域均值，避免对门店均值求平均。 */
function regionalTotals(source: string, all = false) {
  const rows = source.split('\n').map(line => line.split('\t'))
  const header = rows.findIndex(row => ['门店编码', '区域', '订单笔数', '销售额', '销售件数'].every(col => row.includes(col)))
  expect(header).toBeGreaterThanOrEqual(0)
  const fields = rows[header]
  const stores = new Set<string>()
  const groups = new Map<string, { cents: number; orders: number; items: number }>()
  for (const row of rows.slice(header + 1)) {
    if (row.length !== fields.length) break
    const field = (name: string) => row[fields.indexOf(name)].replaceAll(',', '').trim()
    const store = field('门店编码'), region = field('区域')
    expect(stores.has(store)).toBe(false)
    stores.add(store)
    const value = groups.get(region) ?? { cents: 0, orders: 0, items: 0 }
    value.cents += Math.round(Number(field('销售额')) * 100)
    value.orders += Number(field('订单笔数'))
    value.items += Number(field('销售件数'))
    groups.set(region, value)
  }
  expect(source).toContain(stores.size + ' 行')
  expect(groups.size).toBeGreaterThan(1)
  const totals = Array.from(groups, ([region, value]) => ({ region, ...value, ticket: Math.round(value.cents / value.orders) }))
  return !all && extended === 'top' ? totals.sort((a, b) => b.items - a.items).slice(0, 2) : totals.sort((a, b) => b.cents - a.cents)
}

/** 比对终态表格的行数、排序、区域和各列值。按字段标题识别列，不能用另一指标的相同数字替代。 */
function verifyTable(content: string, expected: ReturnType<typeof regionalTotals>) {
  const rows = content.split('\n').map(row => row.split('\t'))
  const index = rows.findIndex(row => row.length > 1 && row.some(name => name.includes('区域')))
  expect(index, content).toBeGreaterThanOrEqual(0)
  const fields = rows[index]
  const data = rows.slice(index + 1).filter(row => row.length === fields.length)
  expect(data).toHaveLength(expected.length)
  for (const [i, row] of data.entries()) {
    const field = (pattern: RegExp) => row[fields.findIndex(col => pattern.test(col))]?.replaceAll(',', '').trim()
    expect(field(/区域/)).toEqual(expected[i].region)
    if (extended === 'top') expect(Number(field(/件数|销量/))).toBe(expected[i].items)
    else {
      expect(Number(field(/销售额|销售金额/))).toBe(expected[i].cents / 100)
      expect(Number(field(/订单|笔数/))).toBe(expected[i].orders)
      expect(Number(field(/客单价/))).toBe(expected[i].ticket / 100)
    }
  }
}

/** 检查正文内每一张多列表，识别空列错位，并依据表头和区域逐格核对基础指标，跳过比率、派生列及汇总行。 */
function verifyConclusionTables(prose: string, expected: ReturnType<typeof regionalTotals>) {
  for (const block of prose.split(/\n/).reduce<string[][]>((blocks, line) => {
    if (!line.includes('\t')) {
      if (blocks.at(-1)?.length) blocks.push([])
    } else blocks[blocks.length - 1].push(line)
    return blocks
  }, [[]])) {
    if (!block.length) continue
    const [headers, ...rows] = block.map(line => line.split('\t'))
    expect(rows.length, block.join('\n')).toBeGreaterThan(0)
    expect(rows.some(row => row.slice(1).some(cell => !/^[—–\s-]*$/.test(cell))), block.join('\n')).toBeTruthy()
    const regionColumn = headers.findIndex(name => /^(?:区域|地区)(?:名称)?$/.test(name.trim()))
    for (const row of rows) {
      expect(row, block.join('\n')).toHaveLength(headers.length)
      if (regionColumn < 0) continue
      const match = expected.filter(entry => row[regionColumn].includes(entry.region))
      if (match.length !== 1) continue
      const entry = match[0]
      // 表内有条件标签时既要查漏标也要查多标。行数和数值相符不能代替这一判断。
      if (extended === 'top' && rows.some(cells => cells.some(cell => cell.includes('重点区域')))) {
        const marked = row.some(cell => cell.trim() === '重点区域' ||
          cell.includes('重点区域') && cell.includes(entry.region) && !/非重点|不标注/.test(cell))
        expect(marked, row.join(' ')).toBe(entry.items > 43)
      }
      for (const [index, col] of headers.entries()) {
        const name = col.replace(/[（(](?:元|笔|件)[)）]|合计|总计|\s/g, '')
        const value = /^(?:销售额|销售金额)$/.test(name) ? entry.cents / 100 : /^客单价$/.test(name) ? entry.ticket / 100
          : /^(?:订单笔数|订单数|订单量)$/.test(name) ? entry.orders : /^(?:销售件数|销量|件数)$/.test(name) ? entry.items : undefined
        if (value === undefined) continue
        const raw = row[index].trim().replace(/[元笔件]$/, '')
        expect(raw, row.join(' ')).toMatch(/^\d+(?:\.\d+)?$/)
        expect(Number(raw), entry.region + ' ' + col).toBe(value)
      }
    }
  }
}

/** 结论表格可以转置或用文字列举。各区域及核心数字必须可见，覆盖不足时留证并终止发布。 */
function verifyConclusion(content: string, expected: ReturnType<typeof regionalTotals>, omitted: string[]) {
  const text = content.replaceAll(',', '')
  // 校对正文中同时给出的绝对差和相对差。参考对象的值应是分母，不能用相反方向的百分比。
  // 只比对可由差额唯一定位的成对指标，不把复核记录中的修正前引文当作正文。
  const prose = text.split(/\n(?:数字全部可溯源|数字溯源 |已修正：|依据证据（)/, 1)[0]
  verifyConclusionTables(prose, expected)
  expect(prose).not.toMatch(/(?:尚无|未见|没有)[^，。；\n]{0,12}订单量骤降/)
  // 整体客单价以订单为权重。正文与合计行都必须使用销售总额和订单总笔数，不能取区域均值的平均。
  const totalCents = expected.reduce((sum, row) => sum + row.cents, 0)
  const totalOrders = expected.reduce((sum, row) => sum + row.orders, 0)
  if (extended !== 'top' && totalOrders > 0) {
    const overall = totalCents / totalOrders / 100
    for (const match of prose.matchAll(/(?:整体|总体|综合|合计|总计)(?:的|平均|加权平均)?客单价(?:均值|平均值)?[为是约达：:\s]*(\d+(?:\.\d+)?)\s*元/g)) {
      expect(Number(match[1]), match[0]).toBeCloseTo(overall, match[1].split('.')[1]?.length ?? 0)
    }
    let price = -1
    for (const line of prose.split('\n')) {
      const cells = line.split('\t')
      if (cells.length < 2) price = -1
      else if (cells.some(cell => cell === '区域')) price = cells.findIndex(cell => /^客单价(?:（元）|\(元\))?$/.test(cell))
      else if (price >= 0 && cells.some(cell => /^(合计|总计|整体)$/.test(cell)) && cells[price] !== '—') {
        expect(Number(cells[price]), line).toBeCloseTo(overall, 2)
      }
    }
  }
  // 数据范围里只有交易指标，无法用订单笔数替代客流，也不能把不同指标的首位写成相同。
  expect(prose).not.toMatch(/(?:不在|并非|而非|说明)(?:门店)?(?:客流|来客|进店人数|到店人数)/)
  if (expected[0].ticket < Math.max(...expected.map(row => row.ticket))) {
    expect(prose).not.toMatch(/销售额?(?:排名|排序)与客单价(?:排名|排序)(?:基本|大致|完全)?一致/)
  }
  // 比较对象旁可能带有该对象的原始值。先从界面定位基准，再校验绝对差及百分比的方向与分母。
  for (const match of prose.matchAll(/(?:比|较)([^，。；、（）()\s]{1,24}?)(?:的\s*([\d.]+)\s*(?:元|笔|件))?\s*(高|低|多|少)\s*([\d.]+)\s*(元|笔|件)\s*[（(，](?:高|低|多|少)?\s*([\d.]+)%/g)) {
    const [, name, stated, side, gap, unit, rate] = match
    const base = expected.find(row => row.region === name)
    if (!base) continue
    const fields = unit === '元' ? ['ticket','cents'] as const : unit === '笔' ? ['orders'] as const : ['items'] as const
    for (const field of fields) {
      const scale = unit === '元' ? 100 : 1
      const delta = Math.round(Number(gap) * scale)
      const direction = /高|多/.test(side) ? 1 : -1
      if (base[field] > 0 && expected.some(row => row[field] - base[field] === delta * direction)) {
        if (stated) expect(base[field] / scale, match[0]).toBeCloseTo(Number(stated), stated.split('.')[1]?.length ?? 0)
        expect(delta / base[field] * 100, match[0]).toBeCloseTo(Number(rate), rate.split('.')[1]?.length ?? 0)
      }
    }
  }
  // 截取前的对象不能重新进入标题、表格或建议。正向逐项查验之外还要反向排除多出的对象。
  for (const name of omitted) expect(prose).not.toContain(name)
  if (extended === 'top' && expected.some(item => item.items > 43)) expect(prose).toContain('重点区域')
  expect(prose).not.toMatch(/(?:已无|没有)(?:增长|扩张|提升)空间/)
  // 一对相同的订单笔数不能外推为其余区域全部相等。
  if (new Set(expected.map(row => row.orders)).size > 1) {
    expect(prose).not.toMatch(/(?:订单量|订单笔数|笔数)(?:已)?(?:与|和)(?:其他|另两|其余)(?:个)?区域(?:均|都)?持平/)
  }
  for (const row of expected) {
    expect(prose).toContain(row.region)
    if (extended === 'top') expect(prose).toContain(String(row.items))
    else {
      expect(prose).toContain((row.cents / 100).toFixed(2))
      expect(prose).toContain((row.ticket / 100).toFixed(2))
      expect(prose).toContain(String(row.orders))
    }
  }
  expect(text).not.toMatch(/比较用语已核对\s*按数据计算[^\n]*无法用本次数据核对|独立重算一致\s*\d+ 项指标一致[^\n]*无对应结果/)
}


/** 从普通成员本次加载的原始行独立按分汇总。报表月份是快照，不能跨快照重复相加。 */
function monthlyReference(text: string, name: string) {
  const rows = text.split('\n').map(row => row.split('\t'))
  const trend = name === '年内走势', budget = name === '预算目标'
  const key = trend ? '统计月份' : '区域'
  const fields = trend ? ['营业收入','营业成本'] : budget ? ['收入预算','毛利预算'] : ['本期营业收入','去年同期营业收入']
  const index = rows.findIndex(row => [key, ...fields].every(f => row.includes(f)))
  expect(index).toBeGreaterThanOrEqual(0)
  const headers = rows[index]
  const result = new Map<string, number[]>()
  for (const row of rows.slice(index + 1)) {
    if (row.length !== headers.length) break
    const cell = (k: string) => row[headers.indexOf(k)].trim().replaceAll(',', '')
    if (cell(trend ? '报表月份' : '统计月份') !== (trend ? '2026-03' : budget ? '2025-01' : '2026-01')) continue
    const id = cell(key)
    const a = result.get(id) ?? [0,0,0]
    fields.forEach((f,i) => { a[i] += Math.round(Number(cell(f))*100) })
    a[2]++
    result.set(id,a)
  }
  expect(result.size).toBe(trend ? 3 : 4)
  const values = Array.from(result, ([id,[first,second,n]]) => {
    expect(n).toBe(trend ? 1 : 4)
    return { id, first:first/100, second:second/100 }
  }).sort((a,b) => trend ? a.id.localeCompare(b.id) : b.first-a.first)
  return { key, fields, values }
}

/** 对比每行的归属、顺序和指标列。匹配不到字段或最终可见单元格时保留现场。 */
function verifyMonthly(text: string, ref: ReturnType<typeof monthlyReference>) {
  const rows = text.replaceAll(',','').split('\n').map(line => line.split('\t'))
  const head = rows.findIndex(row => row.some(t => t.includes(ref.key)) && row.length > 2)
  expect(head,text).toBeGreaterThanOrEqual(0)
  const labels = rows[head]
  const values = rows.slice(head+1).filter(row => row.length === labels.length)
  expect(values).toHaveLength(ref.values.length)
  for (const [i,item] of ref.values.entries()) {
    const row = values[i]
    expect(row[labels.findIndex(t => t.includes(ref.key))]).toBe(item.id)
    for (const [j,label] of ref.fields.entries()) {
      const idx = labels.findIndex(t => t.includes(label))
      expect(idx, labels.join(' ')).toBeGreaterThanOrEqual(0)
      expect(Number(row[idx]),row.join(' ')).toEqual(j ? item.second : item.first)
    }
  }
}

test('普通成员核对区域销售、订单与客单价并重查发布成果', async ({ page }) => {
  mkdirSync(out!, { recursive: true })
  writeFileSync(out + '/events.jsonl', '', { flag: 'wx' })
  const purpose = '核对2026年10月至11月各区域已完成订单的销售表现。'
  const rule = extended === 'missing' ? '按区域汇总各门店的退款金额，按退款金额降序列出。'
    : extended === 'top' ? '按区域汇总销售件数，只列出销售件数最多的两个区域，按件数从高到低排列。销售件数超过43件的区域在结论中注明「重点区域」，其他区域不标注。'
    : '请按区域列出销售额、订单笔数和客单价，按销售额从高到低排列。客单价是区域销售额除以该区域订单笔数，金额以元为单位，保留两位小数。'
  const unit = '门店区域核对 ' + round, topic = '区域经营简报 ' + round
  const start = Date.now()
  let stage = '登录', seq = 0, pictures = 0
  /** 所有事件立即写盘，意外中断时也能定位最后一次操作。 */
  function log(kind: string, value: string, metadata: object = {}) {
    appendFileSync(out + '/events.jsonl', JSON.stringify({ round, time: new Date().toISOString(), ms: Date.now() - start, stage, kind, value, ...metadata }) + '\n')
  }
  /** 将每次实际用户动作和系统反馈分开计时。 */
  async function action(name: string, run: () => Promise<unknown>, response = '', confirmation = false) {
    const n = ++seq
    log('action', name, { n, response, confirmation })
    await run()
    log('acted', name, { n })
  }
  /** 保存浏览器显示的内容及当时的页面地址，便于核查结果是否完整。 */
  async function capture(label: string, el = page.locator('main')) {
    const file = String(++pictures).padStart(2,'0') + '-' + label
    await page.screenshot({ animations: 'disabled', path: out + '/' + file + '.png' })
    writeFileSync(out + '/' + file + '.txt', await el.innerText())
    log('capture', file, { url: page.url() })
  }
  const btn = (name: string) => page.getByRole('button',{name, exact:true})
  const dialog = page.locator('dialog[open]')
  const click = (name: string, el: Locator = btn(name)) => action(name, () => el.click({timeout:15000}))
  const nav = (name: string) => click(name, page.getByRole('link',{name,exact:true}))
  const fill = (name: string, el: Locator, value: string) => action(name, () => el.fill(value, {timeout:10000}), value)
  const nameField = page.getByRole('textbox',{name:/^名称( ?\*)?$/})
  const preview = page.getByRole('complementary',{name:'效果预览'})
  /** 结论、图表和图表附表分别交付，展开附表比对最终对象、顺序和销售件数。 */
  async function checkChart(expected: ReturnType<typeof regionalTotals>, omitted: string[]) {
    await click('图表',preview.getByRole('button',{name:'图表',exact:true}))
    // 图表由重放接口异步生成。等到具体数据列可读，再展开数据表检查真实行，避免空白加载页通过反向断言。
    const chart = preview.locator('.result-chart').filter({has:page.getByRole('heading',{name:/件数|销量/})}).first()
    await expect(chart).toBeVisible({timeout:30000})
    await click('查看数据表',chart.getByText('查看数据表',{exact:true}))
    await expect(chart.getByRole('table')).toBeVisible()
    await capture('图表',preview)
    verifyTable(await chart.getByRole('table').innerText(), expected)
    for (const name of omitted) expect(await preview.innerText()).not.toContain(name)
    log('verified','图表数据与终态行一致')
  }
  /** 每 300ms 采样可见状态，仅把阶段、当前工作或字数的变化算作进度。 */
  async function task(label: string, trigger: string, busy: RegExp) {
    stage = label
    log('begin', label)
    await click(trigger)
    const indicator = page.getByRole('button',{name:busy})
    await expect(indicator).toBeVisible({timeout:15000})
    let last = '', sample = 0
    const started = Date.now()
    while (await indicator.isVisible()) {
      const message = (await page.locator('.agent-progress [role="status"]').allTextContents()).join(' ')
      if (message && last !== message) { log('progress', message); last = message }
      if (++sample === 12) await capture(label + '-进度')
      if (process.env.RULEHUB_JOURNEY_REFRESH === '1' && sample === 18) {
        await action('刷新', () => page.reload())
        await expect(indicator).toBeVisible({timeout:15000})
        await capture(label + '-恢复')
        // 仅在专门的中断轮次模拟设备临时断网，不改变业务输入和服务器任务。
        if (process.env.RULEHUB_JOURNEY_OFFLINE === '1' && label === '单元编排') {
          log('fault', '浏览器离线')
          try {
            await page.context().setOffline(true)
            await page.waitForTimeout(3000)
          } finally {
            await page.context().setOffline(false)
            log('network', '恢复联网')
          }
        }
      }
      if (Date.now() - started > 340000) throw Error(label + '长时间未结束')
      await page.waitForTimeout(300)
    }
    log('end', label)
    await capture(label)
  }
  /** 只发布本轮新建的对象，独立记录确认框和版本落地。 */
  async function publish(label: string) {
    stage = label
    log('begin', label)
    await click('发布版本')
    const ok = dialog.getByRole('button',{name:'确认发布'})
    // 发布前会先保存草稿，期间按钮显示忙碌；与其他步骤采用相同的等待上限。
    await expect(ok).toBeVisible({timeout:15000})
    log('prompt', await dialog.innerText())
    await action('确认发布', () => ok.click(), '确认发布', true)
    await expect(page.getByText(/已发布 v1/).first()).toBeVisible({timeout:30000})
    log('end', label)
    await capture(label)
  }

  page.on('pageerror', e => log('error',e.message))
  page.setDefaultTimeout(15000)
  try {
    if (extended === 'access') await page.setViewportSize({ width: 797, height: 900 })
    log('begin',stage)
    await action('进入平台', () => page.goto('/'))
    await expect(page.getByRole('link',{name:'本地用户登录'})).toBeVisible()
    await capture('入口',page.locator('body'))
    await nav('本地用户登录')
    await expect(page.locator('body')).toContainText('角色：普通用户')
    await click('账号菜单',page.getByLabel('账号菜单'))
    await expect(page.getByText('角色：普通用户')).toBeVisible()
    await capture('普通用户',page.locator('body'))
    log('end',stage)
    // 使用本次验收创建的旧链路重放，不编辑或发布版本。先从原单元可见数据重新求得核对值。
    const replay = process.env.RULEHUB_JOURNEY_REPLAY
    if (replay) {
      if (!/^[A-Z]\d*1220$/.test(replay)) throw Error('请指定本次验收轮次')
      stage = '重读原始范围'
      log('begin',stage)
      await nav('分析单元')
      await nav('门店区域核对 ' + replay)
      await nav('数据范围')
      await expect(page.getByText(/^\d+ 行$/).first()).toBeVisible({timeout:30000})
      await capture('原始范围')
      const visible = await page.locator('main').innerText()
      const expected = regionalTotals(visible)
      const omitted = regionalTotals(visible,true).map(row => row.region).filter(name => !expected.some(row => row.region === name))
      await nav('分析主题')
      await nav('区域经营简报 ' + replay)
      await nav('单元配置')
      await expect(preview.getByRole('article',{name:'主题结论'})).toBeVisible()
      await capture('重放前',preview)
      log('end',stage)
      await task('主题综合','重新生成预览',/正在生成/)
      stage = '复查旧链路'
      log('begin',stage)
      await expect(preview.getByRole('article',{name:'主题结论'})).toBeVisible()
      await capture('重放后',preview)
      verifyConclusion(await preview.innerText(), expected, omitted)
      if (extended === 'top') await checkChart(expected, omitted)
      log('end',stage)
      return
    }
    // 单独的权限检查只打开前端路由，不调用管理接口，也不改变成员身份。
    if (extended === 'access') {
      stage = '授权与目录'
      log('begin',stage)
      await expect(page.getByRole('button',{name:'系统管理'})).toHaveCount(0)
      await nav('前往数据集目录')
      await fill('搜索数据集',page.getByPlaceholder('名称、编码、来源或标签'),'门店销售汇总')
      const dataset = 'HTTP 示例 · 门店销售汇总'
      const link = page.getByRole('link',{name:dataset,exact:true})
      await expect(link).toBeVisible()
      await capture('目录')
      await click('打开数据集名称',link)
      await expect(page.getByRole('heading',{name:dataset,exact:true})).toBeVisible()
      await capture('授权详情')
      for (const route of ['/members','/logs','/api-keys']) {
        await action('在地址栏打开受限页面',()=>page.goto(route),route)
        await expect(page.locator('main')).toContainText('没有此页面的访问权限')
        await capture('权限'+route.slice(1))
      }
      log('end',stage)
      return
    }
    // 仅读取先前在本机生成的失败预览，确认打开旧对象也不能把替代数据当成有效成果。
    if (extended === 'unitHistory' || extended === 'history' || extended === 'projection' || extended === 'shape' || extended === 'badge' || extended === 'ranking') {
      const ranking = extended === 'ranking'
      const projection = extended === 'projection'
      const shape = extended === 'shape'
      const badge = extended === 'badge'
      const issue = extended === 'unitHistory' ? /历史预览的金额单位与数据集登记不符/ : ranking ? /历史预览同时展示了同一规则的完整榜单和截取结果/ : badge ? /历史结论的条件标签与行数据不符/ : shape ? /历史结论表格数据与表头不符/ : projection ? /最终展示遗漏.*订单笔数/ : /未完成计算/
      for (const suffix of extended === 'unitHistory' ? ['C41220'] : ranking ? ['N31220'] : badge ? ['R21220'] : shape ? ['G21220'] : projection ? ['A21220'] : ['M1220', 'N1220']) {
        stage = '重查失败预览 ' + suffix
        log('begin', stage)
        await click('分析单元',page.getByRole('region',{name:'分析中心'}).getByRole('link',{name:'分析单元',exact:true}))
        await nav((extended === 'unitHistory' ? '一月区域预算 ' : '门店区域核对 ') + suffix)
        await nav('规则配置')
        await expect(preview).toContainText(issue, { timeout: 15000 })
        await expect(preview.getByRole('article')).toHaveCount(0)
        await capture('旧记录' + suffix, preview)
        // 原记录已有发布版本，仅验证再次查看草稿时可见的提示，不更改现有版本。
        if (shape || badge) {
          log('end', stage)
          continue
        }
        // 只检查发布前说明。平台允许单独发布单元配置，但不得把替代数据固化到新链路。
        await click('发布版本')
        await expect(dialog).toContainText('不会产生新的链路版本')
        await expect(dialog).toContainText(issue)
        await capture('不可发布链路' + suffix,dialog)
        await click('返回编辑',dialog.getByRole('button',{name:'返回编辑',exact:true}))
        log('end', stage)
      }
      return
    }
    // 停止只针对本次验收自己新建的对象，核对上次交付内容不变且执行记录如实标注停止。
    if (extended === 'stop') {
      const target = process.env.RULEHUB_JOURNEY_STOP_UNIT
      if (!target || !/^门店区域核对 [A-Z]\d*1220$/.test(target)) throw Error('请指定本次验收单元')
      stage = '停止与重开'
      log('begin',stage)
      await nav('分析单元')
      await nav(target)
      await nav('规则配置')
      const previous = preview.getByRole('article',{name:'综合结论'})
      await expect(previous).toBeVisible({timeout:20000})
      const original = await previous.innerText()
      await capture('原结论',preview)
      await click('重新编排')
      const phase = page.getByRole('region',{name:'效果预览进度'})
      await expect(phase).toBeVisible()
      await page.waitForTimeout(3200)
      await capture('执行中',phase)
      await click('停止',phase.getByRole('button',{name:'停止'}))
      await expect(page.getByText('已停止，本次没有生成新的结果。').first()).toBeVisible({timeout:15000})
      await capture('已停止',preview)
      await action('刷新页面',()=>page.reload())
      await expect(previous).toBeVisible({timeout:20000})
      expect(await previous.innerText()).toEqual(original)
      await capture('原结论保留',preview)
      await click('数据加工')
      await nav('执行记录')
      const row = page.getByRole('row').filter({ hasText: target }).first()
      await expect(row).toContainText('已停止')
      await capture('停止记录',row)
      log('end',stage)
      return
    }
    // 每轮从全新单元开始。两个独立数据集的一月收入应可交叉对账，报表快照只取指定期次。
    const business = extended === 'multi' ? [
      { name:'同比汇总', unit:'一月收入对照 '+round, purpose:'了解各区域一月收入与上年同期的差异。', rule:'请按区域列出2026年1月的本期营业收入和去年同期营业收入，按本期营业收入从高到低排列，金额用元，保留两位小数。' },
      { name:'年内走势', unit:'一季度经营走势 '+round, purpose:'了解一季度每月的收入和成本变化。', rule:'以2026年3月报表为准，按统计月份从早到晚列出各月营业收入和营业成本，金额用元，保留两位小数。' }
    ] : extended === 'budget' ? [
      { name:'预算目标', unit:'一月区域预算 '+round, purpose:'了解各区域一月收入与毛利预算。', rule:'请按区域汇总2025年1月的收入预算和毛利预算，按收入预算从高到低排列，金额用万元，保留两位小数。' }
    ] : []
    const members = business.length ? business : [{ name:'门店销售汇总', unit, purpose, rule }]
    let expected: ReturnType<typeof regionalTotals> = [], omitted: string[] = []
    const references: ReturnType<typeof monthlyReference>[] = []
    for (const member of members) {
    const {name, unit, purpose, rule} = member
    const dataset = (business.length ? '经营分析 · ' : 'HTTP 示例 · ')+name
    stage = '配置单元'
    log('begin',stage)
    await click('分析单元',page.getByRole('region',{name:'分析中心'}).getByRole('link',{name:'分析单元',exact:true}))
    await click('新建分析单元')
    await fill('名称',nameField,unit)
    await fill('业务说明',page.getByRole('textbox',{name:'业务说明'}),purpose)
    await nav('数据范围')
    await click('批量选择数据集')
    await fill('筛选数据集',dialog.getByRole('searchbox'),name)
    await click(dataset, dialog.getByRole('checkbox',{name:new RegExp('^'+dataset+'\\s')}))
    await click('添加所选数据集')
    await expect(page.getByText(/^\d+ 行$/).first()).toBeVisible({timeout:30000})
    await capture('数据范围')
    const visible = await page.locator('main').innerText()
    if (business.length) {
      const ref = monthlyReference(visible, name)
      references.push(ref)
      log('reference', name, ref)
    } else {
    expected = regionalTotals(visible)
    omitted = regionalTotals(visible, true).map(row => row.region).filter(name => !expected.some(row => row.region === name))
    log('reference', '按门店行计算', { expected })
    }
    await nav('规则配置')
    await click('添加逻辑规则草稿')
    await fill('规则草稿',dialog.locator('textarea').first(),rule)
    await click('添加',dialog.getByRole('button',{name:'添加',exact:true}))
    log('end',stage)
    await task('规则润色','生成润色',/正在润色/)
    await expect(page.getByText('已润色', { exact: true }).first()).toBeVisible()
    await task('单元编排','开始编排',/正在编排/)
    if (extended === 'missing') {
      const notice = preview.getByRole('status').filter({ hasText: /未完成计算/ })
      await expect(notice).toBeVisible()
      await expect(notice).toContainText('退款')
      await expect(notice).toContainText('数据范围')
      await expect(preview.getByRole('article')).toHaveCount(0)
      await expect(page.getByRole('region',{name:'加工后数据'})).toHaveCount(0)
      await capture('未完成提示',preview)
      log('verified','缺少要求的指标，未交付替代数据')
      return
    }
    await expect(preview.getByRole('article',{name:'综合结论'})).toBeVisible()
    stage = '检查加工'
    log('begin',stage)
    await click('算子链路')
    await capture('链路',dialog)
    await action('关闭链路',()=>page.keyboard.press('Escape'))
    const views = page.getByRole('group',{name:'预览内容'})
    await click('数据',views.getByRole('button',{name:'数据',exact:true}))
    await capture('加工后数据',page.getByRole('region',{name:'加工后数据'}))
    if (business.length) verifyMonthly(await page.getByRole('region',{name:'加工后数据'}).innerText(), references.at(-1)!)
    else verifyTable(await page.getByRole('region',{name:'加工后数据'}).innerText(), expected)
    await click('结论',views.getByRole('button',{name:'结论',exact:true}))
    await capture('单元结论',preview)
    log('end',stage)
    if (business.length) {
      const body = (await preview.getByRole('article',{name:'综合结论'}).innerText()).replaceAll(',','')
      for (const row of references.at(-1)!.values) for (const n of [row.first,row.second]) expect(body).toContain(n.toFixed(2))
    } else verifyConclusion(await preview.innerText(), expected, omitted)
    log('verified','终态表及单元结论')
    await publish('发布单元')
    }
    if (references.length === 2) {
      expect(references[0].values.reduce((s,x) => s+Math.round(x.first*100),0)).toBe(Math.round(references[1].values[0].first*100))
      log('verified','区域收入与同月报表一致')
    }
    stage = '配置主题'
    log('begin',stage)
    await nav('分析主题')
    await click('新建分析主题')
    await fill('主题名称',nameField,business.length ? (members.length > 1 ? '一季度经营与一月区域收入 '+round : '区域预算简报 '+round) : topic)
    await expect(page.getByText('已保存')).toBeVisible({timeout:15000})
    await nav('单元配置')
    await click('添加单元')
    if (members.length > 1) {
      for (const member of members) await click('选择'+member.unit,dialog.getByRole('checkbox',{name:'选择'+member.unit,exact:true}))
      await click('添加所选单元', dialog.getByRole('button',{name:/添加所选单元/}))
    } else await click('选择本轮单元',dialog.getByRole('button',{name:'添加'+members[0].unit,exact:true}))
    log('end',stage)
    await task('主题综合','生成预览',/正在生成/)
    await expect(preview.getByRole('article',{name:'主题结论'})).toBeVisible()
    await capture('主题结论',preview)
    const article = preview.getByRole('article',{name:'主题结论'})
    const generated = await article.innerText()
    if (business.length) {
      for (const ref of references) for (const row of ref.values) {
        if (ref.key === '区域') expect(generated).toContain(row.id)
        expect(generated.replaceAll(',','')).toContain(row.first.toFixed(2))
      }
    } else verifyConclusion(await preview.innerText(), expected, omitted)
    log('verified','主题结论')
    await publish('发布主题')
    stage = '重查'
    log('begin',stage)
    await action('刷新页面',()=>page.reload())
    await expect(page.getByText(/历史预览 · 生成于/).first()).toBeVisible({timeout:30000})
    await capture('重查',preview)
    expect(await article.innerText()).toEqual(generated)
    log('verified','重开结论逐字一致')
    if (extended === 'top') await checkChart(expected, omitted)
    log('end',stage)
  } catch (e) {
    log('error', String(e).slice(0,450))
    await capture('中断',page.locator('body')).catch(()=>{})
    throw e
  }
})
