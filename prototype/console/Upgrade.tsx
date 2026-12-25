import { useState } from 'react'
import {
  ArrowRight,
  ArrowUpRight,
  Check,
  CheckCircle2,
  ChevronRight,
  CircleCheck,
  FileCode2,
  FileDiff,
  GitCompareArrows,
  LockKeyhole,
  Pin,
  RotateCcw,
  ShieldCheck,
  TriangleAlert,
  Undo2,
} from 'lucide-react'
import { Dialog, Pill, SelectField, useDemo } from '../ui.tsx'
import {
  can,
  chartsFor,
  findCluster,
  isRollback,
  preview,
  primaryApp,
  revisionKey,
  suggested,
  versions,
  type Change,
  type Chart,
  type Cluster,
  type Line,
} from '../model.ts'
import { BlockTitle, clusterChoices, GuideLink, NoAccess, Notice, PageTitle } from './common.tsx'

export function Manifest({
  lines,
  mode = 'Diff',
}: {
  lines: Line[]
  mode?: 'Diff' | 'Current' | 'Candidate'
}) {
  const [expanded, setExpanded] = useState(false)
  const source = lines.filter(
    (l) => mode === 'Diff' || (mode === 'Current' ? l.mark !== '+' : l.mark !== '-'),
  )
  const changes = source.flatMap((l, i) => (l.mark === ' ' ? [] : [i]))
  const compact = mode === 'Diff' && changes.length > 0 && !expanded
  const visible = (i: number) => !compact || changes.some((n) => Math.abs(n - i) <= 3)
  return (
    <pre className="manifest" aria-label={mode + ' manifest'} tabIndex={0}>
      {source.map(({ mark, text }, i) => {
        if (!visible(i)) {
          if (i > 0 && !visible(i - 1)) return null
          let end = i + 1
          while (end < source.length && !visible(end)) end++
          return (
            <button key={i} className="show-lines" onClick={() => setExpanded(true)}>
              ··· Show {end - i} unchanged lines
            </button>
          )
        }
        return (
          <span
            key={i}
            className={mode !== 'Diff' ? '' : mark === '-' ? 'removed' : mark === '+' ? 'added' : ''}
          >
            <i aria-hidden="true">{i + 1}</i>
            <b>{mode === 'Diff' ? mark : ' '}</b>
            {text}
            {'\n'}
          </span>
        )
      })}
    </pre>
  )
}

type Plan = {
  cluster: Cluster
  change: Change
  count: number
  proof: string
}
function Confirmation({
  plan,
  close,
  complete,
}: {
  plan: Plan
  close: () => void
  complete: (failed: boolean) => void
}) {
  const { act, fleet } = useDemo()
  const { cluster: c, change, count, proof } = plan
  const [confirmation, setConfirmation] = useState('')
  const [error, setError] = useState('')
  const [failReadiness, setFailReadiness] = useState(false)
  const production = c.group === 'Production'
  const back = isRollback(c, change.version)
  const verb = back ? 'Roll back' : 'Upgrade'
  const others = fleet.clusters.filter((item) => item.id !== c.id)
  function apply() {
    const result = act({ kind: 'upgrade', id: c.id, to: change, proof, confirmation, failReadiness }, true)
    if (result.error) setError(result.message)
    else complete(failReadiness)
  }
  return (
    <Dialog title={`${verb} one controller?`} close={close}>
      <div className="confirm-target">
        <strong>{c.id}</strong>
        <span>
          {c.group} / {c.region}
        </span>
        <div>
          <code>{c.version}</code>
          <ArrowRight size={17} />
          <code>{change.version}</code>
        </div>
      </div>
      <p>
        {count} of {chartsFor(c).length} charts change.{' '}
        {change.pinned && !c.pinned && 'The two environment bindings will be pinned on this cluster. '}
        The other {others.length} controllers stay at their current versions.
      </p>
      <details className="unchanged">
        <summary>Check excluded clusters</summary>
        {others.map((item) => (
          <div key={item.id}>
            {item.id}
            <code>{item.version}</code>
          </div>
        ))}
      </details>
      {!back && (
        <label className="grant-action">
          <input
            type="checkbox"
            checked={failReadiness}
            onChange={(e) => setFailReadiness(e.target.checked)}
          />
          Simulate a failed readiness check
        </label>
      )}
      {production && (
        <label className="field">
          Type {c.id} to confirm this production change
          <input
            value={confirmation}
            placeholder={c.id}
            onChange={(e) => setConfirmation(e.target.value)}
            autoComplete="off"
          />
        </label>
      )}
      <small>Simulated rollout. No Kubernetes API will be called.</small>
      {error && <p role="alert">{error}</p>}
      <div className="modal-actions">
        <button className="btn outline" onClick={close}>
          Cancel
        </button>
        <button className="btn primary" disabled={production && confirmation !== c.id} onClick={apply}>
          {verb} {c.id}
        </button>
      </div>
    </Dialog>
  )
}

export function Upgrade() {
  const { route, fleet, go } = useDemo()
  const c = findCluster(fleet, route.id)
  const charts = chartsFor(c)
  const [requested, patch, focus] = (route.item ?? '').split('~')
  const to = versions.find((v) => v === requested && v !== c.version) ?? suggested(c)
  const pinning = patch === 'pin' && requested === to
  const [chart, setChart] = useState<Chart>(
    charts.find((name) => name === focus) ?? (pinning ? 'billing-worker' : primaryApp),
  )
  const [mode, setMode] = useState<'Diff' | 'Current' | 'Candidate'>('Diff')
  const [plan, setPlan] = useState<Plan>()
  const [completed, setCompleted] = useState<Plan & { failed: boolean }>()
  const rollback = isRollback(c, to)
  const previous = c.previous?.version === to && rollback ? c.previous : undefined
  const pinned = pinning || (previous?.pinned ?? c.pinned)
  const change: Change = { version: to, pinned }
  const result = preview(c, change)
  const file = result.files.find((f) => f.chart === chart)!
  const permitted = can(fleet, 'upgrade', c)
  const verb = rollback ? 'Roll back' : 'Upgrade'
  const intro = route.brand === 'draft' ? 'Change review' : 'Controller upgrade'
  function request() {
    setPlan({ cluster: c, change, proof: revisionKey(c), count: result.count })
  }
  const selectVersion = (v: string) => go('upgrade', c.id, v)
  const selectCluster = (id: string) => go('upgrade', id)
  const selectChart = (name: Chart) => {
    setChart(name)
    setMode('Diff')
  }

  if (completed) {
    const from = completed.cluster.version
    const rolled = isRollback(completed.cluster, c.version)
    const failed = completed.failed
    return (
      <>
        <PageTitle
          title={failed ? 'Automatic rollback' : rolled ? 'Controller rolled back' : 'Controller upgraded'}
          text="Simulated rollout complete."
        />
        <section className="panel outcome">
          {failed ? (
            <TriangleAlert size={34} color="var(--amber)" />
          ) : (
            <span className="result-check">
              <CheckCircle2 size={36} />
            </span>
          )}
          <h2>
            {c.id} is running {c.version}
          </h2>
          {failed ? (
            <p>
              checkout-api failed its readiness check on {completed.change.version}. Gantry restored the
              previous controller and chart bindings.
            </p>
          ) : (
            <p>
              {from} <ArrowRight size={17} /> {c.version} on one cluster. All {charts.length} managed charts
              passed the demo readiness check.
            </p>
          )}
          <div className="actions">
            <button className="btn primary" onClick={() => go('cluster', c.id)}>
              View cluster
              <ArrowRight />
            </button>
            {failed ? (
              <button className="btn outline" onClick={() => setCompleted(undefined)}>
                Review plan
              </button>
            ) : (
              <button
                className="btn outline"
                onClick={() => {
                  setCompleted(undefined)
                  selectVersion(from)
                }}
              >
                <Undo2 /> {rolled ? 'Compare previous version' : 'Preview rollback'}
              </button>
            )}
          </div>
        </section>
        <section className="panel">
          <BlockTitle title="Fleet after rollout">
            <button className="text-link" onClick={() => go('audit', c.id)}>
              Audit log <ArrowUpRight size={15} />
            </button>
          </BlockTitle>
          <div className="after-list">
            {fleet.clusters.map((other) => (
              <button key={other.id} onClick={() => go('cluster', other.id)}>
                <strong>{other.id}</strong>
                <code>{other.version}</code>
                {other.id !== c.id ? (
                  <Pill>Unchanged</Pill>
                ) : failed ? (
                  <Pill kind="warn">Restored</Pill>
                ) : (
                  <Pill kind="good">Updated</Pill>
                )}
                <ChevronRight size={15} />
              </button>
            ))}
          </div>
        </section>
      </>
    )
  }
  return (
    <>
      <PageTitle title={intro} text="Compare the same Helm inputs under two controller versions.">
        <GuideLink topic="upgrades" />
      </PageTitle>
      <div className="panel review-controls">
        <SelectField label="Target cluster" value={c.id} onChange={selectCluster} choices={clusterChoices} />
        <div className="current-version">
          <span>Current</span>
          <strong>{c.version}</strong>
        </div>
        <ArrowRight className="version-arrow" size={19} />
        <SelectField
          label="Candidate version"
          value={to}
          onChange={selectVersion}
          choices={versions
            .filter((v) => v !== c.version)
            .reverse()
            .map((v) => [v, v + (v === c.previous?.version ? ' (previous)' : '')])}
        />
        <button className="btn primary" onClick={request} disabled={result.blocked || !permitted}>
          {result.blocked || !permitted ? <LockKeyhole /> : rollback ? <RotateCcw /> : <GitCompareArrows />}
          {verb} 1 cluster
        </button>
      </div>
      <NoAccess c={c} action="upgrade" />
      {result.blocked ? (
        <Notice
          tone="danger"
          icon={<TriangleAlert />}
          title="Upgrade blocked · 2 required variables would be removed"
          action={
            <button className="btn outline" onClick={() => selectVersion(to + '~pin')}>
              <Pin />
              Pin both variables
            </button>
          }
        >
          <b>checkout-api</b> would lose <code>SERVER_PORT</code> and <code>SESSION_STORE</code>. Pin their
          current bindings in this cluster’s proposed values and check again.
        </Notice>
      ) : (
        <Notice
          tone="good"
          icon={<ShieldCheck />}
          title={pinning ? 'Both variables retained in the new preview' : 'No required bindings removed'}
          action={
            pinning ? (
              <button className="btn outline small" onClick={() => selectVersion(to)}>
                Undo pin
              </button>
            ) : undefined
          }
        >
          {result.count
            ? 'Review the billing-worker label change before applying.'
            : 'All rendered manifests match.'}{' '}
          The other {fleet.clusters.length - 1} clusters are excluded.
        </Notice>
      )}
      <section className="panel diff-workspace">
        <div className="file-list">
          <div className="file-heading">
            <h2>Managed charts</h2>
            <small>
              {result.count} changed out of {charts.length}
            </small>
          </div>
          {result.files.map((f) => (
            <button key={f.chart} aria-pressed={chart === f.chart} onClick={() => selectChart(f.chart)}>
              {f.changed ? <FileDiff size={17} /> : <FileCode2 size={17} />}
              <span>
                {f.chart}
                <small>{f.removed.length ? '2 removals' : f.changed ? 'Label changed' : 'Unchanged'}</small>
              </span>
              {f.removed.length > 0 ? (
                <TriangleAlert className="file-risk" size={16} />
              ) : f.changed ? (
                <span className="changed-dot" />
              ) : (
                <Check size={15} />
              )}
            </button>
          ))}
        </div>
        <div className="file-preview">
          <div className="file-toolbar">
            <code>{chart}/deployment.yaml</code>
            <div className="segmented">
              {(['Diff', 'Current', 'Candidate'] as const).map((v) => (
                <button key={v} aria-pressed={v === mode} onClick={() => setMode(v)}>
                  {v}
                </button>
              ))}
            </div>
          </div>
          {!file.changed && mode === 'Diff' && (
            <div className="matching">
              <CircleCheck size={15} /> No changes to this manifest
            </div>
          )}
          <Manifest key={chart} lines={file.lines} mode={mode} />
        </div>
      </section>
      <div className="review-bottom">
        <span>Chart revisions are fixed for this preview. Secret references show names only.</span>
        <button className="btn outline small" onClick={() => go('cluster', c.id)}>
          Inspect {c.id}
          <ChevronRight />
        </button>
      </div>
      {plan && (
        <Confirmation
          plan={plan}
          close={() => setPlan(undefined)}
          complete={(failed) => {
            setCompleted({ ...plan, failed })
            setPlan(undefined)
            document.querySelector('.stage')?.scrollTo(0, 0)
          }}
        />
      )}
    </>
  )
}
