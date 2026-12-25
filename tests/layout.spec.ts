import { expect, test } from '@playwright/test'
import { AxeBuilder } from '@axe-core/playwright'
import { resolve } from 'node:path'
import { pathToFileURL } from 'node:url'

const source = pathToFileURL(resolve('dist/gantry.html')).href
const paths = [
  'home',
  'guide',
  'overview',
  'clusters',
  'targets/tracking?sample=shipping&label=project=lab&label=cluster_type=worker&group=project',
  'cluster/staging-us',
  'upgrade/staging-us',
  'apps',
  'app/staging-us/checkout-api',
  'deliveries',
  'access',
  'reliability',
  'audit',
]
const brands = ['yard', 'beacon', 'relay', 'draft']
for (const brand of brands) {
  test(brand + ' keeps every page inside the viewport', async ({ page }) => {
    const failures: string[] = []
    for (const path of paths) {
      await page.goto(source + '#/' + brand + '/' + path)
      await page.locator('h1').first().waitFor()
      await page.evaluate(() => document.fonts.ready)
      for (const width of [320, 390, 712, 820, 1024, 1440]) {
        await page.setViewportSize({ width, height: 900 })
        const result = await page.evaluate(() => {
          const main = document.querySelector('.stage')!
          const changed = [
            main,
            ...document.querySelectorAll(
              '.design-dock, .panel, .app-rows, .delivery-list, .review-controls, .map-detail, .cluster-grid',
            ),
          ]
          return changed
            .filter((e) => e.scrollWidth > e.clientWidth + 1)
            .map((e) => e.className + ' +' + (e.scrollWidth - e.clientWidth))
        })
        if (result.length) failures.push(`${path} @ ${width} / ${result.join(', ')}`)
      }
    }
    expect(failures).toEqual([])
  })

  test(brand + ' mobile navigation, comparison and keyboard dismissal', async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 })
    await page.goto(source + '#/' + brand + '/home')
    await page.getByLabel('Toggle site menu').click()
    await page.getByRole('button', { name: 'Docs', exact: true }).click()
    await page.getByLabel('Admin console').click()
    await page.getByLabel('Open console navigation').click()
    await page.getByRole('button', { name: 'Upgrades', exact: true }).click()
    await page.getByRole('button', { name: 'Pin both variables' }).click()
    await page.getByRole('button', { name: 'Upgrade 1 cluster' }).click()
    await page.getByRole('button', { name: 'Upgrade staging-us' }).click()
    await expect(page.locator('h1')).toHaveText('Controller upgraded')
    await page.getByLabel('Compare designs').click()
    await expect(page.locator('dialog .concept')).toHaveCount(4)
    await expect(page.getByRole('dialog')).toBeVisible()
    await page.keyboard.press('Escape')
    await page.getByLabel('Hide design switcher').click()
    await page.getByLabel('Show design switcher').click()
    await page.getByLabel('Compare designs').click()
    await page.locator('.concept.relay').getByRole('button', { name: 'Website' }).click()
    await expect(page.locator('h1')).toHaveText('You push. We ship.')
  })

  test(brand + ' automated accessibility check of main journeys', async ({ page }) => {
    const failures: string[] = []
    for (const path of [
      'home',
      'overview',
      'clusters?label=environment=dev',
      'apps',
      'targets/tracking?sample=shipping&label=project=lab&label=cluster_type=worker',
      'upgrade/staging-us',
      'access',
    ]) {
      await page.goto(source + '#/' + brand + '/' + path)
      await page.locator('h1').first().waitFor()
      await page.evaluate(() => document.fonts.ready)
      const results = await new AxeBuilder({ page })
        .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
        .analyze()
      for (const v of results.violations) {
        for (const n of v.nodes.slice(0, 3))
          failures.push(`${path} / ${v.id}: ${n.target.join(',')} ${n.failureSummary}`)
      }
    }
    expect(failures).toEqual([])
  })
}

test('the embedded version works in an offline, storage-free sandbox', async ({ page }) => {
  await page.setViewportSize({ width: 728, height: 931 })
  const html = await (await import('node:fs/promises')).readFile(resolve('dist/inline.html'), 'utf8')
  await page.setContent('<iframe title="demo" width="712" height="915" sandbox="allow-scripts"></iframe>')
  await page.locator('iframe').evaluate((f, h) => {
    ;(f as HTMLIFrameElement).srcdoc = h
  }, html)
  const frame = page.frameLocator('iframe')
  await expect(frame.locator('h1')).toHaveText('Clusters')
  await expect(frame.locator('.cluster-item')).toHaveCount(3)
  await frame.getByRole('button', { name: 'Deploy checkout-api', exact: true }).click()
  await frame.getByRole('button', { name: 'Deploy to 3 clusters' }).click()
  await expect(frame.getByRole('dialog')).toContainText('3 delivered')
  await frame.getByRole('button', { name: 'Close', exact: true }).click()
  await expect(frame.locator('.same-revision')).toHaveCount(1)
  await frame.getByRole('button', { name: 'Map', exact: true }).click()
  await expect(frame.locator('h1')).toHaveText('Fleet map')
  await expect(frame.locator('.map-node')).toHaveCount(3)
  await frame.getByRole('button', { name: 'Preview upgrade' }).click()
  await expect(frame.getByRole('button', { name: 'Pin both variables' })).toBeVisible()
})
