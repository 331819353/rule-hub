import { send } from './chat'
import { expect, test } from '@playwright/test'

test('新建分析单元：项目助手填入空白字段、撤销，不发起保存', async ({ page }) => {
  const mutations: string[] = []
  let writable = true
  await page.route('**/api/v1/admin/**', async route => {
    const url = new URL(route.request().url()).pathname
    if (url.endsWith('/assistant/events')) return route.fulfill({json:{data:{}}})
    if (url.endsWith('/session')) return route.fulfill({ json: { data: { user: { userId: 'demo', role: 'admin' }, contentScope: 'demo', csrfToken: 'demo', capabilities: writable ? ['scene.read','scene.create'] : ['scene.read'] } } })
    if (url.endsWith('/assistant/contexts')) {
      expect(route.request().postDataJSON().page.kind).toBe('project')
      return route.fulfill({ json: { data: { contextId: 'ctx', pageTitle: '项目', quickActions: [] } } })
    }
    if (url.endsWith('/ctx/runs')) {
      const { fill, tools }=route.request().postDataJSON()
      if (!fill) expect(tools).toContain('fill')
      return route.fulfill({ contentType: 'text/event-stream', body: ['started','text','done'].map(event => `event: ${event}\ndata: ${JSON.stringify({contextId:'ctx',runId:'r',delta:'建议如下',intent:fill?'ask':'fill',source:'model',state:'completed',proposal:{name:'月度工单',description:'按月统计工单量'}})}\n\n`).join('') })
    }
    if (route.request().method() !== 'GET') mutations.push(url)
    return route.fulfill({ json: {data:{items:[]}} })
  })
  await page.goto('/scenes/new')
  await page.getByRole('button',{name:'智能助手',exact:true}).click()
  await send(page,'想给这个草稿换个更贴切的叫法，体现每月的工单总量')
  await expect(page.getByRole('log')).toContainText('月度工单')
  await send(page,'确认')
  const name = page.getByRole('textbox',{name:'名称',exact:true})
  await expect(name).toHaveValue('月度工单')
  await send(page,'撤销')
  await expect(name).toHaveValue('')
  await send(page,'帮我填充名称');await expect(page.getByRole('log').locator('article').last()).toContainText('回复“确认”');writable=false
  await send(page,'确认');await expect(page.getByRole('log')).toContainText('已无创建权限');await expect(name).toHaveValue('')
  expect(mutations).toEqual([])
})
