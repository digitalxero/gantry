import type { ReactNode } from 'react'
import {
  ArrowRight,
  Box,
  Boxes,
  Check,
  ChevronRight,
  CircleHelp,
  GitCompareArrows,
  Search,
  ShieldAlert,
} from 'lucide-react'
import { can, type Cluster, type ClusterID, type Permission, people, permissions, places } from '../model.ts'
import { useDemo, type Page } from '../ui.tsx'

export const clusterChoices = places.map((c) => c.id)
export function PageTitle({
  title,
  text,
  children,
}: {
  title: string
  text?: ReactNode
  children?: ReactNode
}) {
  return (
    <header className="page-title">
      <div>
        <h1>{title}</h1>
        {text && <p>{text}</p>}
      </div>
      {children && <div className="actions">{children}</div>}
    </header>
  )
}
export function BlockTitle({ title, children }: { title: string; children?: ReactNode }) {
  return (
    <div className="block-title">
      <h2>{title}</h2>
      {children}
    </div>
  )
}
export function More({ to, label, id }: { to: Page; label: string; id?: string }) {
  const { go } = useDemo()
  return (
    <button className="text-link" onClick={() => go(to, id)}>
      {label}
      <ArrowRight size={15} />
    </button>
  )
}
export function SearchBox({
  value,
  placeholder,
  onChange,
}: {
  value: string
  placeholder: string
  onChange: (v: string) => void
}) {
  return (
    <label className="filter-search">
      <Search size={16} />
      <input
        type="search"
        value={value}
        placeholder={placeholder}
        aria-label={placeholder}
        onChange={(e) => onChange(e.target.value)}
      />
    </label>
  )
}
export function Empty({
  text,
  action,
  label = 'Clear filters',
}: {
  text: string
  action?: () => void
  label?: string
}) {
  return (
    <div className="empty">
      <Box />
      <p>{text}</p>
      {action && (
        <button className="text-link" onClick={action}>
          {label}
        </button>
      )}
    </div>
  )
}
export function Notice({
  tone = 'info',
  icon,
  title,
  children,
  action,
}: {
  tone?: string
  icon: ReactNode
  title: string
  children?: ReactNode
  action?: ReactNode
}) {
  return (
    <section className={`notice ${tone}`}>
      {icon}
      <div>
        <h3>{title}</h3>
        {children && <p>{children}</p>}
      </div>
      {action}
    </section>
  )
}

export function NoAccess({ action, c }: { action: Permission; c: Cluster }) {
  const { fleet, open } = useDemo()
  if (can(fleet, action, c)) return null
  return (
    <Notice
      icon={<ShieldAlert />}
      title="Permission required"
      tone="warn"
      action={
        <button className="btn small outline" onClick={() => open('login')}>
          Switch identity
        </button>
      }
    >
      {people[fleet.person].team} lacks “{permissions[action]}” on {c.id}.
    </Notice>
  )
}

export function UpgradeLink({ target, compact = false }: { target: ClusterID; compact?: boolean }) {
  const { go } = useDemo()
  return (
    <button
      className={compact ? 'row-link' : 'btn primary'}
      onClick={() => go('upgrade', target)}
      aria-label={compact ? `Preview upgrade for ${target}` : 'Preview upgrade'}
    >
      {!compact && <GitCompareArrows />} {compact ? 'Preview' : 'Preview upgrade'}
      {compact && <ChevronRight size={14} />}
    </button>
  )
}

export function ClusterBadge({ c }: { c: Cluster }) {
  return (
    <span className={`cluster-badge ${c.group.toLowerCase()}`}>
      <Boxes size={18} />
    </span>
  )
}
export function SelectionButton({
  selected,
  label,
  onClick,
}: {
  selected: boolean
  label: string
  onClick: () => void
}) {
  return (
    <button className="choice" aria-pressed={selected} onClick={onClick}>
      {selected ? <Check size={15} /> : null}
      {label}
    </button>
  )
}
export function GuideLink({ topic }: { topic: string }) {
  const { go } = useDemo()
  return (
    <button className="text-link" onClick={() => go('guide', topic)}>
      <CircleHelp size={15} /> Demo guide
    </button>
  )
}
