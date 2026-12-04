import { randomUUID } from 'node:crypto'
import { expect, test, type Page } from '@playwright/test'

// 规则润色只在已保存的草稿修订上触发：编辑输入时不请求，点保存后按新修订润色一次。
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
  await admin('PUT', rules + '/draft', { draftRevision: 0, config: {
    analysisUnitCode: unit.code, analysisUnitVersion: 1, agentLogicRules: [{
      ruleId: 'logic_polish', type: 'anomaly', name: '库存复核', enabled: true, instruction: '当 amount 小于 7 时，标记为 复核',
    }],
  } })
  const previewUrl = '**' + base + rules + '/rule-application-preview'
  await page.route(previewUrl, route => route.fulfill({ json: { data: { sampleCount: 0, preview: null } } }))
  return { fixture, base, rules, previewUrl }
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
  message: '润色结果与当前草稿或数据集范围不匹配', details: { reason: 'STALE_RULE_OPTIMIZATION' } } } }

test('已保存的润色过期后，多个数据集自动共享一次结论刷新', async ({ page, baseURL }) => {
  const { base, fixture, rules, previewUrl } = await ruleFixture(page, baseURL!, '预览自动刷新验收', ['inventory', 'backup'])
  await openWithStoredPolish(page, base + rules)
  const rejected: string[] = []
  const refreshed: string[] = []
  let polishes = 0
  let saves = 0
  const bothDatasets = ['backup', 'inventory']
  page.on('request', request => { if (request.method() === 'PUT' && request.url().endsWith(rules + '/draft')) saves++ })
  let finishPolish!: () => void
  const gate = new Promise<void>(resolve => { finishPolish = resolve })
  await page.route('**' + base + rules + '/rule-optimization', async route => {
    polishes++
    await gate
    await route.fulfill({ json: { data: { ...polished, draftFingerprint: 'refreshed' } } })
  })
  await page.route(previewUrl, async route => {
    const { datasetId, optimization } = route.request().postDataJSON()
    if (optimization?.draftFingerprint === 'stored') {
      rejected.push(datasetId)
      return route.fulfill(stalePreview)
    }
    expect(optimization?.draftFingerprint).toBe('refreshed')
    refreshed.push(datasetId)
    await route.fulfill({ json: { data: { sampleCount: 1, sample: { columns: [], rows: [] },
      preview: { title: datasetId, html: '<p>已更新 ' + datasetId + '</p>', sampleRows: [], notes: [] } } } })
  })
  await page.route('**' + base + rules + '/rule-conclusion-preview', route => {
    expect(route.request().postDataJSON().optimization?.draftFingerprint).toBe('refreshed')
    return route.fulfill({ json: { data: { unitConclusion: null } } })
  })
  await page.goto('/records/' + fixture.tenantId + rules)
  await page.getByRole('button', { name: '开始预览', exact: true }).click()
  await expect.poll(() => polishes).toBe(1)
  finishPolish()
  const conclusions = page.getByRole('region', { name: '规则预览结论' })
  for (const id of bothDatasets) await expect(conclusions.getByText('已更新 ' + id, { exact: true })).toBeVisible()
  expect(rejected).toContain('inventory')
  expect(refreshed.sort()).toEqual(bothDatasets)
  expect(polishes).toBe(1)
  expect(saves).toBe(0)
})

test('刷新期间的未保存编辑优先，旧的润色结果不会覆盖预览', async ({ page, baseURL }) => {
  const { base, fixture, rules, previewUrl } = await ruleFixture(page, baseURL!, '刷新时编辑草稿验收')
  await openWithStoredPolish(page, base + rules)
  let finishPolish!: () => void
  const gate = new Promise<void>(resolve => { finishPolish = resolve })
  let polishes = 0
  const submittedDrafts: string[] = []
  await page.route('**' + base + rules + '/rule-optimization', async route => {
    polishes++
    await gate
    await route.fulfill({ json: { data: { ...polished, summary: '旧规则的结果' } } })
  })
  await page.route(previewUrl, route => {
    const { optimization, sampleOnly, drafts } = route.request().postDataJSON()
    expect(optimization).toBeDefined()
    expect(sampleOnly).toBeUndefined()
    submittedDrafts.push(drafts.logic[0].instruction)
    return route.fulfill(stalePreview)
  })
  await page.goto('/records/' + fixture.tenantId + rules)
  await page.getByRole('button', { name: '开始预览', exact: true }).click()
  await expect.poll(() => polishes).toBe(1)
  const instruction = page.getByRole('textbox', { name: '逻辑规则草稿 1', exact: true })
  const edited = '当 amount 小于 2 时，标记为复核'
  await instruction.fill(edited)
  await expect(page.getByRole('region', { name: '规则预览数据' })).toHaveCount(0)
  const response = page.waitForResponse('**' + rules + '/rule-optimization')
  finishPolish()
  await (await response).finished()
  await expect(instruction).toHaveValue(edited)
  await expect(page.getByText('旧规则的结果', { exact: true })).toHaveCount(0)
  expect(submittedDrafts).not.toContain(edited)
  expect(polishes).toBe(1)
})

test('替换结果仍过期时保留草稿，普通冲突会保留具体提示', async ({ page, baseURL }) => {
  const { base, fixture, rules, previewUrl } = await ruleFixture(page, baseURL!, '预览刷新边界验收')
  await openWithStoredPolish(page, base + rules)
  let conflict = false
  let polishes = 0
  let rejected = 0
  await page.route('**' + base + rules + '/rule-optimization', route => {
    polishes++
    return route.fulfill({ json: { data: { ...polished, draftFingerprint: 'replacement' } } })
  })
  await page.route(previewUrl, route => {
    if (conflict) return route.fulfill({ status: 400, json: { error: {
      code: 'INVALID_REQUEST', field: '/optimization', message: '请先处理适用于该数据集的冲突',
    } } })
    if (route.request().postDataJSON().optimization) {
      rejected++
      return route.fulfill(stalePreview)
    }
    return route.fallback()
  })
  await page.goto('/records/' + fixture.tenantId + rules)
  await page.getByRole('button', { name: '开始预览', exact: true }).click()
  await expect(page.getByText('当前草稿已保留，请在润色完成后查看综合结论。', { exact: true })).toBeVisible()
  await expect(page.getByRole('region', { name: '规则预览数据' })).toHaveCount(0)
  expect(rejected).toBe(2)
  expect(polishes).toBe(1)
  conflict = true
  await page.reload()
  await page.getByRole('button', { name: '开始预览', exact: true }).click()
  await expect(page.getByText('请先处理适用于该数据集的冲突', { exact: true })).toBeVisible()
  expect(polishes).toBe(1)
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

test('规则润色只在保存草稿时触发', async ({ page, baseURL }) => {
  const { fixture, base, rules } = await ruleFixture(page, baseURL!, '规则润色保存触发验收')
  const polishPath = base + rules + '/rule-optimization'
  const requests: { revision: number }[] = []
  let releaseFirst!: () => void
  const firstGate = new Promise<void>(resolve => { releaseFirst = resolve })
  // 首次加载保存的草稿时润色一次；之后每次保存的润色都等待放行，便于断言顺序。
  await page.route('**' + polishPath, async route => {
    const body = route.request().postDataJSON() as { draftRevision: number }
    requests.push({ revision: body.draftRevision })
    if (requests.length > 1) await firstGate
    await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({
      data: { ...polished, draftFingerprint: '' },
    }) })
  })

  await page.goto('/records/' + fixture.tenantId + rules)
  const instruction = page.getByRole('textbox', { name: '逻辑规则草稿 1', exact: true })
  await expect(instruction).toHaveValue('当 amount 小于 7 时，标记为 复核')
  await expect.poll(() => requests.length).toBe(1)
  await expect(page.getByRole('heading', { name: '规则润色', exact: true })).toBeVisible()

  await test.step('编辑规则不会请求润色，并提示保存后重新润色', async () => {
    await instruction.fill('当 amount 小于 5 时，标记为 复核')
    await instruction.fill('当 amount 小于 4 时，标记为 复核')
    await page.waitForTimeout(1200)
    expect(requests.map(item => item.revision)).toEqual([1])
    await expect(page.getByText('草稿已修改，保存草稿后将重新润色规则。').first()).toBeVisible()
  })

  await test.step('点保存草稿后按新修订润色一次', async () => {
    await page.getByRole('button', { name: '保存草稿', exact: true }).click()
    await expect.poll(() => requests.length).toBe(2)
    expect(requests[1].revision).toBe(2)
    releaseFirst()
    await expect(page.getByText(/已保存草稿修订 2/)).toBeVisible()
    await expect(page.getByText('库存低时标记为复核。', { exact: true })).toBeVisible()
    await expect(page.getByText('草稿已修改，保存草稿后将重新润色规则。')).toHaveCount(0)
    await page.waitForTimeout(1200)
    expect(requests).toHaveLength(2)
  })

  await test.step('语言助手的规则修改同样只在保存后润色', async () => {
    const second = page.getByRole('textbox', { name: '逻辑规则草稿 1', exact: true })
    await second.fill('当 amount 小于 3 时，标记为 复核')
    await page.waitForTimeout(1200)
    expect(requests).toHaveLength(2)
    await page.getByRole('button', { name: '保存草稿', exact: true }).click()
    await expect.poll(() => requests.length).toBe(3)
    expect(requests[2].revision).toBe(3)
    releaseFirst()
    await expect(page.getByText(/已保存草稿修订 3/)).toBeVisible()
  })
})

// Drive the negotiated browser stream one frame at a time. Real API calls still
// load and save the fixture, which exercises both the initial and save-time runs.
test('润色进度跟随实际阶段，可翻页回看，并在保存新修订时重新开始', async ({ page, baseURL }) => {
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
  const progress = page.getByRole('region', { name: 'Pi Agent 润色进度' })
  const send = (type: string, data: unknown) => page.evaluate(frame => window.sendPolishFrame(frame), { type, data })
  await expect(progress.getByRole('status')).toHaveText('等待润色服务响应…')
  await expect(progress.getByRole('navigation')).toHaveCount(0)
  await progress.scrollIntoViewIfNeeded()
  const arc = progress.locator('.progress-spinner path')
  const rotation = () => arc.evaluate(node => getComputedStyle(node).transform)
  const angle = await rotation()
  await expect.poll(rotation).not.toBe(angle)
  const stamp = '2026-12-04T01:00:00.000Z'
  await send('data', { stage: 'requested', message: '已读取 3 条草稿。', timestamp: stamp })
  await send('data', { stage: 'planning', message: '等待第 1 轮响应。', modelAttempt: 1 })
  await send('data', { stage: 'planning', message: '收到第 17 个响应片段。', modelAttempt: 1 })
  await expect(progress).toContainText('2 / 2')
  await expect(progress.getByRole('status')).toHaveText('收到第 17 个响应片段。')
  const longMessage = '已记录本次计划。' + '长记录'.repeat(150)
  await send('data', { stage: 'executing', message: longMessage, timestamp: stamp })
  await expect(progress).toContainText('3 / 3')
  await expect(progress.locator('time')).toHaveAttribute('datetime', stamp)
  const clipped = await progress.getByTitle(longMessage).evaluate(node => ({
    widthFits: node.scrollWidth <= node.clientWidth,
    clipped: node.scrollHeight > node.clientHeight,
    lines: node.clientHeight / parseFloat(getComputedStyle(node).lineHeight),
  }))
  expect(clipped.widthFits && clipped.clipped).toBe(true)
  expect(clipped.lines).toBeCloseTo(2, 1)
  await progress.getByRole('button', { name: '上一页' }).click()
  await send('data', { stage: 'executing', message: '已收到新的执行记录。' })
  await expect(progress).toContainText('2 / 4')
  await expect(progress.getByRole('status')).toHaveText('收到第 17 个响应片段。')
  const historyAngle = await rotation()
  await expect.poll(rotation).not.toBe(historyAngle)
  await page.emulateMedia({ reducedMotion: 'reduce' })
  await expect(arc).toHaveCSS('animation-name', 'none')
  await page.emulateMedia({ reducedMotion: 'no-preference' })
  await progress.getByRole('button', { name: '下一页' }).click()
  await expect(progress.getByRole('status')).toContainText(longMessage)
  await progress.getByRole('button', { name: '回到最新进度' }).click()
  await expect(progress.getByRole('status')).toHaveText('已收到新的执行记录。')
  await send('data', { stage: 'reviewing', message: '已完成 2 项复核。' })
  await expect(progress).toContainText('5 / 5')
  const note = '请复核库存统计口径。'
  await send('complete', { ...polished, validationNotes: [note] })
  await expect(page.getByText(polished.summary, { exact: true })).toBeVisible()
  await page.getByText('校验建议（1）', { exact: true }).click()
  await expect(page.getByText(note, { exact: true })).toBeVisible()
  await expect(page.getByText('已润色', { exact: true })).toBeVisible()
  await expect(page.getByText('待确认的冲突', { exact: true })).toHaveCount(0)
  await page.getByText('查看本次润色进度', { exact: true }).click()
  await expect(progress).toContainText('5 / 5')
  await expect(arc).toHaveCount(0)
  await page.getByRole('textbox', { name: '逻辑规则草稿 1', exact: true }).fill('当 amount 小于 5 时，标记为复核')
  await page.getByRole('button', { name: '保存草稿', exact: true }).click()
  await expect(progress.getByRole('status')).toHaveText('等待润色服务响应…')
  await expect(progress.getByRole('navigation')).toHaveCount(0)
  const saveArc = page.getByRole('button', { name: '正在保存并润色…' }).locator('.progress-spinner path')
  const saveRotation = () => saveArc.evaluate(node => getComputedStyle(node).transform)
  const saveAngle = await saveRotation()
  await expect.poll(saveRotation).not.toBe(saveAngle)
  await send('data', { stage: 'planning' })
  await expect(progress).toContainText('1 / 1')
  await send('complete', { fallback: { mode: 'original-drafts' } })
  await expect(page.getByText('当前草稿已保留，请在润色完成后查看综合结论。', { exact: true })).toBeVisible()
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
  const progress = page.getByRole('region', { name: 'Pi Agent 效果预览进度' })
  const requests = () => page.evaluate(() => [...window.rulePreviewRequests])
  await expect.poll(requests).toEqual(['/rule-application-preview'])
  await expect(progress.getByRole('status')).toHaveText('等待效果预览服务响应…')
  const send = (type: string, data: unknown) => page.evaluate(frame => window.sendRulePreviewFrame(frame), { type, data })
  await send('data', { stage: 'planning', message: '加工请求已发起。', modelAttempt: 1 })
  await send('data', { stage: 'planning', message: '已收到加工脚本响应片段。', modelAttempt: 1 })
  await expect(progress.getByRole('status')).toHaveText('已收到加工脚本响应片段。')
  await expect(progress).toContainText('1 / 1')
  await send('complete', { sampleCount: 1, preview: { title: '库存样本', html: '<span>已生成数据集结论。</span>', notes: [], sampleRows: [] } })
  await expect.poll(requests).toEqual(['/rule-application-preview', '/rule-conclusion-preview'])
  await send('data', { stage: 'planning', message: '正在生成综合结论。', modelAttempt: 1 })
  await expect(progress).toContainText('2 / 2')
  await progress.getByRole('button', { name: '上一页' }).click()
  await expect(progress.getByRole('status')).toHaveText('已收到加工脚本响应片段。')
  await send('complete', { unitConclusion: { title: '库存结论', sections: [{ heading: '发现', layout: 'paragraphs', items: ['库存需要复核。'] }] } })
  await expect(page.getByText('库存需要复核。')).toBeVisible()
  await page.getByText('查看本次预览进度', { exact: true }).click()
  await expect(progress.getByRole('status')).toHaveText('正在生成综合结论。')

  await page.getByRole('button', { name: '收起预览', exact: true }).click()
  await expect(page.getByText('库存需要复核。')).toHaveCount(0)
  expect(await requests()).toHaveLength(2)
  await start.click()
  await expect.poll(requests).toHaveLength(3)
  await page.getByRole('button', { name: '收起预览', exact: true }).click()
  await expect.poll(() => page.evaluate(() => window.abortedRulePreviews)).toBe(1)
  await expect(progress).toHaveCount(0)
})
