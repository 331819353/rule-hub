import { randomUUID } from 'node:crypto'
import { expect, test } from '@playwright/test'

test('多数据集按字段关联自动判断参数是否适用', async ({ page, baseURL }) => {
  const fixture = JSON.parse(process.env.RULEHUB_E2E_DATA!) as {
    tenantId: string; tableId: string; fields: Record<string, string>
  }
  await page.goto('/api/v1/admin/auth/login?account=primary&returnTo=%2F')
  const admin = '/api/v1/admin/records/' + fixture.tenantId
  const { data: { csrfToken } } = await (await page.request.get('/api/v1/admin/session')).json()
  const headers = { Origin: baseURL!, 'X-CSRF-Token': csrfToken }
  const tables = (await (await page.request.get(admin + '/result-tables')).json()).data.items
  const { sourceId } = tables.find((item: { tableId: string }) => item.tableId === fixture.tableId)
  const newAsset = await page.request.post(admin + '/parameter-assets', { headers,
    data: { code: 'binding_scope', name: '适用范围回归', type: 'string' } })
  expect(newAsset.status()).toBe(201)
  const { parameterId } = (await newAsset.json()).data
  // Older drafts can retain an unused declaration alongside active field bindings.
  const unusedAsset = await page.request.post(admin + '/parameter-assets', { headers,
    data: { code: 'unused_scope', name: '预留参数', type: 'string' } })
  expect(unusedAsset.status()).toBe(201)
  const unused = { parameterId: (await unusedAsset.json()).data.parameterId, bindings: [] }
  const newUnit = await page.request.post(admin + '/scenes', { headers, data: { config: {
    name: '关联推导数据集', datasets: [
      { datasetId: 'a', name: '明细', sourceId, tableId: fixture.tableId },
      { datasetId: 'b', name: '汇总', sourceId, tableId: fixture.tableId },
    ],
    unifiedParameterBindings: [{ parameterId, excludedDatasetIds: ['b'], bindings: [
      { datasetId: 'a', fieldId: fixture.fields.label, operator: 'eq', transform: 'identity' },
    ] }, unused],
  } } })
  expect(newUnit.status()).toBe(201)
  const { code, draftRevision } = (await newUnit.json()).data
  const historical = await page.request.post(admin + '/scenes/' + code + '/publish', {
    headers: { ...headers, 'Idempotency-Key': randomUUID() },
    data: { draftRevision, expectedCurrentVersion: null, changeNote: '历史排除配置' },
  })
  expect(historical.status()).toBe(200)
  await page.goto('/workspaces/' + fixture.tenantId + '/scenes/' + code + '?tab=parameters')
  // Datasets are the outer cards now; a parameter only appears inside the card of
  // the dataset it is bound to.
  const dataset = (name: string) => page.locator('section.editor-item')
    .filter({ has: page.getByRole('heading', { name, exact: true }) })
  const detail = dataset('明细')
  const summary = dataset('汇总')
  await expect(detail.getByText('已关联', { exact: true })).toBeVisible()
  await expect(detail.getByText('1 个统一参数', { exact: true })).toBeVisible()
  await expect(summary.getByText('0 个统一参数', { exact: true })).toBeVisible()
  await expect(page.getByText('部分统一参数尚未关联任何数据集。', { exact: true })).toHaveCount(0)
  await expect(page.getByRole('button', { name: '清理未关联数据集的统一参数' })).toHaveCount(0)
  await summary.getByRole('combobox', { name: '汇总 添加统一参数' }).selectOption(parameterId)
  await expect(summary.getByText('待配置', { exact: true })).toBeVisible()
  await summary.getByRole('combobox', { name: '结果表字段' }).selectOption(fixture.fields.org_code)
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await expect(page.getByText('已保存。', { exact: true })).toBeVisible()
  await page.reload()
  await expect(summary.getByText('已关联', { exact: true })).toBeVisible()
  // Removing a shared parameter from this card clears all its field links at once.
  await detail.getByRole('button', { name: '添加字段关联' }).click()
  await detail.getByRole('combobox', { name: '结果表字段' }).nth(1).selectOption(fixture.fields.org_code)
  await detail.getByRole('button', { name: /从此数据集移除参数/ }).click()
  await expect(detail.getByText('0 个统一参数', { exact: true })).toBeVisible()
  await expect(summary.getByText('已关联', { exact: true })).toBeVisible()
  await summary.getByRole('button', { name: /从此数据集移除参数/ }).click()
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await expect(page.getByText('已保存。', { exact: true })).toBeVisible()
  await page.reload()
  await expect(page.getByText('0 个统一参数', { exact: true })).toHaveCount(2)
  const saved = (await (await page.request.get(admin + '/scenes/' + code)).json()).data.config
  expect(saved.unifiedParameterBindings).toEqual([unused])
  await page.getByRole('button', { name: '发布版本', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '发布分析单元' })
  await expect(dialog.getByText('配置校验通过。', { exact: true })).toBeVisible()
  await dialog.getByRole('textbox', { name: '变更说明' }).fill('全无关联')
  await dialog.getByRole('button', { name: '确认发布' }).click()
  await expect(page.getByText('已发布 v2。', { exact: true })).toBeVisible()
  const version = async (id: number) => (await (await page.request.get(admin + '/scenes/' + code + '/versions/' + id)).json()).data.config
  expect((await version(1)).unifiedParameterBindings[0]).toMatchObject({
    excludedDatasetIds: ['b'], bindings: [{ datasetId: 'a', fieldId: fixture.fields.label }],
  })
  expect((await version(2)).unifiedParameterBindings).toEqual([unused])
})
