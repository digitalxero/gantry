import { chromium, expect } from '@playwright/test'
import { AxeBuilder } from '@axe-core/playwright'
import assert from 'node:assert/strict'
import { readdir, mkdir } from 'node:fs/promises'
import { testSiteAnalytics } from './test-site-analytics.mjs'

const browser = await chromium.launch()
const host = 'https://gantry.example.test/'
const pages = await readdir('dist/pages')
const shots = 'test-results/site'
await mkdir(shots, { recursive: true })
try {
  await testSiteAnalytics(browser)
  const context = await browser.newContext({
    viewport: { width: 1440, height: 990 },
    reducedMotion: 'reduce',
  })
  await context.grantPermissions(['clipboard-read', 'clipboard-write'])
  const page = await context.newPage()
  const errors = []
  const fragments = new Map(),
    targets = []
  page.on('pageerror', (e) => errors.push(e.message))
  await page.route('**/*', (r) => {
    const path = r.request().url().slice(host.length)
    if (!r.request().url().startsWith(host) || !pages.includes(path)) {
      errors.push('Unexpected asset request ' + r.request().url())
      return r.abort()
    }
    return r.fulfill({ path: 'dist/pages/' + path })
  })
  for (const file of pages.filter((name) => name.endsWith('.html') && name !== 'demo.html')) {
    await page.goto(host + file)
    await page.evaluate(() => document.fonts.ready)
    fragments.set(file, new Set(await page.locator('[id]').evaluateAll((nodes) => nodes.map((n) => n.id))))
    for (const href of await page.locator('a').evaluateAll((nodes) => nodes.map((n) => n.href))) {
      if (href.startsWith(host)) {
        const [path, fragment] = href.slice(host.length).split('#')
        assert.ok(pages.includes(path), file + ' contains broken link ' + href)
        if (fragment && !fragment.startsWith('/')) targets.push({ file, path, fragment })
      } else assert.ok(href.startsWith('https://') || href.startsWith('http://127.0.0.1'), href)
    }
    {
      const report = await new AxeBuilder({ page })
        .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
        .analyze()
      errors.push(
        ...report.violations.map((v) => file + ' ' + v.id + ' ' + v.nodes.map((n) => n.target).join(', ')),
      )
    }
    for (const width of [1440, 390, 320]) {
      await page.setViewportSize({ width, height: width === 1440 ? 990 : 850 })
      assert.ok(
        await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1),
        file + ' overflow at ' + width,
      )
      if (file === 'index.html' || file === 'packages.html')
        await page.screenshot({ path: shots + '/' + file + '-' + width + '.png' })
    }
    if (file === 'index.html') {
      for (const [system, arch] of [
        ['darwin', 'arm64'],
        ['windows', 'amd64'],
        ['linux', 'amd64'],
        ['linux', 'arm64'],
      ]) {
        await page.selectOption('#system', system)
        if (system !== 'windows') await page.selectOption('#arch', arch)
        const name = 'gantry-' + system + '-' + arch + (system === 'windows' ? '.exe' : '')
        const link = await page.locator('#binary').getAttribute('href')
        assert.ok(link.endsWith('/' + name), link)
        await expect(page.locator('#checksum')).toHaveAttribute('href', link + '.sha256')
      }
      await page.getByRole('button', { name: 'Copy Docker command' }).click()
      assert.match(
        await page.evaluate(() => navigator.clipboard.readText()),
        /^docker pull registry.gitlab.com\/digitalxero\/gantry:v\d+\.\d+\.\d+$/,
      )
    }
    await page.setViewportSize({ width: 1440, height: 990 })
  }
  for (const { file, path, fragment } of targets) {
    if (!fragments.get(path)?.has(fragment)) errors.push(file + ' missing ' + path + '#' + fragment)
  }
  await page.goto(host + 'index.html')
  await page.getByRole('link', { name: 'Explore the demo' }).click()
  await page.waitForURL(/demo\.html#\/beacon\/clusters/)
  await expect(page.getByRole('heading', { name: 'Clusters', exact: true })).toBeVisible()
  assert.deepEqual(errors, [])
  console.log(
    'All guide links, platform choices, copy, demo launch, desktop, phone and accessibility checks passed',
  )
} finally {
  await browser.close()
}
