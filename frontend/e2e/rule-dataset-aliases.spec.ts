import { randomUUID } from 'node:crypto'
import { expect, test, type Page } from '@playwright/test'

// Create an isolated analysis unit and an authenticated client for its normal
// management endpoints. Error responses are available for publication assertions.
async function incomeFixture(page: Page, baseURL: string) {
  const { tenantId, tableId } = JSON.parse(process.env.RULEHUB_E2E_DATA!) as { tenantId: string; tableId: string }
  const root = '/records/' + tenantId
  const api = '/api/v1/admin' + root
  await page.goto('/api/v1/admin/auth/login?account=primary&returnTo=%2F')
  const { data: { csrfToken } } = await (await page.request.get('/api/v1/admin/session')).json()

  // Use the normal management API to prepare and clean up just this test's records.
  async function request(method: string, path: string, data?: object, status = 200) {
    const response = await page.request.fetch(api + path, {
      method, data, headers: { Origin: baseURL!, 'X-CSRF-Token': csrfToken, 'Idempotency-Key': randomUUID() },
    })
    const result = await response.json()
    expect(response.status(), method + ' ' + path + ' ' + JSON.stringify(result.error)).toBe(status)
    return status >= 400 ? result.error : result.data
  }
  const { sourceId } = (await request('GET', '/result-tables')).items.find((item: { tableId: string }) => item.tableId === tableId)
  const unit = await request('POST', '/scenes', { config: { name: '收入别名验收 ' + randomUUID().slice(0, 8),
    datasets: [{ datasetId: 'total', name: '全球收入', sourceId, tableId }] } }, 201)
  const scene = '/scenes/' + unit.code
  const rules = '/rule-configurations/' + unit.code
  return { root, request, unit, scene, rules }
}

// Start with a one-dataset release, edit the unit in the console, then exercise
// both rule pickers, draft persistence, and the choice of published snapshot.
test('同一结果表的三个分析单元别名可以分别绑定和排除', async ({ page, baseURL }) => {
  const { root, request, unit, scene, rules } = await incomeFixture(page, baseURL!)
  const { sourceId, tableId } = unit.config.datasets[0]
  const aliases = ['整體', '國內', '海外']
  try {
    await request('POST', scene + '/publish', { draftRevision: unit.draftRevision, expectedCurrentVersion: null, changeNote: '' })
    await page.goto(root + scene + '?tab=scope')
    for (const [index, alias] of aliases.entries()) {
      if (index > 0) {
        await page.getByRole('button', { name: '添加数据集', exact: true }).click()
        await page.getByRole('combobox', { name: '数据源', exact: true }).nth(index).selectOption(sourceId)
        await page.getByRole('combobox', { name: '数据集', exact: true }).nth(index).selectOption(tableId)
      }
      await page.getByRole('textbox', { name: '数据集 ' + (index + 1) + '的别名', exact: true }).fill(alias)
    }
    await page.getByRole('button', { name: '保存', exact: true }).click()
    await expect(page.getByText('已保存。', { exact: true })).toBeVisible()
    const updated = await request('GET', scene)
    const [, domestic, overseas] = updated.config.datasets

    await page.goto(root + '/rule-configurations/new?scene=' + unit.code)
    await expect(page.getByLabel('绑定版本')).toHaveValue('0')
    const dialog = page.getByRole('dialog')
    for (const [kind, include, exclude] of [['逻辑', '國內', '海外'], ['样式', '海外', '國內']]) {
      const label = kind + '规则草稿'
      await page.getByRole('button', { name: '添加' + label, exact: true }).click()
      await page.getByRole('textbox', { name: label + ' 1', exact: true }).fill('按数据集显示收入')
      await page.getByRole('button', { name: label + ' 1的数据集', exact: true }).click()
      await expect(dialog.getByRole('checkbox')).toHaveCount(3)
      await expect(dialog.locator('label')).toHaveText(aliases)
      await dialog.getByRole('checkbox', { name: include, exact: true }).check()
      await dialog.getByRole('button', { name: '排除', exact: true }).click()
      await dialog.getByRole('checkbox', { name: exclude, exact: true }).check()
      await dialog.getByRole('button', { name: '完成', exact: true }).click()
    }
    await page.getByRole('button', { name: '保存草稿', exact: true }).click()
    await expect(page.getByText('已保存草稿修订 1。')).toBeVisible()
    const saved = await request('GET', rules)
    expect(saved.config.agentLogicRules[0]).toMatchObject({ datasetIds: [domestic.datasetId], excludedDatasetIds: [overseas.datasetId] })
    expect(saved.config.agentStyleRules[0]).toMatchObject({ datasetIds: [overseas.datasetId], excludedDatasetIds: [domestic.datasetId] })

    await page.goto(root + rules)
    await expect(page.getByText('绑定 國內，排除 海外', { exact: true })).toBeVisible()
    await expect(page.getByText('绑定 海外，排除 國內', { exact: true })).toBeVisible()
    await page.getByLabel('绑定版本').selectOption('1')
    const openLogic = page.getByRole('button', { name: '逻辑规则草稿 1的数据集', exact: true })
    await openLogic.click()
    await expect(dialog.getByRole('checkbox', { name: '全球收入', exact: true })).toBeVisible()
    await expect(dialog.getByRole('checkbox', { name: '國內', exact: true })).toHaveCount(0)
    await dialog.getByRole('button', { name: '取消', exact: true }).click()

    await request('POST', scene + '/publish', { draftRevision: updated.draftRevision, expectedCurrentVersion: 1, changeNote: '' })
    await page.reload()
    await page.getByLabel('绑定版本').selectOption('2')
    await openLogic.click()
    await expect(dialog.locator('label')).toHaveText(aliases)
    await expect(dialog.getByRole('checkbox', { name: '國內', exact: true })).toBeChecked()
    await dialog.getByRole('button', { name: '排除', exact: true }).click()
    await expect(dialog.getByRole('checkbox', { name: '海外', exact: true })).toBeChecked()
  } finally {
    if ((await request('GET', rules)).draftRevision > 0) await request('DELETE', rules)
    await request('DELETE', scene)
  }
})

// Keep the rule in draft-reference mode throughout. Exercise the publisher
// directly as well as the dialog, including a concurrent edit after validation.
test('发布规则前核验单元草稿修订并固定通过校验的版本', async ({ page, baseURL }) => {
  const { root, request, unit, scene, rules } = await incomeFixture(page, baseURL!)
  try {
    const saved = await request('PUT', rules + '/draft', { draftRevision: 0, config: { analysisUnitUseDraft: true } })
    const revision = { draftRevision: saved.draftRevision }
    const first = { ...revision, expectedCurrentVersion: null }
    for (const [action, payload] of [['validate', revision], ['publish', first]] as const) {
      const error = await request('POST', rules + '/' + action, payload, 422)
      expect(error.details).toMatchObject({ reason: 'ANALYSIS_UNIT_DRAFT_UNPUBLISHED', analysisUnitDraftRevision: unit.draftRevision })
    }
    await request('POST', scene + '/publish', { draftRevision: unit.draftRevision, expectedCurrentVersion: null })
    const { ruleReview } = await request('POST', rules + '/validate', revision)
    await request('POST', rules + '/publish', { ...first, ruleReviewDigest: ruleReview.digest })
    const renamed = await request('PUT', scene + '/draft', { draftRevision: unit.draftRevision,
      config: { ...unit.config, datasets: [{ ...unit.config.datasets[0], name: '整體' }] } })
    const next = { ...revision, expectedCurrentVersion: 1 }
    expect((await request('POST', rules + '/publish', next, 422)).details.analysisUnitDraftRevision).toBe(renamed.draftRevision)

    await page.goto(root + rules)
    await page.getByRole('button', { name: '发布版本', exact: true }).click()
    const dialog = page.getByRole('dialog', { name: '发布规则配置' })
    const confirm = dialog.getByRole('button', { name: '确认发布' })
    await expect(dialog.getByRole('alert')).toContainText('草稿修订 ' + renamed.draftRevision)
    await expect(confirm).toBeDisabled()
    await expect(dialog.getByRole('link', { name: '打开分析单元' })).toHaveAttribute('href', root + scene)

    await request('POST', scene + '/publish', { draftRevision: renamed.draftRevision, expectedCurrentVersion: 1 })
    await dialog.getByRole('button', { name: '重试', exact: true }).click()
    await expect(dialog.getByText('已核实分析单元草稿发布为 v2。')).toBeVisible()
    const edited = await request('PUT', scene + '/draft', { draftRevision: renamed.draftRevision,
      config: { ...renamed.config, description: '调整规则说明，数据集保持相同' } })
    await dialog.getByRole('checkbox', { name: /我已核对全部/ }).check()
    await confirm.click()
    await expect(dialog.getByRole('alert')).toContainText('草稿修订 ' + edited.draftRevision)
    await expect(confirm).toBeDisabled()
    expect((await request('GET', rules)).currentVersion).toBe(1)

    await request('POST', scene + '/publish', { draftRevision: edited.draftRevision, expectedCurrentVersion: 2 })
    const conflict = await request('POST', rules + '/publish', { ...next, expectedAnalysisUnitVersion: 2 }, 409)
    expect(conflict.field).toBe('/expectedAnalysisUnitVersion')
    await dialog.getByRole('button', { name: '重试', exact: true }).click()
    await expect(dialog.getByText('已核实分析单元草稿发布为 v3。')).toBeVisible()
    await dialog.getByRole('checkbox', { name: /我已核对全部/ }).check()
    await confirm.click()
    await expect(dialog).toBeHidden()
    await expect(page.getByText('已发布 v2，绑定分析单元 v3。')).toBeVisible()
    const published = await request('GET', rules + '/versions/2')
    expect(published.config.analysisUnitVersion).toBe(3)
    expect(published.config.analysisUnitUseDraft).toBeUndefined()
    expect(published.config.datasets[0].name).toBe('整體')
    expect((await request('GET', rules + '/versions/1')).config.datasets[0].name).toBe('全球收入')
    expect((await request('GET', rules)).config.analysisUnitUseDraft).toBe(true)
  } finally {
    if ((await request('GET', rules)).draftRevision > 0) await request('DELETE', rules)
    await request('DELETE', scene)
  }
})
