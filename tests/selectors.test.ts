import { test } from 'node:test'
import { readFileSync } from 'node:fs'
import assert from 'node:assert/strict'
import {
  derivedProject,
  groupItems,
  matching,
  mismatches,
  parseLabels,
  requirements,
  valueFor,
  type Label,
} from '../prototype/labels.ts'
import {
  can,
  chartsFor,
  findCluster,
  makeFleet,
  preview,
  providers,
  restoreFleet,
  reviewDeployment,
  run,
  type ClusterID,
  type Command,
  type Fleet,
  type Release,
} from '../prototype/model.ts'
import { tracking, trackingInputs, trackingSelector, sampleAppSet } from '../prototype/shipping.ts'
import { importClusterSelector, parseSelector, selectorYAML } from '../prototype/selectors.ts'

const sample = () => makeFleet(100, 'shipping')
const ids = (f: Fleet, filters: Label[]) => matching(f.clusters, filters).map((c) => c.id)
const release: Release = { chart: 'tracking', sha: tracking.revision, filters: trackingSelector }
const project = parseLabels('project=lab')!
test('both checked-in YAML examples agree with the live UI and the source cluster selector', () => {
  const file = (name: string) =>
    readFileSync(new URL('../examples/shipping/' + name + '-targets.yaml', import.meta.url), 'utf8')
  assert.deepEqual(parseSelector(file('tracking')), { filters: trackingSelector })
  assert.equal(file('tracking'), selectorYAML(trackingSelector))
  assert.deepEqual(parseSelector(file('nonprod')), importClusterSelector(sampleAppSet))
})
function plan(f: Fleet, filters: Label[] = trackingSelector) {
  const request = { ...release, filters }
  return {
    kind: 'deploy',
    release: request,
    proof: reviewDeployment(f, request).proof,
    confirmation: '',
  } as const
}
function commit(f: Fleet, cmd: Command) {
  const result = run(f, cmd)
  assert.ok(!result.error, result.message)
  return result.fleet
}
function setLabels(f: Fleet, id: ClusterID, labels: string) {
  return commit(f, { kind: 'labels', id, labels: parseLabels(labels)! })
}

test('Shipping derives the project before matching. Raw environment and cluster access are independent', () => {
  const f = sample()
  assert.deepEqual(ids(f, trackingSelector), ['dev-0', 'dev-1'])
  assert.deepEqual(ids(f, project), ['dev-0', 'dev-1', 'dev-2'])
  assert.deepEqual(ids(f, parseLabels('environment=lab')!), ['dev-0'])
  assert.deepEqual(ids(f, parseLabels('project=preview environment=preview-standard')!), ['dev-au'])
  assert.deepEqual(ids(f, parseLabels('team=shipping')!), [])
  assert.deepEqual(ids(makeFleet(), project), [])
  const c = findCluster(f, 'dev-1')
  assert.equal(c.labels.environment, 'lab-v2')
  assert.equal(derivedProject(c), 'lab')
  assert.equal(derivedProject({ ...c, labels: { environment: 'lab-v2-standard' } }), 'lab')
  assert.equal(derivedProject({ ...c, labels: { environment: 'lab-standard-v2' } }), 'lab-standard')
  assert.equal(derivedProject({ ...c, labels: {} }), undefined)
  const override = setLabels(f, 'dev-1', 'environment=lab-v2 project=canary cluster_type=worker')
  assert.deepEqual(ids(override, trackingSelector), ['dev-0'])
  assert.equal(derivedProject(findCluster(override, 'dev-1')), undefined)
  assert.deepEqual(ids(override, parseLabels('project=canary')!), ['dev-1'])
  assert.deepEqual(restoreFleet(override, 100, 'shipping'), override)
  assert.deepEqual(override.deliveries, f.deliveries)
  assert.deepEqual(
    groupItems(f.clusters, 'project', (c) => c).find(([p]) => p === 'lab')?.[1],
    matching(f.clusters, project),
  )
  assert.equal(valueFor(findCluster(makeFleet(), 'dev-1'), 'project'), undefined)
})

test('selector YAML round trips, including strings with numeric and boolean spellings and slash keys', () => {
  const examples = [
    trackingSelector,
    parseLabels('cluster_type=edge cluster_type=worker environment=lab environment=lab-v2')!,
    parseLabels('org.example/cell=01 ring=true release=1.01 flag=null value=NO')!,
    parseLabels('project=preview provider=aws')!,
    parseLabels('constructor=a toString=b')!,
  ]
  for (const filters of examples) {
    const text = selectorYAML(filters)
    assert.deepEqual(parseSelector(text), { filters }, text)
  }
  assert.equal(selectorYAML(trackingSelector), 'selector:\n  project: lab\n  cluster_type: worker\n')
  // Words another YAML reader takes for a number, date or boolean are quoted.
  assert.equal(
    selectorYAML(parseLabels('build=1_000 day=2024-01-01 ring=on ring=stable org.example/cell=a')!),
    'selector:\n  build: "1_000"\n  day: "2024-01-01"\n  ring: ["on", stable]\n  org.example/cell: a\n',
  )
  assert.deepEqual(parseSelector('selector: {project: [lab, lab]}').filters, project)
  const parsed = parseSelector('selector:\n  project: lab\n  cluster_type: [edge, worker]')
  assert.deepEqual(ids(sample(), parsed.filters!), ['dev-0', 'dev-1', 'dev-2'])
})

test('invalid, empty, ambiguous or partial YAML never yields a usable subset', () => {
  for (const input of [
    '',
    '---',
    'selector: {}',
    'selector: []',
    'project: lab',
    'selector: null',
    'selector: {project: [lab, false]}',
    'selector: {project: []}',
    'selector: {x: null}',
    'selector: {cluster: dev-1}\nother: on',
    'selector: {project: lab, project: prod}',
    'selector: {project: lab}\n---\nselector: {cluster_type: worker}',
    'selector: {project: [lab, {}]}',
    'selector: {project: &p lab, environment: *p}',
    'selector: {project: &p lab}',
    'selector: &all {project: lab}',
    'selector: {project: foo/xxx}',
    'selector: {cluster: [dev-1}',
    'selector: {project: !!madeup lab}',
    'selector: {project: lab}\n#' + ' '.repeat(65536),
  ]) {
    const result = parseSelector(input)
    assert.ok(result.error, input)
    assert.equal(result.filters, undefined)
  }
})

test('import preserves all eleven raw environments and three cluster types before Git discovery', () => {
  const input =
    sampleAppSet.replace(
      '              selector:',
      `              values:
                environment: '{{index .metadata.labels "environment"}}'
                project: '{{index .metadata.labels "environment" | trimSuffix "-standard" | trimSuffix "-v2" }}'
                cluster_type: '{{index .metadata.labels "cluster_type"}}'
              selector:`,
    ) +
    `
        template:
          spec:
            project: "{{ .values.project }}"
  template:
    metadata:
      labels: { team: shipping }
    spec:
      project: default
  templatePatch: |
    {{- $syncPolicyOverride := dig "syncPolicy" nil . -}}
`
  const filters = importClusterSelector(input).filters!
  assert.deepEqual([...requirements(filters).get('cluster_type')!], ['edge', 'core', 'worker'])
  assert.deepEqual(
    [...requirements(filters).get('environment')!],
    [
      'lab',
      'lab-v2',
      'sandbox',
      'stage',
      'stage-v2',
      'qa',
      'qa-v2',
      'preview-standard',
      'canary',
      'canary-v2',
      'test',
    ],
  )
  assert.deepEqual(ids(sample(), filters), [
    'staging-us',
    'staging-ap',
    'dev-south',
    'dev-au',
    'dev-0',
    'dev-1',
    'dev-2',
  ])
  assert.deepEqual(parseSelector(selectorYAML(filters)), { filters })
  assert.deepEqual(
    ids(setLabels(sample(), 'dev-1', 'environment=lab-standard cluster_type=worker'), filters),
    ['staging-us', 'staging-ap', 'dev-south', 'dev-au', 'dev-0', 'dev-2'],
  )
  assert.equal(
    filters.some((l) => l.key === 'project' || l.key === 'team'),
    false,
  )
})

test('import intersects repeated requirements and rejects unsupported constraints instead of widening', () => {
  const raw = `matchLabels: {cluster_type: worker}
matchExpressions:
  - {key: project, operator: In, values: [lab, sandbox]}
  - {key: project, operator: In, values: [lab, stage]}
  - {key: cluster_type, operator: In, values: [edge, worker]}`
  assert.deepEqual(ids(sample(), importClusterSelector(raw).filters!), ['dev-0', 'dev-1'])
  for (const bad of [
    raw.replace('In', 'NotIn'),
    raw.replace('lab, stage', 'stage'),
    raw + '\nother: {}',
    sampleAppSet.replace('          - git:', '          - clusters:'),
    sampleAppSet.replace('    - matrix:', '    - selector: {}\n      matrix:'),
    sampleAppSet.replace('              selector:', '              flatList: true\n              selector:'),
    'matchExpressions: []',
    'matchLabels: {project: [lab]}',
    'selector: {matchLabels: {cluster_type: worker}, extra: true}',
    'kind: ApplicationSet\nspec:\n  generators: [{clusters: {}}, {git: {}}]',
  ]) {
    assert.ok(importClusterSelector(bad).error, bad)
  }
  assert.deepEqual(
    importClusterSelector('clusters: {selector: {matchLabels: {project: lab}}}').filters,
    project,
  )
  assert.deepEqual(importClusterSelector('selector: {matchLabels: {project: lab}}').filters, project)
})

test('every exclusion can explain which key failed, including missing labels', () => {
  const f = sample()
  const rules = requirements(trackingSelector)
  for (const c of f.clusters)
    assert.equal(!mismatches(c, rules).length, matching([c], trackingSelector).length === 1)
  assert.deepEqual(mismatches(findCluster(f, 'dev-2'), rules), [
    { key: 'cluster_type', actual: 'edge', expected: ['worker'] },
  ])
  assert.deepEqual(mismatches({ ...findCluster(f, 'dev-2'), labels: { environment: 'lab' } }, rules), [
    { key: 'cluster_type', actual: undefined, expected: ['worker'] },
  ])
})

test('both workers share the project and service layers but not their raw environment or cluster paths', () => {
  const f = sample()
  for (const [id, environment] of [
    ['dev-0', 'lab'],
    ['dev-1', 'lab-v2'],
  ]) {
    const inputs = trackingInputs(findCluster(f, id))
    assert.deepEqual(
      inputs.layers.map((layer) => layer.path),
      [
        `shared/envs/${environment}/values.yaml`,
        `shared/envs/${environment}/values_${id}.yaml`,
        'defaults/global.yaml',
        'defaults/lab.yaml',
        'services/worker/tracking/values_lab.yaml',
      ],
    )
    assert.deepEqual(
      inputs.layers.map((l) => l.origin),
      ['Simulated', 'Simulated', 'Simulated', 'Example', 'Example'],
    )
    assert.deepEqual(inputs.missing, [])
  }
  assert.equal(
    trackingInputs(findCluster(f, 'dev-2')).missing[0].path,
    'services/edge/tracking/values_lab.yaml',
  )
})

test('broader Tracking requests with missing files, unauthorized selections and stale inputs cannot send a partial batch', () => {
  const f = sample()
  const all = reviewDeployment(f, { ...release, filters: project })
  assert.equal(all.targets.length, 3)
  assert.equal(all.incomplete, 1)
  assert.equal(all.changes.length, 2)
  const denied = commit(f, { kind: 'login', person: 'audit', provider: providers[0] })
  assert.equal(can(denied, 'push', findCluster(denied, 'dev-0')), false)
  const gotLabels = setLabels(f, 'dev-2', 'environment=lab-v2 cluster_type=worker')
  assert.deepEqual(ids(gotLabels, trackingSelector), ['dev-0', 'dev-1', 'dev-2'])
  for (const [base, cmd] of [
    [f, plan(f, project)],
    [denied, plan(denied)],
    [gotLabels, plan(f)],
    [f, { kind: 'push', chart: 'tracking', id: 'dev-0' }],
  ] as const) {
    const outcome = run(base, cmd)
    assert.equal(outcome.error, true)
    assert.strictEqual(outcome.fleet, base)
  }
  const next = commit(gotLabels, plan(gotLabels))
  assert.equal(findCluster(next, 'dev-2').revisions.tracking, tracking.revision)
  assert.equal(availableTracking(next, 'dev-2'), true)
  assert.equal(availableTracking(f, 'dev-2'), false)
  assert.equal(run(makeFleet(), plan(f)).error, true)
})
function availableTracking(f: Fleet, id: ClusterID) {
  return chartsFor(findCluster(f, id)).includes('tracking')
}

test('Tracking deployment updates just the reviewed app and shows up in upgrades, delivery and audit', () => {
  const f = sample()
  const after = commit(f, plan(f))
  assert.equal(reviewDeployment(after, release).changes.length, 0)
  assert.equal(after.deliveries.filter((d) => d.chart === 'tracking').length, 2)
  assert.ok(after.audit.slice(0, 2).every((e) => e.detail.includes('project=lab, cluster_type=worker')))
  for (const c of f.clusters) {
    const deployed = ['dev-0', 'dev-1'].includes(c.id)
    const next = findCluster(after, c.id)
    assert.deepEqual(
      next,
      deployed ? { ...c, revisions: { ...c.revisions, tracking: tracking.revision } } : c,
    )
    const result = preview(next, { version: '4.0.0', pinned: false })
    assert.equal(
      result.files.some((a) => a.chart === 'tracking'),
      deployed,
    )
    assert.equal(result.files.find((a) => a.chart === 'tracking')?.changed, deployed ? false : undefined)
  }
})
