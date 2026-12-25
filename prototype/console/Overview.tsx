import { useId, useState } from 'react'
import {
  Activity,
  ArrowRight,
  ArrowUpRight,
  Box,
  Boxes,
  CheckCircle2,
  LayoutList,
  MapPin,
  RadioTower,
  Ship,
  TriangleAlert,
} from 'lucide-react'
import {
  chartsFor,
  findCluster,
  groups,
  preview,
  status,
  type Cluster,
  type ClusterID,
  type Group,
} from '../model.ts'
import { Pill, useDemo } from '../ui.tsx'
import { Harbor } from '../art/Harbor.tsx'
import { Parcel } from '../art/Conveyor.tsx'
import { DeliveryList, PushButton } from './Events.tsx'
import { BlockTitle, ClusterBadge, Empty, More, PageTitle, UpgradeLink } from './common.tsx'

import { formatLabel, targetFilters, valueFor, type Label } from '../labels.ts'
import { DeployButton } from './Deploy.tsx'
import { ClusterLabels } from './ClusterLabels.tsx'
import { SelectorLink } from './Targets.tsx'
import { FilterField, GroupBy, GroupedRows, useFleetFilters, ViewSwitch } from './FleetFilters.tsx'

function Recent({ clusters }: { clusters?: Cluster[] }) {
  const { fleet } = useDemo()
  return (
    <section className="panel">
      <BlockTitle title="Recent deliveries">
        <More label="All deliveries" to="deliveries" />
      </BlockTitle>
      <DeliveryList
        events={fleet.deliveries.filter((d) => !clusters || clusters.some((c) => c.id === d.id)).slice(0, 3)}
        compact
      />
    </section>
  )
}

function AppRevisions({ clusters, filters }: { clusters: Cluster[]; filters: Label[] }) {
  const { go, route, fleet } = useDemo()
  const charts = [...new Set(clusters.flatMap(chartsFor))]
  const rows = charts.map((chart) => ({
    chart,
    aligned: new Set(clusters.map((c) => c.revisions[chart])).size === 1,
  }))
  return (
    <section className="panel revisions">
      <BlockTitle title="Application revisions">
        {clusters.length > 1 && (
          <small>
            {rows.filter((r) => r.aligned).length} of {rows.length} match across clusters
          </small>
        )}
      </BlockTitle>
      <div className="revision-scroll" tabIndex={0} role="region" aria-label="Compare application revisions">
        <table className="revision-table">
          <thead>
            <tr>
              <th scope="col">Application</th>
              {clusters.map((c) => (
                <th scope="col" key={c.id}>
                  {c.id}
                </th>
              ))}
              <th scope="col">Action</th>
            </tr>
          </thead>
          <tbody>
            {rows.map(({ chart, aligned }) => (
              <tr key={chart} className={aligned && clusters.length > 1 ? 'same-revision' : ''}>
                <th scope="row">
                  <button onClick={() => go('apps', chart, undefined, undefined, { ...route.view, filters })}>
                    {aligned && clusters.length > 1 ? (
                      <CheckCircle2 size={15} aria-label="Revisions match" />
                    ) : (
                      <Box size={15} />
                    )}
                    {chart}
                  </button>
                </th>
                {clusters.map((c) => {
                  const pending = fleet.deliveries.find(
                    (d) => d.id === c.id && d.chart === chart && d.status === 'Queued',
                  )
                  if (!c.revisions[chart])
                    return (
                      <td key={c.id} className="commit-cell">
                        <small>{c.id}</small>
                        <span title="No deployment">—</span>
                      </td>
                    )
                  return (
                    <td key={c.id} className="commit-cell">
                      <button
                        aria-label={chart + ' on ' + c.id + ' at ' + c.revisions[chart]}
                        onClick={() => go('app', c.id, chart)}
                      >
                        <small>{c.id}</small>
                        <code>{c.revisions[chart]}</code>
                        {pending && (
                          <span className="pending-commit" title={'Queued ' + pending.sha}>
                            Queued
                          </span>
                        )}
                      </button>
                    </td>
                  )
                })}
                <td>
                  <DeployButton filters={filters} compact chart={chart} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </section>
  )
}

function InventoryTable({ overview = false }: { overview?: boolean }) {
  const { fleet, go, route } = useDemo()
  const { clusters, search, field, reset, effective } = useFleetFilters()
  const [health, setHealth] = useState('')
  const results = clusters.filter(
    (c) =>
      (!health || health === status(c)) &&
      [c.id, c.region, c.provider, c.version, c.group, ...Object.values(c.labels)]
        .join(' ')
        .toLowerCase()
        .includes(search),
  )
  const filters = targetFilters(fleet.clusters, effective, results)
  return (
    <>
      {!overview && (
        <PageTitle
          title="Clusters"
          text={
            <span className="view-summary" aria-live="polite">
              {results.length} of {fleet.clusters.length} clusters <i>·</i>{' '}
              <ViewSwitch page="apps" filters={filters} disabled={!results.length}>
                {results.flatMap(chartsFor).length} applications
              </ViewSwitch>
            </span>
          }
        >
          <SelectorLink filters={filters} disabled={!results.length} />
          <DeployButton filters={filters} disabled={!results.length} />
        </PageTitle>
      )}
      <section className="panel inventory">
        <div className="fleet-toolbar">
          {overview && <h2>Clusters</h2>}
          <FilterField
            {...field}
            placeholder="Search clusters or add a label filter…"
            label="Filter clusters by label"
          />
          <div className="filter-controls">
            <GroupBy />
            {!overview && (
              <select value={health} onChange={(e) => setHealth(e.target.value)} aria-label="Cluster status">
                <option value="">All statuses</option>
                {['Healthy', 'Drift', 'Paused', 'Reduced HA'].map((s) => (
                  <option key={s}>{s}</option>
                ))}
              </select>
            )}
          </div>
        </div>
        {results.length ? (
          <div className="cluster-grid">
            <div className="table-labels" aria-hidden="true">
              <span>Cluster</span>
              <span>Labels</span>
              <span>Status</span>
              <span>Controller</span>
              <span>Apps</span>
              <span>Upgrade</span>
            </div>
            <GroupedRows
              items={results}
              cluster={(c) => c}
              noun="cluster"
              action={(selected, rows) => (
                <DeployButton
                  filters={targetFilters(fleet.clusters, selected, rows)}
                  group={formatLabel(selected.at(-1)!)}
                />
              )}
              render={(rows) =>
                rows.map((c) => (
                  <div className="cluster-item" key={c.id}>
                    <button
                      className="cluster-main"
                      onClick={() => go('cluster', c.id)}
                      title={'Inspect ' + c.id}
                    >
                      {route.brand === 'yard' ? (
                        <span className={'cluster-badge ' + c.group.toLowerCase()}>
                          <Ship size={18} />
                        </span>
                      ) : (
                        <ClusterBadge c={c} />
                      )}
                      <span>
                        <strong>{c.id}</strong>
                        <small>
                          {c.provider} / {c.region}
                        </small>
                      </span>
                    </button>
                    <ClusterLabels c={c} compact />
                    <span className="cluster-state">
                      <Pill>{status(c)}</Pill>
                    </span>
                    <button
                      className="version-link"
                      onClick={() => go('upgrade', c.id)}
                      aria-label={`Compare controller v${c.version} on ${c.id}`}
                    >
                      v{c.version}
                    </button>
                    <button
                      className="app-count"
                      aria-label={chartsFor(c).length + ' applications on ' + c.id}
                      onClick={() => go('apps', c.id)}
                    >
                      {chartsFor(c).length}
                    </button>
                    <UpgradeLink compact target={c.id} />
                  </div>
                ))
              }
            />
          </div>
        ) : (
          <Empty
            text="No clusters match this selection."
            action={() => {
              reset()
              setHealth('')
            }}
          />
        )}
      </section>
      {!!filters.length && !!results.length && <AppRevisions clusters={results} filters={filters} />}
    </>
  )
}

export function Inventory() {
  return <InventoryTable />
}

export function FleetOverview() {
  const { fleet, go } = useDemo()
  const [ships, setShips] = useState(false)
  const staging = findCluster(fleet)
  const next = preview(staging, { version: '4.0.0', pinned: staging.pinned })
  const n = fleet.clusters.length
  const appCount = fleet.clusters.flatMap(chartsFor).length
  const synced = appCount - fleet.clusters.filter((x) => x.drift).length
  const live = fleet.clusters.filter((x) => !x.paused).length
  return (
    <>
      <PageTitle title="Fleet overview" text="Northwind’s Kubernetes clusters and independent controllers.">
        <div className="segmented fleet-style">
          <button aria-pressed={!ships} onClick={() => setShips(false)}>
            <LayoutList size={16} />
            List
          </button>
          <button aria-pressed={ships} onClick={() => setShips(true)}>
            <Ship size={16} />
            Shipyard
          </button>
        </div>
        <PushButton />
      </PageTitle>
      {ships ? (
        <section className="panel shipyard">
          <Harbor consoleView />
        </section>
      ) : (
        <>
          <div className="overview-strip panel">
            <button onClick={() => go('clusters')}>
              <Boxes />
              <span>
                <small>Clusters</small>
                <strong>{n}</strong>
              </span>
            </button>
            <button onClick={() => go('apps')}>
              <Box />
              <span>
                <small>Apps in sync</small>
                <strong>
                  {synced}
                  <i> / {appCount}</i>
                </strong>
              </span>
            </button>
            <button onClick={() => go('deliveries')}>
              <RadioTower />
              <span>
                <small>Receiving pushes</small>
                <strong>
                  {live}
                  <i> / {n}</i>
                </strong>
              </span>
            </button>
            <button onClick={() => go('reliability')}>
              <Activity />
              <span>
                <small>Event bus replicas</small>
                <strong>
                  {fleet.bus.down ? 2 : 3}
                  <i> / 3</i>
                </strong>
              </span>
            </button>
          </div>
          <section className={`upgrade-alert ${next.blocked ? '' : 'safe'}`}>
            {next.blocked ? <TriangleAlert /> : <CheckCircle2 />}
            <div>
              <h2>
                {next.blocked
                  ? 'Controller 4.0.0 would remove 2 variables'
                  : 'Required variables retained on staging-us'}
              </h2>
              <p>
                {next.blocked
                  ? 'The checkout-api preview caught a breaking change on staging-us.'
                  : 'Review the active controller and compare the rest of the fleet.'}
              </p>
            </div>
            <button
              className="btn outline small"
              onClick={() => go(next.blocked ? 'upgrade' : 'cluster', staging.id)}
            >
              {next.blocked ? 'Review preview' : 'View staging-us'} <ArrowRight />
            </button>
          </section>
          <InventoryTable overview />
        </>
      )}
      <Recent />
    </>
  )
}

// Land and pin coordinates use the same equirectangular projection.
function RegionalMap({
  clusters,
  selected,
  choose,
}: {
  clusters: Cluster[]
  selected: Cluster
  choose: (c: Cluster) => void
}) {
  const id = useId()
  const x = (c: Cluster) => (180 + c.lon) * 3
  const y = (c: Cluster) => (84 - c.lat) * 3
  return (
    <div className="region-map" role="group" aria-label="Cluster locations">
      <svg viewBox="0 0 1080 453" aria-hidden="true">
        <defs>
          <pattern id={id} width="7" height="7" patternUnits="userSpaceOnUse">
            <circle cx="3.5" cy="3.5" r="2" fill="#47727f" />
          </pattern>
        </defs>
        <path d={__LAND__} fill={`url(#${id})`} fillRule="evenodd" />
        {clusters.map((c) => {
          const midX = (x(c) + x(selected)) / 2
          const height = Math.max(6, Math.min(y(c), y(selected)) - Math.abs(x(c) - x(selected)) * 0.22)
          return (
            <path
              key={c.id}
              d={`M${x(selected)} ${y(selected)} Q${midX} ${height} ${x(c)} ${y(c)}`}
              stroke="#81e4cd"
              strokeWidth="1.45"
              strokeDasharray="5,5"
              opacity=".5"
              fill="none"
            />
          )
        })}
      </svg>
      {clusters.map((c) => (
        <button
          key={c.id}
          className={`map-node ${c.id} ${status(c) === 'Healthy' ? '' : 'attention'}`}
          aria-pressed={c.id === selected.id}
          aria-label={`Select ${c.id}`}
          title={c.id + ' / ' + c.region}
          onClick={() => choose(c)}
          style={{ left: `${x(c) / 10.8}%`, top: `${y(c) / 4.53}%` }}
        >
          <i />
          <span>{c.id}</span>
        </button>
      ))}
    </div>
  )
}

export function MapView() {
  const { fleet, go, route } = useDemo()
  const [id, setId] = useState<ClusterID>(findCluster(fleet, route.id).id)
  const scope = useFleetFilters()
  const clusters = scope.clusters.filter((c) =>
    [c.id, c.region, c.provider, ...Object.values(c.labels)].join(' ').toLowerCase().includes(scope.search),
  )
  const c = clusters.find((x) => x.id === id) ?? clusters[0]
  const ready = clusters.filter((x) => status(x) === 'Healthy').length
  const filters = targetFilters(fleet.clusters, scope.effective, clusters)
  return (
    <>
      <PageTitle
        title="Fleet map"
        text={
          <span className="view-summary" aria-live="polite">
            {ready} healthy <i>·</i> {clusters.length - ready} need attention <i>·</i>{' '}
            <ViewSwitch page="clusters" filters={filters} disabled={!clusters.length}>
              {clusters.length} {clusters.length === 1 ? 'cluster' : 'clusters'}
            </ViewSwitch>
          </span>
        }
      >
        <DeployButton filters={filters} disabled={!clusters.length} />
      </PageTitle>
      <FilterField
        {...scope.field}
        label="Filter map by label"
        placeholder="Search locations or add a label filter…"
      />
      {c ? (
        <>
          <section className="map-panel panel">
            <div className="map-body">
              <RegionalMap clusters={clusters} selected={c} choose={(c) => setId(c.id)} />
              <div className="map-caption">
                <span>
                  <i /> Healthy
                </span>
                <span>
                  <i /> Attention
                </span>
                <small>Choose a location to inspect</small>
              </div>
            </div>
            <div className="map-detail">
              <div>
                <MapPin size={16} /> {c.region} / {c.provider}
              </div>
              <h2>{c.id}</h2>
              <Pill>{status(c)}</Pill>
              <dl>
                <div>
                  <dt>Environment</dt>
                  <dd>{valueFor(c, 'environment') ?? 'Unlabeled'}</dd>
                </div>
                <div>
                  <dt>Controller</dt>
                  <dd>{c.version}</dd>
                </div>
                <div>
                  <dt>Apps in sync</dt>
                  <dd>
                    {chartsFor(c).length - Number(c.drift)} of {chartsFor(c).length}
                  </dd>
                </div>
              </dl>
              <UpgradeLink target={c.id} />
              <button className="text-link" onClick={() => go('cluster', c.id)}>
                Cluster details <ArrowUpRight />
              </button>
            </div>
          </section>
          <Recent clusters={clusters} />
        </>
      ) : (
        <Empty text="No clusters match this selection." action={scope.reset} />
      )}
    </>
  )
}

function Lane({ group, i }: { group: Group; i: number }) {
  const { fleet, go } = useDemo()
  const clusters = fleet.clusters.filter((c) => c.group === group)
  return (
    <section className="lane">
      <div className="lane-heading">
        <svg viewBox="-3 -4 130 103" aria-hidden="true">
          <Parcel color={['#ffbf44', '#a18bff', '#9be7c9'][i]} mood={i === 1 ? 'wink' : 'smile'} />
        </svg>
        <h2>{group}</h2>
        <span>{clusters.length}</span>
      </div>
      {clusters.map((c) => (
        <article className="lane-card" key={c.id}>
          <button onClick={() => go('cluster', c.id)} className="lane-name">
            <strong>{c.id}</strong>
            <ArrowUpRight size={18} />
          </button>
          <p>
            {c.provider} / {c.region}
          </p>
          <div className="lane-status">
            <Pill>{status(c)}</Pill>
            <span>
              <Box size={14} />
              {chartsFor(c).length} apps
            </span>
          </div>
          <div className="lane-footer">
            <span>v{c.version}</span>
            <UpgradeLink compact target={c.id} />
          </div>
        </article>
      ))}
    </section>
  )
}

export function Board() {
  return (
    <>
      <PageTitle title="Environments" text="Follow your services from development to production.">
        <UpgradeLink target="staging-us" />
        <PushButton primary={false} />
      </PageTitle>
      <div className="board">
        {groups.map((g, i) => (
          <Lane group={g} i={i} key={g} />
        ))}
      </div>
      <Recent />
    </>
  )
}
