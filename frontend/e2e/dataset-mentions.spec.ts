import { createHash, randomUUID } from 'node:crypto'
import { expect, test } from '@playwright/test'

/**
 * 设计思路中的数据集写法：自动对应的直接列出，待确认的由作者勾选数据集，确认结果随草稿保存。
 * 单元只需要数据集名称，不绑定结果表，因此不依赖 RULEHUB_E2E_DATA。
 */
test('待确认的数据集写法可在页面选择并保存', async ({ page, baseURL }) => {
  await page.goto('/api/v1/admin/auth/login?account=primary&returnTo=%2F')
  const { data: { csrfToken, contentScope } } = await (await page.request.get('/api/v1/admin/session')).json()
  const api = '/api/v1/admin/records/' + contentScope
  async function admin(method: string, path: string, data?: object) {
    const response = await page.request.fetch(api + path, {
      method, data, headers: { Origin: baseURL!, 'X-CSRF-Token': csrfToken, 'Idempotency-Key': randomUUID() },
    })
    expect(response.ok(), method + ' ' + path + ' ' + response.status()).toBe(true)
    return (await response.json()).data
  }
  const design = '依据收入趋势说明走势，并结合份额表分析。'
  const logic = [{ ruleId: 'monthly', name: '逐月汇总', type: 'anomaly', weight: 0, enabled: true, instruction: '逐月汇总收入' }]
  const unit = await admin('POST', '/scenes', { config: { name: '数据集写法验收 ' + randomUUID().slice(0, 8), analysisMarkdown: design,
    datasets: [{ datasetId: 'actual', name: '收入实际趋势' }, { datasetId: 'yoy', name: '收入同比趋势' }, { datasetId: 'share', name: '市场份额' }] } })
  const scene = '/scenes/' + unit.code
  try {
    await admin('PUT', scene + '/draft', { draftRevision: unit.draftRevision, config: { ...unit.config, agentLogicRules: logic, ruleOptimization: {
      // 指纹须与草稿一致，否则保存时会作为过期润色移除。
      draftFingerprint: createHash('sha256').update(JSON.stringify({ logic, style: [] })).digest('hex'),
      sourceDesign: design, sourceLogicRules: logic, styleCards: [],
      logicCards: [{ title: '逐月汇总', instruction: '逐月汇总收入', category: 'calculation', sourceRuleIds: ['monthly'] }], changes: [], conflicts: [],
      metrics: [{ id: 'm1', name: '收入走势', instruction: '逐月展示收入', basis: 'field', datasetIds: ['actual'] }],
      datasetMentions: [
        { text: '份额表', datasetIds: ['share'], status: 'mapped', inDesign: true },
        { text: '收入趋势', datasetIds: ['actual', 'yoy'], status: 'unclear', note: '无法确定指实际值还是同比', inDesign: true },
      ] } } })
    await page.goto('/records/' + contentScope + scene + '?tab=rules')
    const panel = page.getByRole('region', { name: '数据集写法', exact: true })
    await expect(panel.getByText('1 项待确认', { exact: true })).toBeVisible()
    await expect(panel.getByText('「份额表」指：市场份额', { exact: true })).toBeVisible()
    await panel.getByRole('button', { name: '选择「收入趋势」对应的数据集', exact: true }).click()
    await expect(panel.getByRole('checkbox', { name: '收入同比趋势', exact: true })).toBeChecked()
    await panel.getByRole('checkbox', { name: '收入同比趋势', exact: true }).uncheck()
    await page.screenshot({ path: test.info().outputPath('choosing.png'), fullPage: true })
    await panel.getByRole('button', { name: '确认对应', exact: true }).click()
    await expect(panel.getByText('「收入趋势」指：收入实际趋势', { exact: true })).toBeVisible()
    await expect(panel.getByText('已确认', { exact: true })).toBeVisible()
    await expect(panel.getByText('1 项待确认', { exact: true })).toHaveCount(0)
    // 确认后自动保存，重新打开仍在。
    await expect.poll(async () => (await admin('GET', scene)).config.ruleOptimization.datasetMentions[1])
      .toEqual({ text: '收入趋势', datasetIds: ['actual'], status: 'confirmed', inDesign: true })
    await page.reload()
    await expect(panel.getByText('「收入趋势」指：收入实际趋势', { exact: true })).toBeVisible()
  } finally {
    await admin('DELETE', scene)
  }
})
