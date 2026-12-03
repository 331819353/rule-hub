import { randomUUID } from 'node:crypto'
import { expect, test, type Page } from '@playwright/test'

async function ruleFixture(page: Page, baseURL: string, name: string) {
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
    datasets: [{ datasetId: 'inventory', tableId: fixture.tableId, sourceId, name: '库存样本',
      filter: { fieldId: fixture.fields.id, operator: 'gte', value: 12000 } }] } }, 201)
  const publishBody = (draftRevision: number) => ({ draftRevision, expectedCurrentVersion: null, changeNote: '准备验收基线' })
  await admin('POST', '/scenes/' + unit.code + '/publish', publishBody(unit.draftRevision))
  const rules = '/rule-configurations/' + unit.code
  return { fixture, base, admin, unit, rules, publishBody }
}

// Use a real compiler diagnostic and exercise the ordinary preflight and publish
// requests. A release with a skipped instruction must identify it in both places.
test('发布前后展示数据集和规则执行提示', async ({ page, baseURL }) => {
  const { fixture, admin, unit, rules } = await ruleFixture(page, baseURL!, '规则执行提示验收')
  const current = await admin('GET', rules)
  await admin('PUT', rules + '/draft', { draftRevision: current.draftRevision, config: {
    analysisUnitCode: unit.code, analysisUnitVersion: 1, agentLogicRules: [{
      ruleId: 'unparsed', name: '待识别指令', enabled: true, type: 'anomaly', instruction: '请概括各行的业务含义',
    }],
  } })
  await page.goto('/records/' + fixture.tenantId + rules)
  await page.getByRole('button', { name: '发布版本', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '发布规则配置', exact: true })
  const warning = /(?:库存样本|inventory).*待识别指令.*执行计划/
  await expect(dialog.getByText(warning)).toBeVisible()
  await dialog.getByRole('button', { name: '确认发布', exact: true }).click()
  await expect(dialog).toBeHidden()
  await expect(page.getByText('已发布 v1。', { exact: true })).toBeVisible()
  await expect(page.getByRole('listitem').filter({ hasText: warning })).toHaveCount(1)
})

test('无手填样例可发布规则，旧版样例继续校验并支持复算重试', async ({ page, baseURL }) => {
  const { fixture, base, admin, unit, rules, publishBody } = await ruleFixture(page, baseURL!, '规则计划发布验收')
  const saveRule = (draftRevision: number, historicalExamples = false) => admin('PUT', rules + '/draft', { draftRevision, config: {
    analysisUnitCode: unit.code, analysisUnitVersion: 1, agentLogicRules: [{
      ruleId: 'stock_review', type: 'anomaly', name: '库存复核', enabled: true,
      instruction: '当 amount 小于 7 时，标记为 复核',
      ...(historicalExamples ? { testCases: [{ input: '5', expected: 'no_match' }] } : {}),
    }],
  } })
  const baseline = await saveRule((await admin('GET', rules)).draftRevision)
  await admin('POST', rules + '/publish', publishBody(baseline.draftRevision))
  expect((await admin('GET', rules + '/versions/1')).config.agentLogicRules[0].testCases).toBeUndefined()
  await saveRule((await admin('GET', rules)).draftRevision, true)

  const attempts: { key: string; body: { draftRevision: number; expectedCurrentVersion: number; changeNote: string } }[] = []
  let validations = 0
  let saves = 0
  page.on('request', req => {
    const path = new URL(req.url()).pathname
    if (req.method() === 'PUT' && path === base + rules + '/draft') saves++
    if (req.method() !== 'POST') return
    if (path === base + rules + '/validate') validations++
    if (path === base + rules + '/publish') attempts.push({ key: req.headers()['idempotency-key'], body: req.postDataJSON() })
  })
  await page.goto('/records/' + fixture.tenantId + rules)
  const publish = page.getByRole('button', { name: '发布版本', exact: true })
  const dialog = page.getByRole('dialog', { name: '发布规则配置', exact: true })
  const note = dialog.getByRole('textbox', { name: '变更说明', exact: true })
  const confirm = dialog.getByRole('button', { name: '确认发布', exact: true })
  await expect(publish).toBeEnabled()
  await expect(page.getByRole('button', { name: '校验当前草稿', exact: true })).toHaveCount(0)
  await expect(page.getByRole('heading', { name: '发布执行计划', exact: true })).toHaveCount(0)
  await expect(page.getByText('变更说明（选填）', { exact: true })).toBeHidden()
  await expect(page.getByRole('textbox', { name: '变更说明', exact: true })).toHaveCount(0)
  await test.step('打开与取消弹窗均不校验、保存或发布，返回编辑和 Escape 会放弃说明', async () => {
    for (const closeWithEscape of [false, true]) {
      await publish.click()
      await expect(note).toHaveValue('')
      await expect(note).toHaveJSProperty('required', false)
      await note.fill('将被取消的说明')
      if (closeWithEscape) await page.keyboard.press('Escape')
      else await dialog.getByRole('button', { name: '返回编辑', exact: true }).click()
      await expect(dialog).toBeHidden()
    }
    const resource = await admin('GET', rules)
    expect(resource.currentVersion).toBe(1)
    expect({ publishes: attempts.length, validations, saves }).toEqual({ publishes: 0, validations: 0, saves: 0 })
  })

  // Hold the real validation failure until the pending and double-submit behavior has been checked.
  let resumeValidation!: () => void
  const validationGate = new Promise<void>(resolve => { resumeValidation = resolve })
  await page.route('**' + base + rules + '/publish', async route => {
    await validationGate
    await route.continue()
  }, { times: 1 })
  await publish.click()
  await expect(note).toHaveValue('')
  expect({ publishes: attempts.length, validations, saves }).toEqual({ publishes: 0, validations: 0, saves: 0 })
  const invalid = page.waitForResponse(r => new URL(r.url()).pathname === base + rules + '/publish')
  await confirm.click({ clickCount: 2 })
  try {
    await expect(dialog).toBeVisible()
    await expect(dialog.getByRole('status')).toHaveText('正在校验并发布规则…')
    await page.keyboard.press('Escape')
    await expect(dialog).toBeVisible()
    await expect.poll(() => attempts.length).toBe(1)
    expect(attempts[0].body.changeNote).toBe('')
    expect(validations).toBe(0)
  } finally {
    resumeValidation()
  }
  const failed = await invalid
  expect(failed.status()).toBe(422)
  const error = (await failed.json()).error
  expect(error.field).toBe('/config/agentLogicRules/0/testCases')
  expect(error.message).toMatch(/库存复核.*未通过.*no_match.*match/)
  await expect(dialog.getByText(error.message, { exact: true })).toBeVisible()
  await expect(dialog.getByText(error.field, { exact: true })).toBeVisible()
  await expect(dialog.getByRole('button', { name: '重试发布', exact: true })).toHaveCount(0)
  expect((await admin('GET', rules)).currentVersion).toBe(1)
  await dialog.getByRole('button', { name: '返回编辑', exact: true }).click()

  await expect(page.getByText(/条件、动作与验收样例/)).toHaveCount(0)
  const revised = '当 amount 小于 5 时，标记为 复核'
  await page.getByRole('textbox', { name: '逻辑规则草稿 1', exact: true }).fill(revised)
  await page.getByRole('button', { name: '保存草稿', exact: true }).click()
  await expect(page.getByText(/已保存草稿修订/)).toBeVisible()

  // Inject one Oracle error. The invalid draft and the successful retry both reach the real publisher.
  const requestId = 'req-synthetic-mismatch'
  const mismatch = '脚本结果与 Oracle 复算不一致，无法展示本次计算结果'
  let resumePublication!: () => void
  const publishGate = new Promise<void>(resolve => { resumePublication = resolve })
  await page.route('**' + base + rules + '/publish', async route => {
    await publishGate
    await route.fulfill({ status: 422, json: { requestId, error: { code: 'CALCULATION_MISMATCH', message: mismatch } } })
  }, { times: 1 })
  await publish.click()
  await note.fill('库存边界样例已复核')
  expect(attempts).toHaveLength(1)
  await confirm.click({ clickCount: 2 })
  try {
    await expect(dialog).toBeVisible()
    await expect(dialog.getByRole('status')).toHaveText('正在校验并发布规则…')
    await expect.poll(() => attempts.length).toBe(2)
    expect(validations).toBe(0)
  } finally {
    resumePublication()
  }
  await dialog.getByText('查看异常详情', { exact: true }).click()
  await expect(dialog.getByText(mismatch, { exact: true })).toBeVisible()
  await expect(dialog.getByText('请求 ID ' + requestId, { exact: true })).toBeVisible()
  expect((await admin('GET', rules)).currentVersion).toBe(1)
  await dialog.getByRole('button', { name: '重试发布', exact: true }).click({ clickCount: 2 })
  await expect(dialog).not.toBeVisible()
  await expect(page.getByText('已发布 v2。', { exact: true })).toBeVisible()
  expect(attempts).toHaveLength(3)
  expect(attempts[1].body.changeNote).toBe('库存边界样例已复核')
  expect(attempts[1].key).toBeTruthy()
  expect(attempts[2]).toEqual(attempts[1])
  expect(attempts[1].key).not.toBe(attempts[0].key)
  expect(validations).toBe(0)
  const version = await admin('GET', rules + '/versions/2')
  expect(version.version).toBe(2)
  expect(version.changeNote).toBe('库存边界样例已复核')
  expect(version.config.agentLogicRules[0]).toMatchObject({
    instruction: revised, testCases: [{ input: '5', expected: 'no_match' }],
  })
})

test('旧权重按执行顺序显示，移动、复制和添加后的顺序用于预览和发布', async ({ page, baseURL }) => {
  const { fixture, admin, unit, rules, publishBody } = await ruleFixture(page, baseURL!, '列表优先级验证')
  const instruction = (label: string) => '当 id 大于 0 时，标记为 ' + label
  const legacyRule = (id: string, name: string, weight: number) => ({
    ruleId: id, type: 'anomaly', name, enabled: true, weight, instruction: instruction(name),
  })
  const examples = [{ input: '-1', expected: 'no_match' }]
  const logic = [
    { ...legacyRule('low', '常规', 5), testCases: examples },
    legacyRule('high', '首选', 80),
    legacyRule('tied', '同级', 80),
  ]
  const style = [5, 80].map(weight => ({ ruleId: 'style_' + weight, type: 'color', name: '样式' + weight,
    instruction: '样式' + weight, enabled: false, weight }))
  const draft = await admin('PUT', rules + '/draft', { draftRevision: (await admin('GET', rules)).draftRevision,
    config: { analysisUnitCode: unit.code, analysisUnitVersion: 1, agentLogicRules: logic, agentStyleRules: style } })
  await admin('POST', rules + '/publish', publishBody(draft.draftRevision))

  async function publishedLabels(version: number) {
    const result = await admin('POST', '/topics/effect-preview', { config: { name: '优先级核对', sections: [
      { sectionCode: 'stock', title: '库存', sceneCode: unit.code, sceneVersion: version, ruleConfiguration: true },
    ] } })
    expect(result.otherData[0].rows).toHaveLength(4)
    const verdict = result.otherData[0].rows[0].data.decision as string
    return verdict.split('、').map(entry => entry.split(' · ').pop())
  }
  await page.goto('/records/' + fixture.tenantId + rules)
  const panel = page.getByRole('region', { name: '逻辑规则草稿', exact: true })
  const boxes = panel.getByRole('textbox')
  const listValues = () => boxes.evaluateAll(nodes => nodes.map(node => (node as HTMLTextAreaElement).value))
  const expectOrder = async (labels: string[]) => { await expect.poll(listValues).toEqual(labels.map(instruction)) }
  await expectOrder(['首选', '同级', '常规'])
  expect(await publishedLabels(1)).toEqual(['首选', '同级', '常规'])
  await expect(page.getByRole('spinbutton', { name: '权重' })).toHaveCount(0)
  await expect(page.getByRole('button', { name: '保存草稿', exact: true })).toBeDisabled()
  const opened = await admin('GET', rules)
  expect(opened.draftRevision).toBe(draft.draftRevision)
  expect(opened.config.agentLogicRules.map((r: { ruleId: string }) => r.ruleId)).toEqual(['low', 'high', 'tied'])

  await panel.getByRole('button', { name: '上移逻辑规则草稿 3', exact: true }).click()
  await panel.getByRole('button', { name: '上移逻辑规则草稿 2', exact: true }).click()
  await panel.getByRole('button', { name: '下移逻辑规则草稿 2', exact: true }).click()
  await expectOrder(['常规', '同级', '首选'])
  await panel.getByRole('button', { name: '添加逻辑规则草稿' }).click()
  await boxes.nth(3).fill(instruction('新增'))
  await expectOrder(['常规', '同级', '首选', '新增'])
  await panel.getByRole('button', { name: '复制', exact: true }).first().click()
  await expectOrder(['常规', '常规', '同级', '首选', '新增'])
  await boxes.nth(1).fill(instruction('副标'))
  const finalLabels = ['常规', '副标', '同级', '首选', '新增']
  await expectOrder(finalLabels)
  const preview = page.locator('.rule-flow-preview')
  await preview.getByRole('button', { name: '数据', exact: true }).click()
  const verdict = preview.getByRole('table').getByRole('cell', { name: /常规 · 常规/ }).first()
  await expect(verdict).toHaveText(/ · 常规、.* · 副标、.* · 同级、.* · 首选、.* · 新增$/)
  await page.getByRole('button', { name: '保存草稿', exact: true }).click()
  await expect(page.getByText(/已保存草稿修订/)).toBeVisible()
  await page.reload()
  await expectOrder(finalLabels)
  await page.getByRole('button', { name: '发布版本', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '发布规则配置', exact: true })
  await expect(dialog.getByRole('textbox', { name: '变更说明', exact: true })).toHaveValue('')
  await dialog.getByRole('button', { name: '确认发布', exact: true }).click()
  await expect(page.getByText('已发布 v2。', { exact: true })).toBeVisible()
  const version = await admin('GET', rules + '/versions/2')
  expect(version.changeNote).toBe('')
  const release = version.config
  expect(release.agentLogicRules.map((r: { instruction: string }) => r.instruction)).toEqual(finalLabels.map(instruction))
  expect(release.agentLogicRules.map((r: { weight: number }) => r.weight)).toEqual([50, 50, 50, 50, 50])
  expect(release.agentLogicRules[0]).toMatchObject({ ruleId: 'low', testCases: examples })
  expect(release.agentLogicRules[1].testCases).toEqual(examples)
  expect(release.agentLogicRules[1].ruleId).not.toBe('low')
  expect(release.agentStyleRules).toEqual(opened.config.agentStyleRules)
  expect(await publishedLabels(2)).toEqual(finalLabels)
  expect(await publishedLabels(1)).toEqual(['首选', '同级', '常规'])
})

test('确认前草稿被更新时不会发布旧版本，加载最新草稿后可重新确认', async ({ page, baseURL }) => {
  const { fixture, base, admin, unit, rules } = await ruleFixture(page, baseURL!, '规则发布修订冲突')
  const save = (draftRevision: number, threshold: number) => admin('PUT', rules + '/draft', { draftRevision, config: {
    analysisUnitCode: unit.code, analysisUnitVersion: 1, agentLogicRules: [{
      ruleId: 'stock_gap', type: 'anomaly', name: '库存风险', enabled: true,
      instruction: '当 amount 小于 ' + threshold + ' 时，标记为 关注',
    }],
  } })
  const draft = await save((await admin('GET', rules)).draftRevision, 5)
  await page.goto('/records/' + fixture.tenantId + rules)
  const publish = page.getByRole('button', { name: '发布版本', exact: true })
  const dialog = page.getByRole('dialog', { name: '发布规则配置', exact: true })
  const confirm = dialog.getByRole('button', { name: '确认发布', exact: true })
  await publish.click()
  await dialog.getByRole('textbox', { name: '变更说明', exact: true }).fill('首次核对')
  await save(draft.draftRevision, 9)
  const stale = page.waitForResponse(r => new URL(r.url()).pathname === base + rules + '/publish')
  await confirm.click()
  const failed = await stale
  expect(failed.status()).toBe(409)
  expect((await failed.json()).error.code).toBe('DRAFT_CONFLICT')
  expect((await admin('GET', rules)).currentVersion).toBeNull()
  await dialog.getByRole('button', { name: '返回编辑', exact: true }).click()
  await page.getByRole('button', { name: '加载最新草稿', exact: true }).click()
  await page.getByRole('dialog', { name: '加载最新草稿', exact: true }).getByRole('button', { name: '加载草稿', exact: true }).click()
  await expect(page.getByRole('textbox', { name: '逻辑规则草稿 1', exact: true })).toHaveValue('当 amount 小于 9 时，标记为 关注')
  await publish.click()
  await dialog.getByRole('textbox', { name: '变更说明', exact: true }).fill('已核对最新阈值')
  await confirm.click()
  await expect(page.getByText('已发布 v1。', { exact: true })).toBeVisible()
  const version = await admin('GET', rules + '/versions/1')
  expect(version.changeNote).toBe('已核对最新阈值')
  expect(version.config.agentLogicRules[0].instruction).toBe('当 amount 小于 9 时，标记为 关注')
})
