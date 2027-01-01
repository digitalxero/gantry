import { useState } from 'react'
import {
  Activity,
  ArrowRight,
  CheckCircle,
  CircleUserRound,
  KeyRound,
  RotateCcw,
  Shield,
  ShieldCheck,
  Unplug,
  Users,
} from 'lucide-react'
import {
  can,
  findCluster,
  groups,
  people,
  permissions,
  providers,
  type Grant,
  type Permission,
  type Replica,
  type Scope,
} from '../model.ts'
import { SelectField, useDemo, Pill } from '../ui.tsx'
import { BlockTitle, clusterChoices, GuideLink, NoAccess, Notice, PageTitle } from './common.tsx'
import { PushButton } from './Events.tsx'

const roles = {
  Viewer: [] as Permission[],
  Deployer: ['push', 'sync'] as Permission[],
  Operator: ['push', 'sync', 'pause', 'upgrade'] as Permission[],
  Maintainer: Object.keys(permissions) as Permission[],
}
const allPermissions = Object.keys(permissions) as Permission[]
function roleName(grant: Grant) {
  return (
    Object.entries(roles).find(
      ([, values]) =>
        values.length === grant.actions.length && values.every((p) => grant.actions.includes(p)),
    )?.[0] ?? 'Custom'
  )
}

function GrantEditor({ team }: { team: 'release' | 'audit' }) {
  const { act, fleet } = useDemo()
  const existing = fleet.grants[team]
  const [grant, setGrant] = useState<Grant>(existing)
  const admin = fleet.person === 'platform'
  const name = roleName(grant)
  const changed = JSON.stringify(existing) !== JSON.stringify(grant)
  const toggle = (p: Permission) => {
    const updated = grant.actions.includes(p) ? grant.actions.filter((v) => v !== p) : [...grant.actions, p]
    setGrant({ ...grant, actions: updated })
  }
  return (
    <div className="grant-editor">
      <h3>{people[team].team}</h3>
      <div className="pair">
        <SelectField
          label="Role"
          value={name}
          disabled={!admin}
          choices={name === 'Custom' ? ['Custom', ...Object.keys(roles)] : Object.keys(roles)}
          onChange={(v) => {
            if (v !== 'Custom') setGrant({ ...grant, actions: roles[v as keyof typeof roles] })
          }}
        />
        <SelectField
          label="Write scope"
          value={grant.scope}
          disabled={!admin}
          choices={['All clusters', 'Non-production', ...groups, ...clusterChoices]}
          onChange={(v) => setGrant({ ...grant, scope: v as Scope })}
        />
      </div>
      <fieldset>
        <legend>Allowed actions</legend>
        <div className="permission-grid">
          {allPermissions.map((p) => (
            <label className="grant-action" key={p}>
              <input
                type="checkbox"
                checked={grant.actions.includes(p)}
                disabled={!admin}
                onChange={() => toggle(p)}
              />
              {permissions[p]}
            </label>
          ))}
        </div>
      </fieldset>
      <p>
        All demo teams can view the fleet. Write permissions apply to the selected scope. Shared services and
        team settings require a Platform administrator.
      </p>
      {admin && (
        <div className="actions">
          <button
            className="btn primary"
            disabled={!changed}
            onClick={() => act({ kind: 'grant', person: team, grant })}
          >
            <ShieldCheck />
            Save permissions
          </button>
          <button className="btn outline" disabled={!changed} onClick={() => setGrant(existing)}>
            Discard
          </button>
        </div>
      )}
    </div>
  )
}

export function Access() {
  const { fleet, open } = useDemo()
  const [team, setTeam] = useState<'release' | 'audit'>(fleet.person === 'audit' ? 'audit' : 'release')
  const admin = fleet.person === 'platform'
  return (
    <>
      <PageTitle
        title="Identity and access"
        text="Model team permissions across environments and individual clusters."
      >
        <button className="btn primary" onClick={() => open('login')}>
          <CircleUserRound /> Switch identity
        </button>
      </PageTitle>
      <section className="panel">
        <BlockTitle title="Enterprise sign-in">
          <Pill>Simulated SSO</Pill>
        </BlockTitle>
        <div className="providers">
          {providers.map((p) => (
            <button key={p} onClick={() => open('login')}>
              <KeyRound size={20} />
              {p}
              {p === fleet.provider && <Pill kind="good">In use</Pill>} <ArrowRight size={16} />
            </button>
          ))}
        </div>
      </section>
      {!admin && (
        <Notice icon={<Shield />} tone="warn" title="View only">
          Switch to the Platform administrator to edit access.
        </Notice>
      )}
      <section className="panel">
        <BlockTitle title="Teams and roles">
          <GuideLink topic="access" />
        </BlockTitle>
        <div className="grants">
          <div className="teams">
            <div>
              <ShieldCheck size={18} />
              <span>
                Platform<small>Administrator / All clusters</small>
              </span>
            </div>
            {(['release', 'audit'] as const).map((person) => (
              <button key={person} aria-pressed={person === team} onClick={() => setTeam(person)}>
                <Users size={18} />
                <span>
                  {people[person].team}
                  <small>
                    {roleName(fleet.grants[person])} / {fleet.grants[person].scope}
                  </small>
                </span>
              </button>
            ))}
          </div>
          {/* Start a fresh draft when the identity or the saved grant changes. */}
          <GrantEditor key={[team, fleet.person, JSON.stringify(fleet.grants[team])].join()} team={team} />
        </div>
      </section>
    </>
  )
}

function ReplicaSet({
  title,
  description,
  state,
  enabled,
  toggle,
}: {
  title: string
  description: string
  state: Replica
  enabled: boolean
  toggle: () => void
}) {
  return (
    <article className="set">
      <div className="set-heading">
        <div>
          <h3>{title}</h3>
          <p>{description}</p>
        </div>
        <Pill kind={state.down ? 'warn' : 'good'}>{state.down ? '2/3 ready' : '3/3 ready'}</Pill>
      </div>
      <div className="replicas">
        {[1, 2, 3].map((n) => (
          <div key={n} className={state.down === n ? 'stopped' : state.leader === n ? 'leader' : ''}>
            {state.down === n ? <Unplug size={18} /> : <Activity size={18} />}
            <b>Replica {n}</b>
            <small>{state.down === n ? 'Stopped' : state.leader === n ? 'Active' : 'Standby'}</small>
          </div>
        ))}
      </div>
      <div className="set-action">
        <small>
          {!enabled
            ? 'No permission to simulate a failure.'
            : state.down
              ? `Replica ${state.leader} took over. Delivery remains available.`
              : 'Stop the active replica to test failover.'}
        </small>
        <button
          aria-label={`${state.down ? 'Restore replica' : 'Fail over'} · ${title}`}
          className="btn outline small"
          disabled={!enabled}
          onClick={toggle}
        >
          {state.down ? <RotateCcw /> : <Unplug />}
          {state.down ? 'Restore replica' : 'Fail over'}
        </button>
      </div>
    </article>
  )
}

export function Reliability() {
  const { fleet, route, go, act } = useDemo()
  const c = findCluster(fleet, route.id)
  const shared = fleet.person === 'platform'
  const reduced = [fleet.bus, fleet.ui, ...fleet.clusters.map((x) => x.controller)].filter(
    (r) => r.down,
  ).length
  return (
    <>
      <PageTitle
        title="High availability"
        text="Simulate one replica failure per group, then check that delivery continues."
      >
        <PushButton id={c.id} />
      </PageTitle>
      <Notice
        icon={reduced ? <Activity /> : <CheckCircle />}
        tone={reduced ? 'warn' : 'good'}
        title={
          reduced
            ? `${reduced} replica group${reduced > 1 ? 's' : ''} with reduced redundancy`
            : 'All replica groups at full capacity'
        }
        action={
          <button className="btn small outline" onClick={() => go('audit')}>
            Audit log
            <ArrowRight />
          </button>
        }
      >
        This demo models leader changes. It doesn’t run real replicas or measure recovery time.
      </Notice>
      <section className="panel">
        <BlockTitle title="Shared services">
          <GuideLink topic="ha" />
        </BlockTitle>
        <div className="services">
          <ReplicaSet
            title="Dashboard and API"
            description="Shared console endpoint"
            state={fleet.ui}
            enabled={shared}
            toggle={() => act({ kind: 'shared', service: 'ui' })}
          />
          <ReplicaSet
            title="Event bus"
            description="Durable push delivery"
            state={fleet.bus}
            enabled={shared}
            toggle={() => act({ kind: 'shared', service: 'bus' })}
          />
        </div>
      </section>
      <section className="panel">
        <BlockTitle title="Cluster controller">
          <select
            aria-label="Controller cluster"
            value={c.id}
            onChange={(e) => go('reliability', e.target.value)}
          >
            {clusterChoices.map((id) => (
              <option key={id}>{id}</option>
            ))}
          </select>
        </BlockTitle>
        <ReplicaSet
          title={c.id}
          description={`Independent controller ${c.version} / ${c.region}`}
          state={c.controller}
          enabled={can(fleet, 'failover', c)}
          toggle={() => act({ kind: 'failover', id: c.id })}
        />
      </section>
      <NoAccess action="failover" c={c} />
    </>
  )
}
