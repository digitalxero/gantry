import { useEffect, useState } from 'react'
import { ArrowRight, ChevronRight, FileDiff, Rocket, ShieldAlert } from 'lucide-react'
import { RolloutSummary } from './delivery'
import { Modal } from './components'
import { candidateVersions } from './updates'
import {
  api,
  chipsOf,
  formatTime,
  message,
  online,
  plural,
  short,
  yaml,
  type Chip,
  type Cluster,
  type Fleet,
  type Job,
  type Receipt,
  type Review,
} from './api'

type Shared = { fleet: Fleet; close: () => void; changed: (notice: string) => void }
export function DeployDialog({
  fleet,
  close,
  changed,
  initial,
  filters,
}: { initial?: string; filters: Chip[] } & Shared) {
  const names = Object.keys(fleet.applications).filter((name) =>
    fleet.clusters.some((c) => c.applications[name]?.includes('deploy')),
  )
  const [app, setApp] = useState(initial || names[0])
  const [commit, setCommit] = useState('')
  const [selector, setSelector] = useState(
    yaml(filters.length ? filters : chipsOf(fleet.applications[app]?.selector ?? {})),
  )
  const [review, setReview] = useState<Review>()
  const [confirm, setConfirm] = useState(false)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const prod = review?.targets.some((t) => t.production)
  if (!names.includes(app)) {
    return (
      <Modal title="Deployment unavailable" onClose={close}>
        <p>Your allowed applications or the cluster labels changed. Select a destination again.</p>
        <footer>
          <button onClick={close}>Close</button>
        </footer>
      </Modal>
    )
  }
  async function send() {
    setBusy(true)
    setError('')
    try {
      if (!review) {
        setReview(await api<Review>('plans', { application: app, revision: commit.trim(), selector }))
      } else {
        const receipt = await api<Receipt>('plans/' + review.id + '/approve', { confirmProduction: confirm })
        changed(
          `${review.application} · ${short(review.revision)} queued for ${plural(receipt.clusters.length, 'cluster')}`,
        )
      }
    } catch (e) {
      setError(message(e))
      setReview(undefined)
      setConfirm(false)
    } finally {
      setBusy(false)
    }
  }
  return (
    <Modal title={review ? 'Review deployment' : 'Deploy application'} onClose={close}>
      <form
        onSubmit={(e) => {
          e.preventDefault()
          void send()
        }}
      >
        {!review ? (
          <>
            <label>
              Application
              <select
                value={app}
                disabled={busy}
                onChange={(e) => {
                  const name = e.target.value
                  setApp(name)
                  setCommit('')
                  if (!filters.length) setSelector(yaml(chipsOf(fleet.applications[name].selector)))
                }}
              >
                {names.map((k) => (
                  <option key={k}>{k}</option>
                ))}
              </select>
            </label>
            <div className="source">
              <code>{fleet.applications[app].repository}</code>
              <span>{fleet.applications[app].ref}</span>
            </div>
            <label>
              Git commit SHA
              <input
                required
                minLength={40}
                maxLength={40}
                pattern="[0-9a-f]{40}"
                disabled={busy}
                value={commit}
                onChange={(e) => setCommit(e.target.value)}
                placeholder="40 lowercase hexadecimal characters"
                autoComplete="off"
                spellCheck={false}
              />
            </label>
            <label>
              Cluster selector
              <textarea
                spellCheck={false}
                rows={4}
                disabled={busy}
                value={selector}
                onChange={(e) => setSelector(e.target.value)}
                required
              />
            </label>
            <p>
              Gantry intersects these labels with the application’s allowed destinations. Your next step shows
              the exact clusters.
            </p>
          </>
        ) : (
          <>
            {/* Show what the hub stored in the plan, never the editable form. */}
            <div className="subheading">
              <strong>{review.application}</strong>
              <code>{short(review.revision)}</code>
            </div>
            <code className="block">{review.revision}</code>
            <pre>{review.selector}</pre>
            <RolloutSummary review={review} />
            <div className="subheading">
              <strong>{plural(review.targets.length, 'destination')}</strong>
              <small>Expires {formatTime(review.expires)}</small>
            </div>
            <div className="list">
              {review.targets.map((t) => (
                <div className="line" key={t.id}>
                  <span>
                    {t.id} {t.production && <span className="danger badge">Production</span>}
                  </span>
                  <span>
                    <code>{t.current ? short(t.current) : 'New'}</code> <ArrowRight />{' '}
                    <code>{short(review.revision)}</code>
                  </span>
                </div>
              ))}
            </div>
            {!!Object.keys(review.excluded).length && (
              <details>
                <summary>{Object.keys(review.excluded).length} excluded</summary>
                {Object.entries(review.excluded).map(([id, why]) => (
                  <div className="line" key={id}>
                    <span>{id}</span>
                    <small>{why}</small>
                  </div>
                ))}
              </details>
            )}
            {prod && (
              <label className="check danger">
                <input type="checkbox" checked={confirm} onChange={(e) => setConfirm(e.target.checked)} />I
                approve changes to the listed production clusters.
              </label>
            )}
          </>
        )}
        {error && (
          <div className="problem" role="alert">
            {error}
          </div>
        )}
        <footer>
          <button
            type="button"
            disabled={busy && !!review}
            onClick={() => {
              if (review) {
                setReview(undefined)
                setConfirm(false)
              } else close()
            }}
          >
            {review ? 'Edit' : 'Cancel'}
          </button>
          <button className="primary" disabled={busy || (!!prod && !confirm)}>
            {review ? (
              <>
                <Rocket />
                Deploy to {plural(review.targets.length, 'cluster')}
              </>
            ) : (
              <>
                Review deployment
                <ChevronRight />
              </>
            )}
          </button>
        </footer>
      </form>
    </Modal>
  )
}

export function LabelsDialog({ cluster, close, changed }: { cluster: Cluster } & Omit<Shared, 'fleet'>) {
  // Keep the reviewed label version even when background refreshes arrive.
  const [original] = useState(cluster)
  const editable = Object.entries(original.labels).filter(([k]) => k !== 'cluster')
  const [draft, setDraft] = useState(editable.map(([k, v]) => k + '=' + v).join('\n'))
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  async function save() {
    setBusy(true)
    try {
      const labels: Record<string, string> = Object.create(null)
      for (const row of draft
        .trim()
        .split('\n')
        .map((x) => x.trim())
        .filter(Boolean)) {
        const parts = row.split('=')
        if (
          parts.length !== 2 ||
          !parts[0] ||
          !parts[1] ||
          parts[0] === 'cluster' ||
          Object.hasOwn(labels, parts[0])
        )
          throw new Error('Use a unique key=value on each line. Cluster identity is fixed.')
        labels[parts[0]] = parts[1]
      }
      const changes: Record<string, string | null> = Object.create(null)
      for (const [k, v] of editable) if (labels[k] !== v) changes[k] = labels[k] ?? null
      for (const [k, v] of Object.entries(labels)) if (!Object.hasOwn(original.labels, k)) changes[k] = v
      if (!Object.keys(changes).length) {
        close()
        return
      }
      await api(
        'clusters/' + original.id + '/labels',
        { labelVersion: original.labelVersion, changes },
        'PATCH',
      )
      changed('Labels updated for ' + original.id)
    } catch (e) {
      setError(message(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <Modal title={'Labels · ' + original.id} onClose={close}>
      <p>
        Enter one key=value per line. Remove a line to clear its label. A configured project rule can supply a
        missing project.
      </p>
      <textarea
        rows={7}
        aria-label="Cluster labels"
        value={draft}
        onChange={(e) => setDraft(e.target.value)}
        spellCheck={false}
      />
      <p>
        New labels affect future pushes and reviews. Access group <code>{original.group}</code> and production
        status stay fixed.
      </p>
      {error && (
        <div className="problem" role="alert">
          {error}
        </div>
      )}
      <footer>
        <button onClick={close}>Cancel</button>
        <button className="primary" disabled={busy} onClick={() => void save()}>
          Save labels
        </button>
      </footer>
    </Modal>
  )
}

export function Comparison({ job }: { job: Job }) {
  const report = job.result?.report
  if (!report)
    return (
      <div role="status" className={job.status === 'failed' ? 'problem' : 'note'}>
        {job.result?.code.replaceAll('_', ' ') || 'Waiting for the controller to compare both renderers…'}
      </div>
    )
  return (
    <section data-release={job.release}>
      <div className="subheading">
        <strong>
          {report.current} <ArrowRight /> {report.target}
        </strong>
        <small>{plural(Object.keys(report.hashes).length, 'application')}</small>
      </div>
      {!!report.changes.length ? (
        <div className="problem">
          <strong>
            <ShieldAlert />
            Upgrade blocked · {plural(report.changes.length, 'change')}
          </strong>
          {report.changes.map((d, i) => (
            <div className="diff" key={i}>
              <strong>
                {d.app} · {d.kind.replaceAll('_', ' ')}
              </strong>
              <code>{d.object}</code>
              <code>{d.field}</code>
            </div>
          ))}
          <p>Pin the intended settings in Git, deploy them and preview again.</p>
        </div>
      ) : (
        <div className="note">
          {Object.keys(report.hashes).length
            ? 'All managed manifests match.'
            : 'No installed applications to compare.'}
        </div>
      )}
      <details>
        <summary>Verified inputs</summary>
        {report.baseImage && (
          <>
            <small>Current image</small>
            <code className="block">{report.baseImage}</code>
          </>
        )}
        <small>Candidate image</small>
        <code className="block">{report.image}</code>
        <small>Binary SHA-256</small>
        <code className="block">{report.binaryHash}</code>
        {Object.entries(report.hashes).map(([k, v]) => (
          <div key={k}>
            <small>{k} · manifest SHA-256</small>
            <code className="block">{v}</code>
          </div>
        ))}
      </details>
    </section>
  )
}

export function ControllerDialog({
  fleet,
  cluster: c,
  close,
  changed,
  refresh,
}: { cluster: Cluster; refresh: () => Promise<void> } & Shared) {
  const versions = candidateVersions(c)
  const [version, setVersion] = useState(versions[0] || '')
  const [release, setRelease] = useState('')
  const [error, setError] = useState('')
  const [submitting, setSubmitting] = useState<'preview' | 'upgrade'>()
  const busy = !!submitting
  const [confirm, setConfirm] = useState('')
  const fallback = versions.includes(version) ? version : versions[0] || ''
  useEffect(() => {
    if (version !== fallback) {
      setVersion(fallback)
      setConfirm('')
      setRelease('')
    }
  }, [version, fallback])
  const preview =
    submitting === 'preview'
      ? undefined
      : fleet.jobs.find(
          (j) =>
            j.cluster === c.id &&
            j.kind === 'preview' &&
            j.revision === version &&
            (!release || j.release === release),
        )
  const waiting = release && (!preview || !preview.finished)
  const current =
    preview &&
    preview.seq === c.queued &&
    preview.seq === c.completed &&
    preview.finished + 600_000 > fleet.time &&
    preview.result?.report?.current === c.version &&
    preview.result.report.generation === c.generation &&
    preview.result.report.config === fleet.config &&
    preview.result.report.image === c.candidates?.[version]?.image &&
    preview.result.report.binaryHash === c.candidates?.[version]?.sha256 &&
    c.incomplete.length === 0
  const canUpgrade =
    current &&
    preview.result?.report?.changes.length === 0 &&
    !preview.result.report.previewOnly &&
    c.actions.includes('upgrade') &&
    online(fleet, c)
  // Each refresh supersedes the one before it. A fixed interval shorter than
  // a slow fleet response would discard every answer, so wait for each one.
  useEffect(() => {
    if (!waiting) return
    let stopped = false
    let timer: ReturnType<typeof setTimeout>
    const poll = async () => {
      if (!document.hidden) await refresh()
      if (!stopped) timer = setTimeout(poll, 1500)
    }
    timer = setTimeout(poll, 1500)
    return () => {
      stopped = true
      clearTimeout(timer)
    }
  }, [waiting, refresh])
  async function run(approve: boolean) {
    setSubmitting(approve ? 'upgrade' : 'preview')
    setConfirm('')
    setError('')
    try {
      if (approve && preview) {
        await api('clusters/' + c.id + '/upgrades', { preview: preview.seq, confirmCluster: confirm })
        changed(`Controller upgrade queued for ${c.id} only`)
      } else {
        const rec = await api<Receipt>('clusters/' + c.id + '/previews', { candidate: version })
        setRelease(rec.release)
        await refresh()
      }
    } catch (e) {
      setError(message(e))
    } finally {
      setSubmitting(undefined)
    }
  }
  return (
    <Modal title={'Controller · ' + c.id} onClose={close}>
      <div className="subheading">
        <strong>{c.version || 'Disconnected'}</strong>
        <span className="badge">{c.production ? 'Production' : c.group}</span>
      </div>
      {c.enrollment && c.actions.includes('enroll') && (
        <ControllerIdentity
          key={c.id}
          cluster={c.id}
          enrollment={c.enrollment}
          now={fleet.time}
          refresh={refresh}
        />
      )}
      {c.incomplete.length && c.queued === c.completed ? (
        <p className="warning" role="alert">
          Check the live resources and redeploy {c.incomplete.join(', ')} before reviewing an upgrade. The
          last apply did not finish.
        </p>
      ) : versions.length ? (
        <>
          <label>
            Candidate version
            <select
              value={version}
              disabled={busy || !!waiting}
              onChange={(e) => {
                setVersion(e.target.value)
                setRelease('')
                setConfirm('')
              }}
            >
              {versions.map((v) => (
                <option key={v}>{v}</option>
              ))}
            </select>
          </label>
          {c.candidates?.[version]?.gitlab && (
            <div className="note">
              <strong>Signed GitLab release</strong>
              <code className="block">{c.candidates[version].image}</code>
            </div>
          )}
          <p>Compare the same Git revisions with both controllers. Only {c.id} can change.</p>
          {c.actions.includes('preview') && (
            <button
              onClick={() => void run(false)}
              disabled={busy || !!waiting || c.queued !== c.completed || !online(fleet, c)}
            >
              <FileDiff />
              Preview upgrade
            </button>
          )}
          {preview ? (
            <Comparison job={preview} />
          ) : submitting === 'preview' || waiting ? (
            <div className="note" role="status">
              {submitting === 'preview' ? 'Requesting preview…' : 'Preview queued…'}
            </div>
          ) : null}
          {preview?.finished && !current ? (
            <p className="warning">Run a fresh preview before upgrading.</p>
          ) : null}
          {canUpgrade && (
            <label>
              Type {c.id} to confirm
              <input value={confirm} onChange={(e) => setConfirm(e.target.value)} autoComplete="off" />
            </label>
          )}
        </>
      ) : (
        c.actions.includes('preview') &&
        (!c.enrollment || !!c.enrollment.id) && (
          <p>
            No other release is advertised. Signed candidates appear after the next controller heartbeat.
            Offline clusters can stage a pinned candidate locally.
          </p>
        )
      )}
      {error && (
        <div className="problem" role="alert">
          {error}
        </div>
      )}
      <footer>
        <button onClick={close}>Close</button>
        {canUpgrade && (
          <button className="primary" disabled={busy || confirm !== c.id} onClick={() => void run(true)}>
            Upgrade {c.id}
          </button>
        )}
      </footer>
    </Modal>
  )
}

function ControllerIdentity({
  cluster,
  enrollment,
  now,
  refresh,
}: {
  cluster: string
  enrollment: NonNullable<Cluster['enrollment']>
  now: number
  refresh: () => Promise<void>
}) {
  const [request, setRequest] = useState('')
  const [confirm, setConfirm] = useState('')
  const [signed, setSigned] = useState('')
  const [copyLabel, setCopyLabel] = useState('Copy response')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [revoking, setRevoking] = useState<string>()
  const [expanded, setExpanded] = useState(!enrollment.id)
  const { id, expires, trustDomain } = enrollment
  const status = !id ? 'Enrollment required' : expires <= now ? 'Certificate expired' : 'Renews automatically'
  const target = 'clusters/' + cluster + '/certificates'
  const stale = revoking !== undefined && revoking !== id
  async function submit() {
    if (confirm !== cluster || busy || stale) return
    setBusy(true)
    setError('')
    try {
      if (revoking) {
        await api(target + '/revoke', { confirmCluster: confirm, enrollment: revoking })
        setRevoking(undefined)
      } else if (!id) {
        const result = await api<{ certificate: string; ca: string }>(target, {
          confirmCluster: confirm,
          request: request.trim(),
        })
        setSigned(JSON.stringify(result))
        setRequest('')
      }
      setConfirm('')
      await refresh()
    } catch (e) {
      setError(message(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <details className="identity" open={expanded} onToggle={(event) => setExpanded(event.currentTarget.open)}>
      <summary>
        Controller identity · <span className={id && expires > now ? 'good' : 'warning'}>{status}</span>
      </summary>
      <section>
        {signed ? (
          <>
            <p role="status">
              Certificate issued for {cluster}. Paste this response into the waiting Gantry command to finish
              saving the identity.
            </p>
            <label>
              Signed response
              <textarea readOnly rows={3} onFocus={(e) => e.currentTarget.select()} value={signed} />
            </label>
            <button
              onClick={async () => {
                try {
                  await navigator.clipboard.writeText(signed)
                  setCopyLabel('Copied')
                } catch {
                  setCopyLabel('Select the response and copy manually')
                }
              }}
            >
              {copyLabel}
            </button>
            <button
              onClick={() => {
                setSigned('')
                setCopyLabel('Copy response')
              }}
            >
              Done
            </button>
          </>
        ) : stale ? (
          <p role="alert" className="warning">
            This enrollment changed. Close and reopen the controller before continuing.
          </p>
        ) : id ? (
          <>
            <p>
              Gantry issued the latest certificate on {formatTime(enrollment.issuedAt)}. It expires on{' '}
              {formatTime(expires)}.
            </p>
            <code>
              spiffe://{trustDomain}/gantry/controller/{cluster}
            </code>
            {revoking ? (
              <p className="warning" role="alert">
                Revoking disconnects every controller replica for {cluster}. You will need to enroll again and
                replace its identity.
              </p>
            ) : (
              <button
                className="small danger"
                onClick={() => {
                  setConfirm('')
                  setRevoking(id)
                }}
              >
                Revoke enrollment
              </button>
            )}
          </>
        ) : (
          <>
            <p>
              Run this command in a private directory. Paste only the public request it prints. Keep the key
              on the machine running the command.
            </p>
            <code>
              gantry enroll -cluster {cluster} -trust-domain {trustDomain} -out "$PWD/{cluster}-identity.json"
            </code>
            <label>
              Public certificate request
              <textarea
                rows={3}
                spellCheck={false}
                autoComplete="off"
                value={request}
                onChange={(e) => setRequest(e.target.value)}
                maxLength={5500}
              />
            </label>
          </>
        )}
        {!signed && !stale && (!id || revoking) && (
          <>
            <label>
              Type {cluster} to {revoking ? 'revoke' : 'enroll'}
              <input value={confirm} onChange={(e) => setConfirm(e.target.value)} autoComplete="off" />
            </label>
            <button
              className={revoking ? 'danger' : 'primary'}
              disabled={busy || confirm !== cluster || (!revoking && !request.trim())}
              onClick={() => void submit()}
            >
              {revoking ? 'Confirm revocation' : 'Issue certificate'}
            </button>
            {revoking && (
              <button
                disabled={busy}
                onClick={() => {
                  setConfirm('')
                  setRevoking(undefined)
                  setError('')
                }}
              >
                Cancel
              </button>
            )}
          </>
        )}
        {error && (
          <p className="problem" role="alert">
            {error}
          </p>
        )}
      </section>
    </details>
  )
}
