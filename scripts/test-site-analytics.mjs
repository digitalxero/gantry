import assert from 'node:assert/strict'
import { execFile } from 'node:child_process'
import { cp, mkdir, mkdtemp, readFile, readdir, rm, symlink, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { promisify } from 'node:util'
import { expect } from '@playwright/test'

// Build both configurations in a disposable fixture, never changing the real
// account setting or contacting a GoatCounter account (including this test code).
export async function testSiteAnalytics(browser) {
  const fixture = await mkdtemp(join(tmpdir(), 'gantry-analytics-'))
  const root = resolve('.')
  const run = promisify(execFile)
  try {
    await cp('site', join(fixture, 'site'), { recursive: true })
    await mkdir(join(fixture, 'dist'), { recursive: true })
    for (const path of [
      'README.md',
      'docs',
      'assets',
      'prototype',
      'node_modules',
      'internal',
      'test-results',
      'dist/console.html',
      'dist/release',
    ])
      await symlink(join(root, path), join(fixture, path))
    const output = join(fixture, 'dist/pages')
    for (const code of ['', 'analytics-test']) {
      await writeFile(join(fixture, 'site/analytics.json'), JSON.stringify({ accountCode: code }))
      await run(process.execPath, [join(root, 'scripts/site.mjs')], { cwd: fixture })
      const files = await readdir(output)
      const htmlFiles = files.filter((file) => file.endsWith('.html'))
      assert.ok(htmlFiles.includes('migrate-from-argo-cd.html'))
      assert.equal(files.includes('analytics.js'), !!code)
      for (const file of htmlFiles) {
        const html = await readFile(join(output, file), 'utf8')
        assert.ok(html.includes('Content-Security-Policy'), file)
        assert.match(html, /script-src &#39;self&#39;;/)
        assert.doesNotMatch(html, /<script(?![^>]*src=)[^>]*>/)
        assert.equal(html.includes('data-goatcounter='), !!code, file)
        assert.equal(html.includes('class="analytics-privacy"'), !!code, file)
        assert.equal(html.includes('https://analytics-test.goatcounter.com/count'), !!code, file)
        if (!code) assert.match(html, /connect-src &#39;self&#39;;/)
      }

      const calls = [],
        unexpected = [],
        violations = []
      const context = await browser.newContext()
      // Model a human on the production hostname; automation is tested below.
      await context.addInitScript(() => Object.defineProperty(navigator, 'webdriver', { get: () => false }))
      await context.route('**/*', (route) => {
        const url = new URL(route.request().url())
        if (url.origin === 'https://analytics-test.goatcounter.com' && url.pathname === '/count') {
          calls.push({ url, method: route.request().method(), headers: route.request().headers() })
          return route.fulfill({ status: 204 })
        }
        if (url.hostname === 'gantry.digitalxero.dev') {
          const file = url.pathname === '/' ? 'index.html' : url.pathname.slice(1)
          if (files.includes(file)) return route.fulfill({ path: join(output, file) })
        }
        unexpected.push(url.href)
        return route.abort()
      })
      const page = await context.newPage()
      page.on('pageerror', (error) => violations.push(error.message))
      await page.exposeFunction('reportViolation', (directive) => violations.push(directive))
      await page.addInitScript(() =>
        document.addEventListener('securitypolicyviolation', (event) =>
          window.reportViolation(event.violatedDirective),
        ),
      )
      for (const file of htmlFiles) {
        const before = calls.length
        await page.goto('https://gantry.digitalxero.dev/' + file, {
          referer: 'https://news.ycombinator.com/item?id=secret',
        })
        await page.evaluate(() => document.fonts.ready)
        if (code) {
          await expect.poll(() => calls.length).toBe(before + 1)
          const call = calls.at(-1)
          assert.equal(call.method, 'POST', 'sendBeacon is used')
          assert.equal(call.url.searchParams.get('p'), '/gantry/' + file)
          assert.equal(call.url.searchParams.get('r'), 'https://news.ycombinator.com')
          assert.ok(!call.headers.referer || call.headers.referer === 'https://gantry.digitalxero.dev/')
          await expect(page.locator('.analytics-privacy')).toBeVisible()
        } else assert.equal(calls.length, 0)
      }
      await page.goto(
        'https://gantry.digitalxero.dev/index.html?utm_source=newsletter&utm_campaign=launch&email=private%40example.com#guides',
      )
      if (code) {
        await expect.poll(() => calls.filter((call) => call.url.searchParams.has('q')).length).toBe(1)
        await expect
          .poll(() => calls.filter((call) => call.url.searchParams.get('e') === 'true').length)
          .toBe(2)
        const landing = calls.find((call) => call.url.searchParams.has('q'))
        assert.equal(landing.url.searchParams.get('q'), '?utm_source=newsletter&utm_campaign=launch')
        assert.ok(calls.every((call) => !call.url.href.includes('private')))
      }
      const before = calls.length
      await page.locator('.guide-list a[href="start.html"]').click()
      await page.waitForURL('**/start.html')
      await page.evaluate(() => document.fonts.ready)
      if (code) {
        await expect.poll(() => calls.length).toBe(before + 2)
        assert.equal(calls.at(-2).url.searchParams.get('p'), 'gantry-click-docs')
      } else assert.equal(calls.length, 0)
      await page.goto('https://gantry.digitalxero.dev/demo.html#/beacon/clusters')
      await expect(page.getByRole('heading', { name: 'Clusters', exact: true })).toBeVisible()
      await page.evaluate(() => {
        location.hash = '/beacon/overview'
      })
      await page.evaluate(() => document.fonts.ready)
      assert.deepEqual(unexpected, [])
      assert.deepEqual(violations, [])
      await context.close()

      if (code) {
        for (const guard of ['preview', 'dnt', 'gpc', 'automation', 'fallback']) {
          const blocked = [],
            sent = []
          const guarded = await browser.newContext()
          await guarded.addInitScript((guard) => {
            Object.defineProperty(navigator, 'webdriver', { get: () => guard === 'automation' })
            if (guard === 'dnt') Object.defineProperty(navigator, 'doNotTrack', { get: () => '1' })
            if (guard === 'gpc') Object.defineProperty(navigator, 'globalPrivacyControl', { get: () => true })
            if (guard === 'fallback') navigator.sendBeacon = () => false
          }, guard)
          await guarded.route('**/*', (route) => {
            const url = new URL(route.request().url())
            if (url.hostname.endsWith('.goatcounter.com')) {
              sent.push(route.request().method())
              return route.fulfill({ status: 204 })
            }
            const file = url.pathname.slice(1)
            if (files.includes(file)) return route.fulfill({ path: join(output, file) })
            blocked.push(url.href)
            return route.abort()
          })
          const tab = await guarded.newPage()
          await tab.goto(
            `https://${guard === 'preview' ? 'preview.example.test' : 'gantry.digitalxero.dev'}/index.html`,
          )
          await tab.evaluate(() => document.fonts.ready)
          if (guard === 'fallback') await expect.poll(() => sent).toEqual(['GET'])
          else assert.deepEqual(sent, [], guard)
          assert.deepEqual(blocked, [])
          await guarded.close()
        }
      }
    }
    // A malicious or malformed account code must fail, never alter the CSP.
    await writeFile(
      join(fixture, 'site/analytics.json'),
      JSON.stringify({ accountCode: 'bad.example/count' }),
    )
    await assert.rejects(
      run(process.execPath, [join(root, 'scripts/site.mjs')], { cwd: fixture }),
      /Invalid GoatCounter accountCode/,
    )
    assert.doesNotMatch(await readFile('dist/console.html', 'utf8'), /analytics\.js|data-goatcounter/)
    console.log(
      'Analytics disabled/enabled builds, all public pages, CSP, attribution, navigation, privacy guards and beacon/fetch mocks passed',
    )
  } finally {
    await rm(fixture, { recursive: true, force: true })
  }
}
