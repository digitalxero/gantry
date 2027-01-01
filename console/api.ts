export type Strategy = 'ab' | 'blueGreen'
export type Autoscaling = { maxReplicas: number; previewPercent?: number }
export type Gate = { name: string; operator: 'gte' | 'lte' | 'gt' | 'lt'; threshold: string; unit?: 'ratio' }
export type Labels = Record<string, string>
export type Rules = Record<string, string[]>
export type Chip = [string, string]
export type Cluster = {
  id: string
  group: string
  production: boolean
  labels: Labels
  seenAt: number
  generation: number
  labelVersion: number
  version: string
  enrollment?: { trustDomain: string; id: string; issuedAt: number; expires: number }
  updateVersion?: string
  candidates: Record<string, { image: string; sha256: string; gitlab?: boolean }> | null
  actions: string[]
  applications: Record<string, string[]>
  incomplete: string[]
  installed: Record<string, { revision: string; objects: string[]; manifestHash: string; inputHash: string }>
  queued: number
  completed: number
}

export type Job = {
  cluster: string
  seq: number
  release: string
  kind: 'deploy' | 'preview' | 'upgrade'
  application: string
  revision: string
  status: 'queued' | 'running' | 'succeeded' | 'failed'
  attempts: number
  created: number
  finished: number
  result: null | {
    code: string
    report?: {
      config: string
      generation: number
      previewOnly: boolean
      baseImage?: string
      changes: { app: string; object: string; field: string; kind: string }[]
      hashes: Record<string, string>
      current: string
      target: string
      image: string
      binaryHash: string
    }
  }
}
export type Event = {
  id: string
  cluster: string
  actor: string
  action: string
  release: string
  created: number
  application: string
  details: unknown
}

export type Fleet = {
  config: string
  user: { actor: string; teams: string[] | null }
  clusters: Cluster[]
  applications: Record<
    string,
    { repository: string; ref: string; selector: Rules; push: boolean; strategy?: Strategy }
  >
  jobs: Job[]
  audit: Event[]
  time: number
}
export type Review = {
  strategy?: Strategy
  analysis?: {
    autoscaling?: Autoscaling
    checks: Gate[]
    passes: number
    failures: number
    interval: string
    initialDelay: string
    timeout: string
    drainDelay: string
  }
  id: string
  application: string
  revision: string
  selector: string
  targets: { id: string; current: string; production: boolean; labels: Labels }[]
  excluded: Record<string, string>
  rules: Rules
  expires: number
}
export type Receipt = { release: string; clusters: string[]; duplicate: boolean }
export class ApiError extends Error {
  constructor(
    public status: number,
    message: string,
  ) {
    super(message)
  }
}
export async function api<T>(
  path: string,
  body?: unknown,
  method = body === undefined ? 'GET' : 'POST',
  token?: string,
): Promise<T> {
  const headers: Record<string, string> = { 'Content-Type': 'application/json' }
  if (token) headers.Authorization = 'Bearer ' + token
  const res = await fetch('/api/v1/' + path, {
    method,
    headers,
    body: JSON.stringify(body),
    credentials: 'same-origin',
    cache: 'no-store',
    redirect: 'error',
  })
  const data = await res.json().catch(() => null)
  if (!res.ok) throw new ApiError(res.status, data?.error || 'Request failed. Try again.')
  if (data === null) throw new Error('Empty response from the hub.')
  return data
}

export const message = (e: unknown) => (e instanceof Error ? e.message : 'Unable to reach the hub.')
export const short = (s: string) => (s ? s.slice(0, 9) : '—')
export const online = (fleet: Fleet, c: Cluster) => c.seenAt > 0 && fleet.time - c.seenAt < 90_000
export const formatTime = (t: number) =>
  t
    ? new Date(t).toLocaleString(undefined, {
        month: 'short',
        day: 'numeric',
        hour: '2-digit',
        minute: '2-digit',
        second: '2-digit',
      })
    : 'Never'
export const plural = (n: number, item: string) =>
  `${n} ${n === 1 ? item : item.endsWith('y') ? item.slice(0, -1) + 'ies' : item + 's'}`
export function chipsOf(rules: Rules): Chip[] {
  return Object.entries(rules).flatMap(([k, vs]) => vs.map((v): Chip => [k, v]))
}
export function rulesOf(chips: Chip[]): Rules {
  const out: Rules = Object.create(null)
  for (const [k, v] of chips) if (!(out[k] ??= []).includes(v)) out[k].push(v)
  return out
}
export function matches(c: Cluster, r: Rules) {
  return Object.entries(r).every(([k, vs]) => vs.includes(c.labels[k]))
}
export function yaml(chips: Chip[]) {
  const rows = Object.entries(rulesOf(chips)).map(
    ([k, v]) => `  ${JSON.stringify(k)}: ${JSON.stringify(v.length === 1 ? v[0] : v)}`,
  )
  return rows.length ? 'selector:\n' + rows.join('\n') : 'selector: {}'
}
export function group(clusters: Cluster[], key: string) {
  const out = new Map<string, Cluster[]>()
  for (const c of clusters) {
    const value = c.labels[key] ?? ''
    if (!out.has(value)) out.set(value, [])
    out.get(value)!.push(c)
  }
  return [...out.entries()].sort(([a], [b]) => a.localeCompare(b))
}
