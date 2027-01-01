import { useState } from 'react'
import {
  ArrowRight,
  Check,
  ChevronRight,
  CircleCheck,
  Clock,
  Download,
  GitBranch,
  GitCommitHorizontal,
  Inbox,
  Pause,
  Play,
  RadioTower,
  RotateCcw,
  Send,
  Webhook,
} from 'lucide-react'
import {
  branch,
  can,
  charts,
  defaultId,
  findCluster,
  type Chart,
  type ClusterID,
  type Cluster,
  type Delivery,
} from '../model.ts'
import { useDemo, Dialog, Pill, SelectField, When } from '../ui.tsx'
import { clusterChoices, Empty, NoAccess, Notice, PageTitle } from './common.tsx'

import { FilterField, useFleetFilters } from './FleetFilters.tsx'

export function ToggleDelivery({ c }: { c: Cluster }) {
  const { act, fleet } = useDemo()
  const count = fleet.deliveries.filter((d) => d.status === 'Queued' && d.id === c.id).length
  return (
    <button
      className="btn outline small"
      disabled={!can(fleet, 'pause', c)}
      onClick={() => act({ kind: 'pause', id: c.id })}
    >
      {c.paused ? <Play /> : <Pause />}
      {c.paused ? (count > 0 ? `Resume and deliver ${count}` : 'Resume delivery') : 'Pause delivery'}
    </button>
  )
}

function Trace({ delivery: d, close }: { delivery: Delivery; close: () => void }) {
  const { fleet, act, go } = useDemo()
  const c = findCluster(fleet, d.id)
  const [replayed, setReplayed] = useState(false)
  const queued = d.status === 'Queued'
  const steps = [
    {
      icon: Webhook,
      title: d.batch ? 'Application deployment #' + d.batch : 'Webhook received',
      text:
        d.chart === 'tracking'
          ? `shipping / tracking @ ${d.sha}`
          : d.batch
            ? `northwind/${d.chart} @ ${d.sha}`
            : `northwind/${d.chart} / ${branch(c)} / ${d.sha}`,
    },
    { icon: RadioTower, title: 'Event stored', text: `Sequence #${d.seq} routes to ${c.id} only.` },
    queued
      ? {
          icon: Clock,
          title: 'Waiting for delivery',
          text: 'Delivery is paused. Resume to process the queue.',
        }
      : {
          icon: CircleCheck,
          title: 'Controller acknowledged',
          text: `${c.id} accepted ${d.sha}. Current revision is ${c.revisions[d.chart]}.`,
        },
  ]
  return (
    <Dialog title={`Delivery #${d.seq}`} close={close}>
      <div className="trace-header">
        <b>{d.chart}</b>
        <Pill>{d.status}</Pill>
      </div>
      <ol className="trace">
        {steps.map((s) => (
          <li key={s.title}>
            <span>
              <s.icon size={19} />
            </span>
            <div>
              <strong>{s.title}</strong>
              <p>{s.text}</p>
            </div>
          </li>
        ))}
      </ol>
      <small>
        {d.batch ? 'Deployment #' + d.batch : 'Test push'} by {d.actor} at <When at={d.at} />
      </small>
      {replayed && (
        <Notice tone="good" icon={<Check />} title="Duplicate ignored">
          The controller already applied this event. The current revision is unchanged.
        </Notice>
      )}
      <NoAccess action={queued ? 'pause' : 'push'} c={c} />
      <div className="modal-actions">
        {queued ? (
          <ToggleDelivery c={c} />
        ) : (
          <button
            className="btn outline small"
            disabled={!can(fleet, 'push', c)}
            onClick={() => {
              const result = act({ kind: 'replay', id: c.id, seq: d.seq }, true)
              if (!result.error) setReplayed(true)
            }}
          >
            <RotateCcw />
            Replay event
          </button>
        )}
        <button className="btn primary small" onClick={() => go('cluster', c.id)}>
          View {c.id} <ArrowRight />
        </button>
      </div>
    </Dialog>
  )
}

export function PushButton({
  id = defaultId,
  chart = 'checkout-api',
  primary = true,
}: {
  id?: ClusterID
  chart?: Chart
  primary?: boolean
}) {
  const { fleet, act } = useDemo()
  const [show, setShow] = useState(false)
  const [seq, setSeq] = useState<number>()
  const [target, setTarget] = useState<ClusterID>(id)
  const [app, setApp] = useState<Chart>(chart)
  const c = findCluster(fleet, target)
  const event = fleet.deliveries.find((d) => d.seq === seq)
  function submit() {
    const result = act({ kind: 'push', id: target, chart: app }, true)
    if (!result.error) {
      setShow(false)
      setSeq(result.fleet.deliveries[0].seq)
    }
  }
  return (
    <>
      <button
        className={`btn ${primary ? 'primary' : 'outline'}`}
        onClick={() => {
          setTarget(id)
          setApp(chart)
          setShow(true)
        }}
      >
        <Send /> Test Git push
      </button>
      {show && (
        <Dialog title="Simulate a Git push" close={() => setShow(false)}>
          <p>Generate a webhook for one repository path. Gantry will route it to the matching cluster.</p>
          <SelectField
            label="Destination"
            choices={clusterChoices}
            value={target}
            onChange={(v) => setTarget(v as ClusterID)}
          />
          <SelectField
            label="Application"
            choices={charts}
            value={app}
            onChange={(v) => setApp(v as Chart)}
          />
          <div className="push-source">
            <GitBranch size={16} />
            <code>
              northwind/{app} / {branch(c)} / clusters/{c.id}
            </code>
          </div>
          {c.paused && (
            <Notice tone="warn" icon={<Pause />} title="Delivery is paused">
              The bus will hold this event until you resume {c.id}.
            </Notice>
          )}
          <NoAccess c={c} action="push" />
          <div className="modal-actions">
            <button className="btn outline" onClick={() => setShow(false)}>
              Cancel
            </button>
            <button className="btn primary" disabled={!can(fleet, 'push', c)} onClick={submit}>
              <Send /> Send test push
            </button>
          </div>
        </Dialog>
      )}
      {event && <Trace delivery={event} close={() => setSeq(undefined)} />}
    </>
  )
}

export function DeliveryList({ events, compact = false }: { events: Delivery[]; compact?: boolean }) {
  const { fleet } = useDemo()
  const [seq, setSeq] = useState<number>()
  // A short list drops an entry as newer ones arrive. Read the open delivery
  // from the fleet so its trace stays on screen.
  const selected = fleet.deliveries.find((d) => d.seq === seq)
  return (
    <div className={`delivery-list ${compact ? 'compact' : ''}`}>
      {events.map((d) => (
        <button key={d.seq} onClick={() => setSeq(d.seq)} title={`Inspect delivery #${d.seq}`}>
          <span className="event-icon">
            <GitCommitHorizontal size={20} />
          </span>
          <strong>
            {d.chart}
            <small>#{d.seq}</small>
          </strong>
          <code>{d.sha}</code>
          <span className="destination">
            <ArrowRight size={15} />
            {d.id}
          </span>
          <Pill>{d.status}</Pill>
          <When at={d.at} />
          <ChevronRight size={16} />
        </button>
      ))}
      {selected && <Trace delivery={selected} close={() => setSeq(undefined)} />}
    </div>
  )
}

export function Deliveries() {
  const { fleet, go } = useDemo()
  const { clusters, field, search, reset } = useFleetFilters()
  const [filter, setFilter] = useState('')
  const ids = new Set(clusters.map((c) => c.id))
  const events = fleet.deliveries.filter(
    (d) =>
      ids.has(d.id) &&
      (!filter || d.status === filter) &&
      [d.id, d.sha, d.chart, d.actor, d.seq, d.batch].join(' ').toLowerCase().includes(search),
  )
  const paused = clusters.filter((c) => c.paused)
  const target = clusters.length === 1 ? clusters[0].id : undefined
  const focus = clusters.find((c) => c.id === defaultId) ?? clusters[0]
  return (
    <>
      <PageTitle
        title="Push deliveries"
        text="Follow each Git event from the webhook to its destination controller."
      >
        {focus && <PushButton id={focus.id} />}
      </PageTitle>
      <div className="delivery-filters">
        <FilterField
          {...field}
          label="Filter deliveries by label"
          placeholder="Search deliveries or add a label filter…"
        />
        <select
          aria-label="Filter by delivery state"
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
        >
          <option value="">All states</option>
          <option>Queued</option>
          <option>Delivered</option>
        </select>
      </div>
      <section className="route-flow panel">
        <div>
          <Webhook />
          <span>
            <b>Git webhook</b>
            <small>Push triggers only</small>
          </span>
        </div>
        <ArrowRight />
        <button onClick={() => go('reliability')}>
          <RadioTower />
          <span>
            <b>Event bus</b>
            <small>{fleet.bus.down ? '2 of 3' : '3 of 3'} replicas ready</small>
          </span>
        </button>
        <ArrowRight />
        <button onClick={() => (target ? go('cluster', target) : go('clusters'))}>
          <Inbox />
          <span>
            <b>{target || 'Cluster controllers'}</b>
            <small>
              {fleet.deliveries.filter((d) => d.status === 'Queued' && ids.has(d.id)).length} waiting for
              delivery
            </small>
          </span>
        </button>
      </section>
      {paused.map((c) => (
        <Notice
          key={c.id}
          tone="warn"
          title={c.id + ' is paused'}
          icon={<Pause />}
          action={<ToggleDelivery c={c} />}
        >
          {can(fleet, 'pause', c)
            ? 'New pushes are retained and delivered in order when resumed.'
            : 'Your current team cannot resume this cluster.'}
        </Notice>
      ))}
      {target && !focus.paused && (
        <div className="actions">
          <ToggleDelivery c={focus} />
        </div>
      )}
      <section className="panel">
        <div className="block-title">
          <h2>Delivery history</h2>
          <small>{events.length} events</small>
        </div>
        {events.length ? (
          <DeliveryList events={events} />
        ) : (
          <Empty
            text="No deliveries match these filters."
            action={() => {
              reset()
              setFilter('')
            }}
          />
        )}
      </section>
    </>
  )
}

export function Audit() {
  const { fleet } = useDemo()
  const { clusters, field, search, reset } = useFleetFilters()
  const ids = new Set(clusters.map((c) => c.id))
  const entries = fleet.audit.filter(
    (row) =>
      ((!field.filters.length && !field.draft.includes('=')) || (row.id && ids.has(row.id))) &&
      [row.id, row.actor, row.action, row.detail]
        .join(' ')
        .toLowerCase()
        .includes(search.toLowerCase().trim()),
  )
  const download = () => {
    const url = URL.createObjectURL(
      new Blob([JSON.stringify(entries, null, 2)], { type: 'application/json' }),
    )
    const a = document.createElement('a')
    a.href = url
    a.download = 'gantry-demo-audit.json'
    a.click()
    setTimeout(() => URL.revokeObjectURL(url), 1000)
  }
  return (
    <>
      <PageTitle title="Audit log" text="Inspect changes made by people and controllers in this demo.">
        <button className="btn outline" onClick={download} disabled={!entries.length}>
          <Download /> Export JSON
        </button>
      </PageTitle>
      <section className="panel audit-panel">
        <div className="filters">
          <FilterField
            {...field}
            label="Filter audit log by label"
            placeholder="Search actors, actions or add a label filter…"
          />
        </div>
        {entries.length ? (
          <div className="audit-list">
            {entries.map((item, i) => (
              <article key={i}>
                <When at={item.at} />
                <div>
                  <strong>{item.action}</strong>
                  {item.id && <Pill>{item.id}</Pill>}
                  <p>{item.detail}</p>
                </div>
                <span>{item.actor}</span>
              </article>
            ))}
          </div>
        ) : (
          <Empty text="No audit entries match." action={reset} />
        )}
      </section>
    </>
  )
}
