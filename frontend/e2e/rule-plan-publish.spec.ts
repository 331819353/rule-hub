import { randomUUID } from 'node:crypto'
import { expect, test, type Page } from '@playwright/test'
import { addRuleDraft, editRuleDraft, openRuleDraft, ruleDraftTexts } from './ruleDrafts'

// 每个用例都等待真实编排完成，会调用配置的模型。
test.setTimeout(700_000)

/** 发布以最近一次效果预览为准：有规则的单元先编排一次，等待生成完成。 */
async function runPreview(page: Page) {
  await page.getByRole('button', { name: /^(开始|重新)编排$/ }).click()
  await expect(page.getByRole('button', { name: '重新编排', exact: true })).toBeEnabled({ timeout: 300_000 })
}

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
  // 规则直接保存在分析单元中：保存规则草稿时沿用单元已有配置，只替换规则字段。
  const rules = '/scenes/' + unit.code
  const page_ = rules + '?tab=rules'
  return { fixture, base, admin, unit, rules, rulesPage: page_, unitConfig: unit.config as object, publishBody: (draftRevision: number) => ({ ...publishBody(draftRevision), expectedCurrentVersion: 1 }) }
}

test('按效果预览发布含规则的分析单元，弹窗取消只校验且支持幂等发布', async ({ page, baseURL }) => {
  const { fixture, base, admin, rules, rulesPage, unitConfig } = await ruleFixture(page, baseURL!, '规则确定性发布验收')
  const saveRule = (draftRevision: number, instruction: string) => admin('PUT', rules + '/draft', { draftRevision, config: {
    ...unitConfig, agentLogicRules: [{
      ruleId: 'stock_review', type: 'anomaly', name: '库存复核', enabled: true, instruction,
    }],
  } })
  await saveRule((await admin('GET', rules)).draftRevision, '当 amount 小于 7 时，标记为 复核')

  const attempts: { key: string; body: { draftRevision: number; expectedCurrentVersion: number | null; changeNote: string } }[] = []
  let validations = 0
  let saves = 0
  page.on('request', req => {
    const path = new URL(req.url()).pathname
    if (req.method() === 'PUT' && path === base + rules + '/draft') saves++
    if (req.method() !== 'POST') return
    if (path === base + rules + '/validate') validations++
    if (path === base + rules + '/publish') attempts.push({ key: req.headers()['idempotency-key'], body: req.postDataJSON() })
  })
  await page.goto('/records/' + fixture.tenantId + rulesPage)
  const publish = page.getByRole('button', { name: '发布版本', exact: true })
  const dialog = page.getByRole('dialog', { name: '发布分析单元', exact: true })
  const note = dialog.getByRole('textbox', { name: '变更说明', exact: true })
  const confirm = dialog.getByRole('button', { name: '确认发布', exact: true })
  await expect(publish).toBeEnabled()
  for (const closeWithEscape of [false, true]) {
    await publish.click()
    await expect(note).toHaveValue('')
    // 单元与链路独立编号：还没有效果预览时可以发布单元，但须说明不会产生新的链路版本。
    await expect(dialog.getByText(/不会产生新的链路版本：还没有可用的效果预览/)).toBeVisible()
    await expect(confirm).toBeEnabled()
    await note.fill('将被取消的说明')
    if (closeWithEscape) await page.keyboard.press('Escape')
    else await dialog.getByRole('button', { name: '返回编辑', exact: true }).click()
    await expect(dialog).toBeHidden()
  }
  expect({ publishes: attempts.length, validations, saves }).toEqual({ publishes: 0, validations: 2, saves: 0 })

  await runPreview(page)
  await publish.click()
  await expect(dialog.getByText(/配置校验通过。/)).toBeVisible()
  await note.fill('库存规则首次发布')
  await confirm.click({ clickCount: 2 })
  await expect(dialog).toBeHidden()
  await expect(page.getByText(/^已发布 v2。/)).toBeVisible()
  expect(attempts).toHaveLength(1)
  expect(attempts[0].body.changeNote).toBe('库存规则首次发布')
  const version = await admin('GET', rules + '/versions/2')
  expect(version.version).toBe(2)
  expect(version.changeNote).toBe('库存规则首次发布')
})

test('旧权重按执行顺序显示，移动、复制和添加后的顺序用于保存和发布', async ({ page, baseURL }) => {
  const { fixture, admin, rules, rulesPage, unitConfig, publishBody } = await ruleFixture(page, baseURL!, '列表优先级验证')
  const instruction = (label: string) => '当 id 大于 0 时，标记为 ' + label
  const legacyRule = (id: string, name: string, weight: number) => ({
    ruleId: id, type: 'anomaly', name, enabled: true, weight, instruction: instruction(name),
  })
  const logic = [
    legacyRule('low', '常规', 5),
    legacyRule('high', '首选', 80),
    legacyRule('tied', '同级', 80),
  ]
  const style = [5, 80].map(weight => ({ ruleId: 'style_' + weight, type: 'color', name: '样式' + weight,
    instruction: '样式' + weight, enabled: false, weight }))
  const draft = await admin('PUT', rules + '/draft', { draftRevision: (await admin('GET', rules)).draftRevision,
    config: { ...unitConfig, agentLogicRules: logic, agentStyleRules: style } })
  const { ruleReview } = await admin('POST', rules + '/validate', { draftRevision: draft.draftRevision })
  await admin('POST', rules + '/publish', { ...publishBody(draft.draftRevision), ruleReviewDigest: ruleReview.digest })

  await page.goto('/records/' + fixture.tenantId + rulesPage)
  const listValues = () => ruleDraftTexts(page).allTextContents()
  const expectOrder = async (labels: string[]) => { await expect.poll(listValues).toEqual(labels.map(instruction)) }
  // 在规则对话框中改优先级序号（从 1 开始），确认后列表按新顺序排列。
  const moveTo = async (n: number, target: number) => {
    const dialog = await openRuleDraft(page, n)
    await dialog.getByRole('combobox', { name: '逻辑规则草稿 ' + n + '优先级序号', exact: true }).selectOption({ label: '优先级 #' + target })
    await dialog.getByRole('button', { name: '确定', exact: true }).click()
  }
  await expectOrder(['首选', '同级', '常规'])
  await expect(page.getByRole('spinbutton', { name: '权重' })).toHaveCount(0)
  await expect(page.getByRole('status', { name: '已保存', exact: true })).toBeVisible()
  const opened = await admin('GET', rules)
  expect(opened.draftRevision).toBe(draft.draftRevision)

  await moveTo(3, 1)
  await expectOrder(['常规', '首选', '同级'])
  await moveTo(2, 3)
  await expectOrder(['常规', '同级', '首选'])
  await addRuleDraft(page, instruction('新增'))
  await expectOrder(['常规', '同级', '首选', '新增'])
  await (await openRuleDraft(page, 1)).getByRole('button', { name: '复制为新规则', exact: true }).click()
  await expectOrder(['常规', '常规', '同级', '首选', '新增'])
  await editRuleDraft(page, 2, instruction('副标'))
  const finalLabels = ['常规', '副标', '同级', '首选', '新增']
  await expectOrder(finalLabels)
  await expect(page.getByRole('status', { name: '已保存', exact: true })).toBeVisible()
  await page.reload()
  await expectOrder(finalLabels)
  await runPreview(page)
  await page.getByRole('button', { name: '发布版本', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '发布分析单元', exact: true })
  await expect(dialog.getByRole('textbox', { name: '变更说明', exact: true })).toHaveValue('')
  await dialog.getByRole('button', { name: '确认发布', exact: true }).click()
  await expect(page.getByText(/^已发布 v3。/)).toBeVisible()
  const version = await admin('GET', rules + '/versions/3')
  expect(version.changeNote).toBe('')
  const release = version.config
  expect(release.agentLogicRules.map((r: { instruction: string }) => r.instruction)).toEqual(finalLabels.map(instruction))
  expect(release.agentLogicRules.map((r: { weight: number }) => r.weight)).toEqual([50, 50, 50, 50, 50])
  expect(release.agentStyleRules).toEqual(opened.config.agentStyleRules)
})

test('确认前草稿被更新时不会发布旧版本，加载最新草稿后可重新确认', async ({ page, baseURL }) => {
  const { fixture, base, admin, rules, rulesPage, unitConfig } = await ruleFixture(page, baseURL!, '规则发布修订冲突')
  const save = (draftRevision: number, threshold: number) => admin('PUT', rules + '/draft', { draftRevision, config: {
    ...unitConfig, agentLogicRules: [{
      ruleId: 'stock_gap', type: 'anomaly', name: '库存风险', enabled: true,
      instruction: '当 amount 小于 ' + threshold + ' 时，标记为 关注',
    }],
  } })
  const draft = await save((await admin('GET', rules)).draftRevision, 5)
  await page.goto('/records/' + fixture.tenantId + rulesPage)
  const publish = page.getByRole('button', { name: '发布版本', exact: true })
  const dialog = page.getByRole('dialog', { name: '发布分析单元', exact: true })
  const confirm = dialog.getByRole('button', { name: '确认发布', exact: true })
  await runPreview(page)
  await publish.click()
  await dialog.getByRole('textbox', { name: '变更说明', exact: true }).fill('首次核对')
  await save(draft.draftRevision, 9)
  const stale = page.waitForResponse(r => new URL(r.url()).pathname === base + rules + '/publish')
  await confirm.click()
  const failed = await stale
  expect(failed.status()).toBe(409)
  expect((await failed.json()).error.code).toBe('DRAFT_CONFLICT')
  expect((await admin('GET', rules)).currentVersion).toBe(1)
  await dialog.getByRole('button', { name: '返回编辑', exact: true }).click()
  await page.getByRole('button', { name: '加载最新草稿', exact: true }).click()
  await page.getByRole('dialog', { name: '加载最新草稿', exact: true }).getByRole('button', { name: '加载草稿', exact: true }).click()
  await expect(ruleDraftTexts(page).first()).toHaveText('当 amount 小于 9 时，标记为 关注')
  await runPreview(page)
  await publish.click()
  await dialog.getByRole('textbox', { name: '变更说明', exact: true }).fill('已核对最新阈值')
  await confirm.click()
  await expect(page.getByText(/^已发布 v2。/)).toBeVisible()
  const version = await admin('GET', rules + '/versions/2')
  expect(version.changeNote).toBe('已核对最新阈值')
  expect(version.config.agentLogicRules[0].instruction).toBe('当 amount 小于 9 时，标记为 关注')
})
