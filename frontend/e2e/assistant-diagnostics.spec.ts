import { expect, test, type Page } from '@playwright/test'
import { send } from './chat'

async function failingCatalog(page: Page, status: number) {
  const counts = { reads: 0, posts: 0, recovered: false }
  await page.route('**/api/v1/admin/**', async route => {
    const path = new URL(route.request().url()).pathname
    if (path.endsWith('/assistant/events')) return route.fulfill({json:{data:{}}})
    if (route.request().method() !== 'GET') counts.posts++
    if (path.endsWith('/session')) return route.fulfill({json:{data:{user:{userId:'demo',role:'user'},contentScope:'demo',csrfToken:'demo',capabilities:['source.read']}}})
    if (path.endsWith('/catalog/sources')) {
      counts.reads++
      if (!counts.recovered) return route.fulfill({status,json:{requestId:'req-demo123',error:{code:'CATALOG_FAILURE',message:'private-upstream-detail',details:{token:'secret-test'}}}})
    }
    return route.fulfill({json:{data:{items:[]}}})
  })
  await page.goto('/sources'); await expect(page.getByRole('alert')).toContainText('private-upstream-detail')
  return counts
}

test('会话从可见错误诊断，只在确认后重试一次只读查询',async({page})=>{
  const calls=await failingCatalog(page,503), reads=calls.reads
  await page.getByRole('button',{name:'智能助手',exact:true}).click();await send(page,'这个页面为什么报错？')
  const log=page.getByRole('log');await expect(log).toContainText('读取数据源列表返回 HTTP 503');await expect(log).toContainText('req-demo123')
  await expect(log).not.toContainText('private-upstream-detail');await expect(log).not.toContainText('secret-test');expect(calls.reads).toBe(reads)
  await send(page,'取消');await send(page,'确认');expect(calls.reads).toBe(reads)
  calls.recovered=true;await send(page,'帮我排查这个错误');await send(page,'确认')
  await expect.poll(()=>calls.reads).toBe(reads+1);await expect(page.getByRole('alert')).toHaveCount(0)
  await send(page,'确认');await send(page,'当前页面为什么报错');await expect(log).toContainText('没有可供助手诊断的可见接口错误')
  expect(calls).toMatchObject({reads:reads+1,posts:0})
})

test('过期诊断不能重放请求',async({page})=>{
  const calls=await failingCatalog(page,504)
  await page.getByRole('button',{name:'让助手诊断'}).click();await expect(page.getByRole('log')).toContainText('可重新发起一次只读请求')
  await page.keyboard.press('Escape');calls.recovered=true;await page.getByRole('button',{name:'重试',exact:true}).click();await expect(page.getByRole('alert')).toHaveCount(0)
  const reads=calls.reads;await page.getByRole('button',{name:'智能助手',exact:true}).click();await send(page,'确认')
  await expect(page.getByRole('log')).toContainText('本次未重复发送');expect(calls.reads).toBe(reads)
})

for (const status of [422,503]) test(`连接保存返回 ${status} 时只诊断，不重放写入`,async({page})=>{
  let writes=0
  await page.route('**/api/v1/admin/**',async route=>{
    const path=new URL(route.request().url()).pathname
    if(path.endsWith('/session')) return route.fulfill({json:{data:{user:{userId:'demo',role:'user'},contentScope:'demo',csrfToken:'demo',capabilities:['source.read','source.create']}}})
    if(path.endsWith('/sources') && route.request().method()==='POST'){
      writes++;return route.fulfill({status,json:{requestId:'req-test',error:{code:'SOURCE_ERROR',field:'/baseUrl',message:'synthetic source error'}}})
    }
    return route.fulfill({json:{data:{items:[]}}})
  })
  await page.goto('/sources/new');await page.locator('[name=connectorType]').selectOption('api');await page.locator('[name=name]').fill('测试连接')
  const url=page.locator('[name=baseUrl]');await url.fill('https://example.invalid/api');await page.getByRole('button',{name:'新增数据源',exact:true}).click()
  await expect(page.getByRole('alert')).toBeVisible();await page.getByRole('button',{name:'智能助手',exact:true}).click();await send(page,'帮我排查保存失败的问题')
  await expect(page.getByRole('log')).toContainText('涉及字段：/baseUrl');await expect(page.getByRole('log')).not.toContainText('example.invalid');await send(page,'确认')
  if(status===422) await expect(url).toBeFocused();else await expect(page.getByRole('log')).toContainText('当前没有等待确认的操作')
  expect(writes).toBe(1);await expect(url).toHaveValue('https://example.invalid/api')
})

test('权限错误只解释，不提供自动重试',async({page})=>{
  const calls=await failingCatalog(page,403),reads=calls.reads
  await page.getByRole('button',{name:'智能助手',exact:true}).click();await send(page,'处理当前异常');await expect(page.getByRole('log')).toContainText('当前请求未获授权')
  await send(page,'确认');await expect(page.getByRole('log')).toContainText('当前没有等待确认的操作');expect(calls).toMatchObject({reads,posts:0})
})
