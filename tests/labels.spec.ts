import { resolve } from 'node:path'
import { pathToFileURL } from 'node:url'
import { AxeBuilder } from '@axe-core/playwright'
import type { Page } from '@playwright/test'
import { test, expect, website, button, state, scrollWidth } from './browser.ts'
import { releases } from '../prototype/model.ts'

const admin = pathToFileURL(resolve('dist/console.html')).href
const dev = admin + '#/beacon/clusters?label=environment=dev'
const field = (page: Page) => page.getByRole('combobox', { name: /^Filter .+ by label$/ })
async function add(page: Page, text: string) {
  await field(page).fill(text)
  await field(page).press('Enter')
}
const option = (page: Page, name: string) =>
  page
    .getByRole('option', { name: new RegExp('^' + name.replace('=', String.raw`\s*=\s*`) + '(?:\\s|$)') })
    .and(page.locator('.suggestions button'))
const clusterNames = (page: Page) => page.locator('.cluster-main strong')
const demoIds = ['dev-0', 'dev-1', 'dev-2']

test('Beacon opens first and group actions can deploy one app across all dev clusters', async ({ page }) => {
  await page.goto(website)
  await expect(page.locator('h1')).toHaveText('Every cluster in sight.')
  await page.goto(admin)
  const original = await state(page)
  await expect(page.locator('h1')).toHaveText('Clusters')
  await expect(page.locator('.label-group')).toHaveCount(4)
  await expect(page.getByLabel('Group by label')).toHaveValue('environment')
  await button(page, 'Deploy app to environment=dev').click()
  const dialog = page.getByRole('dialog')
  await expect(dialog.locator('.deploy-cluster strong')).toHaveText(demoIds)
  await dialog.getByRole('combobox', { name: 'Application', exact: true }).selectOption('billing-worker')
  const sha = releases['billing-worker'][1].sha
  await dialog.getByLabel('Git revision').selectOption(sha)
  await dialog.getByText('6 clusters excluded').click()
  await expect(dialog.locator('.excluded-targets')).toContainText('prod-us-east')
  await button(page, 'Deploy to 3 clusters').click()
  await expect(dialog).toContainText('3 delivered · 0 queued · 6 unchanged')
  const after = await state(page)
  for (const c of original.clusters) {
    const updated = after.clusters.find((next) => next.id === c.id)
    expect(updated).toEqual(
      demoIds.includes(c.id) ? { ...c, revisions: { ...c.revisions, 'billing-worker': sha } } : c,
    )
  }
  await button(page, 'View application').click()
  await expect(page.locator('.all-apps button')).toHaveCount(3)
  await expect(page.locator('.app-rows code')).toHaveText([sha, sha, sha])
  await expect(button(page, 'Remove environment=dev')).toBeVisible()
  await button(page, 'Deliveries').click()
  await expect(page.locator('.delivery-list button').first()).toContainText(sha)
  await page.locator('.delivery-list button').first().click()
  await expect(dialog).toContainText('Application deployment #1625')
  await page.keyboard.press('Escape')
  await button(page, 'Audit log').click()
  await expect(page.locator('.audit-list article').first()).toContainText('environment=dev')
  await expect(page.locator('.audit-list')).not.toContainText('prod-us-east')
})

test('keyboard and pointer chips intersect across clusters, apps, map, deliveries and browser history', async ({
  page,
}) => {
  await page.goto(admin)
  await field(page).click()
  await option(page, 'environment').click()
  await expect(field(page)).toHaveValue('environment=')
  await expect(option(page, 'environment=dev')).toContainText('3 clusters')
  await option(page, 'environment=dev').click()
  await expect(clusterNames(page)).toHaveText(demoIds)
  await field(page).fill('team=')
  await expect(option(page, 'team=shipping')).toContainText('2 clusters')
  await field(page).press('ArrowDown')
  await field(page).press('Enter')
  await expect(clusterNames(page)).toHaveText(['dev-0', 'dev-1'])
  await add(page, 'team=shipping')
  await expect(page.locator('.filter-chip')).toHaveCount(2)
  await page.getByLabel('Group by label').selectOption('provider')
  await expect(page.locator('.label-group')).toHaveCount(2)
  await button(page, 'Applications').click()
  await expect(page.locator('.all-apps button')).toHaveCount(8)
  await expect(page.getByRole('combobox', { name: 'Filter applications by cluster' })).toHaveCount(0)
  await expect(page.getByLabel('Group by label')).toHaveValue('provider')
  await add(page, 'cluster=dev-0')
  await expect(page.locator('.all-apps button')).toHaveCount(4)
  await add(page, 'cluster=dev-1')
  await expect(page.locator('.chip-or')).toHaveCount(1)
  await expect(page.locator('.all-apps button')).toHaveCount(8)
  await field(page).press('Backspace')
  await expect(page.locator('.all-apps button')).toHaveCount(4)
  await page.reload()
  await expect(page.locator('.app-target')).toHaveText(Array(4).fill('dev-0'))
  await button(page, 'Fleet map').click()
  await expect(page.locator('.map-node')).toHaveCount(1)
  await expect(page.locator('.map-detail h2')).toHaveText('dev-0')
  await button(page, 'Remove cluster=dev-0').click()
  await expect(page.locator('.map-node')).toHaveCount(2)
  await button(page, 'Deliveries').click()
  await expect(page.locator('.delivery-list button')).toHaveCount(2)
  await button(page, 'Clear all filters').click()
  await expect(page.locator('.delivery-list button')).toHaveCount(9)
  await page.goBack()
  await expect(page.locator('.map-node')).toHaveCount(2)
  await page.goBack()
  await expect(page.locator('.app-target')).toHaveText(Array(4).fill('dev-0'))
  await page.goBack()
  await expect(clusterNames(page)).toHaveText(['dev-0', 'dev-1'])
})

test('editable labels create real groups, persist and update application membership without a push', async ({
  page,
}) => {
  await page.goto(admin)
  const before = await state(page)
  await button(page, 'Edit labels for dev-2').click()
  await page.getByLabel('Label value 2').fill('shipping')
  await button(page, 'Add label').click()
  await page.getByLabel('Label key 3').fill('cluster')
  await page.getByLabel('Label value 3').fill('lab')
  await expect(button(page, 'Save labels')).toBeDisabled()
  await expect(page.getByRole('alert')).toContainText('set by Gantry')
  await page.getByLabel('Label key 3').fill('team')
  await expect(button(page, 'Save labels')).toBeDisabled()
  await page.getByLabel('Label key 3').fill('ops.example.com/ring')
  await button(page, 'Save labels').click()
  await expect(page.getByRole('dialog')).toHaveCount(0)
  expect((await state(page)).deliveries).toEqual(before.deliveries)
  await add(page, 'environment = dev, team=shipping')
  await expect(clusterNames(page)).toHaveText(demoIds)
  await page.getByLabel('Group by label').selectOption('ops.example.com/ring')
  await expect(page.locator('.label-group')).toHaveCount(2)
  await expect(page.locator('summary')).toContainText([
    'ops.example.com/ring=lab',
    'No ops.example.com/ring label',
  ])
  await page.reload()
  await button(page, 'Filter to ops.example.com/ring=lab').click()
  await expect(clusterNames(page)).toHaveText(['dev-2'])
  await button(page, 'Applications').click()
  await expect(page.locator('.app-target')).toHaveText(Array(4).fill('dev-2'))
  await button(page, 'Clusters').click()
  await button(page, 'Edit labels for dev-2').click()
  await button(page, 'Delete label ops.example.com/ring').click()
  await button(page, 'Save labels').click()
  await expect(page.locator('.empty')).toContainText('No clusters')
  await expect(button(page, 'Deploy app')).toBeDisabled()
  await button(page, 'Clear filters').click()
  await expect(clusterNames(page)).toHaveCount(9)
  await expect(page.locator('summary')).toHaveCount(1)
})

test('an empty selection, unfinished filters, viewer roles and production all guard application writes', async ({
  page,
}) => {
  await page.goto(admin)
  const original = await state(page)
  await button(page, 'Deploy app').click()
  const dialog = page.getByRole('dialog')
  await expect(dialog.getByRole('button', { name: 'Deploy app', exact: true })).toBeDisabled()
  await button(page, 'Target environment=dev').click()
  const filter = dialog.getByRole('combobox', { name: 'Filter deployment targets' })
  await filter.fill('team=')
  await expect(button(page, 'Deploy to 3 clusters')).toBeDisabled()
  await option(page, 'team=shipping').click()
  await expect(button(page, 'Deploy to 2 clusters')).toBeEnabled()
  await dialog.getByRole('button', { name: 'Remove environment=dev' }).click()
  await expect(dialog.locator('.deploy-cluster strong')).toHaveText([
    'prod-us-east',
    'staging-us',
    'dev-0',
    'dev-1',
  ])
  const approval = dialog.getByPlaceholder('production')
  await expect(button(page, 'Deploy to 4 clusters')).toBeDisabled()
  await approval.fill('production')
  await expect(button(page, 'Deploy to 4 clusters')).toBeEnabled()
  await dialog.getByLabel('Git revision').selectOption(releases['checkout-api'][1].sha)
  await expect(approval).toHaveValue('')
  await button(page, 'Cancel').click()
  expect((await state(page)).clusters).toEqual(original.clusters)
  await button(page, 'Access').click()
  await button(page, 'Switch identity').click()
  await page.getByLabel('Demo identity').selectOption('release')
  await button(page, 'Entra ID · OIDC').click()
  await button(page, 'Clusters').click()
  await expect(page.getByTitle('Edit labels for dev-2')).toHaveCount(0)
  await add(page, 'team=shipping')
  await button(page, 'Deploy app').click()
  await expect(button(page, 'Deployment blocked')).toBeDisabled()
  await expect(dialog.getByRole('alert')).toContainText('1 cluster')
  await expect(dialog.getByText('Denied')).toHaveCount(1)
  await filter.fill('environment=dev')
  await filter.press('Enter')
  await button(page, 'Deploy to 2 clusters').click()
  await expect(dialog).toContainText('2 delivered · 0 queued · 7 unchanged')
  expect((await state(page)).clusters.filter((c) => c.group === 'Production')).toEqual(
    original.clusters.filter((c) => c.group === 'Production'),
  )
})

test('a paused member queues the shared revision, then catches up without redeploying peers', async ({
  page,
}) => {
  await page.goto(dev)
  await page.getByTitle('Inspect dev-1').click()
  await button(page, 'Pause delivery').click()
  await page
    .getByRole('navigation', { name: 'Console navigation' })
    .getByRole('button', { name: 'Clusters' })
    .click()
  await button(page, 'Deploy checkout-api').click()
  await expect(page.getByRole('dialog')).toContainText('Paused controllers')
  await button(page, 'Deploy to 3 clusters').click()
  await expect(page.getByRole('dialog')).toContainText('2 delivered · 1 queued · 6 unchanged')
  await button(page, 'Close').click()
  await expect(page.locator('.pending-commit')).toHaveCount(1)
  await button(page, 'Deploy checkout-api').click()
  await expect(button(page, 'No changes')).toBeDisabled()
  await expect(page.getByRole('dialog')).toContainText('Already queued')
  await button(page, 'Close').click()
  const before = await state(page)
  await page.getByTitle('Inspect dev-1').click()
  await button(page, 'Resume and deliver 1').click()
  await page
    .getByRole('navigation', { name: 'Console navigation' })
    .getByRole('button', { name: 'Clusters' })
    .click()
  await expect(page.locator('.same-revision .commit-cell code')).toHaveText(
    Array(3).fill(releases['checkout-api'][0].sha),
  )
  const after = await state(page)
  expect(after.clusters.filter((c) => c.id !== 'dev-1')).toEqual(
    before.clusters.filter((c) => c.id !== 'dev-1'),
  )
  expect(after.deliveries).toHaveLength(before.deliveries.length)
})

test('text and drift filters never expand to other application destinations', async ({ page }) => {
  await page.goto(dev)
  await field(page).fill('Tokyo')
  await field(page).press('Tab')
  await expect(clusterNames(page)).toHaveText(['dev-0'])
  await button(page, 'Deploy app').click()
  const dialog = page.getByRole('dialog')
  await expect(dialog.locator('.deploy-cluster strong')).toHaveText(['dev-0'])
  await button(page, 'Cancel').click()
  await button(page, 'Clear all filters').click()
  await button(page, 'Applications').click()
  await button(page, 'Drift only').click()
  await button(page, 'Deploy app').click()
  await expect(dialog.getByRole('combobox', { name: 'Application', exact: true })).toHaveValue('storefront')
  await expect(dialog.locator('.deploy-cluster strong')).toHaveText(['dev-south'])
  await button(page, 'Cancel').click()
  await button(page, 'Drift only').click()
  await field(page).fill('f55b810')
  await field(page).press('Tab')
  await button(page, 'Deploy app to environment=dev').click()
  await expect(dialog.locator('.deploy-cluster strong')).toHaveText(['dev-0'])
  await button(page, 'Deploy to 1 cluster').click()
  await expect(dialog).toContainText('1 delivered')
  await button(page, 'Close').click()
  await expect(page.locator('.all-apps button').filter({ hasText: 'dev-0' })).toHaveCount(0)
})

test('the label menu, editor and batch review pass automated accessibility checks', async ({ page }) => {
  await page.goto(dev)
  async function check() {
    const result = await new AxeBuilder({ page })
      .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
      .analyze()
    expect(result.violations.flatMap((v) => v.nodes.map((n) => [v.id, n.target, n.failureSummary]))).toEqual(
      [],
    )
  }
  await field(page).click()
  await check()
  await field(page).press('Escape')
  await button(page, 'Edit labels for dev-1').click()
  await check()
  await button(page, 'Cancel').click()
  await button(page, 'Deploy app').click()
  await check()
  await button(page, 'Deploy to 3 clusters').click()
  await check()
})

for (const width of [320, 390, 712, 1024, 1440]) {
  test('multi-label review and deployment at ' + width + ' px', async ({ page }) => {
    await page.setViewportSize({ width, height: width < 400 ? 720 : 896 })
    await page.goto(dev)
    await button(page, 'Filter by team=shipping on dev-1').click()
    await expect(clusterNames(page)).toHaveText(demoIds.slice(0, 2))
    expect(await scrollWidth(page)).toBe(0)
    await button(page, 'Deploy gateway').click()
    const dialog = page.getByRole('dialog')
    await expect(dialog.locator('.deploy-cluster strong')).toHaveText(demoIds.slice(0, 2))
    await dialog.getByRole('button', { name: 'Remove team=shipping' }).click()
    await expect(dialog.locator('.deploy-cluster strong')).toHaveText(demoIds)
    expect(await dialog.evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0)
    await button(page, 'Deploy to 3 clusters').click()
    await expect(dialog).toContainText('3 delivered')
    expect(await dialog.evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0)
    await button(page, 'View application').click()
    await expect(page.locator('.app-rows code')).toHaveText(Array(3).fill(releases.gateway[0].sha))
    expect(await scrollWidth(page)).toBe(0)
  })
}

test('paste, blur and uncommitted expressions keep pending label scope visible before review', async ({
  page,
}) => {
  await page.goto(admin)
  const search = field(page)
  await search.fill('environment=')
  await expect(button(page, 'Deploy app')).toBeDisabled()
  await search.press('Escape')
  await expect(clusterNames(page)).toHaveCount(9)
  await search.fill('environment=dev')
  await expect(clusterNames(page)).toHaveText(demoIds)
  await button(page, 'Deploy app').click()
  await expect(page.locator('dialog .deploy-cluster strong')).toHaveText(demoIds)
  await button(page, 'Cancel').click()
  await button(page, 'Clear all filters').click()
  await search.focus()
  await search.evaluate((el) => {
    const data = new DataTransfer()
    data.setData('text/plain', 'environment=dev\nteam=shipping')
    el.dispatchEvent(new ClipboardEvent('paste', { bubbles: true, clipboardData: data, cancelable: true }))
  })
  await expect(page.locator('.filter-chip')).toHaveCount(2)
  await expect(clusterNames(page)).toHaveText(['dev-0', 'dev-1'])
  await add(page, 'cluster=dev-2')
  await expect(page.locator('.empty')).toBeVisible()
  await expect(button(page, 'Deploy app')).toBeDisabled()
  await expect(button(page, '0 applications')).toBeDisabled()
  await button(page, 'Clear filters').click()
  await page.getByLabel('Group by label').selectOption('')
  await expect(page.locator('.label-group')).toHaveCount(0)
  await expect(clusterNames(page)).toHaveCount(9)
})

test('long keys, unlabelled groups, multiple chips and the mobile editor fit the page', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 760 })
  await page.goto(admin)
  const key = 'apps.example.com/' + 'x'.repeat(58)
  const value = 'b'.repeat(60)
  await button(page, 'Edit labels for dev-0').click()
  await button(page, 'Add label').click()
  await page.getByLabel('Label key 3').fill(key)
  await page.getByLabel('Label value 3').fill(value)
  await button(page, 'Save labels').click()
  await expect(page.getByRole('dialog')).toHaveCount(0)
  expect(await scrollWidth(page)).toBe(0)
  await page.getByLabel('Group by label').selectOption(key)
  await expect(page.locator('.label-group')).toHaveCount(2)
  expect(await scrollWidth(page)).toBe(0)
  await add(page, key + '=' + value)
  await add(page, 'team=shipping, environment=dev')
  await expect(clusterNames(page)).toHaveText(['dev-0'])
  expect(await scrollWidth(page)).toBe(0)
  await button(page, 'Deploy app').click()
  await expect(button(page, 'Deploy to 1 cluster')).toBeEnabled()
  expect(await page.getByRole('dialog').evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0)
})
