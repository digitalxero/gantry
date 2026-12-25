import { createContext, useContext, useState, type ReactNode } from 'react'
import { ArrowRight, CircleCheck, GitCommitHorizontal, Rocket, TriangleAlert } from 'lucide-react'
import { formatLabel, type Label } from '../labels.ts'
import { availableCharts, releases, reviewDeployment, type Chart, type Release } from '../model.ts'
import { Dialog, Pill, SelectField, useDemo } from '../ui.tsx'
import { FilterField, LabelText } from './FleetFilters.tsx'

type Plan = ReturnType<typeof reviewDeployment>
type Receipt = { plan: Plan; batch: number }
const count = (n: number) => n + ' cluster' + (n === 1 ? '' : 's')

function DeploymentReview({ initial, close }: { initial: Release; close: () => void }) {
  const { fleet, act, go, route } = useDemo()
  const [release, setRelease] = useState(initial)
  const [draft, setDraft] = useState('')
  const [confirmation, confirm] = useState('')
  const [error, setError] = useState('')
  const [receipt, record] = useState<Receipt>()
  const { chart, sha, filters } = release
  const plan = receipt?.plan ?? reviewDeployment(fleet, release)
  const { targets, changes, denied, incomplete, production } = plan
  const queued = changes.filter((t) => t.state === 'Queue').length
  const pending = !!draft.trim()
  const blocked =
    !!denied || !!incomplete || !changes.length || pending || (!!production && confirmation !== 'production')
  function update(part: Partial<Release>) {
    setRelease({ ...release, ...part })
    confirm('')
    setError('')
  }
  function send() {
    const result = act({ kind: 'deploy', release, proof: plan.proof, confirmation }, true)
    if (result.error) setError(result.message)
    else record({ plan, batch: result.fleet.deliveries[0].batch! })
  }
  const excluded = fleet.clusters.filter((c) => !targets.some((t) => t.c.id === c.id))
  const view = { ...route.view, filters }
  return (
    <Dialog
      title={receipt ? 'Deployment #' + receipt.batch : 'Deploy application'}
      className="deploy-dialog"
      wide
      close={close}
    >
      {receipt ? (
        <div className="delivery-receipt" role="status">
          <CircleCheck size={30} />
          <div>
            <h3>
              {chart} <code>{sha}</code>
            </h3>
            <p>
              {changes.length - queued} delivered · {queued} queued · {fleet.clusters.length - changes.length}{' '}
              unchanged
            </p>
          </div>
        </div>
      ) : (
        <>
          <div className="release-fields">
            <SelectField
              label="Application"
              value={chart}
              choices={availableCharts(fleet)}
              onChange={(value) => {
                const chart = value as Chart
                update({ chart, sha: releases[chart][0].sha })
              }}
            />
            <SelectField
              label="Git revision"
              value={sha}
              choices={releases[chart].map((r) => [r.sha, r.sha + ' · ' + r.summary])}
              onChange={(sha) => update({ sha })}
            />
          </div>
          <div className="target-selection">
            <div className="target-heading">
              <strong>Target clusters</strong>
              <small aria-live="polite">
                {targets.length} of {fleet.clusters.length} selected
              </small>
            </div>
            <FilterField
              filters={filters}
              draft={draft}
              setDraft={setDraft}
              change={(filters) => update({ filters })}
              label="Filter deployment targets"
              labelsOnly
              placeholder={
                route.view.sample === 'shipping'
                  ? 'Add a label, e.g. project=lab'
                  : 'Add a label, e.g. environment=dev'
              }
            />
            {!filters.length && !draft && (
              <div className="target-examples">
                {[...new Set(fleet.clusters.map((c) => c.labels.environment).filter(Boolean))]
                  .sort()
                  .map((v) => {
                    const label = { key: 'environment', value: v }
                    return (
                      <button
                        key={v}
                        className="toggle-label"
                        aria-label={'Target ' + formatLabel(label)}
                        onClick={() => update({ filters: [label] })}
                      >
                        <LabelText label={label} />
                      </button>
                    )
                  })}
              </div>
            )}
          </div>
        </>
      )}
      {!!targets.length ? (
        <div className="deployment-list">
          <div className="deployment-row deployment-head">
            <span>Cluster</span>
            <span>{receipt ? 'Before' : 'Current'}</span>
            <span></span>
            <span>{receipt ? 'Requested' : 'Revision'}</span>
            <span>{receipt ? 'Result' : 'Action'}</span>
          </div>
          {targets.map(({ c, state, current, queued, inputs }) => {
            const outcome =
              receipt && state === 'Deploy' ? 'Delivered' : receipt && state === 'Queue' ? 'Queued' : state
            return (
              <div className="deployment-row" key={c.id}>
                <span className="deploy-cluster">
                  <strong>{c.id}</strong>
                  <small className={c.group === 'Production' ? 'production-target' : ''}>{c.group}</small>
                </span>
                <code>{current}</code>
                <ArrowRight size={14} />
                <code>{sha}</code>
                <Pill
                  kind={
                    state === 'Denied' || state === 'Missing values'
                      ? 'danger'
                      : state === 'Queue' || state === 'Already queued'
                        ? 'warn'
                        : state === 'Up to date'
                          ? 'subtle'
                          : 'good'
                  }
                >
                  {outcome}
                </Pill>
                {state === 'Missing values' &&
                  inputs?.missing.map(({ path }) => (
                    <small key={path} className="queued-next">
                      {path}
                    </small>
                  ))}
                {queued && queued.sha !== sha && (
                  <small className="queued-next">Follows queued commit {queued.sha}</small>
                )}
              </div>
            )
          })}
        </div>
      ) : (
        <div className="choose-destinations">
          {filters.length
            ? 'No clusters match these labels. Change or remove a filter.'
            : 'Choose at least one label to see the destinations.'}
        </div>
      )}
      {targets.length > 0 && excluded.length > 0 && (
        <details className="excluded-targets">
          <summary>{count(excluded.length)} excluded</summary>
          <p>{excluded.map((c) => c.id).join(', ')}</p>
        </details>
      )}
      {!receipt && !!denied ? (
        <div className="deploy-warning" role="alert">
          <TriangleAlert size={18} />{' '}
          <span>
            Your team can’t deploy to {count(denied)} in this selection. Change the filters to continue. No
            changes have been made.
          </span>
        </div>
      ) : !receipt && incomplete ? (
        <div className="deploy-warning" role="alert">
          <TriangleAlert size={18} />
          <span>
            Required values files are missing on {count(incomplete)} in this example. Narrow the selector to
            continue. No changes have been made.
          </span>
        </div>
      ) : !receipt && production > 0 ? (
        <label className="field production-check">
          Type production to confirm changes to {production} production{' '}
          {production === 1 ? 'cluster' : 'clusters'}
          <input
            autoComplete="off"
            placeholder="production"
            value={confirmation}
            onChange={(e) => confirm(e.target.value)}
          />
        </label>
      ) : null}
      {!receipt && !!queued && (
        <small className="paused-note">
          Paused controllers will apply this revision when delivery resumes.
        </small>
      )}
      {error && (
        <div className="label-error" role="alert">
          {error}
        </div>
      )}
      {receipt ? (
        <div className="modal-actions">
          <button
            className="btn outline"
            onClick={() => {
              close()
              go('deliveries', undefined, undefined, undefined, view)
            }}
          >
            Delivery history
          </button>
          <button
            className="btn primary"
            onClick={() => {
              close()
              go('apps', chart, undefined, undefined, view)
            }}
          >
            View application <ArrowRight />
          </button>
        </div>
      ) : (
        <>
          <small className="deploy-note">
            <GitCommitHorizontal size={18} />{' '}
            {pending
              ? 'Finish adding the label or clear the text to continue.'
              : 'One simulated Git revision. Controller versions stay unchanged.'}
          </small>
          <div className="modal-actions">
            <button className="btn outline" onClick={close}>
              Cancel
            </button>
            <button className="btn primary" disabled={blocked} onClick={send}>
              <Rocket />
              {denied || incomplete
                ? 'Deployment blocked'
                : !targets.length
                  ? 'Deploy app'
                  : !changes.length
                    ? 'No changes'
                    : (queued === changes.length ? 'Queue for ' : 'Deploy to ') + count(changes.length)}
            </button>
          </div>
        </>
      )}
    </Dialog>
  )
}

// Keep the receipt mounted even if deploying removes the originating row
// from a search for its previous Git revision.
const Launch = createContext<((release: Release) => void) | null>(null)
export function Deployments({ children }: { children: ReactNode }) {
  const [release, setRelease] = useState<Release>()
  return (
    <Launch.Provider value={setRelease}>
      {children}
      {release && <DeploymentReview initial={release} close={() => setRelease(undefined)} />}
    </Launch.Provider>
  )
}

export function DeployButton({
  filters,
  chart: selected,
  group,
  disabled = false,
  compact = false,
  review = false,
}: {
  filters: Label[]
  chart?: Chart
  group?: string
  disabled?: boolean
  compact?: boolean
  review?: boolean
}) {
  const launch = useContext(Launch)!
  const { fleet } = useDemo()
  const chart = selected ?? availableCharts(fleet)[0]
  const name = group
    ? 'Deploy app to ' + group
    : compact
      ? 'Deploy ' + chart
      : review
        ? 'Review deployment'
        : 'Deploy app'
  return (
    <button
      className={group || compact ? 'deploy-group' : 'btn primary'}
      disabled={disabled}
      onClick={() => launch({ chart, sha: releases[chart][0].sha, filters })}
      aria-label={name}
      title={group || compact ? name : undefined}
    >
      <Rocket size={15} />
      {group || compact ? <span>Deploy</span> : name}
    </button>
  )
}
