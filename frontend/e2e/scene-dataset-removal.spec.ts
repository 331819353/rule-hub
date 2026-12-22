import { randomUUID } from 'node:crypto'
import { expect, test } from '@playwright/test'
import type { SourceTable } from '../src/api'
import { repairSceneDatasetBindings, sceneDatasets, withSceneDatasets, type SceneDataset } from '../src/SceneFields'

/** 同表的不同数据集按标识区分，清理单独使用的参数时保留预留参数及其余绑定。 */
test('移除数据集同步清理入参、字段和排除项，保留未使用的参数', () => {
  const first = { datasetId: 'first', sourceId: 'source', tableId: 'table' }
  const second = { ...first, datasetId: 'second' }
  const kept = { datasetId: 'second', fieldId: 'label', operator: 'eq', transform: 'identity', default: 'A' }
  const unused = { parameterId: 'unused', bindings: [] }
  const config = { datasets: [first, second], unifiedParameterBindings: [
    { parameterId: 'shared', bindings: [{ ...kept, datasetId: 'first' }, kept] },
    { parameterId: 'input', bindings: [{ datasetId: 'first', apiInput: '/category' }] },
    { ...unused, excludedDatasetIds: ['first', 'second'] },
  ] }
  expect(repairSceneDatasetBindings(config)).toBe(config)
  const next = withSceneDatasets(config, [second])
  expect(next.unifiedParameterBindings).toEqual([
    { parameterId: 'shared', bindings: [kept] }, { ...unused, excludedDatasetIds: ['second'] },
  ])
  expect(withSceneDatasets(next, []).unifiedParameterBindings).toEqual([unused])
  expect(config.unifiedParameterBindings[0].bindings).toHaveLength(2)
})

/** 旧单表升级时只允许原表继承空标识，删除原表不能把筛选转给其他表。 */
test('旧单表转换时按原数据集保留或删除绑定', () => {
  const target = { fieldId: 'field', operator: 'eq', transform: 'identity' }
  const config = { dataScope: { tableId: 'table' }, unifiedParameterBindings: [{ parameterId: 'param', bindings: [target] }] }
  const [original] = sceneDatasets(config)
  const other = { datasetId: 'new', sourceId: 'source', tableId: 'other' }
  expect(repairSceneDatasetBindings(config)).toBe(config)
  expect(withSceneDatasets(config, [other, original]).unifiedParameterBindings).toEqual([
    { parameterId: 'param', bindings: [{ ...target, datasetId: original.datasetId }] },
  ])
  expect(withSceneDatasets(config, [other]).unifiedParameterBindings).toEqual([])
})

/** 用本机跨源试点的两张表和同表别名复现复制、删除、预览。只清理本次创建的草稿和参数。 */
test('分析单元副本移除数据集后，其余数据集仍可按统一参数预览', async ({ page, baseURL }) => {
  if (!baseURL || !['localhost', '127.0.0.1'].includes(new URL(baseURL).hostname)) throw new Error('请指定本机验收实例')
  const login = await page.request.get('/api/v1/admin/auth/login?account=primary&returnTo=%2Fapi%2Fv1%2Fadmin%2Fsession')
  const { data: { contentScope, csrfToken, haierIAMConfigured } } = await login.json()
  expect(haierIAMConfigured).toBeFalsy()
  const root = '/records/' + contentScope
  const api = '/api/v1/admin' + root
  const headers = { Origin: baseURL, 'X-CSRF-Token': csrfToken }
  const scenes = api + '/scenes'
  const assets = api + '/parameter-assets'
  const { data: { config: pilot } } = await (await page.request.get(scenes + '/rulehub_v3_cross/versions/1')).json()
  const [mysql, starrocks]: SceneDataset[] = pilot.datasets
  expect([mysql.sourceId, starrocks.sourceId]).toEqual(['rulehub_v3_mysql', 'rulehub_v3_starrocks'])
  const tables: SourceTable[] = (await (await page.request.get(api + '/result-tables')).json()).data.items
  const datasets = [mysql, { ...mysql, datasetId: 'alias', name: '同表副本' }, starrocks]
  const bindings = datasets.map(({ datasetId, tableId }) => {
    const field = tables.find(table => table.tableId === tableId)?.fields?.find(item => item.columnName === 'scenario')
    expect(field?.type).toBe('string')
    return { datasetId, fieldId: field!.fieldId, operator: 'eq', transform: 'identity', default: 'hospital' }
  })
  const code = 'rulehub_check_' + randomUUID().slice(0, 8)
  const created = await page.request.post(assets, { headers, data: { code, name: '副本预览回归', type: 'string' } })
  expect(created.status()).toBe(201)
  const { data: { parameterId } } = await created.json()
  const cleanup = [assets + '/' + parameterId]
  try {
    const config = { name: code, datasets, unifiedParameterBindings: [{ parameterId, bindings }] }
    const original = await page.request.post(scenes, { headers, data: { code, config } })
    expect(original.status()).toBe(201)
    cleanup.unshift(scenes + '/' + code)
    await page.goto(root + '/scenes/' + code)
    const copying = page.waitForResponse(r => new URL(r.url()).pathname === scenes && r.request().method() === 'POST')
    await page.getByRole('button', { name: '更多', exact: true }).click()
    await page.getByRole('button', { name: '复制为新单元' }).click()
    const copy = await copying
    expect(copy.status()).toBe(201)
    const { data: { code: copyCode } } = await copy.json()
    const path = scenes + '/' + copyCode
    cleanup.unshift(path)
    await page.waitForURL(url => url.pathname === root + '/scenes/' + copyCode)
    const preview = page.getByRole('complementary', { name: '效果预览' })
    const picker = preview.getByRole('combobox', { name: '预览数据集' })
    const rows = preview.locator('tbody tr')
    await page.getByRole('link', { name: '数据范围', exact: true }).click()
    await expect(rows).toHaveCount(2)
    await picker.selectOption('alias')
    await expect(rows).toHaveCount(2)

    // 必须检查实际响应，避免把「上次成功结果」误当作删除后的新预览。
    const refreshed = page.waitForResponse(r => new URL(r.url()).pathname === path + '/preview' &&
      r.request().postDataJSON().config?.datasets.length === 2)
    await page.getByRole('button', { name: '移除数据集 2', exact: true }).click()
    const response = await refreshed
    expect(response.status(), JSON.stringify((await response.json()).error)).toBe(200)
    await expect(picker).toHaveValue(mysql.datasetId)
    await expect(rows).toHaveCount(2)
    await picker.selectOption(starrocks.datasetId)
    await expect(rows).toHaveCount(2)
    await expect(page.getByRole('status', { name: '已保存', exact: true })).toBeVisible()
    await page.reload()
    await expect(rows).toHaveCount(2)
    const { data: saved } = await (await page.request.get(path)).json()
    expect(saved.config.unifiedParameterBindings).toEqual([{ parameterId, bindings: [bindings[0], bindings[2]] }])
    expect(saved.issues).toEqual([])

    // 模拟旧客户端已保存的失效副本。打开时可预览，后端修订必须等到用户保存才改变。
    const stale = await page.request.put(path + '/draft', { headers, data: {
      draftRevision: saved.draftRevision, config: { ...saved.config, unifiedParameterBindings: config.unifiedParameterBindings },
    } })
    expect(stale.status()).toBe(200)
    const { data: broken } = await stale.json()
    expect(broken.issues[0].field).toBe('/config/unifiedParameterBindings/0/bindings/1/datasetId')
    await page.reload()
    const notice = page.getByText(/已清理指向已移除数据集的统一参数关联/)
    await expect(notice).toBeVisible()
    await expect(rows).toHaveCount(2)
    expect((await (await page.request.get(path)).json()).data.draftRevision).toBe(broken.draftRevision)
    await page.getByRole('button', { name: '确认并保存', exact: true }).click()
    await expect(page.getByRole('status', { name: '已保存', exact: true })).toBeVisible()
    await expect(notice).toHaveCount(0)
    expect((await (await page.request.get(path)).json()).data.config).toEqual(saved.config)
    expect((await (await page.request.get(scenes + '/' + code)).json()).data.config).toEqual(config)
  } finally {
    for (const path of cleanup) expect.soft((await page.request.delete(path, { headers })).status()).toBe(200)
  }
})
