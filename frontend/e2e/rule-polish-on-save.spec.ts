import { createHash, randomUUID } from 'node:crypto'
import { expect, test, type Page } from '@playwright/test'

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
async function ruleFixture(page: Page, baseURL: string, name: string, datasetIds = ['inventory']) {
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
  const rules = '/rule-configurations/' + unit.code
  // Match the platform's serialized rule fields, including its default weight,
  // so the saved candidate can travel through the real draft API.
  const logic = [{
    ruleId: 'logic_polish', name: '库存复核', type: 'anomaly', weight: 0, enabled: true, instruction: '当 amount 小于 7 时，标记为 复核',
  }]
  const config = { analysisUnitCode: unit.code, analysisUnitVersion: 1, agentLogicRules: logic }
  const saved = await admin('PUT', rules + '/draft', { draftRevision: 0, config })
  const storedPolish = { ...polished, draftFingerprint: createHash('sha256').update(JSON.stringify({ logic, style: [] })).digest('hex') }
  const previewUrl = '**' + base + rules + '/rule-application-preview'
  await page.route(previewUrl, route => route.fulfill({ json: { data: { sampleCount: 0, preview: null } } }))
  return { fixture, base, rules, previewUrl, admin, saved, storedPolish }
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

const stalePreview = { status: 400, json: { error: { code: 'INVALID_REQUEST', field: '/optimization',
  message: '润色结果与当前草稿或数据集范围不匹配，请重新润色后再预览。', details: { reason: 'STALE_RULE_OPTIMIZATION' } } } }

test('重新打开草稿并多次预览时持续沿用已保存的润色', async ({ page, baseURL }) => {
  const { base, fixture, rules, previewUrl, admin, saved, storedPolish } = await ruleFixture(page, baseURL!, '沿用已保存润色验收', ['inventory', 'backup'])
  const next = await admin('PUT', rules + '/draft', { draftRevision: saved.draftRevision,
    config: { ...saved.config, ruleOptimization: storedPolish } })
  expect(next.config.ruleOptimization).toEqual(storedPolish)
  const previews: string[] = []
  let polishes = 0
  await page.route('**' + base + rules + '/rule-optimization', route => {
    polishes++
    return route.abort()
  })
  await page.route(previewUrl, route => {
    const input = route.request().postDataJSON()
    expect(input.optimization).toEqual(storedPolish)
    previews.push(input.datasetId)
    return route.fallback()
  })
  await page.route('**' + base + rules + '/rule-conclusion-preview', route => {
    expect(route.request().postDataJSON().optimization).toEqual(storedPolish)
    previews.push('conclusion')
    return route.fulfill({ json: { data: { unitConclusion: null } } })
  })
  await page.goto('/records/' + fixture.tenantId + rules)
  await expect(page.getByText(polished.summary, { exact: true })).toBeVisible()
  const start = page.getByRole('button', { name: '开始预览', exact: true })
  await start.click()
  await expect(page.getByText('本次加工结果没有符合规则的结论。')).toBeVisible()
  await page.reload()
  await expect(page.getByText(polished.summary, { exact: true })).toBeVisible()
  await start.click()
  await expect(page.getByText('本次加工结果没有符合规则的结论。')).toBeVisible()
  expect(previews).toEqual(['inventory', 'backup', 'conclusion', 'inventory', 'backup', 'conclusion'])
  expect(polishes).toBe(0)
})

test('预览拒绝过期润色时保留结果，明确重新润色才发送请求', async ({ page, baseURL }) => {
  const { base, fixture, rules, previewUrl } = await ruleFixture(page, baseURL!, '过期润色验收', ['inventory', 'backup'])
  await openWithStoredPolish(page, base + rules)
  const rejected: string[] = []
  const refreshes: boolean[] = []
  let conflict = false
  await page.route(previewUrl, route => {
    const { datasetId, optimization } = route.request().postDataJSON()
    expect(optimization.draftFingerprint).toBe('stored')
    if (conflict) return route.fulfill({ status: 400, json: { error: {
      code: 'INVALID_REQUEST', field: '/optimization', message: '请先处理适用于该数据集的冲突',
    } } })
    rejected.push(datasetId)
    return route.fulfill(stalePreview)
  })
  await page.route('**' + base + rules + '/rule-optimization', route => {
    refreshes.push(route.request().postDataJSON().refresh)
    return route.fulfill({ json: { data: { fallback: { mode: 'original-drafts' } } } })
  })
  await page.goto('/records/' + fixture.tenantId + rules)
  const start = page.getByRole('button', { name: '开始预览', exact: true })
  const refresh = page.getByRole('button', { name: '重新润色', exact: true })
  const summary = page.getByText(polished.summary, { exact: true })
  await start.click()
  await expect(page.getByText(stalePreview.json.error.message, { exact: true })).toBeVisible()
  await expect(summary).toBeVisible()
  expect(rejected).toEqual(['inventory'])
  expect(refreshes).toEqual([])

  await refresh.click()
  await expect(page.getByText('本次重新润色未生成结果，已保留原有润色。', { exact: true })).toBeVisible()
  await expect(summary).toBeVisible()
  await expect(start).toHaveAttribute('aria-expanded', 'false')
  expect(rejected).toEqual(['inventory'])
  expect(refreshes).toEqual([true])

  conflict = true
  await start.click()
  await expect(page.getByText('请先处理适用于该数据集的冲突', { exact: true }).first()).toBeVisible()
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
  await page.goto('/records/' + fixture.tenantId + rules)
  await page.getByRole('button', { name: '重新润色', exact: true }).click()
  await expect(page.getByRole('button', { name: '正在润色…', exact: true })).toBeVisible()
  const instruction = page.getByRole('textbox', { name: '逻辑规则草稿 1', exact: true })
  const edited = '当 amount 小于 2 时，标记为复核'
  await instruction.fill(edited)
  const response = page.waitForResponse('**' + rules + '/rule-optimization')
  finishPolish()
  await (await response).finished()
  await expect(instruction).toHaveValue(edited)
  await expect(page.getByText('旧规则的结果', { exact: true })).toHaveCount(0)
})

test('规则润色完成后，按加工结果生成综合结论', async ({ page, baseURL }) => {
  const { fixture, base, rules, previewUrl } = await ruleFixture(page, baseURL!, '规则与加工验收', ['inventory', 'backup'])
  const order: string[] = []
  const optimization = { ...polished, summary: '', draftFingerprint: 'text-only',
    logicCards: [{ ...polished.logicCards[0], datasetIds: ['inventory'] }],
    styleCards: [{ title: '差额强调', instruction: '差额使用粗体。', datasetIds: ['backup'], sourceRuleIds: ['style_polish'] }] }
  await page.route('**' + base + rules + '/rule-optimization', async route => {
    expect(Object.keys(route.request().postDataJSON()).sort()).toEqual(['draftRevision', 'drafts'])
    order.push('polish')
    await route.fulfill({ json: { data: optimization } })
  })
  await page.route(previewUrl, async route => {
    const input = route.request().postDataJSON()
    expect(input.optimization).toEqual(optimization)
    order.push(input.datasetId)
    await route.fulfill({ json: { data: { sampleCount: 0, preview: null } } })
  })
  await page.route('**' + base + rules + '/rule-conclusion-preview', async route => {
    expect(route.request().postDataJSON().optimization).toEqual(optimization)
    order.push('conclusion')
    await route.fulfill({ json: { data: { unitConclusion: null } } })
  })
  await page.goto('/records/' + fixture.tenantId + rules)
  await page.getByRole('button', { name: '生成润色', exact: true }).click()
  const step = page.getByRole('listitem').filter({ hasText: optimization.logicCards[0].instruction }).first()
  await expect(step.getByText(optimization.logicCards[0].instruction, { exact: true })).toBeVisible()
  await expect(step.getByText('绑定 库存样本')).toBeVisible()
  expect(order).toEqual(['polish'])
  await page.getByRole('button', { name: '开始预览', exact: true }).click()
  await expect(page.getByText('本次加工结果没有符合规则的结论。')).toBeVisible()
  await expect(page.locator('.rule-flow-preview').getByRole('button', { name: '数据', exact: true })).toHaveCount(0)
  await expect(page.getByRole('region', { name: '规则预览结论' }).getByRole('table')).toHaveCount(0)
  await page.getByText('各数据集的加工规则与结论样式', { exact: true }).click()
  const scopedRules = page.locator('details').filter({ has: page.getByText('各数据集的加工规则与结论样式', { exact: true }) })
  const inventory = scopedRules.locator('section').filter({ has: page.getByRole('heading', { name: '库存样本', exact: true }) })
  const backup = scopedRules.locator('section').filter({ has: page.getByRole('heading', { name: '库存备份', exact: true }) })
  await expect(inventory).toContainText('逻辑规则')
  await expect(inventory).toContainText(optimization.logicCards[0].instruction)
  await expect(backup).toContainText('样式规则')
  await expect(backup).toContainText(optimization.styleCards[0].instruction)
  expect(order).toEqual(['polish', 'inventory', 'backup', 'conclusion'])
})

test('编辑和保存草稿后，只有点击生成才润色新修订', async ({ page, baseURL }) => {
  const { fixture, base, rules } = await ruleFixture(page, baseURL!, '规则润色手动触发验收')
  const requests: number[] = []
  await page.route('**' + base + rules + '/rule-optimization', route => {
    requests.push(route.request().postDataJSON().draftRevision)
    return route.fulfill({ json: { data: polished } })
  })

  await page.goto('/records/' + fixture.tenantId + rules)
  const instruction = page.getByRole('textbox', { name: '逻辑规则草稿 1', exact: true })
  const generate = page.getByRole('button', { name: '生成润色', exact: true })
  await expect(generate).toBeEnabled()
  expect(requests).toEqual([])

  await instruction.fill('当 amount 小于 4 时，标记为 复核')
  await expect(generate).toBeDisabled()
  await page.getByRole('button', { name: '保存草稿', exact: true }).click()
  await expect(page.getByText(/已保存草稿修订 2/)).toBeVisible()
  await expect(generate).toBeEnabled()
  expect(requests).toEqual([])

  await generate.click()
  await expect(page.getByText(polished.summary, { exact: true })).toBeVisible()
  expect(requests).toEqual([2])
})

// Drive the negotiated browser stream one frame at a time while the real
// draft API continues to load and save the editor fixture.
test('润色日志记录实际阶段，并在手动生成时重新开始', async ({ page, baseURL }) => {
  const { fixture, base, rules } = await ruleFixture(page, baseURL!, '规则润色进度验收')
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
  await page.goto('/records/' + fixture.tenantId + rules)
  await page.getByRole('button', { name: '生成润色', exact: true }).click()
  const progress = page.getByRole('region', { name: 'Pi Agent 润色工作日志' })
  const send = (type: string, data: unknown) => page.evaluate(frame => window.sendPolishFrame(frame), { type, data })
  await expect(progress.getByRole('status')).toHaveText('等待润色服务响应…')
  await expect(progress.getByRole('listitem')).toHaveCount(0)
  await progress.scrollIntoViewIfNeeded()
  const arc = progress.locator('.progress-spinner path')
  const rotation = () => arc.evaluate(node => getComputedStyle(node).transform)
  const angle = await rotation()
  await expect.poll(rotation).not.toBe(angle)
  const stamp = '2026-12-04T01:00:00.000Z'
  await send('data', { stage: 'requested', message: '已读取 3 条草稿。', timestamp: stamp })
  await send('data', { stage: 'planning', message: '等待第 1 轮响应。', modelAttempt: 1 })
  await send('data', { stage: 'planning', message: '收到第 17 个响应片段。', modelAttempt: 1 })
  const entries = progress.getByRole('listitem')
  await expect(entries).toHaveCount(2)
  await expect(entries.last()).toHaveText('收到第 17 个响应片段。')
  await expect(entries.first().locator('time')).toHaveAttribute('datetime', stamp)
  const longMessage = '已记录本次计划。' + '长记录'.repeat(150)
  await send('data', { stage: 'executing', message: longMessage })
  await expect(entries.last()).toHaveText(longMessage)
  const log = progress.getByRole('list')
  expect(await log.evaluate(node => node.scrollHeight > node.clientHeight && node.scrollWidth <= node.clientWidth)).toBe(true)
  await page.emulateMedia({ reducedMotion: 'reduce' })
  await expect(arc).toHaveCSS('animation-name', 'none')
  await send('data', { stage: 'reviewing', message: '已完成 2 项复核。' })
  await expect(entries).toHaveCount(4)
  const note = '请复核库存统计口径。'
  await send('complete', { ...polished, validationNotes: [note] })
  await expect(page.getByText(polished.summary, { exact: true })).toBeVisible()
  await page.getByText('校验意见（1）', { exact: true }).click()
  await expect(page.getByText(note, { exact: true })).toBeVisible()
  await expect(page.getByText('已润色', { exact: true })).toBeVisible()
  await expect(page.getByText('待确认的冲突', { exact: true })).toHaveCount(0)
  await page.getByText('查看本次润色进度', { exact: true }).click()
  await expect(entries).toHaveCount(4)
  await expect(arc).toHaveCount(0)
  await page.getByRole('textbox', { name: '逻辑规则草稿 1', exact: true }).fill('当 amount 小于 5 时，标记为复核')
  await page.getByRole('button', { name: '保存草稿', exact: true }).click()
  await page.getByRole('button', { name: '生成润色', exact: true }).click()
  await expect(progress.getByRole('status')).toHaveText('等待润色服务响应…')
  await expect(progress.getByRole('listitem')).toHaveCount(0)
  await send('data', { stage: 'planning' })
  await expect(progress.getByRole('listitem')).toHaveCount(1)
  await send('complete', { fallback: { mode: 'original-drafts' } })
  await expect(page.getByText('润色未生成，效果预览与发布按原草稿执行，可稍后重新润色。', { exact: true })).toBeVisible()
  await expect(progress).toBeHidden()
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
      if (!url.pathname.startsWith(prefix) || !['/rule-application-preview', '/rule-conclusion-preview'].includes(operation)) {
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
  await page.goto('/records/' + fixture.tenantId + rules)
  await expect(page.getByText(polished.summary, { exact: true })).toBeVisible()
  const start = page.getByRole('button', { name: '开始预览', exact: true })
  await expect(start).toHaveAttribute('aria-expanded', 'false')
  expect(await page.evaluate(() => window.rulePreviewRequests)).toEqual([])

  await start.click()
  const progress = page.getByRole('region', { name: 'Pi Agent 效果预览工作日志' })
  const requests = () => page.evaluate(() => [...window.rulePreviewRequests])
  await expect.poll(requests).toEqual(['/rule-application-preview'])
  await expect(progress.getByRole('status')).toHaveText('等待效果预览服务响应…')
  const send = (type: string, data: unknown) => page.evaluate(frame => window.sendRulePreviewFrame(frame), { type, data })
  await send('data', { stage: 'planning', message: '加工请求已发起。', modelAttempt: 1 })
  await send('data', { stage: 'planning', message: '已收到加工脚本响应片段。', modelAttempt: 1 })
  await expect(progress.getByRole('listitem').first()).toHaveText('已收到加工脚本响应片段。')
  await expect(progress.getByRole('listitem')).toHaveCount(1)
  await send('complete', { sampleCount: 1, preview: { title: '库存样本', html: '<span>已生成数据集结论。</span>', notes: [], sampleRows: [] } })
  await expect.poll(requests).toEqual(['/rule-application-preview', '/rule-conclusion-preview'])
  await send('data', { stage: 'planning', message: '正在生成综合结论。', modelAttempt: 1 })
  await expect(progress.getByRole('listitem')).toHaveText(['已收到加工脚本响应片段。', '正在生成综合结论。'])
  await send('complete', { unitConclusion: { title: '库存结论', sections: [{ heading: '发现', layout: 'paragraphs', items: ['库存需要复核。'] }] } })
  await expect(page.getByText('库存需要复核。')).toBeVisible()
  await page.getByText('查看本次预览进度', { exact: true }).click()
  await expect(progress.getByRole('listitem').last()).toHaveText('正在生成综合结论。')

  await page.getByRole('button', { name: '收起预览', exact: true }).click()
  await expect(page.getByText('库存需要复核。')).toHaveCount(0)
  expect(await requests()).toHaveLength(2)
  await start.click()
  await expect.poll(requests).toHaveLength(3)
  await page.getByRole('button', { name: '收起预览', exact: true }).click()
  await expect.poll(() => page.evaluate(() => window.abortedRulePreviews)).toBe(1)
  await expect(progress).toHaveCount(0)
})
