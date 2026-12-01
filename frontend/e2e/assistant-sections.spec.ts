import { send } from './chat'
import { expect, test } from '@playwright/test'

test('主题助手只匹配当前规则版本，重名需要确认，并保留章节顺序', async ({ page }) => {
  const writes: string[] = []
  const units = [{code:'sales',name:'销售'}, {code:'stock_a',name:'库存'}, {code:'stock_b',name:'库存'}]
  await page.route('**/api/v1/admin/**', async route => {
    const path = new URL(route.request().url()).pathname
    const data = (value:unknown) => route.fulfill({json:{data:value}})
    if (path.endsWith('/session')) return data({user:{userId:'demo',role:'admin'},contentScope:'demo',csrfToken:'demo',capabilities:['topic.read','topic.create','scene.read']})
    if (path.endsWith('/assistant/contexts')) return data({contextId:'ctx',quickActions:[]})
    if (path.endsWith('/ctx/runs')) {
      expect(route.request().postDataJSON().topicPlan).toBe(true)
      return route.fulfill({contentType:'text/event-stream',body:['started','text','done'].map(e=>`event: ${e}\ndata: ${JSON.stringify({contextId:'ctx',runId:'r',state:'completed',source:'model',delta:'请确认',unitHints:['销售','库存']})}\n\n`).join('')})
    }
    // The topic editor previews unsaved edits via a read-only POST.
    if (path.endsWith('/topics/effect-preview')) return data({sections:[]})
    if (path.endsWith('/assistant/events')) return data({})
    if (route.request().method()!=='GET') writes.push(path)
    if (path.endsWith('/rule-configurations')) return data({items:units.map(u=>({...u,currentVersion:2}))})
    const unit=units.find(u=>path.endsWith('/'+u.code+'/versions'))
    return data({items:unit ? [{version:1,status:'retired',config:{name:unit.name}},{version:2,status:'current',config:{name:unit.name}}] : []})
  })
  await page.goto('/topics/new')
  await page.getByRole('button',{name:'智能助手',exact:true}).click()
  await send(page,'先销售，再库存')
  await expect(page.getByRole('log')).toContainText('请选择第 2 章')
  await send(page,'stock_b');await send(page,'确认')
  await expect(page.getByRole('log')).toContainText('已填入当前表单')
  await page.keyboard.press('Escape')
  await page.getByRole('link',{name:'单元配置',exact:true}).click()
  const list=page.getByRole('list',{name:'已添加的分析单元'})
  await expect(list.getByRole('heading',{level:3})).toHaveText(['销售','库存'])
  await expect(list.getByRole('combobox',{name:'库存的引用版本'})).toHaveValue('2')
  await page.getByRole('button',{name:'撤销上次助手填充'}).click()
  await expect(list).toHaveCount(0)
  expect(writes).toEqual([])
})
