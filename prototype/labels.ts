import type { Cluster, ClusterID } from './model.ts'

export type Label = { key: string; value: string }
export type Sample = 'standard' | 'shipping'
export type FleetView = { filters: Label[]; groupBy: string; sample?: Sample }
export const initialView: FleetView = { filters: [], groupBy: 'environment' }

// Discovery metadata describes the cluster. Custom labels never change its access group.
export const defaults: Record<ClusterID, Record<string, string>> = {
  'prod-us-east': { environment: 'prod', team: 'shipping' },
  'prod-eu-west': { environment: 'prod', team: 'commerce' },
  'staging-us': { environment: 'staging', team: 'shipping' },
  'staging-ap': { environment: 'staging', team: 'commerce' },
  'dev-south': { environment: 'sandbox', team: 'commerce' },
  'dev-au': { environment: 'sandbox', team: 'platform' },
  'dev-0': { environment: 'dev', team: 'shipping' },
  'dev-1': { environment: 'dev', team: 'shipping' },
  'dev-2': { environment: 'dev', team: 'platform' },
}

export const fixedKeys = ['cluster', 'provider', 'region']
// This rule belongs to the Shipping sample. A manually assigned project wins.
// Preserve the order of the two trimSuffix calls in the team's generator.
export function derivedProject(c: Cluster) {
  if (c.sample !== 'shipping' || Object.hasOwn(c.labels, 'project')) return
  const name = c.labels.environment?.replace(/-standard$/, '').replace(/-v2$/, '')
  return name || undefined
}
export function fixedLabels(c: Cluster): Record<string, string> {
  const project = derivedProject(c)
  return {
    ...(project && { project }),
    cluster: c.id,
    provider: c.provider.toLowerCase(),
    region: c.region
      .normalize('NFD')
      .replace(/\p{Mark}/gu, '')
      .replaceAll(' ', '-')
      .toLowerCase(),
  }
}
export function allLabels(c: Cluster): Record<string, string> {
  return { ...c.labels, ...fixedLabels(c) }
}
export function valueFor(c: Cluster, key: string) {
  const labels = allLabels(c)
  return Object.hasOwn(labels, key) ? labels[key] : undefined
}
export function keysFor(clusters: Cluster[]) {
  return [...new Set(clusters.flatMap((c) => Object.keys(allLabels(c))))]
}
export const formatLabel = ({ key, value }: Label) => key + '=' + value
const validPart = /^[A-Za-z0-9](?:[-A-Za-z0-9_.]*[A-Za-z0-9])?$/
export function validKey(key: string) {
  const parts = key.split('/')
  return (
    parts.length <= 2 &&
    parts.every((part) => validPart.test(part)) &&
    parts.at(-1)!.length <= 63 &&
    key.length <= 317
  )
}
export const validLabel = ({ key, value }: Label) =>
  validKey(key) && validPart.test(value) && value.length <= 63
export function checkLabels(labels: Label[]) {
  const seen = new Set<string>()
  for (const label of labels) {
    if (fixedKeys.includes(label.key)) return label.key + ' is set by Gantry.'
    if (!label.key || !label.value) return 'Fill in each key and value or remove the empty row.'
    if (!validLabel(label))
      return 'Use letters or numbers at both ends. Dashes, dots and underscores can separate them. Values and key names can have up to 63 characters.'
    if (seen.has(label.key)) return 'Use the key “' + label.key + '” only once.'
    seen.add(label.key)
  }
}
export function parseLabels(input: string): Label[] | undefined {
  const terms = input
    .trim()
    .replace(/\s*=\s*/g, '=')
    .split(/(?:\s*,\s*|\s+)/)
  const labels: Label[] = []
  for (const term of terms) {
    const pair = term.split('=')
    const entry = { key: pair[0], value: pair[1] }
    if (pair.length !== 2 || !validLabel(entry)) return
    labels.push(entry)
  }
  return labels
}

// Values within one key are alternatives. Every distinct key must match.
export function addLabels(current: Label[], labels: Label[]) {
  const result = [...current]
  for (const pair of labels) {
    if (result.some((l) => l.key === pair.key && l.value === pair.value)) continue
    const last = result.findLastIndex((l) => l.key === pair.key)
    result.splice(last < 0 ? result.length : last + 1, 0, pair)
  }
  return result
}
export function requirements(filters: Label[]) {
  const allowed = new Map<string, Set<string>>()
  for (const { key, value } of filters) {
    if (!allowed.has(key)) allowed.set(key, new Set())
    allowed.get(key)!.add(value)
  }
  return allowed
}

export function mismatches(c: Cluster, rules: ReturnType<typeof requirements>) {
  const data = allLabels(c)
  const missed: { key: string; actual?: string; expected: string[] }[] = []
  for (const [key, values] of rules) {
    const actual = Object.hasOwn(data, key) ? data[key] : undefined
    if (actual === undefined || !values.has(actual)) missed.push({ key, actual, expected: [...values] })
  }
  return missed
}
export function matching(clusters: Cluster[], filters: Label[]) {
  if (!filters.length) return clusters
  const rules = requirements(filters)
  return clusters.filter((c) => mismatches(c, rules).length === 0)
}

export function groupItems<T>(items: T[], key: string, cluster: (item: T) => Cluster) {
  const groups = new Map<string, T[]>()
  for (const item of items) {
    const value = key ? (valueFor(cluster(item), key) ?? '') : ''
    if (!groups.has(value)) groups.set(value, [])
    groups.get(value)!.push(item)
  }
  return Array.from(groups).sort(([a], [b]) =>
    a && b ? a.localeCompare(b, 'en', { numeric: true }) : Number(!a) - Number(!b),
  )
}

// A status, drift or text search can narrow the visible rows further. Freeze those
// exact cluster IDs so a deployment can never silently include hidden rows.
export function targetFilters(all: Cluster[], filters: Label[], visible: Cluster[]) {
  const matched = new Set(matching(all, filters).map((c) => c.id))
  if (visible.length === matched.size && visible.every((c) => matched.has(c.id))) return filters
  return visible.map((c) => ({ key: 'cluster', value: c.id }))
}
