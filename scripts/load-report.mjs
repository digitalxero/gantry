// Assemble an offline chart from explicit receipts. Never mix old dist files
// into a new comparison implicitly or include raw queries, targets or logs.
import { readFile, writeFile, mkdir } from 'node:fs/promises'
import { basename } from 'node:path'
import { isDeepStrictEqual } from 'node:util'

const runs = []
const count = (n) => Number.isSafeInteger(n) && n >= 0
function validate(row) {
  const { name, total, passed, failed, ms } = row
  if (!count(total) || !total || !count(passed) || !count(failed) || passed + failed > total)
    throw Error(`Invalid destination counts in ${name}`)
  if (row.terminal != null && (!count(row.terminal) || passed + failed !== total))
    throw Error(`Invalid terminal milestone for ${name}`)
  if (
    row.rollback != null &&
    (!count(row.rollback) || !failed || (row.terminal != null && row.rollback > row.terminal))
  )
    throw Error(`Invalid rollback milestone for ${name}`)
  let last = 0
  for (const [key, percent] of Object.entries({ first: 0, p50: 50, p95: 95, p99: 99, all: 100 })) {
    if (row.profile === 'kind' && key !== 'all') continue
    const reached = passed >= Math.max(1, Math.ceil((total * percent) / 100))
    if (reached ? !count(ms[key]) || ms[key] < last : ms[key] !== null)
      throw Error(`Invalid ${key} milestone for ${name}`)
    last = ms[key]
  }
}

function add(row) {
  validate(row)
  runs.push(row)
}

// Cluster rows and the overall result use the same burst clock. A site with
// missing or failed work must remain visible, even at the All milestone.
function clusters(doc, id) {
  const o = doc.options
  if (doc.sites === undefined) return
  const invalid = () => {
    throw Error(`Invalid cluster breakdown in ${id}`)
  }
  if (!Array.isArray(doc.sites) || doc.sites.length !== o.clusters) invalid()
  const names = new Set()
  const sites = doc.sites.map((s) => {
    if (
      !s ||
      typeof s.cluster !== 'string' ||
      !s.cluster ||
      names.has(s.cluster) ||
      s.expected !== o.changes ||
      !count(s.peakConcurrent) ||
      s.peakConcurrent > s.expected ||
      !count(s.unconfirmed) ||
      s.succeeded + s.failed + s.unconfirmed !== s.expected ||
      !s.terminalMs ||
      !s.confirmedMs
    )
      invalid()
    names.add(s.cluster)
    const row = {
      name: s.cluster,
      total: s.expected,
      passed: s.succeeded,
      failed: s.failed,
      peak: s.peakConcurrent,
      ms: s.confirmedMs,
      terminal: s.terminalMs.all,
    }
    validate(row)
    validate({ ...row, ms: s.terminalMs, passed: s.succeeded + s.failed, failed: 0 })
    if (row.ms.all != null && row.ms.all !== row.terminal) invalid()
    return row
  })
  const sum = (key) => sites.reduce((n, s) => n + s[key], 0)
  const starts = sites.flatMap((s) => (s.ms.first === null ? [] : [s.ms.first]))
  if (
    sum('passed') !== doc.succeeded ||
    sum('failed') !== doc.failed ||
    doc.unconfirmed !== doc.expected - doc.failed - doc.succeeded ||
    doc.confirmedMs.first !== (starts.length ? Math.min(...starts) : null) ||
    doc.confirmedMs.all !==
      (sites.every((s) => s.ms.all != null) ? Math.max(...sites.map((s) => s.ms.all)) : null) ||
    doc.terminalMs?.all !==
      (sites.every((s) => s.terminal != null) ? Math.max(...sites.map((s) => s.terminal)) : null)
  )
    invalid()
  if (doc.parallelism) {
    const peaks = sites.slice(0, o.clusters - (o.offline ?? 0)).map((s) => s.peak)
    if (
      Math.min(...peaks) !== doc.parallelism.minSitePeak ||
      Math.max(...peaks) !== doc.parallelism.maxSitePeak ||
      peaks.filter((n) => n === o.changes).length !== doc.parallelism.sitesAtFullOverlap
    )
      invalid()
  }
  if (o.clusters > 1 && o.clusters <= 100 && o.changes > 1) return sites
}

function serviceClocks(doc, id) {
  if (!doc.services) return
  const { validatedOnAllClusters: passed, burstToLastMs: burst, pushToLastMs: push } = doc.services
  const o = doc.options
  const invalid = () => {
    throw Error(`Invalid service clocks in ${id}`)
  }
  if (
    !burst ||
    !push ||
    burst.all !== doc.confirmedMs.all ||
    passed * o.clusters > doc.succeeded ||
    o.changes - passed > doc.expected - doc.succeeded
  )
    invalid()
  for (const ms of [burst, push]) validate({ name: id, total: o.changes, passed, failed: 0, ms })
  for (const k of ['first', 'p50', 'p95', 'p99', 'all']) if (push[k] > burst[k]) invalid()
  if (doc.changes?.length === o.changes && doc.changes.every((c) => 'pushToLastMs' in c)) {
    const complete = doc.changes.filter((c) => c.confirmedMs.all != null)
    if (
      complete.length !== passed ||
      doc.changes.some((c) => {
        if (c.confirmedMs.all == null) return c.pushToLastMs !== null
        return (
          !count(c.pushToLastMs) ||
          !count(c.pushStartedMs) ||
          c.pushStartedMs > c.pushResponseMs ||
          ![0, 1].includes(c.confirmedMs.all - c.pushStartedMs - c.pushToLastMs)
        )
      })
    )
      invalid()
    const ends = complete.map((c) => c.confirmedMs.all).sort((a, b) => a - b)
    const durations = complete.map((c) => c.pushToLastMs).sort((a, b) => a - b)
    for (const [key, pct] of Object.entries({ first: 0, p50: 50, p95: 95, p99: 99, all: 100 })) {
      const i = Math.max(0, Math.ceil((o.changes * pct) / 100) - 1)
      if ((ends[i] ?? null) !== burst[key] || (durations[i] ?? null) !== push[key]) invalid()
    }
  }
  if (o.changes > 1 && o.clusters > 1) return { passed, total: o.changes, burst, push }
}

// The wave uses one common enqueue clock. Keep only relative times, never
// the raw policy, API bodies or controller identifiers in the offline page.
function serviceTimeline(wave, id) {
  let items = wave.timeline
  if (wave.releases) {
    const start = Math.min(...wave.releases.map((r) => r.created))
    items = wave.releases.map((r) => {
      const t = r.targets?.[0]
      const p = t?.progress
      return {
        name: r.application,
        claimed: t?.firstClaim - start,
        preview: p?.preview ? p.preview.started - start : null,
        live: p?.live?.started - start,
        approved: p?.approvedAt - start,
        done: t?.finished - start,
      }
    })
  }
  if (!items) return
  const invalid = () => {
    throw Error(`Invalid service timeline in ${id}`)
  }
  if (!Array.isArray(items) || items.length !== wave.services || !items.length) invalid()
  const times = items
    .map(({ name, claimed, preview, live, approved, done }) => {
      if (
        typeof name !== 'string' ||
        !name ||
        ![claimed, live, approved, done].every(count) ||
        claimed > live ||
        live >= approved ||
        approved > done ||
        (wave.wave === 'install' ? preview !== null : !count(preview) || preview < claimed || preview >= live)
      )
        invalid()
      return { name, claimed, preview, live, approved, done }
    })
    .sort((a, b) => a.done - b.done || a.name.localeCompare(b.name))
  const overlap = Math.min(...times.map((t) => t.approved)) - Math.max(...times.map((t) => t.live))
  if (
    overlap <= 0 ||
    (wave.analysisOverlapMs != null && wave.analysisOverlapMs !== overlap) ||
    new Set(times.map((t) => t.name)).size !== times.length ||
    times[0].done - Math.max(...times.map((t) => t.live)) !== wave.liveOverlapMs ||
    (wave.wave === 'update' &&
      Math.min(...times.map((t) => t.live)) <= Math.max(...times.map((t) => t.preview)))
  )
    invalid()
  for (const [key, pct] of Object.entries({ first: 0, p50: 50, p95: 95, p99: 99, all: 100 })) {
    const rank = Math.max(1, Math.ceil((times.length * pct) / 100))
    if (times[rank - 1].done !== wave.validatedMs?.[key]) invalid()
  }
  return { timeline: times, analysisOverlap: overlap }
}

function project(doc, id, repeat) {
  if (doc.kindClusters === 1 && Array.isArray(doc.waves)) {
    for (const wave of doc.waves) {
      if (
        !['install', 'update'].includes(wave.wave) ||
        !count(wave.liveOverlapMs) ||
        !wave.liveOverlapMs ||
        !count(wave.changeToValidatedObservedMs) ||
        wave.changeToValidatedObservedMs < wave.validatedMs?.all
      )
        throw Error(`Invalid live deployment wave in ${id}`)
      if (
        wave.releases &&
        (wave.releases.length !== wave.services ||
          wave.releases.some((r) => r.succeeded !== 1 || r.total !== 1))
      )
        throw Error(`Incomplete wave in ${id}`)
      add({
        profile: 'services',
        id: doc.cluster,
        name: wave.wave === 'install' ? 'First install' : 'A/B update',
        total: wave.services,
        passed: wave.services,
        failed: 0,
        ms: wave.validatedMs,
        info: `${wave.services} services live together`,
        external: wave.changeToValidatedObservedMs,
        overlap: wave.liveOverlapMs,
        ...serviceTimeline(wave, id),
      })
    }
    return
  }
  if (doc.kindClusters && Array.isArray(doc.releases)) {
    for (const r of doc.releases) {
      const title =
        { fleet: 'Healthy push', partial: 'One site unhealthy', recovered: 'Recovery' }[r.mode] ?? r.mode
      add({
        profile: 'kind',
        name: title,
        total: r.total,
        passed: r.succeeded,
        failed: r.failed,
        ms: { all: r.changeToValidatedObservedMs },
        info: `${doc.kindClusters} kind cluster${doc.kindClusters === 1 ? '' : 's'}`,
        terminal: r.changeToTerminalObservedMs,
        rollback: r.changeToRollbackObservedMs,
        id,
      })
    }
    return
  }
  const row = loadRow(doc, id)
  if (repeat) {
    if (!row.shape || !isDeepStrictEqual(doc.options, repeat.options) || doc.hubSHA256 !== repeat.hubSHA256)
      throw Error(`Mismatched repeat for ${id}`)
    row.repeat = loadRow(repeat, id)
    validate(row.repeat)
    if (
      row.shape !== row.repeat.shape ||
      !isDeepStrictEqual(
        row.byCluster.map((s) => s.name),
        row.repeat.byCluster.map((s) => s.name),
      )
    )
      throw Error(`Mismatched cluster list for ${id}`)
  }
  add(row)
}

// Local suites may include a separate process sampler. Include only
// the known process groups, without host or process identifiers.
function resources(doc, id) {
  if (!doc.processSamples) return
  const o = doc.options
  const groups = [
    ['hubs', 'Hubs', o.hubs],
    ['driver', 'Driver', 1],
  ]
  if (o.profile === 'prometheus') groups.push(['prometheus', 'Prometheus', o.prometheusServers])
  return groups.map(([key, name, expected]) => {
    const g = doc.processSamples[key]
    if (
      !g ||
      !count(expected) ||
      !expected ||
      g.processes !== expected ||
      !count(g.peakRSSKiB) ||
      !g.peakRSSKiB ||
      !count(g.samples) ||
      !g.samples ||
      !Number.isFinite(g.cpuSeconds) ||
      g.cpuSeconds < 0
    )
      throw Error(`Invalid process sample in ${id}`)
    return { name, processes: g.processes, peakRSSKiB: g.peakRSSKiB, cpuSeconds: g.cpuSeconds }
  })
}

function roundTimings(m, id) {
  if (!m || [m.admission, m.query, m.decision].every((s) => s === undefined)) return
  const invalid = () => {
    throw Error(`Invalid observation timings in ${id}`)
  }
  const stages = [
    ['Waiting to check', m.admission],
    ['PromQL queries', m.query],
    ['Hub decision', m.decision],
  ].map(([name, v]) => {
    if (!v) invalid()
    const { count: rounds, meanMicros, maxMicros, atLeastOneSecond, atLeastFifteenSeconds } = v
    if (
      ![rounds, meanMicros, maxMicros, atLeastOneSecond, atLeastFifteenSeconds].every(count) ||
      meanMicros > maxMicros ||
      atLeastFifteenSeconds > atLeastOneSecond ||
      atLeastOneSecond > rounds ||
      (!rounds && maxMicros) ||
      maxMicros >= 1000000 !== atLeastOneSecond > 0 ||
      maxMicros >= 15000000 !== atLeastFifteenSeconds > 0
    )
      invalid()
    return { name, rounds, meanMicros, maxMicros, atLeastOneSecond, atLeastFifteenSeconds }
  })
  const { newQueryConnections: fresh, reusedQueryConnections: reused } = m
  if (![fresh, reused].every(count)) invalid()
  return { stages, fresh, reused }
}

function loadRow(doc, id) {
  const o = doc.options
  if (
    !['protocol', 'kubernetes', 'prometheus'].includes(o?.profile) ||
    !count(o.clusters) ||
    !count(o.changes) ||
    !count(o.budgetMs ?? 0) ||
    !count(o.applicationsPerCluster) ||
    o.applicationsPerCluster < o.changes ||
    o.clusters * o.changes !== doc.expected
  )
    throw Error(`Expected a Gantry load or rollout receipt in ${id}`)
  const fmt = (n) => n.toLocaleString('en-US')
  const apps = o.changes === 1 ? 'One app' : `${fmt(o.changes)} apps`
  const details = [
    `${o.clusters.toLocaleString('en-US')} site${o.clusters === 1 ? '' : 's'}`,
    `${fmt(o.applicationsPerCluster)} apps/site`,
  ]
  if (o.profile === 'prometheus') {
    const {
      queries,
      unavailable = 0,
      staleChecks = 0,
      repeatLiveWindows = 0,
      maxObservationWaitMs = 0,
    } = doc.metrics ?? {}
    if (![queries, unavailable, staleChecks, repeatLiveWindows, maxObservationWaitMs].every(count))
      throw Error(`Invalid sampling metrics in ${id}`)
    details.push(`${fmt(queries)} queries`)
    if (o.prometheusWorkersPerCluster) {
      if (
        o.prometheusWorkers ||
        !count(o.prometheusWorkersPerCluster) ||
        o.prometheusWorkersPerCluster > o.changes
      )
        throw Error(`Invalid sampling limit in ${id}`)
      details.push(`${o.prometheusWorkersPerCluster} sampling workers per cluster`)
      if (o.prometheusServers === o.clusters) details.push('Dedicated Prometheus per cluster')
    } else if (o.prometheusWorkers) {
      if (!count(o.prometheusWorkers) || o.prometheusWorkers > doc.expected)
        throw Error(`Invalid sampling limit in ${id}`)
      details.push(`${o.prometheusWorkers} sampling workers`)
    } else if (o.changes > 1 && o.clusters > 1) details.push('No shared sampling limit')
    if (o.accelerated) details.push('short windows')
    if (unavailable) details.push(`${fmt(unavailable)} unavailable`)
    if (staleChecks) details.push(`${fmt(staleChecks)} stale readings`)
    if (repeatLiveWindows) details.push(`${fmt(repeatLiveWindows)} repeated live windows`)
  } else if (o.profile === 'kubernetes') {
    details.push(`${o.executionSlots} workers`)
  } else {
    details.push(`${o.replicas} replica${o.replicas === 1 ? '' : 's'} per site`)
    if (o.offline) details.push(`${o.offline} offline`)
    if (doc.receiptRetries) details.push(`${doc.receiptRetries} ACK retries`)
  }
  const renewals = doc.controllerRequests?.renew
  if (
    renewals &&
    (!count(renewals.requests) || !count(renewals.timeouts) || renewals.timeouts > renewals.requests)
  )
    throw Error(`Invalid lease counters in ${id}`)
  if (!count(doc.retried ?? 0) || doc.retried > doc.expected) throw Error(`Invalid retry count in ${id}`)
  const strategy = o.strategy === 'ab' ? 'A/B' : 'Blue/green'
  const health = o.unhealthy ? ` · ${o.unhealthy} unhealthy cluster${o.unhealthy === 1 ? '' : 's'}` : ''
  if (o.changes > 1 && doc.parallelism) {
    const { minSitePeak: low, maxSitePeak: high, sitesAtFullOverlap: full } = doc.parallelism
    if (
      ![low, high, full].every(count) ||
      high < low ||
      high > o.changes ||
      full > o.clusters - (o.offline ?? 0)
    )
      throw Error(`Invalid overlap in ${id}`)
    details.push(`${low === high ? fmt(low) : fmt(low) + '–' + fmt(high)} concurrent per site`)
  }
  let byService
  const byCluster = clusters(doc, id)
  const burst = o.profile === 'prometheus' && o.changes > 1
  const dense = byCluster && o.changes >= 1000
  if (
    o.changes > 1 &&
    doc.complete &&
    doc.changes?.length === o.changes &&
    doc.changes.every((c) => c.confirmedMs)
  ) {
    const ordered = [...doc.changes].sort((a, b) => a.confirmedMs.all - b.confirmedMs.all)
    if (ordered.at(-1).confirmedMs.all !== doc.confirmedMs.all)
      throw Error(`Inconsistent last application in ${id}`)
    if (o.changes <= 200) byService = ordered.map((c) => ({ name: c.application, ms: c.confirmedMs }))
  }
  return {
    byService,
    byCluster,
    clocks: serviceClocks(doc, id),
    resources: resources(doc, id),
    shortName: dense ? (burst ? strategy + health : 'Hub-only delivery') : undefined,
    shape:
      dense && (burst || o.profile === 'protocol')
        ? [o.clusters, o.applicationsPerCluster, o.changes].join('/')
        : undefined,
    profile: burst ? (dense ? 'clusters' : 'burst') : o.profile,
    id,
    name: dense
      ? `${o.clusters} clusters × ${fmt(o.changes)} ${burst ? strategy : o.profile === 'protocol' ? 'hub-only' : 'Git + Helm'} updates${health}`
      : burst
        ? `${strategy} · ${apps}${health}`
        : o.profile === 'prometheus'
          ? strategy + health
          : apps,
    info: details.join(' · '),
    total: doc.expected,
    passed: doc.succeeded,
    failed: doc.failed,
    ms: doc.confirmedMs,
    budget: o.budgetMs,
    renewalTimeouts: renewals?.timeouts,
    retried: doc.retried,
    terminal: doc.terminalMs?.all,
    samplingWait: o.profile === 'prometheus' ? doc.metrics.maxObservationWaitMs : undefined,
    timings: o.profile === 'prometheus' ? roundTimings(doc.metrics, id) : undefined,
    interrupted: doc.failures?.interrupted === 1,
    deadlineExceeded: doc.failures?.deadline_exceeded === 1,
    analysisTimeouts: doc.failures?.analysis_timeout,
    rollback: doc.metrics?.rollbackMs?.all,
    invalid: !doc.complete && doc.succeeded === doc.expected,
  }
}
function projectArchive(doc) {
  const repeats = new Map()
  for (const repeat of doc.repeatRuns ?? []) {
    if (repeats.has(repeat.name) || doc.runs.filter((r) => r.name === repeat.name && r.options).length !== 1)
      throw Error(`Unpaired repeat for ${repeat.name}`)
    repeats.set(repeat.name, repeat)
  }
  for (const run of doc.runs) project(run, run.name, repeats.get(run.name))
  // Keep saturation tests, earlier builds and deliberately restricted inputs
  // out of the primary workload comparison and all paired repeat statistics.
  for (const run of doc.capacityChecks ?? []) {
    const row = loadRow(run, run.name)
    if (row.profile !== 'clusters' || typeof run.label !== 'string' || !run.label.trim())
      throw Error(`Invalid capacity check for ${run.name}`)
    add({ ...row, shape: undefined, profile: 'capacity', name: run.label })
  }
}

const read = async (path) => JSON.parse(await readFile(path, 'utf8'))
const runName = (path) => basename(path, '.json').replace(/^load-/, '')
const paths = process.argv.slice(2)
const split = paths.indexOf('--repeat')
if (split < 0) {
  for (const path of paths) {
    const doc = await read(path)
    if (Array.isArray(doc.runs)) projectArchive(doc)
    else project(doc, runName(path))
  }
} else {
  // Pair by file name, so shell expansion order cannot swap two strategies.
  const first = paths.slice(0, split)
  const second = paths.slice(split + 1)
  const repeats = new Map(second.map((path) => [runName(path), path]))
  if (
    !first.length ||
    repeats.size !== second.length ||
    first.length !== second.length ||
    second.includes('--repeat')
  )
    throw Error('Supply two equal sets of named load receipts separated by --repeat')
  for (const path of first) {
    const id = runName(path)
    const match = repeats.get(id)
    if (!match) throw Error(`Unpaired repeat for ${id}`)
    repeats.delete(id)
    const original = await read(path)
    const repeated = await read(match)
    if (
      !original.options ||
      !repeated.options ||
      !original.hubSHA256 ||
      original.kindClusters ||
      repeated.kindClusters
    )
      throw Error('Use --repeat with raw load receipts from two runs of the same workload')
    if (original.started && original.started === repeated.started)
      throw Error(`Repeated the same receipt for ${id}`)
    project(original, id, repeated)
  }
}

if (!runs.length) throw Error('Supply one or more files, e.g. task load:report -- dist/load-protocol.json')
const template = await readFile(new URL('./load-report.html', import.meta.url), 'utf8')
const html = template.replace('/* RECEIPTS */', () => JSON.stringify(runs).replaceAll('<', '\\u003c'))
await mkdir('dist', { recursive: true })
await writeFile('dist/load-report.html', html, { mode: 0o600 })
console.log(`Wrote dist/load-report.html with ${runs.length} results`)
