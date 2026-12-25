import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  can,
  charts,
  defaultId,
  findCluster,
  makeFleet,
  places,
  preview,
  primaryApp,
  providers,
  revisionKey,
  run,
  status,
  versions,
  type ClusterID,
  type Command,
  type Fleet,
  type Version,
} from '../prototype/model.ts'

function commit(fleet: Fleet, command: Command) {
  const res = run(fleet, command)
  assert.ok(!res.error, res.message)
  return res.fleet
}
function plan(fleet: Fleet, id: ClusterID, version: Version, pinned: boolean) {
  return {
    kind: 'upgrade',
    id,
    to: { version, pinned },
    proof: revisionKey(findCluster(fleet, id)),
    confirmation: id,
  } as const
}

test('identical chart inputs expose the two absent bindings and one harmless label change', () => {
  const c = findCluster(makeFleet())
  const result = preview(c, { version: '4.0.0', pinned: false })
  assert.equal(result.files.length, charts.length)
  assert.deepEqual(result.removed, ['SERVER_PORT', 'SESSION_STORE'])
  assert.equal(result.count, 2)
  assert.equal(result.blocked, true)
  const deletions = result.files[0].lines
    .filter((l) => l.mark === '-')
    .map((l) => l.text)
    .join('\n')
  assert.match(deletions, /name: SERVER_PORT/)
  assert.match(deletions, /secretKeyRef/)
  assert.doesNotMatch(deletions, /image:|LOG_LEVEL/)
  assert.deepEqual(
    result.files.filter((f) => f.changed).map((f) => f.chart),
    [primaryApp, 'billing-worker'],
  )
  const patched = preview(c, { version: '4.0.0', pinned: true })
  assert.equal(patched.count, 1)
  assert.equal(patched.blocked, false)
  assert.deepEqual(
    patched.files.filter((f) => f.changed).map((f) => f.chart),
    ['billing-worker'],
  )
  assert.equal(preview(c, { version: '3.4.9', pinned: false }).count, 0)
})

test('block a direct unsafe action, require the exact production destination and reject stale previews', () => {
  const base = makeFleet()
  const bad = run(base, plan(base, defaultId, '4.0.0', false))
  assert.equal(bad.error, true)
  assert.strictEqual(bad.fleet, base)
  const prod = plan(base, 'prod-us-east', '4.0.0', true)
  assert.equal(run(base, { ...prod, confirmation: 'prod-eu-west' }).error, true)
  const changed = commit(base, { kind: 'push', id: prod.id, chart: 'gateway' })
  assert.match(run(changed, prod).message, /Inputs changed/)
  assert.strictEqual(run(changed, prod).fleet, changed)
  assert.equal(findCluster(changed, prod.id).version, '3.4.8')
})

test('every target can change version without mutating another cluster or the original snapshot', () => {
  for (const { id } of places) {
    for (const version of versions) {
      const base = makeFleet(0)
      const c = findCluster(base, id)
      if (c.version === version) continue
      const after = commit(base, plan(base, id, version, version === '4.0.0'))
      assert.equal(findCluster(after, id).version, version)
      assert.deepEqual(findCluster(after, id).previous, { version: c.version, pinned: c.pinned })
      assert.deepEqual(
        after.clusters.filter((x) => x.id !== id),
        base.clusters.filter((x) => x.id !== id),
      )
      assert.deepEqual(base, makeFleet(0))
      assert.equal(after.audit[0].id, id)
    }
  }
})

test('controller rollback retains later application revisions', () => {
  const base = makeFleet()
  const upgraded = commit(base, plan(base, defaultId, '4.0.0', true))
  const pushed = commit(upgraded, { kind: 'push', chart: primaryApp, id: defaultId })
  const back = commit(pushed, plan(pushed, defaultId, '3.4.8', false))
  assert.equal(findCluster(back).pinned, false)
  assert.equal(findCluster(back).version, '3.4.8')
  assert.deepEqual(findCluster(back).revisions, findCluster(pushed).revisions)
  assert.notEqual(findCluster(back).revisions[primaryApp], findCluster(base).revisions[primaryApp])
})

test('disconnected delivery queues in order and a replay cannot undo the latest revision', () => {
  const base = makeFleet()
  const id = 'dev-au'
  const push = { kind: 'push', id, chart: primaryApp } as const
  const first = commit(base, push)
  const second = commit(commit(first, { ...push, chart: 'gateway' }), push)
  assert.deepEqual(second.clusters, base.clusters)
  const seq = first.deliveries[0].seq
  assert.equal(run(second, { kind: 'replay', id, seq }).error, true)
  const resumed = commit(second, { kind: 'pause', id })
  assert.equal(findCluster(resumed, id).revisions[primaryApp], second.deliveries[0].sha)
  assert.equal(findCluster(resumed, id).revisions.gateway, second.deliveries[1].sha)
  assert.equal(resumed.deliveries.filter((d) => d.status === 'Queued').length, 0)
  const replayed = commit(resumed, { kind: 'replay', id, seq })
  assert.deepEqual(replayed.clusters, resumed.clusters)
  assert.deepEqual(replayed.deliveries, resumed.deliveries)
  assert.equal(replayed.audit[0].action, 'Duplicate ignored')
})

test('team permissions are evaluated per cluster, group and action on every command', () => {
  const admin = makeFleet()
  const release = commit(admin, { kind: 'login', provider: providers[1], person: 'release' })
  assert.ok(can(release, 'upgrade', findCluster(release)))
  assert.equal(can(release, 'upgrade', findCluster(release, 'prod-us-east')), false)
  assert.equal(run(release, plan(release, 'prod-us-east', '4.0.0', true)).error, true)
  const edit = {
    kind: 'grant',
    person: 'audit',
    grant: { scope: 'dev-south', actions: ['sync'] },
  } satisfies Command
  assert.equal(run(release, edit).error, true)
  const scoped = commit(admin, edit)
  const user = commit(scoped, { kind: 'login', person: 'audit', provider: providers[0] })
  assert.equal(status(findCluster(commit(user, { kind: 'sync', id: 'dev-south' }), 'dev-south')), 'Healthy')
  for (const kind of ['push', 'pause', 'failover'] as const) {
    assert.equal(run(user, { kind, id: 'dev-south', chart: primaryApp }).error, true)
  }
  assert.equal(run(user, { kind: 'shared', service: 'bus' }).error, true)
  assert.equal(can(user, 'sync', findCluster(user)), false)
  const byGroup = commit(admin, { ...edit, grant: { scope: 'Staging', actions: ['upgrade'] } })
  const second = commit(byGroup, { kind: 'login', person: 'audit', provider: providers[0] })
  assert.deepEqual(
    second.clusters.filter((c) => can(second, 'upgrade', c)).map((c) => c.id),
    ['staging-us', 'staging-ap'],
  )
})

test('UI, bus and target controller can fail over and recover independently', () => {
  const base = makeFleet()
  const api = commit(base, { kind: 'shared', service: 'ui' })
  const bus = commit(api, { kind: 'shared', service: 'bus' })
  const active = commit(bus, { kind: 'failover', id: defaultId })
  for (const group of [active.ui, active.bus, findCluster(active).controller]) {
    assert.equal(group.leader, 2)
    assert.equal(group.down, 1)
  }
  assert.deepEqual(findCluster(active, 'prod-us-east'), findCluster(base, 'prod-us-east'))
  const during = commit(active, { kind: 'push', id: defaultId, chart: primaryApp })
  assert.equal(during.deliveries[0].status, 'Delivered')
  const restored = commit(during, { kind: 'shared', service: 'bus' })
  assert.equal(restored.bus.down, null)
  assert.equal(restored.ui.down, 1)
  assert.equal(findCluster(restored).controller.down, 1)
})

test('failed readiness restores all cluster state and logs both parts of recovery', () => {
  const base = makeFleet()
  const attempted = plan(base, defaultId, '4.0.0', true)
  const restored = commit(base, { ...attempted, failReadiness: true })
  assert.deepEqual(restored.clusters, base.clusters)
  assert.deepEqual(restored.deliveries, base.deliveries)
  assert.deepEqual(
    restored.audit.slice(0, 2).map((e) => e.action),
    ['Automatic rollback', 'Readiness check failed'],
  )
  assert.match(restored.audit[0].detail, /3.4.8/)
  assert.match(restored.audit[1].detail, /4.0.0/)
  assert.equal(run(base, { ...attempted, id: 'staging-ap' }).error, true)
})
