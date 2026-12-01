import { expect, test } from '@playwright/test'
import { send } from './chat'

for (const viewport of [{width:1280,height:800},{width:390,height:720}]) {
  test(`聊天窗口 ${viewport.width}px：长对话只滚动消息区`, async ({page}, info) => {
    await page.setViewportSize(viewport)
    await page.route('**/api/v1/admin/**',route=>route.fulfill({json:{data:route.request().url().endsWith('/session') ? {user:{userId:'demo',role:'user'},contentScope:'demo',csrfToken:'demo',capabilities:['source.read','source.create']} : {items:[]}}}))
    await page.goto('/sources');await page.getByRole('button',{name:'智能助手',exact:true}).click()
    const dialog=page.getByRole('dialog',{name:'智能助手'}),log=dialog.getByRole('log'),input=dialog.getByRole('textbox')
    await expect(dialog.getByRole('heading',{name:'今天想处理什么？'})).toBeVisible()
    await dialog.screenshot({path:info.outputPath('welcome.png')})
    const initial=await input.boundingBox()
    for(const line of ['帮我新建一个数据源','MySQL','区域工单','取消','帮我新建一个 MySQL 数据源'])await send(page,line)
    await expect(log).toContainText('数据源叫什么名字')
    await expect.poll(()=>log.evaluate(el=>el.scrollHeight>el.clientHeight && el.scrollTop>0)).toBe(true)
    const box=await dialog.boundingBox(),final=await input.boundingBox()
    expect(box!.x).toBeGreaterThanOrEqual(0);expect(box!.x+box!.width).toBeLessThanOrEqual(viewport.width)
    expect(box!.y+box!.height).toBeLessThanOrEqual(viewport.height);expect(Math.abs(initial!.y-final!.y)).toBeLessThan(2)
    await dialog.screenshot({path:info.outputPath('conversation.png')})
    await page.keyboard.press('Escape');await expect(dialog).toHaveCount(0)
  })
}
