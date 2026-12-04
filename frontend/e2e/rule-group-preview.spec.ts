import { randomUUID } from 'node:crypto'
import { expect, test } from '@playwright/test'

// Check the actual API and both tabs against the same authorized source sample.
// The built-in daily table contains repeated areas and a numeric ticket measure.
test('分组规则在数据、结论和发布计划中使用相同的分组口径', async ({ page, baseURL }) => {
  await page.request.get('/api/v1/admin/auth/login?account=primary&returnTo=%2Fapi%2Fv1%2Fadmin%2Fsession')
  const { data: session } = await (await page.request.get('/api/v1/admin/session')).json()
  const base = '/api/v1/admin/records/' + session.contentScope
  // Send real draft and publication requests with the editor's session.
  async function admin(method: string, path: string, data?: object) {
    const res = await page.request.fetch(base + path, {
      method, data, headers: { Origin: baseURL!, 'X-CSRF-Token': session.csrfToken, 'Idempotency-Key': randomUUID() },
    })
    const result = await res.json()
    expect(res.ok(), path + ' ' + JSON.stringify(result.error)).toBe(true)
    return result.data
  }
  const unit = await admin('POST', '/scenes', { config: { name: '分组数据验收', datasets: [{
    datasetId: 'daily', sourceId: 'src_ticket_daily', tableId: 'tbl_ticket_daily', name: '工单样本',
  }] } })
  const publish = (revision: number) => ({ draftRevision: revision, expectedCurrentVersion: null, changeNote: '核对授权样本的分组与合计' })
  await admin('POST', '/scenes/' + unit.code + '/publish', publish(unit.draftRevision))
  const path = '/rule-configurations/' + unit.code
  const draft = await admin('PUT', path + '/draft', { draftRevision: 0, config: {
    analysisUnitCode: unit.code, analysisUnitVersion: 1, agentLogicRules: [{
      ruleId: 'by_area', name: '分地区工单数', type: 'anomaly', enabled: true, instruction: '按 area 分組，統計各個分組的所有指標情況',
    }],
  } })
  const preview = path + '/rule-application-preview'
  const raw = await admin('POST', '/scenes/' + unit.code + '/rule-application-preview', { draftRevision: unit.draftRevision, datasetId: 'daily', drafts: { logic: [], style: [] }, sampleOnly: true })
  const expected = new Map<string, { count: number; total: number }>()
  for (const { data } of raw.sample.rows) {
    const area = String(data.area)
    const group = expected.get(area) ?? { count: 0, total: 0 }
    group.count++
    group.total += Number(data.ticketCount)
    expected.set(area, group)
  }
  expect(expected.size).toBeGreaterThan(1)
  expect(raw.sampleCount).toBeGreaterThan(expected.size)
  await page.route('**' + path + '/rule-optimization', route => route.fulfill({ json: { data: { fallback: { mode: 'original-drafts' } } } }))
  await page.goto('/records/' + session.contentScope + path)
  await page.getByRole('button', { name: '开始预览', exact: true }).click()
  await expect(page.getByText('规则仍待润色，暂无可展示的结论。')).toBeVisible()
  await expect(page.getByRole('region', { name: '规则预览数据' })).toHaveCount(0)
  const checked = await admin('POST', path + '/execution-plan', {})
  expect(checked.datasets[0]).toMatchObject({ datasetId: 'daily', contract: 'group-aggregates-v1', group: {
    keys: [{ field: 'area' }], metrics: [{ field: 'ticketCount', op: 'sum' }],
  } })
  await admin('POST', path + '/publish', publish(draft.draftRevision))
  const stored = await admin('GET', path + '/published-rule-preview?version=1')
  expect(stored.cards[0].card?.preview?.html).toContain('共 ' + expected.size + ' 组')
})
