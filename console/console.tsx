import { useCallback, useEffect, useRef, useState } from 'react'
import { createRoot } from 'react-dom/client'
import {
  Activity,
  ArrowUpRight,
  Boxes,
  ChevronDown,
  CircleDot,
  Container,
  FileClock,
  FileDiff,
  LogOut,
  Pencil,
  RefreshCw,
  Rocket,
  Server,
  ShieldCheck,
  X,
  type LucideIcon,
} from 'lucide-react'
import {
  ApiError,
  api,
  formatTime,
  group,
  matches,
  message,
  online,
  plural,
  rulesOf,
  short,
  type Chip,
  type Cluster,
  type Fleet,
  type Job,
} from './api'
import { DeliveryPanel, strategyName } from './delivery'
import { Brand, FilterBar, Login, Modal, YamlDialog } from './components'
import { Comparison, ControllerDialog, DeployDialog, LabelsDialog } from './dialogs'
import { candidateVersions, UpdateNotice, useUpdates, Management } from './updates'
import './console.css'

const pages: { name: string; icon: LucideIcon }[] = [
  { name: 'Clusters', icon: Boxes },
  { name: 'Applications', icon: Container },
  { name: 'Deliveries', icon: Activity },
  { name: 'Controllers', icon: Server },
  { name: 'Audit log', icon: FileClock },
  { name: 'Access', icon: ShieldCheck },
]
type Dialog =
  | { kind: 'yaml' }
  | { kind: 'deploy'; app?: string; filters: Chip[] }
  | { kind: 'controller' | 'labels'; id: string }
  | { kind: 'job'; job: Job }
function App() {
  const [fleet, setFleet] = useState<Fleet>()
  const [state, setState] = useState<'loading' | 'login' | 'ready'>('loading')
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [chips, change] = useState<Chip[]>([])
  const [groupBy, setGroup] = useState('environment')
  const [page, setPage] = useState('Clusters')
  const updates = useUpdates(state === 'ready')
  const [modal, show] = useState<Dialog>()
  const [refreshing, setRefreshing] = useState(false)
  const serial = useRef(0)
  const close = () => show(undefined)
  const clear = useCallback(() => {
    serial.current++
    setFleet(undefined)
    setState('login')
    show(undefined)
    change([])
    setNotice('')
    setError('')
    setPage('Clusters')
    setGroup('environment')
    setRefreshing(false)
  }, [])
  const refresh = useCallback(async () => {
    const n = ++serial.current
    setRefreshing(true)
    try {
      const f = await api<Fleet>('fleet')
      if (serial.current !== n) return
      setFleet(f)
      setError('')
      setState('ready')
    } catch (e) {
      if (serial.current !== n) return
      if (e instanceof ApiError && e.status === 401) {
        clear()
        return
      }
      setError(message(e))
    } finally {
      if (n === serial.current) setRefreshing(false)
    }
  }, [clear])
  useEffect(() => {
    void refresh()
  }, [refresh])
  const pending = fleet?.jobs.some((j) => !j.finished)
  useEffect(() => {
    if (state !== 'ready' || refreshing) return
    const timer = setInterval(
      () => {
        if (!document.hidden) void refresh()
      },
      pending ? 2000 : 15000,
    )
    const focus = () => void refresh()
    window.addEventListener('focus', focus)
    return () => {
      clearInterval(timer)
      window.removeEventListener('focus', focus)
    }
  }, [refresh, pending, state, refreshing])
  if (state === 'login') return <Login onSignIn={refresh} />
  if (!fleet)
    return (
      <main className="login">
        <section>
          <Brand />
          {error ? (
            <>
              <p className="problem" role="alert">
                {error}
              </p>
              <button onClick={() => void refresh()}>Retry</button>
            </>
          ) : (
            <p>Connecting to your fleet…</p>
          )}
        </section>
      </main>
    )
  const rules = rulesOf(chips)
  const clusters = fleet.clusters.filter((c) => matches(c, rules))
  const selected = new Set(clusters.map((c) => c.id))
  const groups = group(clusters, groupBy)
  const jobs = fleet.jobs.filter((j) => selected.has(j.cluster))
  const active = new Map<string, Job>()
  for (const job of jobs) {
    if (job.finished || job.kind !== 'deploy') continue
    const key = job.cluster + '/' + job.application
    if (!active.has(key) || job.status === 'running') active.set(key, job)
  }
  const events = fleet.audit.filter((e) => !e.cluster || selected.has(e.cluster))
  const canDeploy = clusters.some((c) => Object.values(c.applications).some((a) => a.includes('deploy')))
  const inDialog = modal && 'id' in modal ? fleet.clusters.find((c) => c.id === modal.id) : undefined
  const apps = Object.entries(fleet.applications)
  const deploy = (filters = chips, app?: string) => show({ kind: 'deploy', app, filters })
  function changed(text: string) {
    close()
    setNotice(text)
    void refresh()
  }
  function targetGroup(value: string, members: Cluster[]) {
    if (!value) return members.map((c) => ['cluster', c.id] as Chip)
    return [...chips.filter(([k]) => k !== groupBy), [groupBy, value] as Chip]
  }
  const signOut = async () => {
    try {
      await api('logout', {})
      clear()
    } catch (e) {
      setError(message(e))
    }
  }
  const seen = clusters.filter((c) => online(fleet, c)).length
  return (
    <div className="shell">
      <aside>
        <Brand />
        <nav aria-label="Fleet">
          {pages.map(({ name, icon: Icon }) => (
            <button
              key={name}
              aria-current={page === name ? 'page' : undefined}
              onClick={() => setPage(name)}
            >
              <Icon />
              {name}
              {name === 'Deliveries' && pending && <CircleDot className="dot" />}
            </button>
          ))}
        </nav>
        <div className="user">
          <div>
            <strong>{fleet.user.actor.replace(/^user:/, '')}</strong>
            <small>{fleet.user.teams?.join(', ') || 'Direct grants'}</small>
          </div>
          <button className="icon" aria-label="Sign out" title="Sign out" onClick={() => void signOut()}>
            <LogOut />
          </button>
        </div>
      </aside>
      <main>
        <header>
          <div>
            <div className="kicker">Gantry / Fleet</div>
            <h1>{page}</h1>
          </div>
          <div className="row">
            <button
              className="icon"
              aria-label="Refresh fleet"
              title="Refresh fleet"
              onClick={() => void refresh()}
              disabled={refreshing}
            >
              <RefreshCw className={refreshing ? 'spin' : ''} />
            </button>
            {canDeploy && (
              <button className="primary" onClick={() => deploy()}>
                <Rocket />
                Deploy app
              </button>
            )}
          </div>
        </header>
        {error && (
          <div className="problem" role="alert">
            {error} · Fleet data may be stale.
          </div>
        )}
        {notice && (
          <div className="note line" role="status">
            <span>{notice}</span>
            <button className="icon" aria-label="Dismiss" onClick={() => setNotice('')}>
              <X />
            </button>
          </div>
        )}
        {page === 'Controllers' ? (
          <Management updates={updates} />
        ) : (
          <UpdateNotice
            updates={updates}
            count={clusters.filter((c) => candidateVersions(c).length > 0).length}
            open={() => setPage('Controllers')}
          />
        )}
        <FilterBar
          clusters={fleet.clusters}
          chips={chips}
          change={change}
          groupBy={groupBy}
          onGroup={setGroup}
          showGroup={page === 'Clusters' || page === 'Applications'}
          openYAML={() => show({ kind: 'yaml' })}
        />
        <div className="summary">
          <span>
            <strong>{clusters.length}</strong> of {plural(fleet.clusters.length, 'cluster')}
          </span>
          <span>
            <span className="light" /> {seen} connected
          </span>
          <span>{plural(jobs.filter((j) => j.status === 'running').length, 'running job')}</span>
          <time>Updated {formatTime(fleet.time)}</time>
        </div>
        {!clusters.length ? (
          <Empty title="No matching clusters">
            <button onClick={() => change([])}>Clear filters</button>
          </Empty>
        ) : (
          <>
            {(page === 'Clusters' || page === 'Applications') &&
              groups.map(([v, members]) => {
                const filters = targetGroup(v, members)
                const groupApps = apps.filter(([name, a]) =>
                  members.some((c) => c.applications[name] && (matches(c, a.selector) || c.installed[name])),
                )
                return (
                  <section key={v} className="panel">
                    <div className="panel-head">
                      <h2>
                        <button
                          className="heading"
                          onClick={() => change(filters)}
                          title="Filter to this group"
                        >
                          <span>{groupBy}</span> {v ? '= ' + v : '· unassigned'}
                        </button>
                      </h2>
                      <span className="counter">{members.length}</span>
                      {members.some((c) =>
                        Object.values(c.applications).some((p) => p.includes('deploy')),
                      ) && (
                        <button
                          className="small"
                          onClick={() => deploy(filters)}
                          aria-label={'Deploy to ' + (v || 'unassigned')}
                        >
                          <Rocket />
                          Deploy
                        </button>
                      )}
                    </div>
                    {page === 'Clusters' ? (
                      members.map((c) => (
                        <article className="cluster" key={c.id}>
                          <div>
                            <button className="link" onClick={() => change([['cluster', c.id]])}>
                              {c.id}
                              <ArrowUpRight />
                            </button>
                            <small>
                              {c.group}
                              {c.production ? ' · Production' : ''}
                            </small>
                          </div>
                          <div className="tags">
                            {Object.entries(c.labels)
                              .filter(([k]) => k !== groupBy && k !== 'cluster')
                              .map(([key, val]) => (
                                <button
                                  className="tag"
                                  key={key}
                                  onClick={() => change([...chips.filter(([k]) => k !== key), [key, val]])}
                                >
                                  {key}={val}
                                </button>
                              ))}
                          </div>
                          <div>
                            <Status ok={online(fleet, c)} />
                            <small>{c.version || 'Awaiting controller'}</small>
                          </div>
                          <div className="count">
                            <strong>{Object.keys(c.installed).length}</strong>
                            <small>Installed</small>
                          </div>
                          <div className="row">
                            {c.actions.includes('labels') && (
                              <button
                                aria-label={'Edit labels for ' + c.id}
                                className="icon"
                                title="Edit labels"
                                onClick={() => show({ kind: 'labels', id: c.id })}
                              >
                                <Pencil />
                              </button>
                            )}
                            {c.actions.some((a) => a === 'preview' || a === 'upgrade' || a === 'enroll') && (
                              <button
                                className="icon"
                                title="Controller"
                                aria-label={'Controller for ' + c.id}
                                onClick={() => show({ kind: 'controller', id: c.id })}
                              >
                                <FileDiff />
                              </button>
                            )}
                          </div>
                        </article>
                      ))
                    ) : groupApps.length ? (
                      groupApps.map(([name, a]) => (
                        <article className="app-record" key={name}>
                          <div>
                            <strong>{name}</strong>
                            <small>
                              {a.repository} · {a.ref.replace('refs/heads/', '')}
                            </small>
                            <small>
                              {a.push ? 'Push enabled' : 'Reviewed deployments'}
                              {a.strategy && ' · ' + strategyName(a.strategy)}
                            </small>
                          </div>
                          <div>
                            {members
                              .filter(
                                (c) => c.applications[name] && (matches(c, a.selector) || c.installed[name]),
                              )
                              .map((c) => (
                                <div className="line" key={c.id}>
                                  <span>{c.id}</span>
                                  <AppRevision
                                    cluster={c}
                                    name={name}
                                    job={active.get(c.id + '/' + name)}
                                    open={(job) => show({ kind: 'job', job })}
                                  />
                                </div>
                              ))}
                          </div>
                          {members.some((c) => c.applications[name]?.includes('deploy')) && (
                            <button className="small" onClick={() => deploy(filters, name)}>
                              Deploy {name}
                            </button>
                          )}
                        </article>
                      ))
                    ) : (
                      <p className="empty">No eligible applications in this group.</p>
                    )}
                  </section>
                )
              })}
            {page === 'Controllers' && (
              <section className="panel">
                {clusters.map((c) => (
                  <article className="controller" key={c.id}>
                    <div>
                      <strong>{c.id}</strong>
                      <small>{c.production ? 'Production' : c.group}</small>
                    </div>
                    <div>
                      <Status ok={online(fleet, c)} />
                      <small>{formatTime(c.seenAt)}</small>
                    </div>
                    <div>
                      <code>{c.version || '—'}</code>
                      {candidateVersions(c).length > 0 && (
                        <small className="good">→ {candidateVersions(c)[0]} available</small>
                      )}
                      <small>{plural(Object.keys(c.installed).length, 'managed app')}</small>
                    </div>
                    {c.actions.some((a) => a === 'preview' || a === 'upgrade' || a === 'enroll') && (
                      <button className="small" onClick={() => show({ kind: 'controller', id: c.id })}>
                        <FileDiff />
                        Manage {c.id}
                      </button>
                    )}
                  </article>
                ))}
              </section>
            )}
            {page === 'Deliveries' &&
              (jobs.length ? (
                <DeliveryList jobs={jobs} open={(job) => show({ kind: 'job', job })} />
              ) : (
                <Empty title="No deliveries yet">
                  A reviewed release or an approved push will appear here.
                </Empty>
              ))}
            {page === 'Audit log' &&
              (events.length ? (
                <section className="panel">
                  {events.map((e, i) => (
                    <details key={e.created + '-' + e.cluster + i} className="event">
                      <summary>
                        <strong>{e.action}</strong>
                        <span>{e.cluster || 'Management'}</span>
                        <code>{e.actor}</code>
                        <small>{formatTime(e.created)}</small>
                      </summary>
                      <p>
                        {e.application} {e.release && ' · ' + e.release}
                      </p>
                      <pre>{JSON.stringify(e.details, null, 2)}</pre>
                    </details>
                  ))}
                </section>
              ) : (
                <Empty title="No audit entries yet" />
              ))}
            {page === 'Access' && (
              <section className="panel">
                <div className="panel-head">
                  <h2>Effective access</h2>
                  <code>{fleet.user.actor}</code>
                </div>
                {clusters.map((c) => (
                  <article className="access" key={c.id}>
                    <div>
                      <strong>{c.id}</strong>
                      <small>{c.group}</small>
                    </div>
                    <div className="tags">
                      {['view', ...c.actions].map((a) => (
                        <span className="badge" key={a}>
                          {a}
                        </span>
                      ))}
                    </div>
                    <div>
                      {Object.entries(c.applications).map(([name, actions]) => (
                        <small key={name}>
                          {name} · {actions.join(', ')}
                        </small>
                      ))}
                    </div>
                  </article>
                ))}
              </section>
            )}
          </>
        )}
      </main>
      {modal?.kind === 'yaml' && (
        <YamlDialog
          chips={chips}
          close={close}
          apply={(values) => {
            change(values)
            close()
          }}
        />
      )}
      {modal?.kind === 'deploy' && (
        <DeployDialog
          fleet={fleet}
          close={close}
          changed={changed}
          initial={modal.app}
          filters={modal.filters}
        />
      )}
      {modal?.kind === 'labels' && inDialog && (
        <LabelsDialog cluster={inDialog} close={close} changed={changed} />
      )}
      {modal?.kind === 'controller' && inDialog && (
        <ControllerDialog
          fleet={fleet}
          close={close}
          changed={changed}
          refresh={refresh}
          cluster={inDialog}
        />
      )}
      {modal?.kind === 'job' && (
        <JobDetail
          job={
            fleet.jobs.find((j) => j.cluster === modal.job.cluster && j.seq === modal.job.seq) ?? modal.job
          }
          close={close}
        />
      )}
    </div>
  )
}

function AppRevision({
  cluster,
  name,
  job,
  open,
}: {
  cluster: Cluster
  name: string
  job?: Job
  open: (job: Job) => void
}) {
  if (job)
    return (
      <button
        type="button"
        className="small"
        onClick={() => open(job)}
        aria-label={job.status + ' delivery of ' + name + ' on ' + cluster.id}
      >
        {job.status === 'running' ? 'Deploying' : 'Queued'} <ChevronDown />
      </button>
    )
  const revision = cluster.installed[name]?.revision
  return (
    <code title={revision}>
      {cluster.incomplete.includes(name) ? 'Apply incomplete' : revision ? short(revision) : 'Not installed'}
    </code>
  )
}

function DeliveryList({ jobs, open }: { jobs: Job[]; open: (job: Job) => void }) {
  const [search, setSearch] = useState('')
  const [limit, setLimit] = useState(100)
  const term = search.trim().toLowerCase()
  const filtered = term
    ? jobs.filter((j) =>
        [j.application || 'controller', j.cluster, j.revision, j.release, j.status].some((value) =>
          value.toLowerCase().includes(term),
        ),
      )
    : jobs
  return (
    <section className="panel">
      <div className="panel-head">
        <input
          type="search"
          className="job-search"
          placeholder="Service, revision, release or status"
          aria-label="Search deliveries"
          value={search}
          onChange={(e) => {
            setSearch(e.target.value)
            setLimit(100)
          }}
        />
        <span className="counter">
          {Math.min(limit, filtered.length)} of {filtered.length}
        </span>
      </div>
      {filtered.length === 0 && (
        <Empty title="No matching deliveries">Try a different service, revision, release or status.</Empty>
      )}
      {filtered.slice(0, limit).map((j) => (
        <button className="job" key={j.cluster + j.release} onClick={() => open(j)}>
          <span>
            <strong>
              {j.application || 'Controller'} · {j.kind}
            </strong>
            <small>
              {j.cluster} · # {j.seq}
            </small>
          </span>
          <code>{short(j.revision)}</code>
          <span className={'badge ' + (j.status === 'failed' ? 'danger' : j.finished ? 'good' : 'warning')}>
            {j.status}
          </span>
          <small>
            {j.result?.code.replaceAll('_', ' ') || 'Awaiting receipt'}
            <br />
            {formatTime(j.created)}
          </small>
          <ChevronDown />
        </button>
      ))}

      {filtered.length > limit && (
        <div className="panel-head">
          <button className="small" onClick={() => setLimit((n) => n + 100)}>
            Show more deliveries
          </button>
        </div>
      )}
    </section>
  )
}

function Status({ ok }: { ok: boolean }) {
  return (
    <div className={ok ? 'good' : 'muted'}>
      <span className={ok ? 'light' : 'light off'} />
      {ok ? 'Connected' : 'Offline'}
    </div>
  )
}
function Empty({ title, children }: { title: string; children?: React.ReactNode }) {
  return (
    <section className="panel empty">
      <h2>{title}</h2>
      {children}
    </section>
  )
}
function JobDetail({ job: j, close }: { job: Job; close: () => void }) {
  return (
    <Modal title={j.cluster + ' · ' + j.kind} onClose={close}>
      <div className="subheading">
        <strong>{j.application || 'Controller'}</strong>
        <span className="badge">{j.status}</span>
      </div>
      <p>
        {formatTime(j.created)} · {plural(j.attempts, 'attempt')}
      </p>
      <small>Release</small>
      <code className="block">{j.release}</code>
      <small>Revision</small>
      <code className="block">{j.revision}</code>
      {j.kind === 'deploy' ? <DeliveryPanel job={j} /> : <Comparison job={j} />}
    </Modal>
  )
}

createRoot(document.getElementById('root')!).render(<App />)
