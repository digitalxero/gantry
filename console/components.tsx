import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { Braces, Check, Layers3, LogIn, Plus, Search, X } from 'lucide-react'
import { api, chipsOf, message, plural, yaml, type Chip, type Cluster, type Review } from './api'

export function Brand() {
  return (
    <div className="brand">
      <img width="34" height="32" src="/beacon.svg" alt="" />
      Gantry
    </div>
  )
}
// problem reports a fleet request that failed after the token was accepted.
export function Login({ onSignIn, problem }: { onSignIn: () => Promise<void>; problem?: string }) {
  const [methods, setMethods] = useState<{ oidc: boolean; saml: boolean; token: boolean }>()
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    api<{ oidc: boolean; saml: boolean; token: boolean }>('login')
      .then(setMethods)
      .catch((e) => setError(message(e)))
  }, [])
  return (
    <main className="login">
      <section>
        <Brand />
        <div className="kicker">Fleet console</div>
        <h1>Sign in to Gantry</h1>
        {methods?.oidc && (
          <a className="primary button" href="/auth/oidc">
            <LogIn />
            {methods.saml ? 'Continue with OpenID Connect' : 'Continue with single sign-on'}
          </a>
        )}
        {methods?.saml && (
          <a className={methods.oidc ? 'button' : 'primary button'} href="/auth/saml">
            <LogIn />
            Continue with SAML
          </a>
        )}
        {methods?.token && (
          <form
            onSubmit={async (e) => {
              e.preventDefault()
              const input = e.currentTarget.elements.namedItem('token') as HTMLInputElement
              const token = input.value.trim()
              input.value = ''
              setBusy(true)
              setError('')
              try {
                await api('login', {}, 'POST', token)
                await onSignIn()
              } catch (e) {
                setError(message(e))
              } finally {
                setBusy(false)
              }
            }}
          >
            <label htmlFor="operator-token">
              {methods?.oidc || methods?.saml ? 'Or use an operator token' : 'Operator token'}
            </label>
            <input
              id="operator-token"
              name="token"
              type="password"
              autoComplete="current-password"
              required
            />
            <button type="submit" disabled={busy} className={methods.oidc || methods.saml ? '' : 'primary'}>
              {busy ? 'Signing in…' : 'Sign in'}
            </button>
          </form>
        )}
        {(error || problem) && (
          <div className="problem" role="alert">
            {error || problem}
          </div>
        )}
      </section>
    </main>
  )
}

export function Modal({
  title,
  children,
  onClose,
}: {
  title: string
  children: ReactNode
  onClose: () => void
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  // A passive effect cleans up after React has removed the node. Closing a
  // detached dialog cannot hand focus back, so keyboard users would restart
  // from the top of the page. Close it while it is still in the document.
  useLayoutEffect(() => {
    const el = dialog.current!
    const opener = document.activeElement
    el.showModal()
    return () => {
      el.close()
      if (opener instanceof HTMLElement && opener.isConnected) opener.focus()
    }
  }, [])
  return (
    <dialog
      ref={dialog}
      aria-labelledby="modal-heading"
      onCancel={(e) => {
        e.preventDefault()
        onClose()
      }}
    >
      <div className="modal-head">
        <h2 id="modal-heading">{title}</h2>
        <button className="icon" aria-label="Close dialog" onClick={onClose}>
          <X />
        </button>
      </div>
      <div className="modal-content">{children}</div>
    </dialog>
  )
}

export function FilterBar({
  clusters,
  chips,
  change,
  groupBy,
  onGroup,
  showGroup,
  openYAML,
}: {
  clusters: Cluster[]
  chips: Chip[]
  change: (chips: Chip[]) => void
  groupBy: string
  onGroup: (key: string) => void
  showGroup: boolean
  openYAML: () => void
}) {
  const [draft, setDraft] = useState('')
  const [focus, setFocus] = useState(false)
  const [error, setError] = useState('')
  const input = useRef<HTMLInputElement>(null)
  const existing = chips.map(([k, v]) => k + '=' + v)
  const pairs = clusters.flatMap((c) => Object.entries(c.labels))
  const keys = [...new Set([...pairs.map(([key]) => key), groupBy])].sort()
  const choices = [...new Set(pairs.map(([k, v]) => k + '=' + v))]
    .sort()
    .filter((x) => !existing.includes(x) && x.toLowerCase().includes(draft.trim().toLowerCase()))
    .slice(0, 12)
  useEffect(() => {
    const listener = (e: KeyboardEvent) => {
      if (
        e.key === '/' &&
        !(
          e.target instanceof HTMLInputElement ||
          e.target instanceof HTMLTextAreaElement ||
          document.querySelector('dialog[open]')
        )
      ) {
        e.preventDefault()
        input.current?.focus()
      }
    }
    window.addEventListener('keydown', listener)
    return () => window.removeEventListener('keydown', listener)
  }, [])
  function add(raw: string) {
    const additions: Chip[] = []
    for (const term of raw
      .trim()
      .split(/[\s,]+/)
      .filter(Boolean)) {
      const [key, value, extra] = term.split('=')
      if (!key || !value || extra !== undefined || !/^[\w./-]+$/.test(key) || !/^[\w.-]+$/.test(value)) {
        setError('Use label=value. Separate filters with a space.')
        return
      }
      if (!existing.includes(term) && !additions.some(([k, v]) => key === k && v === value))
        additions.push([key, value])
    }
    change([...chips, ...additions])
    setDraft('')
    setFocus(false)
    setError('')
  }
  return (
    <div className="filter-row">
      <div
        className="filter-wrap"
        onBlur={(e) => {
          if (!e.currentTarget.contains(e.relatedTarget)) setFocus(false)
        }}
      >
        <div className="filters">
          <Search aria-hidden="true" />
          {chips.map(([k, v], idx) => (
            <button
              key={k + '=' + v}
              className="chip"
              onClick={() => change(chips.filter((_, i) => i !== idx))}
              aria-label={`Remove ${k}=${v}`}
            >
              <span>{k}</span> = <strong>{v}</strong>
              <X />
            </button>
          ))}
          <input
            ref={input}
            aria-label="Filter by labels"
            placeholder={chips.length ? 'Add filter…' : 'Filter by label, e.g. environment=dev'}
            value={draft}
            onFocus={() => setFocus(true)}
            onClick={() => setFocus(true)}
            onChange={(e) => {
              setFocus(true)
              setDraft(e.target.value)
              setError('')
            }}
            onKeyDown={(e) => {
              if (e.key === 'Enter') {
                e.preventDefault()
                add(draft.includes('=') ? draft : (choices[0] ?? draft))
              }
              if (e.key === 'Escape') {
                setFocus(false)
                setDraft('')
                setError('')
              }
              if (e.key === 'Backspace' && !draft) change(chips.slice(0, -1))
            }}
          />
          {draft ? (
            <button className="icon" aria-label="Add filter" onClick={() => add(draft)}>
              <Plus />
            </button>
          ) : chips.length ? (
            <button className="text" onClick={() => change([])}>
              Clear
            </button>
          ) : (
            <kbd>/</kbd>
          )}
        </div>
        {focus && choices.length > 0 && (
          <div className="suggest">
            <small>Match all keys · any value of the same key</small>
            {choices.map((x) => (
              <button key={x} onClick={() => add(x)}>
                <Plus />
                <code>{x}</code>
              </button>
            ))}
          </div>
        )}
        {error && (
          <div role="alert" className="warning">
            {error}
          </div>
        )}
      </div>
      <button onClick={openYAML}>
        <Braces />
        Selector YAML
      </button>
      {showGroup && (
        <label className="group">
          <Layers3 />
          Group by
          <select aria-label="Group by" value={groupBy} onChange={(e) => onGroup(e.target.value)}>
            {keys.map((k) => (
              <option key={k}>{k}</option>
            ))}
          </select>
        </label>
      )}
    </div>
  )
}

export function YamlDialog({
  chips,
  apply,
  close,
}: {
  chips: Chip[]
  apply: (draft: Chip[]) => void
  close: () => void
}) {
  const [draft, setDraft] = useState(yaml(chips))
  const [result, setResult] = useState<Review>()
  const [error, setError] = useState('')
  // The hub rejects a selector without rules. Opening the editor with no
  // filters is not a mistake, so ask for a label instead of showing an error.
  const blank = /^\s*(selector:\s*(\{\s*\})?)?\s*$/.test(draft)
  useEffect(() => {
    if (blank) return
    let cancelled = false
    const timer = setTimeout(() => {
      api<Review>('targets', { selector: draft })
        .then((x) => {
          if (!cancelled) setResult(x)
        })
        .catch((e) => {
          if (!cancelled) setError(message(e))
        })
    }, 250)
    return () => {
      cancelled = true
      clearTimeout(timer)
    }
  }, [draft, blank])
  return (
    <Modal title="Selector YAML" onClose={close}>
      <p>Every key must match. Use a list for alternatives within a key.</p>
      <textarea
        aria-label="Selector YAML"
        rows={8}
        spellCheck={false}
        value={draft}
        onChange={(e) => {
          setResult(undefined)
          setError('')
          setDraft(e.target.value)
        }}
      />
      {error && (
        <div className="problem" role="alert">
          {error}
        </div>
      )}
      {blank && (
        <div className="note" role="status">
          Add a label such as <code>environment: dev</code> to see the matching clusters.
        </div>
      )}
      {result && (
        <div className="note">
          <strong>{plural(result.targets.length, 'matching cluster')}</strong>
          <div className="tags">
            {result.targets.map((t) => (
              <code className="tag" key={t.id}>
                {t.id}
              </code>
            ))}
          </div>
        </div>
      )}
      <footer>
        <button onClick={close}>Cancel</button>
        <button className="primary" disabled={!result} onClick={() => result && apply(chipsOf(result.rules))}>
          <Check />
          Apply filters
        </button>
      </footer>
    </Modal>
  )
}
