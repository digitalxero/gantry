import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  findCluster,
  makeFleet,
  restoreFleet,
  reviewDeployment,
  run,
  releases,
  providers,
  type Fleet,
  type Release,
  type Command,
} from '../prototype/model.ts'
import {
  addLabels,
  allLabels,
  checkLabels,
  formatLabel,
  groupItems,
  matching,
  parseLabels,
  targetFilters,
} from '../prototype/labels.ts'

function change(fleet: Fleet, cmd: Command) {
  const result = run(fleet, cmd)
  assert.ok(!result.error, result.message)
  return result.fleet
}
const dev = parseLabels('environment=dev')!
const release: Release = { filters: dev, chart: 'checkout-api', sha: releases['checkout-api'][0].sha }
const ids = ['dev-0', 'dev-1', 'dev-2']
function deploy(fleet: Fleet, request = release, confirmation = '') {
  return {
    kind: 'deploy',
    release: request,
    proof: reviewDeployment(fleet, request).proof,
    confirmation,
  } as const
}

test('labels include identity, support pasted filters, combine different keys, and allow alternate values', () => {
  const { clusters } = makeFleet()
  const chips = parseLabels('environment = dev, team=shipping  cluster=dev-1')!
  assert.deepEqual(chips.map(formatLabel), ['environment=dev', 'team=shipping', 'cluster=dev-1'])
  assert.deepEqual(
    matching(clusters, dev).map((c) => c.id),
    ids,
  )
  assert.deepEqual(
    matching(clusters, chips.slice(0, 2)).map((c) => c.id),
    ids.slice(0, 2),
  )
  assert.deepEqual(
    matching(clusters, chips).map((c) => c.id),
    ['dev-1'],
  )
  const multiple = addLabels(chips, parseLabels('cluster=dev-0 team=shipping')!)
  assert.equal(multiple.length, 4)
  assert.deepEqual(
    matching(clusters, multiple).map((c) => c.id),
    ids.slice(0, 2),
  )
  assert.deepEqual(matching(clusters, parseLabels('environment=prod cluster=dev-1')!), [])
  assert.deepEqual(matching(clusters, parseLabels('constructor=foo')!), [])
  assert.equal(allLabels(clusters[4]).region, 'sao-paulo')
  assert.equal(parseLabels('environment='), undefined)
  assert.equal(parseLabels('foo=bar,bad==x'), undefined)
  assert.deepEqual(targetFilters(clusters, dev, [clusters[6]]), [{ key: 'cluster', value: 'dev-0' }])
})

test('custom labels regroup clusters automatically. Missing labels have their own group', () => {
  const fleet = makeFleet()
  const labels = parseLabels('environment=dev example.org/cost-center=lab-1')!
  const next = change(fleet, { kind: 'labels', id: 'dev-au', labels })
  const groups = groupItems(next.clusters, 'example.org/cost-center', (x) => x)
  assert.deepEqual(
    groups.map(([v, rows]) => [v, rows.length]),
    [
      ['lab-1', 1],
      ['', 8],
    ],
  )
  assert.equal(matching(next.clusters, dev).length, 4)
  assert.equal(matching(fleet.clusters, dev).length, 3)
  assert.match(next.audit[0].detail, /sandbox.*example.org\/cost-center=lab-1/)
  for (const reserved of ['cluster', 'provider', 'region']) {
    assert.equal(
      run(fleet, { kind: 'labels', id: 'dev-au', labels: [{ key: reserved, value: 'other' }] }).error,
      true,
    )
  }
  assert.ok(checkLabels([...dev, ...dev]))
  assert.ok(checkLabels([{ key: 'empty', value: '' }]))
  assert.equal(checkLabels([]), undefined)
  const viewer = change(fleet, { kind: 'login', person: 'audit', provider: providers[0] })
  assert.equal(run(viewer, { kind: 'labels', id: 'dev-au', labels }).error, true)
})

test('existing local fleet state upgrades in place without losing history, controller state or label removals', () => {
  const edited = change(makeFleet(20), { kind: 'push', id: 'prod-us-east', chart: 'gateway' })
  const old = JSON.parse(JSON.stringify(edited)) as Fleet
  old.clusters = old.clusters.slice(0, 6)
  for (const c of old.clusters) Reflect.deleteProperty(c, 'labels')
  old.deliveries = old.deliveries.slice(0, 7)
  old.audit = old.audit.filter((e) => !e.id || !ids.includes(e.id))
  const restored = restoreFleet(old, 20)
  assert.deepEqual(restored, edited)
  const removed = change(edited, { kind: 'labels', id: 'dev-1', labels: [] })
  assert.deepEqual(restoreFleet(removed), removed)
})

test('one dev app release delivers one SHA to three clusters, retaining other charts and all controllers', () => {
  const f = makeFleet()
  const next = change(f, deploy(f))
  for (const c of next.clusters) {
    const original = findCluster(f, c.id)
    if (ids.includes(c.id)) {
      assert.deepEqual(c, { ...original, revisions: { ...original.revisions, [release.chart]: release.sha } })
    } else assert.deepEqual(c, original)
  }
  const events = next.deliveries.slice(0, 3)
  assert.equal(new Set(events.map((e) => e.sha)).size, 1)
  assert.equal(new Set(events.map((e) => e.batch)).size, 1)
  assert.equal(new Set(events.map((e) => e.seq)).size, 3)
  assert.ok(next.audit.slice(0, 3).every((e) => e.detail.includes('environment=dev')))
  assert.equal(reviewDeployment(next, release).changes.length, 0)
  assert.equal(run(next, deploy(next)).error, true)
})

test('paused targets queue and resume the same commit, including a newer change after a pending one', () => {
  const paused = change(makeFleet(), { kind: 'pause', id: 'dev-0' })
  const after = change(paused, deploy(paused))
  assert.deepEqual(findCluster(after, 'dev-0'), findCluster(paused, 'dev-0'))
  assert.equal(reviewDeployment(after, release).targets[0].state, 'Already queued')
  const another = { ...release, sha: releases['checkout-api'][1].sha }
  const updated = change(after, deploy(after, another))
  const resumed = change(updated, { kind: 'pause', id: 'dev-0' })
  assert.ok(matching(resumed.clusters, dev).every((c) => c.revisions[release.chart] === another.sha))
  assert.equal(resumed.deliveries.filter((d) => d.status === 'Queued').length, 0)
})

test('a denied cluster blocks the entire batch. Relabeling never drops production safeguards', () => {
  const base = change(makeFleet(), { kind: 'labels', id: 'prod-us-east', labels: dev })
  const denied = change(base, { kind: 'login', provider: providers[0], person: 'release' })
  assert.equal(reviewDeployment(denied, release).denied, 1)
  const result = run(denied, deploy(denied))
  assert.equal(result.error, true)
  assert.strictEqual(result.fleet, denied)
  assert.equal(reviewDeployment(base, release).production, 1)
  assert.equal(run(base, deploy(base)).error, true)
  assert.equal(run(base, deploy(base, release, 'production')).error, undefined)
})

test('an empty or stale deployment never widens into a fleet operation', () => {
  const base = makeFleet()
  for (const filters of [[], parseLabels('team=missing')!, [{ key: 'environment', value: '' }]]) {
    assert.equal(run(base, deploy(base, { ...release, filters })).error, true)
  }
  assert.equal(run(base, deploy(base, { ...release, sha: 'unknown' })).error, true)
  for (const cmd of [
    { kind: 'labels', id: 'dev-au', labels: dev },
    { kind: 'labels', id: 'dev-1', labels: [] },
    { kind: 'pause', id: 'dev-2' },
    { kind: 'push', id: 'dev-0', chart: 'checkout-api' },
  ] satisfies Command[]) {
    const updated = change(base, cmd)
    const result = run(updated, deploy(base))
    assert.match(result.message, /changed/)
    assert.strictEqual(result.fleet, updated)
  }
})
