import { chromium } from '@playwright/test'
import { pathToFileURL } from 'node:url'
import { resolve } from 'node:path'
import { mkdir } from 'node:fs/promises'

const routes = (process.argv[2] || 'yard/home,beacon/home,relay/home,draft/home').split(',')
const sizes = (process.argv[3] || '1440x900,390x844').split(',')
const root = pathToFileURL(resolve('dist/gantry.html')).toString()
await mkdir('test-results/study', { recursive: true })
const browser = await chromium.launch()
try {
  for (const size of sizes) {
    const [width, height] = size.split('x').map(Number)
    const page = await browser.newPage({ viewport: { width, height }, reducedMotion: 'reduce' })
    page.on('pageerror', (e) => console.error(e))
    page.on('console', (m) => {
      if (m.type() === 'error') console.error(m.text())
    })
    for (const route of routes) {
      await page.goto(root + '#/' + route)
      await page.waitForFunction(
        (brand) => document.querySelector('.experience')?.classList.contains(brand),
        route.split('/')[0],
      )
      await page.evaluate(async () => {
        await document.fonts.ready
        await Promise.all([...document.images].map((i) => i.decode()))
      })
      const file = `test-results/study/${route.replaceAll('/', '-')}-${width}.png`
      await page.screenshot({ path: file, fullPage: !!process.env.FULL })
      console.log(
        file,
        await page.evaluate(() => [
          document.documentElement.scrollWidth,
          document.documentElement.scrollHeight,
        ]),
      )
    }
    await page.close()
  }
} finally {
  await browser.close()
}
