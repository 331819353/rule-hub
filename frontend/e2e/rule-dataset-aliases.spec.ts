import { randomUUID } from 'node:crypto'
import { expect, test, type Page } from '@playwright/test'
import { openRuleDraft, startRuleDraft } from './ruleDrafts'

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
  return { root, request, unit, scene }
}

// Start with a one-dataset release, edit the unit in the console, then exercise
// both rule pickers in the unit's rules tab and draft persistence.
test('同一结果表的三个分析单元别名可以分别绑定和排除', async ({ page, baseURL }) => {
  const { root, request, unit, scene } = await incomeFixture(page, baseURL!)
  const { sourceId, tableId } = unit.config.datasets[0]
  const aliases = ['整體', '國內', '海外']
  try {
    await request('POST', scene + '/publish', { draftRevision: unit.draftRevision, expectedCurrentVersion: null, changeNote: '' })
    // 数据范围只保留“批量选择数据集”；同一结果表的另外两个别名直接写入草稿，再在页面上逐个命名。
    await request('PUT', scene + '/draft', { draftRevision: unit.draftRevision, config: { ...unit.config, datasets: [
      unit.config.datasets[0], { datasetId: 'domestic', sourceId, tableId }, { datasetId: 'overseas', sourceId, tableId }] } })
    await page.goto(root + scene + '?tab=scope')
    for (const [index, alias] of aliases.entries()) {
      await page.getByRole('textbox', { name: '数据集 ' + (index + 1) + '的别名', exact: true }).fill(alias)
    }
    await expect(page.getByRole('status', { name: '已保存', exact: true })).toBeVisible()
    const updated = await request('GET', scene)
    const [, domestic, overseas] = updated.config.datasets

    await page.goto(root + scene + '?tab=rules')
    for (const [kind, include, exclude] of [['逻辑', '國內', '海外'], ['样式', '海外', '國內']] as const) {
      const label = kind + '规则草稿'
      // 数据集选择在规则对话框内再打开一层对话框。
      const ruleDialog = await startRuleDraft(page, '按数据集显示收入', kind)
      const dialog = page.getByRole('dialog', { name: label + ' 1的数据集', exact: true })
      await ruleDialog.getByRole('button', { name: label + ' 1的数据集', exact: true }).click()
      await expect(dialog.getByRole('checkbox')).toHaveCount(3)
      await expect(dialog.locator('label')).toHaveText(aliases)
      await dialog.getByRole('checkbox', { name: include, exact: true }).check()
      await dialog.getByRole('button', { name: '排除', exact: true }).click()
      await dialog.getByRole('checkbox', { name: exclude, exact: true }).check()
      await dialog.getByRole('button', { name: '完成', exact: true }).click()
      // 数据集选择中也有「添加」分组按钮，对话框底部的才是提交。
      await ruleDialog.getByRole('button', { name: '添加', exact: true }).last().click()
    }
    await expect(page.getByRole('status', { name: '已保存', exact: true })).toBeVisible()
    const saved = await request('GET', scene)
    expect(saved.config.agentLogicRules[0]).toMatchObject({ datasetIds: [domestic.datasetId], excludedDatasetIds: [overseas.datasetId] })
    expect(saved.config.agentStyleRules[0]).toMatchObject({ datasetIds: [overseas.datasetId], excludedDatasetIds: [domestic.datasetId] })

    await page.reload()
    // 每个数据集各有一个胶囊，绑定的在前、排除的在后，都在规则内容之前。
    for (const [kind, include, exclude] of [['逻辑', '國內', '海外'], ['样式', '海外', '國內']] as const) {
      const row = page.getByRole('button', { name: '编辑' + kind + '规则草稿 1', exact: true })
      await expect(row.locator('.dataset-chip')).toHaveText([include, '排除 ' + exclude])
      await expect(row.locator(':scope > *').first()).toHaveClass('dataset-chips')
    }
    const dialog = page.getByRole('dialog', { name: '逻辑规则草稿 1的数据集', exact: true })
    await (await openRuleDraft(page, 1)).getByRole('button', { name: '逻辑规则草稿 1的数据集', exact: true }).click()
    await expect(dialog.locator('label')).toHaveText(aliases)
    await expect(dialog.getByRole('checkbox', { name: '國內', exact: true })).toBeChecked()
    await dialog.getByRole('button', { name: '排除', exact: true }).click()
    await expect(dialog.getByRole('checkbox', { name: '海外', exact: true })).toBeChecked()
  } finally {
    await request('DELETE', scene)
  }
})
