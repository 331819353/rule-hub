import { createHash, randomUUID } from 'node:crypto'
import { expect, test, type Locator, type Page, type Route } from '@playwright/test'
import { editRuleDraft, ruleDraftTexts } from './ruleDrafts'

const polished = {
  draftFingerprint: '',
  summary: '库存低时标记为复核。',
  logicCards: [{ title: '低库存复核', instruction: '当 amount 小于 7 时，标记为 复核', sourceRuleIds: ['logic_polish'] }],
  styleCards: [],
  changes: ['合并判定'],
  conflicts: [],
}

declare global {
  interface Window {
    sendPolishFrame: (frame: { type: string; data: unknown }) => void
    sendRulePreviewFrame: (frame: { type: string; data: unknown }) => void
    rulePreviewRequests: string[]
    abortedRulePreviews: number
  }
}

// Create a stored rule revision for the editor. Tests that mock Pi's cards also
// provide a matching sample response, independently of the local model.
async function ruleFixture(page: Page, baseURL: string, name: string, datasetIds = ['inventory'], withStyle = false) {
  const fixture = JSON.parse(process.env.RULEHUB_E2E_DATA!) as {
    tenantId: string; tableId: string; fields: Record<string, string>
  }
  await page.goto('/api/v1/admin/auth/login?account=primary&returnTo=%2F')
  const base = '/api/v1/admin/records/' + fixture.tenantId
  const { data: { csrfToken } } = await (await page.request.get('/api/v1/admin/session')).json()
  async function admin(method: string, path: string, data?: object, status = 200) {
    const response = await page.request.fetch(base + path, {
      method, data, headers: { Origin: baseURL, 'X-CSRF-Token': csrfToken, 'Idempotency-Key': randomUUID() },
    })
    const result = await response.json()
    expect(response.status(), method + ' ' + path + ': ' + JSON.stringify(result.error)).toBe(status)
    return result.data
  }
  const sourceId = (await admin('GET', '/result-tables')).items.find(
    (item: { tableId: string }) => item.tableId === fixture.tableId).sourceId
  const unit = await admin('POST', '/scenes', { config: { name,
    datasets: datasetIds.map(datasetId => ({ datasetId, tableId: fixture.tableId, sourceId,
      name: datasetId === 'inventory' ? '库存样本' : '库存备份',
      filter: { fieldId: fixture.fields.id, operator: 'gte', value: 12000 } })) } }, 201)
  await admin('POST', '/scenes/' + unit.code + '/publish', { draftRevision: unit.draftRevision, expectedCurrentVersion: null, changeNote: '润色触发基线' })
  // 规则保存在分析单元草稿中；页面入口是单元的「规则配置」页签。
  const rules = '/scenes/' + unit.code
  const published = await admin('GET', rules)
  // Match the platform's serialized rule fields, including its default weight,
  // so the saved candidate can travel through the real draft API.
  const logic = [{
    ruleId: 'logic_polish', name: '库存复核', type: 'anomaly', weight: 0, enabled: true, instruction: '当 amount 小于 7 时，标记为 复核',
  }]
  const style = withStyle ? [{
    ruleId: 'style_polish', name: '差额强调', type: 'highlight', weight: 0, enabled: true, instruction: '差额使用粗体。',
  }] : []
  const config = { ...published.config, agentLogicRules: logic, ...(style.length ? { agentStyleRules: style } : {}) }
  const saved = await admin('PUT', rules + '/draft', { draftRevision: published.draftRevision, config })
  const storedPolish = { ...polished, draftFingerprint: createHash('sha256').update(JSON.stringify({ logic, style })).digest('hex') }
  return { fixture, base, rules, admin, saved, storedPolish, logic, style }
}

// Return a previously saved candidate on the normal resource read. The fixture
// models records created before the current editor session.
async function openWithStoredPolish(page: Page, apiPath: string) {
  await page.route('**' + apiPath, async route => {
    const response = await route.fetch()
    const record = await response.json()
    record.data.config.ruleOptimization = { ...polished, draftFingerprint: 'stored' }
    await route.fulfill({ response, json: record })
  })
}

/** 只替换发起编排的 POST；读取历史预览的 GET 照常访问后端。 */
async function mockPreview(page: Page, apiPath: string, handle: (route: Route) => Promise<void> | void) {
  await page.route('**' + apiPath + '/rule-conclusion-preview', route =>
    route.request().method() === 'POST' ? handle(route) : route.fallback())
}

/** 流程节点下当前显示的逐条日志。明细直接列在所选节点下，无需另外展开。 */
const logEntries = (progress: Locator) => progress.locator('.agent-log > li')

const waiting = '已收到请求，正在准备。'
const stalePreview = { status: 400, json: { error: { code: 'INVALID_REQUEST', field: '/optimization',
  message: '润色结果与当前草稿或数据集范围不匹配，请重新润色后再预览。', details: { reason: 'STALE_RULE_OPTIMIZATION' } } } }

test('重新打开草稿并多次预览时持续沿用已保存的润色', async ({ page, baseURL }) => {
  const { base, fixture, rules, admin, saved, storedPolish } = await ruleFixture(page, baseURL!, '沿用已保存润色验收', ['inventory', 'backup'])
  const next = await admin('PUT', rules + '/draft', { draftRevision: saved.draftRevision,
    config: { ...saved.config, ruleOptimization: storedPolish } })
  expect(next.config.ruleOptimization).toEqual(storedPolish)
  const previews: string[] = []
  let polishes = 0
  await page.route('**' + base + rules + '/rule-optimization', route => {
    polishes++
    return route.abort()
  })
  await mockPreview(page, base + rules, route => {
    expect(route.request().postDataJSON().optimization).toEqual(storedPolish)
    previews.push('conclusion')
    return route.fulfill({ json: { data: { unitConclusion: null } } })
  })
  await page.goto('/records/' + fixture.tenantId + rules + '?tab=rules')
  await expect(page.getByText(polished.summary, { exact: true })).toBeVisible()
  const start = page.getByRole('button', { name: '开始编排', exact: true })
  await start.click()
  await expect(page.getByText('本次分析没有符合规则的结论。')).toBeVisible()
  await page.reload()
  await expect(page.getByText(polished.summary, { exact: true })).toBeVisible()
  await start.click()
  await expect(page.getByText('本次分析没有符合规则的结论。')).toBeVisible()
  expect(previews).toEqual(['conclusion', 'conclusion'])
  expect(polishes).toBe(0)
})

test('预览拒绝过期润色时保留结果，明确重新润色才发送请求', async ({ page, baseURL }) => {
  const { base, fixture, rules } = await ruleFixture(page, baseURL!, '过期润色验收', ['inventory', 'backup'])
  await openWithStoredPolish(page, base + rules)
  const rejected: number[] = []
  const refreshes: boolean[] = []
  let conflict = false
  await mockPreview(page, base + rules, route => {
    const { optimization } = route.request().postDataJSON()
    expect(optimization.draftFingerprint).toBe('stored')
    if (conflict) return route.fulfill({ status: 400, json: { error: {
      code: 'INVALID_REQUEST', field: '/optimization', message: '请先处理适用于该数据集的冲突',
    } } })
    rejected.push(1)
    return route.fulfill(stalePreview)
  })
  await page.route('**' + base + rules + '/rule-optimization', route => {
    refreshes.push(route.request().postDataJSON().refresh)
    return route.fulfill({ json: { data: { fallback: { mode: 'original-drafts' } } } })
  })
  await page.goto('/records/' + fixture.tenantId + rules + '?tab=rules')
  const start = page.getByRole('button', { name: '开始编排', exact: true })
  const refresh = page.getByRole('button', { name: '重新润色', exact: true })
  const summary = page.getByText(polished.summary, { exact: true })
  await start.click()
  await expect(page.getByText('原因：' + stalePreview.json.error.message, { exact: true })).toBeVisible()
  await expect(summary).toBeVisible()
  expect(rejected).toEqual([1])
  expect(refreshes).toEqual([])

  await refresh.click()
  await expect(page.getByText('本次重新润色未生成结果，已保留原有润色。', { exact: true })).toBeVisible()
  await expect(summary).toBeVisible()
  expect(rejected).toEqual([1])
  expect(refreshes).toEqual([true])

  conflict = true
  await start.click()
  await expect(page.getByText('原因：请先处理适用于该数据集的冲突', { exact: true })).toBeVisible()
  expect(refreshes).toEqual([true])
})

test('重新润色期间编辑草稿时，旧的候选结果不会覆盖编辑', async ({ page, baseURL }) => {
  const { base, fixture, rules } = await ruleFixture(page, baseURL!, '润色时编辑草稿验收')
  await openWithStoredPolish(page, base + rules)
  let finishPolish!: () => void
  const gate = new Promise<void>(resolve => { finishPolish = resolve })
  await page.route('**' + base + rules + '/rule-optimization', async route => {
    expect(route.request().postDataJSON().refresh).toBe(true)
    await gate
    await route.fulfill({ json: { data: { ...polished, summary: '旧规则的结果' } } })
  })
  await page.goto('/records/' + fixture.tenantId + rules + '?tab=rules')
  await page.getByRole('button', { name: '重新润色', exact: true }).click()
  await expect(page.getByRole('button', { name: '正在润色…', exact: true })).toBeVisible()
  const edited = '当 amount 小于 2 时，标记为复核'
  await editRuleDraft(page, 1, edited)
  const response = page.waitForResponse('**' + rules + '/rule-optimization')
  finishPolish()
  await (await response).finished()
  await expect(ruleDraftTexts(page).first()).toHaveText(edited)
  await expect(page.getByText('旧规则的结果', { exact: true })).toHaveCount(0)
})

test('规则润色完成后，按加工结果生成综合结论', async ({ page, baseURL }) => {
  const { fixture, base, rules, storedPolish } = await ruleFixture(page, baseURL!, '规则与加工验收', ['inventory', 'backup'], true)
  const order: string[] = []
  const optimization = { ...polished, summary: '', draftFingerprint: storedPolish.draftFingerprint,
    logicCards: [{ ...polished.logicCards[0], datasetIds: ['inventory'] }],
    styleCards: [{ title: '差额强调', instruction: '差额使用粗体。', datasetIds: ['backup'], sourceRuleIds: ['style_polish'] }] }
  await page.route('**' + base + rules + '/rule-optimization', async route => {
    expect(Object.keys(route.request().postDataJSON()).sort()).toEqual(['draftRevision', 'drafts'])
    order.push('polish')
    await route.fulfill({ json: { data: optimization } })
  })
  await mockPreview(page, base + rules, async route => {
    expect(route.request().postDataJSON().optimization).toEqual(optimization)
    order.push('conclusion')
    await route.fulfill({ json: { data: { unitConclusion: null } } })
  })
  await page.goto('/records/' + fixture.tenantId + rules + '?tab=rules')
  await page.getByRole('button', { name: '生成润色', exact: true }).click()
  const step = page.getByRole('region', { name: /^计算规则/ }).getByRole('listitem')
  await expect(step.getByText(optimization.logicCards[0].instruction, { exact: true })).toBeVisible()
  await expect(step.getByText('库存样本', { exact: true })).toBeVisible()
  expect(order).toEqual(['polish'])
  await page.getByRole('button', { name: '开始编排', exact: true }).click()
  await expect(page.getByText('本次分析没有符合规则的结论。')).toBeVisible()
  await expect(page.getByRole('region', { name: '规则预览结论' }).getByRole('table')).toHaveCount(0)
  // 没有加工记录时不能查看算子链路。
  await expect(page.getByRole('button', { name: '算子链路', exact: true })).toBeDisabled()
  expect(order).toEqual(['polish', 'conclusion'])
})

test('编辑和保存草稿后，只有点击生成才润色新修订', async ({ page, baseURL }) => {
  const { fixture, base, rules, logic, saved } = await ruleFixture(page, baseURL!, '规则润色手动触发验收')
  const editedLogic = logic.map(rule => ({ ...rule, instruction: '当 amount 小于 4 时，标记为 复核' }))
  const editedFingerprint = createHash('sha256').update(JSON.stringify({ logic: editedLogic, style: [] })).digest('hex')
  const requests: number[] = []
  await page.route('**' + base + rules + '/rule-optimization', route => {
    requests.push(route.request().postDataJSON().draftRevision)
    return route.fulfill({ json: { data: { ...polished, draftFingerprint: editedFingerprint } } })
  })

  await page.goto('/records/' + fixture.tenantId + rules + '?tab=rules')
  const generate = page.getByRole('button', { name: '生成润色', exact: true })
  await expect(generate).toBeEnabled()
  expect(requests).toEqual([])

  await editRuleDraft(page, 1, '当 amount 小于 4 时，标记为 复核')
  await expect(page.getByRole('status', { name: '已保存', exact: true })).toBeVisible()
  await expect(generate).toBeEnabled()
  expect(requests).toEqual([])

  await generate.click()
  await expect(page.getByText(polished.summary, { exact: true })).toBeVisible()
  expect(requests).toEqual([saved.draftRevision + 1])
})

// Drive the negotiated browser stream one frame at a time while the real
// draft API continues to load and save the editor fixture.
test('润色日志记录实际阶段，并在手动生成时重新开始', async ({ page, baseURL }) => {
  const { fixture, base, rules, storedPolish } = await ruleFixture(page, baseURL!, '规则润色进度验收')
  await page.addInitScript(path => {
    const original = window.fetch.bind(window)
    window.fetch = (input, init) => {
      const url = new URL(input instanceof Request ? input.url : String(input), location.href)
      if (url.pathname !== path || new Headers(init?.headers).get('Accept') !== 'application/x-ndjson') return original(input, init)
      const stream = new ReadableStream<Uint8Array>({ start(controller) {
        window.sendPolishFrame = frame => {
          controller.enqueue(new TextEncoder().encode(JSON.stringify(frame) + '\n'))
          if (frame.type !== 'data') controller.close()
        }
      } })
      return Promise.resolve(new Response(stream, { headers: { 'Content-Type': 'application/x-ndjson' } }))
    }
  }, base + rules + '/rule-optimization')
  await page.setViewportSize({ width: 390, height: 800 })
  await page.emulateMedia({ reducedMotion: 'no-preference' })
  await page.goto('/records/' + fixture.tenantId + rules + '?tab=rules')
  await page.getByRole('button', { name: '生成润色', exact: true }).click()
  const progress = page.getByRole('region', { name: '润色进度' })
  const send = (type: string, data: unknown) => page.evaluate(frame => window.sendPolishFrame(frame), { type, data })
  await expect(progress.getByRole('status')).toHaveText(waiting)
  await expect(logEntries(progress)).toHaveCount(0)
  await progress.scrollIntoViewIfNeeded()
  const arc = progress.locator('.progress-spinner path')
  const rotation = () => arc.evaluate(node => getComputedStyle(node).transform)
  const angle = await rotation()
  await expect.poll(rotation).not.toBe(angle)
  const stamp = '2026-12-04T01:00:00.000Z'
  await send('data', { stage: 'requested', message: '已读取 3 条草稿。', timestamp: stamp })
  await send('data', { stage: 'planning', message: '等待第 1 轮响应。', modelAttempt: 1 })
  await send('data', { stage: 'planning', message: '收到第 17 个响应片段。', modelAttempt: 1 })
  const entries = logEntries(progress)
  await expect(entries).toHaveCount(2)
  await expect(entries.last()).toHaveText('收到第 17 个响应片段。')
  await expect(entries.first().locator('time')).toHaveAttribute('datetime', stamp)
  const longMessage = '已记录本次计划。' + '长记录'.repeat(150)
  await send('data', { stage: 'executing', message: longMessage })
  await expect(entries.last()).toHaveText(longMessage)
  const log = progress.locator('.agent-lines')
  expect(await log.evaluate(node => node.scrollHeight > node.clientHeight && node.scrollWidth <= node.clientWidth)).toBe(true)
  await page.emulateMedia({ reducedMotion: 'reduce' })
  await expect(arc).toHaveCSS('animation-name', 'none')
  await send('data', { stage: 'reviewing', message: '已完成 2 项复核。' })
  await expect(entries).toHaveCount(4)
  // 进入下一阶段后只列该阶段的日志；点已完成的节点可回看，未到达的节点不能点。
  await send('data', { stage: 'planning', step: 'write', message: '正在整理第 1 条规则。' })
  await expect(entries).toHaveText(['正在整理第 1 条规则。'])
  await expect(progress.getByRole('button', { name: '独立复核' })).toBeDisabled()
  await progress.getByRole('button', { name: /^读取规则与字段/ }).click()
  await expect(entries).toHaveCount(4)
  // 回看期间新日志不会切走所选阶段。
  await send('data', { stage: 'executing', step: 'submit', message: '第 1 次提交。' })
  await expect(entries).toHaveCount(4)
  await progress.getByRole('button', { name: '回到当前阶段', exact: true }).click()
  await expect(entries).toHaveText(['正在整理第 1 条规则。', '第 1 次提交。'])
  // 新建议带有参考写法，旧版的文字意见也要转成写明位置与改法的卡片。
  const note = '请复核库存统计口径。'
  const example = '按库存金额从低到高排列。'
  await send('complete', { ...polished, validationNotes: [note], draftFingerprint: storedPolish.draftFingerprint,
    advice: [{ level: 'recommended', target: 'style', title: '补充排列顺序', issue: '草稿没有规定结果的先后顺序。', action: '添加一条排序规则。', example }] })
  await expect(page.getByText(polished.summary, { exact: true })).toBeVisible()
  const advice = page.getByRole('region', { name: '如何修改规则', exact: true })
  await expect(advice.locator('.rule-advice-card')).toHaveCount(2)
  await expect(advice.locator('.rule-advice-card').filter({ hasText: note })).toContainText('规则配置 › 逻辑规则草稿')
  await advice.getByRole('button', { name: '用参考写法添加草稿' }).click()
  const suggested = page.getByRole('dialog', { name: '添加样式规则草稿', exact: true })
  await expect(suggested.getByRole('textbox')).toHaveValue(example)
  await suggested.getByRole('button', { name: '取消', exact: true }).click()
  await expect(page.getByText('已润色', { exact: true })).toBeVisible()
  await expect(page.getByText('待确认的冲突', { exact: true })).toHaveCount(0)
  // 处理日志只在润色进行中显示，规则产出后收起。
  await expect(progress).toHaveCount(0)
  await editRuleDraft(page, 1, '当 amount 小于 5 时，标记为复核')
  await page.getByRole('button', { name: '生成润色', exact: true }).click()
  await expect(progress.getByRole('status')).toHaveText(waiting)
  await expect(logEntries(progress)).toHaveCount(0)
  await send('data', { stage: 'planning' })
  await expect(logEntries(progress)).toHaveCount(1)
  await send('complete', { fallback: { mode: 'original-drafts' } })
  await expect(page.getByText('润色未生成，效果预览与发布按原草稿执行，可稍后重新润色。', { exact: true })).toBeVisible()
  // 没有产出规则时保留本次日志，便于查看停在哪一步。
  await expect(progress.getByRole('status')).toContainText('没有生成新的结果')
})

// 润色期间自动保存会增加修订号。结束时没有得到结果，仍要说明原因，不能变成像没有润色过的空白状态。
test('润色期间保存过草稿，失败后仍显示原因', async ({ page, baseURL }) => {
  const { fixture, base, rules } = await ruleFixture(page, baseURL!, '润色失败说明验收')
  let release = () => {}
  const waitingForSave = new Promise<void>(resolve => { release = resolve })
  await page.route('**' + base + rules + '/rule-optimization', async route => {
    await waitingForSave
    await route.fulfill({ status: 200, contentType: 'application/x-ndjson', body: [
      { type: 'data', data: { stage: 'planning', step: 'read', message: '已读取草稿。' } },
      { type: 'error', status: 502, requestId: 'req-polish', error: { code: 'INVALID_PI_OUTPUT', message: '润色结果没有通过保存前的校验，请重新润色' } },
    ].map(frame => JSON.stringify(frame) + '\n').join('') })
  })
  await page.goto('/records/' + fixture.tenantId + rules + '?tab=rules')
  await page.getByRole('button', { name: '生成润色', exact: true }).click()
  await expect(page.getByRole('region', { name: '润色进度' })).toBeVisible()
  const saved = page.waitForResponse(response => response.request().method() === 'PUT' && response.url().endsWith('/draft'))
  await editRuleDraft(page, 1, '当 amount 小于 6 时，标记为 复核')
  await saved
  await expect(page.getByRole('status', { name: '已保存', exact: true })).toBeVisible()
  release()
  await expect(page.getByText('本次润色暂未生成，效果预览与发布按原草稿执行，可稍后重新润色。')).toBeVisible()
  await expect(page.getByRole('region', { name: '润色进度' })).toContainText('规则润色已停止')
})

// Simulate incrementally flushed Pi activity for the two requests in a preview.
test('点击后才运行效果预览，统一展示加工和综合结论日志', async ({ page, baseURL }) => {
  const { fixture, base, rules } = await ruleFixture(page, baseURL!, '效果预览进度验收')
  await openWithStoredPolish(page, base + rules)
  await page.addInitScript(prefix => {
    const original = window.fetch.bind(window)
    window.rulePreviewRequests = []
    window.abortedRulePreviews = 0
    window.fetch = (input, init) => {
      const url = new URL(input instanceof Request ? input.url : String(input), location.href)
      const operation = url.pathname.slice(prefix.length)
      // 打开页面时会以 GET 读取历史预览，不算发起编排。
      if (!url.pathname.startsWith(prefix) || operation !== '/rule-conclusion-preview' || init?.method !== 'POST') {
        return original(input, init)
      }
      window.rulePreviewRequests.push(operation)
      if (new Headers(init?.headers).get('Accept') !== 'application/x-ndjson') return original(input, init)
      const stream = new ReadableStream<Uint8Array>({ start(controller) {
        let finished = false
        window.sendRulePreviewFrame = frame => {
          controller.enqueue(new TextEncoder().encode(JSON.stringify(frame) + '\n'))
          if (frame.type !== 'data') {
            finished = true
            controller.close()
          }
        }
        init?.signal?.addEventListener('abort', () => {
          if (finished) return
          window.abortedRulePreviews++
          controller.error(init.signal?.reason)
        }, { once: true })
      } })
      return Promise.resolve(new Response(stream, { headers: { 'Content-Type': 'application/x-ndjson' } }))
    }
  }, base + rules)
  await page.goto('/records/' + fixture.tenantId + rules + '?tab=rules')
  await expect(page.getByText(polished.summary, { exact: true })).toBeVisible()
  const start = page.getByRole('button', { name: '开始编排', exact: true })
  expect(await page.evaluate(() => window.rulePreviewRequests)).toEqual([])

  await start.click()
  const progress = page.getByRole('region', { name: '效果预览进度' })
  const requests = () => page.evaluate(() => [...window.rulePreviewRequests])
  await expect.poll(requests).toEqual(['/rule-conclusion-preview'])
  await expect(progress.getByRole('status')).toHaveText(waiting)
  const send = (type: string, data: unknown) => page.evaluate(frame => window.sendRulePreviewFrame(frame), { type, data })
  await send('data', { stage: 'planning', message: '加工请求已发起。' })
  const entries = logEntries(progress)
  await expect(entries).toHaveCount(1)
  await send('data', { stage: 'planning', message: '正在生成综合结论。' })
  await expect(entries).toHaveText(['加工请求已发起。', '正在生成综合结论。'])
  await send('complete', { unitConclusion: { title: '库存结论', sections: [{ heading: '发现', layout: 'paragraphs', items: ['库存需要复核。'] }],
    processedDatasets: [{ id: 'p1', name: '低库存', input: 'd1', source: 'd1', sourceName: '库存样本', rowCount: 2, columns: [], rows: [],
      steps: [{ index: 1, op: 'filter', ruleRef: 'L1', inputRows: 5, outputRows: 2, detail: { match: 'all', conditions: [{ field: 'amount', op: 'lt', value: '7' }] } }] }] } })
  await expect(page.getByText('库存需要复核。')).toBeVisible()
  // 「数据」页展示加工后的数据；「算子链路」按数据集说明从数据源到输出的每一步。
  const content = page.getByRole('group', { name: '预览内容' })
  await content.getByRole('button', { name: '数据', exact: true }).click()
  await page.getByRole('button', { name: '算子链路', exact: true }).click()
  const chains = page.getByRole('dialog', { name: '算子链路', exact: true })
  await expect(chains.getByRole('heading', { name: '低库存', exact: true })).toBeVisible()
  await expect(chains.locator('.chain-node')).toHaveText([/库存样本.*共 5 行/, /筛选数据.*amount 小于 7.*作用.*设计原因.*L1.*5 → 2 行/, /低库存.*最终输出.*共 2 行/])
  await chains.getByRole('button', { name: '关闭窗口', exact: true }).click()
  await expect(page.getByRole('region', { name: '加工后数据' })).toContainText('共 2 行')
  await content.getByRole('button', { name: '结论', exact: true }).click()
  // 结论出现后不再显示执行日志。
  await expect(progress).toHaveCount(0)

  // 收起与重新显示预览不会重新请求，也不丢失结论。
  const views = page.getByRole('group', { name: '编辑视图' })
  await views.getByRole('button', { name: '编辑' }).click()
  await expect(page.getByText('库存需要复核。')).toBeHidden()
  await views.getByRole('button', { name: '并排' }).click()
  await expect(page.getByText('库存需要复核。')).toBeVisible()
  expect(await requests()).toHaveLength(1)
})
