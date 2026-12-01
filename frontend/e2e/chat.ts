import type { Page } from '@playwright/test'
export async function send(page:Page,text:string) {
  const box=page.getByRole('textbox',{name:/项目问题或填表要求/})
  await box.fill(text);await page.getByRole('button',{name:'发送',exact:true}).click()
}
