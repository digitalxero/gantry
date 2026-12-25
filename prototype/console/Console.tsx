import { useEffect, useState } from 'react'
import {
  Activity,
  ArrowUpRight,
  Blocks,
  BookOpen,
  Boxes,
  ChevronDown,
  ChevronRight,
  CircleHelp,
  FileClock,
  GitCompareArrows,
  LayoutDashboard,
  Menu,
  RadioTower,
  RotateCcw,
  Search,
  ShieldCheck,
  Map,
  Columns3,
  Globe2,
  ScanSearch,
} from 'lucide-react'
import { people, places, availableCharts } from '../model.ts'
import { HomeButton, Mark, useDemo, Dialog, type Page } from '../ui.tsx'
import { SearchBox } from './common.tsx'
import { Inventory, FleetOverview, MapView, Board } from './Overview.tsx'
import { ClusterDetail, Applications, ApplicationDetail } from './Applications.tsx'
import { Upgrade } from './Upgrade.tsx'
import { Deliveries, Audit } from './Events.tsx'
import { Access, Reliability } from './Operations.tsx'
import { Deployments } from './Deploy.tsx'
import { Targets } from './Targets.tsx'

const sections = [
  { key: 'overview', icon: LayoutDashboard, name: 'Overview', short: 'Overview' },
  { key: 'clusters', icon: Boxes, name: 'Clusters', short: 'Clusters' },
  { key: 'apps', icon: Blocks, name: 'Applications', short: 'Apps' },
  { key: 'targets', icon: ScanSearch, name: 'Targets', short: 'Targets' },
  { key: 'upgrade', icon: GitCompareArrows, name: 'Upgrades', short: 'Upgrades' },
  { key: 'deliveries', icon: RadioTower, name: 'Deliveries', short: 'Delivery' },
  { key: 'access', icon: ShieldCheck, name: 'Access', short: 'Access' },
  { key: 'reliability', icon: Activity, name: 'Availability', short: 'HA' },
  { key: 'audit', icon: FileClock, name: 'Audit log', short: 'Audit' },
] as const

function CommandMenu({ close }: { close: () => void }) {
  const { go, fleet } = useDemo()
  const [needle, setNeedle] = useState('')
  const results = [
    ...sections.map((s) => ({ label: s.name, type: 'Page', action: () => go(s.key) })),
    ...places.map((c) => ({ label: c.id, type: c.region, action: () => go('cluster', c.id) })),
    ...availableCharts(fleet).map((chart) => ({
      label: chart,
      type: 'Application',
      action: () => go('apps', chart),
    })),
  ].filter((item) => (item.label + ' ' + item.type).toLowerCase().includes(needle.trim().toLowerCase()))
  useEffect(() => {
    document.querySelector<HTMLInputElement>('.command-menu input')?.focus()
  }, [])
  return (
    <Dialog title="Find in Gantry" className="command-menu" close={close}>
      <div
        onKeyDown={(e) => {
          if (e.key === 'Enter') results[0]?.action()
        }}
      >
        <SearchBox value={needle} placeholder="Find a page, cluster or app" onChange={setNeedle} />
      </div>
      <div className="results">
        {results.length ? (
          results.map((r) => (
            <button key={r.label} onClick={r.action}>
              {r.label}
              <small>{r.type}</small>
            </button>
          ))
        ) : (
          <p>No matches. Try a region or application name.</p>
        )}
      </div>
    </Dialog>
  )
}

function Navigation({ close }: { close: () => void }) {
  const { route, go, fleet } = useDemo()
  const active = route.page === 'cluster' ? 'clusters' : route.page === 'app' ? 'apps' : route.page
  const { brand } = route
  const queued = fleet.deliveries.filter((item) => item.status === 'Queued').length
  return (
    <nav aria-label="Console navigation" className="console-nav">
      {sections.map((s) => {
        if (brand === 'draft' && s.key === 'overview') return null
        const item =
          s.key !== 'overview'
            ? s
            : brand === 'beacon'
              ? { ...s, name: 'Fleet map', short: 'Map', icon: Map }
              : brand === 'relay'
                ? { ...s, name: 'Board', short: 'Board', icon: Columns3 }
                : s
        const isActive =
          item.key === active || (brand === 'draft' && active === 'overview' && item.key === 'upgrade')
        return (
          <button
            key={s.key}
            title={item.name}
            aria-current={isActive ? 'page' : undefined}
            onClick={() => {
              close()
              go(item.key)
            }}
          >
            <item.icon size={18} />
            <span className="full-name">{item.name}</span>
            <span className="short-name">{item.short}</span>
            {s.key === 'deliveries' && queued > 0 && <small>{queued}</small>}
          </button>
        )
      })}
    </nav>
  )
}

function ProfileButton() {
  const { open, fleet } = useDemo()
  const person = people[fleet.person]
  return (
    <button
      className="profile-button"
      title="Demo account"
      aria-description="Open demo account"
      onClick={() => open('profile')}
    >
      <span className="avatar">{person.initials}</span>
      <span>
        {person.name}
        <small>{person.team}</small>
      </span>
      <ChevronDown size={15} />
    </button>
  )
}

function Heading({ onMenu, onSearch }: { onMenu: () => void; onSearch: () => void }) {
  const { route, go, open } = useDemo()
  const isWide = route.brand === 'beacon' || route.brand === 'draft'
  const current =
    sections.find((s) => s.key === route.page)?.name ??
    (route.page === 'cluster' ? 'Clusters' : 'Applications')
  return (
    <header className="console-bar">
      <button className="icon-button mobile-menu" aria-label="Open console navigation" onClick={onMenu}>
        <Menu />
      </button>
      <div className={isWide ? 'bar-logo' : 'mobile-logo'}>
        <HomeButton />
      </div>
      {isWide ? (
        <Navigation close={() => {}} />
      ) : (
        <div className="workspace-name">
          <span>
            <Boxes size={16} /> Northwind
          </span>
          <ChevronRight size={13} />
          {current}
        </div>
      )}
      <div className="bar-tools">
        <button className="console-search" onClick={onSearch} aria-label="Search console">
          <Search size={17} />
          <span>Search</span>
          <kbd>/</kbd>
        </button>
        <button
          className="demo-badge"
          onClick={() => open('reset')}
          aria-label={route.view.sample === 'shipping' ? 'Reset Shipping demo fleet' : 'Reset demo fleet'}
          title="Reset demo fleet"
        >
          <RotateCcw size={13} /> {route.view.sample === 'shipping' ? 'Shipping demo' : 'Demo'}
        </button>
        <button className="icon-button console-help" aria-label="Open guide" onClick={() => go('guide')}>
          <CircleHelp size={18} />
        </button>
        <ProfileButton />
      </div>
    </header>
  )
}

function Aside() {
  const { route, go } = useDemo()
  return (
    <aside className="rail">
      {route.brand === 'relay' ? (
        <button aria-label="Gantry board" onClick={() => go('overview')}>
          <Mark brand="relay" />
        </button>
      ) : (
        <HomeButton />
      )}
      <Navigation close={() => {}} />
      <div className="rail-links">
        <button onClick={() => go('guide')} title="Demo guide">
          <BookOpen size={17} />
          <span>Demo guide</span>
        </button>
        <button onClick={() => go('home')} title="Website">
          <Globe2 size={17} />
          <span>Website</span>
          <ArrowUpRight size={15} />
        </button>
      </div>
    </aside>
  )
}

function Screen() {
  const {
    route: { page, brand },
  } = useDemo()
  if (page === 'overview') {
    const Overview = { yard: FleetOverview, beacon: MapView, relay: Board, draft: Upgrade }[brand]
    return <Overview />
  }
  const views = {
    clusters: Inventory,
    cluster: ClusterDetail,
    apps: Applications,
    targets: Targets,
    app: ApplicationDetail,
    upgrade: Upgrade,
    deliveries: Deliveries,
    access: Access,
    reliability: Reliability,
    audit: Audit,
  } satisfies Record<Exclude<Page, 'home' | 'guide' | 'overview'>, React.ComponentType>
  if (page === 'home' || page === 'guide') return null
  const View = views[page]
  return <View />
}

export function Console() {
  const { route, go } = useDemo()
  const rail = route.brand === 'yard' || route.brand === 'relay'
  const [panel, setPanel] = useState<'nav' | 'search' | null>(null)
  const close = () => setPanel(null)
  useEffect(() => {
    const key = (e: KeyboardEvent) => {
      if (
        document.querySelector('dialog[open]') ||
        (e.target instanceof HTMLElement && ['INPUT', 'SELECT', 'TEXTAREA'].includes(e.target.tagName))
      )
        return
      if (e.key === '/' || ((e.metaKey || e.ctrlKey) && e.key === 'k')) {
        e.preventDefault()
        setPanel('search')
      }
    }
    window.addEventListener('keydown', key)
    return () => window.removeEventListener('keydown', key)
  }, [])
  return (
    <div className={rail ? 'console-shell has-rail' : 'console-shell'}>
      {rail && <Aside />}
      <div className="main-column">
        <Heading onMenu={() => setPanel('nav')} onSearch={() => setPanel('search')} />
        <Deployments>
          <main className="workspace">
            <Screen />
          </main>
        </Deployments>
      </div>
      {panel === 'nav' && (
        <Dialog title="Console" className="mobile-nav" close={close}>
          <Navigation close={close} />
          <div className="actions">
            <button className="btn outline" onClick={() => go('guide')}>
              <BookOpen /> Guide
            </button>
            <button className="btn outline" onClick={() => go('home')}>
              <Globe2 /> Website
            </button>
          </div>
        </Dialog>
      )}
      {panel === 'search' && <CommandMenu close={close} />}
    </div>
  )
}
