import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { createRoot } from 'react-dom/client'
import {
  ArrowRight,
  CircleCheck,
  CircleAlert,
  Users,
  LockKeyhole,
  RotateCcw,
  X,
  KeyRound,
  Globe2,
  Grid2X2,
  ShieldCheck,
} from 'lucide-react'
import {
  Context,
  Dialog,
  SelectField,
  identities,
  marks,
  isSite,
  parseRoute,
  scopeRoute,
  path,
  useDemo,
  type Demo,
  type Overlay,
} from './ui.tsx'
import {
  people,
  providers,
  run,
  makeFleet,
  restoreFleet,
  type Fleet,
  type Person,
  type Provider,
} from './model.ts'
import { initialView, type Sample } from './labels.ts'
import { shippingView } from './shipping.ts'
import { DesignDock, CompareDesigns } from './Comparison.tsx'
import { Website } from './site/Website.tsx'
import { Console } from './console/Console.tsx'
import './styles/fonts.css'
import './styles/base.css'
import './styles/site.css'
import './styles/console.css'
import './styles/labels.css'
import './styles/targets.css'
import './styles/switcher.css'

const storageKey = (sample: Sample) => (sample === 'shipping' ? 'gantry.shipping.1' : 'gantry.sandbox.2')
function initialState(sample: Sample): Fleet {
  try {
    const data = localStorage.getItem(storageKey(sample))
    if (data) return restoreFleet(JSON.parse(data), Date.now(), sample)
  } catch {
    /* An embedded preview may only support in-memory state. */
  }
  return makeFleet(Date.now(), sample)
}

function Login({ close }: { close: () => void }) {
  const { go, route, fleet, act } = useDemo()
  const [person, setPerson] = useState(fleet.person)
  function signIn(provider: Provider) {
    act({ kind: 'login', person, provider })
    close()
    if (isSite(route)) go('overview')
  }
  return (
    <Dialog title="Sign in to Gantry" close={close}>
      <p>
        Try a sample team’s permissions. This demo never contacts an identity provider or asks for
        credentials.
      </p>
      <SelectField
        label="Demo identity"
        value={person}
        onChange={(s) => setPerson(s as Person)}
        choices={Object.entries(people).map(([id, p]) => [id, p.name + ' / ' + p.team])}
      />
      <div className="stack">
        {providers.map((provider, i) => (
          <button className="btn outline" key={provider} onClick={() => signIn(provider)}>
            {i ? <KeyRound /> : <ShieldCheck />} {provider} <ArrowRight />
          </button>
        ))}
      </div>
      <small>Simulated single sign-on</small>
    </Dialog>
  )
}

function Profile({ close }: { close: () => void }) {
  const { fleet, open, go, route } = useDemo()
  const shipping = route.view.sample === 'shipping'
  const p = people[fleet.person]
  return (
    <Dialog title={p.name} close={close}>
      <p>
        {p.team} / {fleet.provider}
      </p>
      <div className="stack">
        <button className="btn outline" onClick={() => open('login')}>
          <Users /> Switch demo identity
        </button>
        <button className="btn outline" onClick={() => go('access')}>
          <LockKeyhole /> Manage access
        </button>
        <button
          className="btn outline"
          onClick={() =>
            shipping
              ? go('clusters', undefined, undefined, undefined, initialView)
              : go('targets', 'tracking', undefined, undefined, shippingView)
          }
        >
          <Grid2X2 /> {shipping ? 'Switch to original fleet' : 'Explore Shipping example'}
        </button>
        <button className="btn outline" onClick={() => go('home')}>
          <Globe2 /> View website
        </button>
        {!!__START__ && (
          <button className="btn outline" onClick={() => open('compare')}>
            <Grid2X2 /> Compare designs
          </button>
        )}
        <button className="btn outline" onClick={() => open('reset')}>
          <RotateCcw /> Reset demo fleet
        </button>
      </div>
    </Dialog>
  )
}

function App() {
  const [route, setRoute] = useState(() => parseRoute(__EMBED__ ? __START__ : location.hash || __START__))
  const sample = route.view.sample ?? 'standard'
  const [fleets, setFleets] = useState(() => ({
    standard: initialState('standard'),
    shipping: initialState('shipping'),
  }))
  const fleet = fleets[sample]
  const current = useRef(fleets)
  const setFleet = useCallback(
    (updated: Fleet) => {
      current.current = { ...current.current, [sample]: updated }
      setFleets(current.current)
    },
    [sample],
  )
  const [overlay, open] = useState<Overlay>(null)
  const [toast, setToast] = useState<{ text: string; error?: boolean }>()
  const [pageKey, bump] = useState(0)
  const tell: Demo['tell'] = useCallback((text, error) => setToast({ text, error }), [])
  const act: Demo['act'] = useCallback(
    (cmd, quiet) => {
      const result = run(current.current[sample], cmd)
      if (!result.error) {
        setFleet(result.fleet)
      }
      if (!quiet || result.error) tell(result.message, result.error)
      return result
    },
    [tell, sample, setFleet],
  )
  const setView: Demo['setView'] = (view) => {
    const next = { ...route, view }
    if (!__EMBED__) history.replaceState(null, '', path(next))
    setRoute(next)
  }
  const go: Demo['go'] = (page, id, item, brand = route.brand, view = route.view) => {
    const next = scopeRoute({ brand, page, id, item, view })
    open(null)
    if (!__EMBED__ && location.hash !== path(next)) history.pushState(null, '', path(next))
    if (
      brand !== route.brand ||
      page !== route.page ||
      route.id !== id ||
      route.item !== item ||
      route.view.sample !== view.sample
    )
      bump((n) => n + 1)
    setRoute(next)
  }

  useLayoutEffect(() => {
    document.title = `Gantry / ${identities[route.brand].name} / ${isSite(route) ? 'Kubernetes delivery' : 'Demo console'}`
    const link = document.querySelector<HTMLLinkElement>('link[rel=icon]')
    if (link) link.href = marks[route.brand]
    const anchor =
      route.page === 'home' && ['platform', 'enterprise'].includes(route.id || '') ? route.id : null
    const scroller = document.querySelector('.stage')
    if (anchor) document.getElementById(anchor)?.scrollIntoView({ block: 'start' })
    else scroller?.scrollTo(0, 0)
  }, [route.brand, route.page, route.id, route.item, pageKey])

  useEffect(() => {
    if (__EMBED__) return
    const onHash = () => {
      open(null)
      setRoute(parseRoute(location.hash || __START__))
      bump((k) => k + 1)
    }
    window.addEventListener('popstate', onHash)
    return () => window.removeEventListener('popstate', onHash)
  }, [])
  useEffect(() => {
    try {
      localStorage.setItem(storageKey(sample), JSON.stringify(fleet))
    } catch {
      /* Memory still works. */
    }
  }, [fleet, sample])
  useEffect(() => {
    const id = window.setTimeout(() => setToast(undefined), 3600)
    return () => window.clearTimeout(id)
  }, [toast])

  function reset() {
    setFleet(makeFleet(Date.now(), sample))
    if (sample === 'shipping') go('targets', 'tracking', undefined, route.brand, shippingView)
    else go(isSite(route) ? 'home' : 'overview', undefined, undefined, route.brand, initialView)
    bump((k) => k + 1)
    tell('Demo fleet reset')
  }
  const close = () => open(null)
  return (
    <Context.Provider value={{ fleet, route, go, act, open, tell, setView }}>
      <div className={`experience ${route.brand} ${isSite(route) ? 'marketing' : 'admin'}`}>
        <div className="stage" key={pageKey}>
          {isSite(route) ? <Website /> : <Console />}
        </div>
        {!__START__ && <DesignDock />}
        {overlay === 'compare' && <CompareDesigns close={close} />}
        {overlay === 'login' && <Login close={close} />}
        {overlay === 'profile' && <Profile close={close} />}
        {overlay === 'reset' && (
          <Dialog title="Reset the demo fleet?" close={close}>
            <p>
              This restores clusters, labels, events, access rules and identity in the{' '}
              {sample === 'shipping' ? 'Shipping example' : 'original demo fleet'} across all four designs.
            </p>
            <div className="modal-actions">
              <button className="btn outline" onClick={close}>
                Cancel
              </button>
              <button className="btn primary" onClick={reset}>
                Reset fleet
              </button>
            </div>
          </Dialog>
        )}
        {toast && (
          <div className={`toast ${toast.error ? 'error' : ''}`} role="status">
            {toast.error ? <CircleAlert /> : <CircleCheck />} {toast.text}
            <button className="icon-button" onClick={() => setToast(undefined)} aria-label="Dismiss message">
              <X size={16} />
            </button>
          </div>
        )}
      </div>
    </Context.Provider>
  )
}
createRoot(document.querySelector('#root')!).render(<App />)
