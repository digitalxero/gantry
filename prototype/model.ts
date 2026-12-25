import {
  checkLabels,
  defaults,
  formatLabel,
  matching,
  validLabel,
  type Label,
  type Sample,
} from './labels.ts'
import { tracking, trackingInputs, shippingLabels } from './shipping.ts'
// A deterministic sandbox. Versions, chart renders, identities and events are all fictional.
export const places = [
  { id: 'prod-us-east', group: 'Production', region: 'Virginia', provider: 'AWS', lon: -77.4, lat: 38.9 },
  { id: 'prod-eu-west', group: 'Production', region: 'Dublin', provider: 'AWS', lon: -6.3, lat: 53.3 },
  { id: 'staging-us', group: 'Staging', region: 'Oregon', provider: 'GKE', lon: -121, lat: 45.6 },
  { id: 'staging-ap', group: 'Staging', region: 'Singapore', provider: 'GKE', lon: 103.9, lat: 1.35 },
  { id: 'dev-south', group: 'Development', region: 'São Paulo', provider: 'Azure', lon: -46.6, lat: -23.5 },
  { id: 'dev-au', group: 'Development', region: 'Sydney', provider: 'AWS', lon: 151.2, lat: -33.8 },
  { id: 'dev-0', group: 'Development', region: 'Tokyo', provider: 'AWS', lon: 139.7, lat: 35.68 },
  { id: 'dev-1', group: 'Development', region: 'Cape Town', provider: 'Azure', lon: 18.4, lat: -33.9 },
  { id: 'dev-2', group: 'Development', region: 'Mumbai', provider: 'GKE', lon: 72.9, lat: 19.1 },
] as const
export const groups = ['Development', 'Staging', 'Production'] as const
export const versions = ['3.4.8', '3.4.9', '4.0.0'] as const
export const charts = ['checkout-api', 'billing-worker', 'storefront', 'gateway'] as const
export const chartVersions = {
  'checkout-api': '2.8.1',
  'billing-worker': '1.6.0',
  storefront: '3.1.4',
  gateway: '1.9.2',
  tracking: tracking.version,
}
export const defaultId = 'staging-us'
export const primaryApp = charts[0]
export type ClusterID = (typeof places)[number]['id']
type CoreChart = (typeof charts)[number]
export type Chart = CoreChart | 'tracking'
export type Version = (typeof versions)[number]
export type Group = (typeof groups)[number]
export type Scope = ClusterID | Group | 'All clusters' | 'Non-production'

export const people = {
  platform: { name: 'Jordan Lee', team: 'Platform', initials: 'JL', role: 'Administrator' },
  release: { name: 'Riley Chen', team: 'Release engineering', initials: 'RC', role: 'Operator' },
  audit: { name: 'Sam Rivera', team: 'Observers', initials: 'SR', role: 'Viewer' },
} as const
export const permissions = {
  push: 'Deploy on push',
  pause: 'Pause and resume',
  sync: 'Reconcile drift',
  upgrade: 'Change controller',
  failover: 'Test failover',
  labels: 'Edit cluster labels',
}
export type Person = keyof typeof people
export type Permission = keyof typeof permissions
export type Grant = { scope: Scope; actions: Permission[] }
export type Provider = 'Entra ID · OIDC' | 'Okta · SAML 2.0'
export const providers: Provider[] = ['Entra ID · OIDC', 'Okta · SAML 2.0']
export type Change = { version: Version; pinned: boolean }
export type Replica = { leader: number; down: number | null }
export type Cluster = (typeof places)[number] &
  Change & {
    previous?: Change
    paused: boolean
    drift: boolean
    revisions: Record<CoreChart, string> & { tracking?: string }
    controller: Replica
    labels: Record<string, string>
    sample?: Sample
  }
export type Delivery = {
  seq: number
  at: number
  id: ClusterID
  chart: Chart
  sha: string
  status: 'Delivered' | 'Queued'
  actor: string
  batch?: number
}
export type Entry = {
  at: number
  actor: string
  action: string
  detail: string
  id?: ClusterID
}
export type Fleet = {
  clusters: Cluster[]
  person: Person
  provider: Provider
  grants: Record<Exclude<Person, 'platform'>, Grant>
  deliveries: Delivery[]
  audit: Entry[]
  bus: Replica
  ui: Replica
}
export const active = (): Replica => ({ leader: 1, down: null })

export function chartsFor(c: Cluster): readonly Chart[] {
  return c.revisions.tracking ? ['tracking', ...charts] : charts
}

export function availableCharts(fleet: Fleet): readonly Chart[] {
  return fleet.clusters[0]?.sample === 'shipping' ? ['tracking', ...charts] : charts
}

export function makeFleet(now = Date.now(), sample: Sample = 'standard'): Fleet {
  const revisions = [
    '971fe54',
    '6c143ac',
    'bcad01a',
    '66d45fe',
    'a511cb2',
    '6d302fa',
    'f55b810',
    '1a307cc',
    '5692eac',
    'f80ca8b',
    '740bcde',
    'f547392',
  ]
  const clusters: Cluster[] = places.map((p, i) => ({
    ...p,
    ...(sample === 'shipping' && { sample }),
    labels: { ...(sample === 'shipping' ? shippingLabels : defaults)[p.id] },
    version: i === 4 ? '4.0.0' : i > 2 ? '3.4.9' : '3.4.8',
    pinned: i === 4,
    paused: i === 5,
    drift: i === 4,
    revisions: {
      ...(Object.fromEntries(
        charts.map((chart, j) => [chart, revisions[(i + j * 3) % revisions.length]]),
      ) as Record<CoreChart, string>),
      ...(sample === 'shipping' &&
        (p.id === 'dev-0' || p.id === 'dev-1') && { tracking: p.id === 'dev-0' ? '72a1c01' : '8309bc2' }),
    },
    controller: active(),
  }))
  const deliveries: Delivery[] = [2, 1, 0, 3, 4, 5, 6, 7, 8].map((idx, i) => {
    const c = clusters[idx]
    const chart = charts[i % charts.length]
    return {
      id: c.id,
      seq: 1624 - i,
      at: now - [2, 8, 13, 17, 22, 42, 53, 68, 77][i] * 60000,
      chart,
      sha: c.revisions[chart],
      status: 'Delivered',
      actor: 'Git webhook',
    }
  })
  return {
    clusters,
    deliveries,
    person: 'platform',
    provider: providers[0],
    bus: active(),
    ui: active(),
    grants: {
      release: { scope: 'Non-production', actions: ['push', 'pause', 'sync', 'upgrade'] },
      audit: { scope: 'All clusters', actions: [] },
    },
    audit: (
      [
        {
          at: now - 60000,
          actor: 'Drift monitor',
          action: 'Drift detected',
          id: 'dev-south',
          detail: 'storefront has 2 replicas. Git specifies 3.',
        },
        ...deliveries.map((d) => ({
          at: d.at,
          actor: d.actor,
          id: d.id,
          action: 'Push delivered',
          detail: `${d.chart} @ ${d.sha} · event #${d.seq}`,
        })),
        {
          at: now - 31 * 60000,
          actor: 'Riley Chen',
          action: 'Delivery paused',
          id: 'dev-au',
          detail: 'New events will be queued.',
        },
      ] satisfies Entry[]
    ).sort((a, b) => b.at - a.at),
  }
}

// Keep rollouts, grants and receipts from the original six-cluster prototype.
export function restoreFleet(saved: Fleet, now = Date.now(), sample: Sample = 'standard'): Fleet {
  const samples = makeFleet(now, sample)
  const added = samples.clusters
    .filter((c) => !saved.clusters.some((old) => old.id === c.id))
    .map((c) => c.id)
  return {
    ...saved,
    clusters: samples.clusters.map((c) => ({ ...c, ...saved.clusters.find((old) => old.id === c.id) })),
    deliveries: [...saved.deliveries, ...samples.deliveries.filter((event) => added.includes(event.id))],
    audit: [...saved.audit, ...samples.audit.filter((entry) => entry.id && added.includes(entry.id))],
  }
}

export function findCluster(fleet: Fleet, id?: string) {
  return fleet.clusters.find((c) => c.id === id) ?? fleet.clusters.find((c) => c.id === defaultId)!
}

export function inScope(scope: Scope, c: Cluster) {
  return (
    scope === 'All clusters' ||
    scope === c.id ||
    scope === c.group ||
    (scope === 'Non-production' && c.group !== 'Production')
  )
}

export function can(fleet: Fleet, permission: Permission, cluster: Cluster) {
  if (fleet.person === 'platform') return true
  const grant = fleet.grants[fleet.person]
  return grant.actions.includes(permission) && inScope(grant.scope, cluster)
}

export function status(c: Cluster) {
  if (c.controller.down) return 'Reduced HA'
  if (c.paused) return 'Paused'
  if (c.drift) return 'Drift'
  return 'Healthy'
}

export const branch = (c: Cluster) => (c.group === 'Production' ? 'main' : c.group.toLowerCase())
export const revisionKey = (c: Cluster) =>
  JSON.stringify([c.id, c.version, c.pinned, c.revisions, c.drift, c.labels])
export const suggested = (c: Cluster): Version => (c.version === '4.0.0' ? '3.4.9' : '4.0.0')
export const isRollback = (c: Cluster, to: Version) => versions.indexOf(c.version) > versions.indexOf(to)

// The fixture renders the same chart revision twice. A labeled line is an env entry,
// annotation or other field, so a change to one field stays grouped in the diff.
export type Line = { key: string; text: string; mark: ' ' | '+' | '-' }
export function renderChart(c: Cluster, chart: Chart, change: Change = c) {
  const v4 = change.version === '4.0.0'
  const fields = new Map<string, string>()
  fields.set('kind', 'apiVersion: apps/v1\nkind: Deployment')
  fields.set('metadata', `metadata:\n  name: ${chart}`)
  if (chart === 'tracking') {
    fields.set('metadata', `metadata:\n  name: ${tracking.chart}\n  namespace: ${tracking.namespace}`)
    const image = c.revisions.tracking === tracking.revision ? tracking.imageTag : c.revisions.tracking
    fields.set(
      'template',
      `spec:\n  replicas: 1\n  selector:\n    matchLabels:\n      app: tracking\n  template:\n    metadata:\n      labels:\n        app: tracking\n    spec:\n      containers:\n        - name: parcel-tracker\n          image: demo/tracking:${image}\n          env:\n            - name: TRACKING_DEBUG\n              value: "false"\n            - name: TRACKING_MODE\n              value: "stream"`,
    )
    return fields
  }
  if (chart === 'billing-worker') {
    fields.set('labels', '  labels:')
    fields.set('label', `    app.kubernetes.io/managed-by: ${v4 ? 'Gantry' : 'Helm'}`)
  }
  fields.set(
    'template',
    `spec:\n  replicas: 3\n  selector:\n    matchLabels:\n      app: ${chart}\n  template:\n    metadata:\n      labels:\n        app: ${chart}\n    spec:\n      containers:\n        - name: ${chart}\n          image: yard/${chart}:${c.revisions[chart]}`,
  )
  if (chart === primaryApp) {
    fields.set('env', '          env:\n            - name: LOG_LEVEL\n              value: "info"')
    if (!v4 || change.pinned) {
      fields.set('SERVER_PORT', '            - name: SERVER_PORT\n              value: "8080"')
      fields.set(
        'SESSION_STORE',
        '            - name: SESSION_STORE\n              valueFrom:\n                secretKeyRef:\n                  name: checkout\n                  key: session-store',
      )
    }
  }
  return fields
}

export function compare(c: Cluster, chart: Chart, change: Change) {
  const before = renderChart(c, chart)
  const after = renderChart(c, chart, change)
  const lines: Line[] = []
  const removed: string[] = []
  const add = (key: string, text: string, mark: Line['mark']) => {
    text.split('\n').forEach((line) => lines.push({ key, text: line, mark }))
  }
  for (const key of new Set([...before.keys(), ...after.keys()])) {
    const a = before.get(key),
      b = after.get(key)
    if (a === b) add(key, a!, ' ')
    else {
      if (a !== undefined) add(key, a, '-')
      if (b !== undefined) add(key, b, '+')
      if (!b && (key === 'SERVER_PORT' || key === 'SESSION_STORE')) removed.push(key)
    }
  }
  return { chart, lines, removed, changed: lines.some((l) => l.mark !== ' ') }
}

export function preview(c: Cluster, change: Change) {
  const files = chartsFor(c).map((chart) => compare(c, chart, change))
  const removed = files.flatMap((file) => file.removed)
  return { files, removed, count: files.filter((f) => f.changed).length, blocked: removed.length > 0 }
}

// Pinned Git commits in the demo's source repositories. Every destination in
// an app deployment gets the same commit, even when a controller is paused.
export const releases = {
  tracking: [{ sha: tracking.revision, summary: 'Tracking values · chart ' + tracking.version }],
  'checkout-api': [
    { sha: 'a3f91b2', summary: 'Retry expired checkout sessions' },
    { sha: 'f741ab4', summary: 'Validate currency at checkout' },
  ],
  'billing-worker': [
    { sha: 'db79a60', summary: 'Deduplicate invoice events' },
    { sha: '2199d7a', summary: 'Retry delayed invoices' },
  ],
  storefront: [
    { sha: 'c1d6a29', summary: 'Update the cart layout' },
    { sha: '41ff67c', summary: 'Show delivery estimates' },
  ],
  gateway: [
    { sha: 'f549ac1', summary: 'Route checkout traffic' },
    { sha: 'a33d5bf', summary: 'Tune request timeout' },
  ],
} satisfies Record<Chart, { sha: string; summary: string }[]>

export type Release = { chart: Chart; sha: string; filters: Label[] }
export function reviewDeployment(fleet: Fleet, release: Release) {
  const { chart, sha, filters } = release
  const clusters = filters.length ? matching(fleet.clusters, filters) : []
  const targets = clusters.map((c) => {
    const queued = fleet.deliveries.find((d) => d.id === c.id && d.chart === chart && d.status === 'Queued')
    const current = c.revisions[chart] ?? 'New'
    const inputs = chart === 'tracking' ? trackingInputs(c) : undefined
    const state = !can(fleet, 'push', c)
      ? 'Denied'
      : inputs?.missing.length
        ? 'Missing values'
        : queued?.sha === sha
          ? 'Already queued'
          : !queued && current === sha
            ? 'Up to date'
            : c.paused
              ? 'Queue'
              : 'Deploy'
    return { c, current, state, queued, inputs }
  })
  const changes = targets.filter((t) => t.state === 'Deploy' || t.state === 'Queue')
  const denied = targets.filter((t) => t.state === 'Denied').length
  const incomplete = targets.filter((t) => t.state === 'Missing values').length
  const production = changes.filter(({ c }) => c.group === 'Production').length
  const proof = JSON.stringify([
    release,
    fleet.person,
    targets.map(({ c, state, current, queued, inputs }) => [
      c.id,
      c.group,
      state,
      current,
      queued?.seq,
      inputs?.layers,
    ]),
  ])
  return { targets, changes, denied, incomplete, production, proof }
}

type Target = { id: ClusterID }
export type Command =
  | { kind: 'login'; person: Person; provider: Provider }
  | { kind: 'deploy'; release: Release; proof: string; confirmation: string }
  | { kind: 'grant'; person: 'release' | 'audit'; grant: Grant }
  | { kind: 'shared'; service: 'ui' | 'bus' }
  | (Target &
      (
        | { kind: 'upgrade'; to: Change; proof: string; confirmation: string; failReadiness?: boolean }
        | { kind: 'push'; chart: Chart }
        | { kind: 'labels'; labels: Label[] }
        | { kind: 'replay'; seq: number }
        | { kind: 'pause' | 'sync' | 'failover' }
      ))

export type Outcome = { fleet: Fleet; message: string; error?: boolean }
function flip(replica: Replica) {
  if (replica.down) {
    replica.down = null
    return `Replica ${replica.leader} stays active. All three replicas are ready.`
  }
  replica.down = replica.leader
  replica.leader = (replica.leader % 3) + 1
  return `Replica ${replica.down} stopped. Replica ${replica.leader} took over.`
}

export function run(fleet: Fleet, cmd: Command, now = Date.now()): Outcome {
  const fail = (message: string): Outcome => ({ fleet, message, error: true })
  const denied = () => fail('Your demo role doesn’t allow this action on the selected target.')
  const next = structuredClone(fleet)
  const actor = people[fleet.person].name
  const done = (action: string, detail: string, id?: ClusterID): Outcome => {
    next.audit.unshift({ at: now, actor: people[next.person].name, action, detail, id })
    return { fleet: next, message: action + (id ? ` on ${id}` : '') }
  }
  if (cmd.kind === 'login') {
    next.person = cmd.person
    next.provider = cmd.provider
    return done('Demo identity changed', `${cmd.provider} · ${people[cmd.person].team}`)
  }
  if (cmd.kind === 'grant') {
    if (fleet.person !== 'platform') return denied()
    next.grants[cmd.person] = structuredClone(cmd.grant)
    return done(
      'Team permissions updated',
      `${people[cmd.person].team} · ${cmd.grant.scope} · ${cmd.grant.actions.map((a) => permissions[a]).join(', ') || 'Read only'}`,
    )
  }
  if (cmd.kind === 'shared') {
    if (fleet.person !== 'platform') return denied()
    const service = next[cmd.service]
    const detail = flip(service)
    const name = cmd.service === 'bus' ? 'Event bus' : 'UI and API'
    return done(name + (service.down ? ' failed over' : ' redundancy restored'), detail)
  }
  if (cmd.kind === 'deploy') {
    const { chart, sha, filters } = cmd.release
    if (!availableCharts(fleet).includes(chart) || !releases[chart].some((r) => r.sha === sha))
      return fail('Select a listed application revision.')
    if (!filters.length || !filters.every(validLabel)) return fail('Choose a target label.')
    const plan = reviewDeployment(fleet, cmd.release)
    if (!plan.targets.length) return fail('No clusters match these labels.')
    if (plan.denied) return denied()
    if (plan.incomplete)
      return fail('Some target clusters are missing required values files. Review all destinations.')
    if (plan.proof !== cmd.proof)
      return fail('The target set or revisions changed. Review the deployment again.')
    if (!plan.changes.length) return fail('This revision is already deployed or queued.')
    if (plan.production && cmd.confirmation !== 'production')
      return fail('Confirm the production deployment.')
    const batch = next.deliveries[0].seq + 1
    for (const { c: target } of plan.changes) {
      const c = findCluster(next, target.id)
      const seq = next.deliveries[0].seq + 1
      const status = c.paused ? 'Queued' : 'Delivered'
      next.deliveries.unshift({ seq, batch, id: c.id, chart, sha, actor, at: now, status })
      if (!c.paused) c.revisions[chart] = sha
      next.audit.unshift({
        at: now,
        actor,
        id: c.id,
        action: c.paused ? 'Deployment queued' : 'Application deployed',
        detail: `${chart} @ ${sha} · deployment #${batch} · event #${seq} · ${filters.map(formatLabel).join(', ')}`,
      })
    }
    return { fleet: next, message: `Deployment #${batch} recorded` }
  }
  const c = next.clusters.find((item) => item.id === cmd.id)
  if (!c) return fail('Choose an existing cluster.')
  if (!can(fleet, cmd.kind === 'replay' ? 'push' : cmd.kind, c)) return denied()
  switch (cmd.kind) {
    case 'labels': {
      const error = checkLabels(cmd.labels)
      if (error) return fail(error)
      const updated = Object.fromEntries(cmd.labels.map(({ key, value }) => [key, value]))
      const before =
        Object.entries(c.labels)
          .map(([key, value]) => key + '=' + value)
          .join(', ') || 'No custom labels'
      c.labels = updated
      return done(
        'Cluster labels updated',
        before + ' → ' + (cmd.labels.map(formatLabel).join(', ') || 'No custom labels'),
        c.id,
      )
    }
    case 'upgrade': {
      if (cmd.proof !== revisionKey(c)) return fail('Inputs changed. Review a fresh preview.')
      if (c.group === 'Production' && cmd.confirmation !== c.id)
        return fail('Enter the production cluster name to confirm.')
      if (!versions.includes(cmd.to.version) || c.version === cmd.to.version)
        return fail('Choose a different controller version.')
      if (preview(c, cmd.to).blocked) return fail('Required environment variables would be removed.')
      const rollback = isRollback(c, cmd.to.version)
      if (cmd.failReadiness && !rollback) {
        next.audit.unshift({
          at: now,
          actor,
          id: c.id,
          action: 'Readiness check failed',
          detail: `checkout-api did not become ready under controller ${cmd.to.version}.`,
        })
        return done(
          'Automatic rollback',
          `Restored ${c.version} and the original chart bindings. No other cluster changed.`,
          c.id,
        )
      }
      c.previous = { version: c.version, pinned: c.pinned }
      c.version = cmd.to.version
      c.pinned = cmd.to.pinned
      const detail = `${c.previous.version} → ${c.version} · ${chartsFor(c).length} charts reviewed · ${c.pinned ? 'explicit checkout-api variables' : 'chart defaults'} · ${Object.values(c.revisions).join(', ')}`
      return done(rollback ? 'Controller rolled back' : 'Controller upgraded', detail, c.id)
    }
    case 'push': {
      if (cmd.chart === 'tracking')
        return fail('Review the Tracking values and target selector before deployment.')
      const seq = next.deliveries[0].seq + 1
      const sha = (Math.imul(seq, 0x9e3779b1) >>> 0).toString(16).padStart(8, '0').slice(0, 7)
      next.deliveries.unshift({
        seq,
        id: c.id,
        chart: cmd.chart,
        sha,
        actor,
        at: now,
        status: c.paused ? 'Queued' : 'Delivered',
      })
      if (!c.paused) c.revisions[cmd.chart] = sha
      return done(c.paused ? 'Push queued' : 'Push delivered', `${cmd.chart} @ ${sha} · event #${seq}`, c.id)
    }
    case 'replay': {
      const delivery = next.deliveries.find((d) => d.seq === cmd.seq && d.id === c.id)
      if (!delivery) return fail('This event is missing.')
      if (delivery.status === 'Queued') return fail('Resume this cluster to deliver queued events in order.')
      return done(
        'Duplicate ignored',
        `Event #${cmd.seq} was already applied. Current revision retained.`,
        c.id,
      )
    }
    case 'pause': {
      c.paused = !c.paused
      if (c.paused) return done('Delivery paused', 'New events will be queued.', c.id)
      const pending = next.deliveries.filter((d) => d.id === c.id && d.status === 'Queued').reverse()
      for (const d of pending) {
        c.revisions[d.chart] = d.sha
        d.status = 'Delivered'
      }
      return done(
        'Delivery resumed',
        pending.length
          ? `Applied ${pending.map((d) => '#' + d.seq).join(', ')} in order.`
          : 'No events waiting.',
        c.id,
      )
    }
    case 'sync': {
      if (!c.drift) return fail('The cluster already matches Git.')
      c.drift = false
      return done('Drift reconciled', 'Restored storefront to 3 replicas from Git.', c.id)
    }
    case 'failover': {
      const detail = flip(c.controller)
      return done(
        c.controller.down ? 'Controller failed over' : 'Controller redundancy restored',
        detail,
        c.id,
      )
    }
  }
}
