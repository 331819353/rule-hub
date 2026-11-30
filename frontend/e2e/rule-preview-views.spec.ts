import { randomUUID } from 'node:crypto'
import { expect, test } from '@playwright/test'

// Browser fixture for the Oracle-verified budget response. The other sample datasets
// run through the real local rule preview endpoint against the PostgreSQL fixture.
const budgetConclusion = '本次净收入 80.00，预算 100.00，达成率 80.00%。'
const budgetResponse = {
  sample: {
    columns: [{ field: 'actual', label: '净收入', type: 'decimal' }, { field: 'budget', label: '预算收入', type: 'decimal' }],
    rows: [{ data: { actual: '60.00', budget: '40.00' } }, { data: { actual: '20.00', budget: '60.00' } }],
  },
  sampleCount: 2, truncated: false, scanLimited: false,
  preview: { title: '渠道预算', html: '', notes: [], sampleRows: [], verification: { datasets: [{
    name: '渠道预算', grain: 'month', partial: false, views: ['overview'], gapColors: true,
    groups: [{ period: '', channel: '', rows: 2, actualCents: '8000', budgetCents: '10000', gapCents: '-2000', attainmentBps: '8000', through: '' }],
    conclusions: [{ kind: 'overall', summary: budgetConclusion, evidence: { period: '', channel: '', sourceRowCount: 2 } }],
  }] } },
}

test('规则效果的数据与结论使用同一份样本，保留预算、空结果及失败状态', async ({ page, baseURL }) => {
  const fixture = JSON.parse(process.env.RULEHUB_E2E_DATA!) as {
    tenantId: string; tableId: string; fields: Record<string, string>
  }
  await page.goto('/api/v1/admin/auth/login?account=primary&returnTo=%2F')
  const base = '/api/v1/admin/records/' + fixture.tenantId
  const { data: { csrfToken } } = await (await page.request.get('/api/v1/admin/session')).json()
  async function admin(method: string, path: string, data?: object, status = 200) {
    const response = await page.request.fetch(base + path, {
      method, data, headers: { Origin: baseURL!, 'X-CSRF-Token': csrfToken, 'Idempotency-Key': randomUUID() },
    })
    const result = await response.json()
    expect(response.status(), method + ' ' + path + ': ' + JSON.stringify(result.error)).toBe(status)
    return result.data
  }
  const sourceId = (await admin('GET', '/result-tables')).items.find(
    (item: { tableId: string }) => item.tableId === fixture.tableId).sourceId
  function dataset(datasetId: string, name: string, minId = 12000) {
    return { datasetId, name, sourceId, tableId: fixture.tableId,
      filter: { fieldId: fixture.fields.id, operator: 'gte', value: minId } }
  }
  await test.step('主题预览保留没有匹配记录的数据集，并说明哪些主题输入缺失', async () => {
    for (const mixed of [false, true]) {
      const datasets = [dataset('empty', '无匹配库存', 12005)]
      if (mixed) datasets.push(dataset('inventory', '有货库存'))
      const scene = await admin('POST', '/scenes', { config: {
        name: mixed ? '部分库存匹配' : '全部库存未匹配', dataScope: { tableId: fixture.tableId }, datasets,
        columns: [{ fieldId: fixture.fields.id, label: '货号', visible: true }],
      } }, 201)
      await admin('POST', '/scenes/' + scene.code + '/publish', {
        draftRevision: scene.draftRevision, expectedCurrentVersion: null, changeNote: '主题空样本验收',
      })
      const result = await admin('POST', '/topics/effect-preview', { config: {
        name: '库存复核主题', designMarkdown: '比较各个数据集的库存',
        sections: [{ sectionCode: 'stock', title: '库存', sceneCode: scene.code, sceneVersion: 1 }],
      } })
      expect(result.preview).toBeNull()
      expect(result.topicConclusion).toBeUndefined()
      expect(result.fallback).toBeUndefined()
      expect(result.notices).toContain('库存 · 无匹配库存在当前数据范围和筛选条件下没有匹配记录。')
      expect(result.notices).toContain('主题输入不完整，本次未合成主题结论。')
      expect(result.otherData).toHaveLength(datasets.length)
      expect(result.otherData[0]).toMatchObject({
        sectionCode: 'stock', title: '库存', datasetId: 'empty', name: '无匹配库存', rows: [],
      })
      expect(result.otherData[0].columns).toMatchObject([{ label: '货号', field: 'id' }])
      if (mixed) {
        expect(result.otherData[1]).toMatchObject({ datasetId: 'inventory', name: '有货库存' })
        expect(result.otherData[1].rows).toHaveLength(4)
      }
    }
  })
  const unit = await admin('POST', '/scenes', { config: {
    name: '预览样本与结论验收', dataScope: { tableId: fixture.tableId },
    parameterBindings: [{ name: 'stock_location', type: 'string', fieldId: fixture.fields.label, operator: 'eq' }],
    datasets: [
      { ...dataset('missing_default', '缺少默认库位'), filter: { fieldId: fixture.fields.label, operator: 'eq', parameter: 'stock_location' } },
      dataset('inventory', '库存复核'), dataset('sample', '未设规则的库存'),
      dataset('empty', '无匹配库存', 12005), dataset('dropped', '规则剔除全部库存'), dataset('budget', '渠道预算'),
    ],
  } }, 201)
  await admin('POST', '/scenes/' + unit.code + '/publish',
    { draftRevision: unit.draftRevision, expectedCurrentVersion: null, changeNote: '分栏预览验收' })
  const rules = '/rule-configurations/' + unit.code
  await admin('PUT', rules + '/draft', { draftRevision: (await admin('GET', rules)).draftRevision, config: {
    analysisUnitCode: unit.code, analysisUnitVersion: 1, agentLogicRules: [{
      ruleId: 'stock_review', name: '库存复核', type: 'anomaly', enabled: true, datasetIds: ['inventory'],
      instruction: '当 amount 大于 1234.5 时，标记为 复核',
    }, { ruleId: 'drop_stock', name: '剔除库存', type: 'anomaly', enabled: true, datasetIds: ['dropped'],
      instruction: '当 id 大于 0 时，剔除该行',
    }],
  } })

  const endpoint = base + rules + '/rule-application-preview'
  const requests: string[] = []
  page.on('request', request => {
    if (request.method() === 'POST' && new URL(request.url()).pathname === endpoint) {
      requests.push(request.postDataJSON().datasetId)
    }
  })
  await page.route('**' + endpoint, async route => {
    const { datasetId } = route.request().postDataJSON()
    if (datasetId === 'budget') {
      await route.fulfill({ json: { data: budgetResponse } })
    } else {
      await route.continue()
    }
  })
  const realSamples = Promise.all(['inventory', 'sample', 'empty', 'dropped'].map(async datasetId => {
    const response = await page.waitForResponse(response => new URL(response.url()).pathname === endpoint &&
      response.request().method() === 'POST' && response.request().postDataJSON().datasetId === datasetId)
    expect(response.status(), datasetId).toBe(200)
    return (await response.json()).data
  }))
  const missingDefault = page.waitForResponse(response => new URL(response.url()).pathname === endpoint &&
    response.request().method() === 'POST' && response.request().postDataJSON().datasetId === 'missing_default')
  await page.goto('/records/' + fixture.tenantId + rules)
  const [calculated, unprocessed, noRows, allDropped] = await realSamples
  const failure = await missingDefault
  expect(failure.status()).toBe(422)
  const { error } = await failure.json()
  expect(error.code).toBe('PREVIEW_PARAMETER_DEFAULT_REQUIRED')
  expect(error.message).toContain('stock_location')
  expect(calculated).toMatchObject({ sampleCount: 4, sampleKind: 'processed',
    rowResult: { sourceRowCount: 4, resultRowCount: 4, droppedRowCount: 0 } })
  expect(unprocessed).toMatchObject({ sampleCount: 4, sampleKind: 'source', preview: null, fallback: { mode: 'sample-only' } })
  expect(noRows).toMatchObject({ sampleCount: 0, preview: null })
  expect(allDropped).toMatchObject({ sampleCount: 0, rowResult: { sourceRowCount: 4, resultRowCount: 0, droppedRowCount: 4 } })
  const card = page.locator('.rule-flow-preview')
  const controls = card.getByLabel('规则效果预览内容', { exact: true })
  const dataButton = controls.getByRole('button', { name: '数据', exact: true })
  const conclusionButton = controls.getByRole('button', { name: '结论', exact: true })
  const section = (name: string) => card.locator('.rule-preview-datasets > section').filter({
    has: page.getByRole('heading', { name, exact: true, level: 3 }),
  })
  const inventory = section('库存复核')
  const sample = section('未设规则的库存')
  const empty = section('无匹配库存')
  const dropped = section('规则剔除全部库存')
  const missing = section('缺少默认库位')
  const budget = section('渠道预算')
  const writtenBudget = budget.getByRole('listitem').filter({ hasText: budgetConclusion })
  const summary = '本次样本 4 条，保留 4 条，剔除 0 条。'
  const verdicts = [[12000, '未命中'], [12001, '复核'], [12002, '无法判定'], [12004, '未命中']] as const
  const expectedDatasets = ['budget', 'dropped', 'empty', 'inventory', 'missing_default', 'sample']
  await expect(dataButton).toHaveAttribute('aria-pressed', 'true')
  const table = inventory.getByRole('table')
  await expect(inventory.getByText('规则处理后的样本')).toBeVisible()
  await expect(table.getByRole('columnheader', { name: '规则判定' })).toBeVisible()
  await expect(table.getByRole('row')).toHaveCount(5)
  for (const [id, label] of verdicts) {
    const row = table.getByRole('row').filter({ has: page.getByRole('cell', { name: String(id), exact: true }) })
    await expect(row.getByRole('cell', { name: '库存复核 · ' + label })).toBeVisible()
  }
  await expect(inventory.getByText(summary, { exact: true })).toBeHidden()
  await expect(sample.getByRole('table').getByRole('row')).toHaveCount(5)
  await expect(sample.getByText('来源数据样本')).toBeVisible()
  await expect(empty.getByText('当前参数下没有匹配数据。')).toBeVisible()
  await expect(dropped.getByText('本次样本经规则处理后没有保留记录。')).toBeVisible()
  await expect(missing.getByText(error.message, { exact: true })).toBeVisible()
  const totals = budget.getByRole('table', { name: '预算达成总览' })
  await expect(totals.getByRole('cell', { name: '80.00%' })).toBeVisible()
  await expect(writtenBudget).toBeHidden()
  expect([...requests].sort()).toEqual(expectedDatasets)

  await conclusionButton.click()
  await expect(conclusionButton).toHaveAttribute('aria-pressed', 'true')
  await expect(table).toBeHidden()
  await expect(inventory.getByText(summary, { exact: true })).toBeVisible()
  for (const line of ['复核：1 条', '无法判定：1 条', '未命中：2 条']) {
    await expect(inventory.getByText('保留行中，库存复核 · ' + line, { exact: true })).toBeVisible()
  }
  await expect(inventory.locator('details')).toHaveCount(0)
  await expect(writtenBudget).toBeVisible()
  await expect(budget.locator('details')).toHaveCount(0)
  await expect(totals).toBeHidden()
  await expect(sample.getByText(/(暂无|暂未|未生成|未产生|没有).*结论/)).toBeVisible()
  await expect(sample.getByRole('table')).toBeHidden()
  await expect(empty.getByText('当前参数下没有匹配数据。')).toBeVisible()
  await expect(dropped.getByText('本次样本 4 条，保留 0 条，剔除 4 条。')).toBeVisible()
  await expect(missing.getByText(error.message, { exact: true })).toBeVisible()

  await dataButton.click()
  await expect(table.getByRole('row')).toHaveCount(5)
  await expect(totals.getByRole('cell', { name: '80.00%' })).toBeVisible()
  expect([...requests].sort()).toEqual(expectedDatasets)
})
