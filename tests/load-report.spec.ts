import { spawnSync } from 'node:child_process'
import { mkdir, writeFile } from 'node:fs/promises'
import { resolve } from 'node:path'
import { pathToFileURL } from 'node:url'
import { test, expect } from './browser.ts'

test('load reports keep missing destinations in every percentile and separate the clocks', async ({
  page,
}, info) => {
  const cwd = info.outputPath('report')
  await mkdir(cwd, { recursive: true })
  const write = (name: string, run: object) => writeFile(resolve(cwd, name), JSON.stringify(run))
  const build = (...paths: string[]) =>
    spawnSync(process.execPath, [resolve('scripts/load-report.mjs'), ...paths], { cwd, encoding: 'utf8' })
  const run = {
    options: {
      profile: 'protocol',
      replicas: 2,
      clusters: 1000,
      applicationsPerCluster: 50,
      changes: 1,
      offline: 1,
      budgetMs: 1500,
    },
    expected: 1000,
    succeeded: 999,
    failed: 0,
    complete: false,
    confirmedMs: { first: 100, p50: 1000, p95: 1100, p99: 1250, all: null },
  }
  await write('load-site.json', run)
  await write('rollout.json', {
    kindClusters: 2,
    releases: [
      {
        mode: 'partial',
        total: 2,
        succeeded: 1,
        failed: 1,
        changeToTerminalObservedMs: 29400,
        changeToRollbackObservedMs: 15200,
        changeToValidatedObservedMs: null,
      },
      {
        mode: 'recovered',
        total: 2,
        succeeded: 2,
        failed: 0,
        changeToTerminalObservedMs: 31200,
        changeToValidatedObservedMs: 31200,
      },
    ],
  })
  const result = build('load-site.json', 'rollout.json')
  expect(result.status, result.stderr).toBe(0)
  await page.goto(pathToFileURL(resolve(cwd, 'dist/load-report.html')).href)
  const bars = page.locator('#bars')
  await expect(bars).toContainText('999 / 1,000 acknowledged')
  await expect(bars).toContainText('Missed 1.500 s validation budget')
  await expect(bars).toContainText('Incomplete')
  await page.getByRole('button', { name: 'p99' }).click()
  await expect(bars).toContainText('1.250 s')
  await page.getByRole('button', { name: 'Live HTTP' }).click()
  await expect(bars).toContainText('Incomplete')
  await expect(bars).toContainText('Rollback in 15.200 s')
  await expect(bars).toContainText('Last result in 29.400 s')
  await expect(bars).toContainText('31.200 s')
  await expect(page.getByRole('button', { name: 'p99' })).toBeHidden()
  await page.getByRole('button', { name: 'Hub only' }).click()
  await expect(bars).toContainText('1.250 s')
  await page.setViewportSize({ width: 320, height: 800 })
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBeTruthy()
  await write('archive.json', {
    runs: [
      {
        ...run,
        name: 'archived',
        options: { ...run.options, profile: 'prometheus', strategy: 'ab' },
        metrics: { queries: 17982, unavailable: 0 },
      },
    ],
  })
  expect(build('archive.json').status).toBe(0)
  await page.reload()
  await expect(bars).toContainText('archived')
  await expect(bars).toContainText('17,982 queries')
  await expect(bars).toContainText('Incomplete')
  const perApp = (ms: number) => ({ first: ms - 100, p50: ms - 50, p95: ms - 20, p99: ms - 10, all: ms })
  const batch = {
    options: {
      profile: 'prometheus',
      strategy: 'ab',
      clusters: 1000,
      applicationsPerCluster: 50,
      changes: 2,
      prometheusWorkers: 32,
      budgetMs: 305000,
    },
    expected: 2000,
    succeeded: 2000,
    failed: 0,
    complete: true,
    confirmedMs: { ...perApp(305500), first: 303100, p50: 303200 },
    parallelism: { minSitePeak: 2, maxSitePeak: 2, sitesAtFullOverlap: 1000 },
    metrics: { queries: 36000, unavailable: 0, maxObservationWaitMs: 5921 },
    changes: [
      { application: 'parcel', confirmedMs: perApp(305500) },
      { application: 'shipping', confirmedMs: perApp(303200) },
    ],
  }
  await write('batch.json', batch)
  expect(build('batch.json').status).toBe(0)
  await page.reload()
  await expect(bars).toContainText('5m 5.500 s')
  await expect(bars.locator('strong')).toHaveText(['A/B · 2 apps'])
  await expect(bars).toContainText('2 concurrent per site')
  await expect(bars).toContainText('32 sampling workers')
  await expect(bars).toContainText('Longest sampling wait 5.921 s')
  await expect(bars).toContainText('Missed 5m 5.000 s validation budget')
  await bars.locator('summary').click()
  await expect(bars.locator('.service-timing').first()).toContainText('shipping')
  await page.getByRole('button', { name: 'p50' }).click()
  await bars.locator('summary').click()
  await expect(bars.locator('.service-timing').first()).toContainText('5m 3.150 s')
  await expect(bars).toContainText('Missed 5m 5.000 s validation budget')
  await write('on-budget.json', { ...batch, options: { ...batch.options, budgetMs: 305500 } })
  expect(build('on-budget.json').status).toBe(0)
  await page.reload()
  await expect(bars).toContainText('Met 5m 5.500 s validation budget')
  await write('timeouts.json', {
    ...batch,
    succeeded: 0,
    failed: 2000,
    complete: false,
    changes: undefined,
    failures: { analysis_timeout: 2000 },
    confirmedMs: { first: null, p50: null, p95: null, p99: null, all: null },
    terminalMs: { all: 509323 },
    metrics: { queries: 7581, unavailable: 0, maxObservationWaitMs: 99126 },
  })
  expect(build('timeouts.json').status).toBe(0)
  await page.reload()
  await expect(bars).toContainText('2,000 analysis timeouts')
  await expect(bars).toContainText('Incomplete')
  await expect(bars).toContainText('Last result in 8m 29.323 s')
  await expect(bars).toContainText('Longest sampling wait 1m 39.126 s')
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBeTruthy()
  const wave = {
    wave: 'update',
    services: 50,
    validatedMs: perApp(312000),
    liveOverlapMs: 136000,
    changeToValidatedObservedMs: 318000,
  }
  await write('services.json', { kindClusters: 1, cluster: 'dev-0', waves: [wave] })
  expect(build('batch.json', 'services.json').status).toBe(0)
  await page.reload()
  await expect(bars).toContainText('50 services live together')
  await expect(bars).toContainText('Push to confirmation in 5m 18.000 s')
  await expect(bars).toContainText('Live overlap of 2m 16.000 s')
  await expect(page.getByRole('button', { name: 'Parallel gates' })).toBeVisible()
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBeTruthy()
  const timeline = [
    { name: 'freight', claimed: 100, preview: 8000, live: 160000, approved: 307000, done: 310000 },
    { name: 'parcel', claimed: 150, preview: 10000, live: 162000, approved: 306000, done: 312000 },
  ]
  const recorded = {
    ...wave,
    services: 2,
    liveOverlapMs: 148000,
    analysisOverlapMs: 144000,
    timeline,
    validatedMs: { first: 310000, p50: 310000, p95: 312000, p99: 312000, all: 312000 },
  }
  const receipt = { kindClusters: 1, cluster: 'dev-0', waves: [recorded] }
  await write('timeline.json', receipt)
  expect(build('timeline.json').status).toBe(0)
  await page.reload()
  const inspect = page.getByRole('combobox', { name: 'Inspect a service in A/B update' })
  await expect(inspect).toHaveValue('parcel')
  await expect(bars).toContainText('Live checks overlapped for 2m 24.000 s')
  await expect(bars.locator('.plot div')).toHaveCount(2)
  await expect(bars.locator('.plot div.selected')).toHaveCount(1)
  await expect(bars.locator('.phase-times strong')).toHaveText([
    '150 ms',
    '10.000 s',
    '2m 42.000 s',
    '5m 6.000 s',
    '5m 12.000 s',
  ])
  await inspect.selectOption('freight')
  await expect(bars.locator('.phase-times strong')).toHaveText([
    '100 ms',
    '8.000 s',
    '2m 40.000 s',
    '5m 7.000 s',
    '5m 10.000 s',
  ])
  await page.getByRole('button', { name: 'p99' }).click()
  await expect(inspect).toHaveValue('parcel')
  await page.getByRole('button', { name: 'p50' }).click()
  await expect(inspect).toHaveValue('freight')
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBeTruthy()
  await write('invalid.json', { ...receipt, waves: [{ ...recorded, analysisOverlapMs: 148000 }] })
  expect(build('invalid.json').stderr).toContain('Invalid service timeline')
  await write('invalid.json', { ...receipt, waves: [{ ...recorded, liveOverlapMs: 1 }] })
  expect(build('invalid.json').stderr).toContain('Invalid service timeline')
  await write('invalid.json', { kindClusters: 1, waves: [{ ...wave, liveOverlapMs: 0 }] })
  expect(build('invalid.json').stderr).toContain('Invalid live deployment wave')
  await write('invalid.json', { ...batch, options: { ...batch.options, prometheusWorkers: 2001 } })
  expect(build('invalid.json').stderr).toContain('Invalid sampling limit')
  await write('invalid.json', { ...batch, parallelism: { ...batch.parallelism, maxSitePeak: 3 } })
  expect(build('invalid.json').stderr).toContain('Invalid overlap')
  await write('invalid.json', { ...batch, confirmedMs: perApp(305600) })
  expect(build('invalid.json').stderr).toContain('Inconsistent last application')
  await write('invalid.json', { ...run, terminalMs: { all: 1350 } })
  expect(build('invalid.json').stderr).toContain('Invalid terminal milestone')
  await write('invalid.json', { ...run, confirmedMs: { ...run.confirmedMs, all: 1400 } })
  expect(build('invalid.json').stderr).toContain('Invalid all milestone')
})

test('the cluster view uses one clock and keeps a slow or offline site visible', async ({ page }, info) => {
  const cwd = info.outputPath('clusters')
  await mkdir(cwd, { recursive: true })
  const build = async (doc: object) => {
    await writeFile(resolve(cwd, 'load-clusters.json'), JSON.stringify(doc))
    return spawnSync(process.execPath, [resolve('scripts/load-report.mjs'), 'load-clusters.json'], {
      cwd,
      encoding: 'utf8',
    })
  }
  const empty = { first: null, p50: null, p95: null, p99: null, all: null }
  const times = (i: number) => ({
    first: 301000 + i,
    p50: 350000 + i,
    p95: 400000 + i,
    p99: 410000 + i,
    all: 420000 + i,
  })
  const sites = Array.from({ length: 10 }, (_, i) => ({
    cluster: `site-${i.toString().padStart(4, '0')}`,
    expected: 5000,
    succeeded: 5000,
    failed: 0,
    unconfirmed: 0,
    confirmedMs: times(i),
    terminalMs: times(i),
    peakConcurrent: 3000 + i,
  }))
  const round = {
    count: 300000,
    meanMicros: 17284,
    maxMicros: 402001,
    atLeastOneSecond: 0,
    atLeastFifteenSeconds: 0,
  }
  const doc = {
    options: {
      profile: 'prometheus',
      strategy: 'ab',
      clusters: 10,
      changes: 5000,
      applicationsPerCluster: 5000,
      prometheusWorkersPerCluster: 8,
      prometheusServers: 10,
    },
    complete: true,
    expected: 50000,
    succeeded: 50000,
    failed: 0,
    unconfirmed: 0,
    metrics: {
      queries: 900000,
      maxObservationWaitMs: 2200,
      staleChecks: 57,
      repeatLiveWindows: 12,
      admission: { ...round, meanMicros: 220000, maxMicros: 2200000, atLeastOneSecond: 17 },
      query: round,
      decision: round,
      newQueryConnections: 1200,
      reusedQueryConnections: 898800,
    },
    services: {
      validatedOnAllClusters: 5000,
      burstToLastMs: { ...times(9), all: 420009 },
      pushToLastMs: times(0),
    },
    confirmedMs: { ...times(0), all: 420009 },
    terminalMs: { ...times(0), all: 420009 },
    parallelism: { minSitePeak: 3000, maxSitePeak: 3009, sitesAtFullOverlap: 0 },
    sites,
  }
  const result = await build(doc)
  expect(result.status, result.stderr).toBe(0)
  await page.goto(pathToFileURL(resolve(cwd, 'dist/load-report.html')).href)
  await expect(page.getByRole('button', { name: 'By cluster' })).toHaveAttribute('aria-pressed', 'true')
  const bars = page.locator('#bars')
  await expect(bars).toContainText('10 clusters × 5,000 A/B updates')
  await expect(bars).toContainText('50,000 / 50,000 validated')
  await expect(bars).toContainText('8 sampling workers per cluster')
  await expect(bars).toContainText('Dedicated Prometheus per cluster')
  await expect(bars).toContainText('57 stale readings')
  await expect(bars).toContainText('12 repeated live windows')
  const rows = bars
    .getByRole('region', { name: 'Cluster timings for clusters' })
    .locator('.cluster-row:not(.heading)')
  await expect(rows).toHaveCount(10)
  await expect(rows.last()).toContainText('site-0009')
  await expect(rows.last().locator('.duration')).toHaveText('7m 0.009 s')
  await expect(rows.last().locator('.peak')).toHaveText('3,009')
  const clocks = bars.locator('.service-clocks strong')
  await expect(clocks).toHaveText(['5,000 / 5,000', '7m 0.009 s', '7m 0.000 s'])
  await page.getByRole('button', { name: 'p95' }).click()
  await expect(rows.last().locator('.duration')).toHaveText('6m 40.009 s')
  await expect(rows.first().locator('.duration')).toHaveText('6m 40.000 s')
  await expect(clocks).toHaveText(['5,000 / 5,000', '6m 40.009 s', '6m 40.000 s'])
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBeTruthy()

  const sort = page.getByRole('button', { name: 'Slowest clusters first' })
  await sort.click()
  await expect(rows.first()).toContainText('site-0009')
  await page.getByRole('button', { name: 'All', exact: true }).click()
  await expect(rows.first()).toContainText('site-0009')
  await sort.click()
  await expect(rows.first()).toContainText('site-0000')
  await page.setViewportSize({ width: 360, height: 800 })
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBeTruthy()
  await bars.getByText('Metric checks', { exact: true }).click()
  await expect(bars.getByText('Waiting to check · 300,000 rounds')).toBeVisible()
  await expect(bars).toContainText('Mean 17.284 ms · max 402.001 ms')
  await expect(bars).toContainText('17 took at least 1 s')
  await expect(bars).toContainText('1,200 new · 898,800 reused')
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBeTruthy()
  await sort.click()
  await expect(rows.first()).toContainText('site-0009')
  const partial = {
    ...doc,
    options: { ...doc.options, offline: 1 },
    complete: false,
    services: { validatedOnAllClusters: 0, burstToLastMs: empty, pushToLastMs: empty },
    succeeded: 44999,
    failed: 1,
    unconfirmed: 5000,
    confirmedMs: { ...empty, first: 301000, p50: 355000 },
    terminalMs: { ...empty, first: 301000, p50: 355000 },
    parallelism: { ...doc.parallelism, maxSitePeak: 3008 },
    sites: [
      ...sites.slice(0, 8),
      { ...sites[8], succeeded: 4999, failed: 1, confirmedMs: { ...times(8), all: null } },
      {
        ...sites[9],
        succeeded: 0,
        unconfirmed: 5000,
        peakConcurrent: 0,
        confirmedMs: empty,
        terminalMs: empty,
      },
    ],
  }
  const offline = await build(partial)
  expect(offline.status, offline.stderr).toBe(0)
  await page.reload()
  await expect(bars).toContainText('44,999 / 50,000 validated')
  await expect(clocks).toHaveText(['0 / 5,000', 'Incomplete', 'Incomplete'])
  expect((await build({ ...doc, services: { ...doc.services, burstToLastMs: times(0) } })).stderr).toContain(
    'Invalid service clocks',
  )
  await expect(rows.nth(8)).toContainText('1 failed · Last result in 7m 0.008 s')
  await expect(rows.nth(8).locator('.duration')).toHaveText('Incomplete')
  await expect(rows.last()).toContainText('5,000 unconfirmed')
  await expect(rows.last().locator('.duration')).toHaveText('Incomplete')
  await expect(rows.last().locator('.bar')).toHaveCount(0)
  await sort.click()
  await expect(rows.first().locator('.duration')).toHaveText('Incomplete')
  await expect(rows.nth(1).locator('.duration')).toHaveText('Incomplete')
  await expect(rows.nth(2)).toContainText('site-0007')
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBeTruthy()

  const options = await build({
    runs: [
      { ...doc, name: 'main' },
      { ...partial, name: 'offline' },
      { ...doc, name: 'protocol', options: { ...doc.options, profile: 'protocol' } },
      { ...doc, name: 'different-size', options: { ...doc.options, applicationsPerCluster: 6000 } },
    ],
  })
  expect(options.status, options.stderr).toBe(0)
  await page.reload()
  const compare = page.getByRole('button', { name: 'Compare runs' })
  await expect(compare).toHaveAttribute('aria-pressed', 'true')
  await expect(bars.locator('.open-run')).toHaveCount(3)
  await expect(bars).not.toContainText('different-size')
  await expect(bars).toContainText('50,000 / 50,000 acknowledged')
  await expect(bars).toContainText('Incomplete')
  await expect(bars.locator('.bar')).toHaveCount(2)
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBeTruthy()
  await bars.getByRole('button', { name: /hub-only/i }).click()
  await expect(page.getByRole('button', { name: 'Hub only' })).toBeFocused()
  await expect(rows).toHaveCount(0)
  await compare.click()
  await bars.getByRole('button', { name: /offline/ }).click()
  const choose = page.getByRole('combobox', { name: 'Cluster run' })
  await expect(choose).toHaveValue(/offline/)
  await expect(bars).toContainText('44,999 / 50,000 validated')
  await choose.selectOption({ index: 0 })
  await expect(choose).toBeVisible()
  await expect(bars).toContainText('50,000 / 50,000 validated')
  await choose.selectOption({ index: 1 })
  await expect(bars).toContainText('44,999 / 50,000 validated')
  await expect(bars).not.toContainText('50,000 / 50,000 validated')
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBeTruthy()
  const first = {
    ...doc,
    name: 'gate',
    hubSHA256: 'build',
    options: { ...doc.options, hubs: 2 },
    controllerRequests: { renew: { requests: 30, timeouts: 2 } },
    retried: 0,
  }
  const protocol = { ...first, name: 'protocol', options: { ...first.options, profile: 'protocol' } }
  const other = {
    ...protocol,
    name: 'protocol-b',
    options: { ...protocol.options, applicationsPerCluster: 6000 },
  }
  const repeatedTimes = { ...times(0), all: 480000 }
  const group = { processes: 1, samples: 4, peakRSSKiB: 2048, cpuSeconds: 2 }
  const repeat = {
    ...first,
    controllerRequests: { renew: { requests: 30, timeouts: 0 } },
    confirmedMs: repeatedTimes,
    terminalMs: repeatedTimes,
    services: { ...first.services, burstToLastMs: repeatedTimes },
    sites: [...sites.slice(0, 9), { ...sites[9], confirmedMs: repeatedTimes, terminalMs: repeatedTimes }],
    processSamples: {
      driver: group,
      hubs: { ...group, processes: 2 },
      prometheus: { ...group, processes: 10 },
    },
  }
  const pair = {
    runs: [first, protocol, other],
    repeatRuns: [repeat, protocol],
    capacityChecks: [{ ...partial, name: 'capacity-one', label: 'Earlier run' }],
  }
  const joined = await build(pair)
  expect(joined.status, joined.stderr).toBe(0)
  await page.reload()
  const firstResult = page.getByRole('button', { name: 'First result', exact: true })
  const toggleRepeat = page.getByRole('button', { name: 'Repeat', exact: true })
  await expect(firstResult).toHaveAttribute('aria-pressed', 'true')
  await expect(bars.locator('.open-run')).toHaveCount(2)
  await page.getByRole('button', { name: 'Capacity tests' }).click()
  await expect(bars).toContainText('Earlier run')
  await expect(bars).toContainText('5,000 unconfirmed')
  await expect(bars).toContainText('Incomplete')
  await expect(toggleRepeat).toBeHidden()
  await expect(bars.getByRole('region', { name: 'Cluster timings for capacity-one' })).toBeHidden()
  await page.getByRole('button', { name: 'Compare runs' }).click()
  await expect(bars).not.toContainText('Earlier run')
  await expect(bars.locator('.time').first()).toHaveText('7m 0.009 s')
  await expect(bars.locator('.bar').first()).toHaveAttribute('style', /87\.5/)
  await expect(bars.locator('.summary').first()).toContainText('2 lease renewal timeouts · 0 jobs re-leased')
  await toggleRepeat.click()
  await expect(bars.locator('.time').first()).toHaveText('8m 0.000 s')
  await expect(bars.locator('.bar').first()).toHaveAttribute('style', /100%/)
  await expect(bars.locator('.summary').first()).not.toContainText('lease renewal')
  await bars.getByRole('button', { name: 'A/B', exact: true }).click()
  await expect(toggleRepeat).toHaveAttribute('aria-pressed', 'true')
  await expect(bars.locator('.cluster-row .duration').last()).toHaveText('8m 0.000 s')
  await bars.getByText('Process samples', { exact: true }).click()
  await expect(bars).toContainText('Hubs × 2')
  await expect(bars).toContainText('2 MiB peak · 2 CPU seconds')
  await expect(bars).toContainText('PostgreSQL is excluded')
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBeTruthy()
  await sort.click()
  await firstResult.click()
  await expect(bars.locator('.cluster-row:not(.heading)').first()).toContainText('site-0009')
  await expect(bars.locator('.cluster-row:not(.heading)').first()).toContainText('7m 0.009 s')
  await expect(bars).not.toContainText('Process samples')
  await compare.click()
  await toggleRepeat.click()
  await bars.getByRole('button', { name: /hub-only/i }).click()
  await expect(bars).not.toContainText('protocol-b')
  await expect(bars).toContainText('ACKs')
  await firstResult.click()
  await expect(bars).toContainText('protocol-b')
  for (const invalid of [
    [repeat, repeat],
    [{ ...repeat, name: 'missing' }],
    [{ ...repeat, hubSHA256: 'foreign' }],
    [{ ...repeat, options: protocol.options }],
  ])
    expect((await build({ ...pair, repeatRuns: invalid })).status).not.toBe(0)
  expect(
    (await build({ ...pair, repeatRuns: [{ ...repeat, processSamples: { driver: group } }] })).stderr,
  ).toContain('Invalid process sample')
  expect(
    (await build({ ...first, controllerRequests: { renew: { requests: 2, timeouts: 3 } } })).stderr,
  ).toContain('Invalid lease counters')
  // A caller can repeat local workloads without creating an archive.
  // Match the original file name even when the second group changes order.
  await mkdir(resolve(cwd, 'again'))
  const inputs = {
    'load-main.json': { ...first, started: '2026-01-01T12:00:00Z' },
    'load-wire.json': { ...protocol, started: '2026-01-01T13:00:00Z' },
    'again/load-main.json': { ...repeat, started: '2026-01-01T14:00:00Z' },
    'again/load-wire.json': { ...protocol, started: '2026-01-01T15:00:00Z' },
  }
  for (const [file, input] of Object.entries(inputs))
    await writeFile(resolve(cwd, file), JSON.stringify(input))
  const report = (...paths: string[]) =>
    spawnSync(process.execPath, [resolve('scripts/load-report.mjs'), ...paths], { cwd, encoding: 'utf8' })
  const local = report(
    'load-main.json',
    'load-wire.json',
    '--repeat',
    'again/load-wire.json',
    'again/load-main.json',
  )
  expect(local.status, local.stderr).toBe(0)
  await page.reload()
  await expect(bars.locator('.time').first()).toHaveText('7m 0.009 s')
  await toggleRepeat.click()
  await expect(bars.locator('.time').first()).toHaveText('8m 0.000 s')
  for (const args of [
    ['load-main.json', '--repeat', 'load-main.json'],
    ['load-main.json', '--repeat', 'again/load-wire.json'],
    ['load-main.json', '--repeat'],
    ['load-main.json', '--repeat', 'again/load-main.json', 'again/load-main.json'],
    ['load-main.json', 'load-wire.json', '--repeat', 'again/load-wire.json', 'again/load-wire.json'],
  ])
    expect(report(...args).status).not.toBe(0)
  const reordered = { ...repeat, sites: [...repeat.sites].reverse() }
  expect((await build({ ...pair, repeatRuns: [reordered] })).stderr).toContain('Mismatched cluster list')
  for (const invalid of [
    { ...doc, sites: sites.slice(0, 9) },
    { ...doc, sites: [...sites.slice(0, 9), sites[0]] },
    { ...doc, confirmedMs: { ...doc.confirmedMs, all: 420008 } },
    { ...doc, parallelism: { ...doc.parallelism, maxSitePeak: 3010 } },
    { ...doc, unconfirmed: 1 },
    { ...partial, sites: [...partial.sites.slice(0, 9), sites[9]] },
  ])
    expect((await build(invalid)).stderr).toContain('Invalid cluster breakdown')
  expect((await build({ ...doc, metrics: { ...doc.metrics, staleChecks: -1 } })).stderr).toContain(
    'Invalid sampling metrics',
  )
  for (const change of [{ ...round, maxMicros: 11 }, { ...round, atLeastFifteenSeconds: 99 }, undefined]) {
    expect((await build({ ...doc, metrics: { ...doc.metrics, query: change } })).stderr).toContain(
      'Invalid observation timings',
    )
  }
  for (const [cause, reason] of [
    ['interrupted', 'Test interrupted'],
    ['deadline_exceeded', 'Test deadline reached'],
  ]) {
    const stopped = await build({ ...partial, failures: { [cause]: 1 } })
    expect(stopped.status, stopped.stderr).toBe(0)
    await page.reload()
    await expect(bars).toContainText(reason)
    await expect(bars).toContainText('5,000 unconfirmed')
  }
  const controllerOnly = await build({ ...doc, options: { ...doc.options, prometheusWorkersPerCluster: 0 } })
  expect(controllerOnly.status, controllerOnly.stderr).toBe(0)
  await page.reload()
  await expect(bars).toContainText('Longest sampling wait 2.200 s')
  expect((await build({ ...doc, options: { ...doc.options, prometheusWorkers: 8 } })).stderr).toContain(
    'Invalid sampling limit',
  )
})
