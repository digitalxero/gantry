import { useEffect, useState } from 'react'
import {
  ApiError,
  api,
  message,
  type Autoscaling,
  type Gate,
  type Job,
  type Review,
  type Strategy,
} from './api'

export const strategyName = (strategy: Strategy) => (strategy === 'ab' ? 'A/B' : 'Blue/green')
const operator = { gte: '≥', lte: '≤', gt: '>', lt: '<' }
const metric = (gate: Gate, value: number | string) =>
  gate.unit === 'ratio'
    ? Number((Number(value) * 100).toPrecision(12)) + '%'
    : typeof value === 'string'
      ? value
      : Number(value.toPrecision(6)).toString()
const threshold = (check: Gate) => operator[check.operator] + ' ' + metric(check, check.threshold)
const duration = (ms: number | null) =>
  ms === null
    ? '—'
    : ms < 1000
      ? ms + ' ms'
      : ms < 60000
        ? (ms / 1000).toFixed(2) + ' s'
        : Math.floor(ms / 60000) + 'm ' + Math.floor((ms / 1000) % 60) + 's'
const label = (s: string) => s.replaceAll('_', ' ')

function ScalingPolicy({ policy }: { policy: Autoscaling }) {
  return (
    <div className="list">
      <div className="line">
        <strong>Shared scale target</strong>
        <code>Up to {policy.maxReplicas} replicas</code>
      </div>
      {policy.previewPercent !== undefined && (
        <div className="line">
          <span>Expected preview traffic</span>
          <code>{policy.previewPercent}%</code>
        </div>
      )}
      <small>
        Both slots can run during cutover. Allow up to {policy.maxReplicas * 2} pods per cluster until the
        previous version retires.
      </small>
    </div>
  )
}

export function RolloutSummary({ review }: { review: Review }) {
  const { strategy, analysis } = review
  if (!strategy || !analysis) return null
  return (
    <section className="delivery">
      <div className="subheading">
        <strong>{strategyName(strategy)} promotion</strong>
        <span className="badge">Prometheus</span>
      </div>
      <p>
        {strategy === 'ab'
          ? 'The preview cohort goes first. Gantry checks again after switching the main Service.'
          : 'Gantry switches traffic once the candidate is ready and keeps the previous version running during analysis.'}{' '}
        The first deployment has a single live check window.
      </p>
      {analysis.autoscaling && <ScalingPolicy policy={analysis.autoscaling} />}
      <div className="list">
        {analysis.checks.map((check) => (
          <div className="line" key={check.name}>
            <span>{check.name}</span>
            <code>{threshold(check)}</code>
          </div>
        ))}
      </div>
      <p>
        Start after {analysis.initialDelay}, then check every {analysis.interval}. Require {analysis.passes}{' '}
        consecutive passes. Restore the previous route after {analysis.failures} consecutive failures or{' '}
        {analysis.timeout} without approval. Keep the previous pods for at least {analysis.drainDelay} after
        cutover.
      </p>
    </section>
  )
}

type Window = {
  scale?: { demand: number; stable: number; candidate: number }
  rounds: number
  passes: number
  failures: number
  checks: (Gate & { value?: number; state: string })[]
}
type Progress = {
  autoscaling?: Autoscaling
  strategy: Strategy
  phase: string
  stable?: { slot: string }
  candidate: { slot: string }
  preview?: Window
  live?: Window
  reason?: string
  requiredPasses: number
  requiredFailures: number
}
type Milestones = {
  first: number | null
  p50: number | null
  p95: number | null
  p99: number | null
  all: number | null
}
const stages = {
  renderWaitMs: 'Waiting for renderer',
  sourceMs: 'Source',
  renderMs: 'Render',
  preflightMs: 'Dry run',
  applyMs: 'Apply',
  readyMs: 'Readiness',
  analysisMs: 'Analysis',
  observationWaitMs: 'Waiting to sample (included in analysis)',
}
type Delivery = {
  total: number
  queued: number
  running: number
  succeeded: number
  failed: number
  slowest?: string
  retried: number
  validatedMs: Milestones
  elapsedMs: number
  targets?: {
    cluster: string
    status: string
    code?: string
    timing?: Partial<Record<keyof typeof stages, number>>
    progress: Progress | null
  }[]
}

function Analysis({ progress: p, window: w, title }: { progress: Progress; window: Window; title: string }) {
  return (
    <div className="list">
      <div className="subheading">
        <strong>{title}</strong>
        <small>
          {w.rounds === 0
            ? 'Waiting for samples'
            : w.failures
              ? w.failures + ' / ' + p.requiredFailures + ' consecutive failures'
              : w.passes + ' / ' + p.requiredPasses + ' consecutive passes'}
        </small>
      </div>
      {w.scale && (
        <div className="line">
          <span>At last check · {w.scale.demand} requested</span>
          <code>
            {p.stable && p.stable.slot + ' ' + w.scale.stable + ' · '}
            {p.candidate.slot} {w.scale.candidate}
          </code>
        </div>
      )}
      {w.checks.map((c) => (
        <div className="line gate" key={c.name}>
          <span>
            {c.name} <code>{threshold(c)}</code>
          </span>
          <span>
            <code>{c.value === undefined ? '—' : metric(c, c.value)}</code>{' '}
            <span
              className={
                'badge ' + (c.state === 'passed' ? 'good' : c.state === 'failed' ? 'danger' : 'warning')
              }
            >
              {label(c.state)}
            </span>
          </span>
        </div>
      ))}
    </div>
  )
}

export function DeliveryPanel({ job }: { job: Job }) {
  const [delivery, setDelivery] = useState<Delivery>()
  const [error, setError] = useState('')
  useEffect(() => {
    let stopped = false
    let timer: ReturnType<typeof setTimeout>
    async function update() {
      try {
        const next = await api<Delivery>(
          'releases/' + encodeURIComponent(job.release) + '?cluster=' + encodeURIComponent(job.cluster),
        )
        if (stopped) return
        setDelivery(next)
        setError('')
        if (!next.running && !next.queued) return
      } catch (e) {
        if (stopped) return
        const unavailable = e instanceof ApiError && e.status === 404
        setDelivery(undefined)
        setError(unavailable ? 'Fleet timing is unavailable for this release or access scope.' : message(e))
        if (unavailable || (e instanceof ApiError && e.status < 500)) return
      }
      timer = setTimeout(update, 3000)
    }
    void update()
    return () => {
      stopped = true
      clearTimeout(timer)
    }
  }, [job.release, job.cluster])
  const v = delivery
  const target = v?.targets?.find((t) => t.cluster === job.cluster)
  const p = target?.progress
  const timing = target?.timing
  return (
    <>
      <p>{label(target?.code || job.result?.code || 'Awaiting controller receipt')}</p>
      {error && <p className="warning">{error}</p>}
      {!v && !error && <small>Loading release progress…</small>}
      {v && (
        <section className="delivery" aria-label="Release validation">
          <div className="subheading">
            <strong>
              {v.succeeded} of {v.total} validated
            </strong>
            <small>{duration(v.elapsedMs)} elapsed</small>
          </div>
          <progress aria-label="Destinations validated" value={v.succeeded} max={v.total} />
          <p className={v.failed ? 'danger' : ''}>
            {v.queued} queued · {v.running} running · {v.failed} failed · {v.retried} retried
          </p>
          <dl className="milestones">
            {(['first', 'p50', 'p95', 'p99', 'all'] as const).map((key) => (
              <div key={key}>
                <dt>{key === 'all' ? 'All' : key === 'first' ? 'First' : key}</dt>
                <dd>{duration(v.validatedMs[key])}</dd>
              </div>
            ))}
          </dl>
          <small>
            {v.validatedMs.all === null
              ? 'Completion requires every destination in the original release.'
              : 'Last validated on ' + v.slowest}{' '}
            Times start when the hub records the release.
          </small>
        </section>
      )}
      {p && (
        <section className="delivery">
          <div className="subheading">
            <strong>
              {strategyName(p.strategy)} · {job.cluster}
            </strong>
            <span className={'badge ' + (p.phase === 'promoted' ? 'good' : p.reason ? 'danger' : 'warning')}>
              {label(p.phase)}
            </span>
          </div>
          <p>
            {p.stable ? 'Previous slot ' + p.stable.slot + ' · ' : ''}Candidate slot {p.candidate.slot}
            {p.reason && ' · ' + label(p.reason)}
          </p>
          {p.autoscaling && <ScalingPolicy policy={p.autoscaling} />}
          {p.preview && <Analysis title="Preview cohort" progress={p} window={p.preview} />}
          {p.live && <Analysis title="Live traffic" progress={p} window={p.live} />}
        </section>
      )}
      {timing && (
        <details>
          <summary>Controller timings · {job.cluster}</summary>
          {(Object.keys(stages) as (keyof typeof stages)[]).map(
            (key) =>
              timing[key] !== undefined && (
                <div className="line" key={key}>
                  <span>{stages[key]}</span>
                  <code>{duration(timing[key])}</code>
                </div>
              ),
          )}
        </details>
      )}
    </>
  )
}
