import { chromium, expect } from '@playwright/test'
import { AxeBuilder } from '@axe-core/playwright'
import { mkdir, mkdtemp, readFile, rm, stat } from 'node:fs/promises'
import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { createInterface } from 'node:readline'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import assert from 'node:assert/strict'

const browser = await chromium.launch()
const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, reducedMotion: 'reduce' })
const page = await context.newPage()
const root = process.env.GANTRY_TEST_ORIGIN
const enrollment = process.argv.includes('--enrollment')
const errors = []
page.on('pageerror', (e) => errors.push(e.message))
page.on('request', (r) => {
  if (enrollment && r.url().startsWith(process.env.GANTRY_TEST_OIDC + '/authorize?')) return
  if (!r.url().startsWith(root + '/') && !r.url().startsWith('data:'))
    errors.push('unexpected external request')
})
const button = (name) => page.getByRole('button', { name, exact: true })
const title = (name) => page.getByRole('heading', { name, exact: true })
const shots = '../test-results/runtime'
await mkdir(shots, { recursive: true })
async function screenshot(filename) {
  await page.evaluate(() => document.fonts.ready)
  await page.screenshot({ path: shots + '/' + filename + '.png', fullPage: true })
}
async function login(token) {
  await page.getByLabel('Operator token').fill(token)
  await button('Sign in').click()
  await title('Clusters').waitFor()
}
async function a11y() {
  const { violations } = await new AxeBuilder({ page })
    .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
    .analyze()
  const problems = violations.map((v) => v.id + ' ' + v.nodes.map((x) => x.target.join(' ')).join(', '))
  assert.deepEqual(problems, [])
}
try {
  page.setDefaultTimeout(10000)
  await page.goto(root)
  await title('Sign in to Gantry').waitFor()
  await a11y()
  if (enrollment) {
    await page.getByRole('link', { name: 'Continue with single sign-on' }).click()
    await title('Clusters').waitFor()
  } else {
    await login(process.env.GANTRY_TEST_OPERATOR)
  }
  if (enrollment) {
    const dir = await mkdtemp(join(tmpdir(), 'gantry-enrollment-'))
    const path = join(dir, 'identity.json')
    const child = spawn(
      process.env.GANTRY_TEST_BIN,
      ['enroll', '-cluster', 'dev-0', '-trust-domain', 'fleet.example.org', '-out', path],
      { env: {}, timeout: 30000 },
    )
    const result = once(child, 'close')
    try {
      const lines = createInterface({ input: child.stderr })[Symbol.asyncIterator]()
      assert.match((await lines.next()).value, /public request/)
      const request = (await lines.next()).value
      assert.match(request, /^[a-zA-Z0-9+/]+=*$/)
      await button('Controllers').click()
      await expect(button('Manage dev-1')).toHaveCount(0)
      const denied = await context.request.post(root + '/api/v1/clusters/dev-1/certificates', {
        headers: { Origin: root },
        data: { confirmCluster: 'dev-1', request },
      })
      assert.equal(denied.status(), 403)
      await button('Manage dev-0').click()
      const dialog = page.getByRole('dialog')
      await expect(dialog).toContainText('Enrollment required')
      await expect(dialog).toContainText('gantry enroll -cluster dev-0')
      await page.getByLabel('Public certificate request').fill(request)
      await page.getByLabel('Type dev-0 to enroll').fill('dev-1')
      await expect(button('Issue certificate')).toBeDisabled()
      await page.getByLabel('Type dev-0 to enroll').fill('dev-0')
      await a11y()
      await button('Issue certificate').click()
      const signed = await page.getByLabel('Signed response').inputValue()
      assert.deepEqual(Object.keys(JSON.parse(signed)).sort(), ['ca', 'certificate'])
      assert.ok(!signed.includes('PRIVATE KEY'))
      child.stdin.end(signed + '\n')
      assert.equal((await result)[0], 0)
      assert.equal((await stat(path)).mode & 0o777, 0o600)
      const privateFile = JSON.parse(await readFile(path, 'utf8'))
      assert.ok(privateFile.key.includes('PRIVATE KEY'))
      assert.equal(privateFile.certificate, JSON.parse(signed).certificate)
      assert.equal(privateFile.ca, JSON.parse(signed).ca)
      await page.setViewportSize({ width: 390, height: 844 })
      await expect(dialog).toContainText('Renews automatically')
      assert.ok(
        await dialog.evaluate((el) => el.scrollWidth <= el.clientWidth + 1),
        'identity exceeds phone width',
      )
      await button('Done').click()
      await button('Revoke enrollment').click()
      await expect(button('Confirm revocation')).toBeDisabled()
      await page.getByLabel('Type dev-0 to revoke').fill('dev-0')
      await a11y()
      await button('Confirm revocation').click()
      await expect(dialog).toContainText('Enrollment required')
      await button('Close').click()
      await button('Sign out').click()
      await login(process.env.GANTRY_TEST_OBSERVER)
      await button('Controllers').click()
      await expect(button('Manage dev-0')).toHaveCount(0)
      assert.deepEqual(errors, [])
      console.log(
        'Beacon used scoped OIDC approval for a real CLI request and confirmed revocation on mobile and desktop',
      )
    } finally {
      if (child.exitCode === null) child.kill()
      await result
      await rm(dir, { force: true, recursive: true })
    }
  } else if (process.argv.includes('--preview')) {
    await button('Deploy to dev').click()
    await page.getByRole('dialog').getByRole('combobox', { name: 'Application' }).selectOption('tracking')
    await page.getByLabel('Git commit SHA').fill(process.env.GANTRY_TEST_COMMIT)
    await button('Review deployment').click()
    await expect(button('Deploy to 3 clusters')).toBeVisible()
    await expect(page.getByRole('dialog')).toContainText('dev-2')
    await button('Edit').click()
    await button('Cancel').click()
    await button('Controllers').click()
    await button('Manage dev-0').click()
    const [response] = await Promise.all([
      page.waitForResponse(
        (r) => r.url() === root + '/api/v1/clusters/dev-0/previews' && r.request().method() === 'POST',
      ),
      button('Preview upgrade').click(),
    ])
    assert.equal(response.status(), 200)
    const receipt = await response.json()
    const dialog = page.getByRole('dialog')
    const report = dialog.locator(`section[data-release="${receipt.release}"]`)
    await expect(report).toContainText('2 applications', { timeout: 20000 })
    await expect(report).toContainText('Upgrade blocked')
    await expect(report).toContainText('/spec/template/spec/containers/tracker/env/SERVER_PORT')
    await report.getByText('Verified inputs').click()
    await expect(report.getByText('tracking · manifest SHA-256')).toBeVisible()
    await expect(report.getByText('gateway · manifest SHA-256')).toBeVisible()
    await report.getByText('Verified inputs').click()
    await expect(button('Upgrade dev-0')).toHaveCount(0)
    await screenshot('preview')
    await a11y()
    await page.setViewportSize({ width: 390, height: 844 })
    await expect(dialog).toBeVisible()
    assert.ok(
      await dialog.evaluate((el) => el.scrollWidth <= el.clientWidth + 1),
      'upgrade comparison exceeds phone width',
    )
    await button('Close').click()
    await button('Sign out').click()
    assert.deepEqual(errors, [])
    console.log('Beacon environment group and multi-application upgrade block passed')
  } else {
    await expect(page.locator('.cluster')).toHaveCount(4)
    await screenshot('clusters')
    await button('Controllers').click()
    await expect(page.getByText('Online release checks are disabled for this hub.')).toBeVisible()
    await expect(button('Review hub upgrade')).toHaveCount(0)
    await button('Clusters').click()
    await a11y()
    // No filters yet. The editor asks for a label and reports no error.
    await button('Selector YAML').click()
    const blank = page.getByRole('dialog')
    await expect(blank).toContainText('Add a label such as')
    await page.waitForTimeout(600)
    await expect(blank.getByRole('alert')).toHaveCount(0)
    await expect(button('Apply filters')).toBeDisabled()
    await page.keyboard.press('Escape')
    await expect(button('Selector YAML')).toBeFocused()
    await button('Applications').click()
    await button('Deploy dispatch').click()
    await page.getByLabel('Git commit SHA').fill(process.env.GANTRY_TEST_COMMIT)
    await button('Review deployment').click()
    const gateReview = page.getByRole('dialog')
    await expect(gateReview).toContainText('Blue/green promotion')
    await expect(gateReview).toContainText('Shared scale target')
    await expect(gateReview).toContainText('Up to 12 replicas')
    await expect(gateReview).toContainText('up to 24 pods per cluster')
    await expect(gateReview).toContainText('error-ratio')
    await expect(gateReview).toContainText('≤ 1%')
    await expect(gateReview).not.toContainText('http_error_ratio')
    await expect(button('Deploy to 1 cluster')).toBeDisabled()
    await a11y()
    await page.keyboard.press('Escape')
    // Closing a dialog returns the keyboard to the control that opened it.
    await expect(button('Deploy dispatch')).toBeFocused()
    await button('Clusters').click()
    const filter = page.getByLabel('Filter by labels')
    await filter.fill('environment=dev team=shipping')
    await filter.press('Enter')
    await expect(page.locator('.cluster')).toHaveCount(2)
    await expect(button('Remove environment=dev')).toBeVisible()
    await button('Applications').click()
    await expect(page.getByText('shipping/parcel-tracker', { exact: false })).toBeVisible()
    await button('Selector YAML').click()
    await page
      .getByRole('textbox', { name: 'Selector YAML' })
      .fill('selector: {environment: [dev], cluster_type: worker}')
    await expect(page.getByText('2 matching clusters')).toBeVisible()
    await button('Apply filters').click()
    await expect(button('Remove cluster_type=worker')).toBeVisible()
    await button('Deploy tracking').click()
    await page.getByLabel('Git commit SHA').fill(process.env.GANTRY_TEST_COMMIT)
    await button('Review deployment').click()
    await expect(button('Deploy to 2 clusters')).toBeVisible()
    await expect(page.getByRole('dialog')).toContainText('dev-0')
    await expect(page.getByRole('dialog')).toContainText('dev-1')
    await screenshot('review')
    await a11y()
    await button('Deploy to 2 clusters').click()
    await expect(page.getByRole('status')).toContainText('queued for 2 clusters')
    await button('Deliveries').click()
    const search = page.getByLabel('Search deliveries')
    await search.fill('unmatched-delivery')
    await expect(page.getByText('No matching deliveries')).toBeVisible()
    await search.fill('tracking')
    await expect(page.locator('.job').first()).toContainText('tracking')
    await expect(page.locator('.job').filter({ hasText: 'dispatch' })).toHaveCount(0)
    await page.locator('.job').first().click()
    const details = page.getByRole('dialog')
    await expect(details.getByLabel('Release validation')).toContainText('of 2 validated')
    await expect(details.getByLabel('Destinations validated')).toHaveAttribute('max', '2')
    await expect(details).toContainText('p99')
    await a11y()
    await page.keyboard.press('Escape')
    await button('Clusters').click()
    await button('Edit labels for dev-1').click()
    const editor = page.getByRole('textbox', { name: 'Cluster labels' })
    await editor.fill((await editor.inputValue()) + '\nregion=east')
    await button('Save labels').click()
    await expect(button('region=east')).toBeVisible()
    // An entry that is open for reading stays open when a newer event arrives.
    await button('Audit log').click()
    const edits = page.locator('.event').filter({ hasText: 'labels.updated' })
    const recorded = await edits.count()
    await edits.first().locator('summary').click()
    await expect(page.locator('details.event[open] pre')).toContainText('region')
    const fleet = await (await context.request.get(root + '/api/v1/fleet')).json()
    const edit = await context.request.patch(root + '/api/v1/clusters/dev-1/labels', {
      headers: { Origin: root },
      data: {
        labelVersion: fleet.clusters.find((c) => c.id === 'dev-1').labelVersion,
        changes: { zone: 'b' },
      },
    })
    assert.equal(edit.status(), 200)
    await page.evaluate(() => window.dispatchEvent(new Event('focus')))
    await expect(edits).toHaveCount(recorded + 1)
    await expect(page.locator('details.event[open]')).toHaveCount(1)
    await expect(page.locator('details.event[open] pre')).toContainText('region')
    await button('Clusters').click()
    await button('Clear').click()
    await page.setViewportSize({ width: 390, height: 844 })
    await screenshot('phone')
    await button('Deliveries').click()
    await page.locator('.job').filter({ hasText: 'dispatch' }).first().click()
    await expect(details).toContainText('0 of 1 validated')
    await expect(details).toContainText('rolled back')
    await expect(details).toContainText('error-ratio')
    await expect(details).toContainText('8%')
    await expect(details).toContainText('At last check · 8 requested')
    await expect(details).toContainText('blue 8')
    await expect(details).toContainText('1 failed')
    await a11y()
    assert.ok(
      await details.evaluate((el) => el.scrollWidth <= el.clientWidth + 1),
      'release validation exceeds phone width',
    )
    await page.keyboard.press('Escape')
    for (const width of [320, 390, 768, 900]) {
      await page.setViewportSize({ width, height: 844 })
      assert.ok(
        await page
          .locator('nav button')
          .evaluateAll((nodes) => nodes.every((b) => b.scrollWidth <= b.clientWidth + 1)),
        'navigation labels overlap at ' + width,
      )
    }
    await page.setViewportSize({ width: 390, height: 844 })
    for (const name of ['Clusters', 'Applications', 'Controllers', 'Deliveries', 'Audit log', 'Access']) {
      await button(name).click()
      await title(name).waitFor()
      assert.ok(
        await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth),
        name + ' exceeds phone width',
      )
    }
    await button('Sign out').click()
    await login(process.env.GANTRY_TEST_OBSERVER)
    await expect(page.locator('.cluster')).toHaveCount(3)
    await expect(button('Deploy app')).toHaveCount(0)
    await expect(button('Edit labels for dev-1')).toHaveCount(0)
    await expect(page.getByText('live-0', { exact: true })).toHaveCount(0)
    await button('Sign out').click()
    await title('Sign in to Gantry').waitFor()
    assert.deepEqual(errors, [])
    console.log(
      'Beacon login, chips, YAML, review, approval, metric gates, rollback, labels, RBAC, phone layout and accessibility passed',
    )
  }
} catch (e) {
  await screenshot('failure')
  throw e
} finally {
  await browser.close()
}
