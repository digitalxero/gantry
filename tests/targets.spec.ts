import { resolve } from 'node:path'
import { readFile } from 'node:fs/promises'
import { pathToFileURL } from 'node:url'
import { AxeBuilder } from '@axe-core/playwright'
import type { Page } from '@playwright/test'
import { test, expect, button, state, scrollWidth } from './browser.ts'
import { tracking, trackingSelector, sampleAppSet } from '../prototype/shipping.ts'
import { parseSelector, selectorYAML } from '../prototype/selectors.ts'
import type { Fleet } from '../prototype/model.ts'

const shipping = pathToFileURL(resolve('dist/shipping.html')).href
const admin = pathToFileURL(resolve('dist/console.html')).href
const names = (p: Page) => p.locator('.target-id')
const review = (p: Page) => button(p, 'Review deployment')
const field = (p: Page) => p.getByRole('combobox', { name: 'Filter targets by label' })
const chips = (p: Page) => p.locator('.selector-form .filter-chip')
const yaml = (p: Page) => p.locator('.selector-code')
const editor = (p: Page) => p.getByRole('textbox', { name: 'Gantry selector YAML' })
const workers = ['dev-0', 'dev-1']
async function snapshot(p: Page): Promise<Fleet> {
  await p.waitForFunction(() => localStorage.getItem('gantry.shipping.1') !== null)
  return p.evaluate(() => JSON.parse(localStorage.getItem('gantry.shipping.1')!))
}

test('Shipping project matches two different environments with the same service files, and explains exclusions', async ({
  page,
}) => {
  await page.goto(shipping)
  await expect(names(page)).toHaveText(workers)
  await expect(chips(page)).toHaveText(['project=lab', 'cluster_type=worker'])
  expect((await yaml(page).textContent())?.trim()).toBe(selectorYAML(trackingSelector).trim())
  await page.getByText('Project rule', { exact: true }).click()
  await expect(page.locator('.project-help').first()).toContainText('preview-standard')
  for (const [id, env] of [
    ['dev-0', 'lab'],
    ['dev-1', 'lab-v2'],
  ]) {
    await page.getByTitle('Inspect match for ' + id).click()
    const sources = page.locator('.target-detail[open] .value-sources')
    await expect(sources.locator('ol code')).toHaveText([
      'shared/envs/' + env + '/values.yaml',
      'shared/envs/' + env + '/values_' + id + '.yaml',
      'defaults/global.yaml',
      'defaults/lab.yaml',
      'services/worker/tracking/values_lab.yaml',
    ])
    await expect(sources).toContainText('Deployment /spec/replicas')
    await page.getByTitle('Inspect match for ' + id).click()
  }
  await button(page, 'Excluded 7').click()
  await expect(page.locator('.excluded-row')).toHaveCount(7)
  const edge = page.locator('.excluded-row').filter({ hasText: 'dev-2' })
  await expect(edge).toContainText('cluster_type=edge')
  await expect(edge).toContainText('needs worker')
  await button(page, 'Matched 2').click()
  await button(page, 'All lab').click()
  await expect(names(page)).toHaveText([...workers, 'dev-2'])
  await expect(page.locator('.target-message')).toContainText('entire deployment is blocked')
  await page.getByTitle('Inspect match for dev-2').click()
  await expect(page.locator('.target-detail[open]')).toContainText('services/edge/tracking/values_lab.yaml')
  await review(page).click()
  await expect(button(page, 'Deployment blocked')).toBeDisabled()
  await expect(page.getByRole('alert')).toContainText('1 cluster')
  await button(page, 'Cancel').click()
  await button(page, 'v2 worker').click()
  await expect(names(page)).toHaveText(['dev-1'])
  await expect(yaml(page)).toContainText('environment: lab-v2')
  await button(page, 'Tracking · lab').click()
  await expect(names(page)).toHaveText(workers)
})

test('YAML to chips to edited filters to list and back use the same set with no stale action', async ({
  page,
}) => {
  await page.goto(shipping)
  await button(page, 'Edit YAML').click()
  await editor(page).fill('selector:\n  project: lab\n  cluster_type: [worker, edge]')
  await expect(names(page)).toHaveText([...workers, 'dev-2'])
  await expect(chips(page)).toHaveCount(3)
  await expect(review(page)).toBeDisabled()
  await editor(page).fill('selector:\n  project: lab\n  project: lab-v2')
  await expect(button(page, 'Apply YAML')).toBeDisabled()
  await expect(page.getByRole('alert')).toContainText('Line 3')
  await expect(names(page)).toHaveCount(0)
  await editor(page).press('Escape')
  await expect(review(page)).toBeEnabled()
  await expect(names(page)).toHaveText(workers)
  await button(page, 'Edit YAML').click()
  await editor(page).fill('selector:\n  project: lab\n  cluster_type: [worker, edge]')
  await editor(page).press('Control+Enter')
  await expect(chips(page)).toHaveCount(3)
  await button(page, 'Remove cluster_type=edge').click()
  await expect(names(page)).toHaveText(workers)
  await field(page).fill('environment=')
  await expect(review(page)).toBeDisabled()
  await expect(button(page, 'Copy YAML')).toBeDisabled()
  await field(page).fill('environment=lab-v2')
  await field(page).press('Enter')
  await expect(names(page)).toHaveText(['dev-1'])
  await page.reload()
  await expect(names(page)).toHaveText(['dev-1'])
  await button(page, 'View clusters').click()
  await expect(page.locator('.cluster-main strong')).toHaveText(['dev-1'])
  await expect(page.getByLabel('Group by label')).toHaveValue('project')
  await button(page, 'Selector YAML').click()
  await expect(names(page)).toHaveText(['dev-1'])
  await button(page, 'View app').click()
  await expect(page.locator('.all-apps .app-title')).toHaveText(['tracking'])
  await expect(page.locator('.app-target')).toHaveText(['dev-1'])
  await button(page, 'Selector YAML').click()
  await expect(names(page)).toHaveText(['dev-1'])
  await button(page, 'Clear all filters').click()
  await expect(names(page)).toHaveCount(0)
  await expect(review(page)).toBeDisabled()
  await field(page).fill('project=missing')
  await field(page).press('Enter')
  await expect(button(page, 'Excluded 9')).toBeVisible()
  await expect(review(page)).toBeDisabled()
})

test('imported ApplicationSet filters are cluster candidates only. One unsupported operator cancels the entire import', async ({
  page,
}) => {
  await page.goto(shipping)
  await button(page, 'Import Argo CD').click()
  const dialog = page.getByRole('dialog')
  const input = dialog.getByLabel('ApplicationSet YAML')
  await button(page, 'Use Shipping example').click()
  await expect(input).toHaveValue(sampleAppSet)
  await expect(dialog).toContainText('7 of 9 candidate clusters')
  await input.fill(sampleAppSet.replace('operator: In', 'operator: NotIn'))
  await expect(button(page, 'Use cluster rules')).toBeDisabled()
  await expect(dialog.getByRole('alert')).toContainText('Only In')
  await button(page, 'Cancel').click()
  await expect(names(page)).toHaveText(workers)
  await button(page, 'Import Argo CD').click()
  await button(page, 'Use Shipping example').click()
  await button(page, 'Use cluster rules').click()
  await expect(chips(page)).toHaveCount(2)
  await expect(page.locator('.multi-chip')).toHaveText([
    'cluster_type in 3 values',
    'environment in 11 values',
  ])
  await expect(names(page)).toHaveCount(7)
  await expect(page.locator('.target-blocked')).toHaveText('5 blocked · 7 selected')
  await expect(yaml(page)).toContainText('preview-standard')
  await expect(yaml(page)).not.toContainText('project:')
  await review(page).click()
  await expect(button(page, 'Deployment blocked')).toBeDisabled()
  await expect(dialog.locator('.deploy-cluster strong')).toHaveCount(7)
  await button(page, 'Cancel').click()
  expect((await snapshot(page)).deliveries.filter((d) => d.chart === 'tracking')).toEqual([])
  await button(page, 'Import Argo CD').click()
  await input.fill('matchLabels: {project: lab, cluster_type: worker}')
  await button(page, 'Use cluster rules').click()
  await expect(names(page)).toHaveText(workers)
  await page.evaluate(() =>
    Object.defineProperty(navigator, 'clipboard', {
      value: {
        writeText: async (text: string) => {
          document.body.dataset.copied = text
        },
      },
    }),
  )
  await button(page, 'Copy YAML').click()
  expect(await page.locator('body').getAttribute('data-copied')).toBe(selectorYAML(trackingSelector))
})

test('label edits recalculate the project, a manual project takes precedence and a new worker can be onboarded', async ({
  page,
}) => {
  await page.goto(shipping)
  await button(page, 'All lab').click()
  await button(page, 'View clusters').click()
  await button(page, 'Edit labels for dev-2').click()
  await page.getByLabel('Label value 2').fill('worker')
  await page.getByLabel('Label value 1').fill('preview-standard')
  await expect(page.locator('.identity-labels')).toContainText('project=preview')
  await page.getByLabel('Label value 1').fill('lab-v2')
  await button(page, 'Add label').click()
  await page.getByLabel('Label key 3').fill('project')
  await page.getByLabel('Label value 3').fill('alternative')
  await expect(page.locator('.identity-labels')).not.toContainText('project')
  await button(page, 'Save labels').click()
  await expect(page.locator('.cluster-main strong')).toHaveText(workers)
  await button(page, 'Clear all filters').click()
  await button(page, 'Edit labels for dev-2').click()
  await button(page, 'Delete label project').click()
  await button(page, 'Save labels').click()
  await button(page, 'Targets').click()
  await button(page, 'Tracking · lab').click()
  await expect(names(page)).toHaveText([...workers, 'dev-2'])
  await review(page).click()
  await expect(page.getByRole('dialog')).toContainText('New')
  await button(page, 'Deploy to 3 clusters').click()
  await expect(page.getByRole('dialog')).toContainText('3 delivered')
  await button(page, 'View application').click()
  await expect(page.locator('.app-target')).toHaveText([...workers, 'dev-2'])
})

test('the standard fleet has the same editor and retains its prior state when switching examples', async ({
  page,
}) => {
  await page.goto(admin + '#/beacon/clusters?label=environment=dev')
  const before = await state(page)
  await button(page, 'Selector YAML').click()
  await expect(yaml(page)).toContainText('environment: dev')
  await expect(names(page)).toHaveText([...workers, 'dev-2'])
  await button(page, 'Shipping in dev').click()
  await expect(names(page)).toHaveText(workers)
  await button(page, 'Explore Shipping example').click()
  await expect(yaml(page)).toContainText('project: lab')
  await review(page).click()
  await button(page, 'Deploy to 2 clusters').click()
  await button(page, 'Close').click()
  await button(page, 'Original fleet').click()
  await expect(names(page)).toHaveText([...workers, 'dev-2'])
  expect(await state(page)).toEqual(before)
  await button(page, 'Explore Shipping example').click()
  await expect(page.locator('.target-result .pill')).toHaveText(['Up to date', 'Up to date'])
  await button(page, 'Reset Shipping demo fleet').click()
  await button(page, 'Reset fleet').click()
  await expect(page.locator('.target-result .pill')).toHaveText(['Ready', 'Ready'])
  expect(await state(page)).toEqual(before)
})

test('blocked and successful review, copy fallback and the actual inline demo work without storage or network', async ({
  page,
}) => {
  await page.setViewportSize({ width: 728, height: 931 })
  const html = await readFile(resolve('dist/shipping-inline.html'), 'utf8')
  await page.setContent('<iframe title="demo" width="712" height="915" sandbox="allow-scripts"></iframe>')
  await page.locator('iframe').evaluate((f, h) => {
    ;(f as HTMLIFrameElement).srcdoc = h
  }, html)
  const frame = page.frameLocator('iframe')
  const cmd = (name: string) => frame.getByRole('button', { name, exact: true })
  await expect(frame.locator('.target-id')).toHaveText(workers)
  await cmd('Copy YAML').click()
  const copy = await frame.locator('pre').evaluate(() => window.getSelection()?.toString())
  expect(parseSelector(copy!).filters).toEqual(trackingSelector)
  await cmd('All lab').click()
  await cmd('Review deployment').click()
  await expect(cmd('Deployment blocked')).toBeDisabled()
  await cmd('Cancel').click()
  await cmd('Tracking · lab').click()
  await cmd('Review deployment').click()
  await cmd('Deploy to 2 clusters').click()
  await expect(frame.getByRole('dialog')).toContainText('2 delivered · 0 queued · 7 unchanged')
  await cmd('View application').click()
  await expect(frame.locator('.app-target')).toHaveText(workers)
  await expect(frame.locator('.app-rows code')).toHaveText([tracking.revision, tracking.revision])
  await frame.locator('.all-apps button').first().click()
  await expect(frame.getByText(/TRACKING_DEBUG/)).toBeVisible()
  await cmd('Preview upgrade').click()
  await expect(frame.locator('.file-heading')).toContainText('2 changed out of 5')
  await expect(frame.locator('.file-toolbar')).toContainText('tracking/deployment.yaml')
})

test('an observer can inspect Shipping rules and paths but cannot deliver or edit them on a cluster', async ({
  page,
}) => {
  await page.goto(shipping)
  await button(page, 'Access').click()
  await button(page, 'Switch identity').click()
  await page.getByLabel('Demo identity').selectOption('audit')
  await button(page, 'Entra ID · OIDC').click()
  await button(page, 'Targets').click()
  await expect(page.locator('.target-result .pill')).toHaveText(['Denied', 'Denied'])
  await review(page).click()
  await expect(button(page, 'Deployment blocked')).toBeDisabled()
  await button(page, 'Cancel').click()
  await button(page, 'View clusters').click()
  await expect(page.locator('.cluster-main strong')).toHaveText(workers)
  await expect(page.getByTitle('Edit labels for dev-0')).toHaveCount(0)
})

test('target details, YAML editor, pasted rules and blocked review have accessible labels and contrast', async ({
  page,
}) => {
  await page.goto(shipping)
  async function check() {
    const result = await new AxeBuilder({ page })
      .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
      .analyze()
    expect(result.violations.flatMap((v) => v.nodes.map((n) => [v.id, n.target, n.failureSummary]))).toEqual(
      [],
    )
  }
  await page.getByTitle('Inspect match for dev-1').click()
  await check()
  await button(page, 'Edit YAML').click()
  await check()
  await editor(page).press('Escape')
  await button(page, 'Import Argo CD').click()
  await button(page, 'Use Shipping example').click()
  await check()
  await button(page, 'Use cluster rules').click()
  await review(page).click()
  await check()
})

for (const width of [320, 390, 612, 712, 1024, 1440]) {
  test(
    'Shipping selector, YAML and target review stay in bounds and deliver at ' + width + ' px',
    async ({ page }) => {
      await page.setViewportSize({ width, height: width < 400 ? 720 : 915 })
      await page.goto(shipping)
      await page.evaluate(() => document.fonts.ready)
      async function check() {
        expect(await scrollWidth(page)).toBe(0)
        const overflow = await page.evaluate(() =>
          [
            ...document.querySelectorAll(
              'dialog[open],.target-builder,.target-results,.targets-title,.selector-form,.yaml-pane,.console-bar,.target-grid,.modal-wrap,.deployment-list,.app-rows,.panel,.cluster-grid',
            ),
          ]
            .filter((e) => e.scrollWidth > e.clientWidth + 1)
            .map((e) => [e.className, e.scrollWidth - e.clientWidth]),
        )
        expect(overflow).toEqual([])
      }
      await check()
      await page.getByTitle('Inspect match for dev-1').click()
      await check()
      await button(page, 'Edit YAML').click()
      await editor(page).fill('selector: {project: lab, cluster_type: [edge, worker]}')
      await check()
      await button(page, 'Apply YAML').click()
      await review(page).click()
      await expect(button(page, 'Deployment blocked')).toBeDisabled()
      await check()
      await button(page, 'Cancel').click()
      await button(page, 'Import Argo CD').click()
      await button(page, 'Use Shipping example').click()
      await check()
      await button(page, 'Use cluster rules').click()
      await expect(names(page)).toHaveCount(7)
      await check()
      await button(page, 'Excluded 2').click()
      await check()
      await button(page, 'Matched 7').click()
      await button(page, 'Tracking · lab').click()
      await check()
      await review(page).click()
      await expect(page.locator('dialog .deploy-cluster strong')).toHaveText(workers)
      await check()
      await button(page, 'Deploy to 2 clusters').click()
      await expect(page.getByRole('dialog')).toContainText('2 delivered')
      await check()
      await button(page, 'View application').click()
      await expect(page.locator('.app-target')).toHaveText(workers)
      await check()
      await button(page, '2 clusters').click()
      await expect(page.locator('.cluster-main strong')).toHaveText(workers)
      await check()
      await page.reload()
      await expect(page.locator('.same-revision .commit-cell code')).toHaveText([
        tracking.revision,
        tracking.revision,
      ])
    },
  )
}

test('long imported value lists collapse by key and remain editable from filters and deployment review', async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto(shipping)
  await button(page, 'Nonprod').click()
  await button(page, 'environment in 11 values').click()
  await expect(page.locator('.selected-list button')).toHaveCount(11)
  await button(page, 'Remove environment=lab-v2').click()
  await expect(names(page)).toHaveCount(5)
  await expect(page.locator('.selected-list button')).toHaveCount(10)
  await button(page, 'Close selected values').click()
  await expect(yaml(page)).not.toContainText('lab-v2')
  await button(page, 'cluster_type in 3 values').click()
  await button(page, 'Remove cluster_type=edge').click()
  await expect(page.locator('.selected-values')).toHaveCount(0)
  await expect(button(page, 'Remove cluster_type=core')).toBeVisible()
  await button(page, 'Nonprod').click()
  await review(page).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByRole('button', { name: 'environment in 11 values' }).click()
  await page.keyboard.press('Escape')
  await expect(dialog).toBeVisible()
  await expect(dialog.locator('.selected-values')).toHaveCount(0)
  await dialog.getByRole('button', { name: 'Remove all environment values' }).click()
  await expect(dialog.locator('.deploy-cluster')).toHaveCount(9)
  await expect(button(page, 'Deployment blocked')).toBeDisabled()
  await button(page, 'Cancel').click()
  await expect(names(page)).toHaveCount(7)
  await button(page, 'environment in 11 values').click()
  await button(page, 'Add another value').click()
  await expect(field(page)).toHaveValue('environment=')
  await expect(review(page)).toBeDisabled()
  await field(page).press('Escape')
  await expect(names(page)).toHaveCount(7)
})
