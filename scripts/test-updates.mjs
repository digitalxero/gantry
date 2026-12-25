// Exercise the production bundle with a synthetic future release. Only this
// browser context can see the fixture. No GitLab or cluster writes are made.
import assert from 'node:assert/strict'
import { mkdir } from 'node:fs/promises'
import { chromium, expect } from '@playwright/test'
import { AxeBuilder } from '@axe-core/playwright'

const browser = await chromium.launch()
const root = 'https://beacon.example.test'
const digest = (letter) => 'registry.gitlab.com/digitalxero/gantry@sha256:' + letter.repeat(64)
const now = Date.UTC(2026, 8, 16, 12, 30)
const target = {
  current: '0.1.0',
  latest: '0.2.0',
  image: digest('a'),
  available: true,
  allowed: true,
  checked: now,
  mode: 'kubernetes',
  workload: {
    name: 'gantry-hub',
    uid: 'workload-1',
    generation: 2,
    ready: 3,
    updated: 3,
    replicas: 3,
    healthy: true,
    image: digest('b'),
  },
}
const fleet = {
  config: 'fixture',
  time: now,
  user: { actor: 'user:operator', teams: ['Operations'] },
  audit: [],
  jobs: [],
  applications: {
    tracking: { repository: 'shipping/tracking', ref: 'refs/heads/main', selector: { environment: ['dev'] } },
  },
  clusters: ['dev-0', 'dev-1', 'dev-2', 'staging-0', 'production-0'].map((id, i) => ({
    id,
    production: i === 4,
    group: i === 4 ? 'Production' : 'Development',
    version: i === 3 ? '0.2.0' : '0.1.0',
    labels: { environment: id.split('-')[0], cluster: id },
    generation: 4,
    labelVersion: 1,
    seenAt: now - 5000,
    queued: 0,
    completed: 0,
    actions: ['preview', 'upgrade'],
    applications: { tracking: ['view', 'deploy'] },
    incomplete: [],
    installed: { tracking: { revision: 'a'.repeat(40) } },
    updateVersion: i === 3 ? undefined : '0.2.0',
    candidates:
      i === 3
        ? { '0.1.0': { image: digest('b'), sha256: 'b'.repeat(64) } }
        : { '0.2.0': { gitlab: true, image: target.image, sha256: 'e'.repeat(64) } },
  })),
}
await mkdir('test-results/runtime', { recursive: true })
try {
  const context = await browser.newContext({
    viewport: { width: 1350, height: 930 },
    timezoneId: 'UTC',
    locale: 'en-US',
    reducedMotion: 'reduce',
  })
  const page = await context.newPage()
  const button = (name) => page.getByRole('button', { name, exact: true })
  const errors = [],
    writes = []
  let status = structuredClone(target)
  page.on('pageerror', (e) => errors.push(e.message))
  await page.route('**/*', async (r) => {
    const req = r.request()
    const path = req.url().slice(root.length)
    if (!req.url().startsWith(root + '/')) throw new Error('Unrecognized origin')
    if (['/', '/beacon.svg', '/console.js', '/console.css'].includes(path))
      return r.fulfill({ path: 'internal/gantry/web' + (path === '/' ? '/index.html' : path) })
    if (path === '/api/v1/fleet') return r.fulfill({ json: fleet })
    if (path === '/api/v1/updates' || path === '/api/v1/updates/check') return r.fulfill({ json: status })
    writes.push([path, req.postDataJSON()])
    if (path === '/api/v1/updates/hub') {
      status.workload = { ...status.workload, ready: 2, updated: 1, image: target.image, healthy: false }
      return r.fulfill({ json: { state: 'submitted' } })
    }
    return r.fulfill({ status: 409, json: { error: 'Preview blocked for this test' } })
  })
  async function check() {
    const { violations } = await new AxeBuilder({ page })
      .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
      .analyze()
    assert.deepEqual(
      violations.map((v) => [v.id, v.nodes.map((n) => n.target)]),
      [],
    )
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
  }
  await page.goto(root)
  await expect(page.getByRole('button', { name: /Review updates/ })).toContainText('4 controllers')
  await page.getByRole('button', { name: /Review updates/ }).click()
  await expect(page.getByText('→ 0.1.0 available')).toHaveCount(0)
  await expect(button('Review hub upgrade')).toBeVisible()
  await check()
  await page.evaluate(() => document.fonts.ready)
  await page.screenshot({ path: 'test-results/runtime/updates.png', fullPage: true })
  await button('Review hub upgrade').click()
  await expect(button('Upgrade hub & UI')).toBeDisabled()
  await page.getByLabel('Type hub to confirm').fill('dev-0')
  await expect(button('Upgrade hub & UI')).toBeDisabled()
  await page.getByLabel('Type hub to confirm').fill('hub')
  await check()
  await button('Upgrade hub & UI').click()
  await expect(page.getByText('Rolling out v0.2.0')).toBeVisible()
  assert.deepEqual(writes, [
    [
      '/api/v1/updates/hub',
      {
        current: target.current,
        version: target.latest,
        confirm: 'hub',
        uid: 'workload-1',
        generation: 2,
        baseImage: target.workload.image,
        image: target.image,
      },
    ],
  ])
  await expect(button('Review hub upgrade')).toHaveCount(0)
  await page.setViewportSize({ width: 375, height: 850 })
  await check()
  await button('Manage dev-1').click()
  await expect(page.getByText('Signed GitLab release')).toBeVisible()
  await check()
  await button('Preview upgrade').click()
  await expect(page.getByText('Preview blocked for this test')).toBeVisible()
  assert.deepEqual(writes[1], ['/api/v1/clusters/dev-1/previews', { candidate: '0.2.0' }])
  await expect(button('Upgrade dev-1')).toHaveCount(0)
  await page.keyboard.press('Escape')
  status = { ...target, allowed: false, workload: undefined }
  await button('Check for updates').click()
  await expect(page.getByText(/Only an operator/)).toBeVisible()
  await expect(button('Review hub upgrade')).toHaveCount(0)
  await check()
  status = { current: target.current, mode: 'notify', checked: now }
  await button('Check for updates').click()
  await expect(page.getByText(/No verified release/)).toBeVisible()
  await expect(button('Review hub upgrade')).toHaveCount(0)
  assert.equal(writes.length, 2)
  assert.deepEqual(errors, [])
  console.log(
    'Beacon update notices, review, permissions, rollout progress, failure, mobile layout and accessibility passed',
  )
} finally {
  await browser.close()
}
