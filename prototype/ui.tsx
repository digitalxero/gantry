import { createContext, type ReactNode, useContext, useId, useLayoutEffect, useRef } from 'react'
import { X, CircleCheck, TriangleAlert, CirclePause, Radio, type LucideIcon } from 'lucide-react'
import yard from '../assets/marks/yard.svg'
import beacon from '../assets/marks/beacon.svg'
import relay from '../assets/marks/relay.svg'
import draft from '../assets/marks/draft.svg'
import { places, type Command, type Fleet, type Outcome } from './model.ts'
import { addLabels, formatLabel, initialView, parseLabels, validKey, type FleetView } from './labels.ts'

import { brands, type Brand } from './brands.ts'
export { brands, identities, type Brand } from './brands.ts'
export const marks = { yard, beacon, relay, draft }
export const pages = [
  'home',
  'guide',
  'overview',
  'clusters',
  'cluster',
  'apps',
  'targets',
  'app',
  'upgrade',
  'deliveries',
  'access',
  'reliability',
  'audit',
] as const
export type Page = (typeof pages)[number]
export type Route = { brand: Brand; page: Page; id?: string; item?: string; view: FleetView }
export const isSite = (r: Route) => r.page === 'home' || r.page === 'guide'
// Links from a specific cluster open a visible, removable cluster label.
export function scopeRoute(route: Route): Route {
  const { page, id, view } = route
  if (['apps', 'deliveries', 'audit', 'clusters'].includes(page) && id && places.some((c) => c.id === id)) {
    return { ...route, id: undefined, view: { ...view, filters: [{ key: 'cluster', value: id }] } }
  }
  return route
}
export function parseRoute(hash: string): Route {
  const [segments, query] = hash.replace(/^#\/?/, '').split('?')
  const [brand, page, id, item] = segments.split('/')
  const params = new URLSearchParams(query)
  const requested = params.get('group')
  const groupBy = requested !== null && (!requested || validKey(requested)) ? requested : initialView.groupBy
  const filters = addLabels(
    [],
    params.getAll('label').flatMap((input) => parseLabels(input) ?? []),
  )
  return scopeRoute({
    brand: brands.find((b) => b === brand) ?? 'beacon',
    page: pages.find((p) => p === page) ?? 'home',
    id,
    item,
    view: { filters, groupBy, ...(params.get('sample') === 'shipping' && { sample: 'shipping' }) },
  })
}
export function path(r: Route) {
  const params = new URLSearchParams()
  if (r.view.sample === 'shipping') params.set('sample', 'shipping')
  for (const label of r.view.filters) params.append('label', formatLabel(label))
  if (r.view.groupBy !== initialView.groupBy) params.set('group', r.view.groupBy)
  const query = params.toString()
  return '#/' + [r.brand, r.page, r.id, r.item].filter(Boolean).join('/') + (query && '?' + query)
}
export type Overlay = 'compare' | 'login' | 'reset' | 'profile' | null
export type Demo = {
  route: Route
  go: (page: Page, id?: string, item?: string, brand?: Brand, view?: FleetView) => void
  setView: (view: FleetView) => void
  fleet: Fleet
  act: (cmd: Command, quiet?: boolean) => Outcome
  open: (name: Overlay) => void
  tell: (message: string, error?: boolean) => void
}
export const Context = createContext<Demo | null>(null)
export function useDemo() {
  return useContext(Context)!
}

export function Mark({ brand, className = '' }: { brand: Brand; className?: string }) {
  return <img src={marks[brand]} className={`mark ${className}`} alt="" />
}
export function Wordmark({ brand }: { brand: Brand }) {
  return (
    <span className="wordmark">
      <Mark brand={brand} />
      {brand === 'relay' ? 'gantry' : brand === 'draft' ? 'GANTRY' : 'Gantry'}
    </span>
  )
}
export function HomeButton({ site }: { site?: boolean }) {
  const { go, route } = useDemo()
  return (
    <button
      className="brand-button"
      onClick={() => go(site ? 'home' : 'overview')}
      aria-label={site ? 'Gantry home' : 'Gantry console home'}
    >
      <Wordmark brand={route.brand} />
    </button>
  )
}
export function Dialog({
  title,
  close,
  children,
  wide = false,
  className = '',
}: {
  title: string
  close: () => void
  children: ReactNode
  wide?: boolean
  className?: string
}) {
  const ref = useRef<HTMLDialogElement>(null)
  const id = useId()
  // Close while the node is still in the document, then hand focus back to
  // the control that opened the dialog.
  useLayoutEffect(() => {
    const dialog = ref.current!
    const opener = document.activeElement
    const parent = document.querySelector<HTMLElement>('.stage') || document.body
    const overflow = parent.style.overflow
    parent.style.overflow = 'hidden'
    dialog.showModal()
    return () => {
      dialog.close()
      parent.style.overflow = overflow
      if (opener instanceof HTMLElement && opener.isConnected) opener.focus()
    }
  }, [])
  return (
    <dialog
      ref={ref}
      className={`modal ${wide ? 'wide' : ''} ${className}`}
      aria-labelledby={id}
      onCancel={(e) => {
        e.preventDefault()
        close()
      }}
      onClick={(e) => {
        if (e.target === e.currentTarget) close()
      }}
    >
      <div className="modal-wrap">
        <div className="modal-heading">
          <h2 id={id}>{title}</h2>
          <button aria-label="Close" className="icon-button" onClick={close}>
            <X size={20} />
          </button>
        </div>
        {children}
      </div>
    </dialog>
  )
}

export function Pill({
  children,
  kind = '',
  icon: Icon,
}: {
  children: ReactNode
  kind?: string
  icon?: LucideIcon
}) {
  const text = String(children)
  const tone =
    kind ||
    (['Healthy', 'Delivered', 'Ready', 'Synced', 'Available'].includes(text)
      ? 'good'
      : ['Drift', 'Blocked'].includes(text)
        ? 'danger'
        : ['Queued', 'Reduced HA', 'Paused'].includes(text)
          ? 'warn'
          : 'subtle')
  const Badge =
    Icon ??
    (tone === 'good'
      ? CircleCheck
      : tone === 'danger'
        ? TriangleAlert
        : tone === 'warn'
          ? CirclePause
          : tone === 'info'
            ? Radio
            : null)
  return (
    <span className={`pill ${tone}`}>
      {Badge && <Badge size={13} />}
      {children}
    </span>
  )
}

export function When({ at }: { at: number }) {
  const date = new Date(at)
  return (
    <time dateTime={date.toISOString()} title={date.toLocaleString()}>
      {date.toLocaleTimeString('en-GB')}
    </time>
  )
}

export function SelectField({
  label,
  value,
  onChange,
  choices,
  disabled,
}: {
  label: string
  value: string
  onChange: (s: string) => void
  choices: readonly (string | [string, string])[]
  disabled?: boolean
}) {
  return (
    <label className="field">
      {label}
      <select value={value} onChange={(e) => onChange(e.target.value)} disabled={disabled}>
        {choices.map((option) => {
          const [id, name] = typeof option === 'string' ? [option, option] : option
          return (
            <option key={id} value={id}>
              {name}
            </option>
          )
        })}
      </select>
    </label>
  )
}
