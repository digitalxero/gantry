import { useEffect, useId, useState } from 'react'
import { ArrowRight, Check, Container, GitCompareArrows, MoveDown, Ship } from 'lucide-react'
import ships from './ships.webp'
import { can, findCluster, primaryApp, type ClusterID } from '../model.ts'
import { useDemo } from '../ui.tsx'

const docks = [
  ['dev-south', 'staging-us', 'prod-us-east'],
  ['dev-au', 'staging-ap', 'prod-eu-west'],
  ['dev-0', 'dev-1', 'dev-2'],
] as const
const centers = [335, 662, 997]

// All travel is in the coordinates of the original 1402 × 1122 crane.
// The spreader separates from the box on contact. Cable ends stay on the head.
function Hoist({
  position,
  loading,
  delivered,
  loaded,
}: {
  position: number
  loading: boolean
  delivered: boolean
  loaded: number[]
}) {
  const id = useId()
  const paint = (name: string) => `url(#${id}${name})`
  return (
    <svg
      viewBox="0 0 1402 1122"
      aria-hidden="true"
      className={`hoist ${loading ? 'lowering' : ''} ${delivered ? 'landed' : ''}`}
    >
      <defs>
        <linearGradient id={id + 'base'} x2="0" y2="1">
          <stop stopColor="#303c53" />
          <stop offset=".28" stopColor="#223146" />
          <stop offset=".82" stopColor="#182434" />
          <stop offset="1" stopColor="#0e1826" />
        </linearGradient>
        <linearGradient id={id + 'steel'} x2="0" y2="1">
          <stop stopColor="#0b1017" />
          <stop offset=".52" stopColor="#4b5059" />
          <stop offset=".94" stopColor="#14161a" />
        </linearGradient>
        <linearGradient id={id + 'orange'} x2="0" y2="1">
          <stop stopColor="#c23a08" />
          <stop offset=".32" stopColor="#ff8a14" />
          <stop offset="1" stopColor="#be3607" />
        </linearGradient>
        <pattern id={id + 'ridges'} width="12" height="12" patternUnits="userSpaceOnUse">
          <path d="M2 0v12" stroke="#080f18" strokeOpacity=".48" strokeWidth="2" />
          <path d="M9 0v12" stroke="#b9ccdc" strokeOpacity=".32" strokeWidth="1.4" />
        </pattern>
        <pattern
          id={id + 'stripes'}
          width="10"
          height="10"
          patternUnits="userSpaceOnUse"
          patternTransform="rotate(30)"
        >
          <rect width="10" height="10" fill="#ffb60e" />
          <rect width="5" height="10" fill="#151d25" />
        </pattern>
      </defs>
      {loaded.map((x) => (
        <use key={x} className="on-deck" href={`#${id}container`} x={x} y={268 + 205} />
      ))}
      <g className="trolley" style={{ transform: `translate(${position}px, 268px)` }}>
        <g fill={paint('steel')}>
          <rect x="-105" y="-3" width="210" height="15" rx="3" />
          <rect x="-87" y="7" width="174" height="15" rx="3" />
          <path fill={paint('orange')} d="M-95 1h190v11H-95Z" />
          {[-83, -60, 62, 85].map((x) => (
            <g key={x}>
              <circle cx={x} cy="16" r="9" stroke="#21252b" strokeWidth="2" />
              <circle cx={x} cy="16" r="3" fill="#adb0b5" />
            </g>
          ))}
        </g>
        <g transform="translate(0 19)">
          <g className="cables" stroke="#262829" strokeWidth="3">
            {[-84, -75, 75, 84].map((x) => (
              <path key={x} d={`M${x},0v98`} />
            ))}
          </g>
        </g>
        <g className="spreader">
          <path d="M-97 107H96l14 9H-110Z" fill="#ffaf50" />
          <path d="M-109 116h218v11h-218Z" fill={paint('orange')} />
          {[-80, 80].map((x) => (
            <g key={x}>
              <rect x={x - 10} y="97" width="20" height="19" rx="5" fill={paint('steel')} />
              <path d={`M${x - 12} 108h24v19h-24z`} fill={paint('stripes')} />
            </g>
          ))}
        </g>
        <g className="cargo">
          <g id={id + 'container'}>
            <path d="M-110 124H99l9-7h-197Z" fill="#657284" />
            <path d="m99 124 9-7v83l-9 9Z" fill="#111724" />
            <rect x="-110" y="124" width="210" height="85" rx="2" fill={paint('base')} />
            <path d="M-105 128H94v77h-199Z" fill={paint('ridges')} />
            <path d="M-109 126H99M-108 206H98" stroke="#64778a" strokeWidth="2" />
            <path d="M-109 128v80M96 128v80" stroke="#0d1724" strokeWidth="5" />
            <path d="M-57 149H54v37H-57Z" fill="#243245" opacity=".55" />
            <text
              y="178"
              x="-5"
              textAnchor="middle"
              fontSize="34"
              letterSpacing="-1.8"
              fontFamily="Manrope"
              fontWeight="800"
              fill="white"
            >
              Gantry
            </text>
            {[-105, 94].map((x) => (
              <g key={x} fill="#faac4d">
                <rect x={x} y="130" width="4" height="6" />
                <rect x={x} y="195" width="4" height="6" />
              </g>
            ))}
          </g>
        </g>
      </g>
    </svg>
  )
}

export function Harbor({ consoleView = false }: { consoleView?: boolean }) {
  const { fleet, act, go, open } = useDemo()
  const [target, setTarget] = useState<ClusterID>('staging-us')
  const [phase, setPhase] = useState<'ready' | 'loading' | 'delivered'>('ready')
  const [loaded, setLoaded] = useState<ClusterID[]>([])
  const [dock, setDock] = useState(0)
  const berths = docks[dock].map((id, i) => ({ id, x: centers[i] }))
  const c = findCluster(fleet, target)
  const loading = phase === 'loading'
  const delivered = phase === 'delivered'
  const allowed = can(fleet, 'push', c) && !c.paused
  useEffect(() => {
    if (!loading) return
    const reduced = window.matchMedia('(prefers-reduced-motion: reduce)').matches
    const timer = window.setTimeout(
      () => {
        setLoaded((ids) => (ids.includes(target) ? ids : [...ids, target]))
        setPhase('delivered')
      },
      reduced ? 0 : 2000,
    )
    return () => window.clearTimeout(timer)
  }, [loading, target])

  function load() {
    if (c.paused) return go('cluster', c.id)
    if (!can(fleet, 'push', c)) return open('login')
    const result = act({ kind: 'push', id: target, chart: primaryApp }, true)
    if (!result.error) setPhase('loading')
  }
  return (
    <div className="yard-hero site-width">
      <div className="yard-copy">
        {consoleView ? (
          <>
            <div className="segmented">
              {docks.map((_, i) => (
                <button
                  key={i}
                  disabled={loading}
                  onClick={() => {
                    setPhase('ready')
                    setDock(i)
                    setTarget(docks[i][1])
                  }}
                  aria-pressed={i === dock}
                >
                  Dock {i + 1}
                </button>
              ))}
            </div>
            <h2>Load checkout-api</h2>
            <p>
              Simulate a Git push to <b>{target}</b>. Each ship is an independent cluster. The other{' '}
              {fleet.clusters.length - 1} keep their current revision.
            </p>
          </>
        ) : (
          <>
            <h1>
              Ship to the
              <br />
              right cluster.
            </h1>
            <p>
              One dashboard for your Kubernetes fleet. Deploy on Git push, preview Helm changes and upgrade
              each cluster’s controller independently.
            </p>
          </>
        )}
        <div className="hero-actions">
          <button className="btn primary" onClick={load} disabled={loading}>
            {loading ? <MoveDown /> : <Container />}
            {!allowed
              ? c.paused
                ? 'View paused cluster'
                : 'Switch demo role'
              : loading
                ? 'Loading…'
                : delivered
                  ? 'Load another'
                  : 'Load container'}
          </button>
          <button className="btn outline" onClick={() => go('upgrade', target)}>
            <GitCompareArrows />
            Preview upgrade
          </button>
        </div>
        <div className="berth-hint" aria-live="polite">
          {delivered ? (
            <button className="text-link" onClick={() => go('cluster', target)}>
              <Check size={17} /> Delivered to {target} <ArrowRight size={16} />
            </button>
          ) : loading ? (
            <>
              Loading <b>{primaryApp}</b> onto <b>{target}</b>…
            </>
          ) : (
            <>
              <Ship size={16} /> Pick a ship to try a demo deployment.
            </>
          )}
        </div>
      </div>
      <div className="port">
        <img
          className="port-image"
          src={ships}
          alt="A gantry crane spanning three container ships, one for each demo cluster."
        />
        <Hoist
          position={berths.find((b) => b.id === target)!.x}
          loading={loading}
          delivered={delivered}
          loaded={berths
            .filter((b) => loaded.includes(b.id) && !(delivered && b.id === target))
            .map((b) => b.x)}
        />
        <div className="berths" role="group" aria-label="Destination ships">
          {berths.map((b) => (
            <button
              className="berth"
              key={b.id}
              aria-pressed={b.id === target}
              style={{ left: `${b.x / 14.02}%` }}
              disabled={loading}
              onClick={() => {
                setTarget(b.id)
                setPhase('ready')
              }}
            >
              <span>
                <i />
                {b.id}
              </span>
            </button>
          ))}
        </div>
      </div>
    </div>
  )
}
