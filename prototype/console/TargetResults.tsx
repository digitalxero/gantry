import { useState } from 'react'
import { ArrowRight, Boxes, ChevronRight, CircleCheck, Info, TriangleAlert } from 'lucide-react'
import { derivedProject, formatLabel, mismatches, requirements, valueFor, type Label } from '../labels.ts'
import { releases, reviewDeployment, type Chart, type Cluster } from '../model.ts'
import { tracking } from '../shipping.ts'
import { Pill, useDemo } from '../ui.tsx'
import { Empty } from './common.tsx'

type Target = ReturnType<typeof reviewDeployment>['targets'][number]
function Field({ name, value }: { name: string; value?: string }) {
  return (
    <span className="target-data">
      <small>{name}</small>
      <code>{value ?? '—'}</code>
    </span>
  )
}

function Inputs({ target }: { target: Target }) {
  const { c, inputs } = target
  if (!inputs) return null
  return (
    <div className="value-sources">
      <h3>
        Helm values for {c.id} <small>Lowest to highest priority</small>
      </h3>
      <ol>
        {inputs.layers.map(({ path, origin }, i) => (
          <li key={path}>
            <span>{i + 1}</span>
            <code>{path}</code>
            <small className={origin === 'Missing' ? 'missing-path' : ''}>{origin}</small>
          </li>
        ))}
      </ol>
      {!inputs.missing.length && (
        <div className="effective-values">
          <span>
            Release <b>{tracking.chart}</b>
          </span>
          <span>
            Team <b>{tracking.team}</b>
          </span>
          <span>
            Namespace <b>{tracking.namespace}</b>
          </span>
          <span>
            HPA <s>enabled</s> <b>disabled by tracking</b>
          </span>
          <span>
            KEDA <b>min 1 · max 1</b>
          </span>
          <span>
            Ignore <b>Deployment /spec/replicas</b>
          </span>
          <span>
            Chart release <code>{tracking.chartRelease}</code>
          </span>
          <span>
            Image release <code>{tracking.imageRelease}</code>
          </span>
        </div>
      )}
      <small>
        First two files come from the shared repo. The last three come from the service repo. Simulated files
        stand in for unavailable sources.
      </small>
    </div>
  )
}

function MatchedRow({ target, filters, chart }: { target: Target; filters: Label[]; chart: Chart }) {
  const { go } = useDemo()
  const { c, state, inputs, current } = target
  const reason = state === 'Deploy' ? 'Ready' : state === 'Queue' ? 'Paused' : state
  const tone =
    state === 'Denied' || state === 'Missing values'
      ? 'danger'
      : state === 'Queue' || state === 'Already queued'
        ? 'warn'
        : 'good'
  const detailed = c.sample === 'shipping'
  return (
    <details className={'target-detail' + (detailed ? ' with-project' : '')}>
      <summary className="target-grid" title={'Inspect match for ' + c.id}>
        <span className="target-id">
          <Boxes size={16} />
          {c.id}
        </span>
        <Field name="Environment" value={valueFor(c, 'environment')} />
        {detailed ? (
          <>
            <Field name="Project" value={valueFor(c, 'project')} />
            <Field name="Cluster type" value={valueFor(c, 'cluster_type')} />
          </>
        ) : (
          <>
            <Field name="Region" value={c.region} />
            <Field name="Provider" value={c.provider} />
          </>
        )}
        <span className="target-result">
          <Pill kind={tone}>{reason}</Pill>
          <ChevronRight size={15} />
        </span>
      </summary>
      <div className="target-explain">
        <div className="why-labels">
          <strong>Matched</strong>
          {filters
            .filter((f) => valueFor(c, f.key) === f.value)
            .map((f) => (
              <code key={f.key}>{formatLabel(f)}</code>
            ))}
        </div>
        {detailed && (
          <p>
            {derivedProject(c) ? (
              <>
                The Shipping rule maps <code>{c.labels.environment}</code> to{' '}
                <code>project={valueFor(c, 'project')}</code>. Shared values still use{' '}
                <code>{c.labels.environment}</code>.
              </>
            ) : c.labels.project ? (
              'The explicit project label takes precedence over the Shipping rule.'
            ) : (
              'This cluster has no project label.'
            )}
          </p>
        )}
        {inputs && <Inputs target={target} />}
        <div className="why-footer">
          <small>
            {chart} · {current} → {releases[chart][0].sha}
          </small>
          <button className="text-link" onClick={() => go('cluster', c.id)}>
            Inspect {c.id} <ArrowRight size={14} />
          </button>
        </div>
      </div>
    </details>
  )
}

function ExcludedRow({ c, missed }: { c: Cluster; missed: ReturnType<typeof mismatches> }) {
  const { go } = useDemo()
  return (
    <div className="excluded-row">
      <button className="text-link" onClick={() => go('cluster', c.id)}>
        {c.id}
        <ChevronRight size={14} />
      </button>
      <div>
        {missed.map(({ key, actual, expected }) => (
          <div key={key}>
            <code>{actual === undefined ? 'Missing ' + key : key + '=' + actual}</code>
            <span>
              needs <b>{expected.join(' or ')}</b>
            </span>
          </div>
        ))}
      </div>
    </div>
  )
}

export function TargetResults({
  chart,
  filters,
  pending,
  previewOnly,
}: {
  chart: Chart
  filters: Label[]
  pending?: string
  previewOnly: boolean
}) {
  const { fleet, go, route } = useDemo()
  const [excluded, setExcluded] = useState(false)
  if (pending || !filters.length)
    return (
      <section className="panel no-selector">
        <Empty
          text={pending || 'Add a label to select deployment targets. An empty selector deploys nowhere.'}
        />
      </section>
    )
  const rules = requirements(filters)
  const plan = reviewDeployment(fleet, { chart, sha: releases[chart][0].sha, filters })
  const others = fleet.clusters
    .map((c) => ({ c, missed: mismatches(c, rules) }))
    .filter((row) => row.missed.length > 0)
    .sort((a, b) => a.missed.length - b.missed.length || a.c.id.localeCompare(b.c.id))
  const blocked = plan.denied + plan.incomplete
  const matches = plan.targets.length
  const view = { ...route.view, filters }
  const shipping = view.sample === 'shipping'
  return (
    <section className="panel target-results">
      <div className="results-heading">
        <div className="match-tabs">
          <button aria-pressed={!excluded} onClick={() => setExcluded(false)}>
            Matched <span>{matches}</span>
          </button>
          <button aria-pressed={excluded} onClick={() => setExcluded(true)}>
            Excluded <span>{others.length}</span>
          </button>
        </div>
        <small aria-live="polite" className={blocked ? 'target-blocked' : ''}>
          {blocked ? (
            <>
              <TriangleAlert size={15} />
              {blocked} blocked · {matches} selected
            </>
          ) : matches ? (
            <>
              <CircleCheck size={15} />
              {matches} of {fleet.clusters.length} selected
            </>
          ) : (
            'No clusters selected'
          )}
        </small>
      </div>
      {excluded ? (
        others.length ? (
          others.map((row) => <ExcludedRow key={row.c.id} {...row} />)
        ) : (
          <Empty text="Every cluster matches this selector." />
        )
      ) : matches ? (
        <>
          <div className="target-grid target-columns" aria-hidden="true">
            <span>Cluster</span>
            <span>Environment</span>
            <span>{shipping ? 'Project' : 'Region'}</span>
            <span>{shipping ? 'Cluster type' : 'Provider'}</span>
            <span>Deployment</span>
          </div>
          {plan.targets.map((t) => (
            <MatchedRow key={t.c.id} target={t} filters={filters} chart={chart} />
          ))}
        </>
      ) : (
        <Empty text="No clusters match. Open Excluded to see which labels differ." />
      )}
      {plan.incomplete > 0 && (
        <div className="target-message">
          <TriangleAlert size={16} />
          <span>
            Some clusters match the labels but lack Tracking values in this example. Expand a row to see the
            missing files. The entire deployment is blocked.
          </span>
        </div>
      )}
      {plan.denied > 0 && (
        <div className="target-message">
          <TriangleAlert size={16} />
          <span>
            Your current role cannot deploy to every match. Review the denied clusters before deploying.
          </span>
        </div>
      )}
      <div className="target-links">
        <small>
          <Info size={14} />
          {excluded
            ? 'Each key must match.'
            : chart === 'tracking'
              ? 'Expand a cluster to trace its values files.'
              : 'Expand a cluster to check the match.'}
        </small>
        <div className="actions">
          <button
            className="text-link"
            disabled={!matches || previewOnly}
            onClick={() => go('clusters', undefined, undefined, undefined, view)}
          >
            View clusters <ArrowRight size={15} />
          </button>
          <button
            className="text-link"
            disabled={!matches || previewOnly}
            onClick={() => go('apps', chart, undefined, undefined, view)}
          >
            View app <ArrowRight size={15} />
          </button>
        </div>
      </div>
    </section>
  )
}
