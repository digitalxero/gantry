import { test as base, expect, type Page } from '@playwright/test'
import { resolve } from 'node:path'
import { pathToFileURL } from 'node:url'
import type { Fleet } from '../prototype/model.ts'

const test = base.extend<{ noErrors: void }>({
  noErrors: [
    async ({ page }, use) => {
      const issues: string[] = []
      page.on('pageerror', (error) => issues.push(error.message))
      page.on('console', (msg) => {
        if (msg.type() === 'error') issues.push(msg.text())
      })
      page.on('request', (req) => {
        if (/^https?:/.test(req.url())) issues.push(req.url())
      })
      await use()
      expect(issues).toEqual([])
    },
    { auto: true },
  ],
})

const website = pathToFileURL(resolve('dist/gantry.html')).href
const button = (p: Page, name: string) => p.getByRole('button', { name, exact: true })
async function state(p: Page): Promise<Fleet> {
  await p.waitForFunction(() => localStorage.getItem('gantry.sandbox.2') !== null)
  return p.evaluate(() => JSON.parse(localStorage.getItem('gantry.sandbox.2')!))
}
const scrollWidth = (p: Page) => p.locator('.stage').evaluate((el) => el.scrollWidth - el.clientWidth)

export { test, expect, button, website, state, scrollWidth }
