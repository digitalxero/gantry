import type { Cluster, ClusterID } from './model.ts'
import { valueFor, type Label } from './labels.ts'

// This fleet is illustrative. The ApplicationSet lists the permitted values,
// but doesn't contain an inventory of clusters or their individual labels.
export const shippingLabels: Record<ClusterID, Record<string, string>> = {
  'prod-us-east': { environment: 'prod', cluster_type: 'worker' },
  'prod-eu-west': { environment: 'prod-v2', cluster_type: 'edge' },
  'staging-us': { environment: 'stage', cluster_type: 'worker' },
  'staging-ap': { environment: 'stage-v2', cluster_type: 'core' },
  'dev-south': { environment: 'sandbox', cluster_type: 'core' },
  'dev-au': { environment: 'preview-standard', cluster_type: 'worker' },
  'dev-0': { environment: 'lab', cluster_type: 'worker' },
  'dev-1': { environment: 'lab-v2', cluster_type: 'worker' },
  'dev-2': { environment: 'lab-v2', cluster_type: 'edge' },
}

export const trackingSelector: Label[] = [
  { key: 'project', value: 'lab' },
  { key: 'cluster_type', value: 'worker' },
]
export const shippingView = { sample: 'shipping', filters: trackingSelector, groupBy: 'project' } as const

// The example is limited to cluster discovery. No Git location,
// source credentials or template code is needed to reproduce these constraints.
export const sampleAppSet = `apiVersion: argoproj.io/v1alpha1
kind: ApplicationSet
metadata:
  name: appset-team-shipping-nonprod
spec:
  generators:
    - matrix:
        generators:
          - clusters:
              selector:
                matchExpressions:
                  - key: cluster_type
                    operator: In
                    values: [edge, core, worker]
                  - key: environment
                    operator: In
                    values:
                      - lab
                      - lab-v2
                      - sandbox
                      - stage
                      - stage-v2
                      - qa
                      - qa-v2
                      - preview-standard
                      - canary
                      - canary-v2
                      - test
          - git:
              files:
                - path: services/{{ .values.cluster_type }}/**/values_{{ .values.project }}.yaml`

export const tracking = {
  chart: 'parcel-tracker',
  version: '1.4.2',
  namespace: 'shipping',
  team: 'shipping',
  // A placeholder commit for the service-values repo. The example image
  // release and chart version are not commits in that repo.
  revision: 'c5e7914',
  chartRelease: 'chart-1.4.2',
  imageRelease: 'tracking-2.7.0',
  imageTag: '2.7.0',
}

const projectPath = 'defaults/lab.yaml'
const servicePath = 'services/worker/tracking/values_lab.yaml'
// The two application paths are shown in the example. Other layers are explicit
// stand-ins, including two plausible shared files for each demo cluster.
const files = new Map<string, 'Example' | 'Simulated'>([
  [projectPath, 'Example'],
  [servicePath, 'Example'],
  ['defaults/global.yaml', 'Simulated'],
])
for (const [id, { environment }] of Object.entries(shippingLabels)) {
  files.set(`shared/envs/${environment}/values.yaml`, 'Simulated')
  files.set(`shared/envs/${environment}/values_${id}.yaml`, 'Simulated')
}

export function trackingInputs(c: Cluster) {
  const environment = valueFor(c, 'environment')
  const project = valueFor(c, 'project')
  const type = valueFor(c, 'cluster_type')
  const paths = [
    `shared/envs/${environment ?? '{environment}'}/values.yaml`,
    `shared/envs/${environment ?? '{environment}'}/values_${c.id}.yaml`,
    'defaults/global.yaml',
    `defaults/${project ?? '{project}'}.yaml`,
    `services/${type ?? '{cluster_type}'}/tracking/values_${project ?? '{project}'}.yaml`,
  ]
  const layers = paths.map(
    (path, i) =>
      ({
        path,
        source: i < 2 ? 'shared' : 'service',
        origin: files.get(path) ?? 'Missing',
      }) as const,
  )
  const missing = layers.filter((layer) => layer.origin === 'Missing')
  return { environment, project, type, layers, missing }
}
