import { useCallback, useEffect, useRef, useState } from 'react'
import { ArrowUpCircle, ArrowUpRight, RefreshCw, ShieldCheck } from 'lucide-react'
import { api, formatTime, message, plural, type Cluster } from './api'
import { Modal } from './components'

type Updates = {
  current: string
  latest?: string
  available: boolean
  image?: string
  mode: 'notify' | 'disabled' | 'kubernetes' | 'binary'
  checked?: number
  checking: boolean
  allowed: boolean
  installation?: { version: string; state: 'downloading' | 'failed' | 'restart' | 'rename' }
  workload?: {
    name: string
    uid: string
    image: string
    generation: number
    updated: number
    ready: number
    replicas: number
    healthy: boolean
  }
}

export function candidateVersions(c: Cluster) {
  return Object.keys(c.candidates ?? {})
    .filter((v) => v !== c.version)
    .sort((a, b) => {
      if (a === c.updateVersion) return -1
      if (b === c.updateVersion) return 1
      return b.localeCompare(a, 'en', { numeric: true })
    })
}

export function useUpdates(active: boolean) {
  const [status, setStatus] = useState<Updates>()
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const request = useRef(0)
  const initial = useRef<string | undefined>(undefined)
  const check = useCallback(async (manual = false) => {
    const key = ++request.current
    if (manual) setBusy(true)
    try {
      const next = await api<Updates>(manual ? 'updates/check' : 'updates', manual ? {} : undefined)
      if (key !== request.current) return
      initial.current ??= next.current
      setStatus(next)
      setError('')
    } catch (e) {
      if (key !== request.current) return
      setError(message(e))
    } finally {
      if (key === request.current) setBusy(false)
    }
  }, [])
  useEffect(() => {
    if (active) void check()
    else {
      setStatus(undefined)
      setError('')
      setBusy(false)
    }
    return () => {
      request.current++
    }
  }, [active, check])
  useEffect(() => {
    if (!active || busy) return
    const pending =
      status?.checking ||
      status?.installation?.state === 'downloading' ||
      (status?.workload && !status.workload.healthy)
    const timer = setInterval(
      () => {
        if (!document.hidden) void check()
      },
      pending ? 5000 : 60000,
    )
    return () => clearInterval(timer)
  }, [active, busy, check, status])
  return { status, error, busy, check, loaded: initial.current }
}

export function UpdateNotice({
  updates,
  count,
  open,
}: {
  updates: ReturnType<typeof useUpdates>
  count: number
  open: () => void
}) {
  const s = updates.status
  const hub = s?.available && (!s.workload || s.workload.image !== s.image) && !s.installation
  if (!hub && !count) return null
  return (
    <button className="update-notice" onClick={open}>
      <ArrowUpCircle aria-hidden="true" />
      <span>
        <strong>{hub ? 'Gantry v' + s.latest + ' available' : 'Controller updates available'}</strong>
        {count > 0 && <span> · {plural(count, 'controller')} with a candidate</span>}
      </span>
      <span className="review-link">
        Review updates <ArrowUpRight aria-hidden="true" />
      </span>
    </button>
  )
}

export function Management({ updates }: { updates: ReturnType<typeof useUpdates> }) {
  const { status: s, busy, error, check, loaded } = updates
  const [review, setReview] = useState<Updates>()
  const [result, setResult] = useState('')
  const w = s?.workload
  const installed = s?.installation
  const switched = w && w.image === s?.image
  const ready =
    s?.available &&
    s.allowed &&
    !error &&
    !s.checking &&
    !busy &&
    ((s.mode === 'kubernetes' && w?.healthy && !switched) ||
      (s.mode === 'binary' && (!installed || installed.state === 'failed')))
  const steps = {
    downloading: 'Downloading and verifying the signed executable…',
    failed: 'Installation failed. Check directory permissions and registry access before retrying.',
    restart: 'Verified binary installed. Restart the hub service to load the new console.',
    rename: 'Verified .new file staged. Stop the hub, replace the executable and restart the service.',
  }
  return (
    <section className="panel management" aria-label="Management updates">
      <div className="panel-head">
        <h2>Management UI &amp; hub</h2>
        {s && <code>v{s.current}</code>}
        {s?.mode !== 'disabled' && (
          <button className="small" disabled={busy || s?.checking} onClick={() => void check(true)}>
            <RefreshCw aria-hidden="true" className={busy || s?.checking ? 'spin' : ''} />
            Check for updates
          </button>
        )}
      </div>
      <article>
        <div>
          {error ? (
            <p role="alert" className="warning">
              Update status unavailable. {error}
            </p>
          ) : !s || (s.checking && !s.latest) ? (
            <p>Checking GitLab releases…</p>
          ) : s.mode === 'disabled' ? (
            <p>Online release checks are disabled for this hub.</p>
          ) : !s.latest ? (
            <p className="warning">
              No verified release available. Check registry access or try again later.
            </p>
          ) : (
            <>
              <strong className="good">
                <ShieldCheck aria-hidden="true" />
                {s.available && !switched
                  ? 'v' + s.latest + ' available'
                  : switched && !w?.healthy
                    ? 'Rolling out v' + s.latest
                    : s.available
                      ? 'Waiting for the new hub'
                      : 'Up to date'}
              </strong>
              <a
                className="release-link"
                href={'https://gitlab.com/digitalxero/gantry/-/releases/v' + s.latest}
                target="_blank"
                rel="noreferrer"
              >
                Release notes <ArrowUpRight aria-hidden="true" />
              </a>
              {s.available && !s.allowed && (
                <p>Only an operator with the upgradeHub permission can upgrade management.</p>
              )}
              {s.available && s.allowed && s.mode === 'notify' && (
                <p>
                  Use <code>gantry upgrade</code> for a standalone binary, or update the installation with
                  your package manager.
                </p>
              )}
              {s.allowed && s.mode === 'kubernetes' && !w && (
                <p className="warning">
                  Cannot verify the hub StatefulSet. Check the pinned image and Kubernetes permissions.
                </p>
              )}
              {w && (
                <>
                  <p>
                    {w.name} · {w.ready}/{w.replicas} ready · {w.updated} on the desired revision
                  </p>
                  {!w.healthy && <p>Further changes are paused until the rollout is healthy.</p>}
                  <details>
                    <summary>Desired image</summary>
                    <code className="block">{w.image}</code>
                  </details>
                </>
              )}
            </>
          )}
          {s?.checked && <small>Last check · {formatTime(s.checked)}</small>}
          {installed ? (
            <p role="status">{steps[installed.state]}</p>
          ) : (
            result && <p role="status">{result}</p>
          )}
        </div>
        {ready && (
          <button className="primary" onClick={() => setReview(s)}>
            <ArrowUpCircle />
            Review hub upgrade
          </button>
        )}
        {loaded && s && s.current !== loaded && (!w || w.healthy) && (
          <button onClick={() => location.reload()}>Reload console</button>
        )}
      </article>
      {review && (
        <ReviewHub
          status={review}
          close={() => setReview(undefined)}
          done={() => {
            setReview(undefined)
            if (review.mode === 'kubernetes')
              setResult('Hub update submitted. The cluster controllers stay on their current versions.')
            void check()
          }}
        />
      )}
    </section>
  )
}

function ReviewHub({ status: s, close, done }: { status: Updates; close: () => void; done: () => void }) {
  const [confirm, setConfirm] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const w = s.workload
  async function submit() {
    if (busy || confirm !== 'hub') return
    setBusy(true)
    try {
      await api('updates/hub', {
        current: s.current,
        version: s.latest,
        image: s.image,
        confirm,
        uid: w?.uid,
        generation: w?.generation,
        baseImage: w?.image,
      })
      done()
    } catch (e) {
      setError(message(e))
      setBusy(false)
    }
  }
  return (
    <Modal
      title="Upgrade management"
      onClose={() => {
        if (!busy) close()
      }}
    >
      <div className="subheading">
        <strong>
          v{s.current} → v{s.latest}
        </strong>
        <span className="badge">Hub &amp; UI only</span>
      </div>
      {w ? (
        <>
          <p>
            Kubernetes will update {w.name} one pod at a time. All {w.replicas} replicas are ready. Keep the
            new digest in your Helm values after rollout.
          </p>
          <small>Signed target image</small>
          <code className="block">{s.image}</code>
        </>
      ) : (
        <p>
          Replace this hub’s executable after signature and checksum verification. Restart the service to
          activate the new version.
        </p>
      )}
      <p>Each cluster controller stays on its current release until you preview and approve it separately.</p>
      <label>
        Type hub to confirm
        <input
          value={confirm}
          onChange={(e) => setConfirm(e.target.value)}
          autoComplete="off"
          disabled={busy}
        />
      </label>
      {error && (
        <p className="problem" role="alert">
          {error}
        </p>
      )}
      <footer>
        <button disabled={busy} onClick={close}>
          Cancel
        </button>
        <button className="primary" disabled={busy || confirm !== 'hub'} onClick={() => void submit()}>
          Upgrade hub &amp; UI
        </button>
      </footer>
    </Modal>
  )
}
