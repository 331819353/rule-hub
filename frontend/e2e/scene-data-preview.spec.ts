import { randomUUID } from 'node:crypto'
import { expect, test } from '@playwright/test'

test.use({ timezoneId: 'UTC' })

test('分析单元详情用实际授权数据预览草稿，并只对绑定的数据集应用输入', async ({ page, baseURL }) => {
  const { tenantId, tableId, fields } = JSON.parse(process.env.RULEHUB_E2E_DATA!) as {
    tenantId: string; tableId: string; fields: Record<string, string>
  }
  await page.goto('/api/v1/admin/auth/login?account=primary&returnTo=%2F')
  const api = '/api/v1/admin/records/' + tenantId
  const { data: { csrfToken } } = await (await page.request.get('/api/v1/admin/session')).json()
  const headers = { Origin: baseURL!, 'X-CSRF-Token': csrfToken }
  async function post(path: string, data: object, status = 200) {
    const response = await page.request.post(api + path, { headers: { ...headers, 'Idempotency-Key': randomUUID() }, data })
    const body = await response.json()
    expect(response.status(), path + ' ' + JSON.stringify(body.error)).toBe(status)
    return status < 400 ? body.data : body.error
  }
  const tables = (await (await page.request.get(api + '/result-tables')).json()).data.items
  const { sourceId } = tables.find((entry: { tableId: string }) => entry.tableId === tableId)
  const asset = await post('/parameter-assets', { code: 'inventory_label', name: '库存标签', type: 'string' }, 201)
  const day = await post('/parameter-assets', { code: 'inventory_day', name: '库存日期', type: 'date' }, 201)
  const tail = { fieldId: fields.id, operator: 'gte', value: 12000 }
  const config = {
    name: '库存数据预览回归',
    dataScope: { tableId },
    columns: [{ fieldId: fields.id, label: '旧报表编号', visible: true }],
    logicRules: [{ ruleId: 'omit_west', name: '旧报表剔除西区', order: 1, enabled: true,
      condition: { fieldId: fields.label, operator: 'eq', value: 'WEST' }, action: { type: 'dropRow' } }],
    datasets: [
      { datasetId: 'catalog', name: '全量库存', sourceId, tableId },
      { datasetId: 'last_batch', name: '末批库存', sourceId, tableId, filter: tail },
    ],
    unifiedParameterBindings: [{ parameterId: asset.parameterId, bindings: [
      { datasetId: 'catalog', fieldId: fields.label, operator: 'eq', transform: 'identity' },
    ] }, { parameterId: day.parameterId, bindings: [
      { datasetId: 'last_batch', fieldId: fields.day_value, operator: 'eq', transform: 'identity' },
    ] }],
  }
  const scene = await post('/scenes', { config }, 201)
  const path = '/scenes/' + scene.code
  const ids = (data: { rows: Array<{ data: { id: number } }> }) => data.rows.map(row => row.data.id)
  await test.step('无筛选的大表返回有上限的样本，草稿覆盖即时生效，过期修订被拒绝', async () => {
    const full = await post(path + '/preview', { draftRevision: scene.draftRevision, datasetId: 'catalog', params: {}, limit: 3 })
    expect(full).toMatchObject({ truncated: true, source: { draftRevision: scene.draftRevision, datasetId: 'catalog' } })
    expect(ids(full)).toEqual([1, 2, 3])
    const unsaved = { ...config, datasets: [{ ...config.datasets[0], filter: tail }, config.datasets[1]] }
    const query = { config: unsaved, datasetId: 'catalog', params: { inventory_label: 'East, Inc.' } }
    const form = await post('/scenes/preview', query)
    expect(form.source.unsaved).toBe(true)
    expect(ids(form)).toEqual([12000]) // Matching record 12003 belongs to the other organization.
    const changed = await post(path + '/preview', { ...query, draftRevision: scene.draftRevision })
    expect(changed.source).toMatchObject({ draftRevision: scene.draftRevision, unsaved: true })
    expect(ids(changed)).toEqual([12000])
    const stale = await post(path + '/preview', { ...query, draftRevision: scene.draftRevision + 1 }, 409)
    expect(stale.code).toBe('DRAFT_CONFLICT')
    const west = { draftRevision: scene.draftRevision, datasetId: 'catalog', params: { inventory_label: 'WEST' } }
    expect(ids(await post(path + '/preview', west))).toEqual([])
    const physical = await post(path + '/preview', { ...west, sourceRows: true })
    expect(ids(physical)).toEqual([12001])
    expect(physical.rows[0].data.label).toBe('WEST')
  })
  await post(path + '/publish', { draftRevision: scene.draftRevision, expectedCurrentVersion: null, changeNote: '数据预览验收' })
  await page.setViewportSize({ width: 1536, height: 960 })
  await page.goto('/records/' + tenantId + path + '?tab=scope')
  const preview = page.getByRole('complementary', { name: '效果预览' })
  const editor = page.getByRole('region', { name: '分析单元编辑' })
  await expect(preview.getByRole('heading', { name: /^数据预览/ })).toBeVisible()
  await expect(page.getByRole('link', { name: /版本历史/ })).toHaveCount(0)
  await expect(page.getByRole('heading', { name: '版本历史', exact: true })).toHaveCount(0)
  const table = preview.getByRole('table')
  const label = preview.getByRole('textbox', { name: '库存标签' })
  const dataset = preview.getByRole('combobox', { name: '预览数据集' })
  await expect(table.getByRole('row').nth(1).getByRole('cell', { name: '华东', exact: true })).toBeVisible()
  function nextQuery(datasetId: string, value?: string, date?: string) {
    return page.waitForResponse(response => {
      if (new URL(response.url()).pathname !== api + path + '/preview' || response.request().method() !== 'POST') return false
      const body = response.request().postDataJSON()
      return body.datasetId === datasetId && body.params.inventory_label === value && body.params.inventory_day === date
    })
  }
  await test.step('编辑参数时重新查询，并在浏览器中显示授权结果', async () => {
    for (const [value, id] of [['East, Inc.', 12000], ['WEST', 12001]] as const) {
      const pending = nextQuery('catalog', value)
      await label.fill(value)
      const response = await pending
      expect(response.ok()).toBe(true)
      expect(ids((await response.json()).data)).toEqual([id])
      await expect(table.getByRole('row')).toHaveCount(2)
      await expect(table.getByRole('cell', { name: String(id), exact: true })).toBeVisible()
    }
  })
  await test.step('切换数据范围与统一参数仍保留预览结果，窄屏时编辑与预览分开查看', async () => {
    for (const name of ['统一参数', '基本信息', '数据范围']) {
      const tab = page.getByRole('link', { name, exact: true })
      await tab.click()
      await expect(tab).toHaveAttribute('aria-current', 'page')
      // 基本信息展示规则结果，数据预览隐藏但保留参数与查询结果，切回即恢复。
      if (name === '基本信息') {
        await expect(preview.getByRole('group', { name: '预览内容' }).getByRole('button')).toHaveText(['结论', '数据', '图形卡片'])
        await expect(table).toHaveCount(0)
        continue
      }
      await expect(label).toHaveValue('WEST')
      await expect(table.getByRole('cell', { name: '12001', exact: true })).toBeVisible()
    }
    const layout = async () => {
      const [left, right] = await Promise.all([editor.boundingBox(), preview.boundingBox()])
      if (!left || !right) return 'hidden'
      if (right.x >= left.x + left.width - 1 && Math.abs(left.y - right.y) <= 1) return 'beside'
      return 'overlap'
    }
    await expect.poll(layout).toBe('beside')
    await page.setViewportSize({ width: 390, height: 844 })
    await expect(preview).toBeHidden()
    const views = page.getByRole('group', { name: '编辑视图' })
    await expect(views.getByRole('button')).toHaveText(['编辑', '预览'])
    await views.getByRole('button', { name: '预览' }).click()
    await expect(editor).toBeHidden()
    await expect(label).toHaveValue('WEST')
    await expect(table.getByRole('cell', { name: '12001', exact: true })).toBeVisible()
    await page.setViewportSize({ width: 1536, height: 960 })
    await views.getByRole('button', { name: '并排' }).click()
    await expect.poll(layout).toBe('beside')
  })
  await test.step('选择未绑定该参数的数据集后，按数据集的固定条件显示四笔库存', async () => {
    const pending = nextQuery('last_batch')
    await dataset.selectOption('last_batch')
    expect(ids((await (await pending).json()).data)).toEqual([12000, 12001, 12002, 12004])
    await expect(label).toHaveCount(0)
    await expect(table.getByRole('row')).toHaveCount(5)
    await expect(table.getByRole('cell', { name: '12004', exact: true })).toBeVisible()
    await expect(table.getByRole('cell', { name: '12003', exact: true })).toHaveCount(0)
    const dated = nextQuery('last_batch', undefined, '20261130')
    await preview.getByRole('textbox', { name: '库存日期', exact: true }).fill('20261130')
    const { data } = await (await dated).json()
    expect(ids(data)).toEqual([12002])
    const isoTime = '2026-11-29T16:00:00Z'
    expect(data.rows[0].data.event_at).toBe(isoTime)
    await expect(table.getByRole('cell', { name: '12002', exact: true })).toBeVisible()
    await expect(table.getByRole('row')).toHaveCount(2)
    const column = data.columns.findIndex((item: { field: string }) => item.field === 'event_at')
    expect(column).toBeGreaterThanOrEqual(0)
    const time = table.getByRole('row').nth(1).getByRole('cell').nth(column).locator('time')
    await expect(time).toHaveText('2026-11-30 00:00:00')
    await expect(time).toHaveAttribute('datetime', isoTime)
    await expect(time).toHaveAttribute('title', isoTime)
    const views = page.getByRole('group', { name: '编辑视图' })
    await views.getByRole('button', { name: '编辑' }).click()
    await expect(preview).toBeHidden()
    await views.getByRole('button', { name: '并排' }).click()
    await expect(preview.getByRole('table')).toBeVisible()
  })
})
