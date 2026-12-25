import { useState } from 'react'
import {
  ArrowLeft,
  Box,
  Check,
  ChevronRight,
  GitBranch,
  GitCommitHorizontal,
  GitCompareArrows,
  Pause,
  RefreshCw,
  TriangleAlert,
} from 'lucide-react'
import {
  branch,
  can,
  chartsFor,
  availableCharts,
  chartVersions,
  compare,
  findCluster,
  primaryApp,
  status,
  type Chart,
  type Cluster,
} from '../model.ts'
import { useDemo, Pill } from '../ui.tsx'
import { BlockTitle, Empty, More, NoAccess, Notice, PageTitle, UpgradeLink } from './common.tsx'
import { DeliveryList, PushButton, ToggleDelivery } from './Events.tsx'
import { Manifest } from './Upgrade.tsx'

import { formatLabel, matching, targetFilters } from '../labels.ts'
import { ClusterLabels } from './ClusterLabels.tsx'
import { DeployButton } from './Deploy.tsx'
import { SelectorLink } from './Targets.tsx'
import { FilterField, GroupBy, GroupedRows, useFleetFilters, ViewSwitch } from './FleetFilters.tsx'

function Drift({ c }: { c: Cluster }) {
  const { act, fleet } = useDemo()
  return (
    <Notice
      tone="danger"
      icon={<TriangleAlert />}
      title="storefront has drifted"
      action={
        <button
          className="btn outline"
          disabled={!can(fleet, 'sync', c)}
          onClick={() => act({ kind: 'sync', id: c.id })}
        >
          <RefreshCw /> Reconcile drift
        </button>
      }
    >
      Git specifies 3 replicas. The cluster has 2.{' '}
      {can(fleet, 'sync', c)
        ? 'Restore the missing replica to match the desired state.'
        : 'Your team can only inspect this change.'}
    </Notice>
  )
}

function AppRows({
  items,
  showCluster,
}: {
  items: Array<{ c: Cluster; chart: Chart }>
  showCluster: boolean
}) {
  const { go } = useDemo()
  return (
    <div className={`app-rows ${showCluster ? 'all-apps' : ''}`}>
      {items.map(({ c, chart }) => (
        <button key={c.id + chart} onClick={() => go('app', c.id, chart)}>
          <span className="app-title">
            <Box size={17} />
            {chart}
          </span>
          {showCluster && <span className="app-target">{c.id}</span>}
          <span className="app-version">Chart {chartVersions[chart]}</span>
          <code>{c.revisions[chart]}</code>
          <Pill>{chart === 'storefront' && c.drift ? 'Drift' : 'Synced'}</Pill>
          <ChevronRight size={16} />
        </button>
      ))}
    </div>
  )
}

export function ClusterDetail() {
  const { route, go, fleet } = useDemo()
  const c = findCluster(fleet, route.id)
  const charts = chartsFor(c)
  const recent = fleet.deliveries.filter((d) => d.id === c.id)
  const pending = recent.filter((d) => d.status === 'Queued').length
  const healthy = c.controller.down ? '2/3 replicas' : '3/3 replicas'
  return (
    <>
      <div className="trail">
        <button className="text-link" onClick={() => go('clusters')}>
          <ArrowLeft /> Clusters
        </button>
      </div>
      <PageTitle title={c.id} text={`${c.group} / ${c.provider} / ${c.region}`}>
        <PushButton id={c.id} primary={false} />
        <UpgradeLink target={c.id} />
      </PageTitle>
      {c.drift && <Drift c={c} />}
      {c.paused && (
        <Notice
          tone="warn"
          icon={<Pause />}
          title={`Delivery paused · ${pending} queued`}
          action={<ToggleDelivery c={c} />}
        >
          The controller keeps managing current workloads. New revisions wait for delivery.
        </Notice>
      )}
      {!can(fleet, 'pause', c) && <NoAccess c={c} action="pause" />}
      <section className="panel cluster-facts">
        <div>
          <small>Cluster health</small>
          <Pill>{status(c)}</Pill>
        </div>
        <div>
          <small>Controller</small>
          <strong>v{c.version}</strong>
          {c.previous && (
            <button className="text-link" onClick={() => go('upgrade', c.id, c.previous?.version)}>
              Compare {c.previous.version}
            </button>
          )}
        </div>
        <button onClick={() => go('reliability', c.id)}>
          <small>
            High availability <ChevronRight size={13} />
          </small>
          <strong>{healthy}</strong>
        </button>
        <div>
          <small>Event subscription</small>
          {c.paused ? <Pill>Paused</Pill> : <ToggleDelivery c={c} />}
        </div>
      </section>
      <ClusterLabels c={c} />
      <section className="panel">
        <BlockTitle title="Managed applications">
          <Pill>{charts.length} Helm charts</Pill>
        </BlockTitle>
        <AppRows items={charts.map((chart) => ({ c, chart }))} showCluster={false} />
      </section>
      <section className="panel">
        <BlockTitle title="Recent deliveries">
          <More to="deliveries" label="All deliveries" id={c.id} />
        </BlockTitle>
        <DeliveryList events={recent.slice(0, 4)} />
      </section>
      <More to="audit" id={c.id} label="Cluster audit log" />
    </>
  )
}

export function Applications() {
  const { fleet, route } = useDemo()
  const charts = availableCharts(fleet)
  const { clusters, search, field, reset, effective } = useFleetFilters(
    charts.includes(route.id as Chart) ? route.id! : '',
  )
  const [drift, setDrift] = useState(false)
  const items = clusters
    .flatMap((c) => chartsFor(c).map((chart) => ({ c, chart })))
    .filter(
      ({ c, chart }) =>
        (!drift || (c.drift && chart === 'storefront')) &&
        (chart + ' ' + c.id + ' ' + c.revisions[chart]).toLowerCase().includes(search),
    )
  const visible = [...new Set(items.map((i) => i.c))]
  const filters = targetFilters(fleet.clusters, effective, visible)
  return (
    <>
      <PageTitle
        title="Applications"
        text={
          <span className="view-summary" aria-live="polite">
            {items.length} of {fleet.clusters.flatMap(chartsFor).length} deployments <i>·</i>{' '}
            <ViewSwitch page="clusters" filters={filters} disabled={!visible.length}>
              {visible.length} {visible.length === 1 ? 'cluster' : 'clusters'}
            </ViewSwitch>
          </span>
        }
      >
        <SelectorLink filters={filters} chart={items[0]?.chart} disabled={!items.length} />
        <DeployButton filters={filters} chart={items[0]?.chart} disabled={!items.length} />
      </PageTitle>
      <section className="panel">
        <div className="fleet-toolbar">
          <FilterField
            {...field}
            label="Filter applications by label"
            placeholder="Search apps, commits or add a label filter…"
          />
          <div className="filter-controls">
            <GroupBy />
            <button className="choice" aria-pressed={drift} onClick={() => setDrift(!drift)}>
              {drift && <Check size={14} />} Drift only
            </button>
          </div>
        </div>
        {items.length ? (
          <GroupedRows
            items={items}
            noun="app"
            cluster={(item) => item.c}
            action={(selected, rows) => (
              <DeployButton
                filters={targetFilters(fleet.clusters, selected, [...new Set(rows.map((i) => i.c))])}
                chart={rows[0].chart}
                group={formatLabel(selected.at(-1)!)}
              />
            )}
            render={(rows) => <AppRows items={rows} showCluster />}
          />
        ) : (
          <Empty
            text="No workloads match these filters."
            action={() => {
              reset()
              setDrift(false)
            }}
          />
        )}
      </section>
    </>
  )
}

export function ApplicationDetail() {
  const { fleet, route, go } = useDemo()
  const c = findCluster(fleet, route.id)
  const charts = chartsFor(c)
  const chart = charts.find((name) => name === route.item) ?? primaryApp
  const drift = chart === 'storefront' && c.drift
  const lines = compare(c, chart, c).lines
  const filters =
    route.view.filters.length && matching([c], route.view.filters).length
      ? route.view.filters
      : [{ key: 'cluster', value: c.id }]
  return (
    <>
      <button className="text-link" onClick={() => go('cluster', c.id)}>
        <ArrowLeft /> {c.id}
      </button>
      <PageTitle title={chart} text={`Helm ${chartVersions[chart]} / ${c.id} / controller ${c.version}`}>
        <SelectorLink chart={chart} filters={filters} />
        <button className="btn outline" onClick={() => go('upgrade', c.id, '~~' + chart)}>
          <GitCompareArrows /> Preview upgrade
        </button>
        <DeployButton chart={chart} filters={filters} />
      </PageTitle>
      {drift && <Drift c={c} />}
      <div className="panel source-strip">
        <span>
          <GitBranch size={16} />{' '}
          {chart === 'tracking'
            ? 'shipping / services / tracking / main'
            : 'northwind/' + chart + ' / ' + branch(c)}
        </span>
        <span>
          <GitCommitHorizontal size={17} />
          <code>{c.revisions[chart]}</code>
        </span>
        <Pill>{drift ? 'Drift' : 'Synced'}</Pill>
      </div>
      <section className="panel">
        <BlockTitle title="Desired manifest">
          <More to="deliveries" id={c.id} label="Cluster events" />
        </BlockTitle>
        <Manifest lines={lines} mode="Current" />
      </section>
    </>
  )
}
