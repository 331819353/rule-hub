import { send } from './chat'
import { expect, test, type Page } from '@playwright/test'

async function session(page: Page, canCreate: boolean, extra: string[] = []) {
  const unexpectedPosts: string[] = []
  await page.route('**/api/v1/admin/**', async route => {
    const path = new URL(route.request().url()).pathname
    if (path.endsWith('/assistant/events')) {expect(Object.keys(route.request().postDataJSON()).sort()).toEqual(['phase','task','tool']); return route.fulfill({json:{data:{}}})}
    if (path.endsWith('/session')) return route.fulfill({ json: { data: { user: {userId:'demo', role:'user'}, contentScope:'demo', csrfToken:'demo', capabilities:[...(canCreate ? ['source.read','source.create'] : ['source.read']), ...extra] } } })
    if (path.endsWith('/assistant/contexts')) return route.fulfill({status:503,json:{error:{code:'UNAVAILABLE',message:'助手不可用'}}})
    if (route.request().method() !== 'GET') unexpectedPosts.push(path)
    return route.fulfill({json:{data:{items:[]}}})
  })
  return unexpectedPosts
}

test('助手不可用时也可请求新建数据源，沿用工作区与类型，不发送原文或自动保存', async ({page}) => {
  const writes = await session(page,true)
  await page.goto('/records/demo/sources')
  const assistant = page.getByRole('button',{name:'智能助手',exact:true})
  await assistant.click()
  await send(page,'帮我新建一个数据源，密码是仅测试占位')
  await expect(page.getByRole('log')).not.toContainText('仅测试占位')
  await send(page,'MySQL');await send(page,'区域工单');await send(page,'确认')
  await expect(page).toHaveURL(/\/records\/demo\/sources\/new$/)
  await expect(page.getByRole('textbox',{name:'数据源名称'})).toHaveValue('区域工单')
  await expect(page.locator('[name="connectorType"]')).toHaveValue('mysql')
  await expect(page.locator('[name="password"]')).toHaveValue('')
  await expect(page.getByLabel('端口',{exact:false}).first()).toHaveValue('3306')
  await page.getByRole('textbox',{name:'数据源名称'}).fill('手工修改')
  await assistant.click(); await send(page,'帮我新建一个数据源')
  await expect(page.getByRole('log')).toContainText('已经在新增数据源页面')
  await expect(page.getByRole('textbox',{name:'数据源名称'})).toHaveValue('手工修改')
  expect(writes).toEqual([])
})

test('等待数据源名称时新建分析单元应切换任务，不把命令作为名称', async ({page}) => {
  const writes = await session(page,true,['scene.read','scene.create'])
  await page.goto('/records/demo/sources')
  await page.getByRole('button',{name:'智能助手',exact:true}).click()
  await send(page,'帮我新建一个 MySQL 数据源')
  await expect(page.getByRole('log')).toContainText('数据源叫什么名字')
  await send(page,'新建分析单元')
  await expect(page.getByRole('log')).not.toContainText('名称为「新建分析单元」')
  await send(page,'确认'); await expect(page).toHaveURL(/\/records\/demo\/scenes\/new$/)
  expect(writes).toEqual([])
})

test('显式命名不切换任务，切换到无权限的任务后确认也不会创建原数据源', async ({page}) => {
  const writes = await session(page,true)
  await page.goto('/sources'); await page.getByRole('button',{name:'智能助手',exact:true}).click()
  await send(page,'帮我新建一个 MySQL 数据源'); await send(page,'就叫「新建分析单元」')
  await expect(page.getByRole('log')).toContainText('名称为「新建分析单元」')
  await send(page,'改为新建一个分析单元'); await expect(page.getByRole('log')).toContainText('没有新建分析单元的权限')
  await send(page,'确认'); await expect(page.getByRole('log')).toContainText('当前没有等待确认的操作')
  await expect(page).toHaveURL(/\/sources$/); expect(writes).toEqual([])
})

test('无新建权限时明确说明且不打开表单', async ({page}) => {
  const writes = await session(page,false)
  await page.goto('/sources'); await page.getByRole('button',{name:'智能助手',exact:true}).click()
  await send(page,'帮我新建一个数据源')
  await expect(page.getByText('当前账号没有新建数据源的权限',{exact:false})).toBeVisible()
  await expect(page.getByRole('button',{name:'打开新增数据源表单'})).toHaveCount(0)
  await expect(page).toHaveURL(/\/sources$/); expect(writes).toEqual([])
})
