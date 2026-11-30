import { randomUUID } from 'node:crypto'
import { expect, test } from '@playwright/test'

test('主题分析结论显示结构化行高亮及单元格高亮', async ({ page, baseURL }) => {
  const fixture = JSON.parse(process.env.RULEHUB_E2E_DATA!) as {
    tenantId: string; tableId: string; fields: Record<string, string>
  }
  await page.goto('/api/v1/admin/auth/login?account=primary&returnTo=%2F')
  const base = '/api/v1/admin/records/' + fixture.tenantId
  const { data: { csrfToken } } = await (await page.request.get('/api/v1/admin/session')).json()
  const tables = (await (await page.request.get(base + '/result-tables')).json()).data.items
  const { sourceId } = tables.find((item: { tableId: string }) => item.tableId === fixture.tableId)

  async function admin(method: string, path: string, data?: object, status = 200) {
    const response = await page.request.fetch(base + path, {
      method, data, headers: { Origin: baseURL!, 'X-CSRF-Token': csrfToken, 'Idempotency-Key': randomUUID() },
    })
    const result = await response.json()
    expect(response.status(), method + ' ' + path + ': ' + JSON.stringify(result.error)).toBe(status)
    return result.data
  }
  const publish = (path: string, draftRevision: number) => admin('POST', path + '/publish',
    { draftRevision, expectedCurrentVersion: null, changeNote: '结论区样式验收' })
  const { id, amount } = fixture.fields
  const unit = await admin('POST', '/scenes', { config: {
    name: '明细样式回归', dataScope: { tableId: fixture.tableId },
    datasets: [{ datasetId: 'stock', name: '库存样本', tableId: fixture.tableId, sourceId,
      filter: { fieldId: id, operator: 'gte', value: 12000 } }],
    columns: [{ fieldId: id, label: '编号', visible: true }, { fieldId: amount, label: '金额', visible: true }],
    styleRules: [
      { ruleId: 'row_attention', name: '整行警示', order: 1, enabled: true,
        condition: { fieldId: id, operator: 'eq', value: 12000 }, action: { type: 'setRowStyle', style: { highlight: 'warning' } } },
      { ruleId: 'cell_attention', name: '库存超限', order: 2, enabled: true,
        condition: { fieldId: amount, operator: 'gt', value: '1234.5' },
        action: { type: 'setCellStyle', fieldId: amount, style: { highlight: 'critical' } } },
    ],
  } }, 201)
  await publish('/scenes/' + unit.code, unit.draftRevision)
  const rulePath = '/rule-configurations/' + unit.code
  const draft = await admin('GET', rulePath)
  const saved = await admin('PUT', rulePath + '/draft', { draftRevision: draft.draftRevision,
    config: { analysisUnitCode: unit.code, analysisUnitVersion: 1 } })
  await publish(rulePath, saved.draftRevision)
  const topic = await admin('POST', '/topics', { config: {
    name: '明细样式主题', sections: [{ sectionCode: 'inventory', title: '库存明细', sceneCode: unit.code,
      sceneVersion: 1, ruleConfiguration: true }],
  } }, 201)
  const preview = page.waitForResponse(response => response.request().method() === 'POST' &&
    new URL(response.url()).pathname.endsWith('/topics/' + topic.code + '/effect-preview'))
  await page.goto('/workspaces/' + fixture.tenantId + '/topics/' + topic.code + '?tab=outputs')
  const response = await preview
  expect(response.ok()).toBe(true)
  await page.getByRole('button', { name: '分析结论', exact: true }).click()
  const conclusions = page.getByRole('region', { name: '分析结论', exact: true })
  const matches = conclusions.getByRole('table')
  await expect(matches.getByRole('row')).toHaveCount(3)
  const rowHit = matches.getByRole('row').filter({ hasText: '12000' })
  const cellHit = matches.getByRole('row').filter({ hasText: '12001' })
  await expect(rowHit).toHaveClass(/highlight-warning/)
  await expect(rowHit.getByText('警示', { exact: true })).toBeVisible()
  await expect(cellHit).not.toHaveClass(/highlight-/)
  const critical = cellHit.getByRole('cell').filter({ hasText: '严重' })
  await expect(critical).toHaveClass(/highlight-critical/)
  await expect(critical).toContainText(/1235\.50*/)
  await expect(cellHit.getByRole('cell').filter({ hasText: '12001' })).not.toHaveClass(/highlight-/)
  await expect(matches.getByRole('row').filter({ hasText: /12002|12003|12004/ })).toHaveCount(0)

  await page.getByRole('button', { name: '处理后数据', exact: true }).click()
  const data = page.getByRole('region', { name: '处理后数据', exact: true }).getByRole('table')
  await expect(data.getByRole('row')).toHaveCount(5)
  for (const id of ['12002', '12004']) {
    const row = data.getByRole('row').filter({ hasText: id })
    await expect(row).toHaveCount(1)
    await expect(row).not.toHaveClass(/highlight-/)
    await expect(row.locator('td[class*="highlight-"]')).toHaveCount(0)
  }
  await expect(data.getByRole('row').filter({ hasText: '12003' })).toHaveCount(0)
})
